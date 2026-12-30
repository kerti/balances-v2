package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/config"
	"github.com/kerti/balances-v2/backend/internal/dbconn"
	"github.com/kerti/balances-v2/backend/internal/dbtx"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

const (
	serveDemoEmail    = "demo@balances.local"
	serveDemoPassword = "BalancesDemo!2026"
)

// freePort reserves and releases a port for serve to bind, on the wildcard
// address serve itself uses: one free only on loopback can still collide.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func serveConfig(t *testing.T, path string, demo bool) *config.Config {
	t.Helper()
	return &config.Config{
		DatabasePath:     path,
		Port:             freePort(t),
		AuthLocalEnabled: true,
		FrontendURL:      "http://localhost",
		BackendURL:       "http://localhost",
		DemoMode:         demo,
		DemoEmail:        serveDemoEmail,
		DemoPassword:     serveDemoPassword,
		SessionTTL:       time.Hour,
		ShutdownTimeout:  200 * time.Millisecond,
		ReadTimeout:      30 * time.Second,
		WriteTimeout:     30 * time.Second,
		IdleTimeout:      30 * time.Second,
	}
}

type running struct {
	base   string
	addr   string
	done   chan error
	stop   context.CancelFunc
	client *http.Client
}

// startServe runs serve until its context is cancelled (SIGTERM, as serveCmd
// wires it) or it returns by itself, and waits until it answers /healthz.
func startServe(t *testing.T, cfg *config.Config, uptime time.Duration) *running {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	r := &running{
		base: fmt.Sprintf("http://127.0.0.1:%d", cfg.Port),
		addr: fmt.Sprintf("127.0.0.1:%d", cfg.Port),
		done: make(chan error, 1),
		stop: stop,
		// One connection per request, so nothing idle outlives a shutdown.
		client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}},
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		r.done <- serve(ctx, cfg, uptime)
	}()
	t.Cleanup(func() {
		stop()
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Error("serve did not stop")
		}
	})

	// The demo boot migrates and seeds first, which -race on a slow CI runner
	// stretches from seconds to about 30.
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-r.done:
			t.Fatalf("serve returned before it was listening: %v", err)
		default:
		}
		res, err := r.client.Get(r.base + "/healthz")
		if err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return r
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("serve never became healthy")
	return nil
}

func (r *running) result(t *testing.T, within time.Duration) error {
	t.Helper()
	select {
	case err := <-r.done:
		return err
	case <-time.After(within):
		t.Fatalf("serve still running after %s", within)
		return nil
	}
}

func (r *running) signIn(t *testing.T) int {
	t.Helper()
	body := fmt.Sprintf(`{"email":%q,"password":%q}`, serveDemoEmail, serveDemoPassword)
	res, err := r.client.Post(r.base+"/api/auth/local/login", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("sign in: %v", err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// count is a raw COUNT(*) through a second handle on the file.
func count(t *testing.T, path, table string) int {
	t.Helper()
	pool, err := dbconn.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()
	var n int
	if err := pool.QueryRowContext(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// serveToCompletion is for a boot that must fail: serve should return without
// listening. One that listens instead is stopped, and returns nil.
func serveToCompletion(t *testing.T, cfg *config.Config) error {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 60*time.Second)
	defer stop()
	return serve(ctx, cfg, time.Hour)
}

// realDatabase is a file holding one Household with a Google login.
func realDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "balances.db")
	pool := testutil.Migrated(t, path)
	testutil.CreateHouseholdWithUser(t, dbtx.NewQueries(pool), "Alice")
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// covers: INV-BACKUP-15
func TestServe_DemoSeedsAFreshDatabaseBeforeListening(t *testing.T) {
	// No file yet: the demo's machine starts from the image, so boot migrates too.
	path := filepath.Join(t.TempDir(), "balances.db")
	r := startServe(t, serveConfig(t, path, true), time.Hour)

	// The first request after the port opens already finds the demo login.
	if code := r.signIn(t); code != http.StatusNoContent {
		t.Fatalf("demo sign-in = %d, want 204", code)
	}
	if n := count(t, path, "assets"); n == 0 {
		t.Error("no toy history")
	}

	r.stop()
	if err := r.result(t, 10*time.Second); err != nil {
		t.Errorf("serve after SIGTERM = %v, want nil", err)
	}
}

// Without the setting nothing is seeded, and no timer ends the process.
//
// covers: INV-BACKUP-15, INV-SERVING-11
func TestServe_WithoutDemoModeNothingIsSeededAndItKeepsRunning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "balances.db")
	r := startServe(t, serveConfig(t, path, false), 50*time.Millisecond)

	select {
	case err := <-r.done:
		t.Fatalf("serve ended on its own (%v) with BALANCES_DEMO_MODE unset", err)
	case <-time.After(500 * time.Millisecond):
	}
	for _, table := range []string{"households", "users", "local_credentials", "assets"} {
		if n := count(t, path, table); n != 0 {
			t.Errorf("%s rows = %d, want 0", table, n)
		}
	}
	if code := r.signIn(t); code != http.StatusUnauthorized {
		t.Errorf("demo sign-in = %d, want 401", code)
	}
}

// covers: INV-BACKUP-21
func TestServe_WithoutDemoModeARealDatabaseBoots(t *testing.T) {
	path := realDatabase(t)
	startServe(t, serveConfig(t, path, false), time.Hour)
	if n := count(t, path, "households"); n != 1 {
		t.Errorf("households = %d, want 1", n)
	}
}

// covers: INV-BACKUP-21
func TestServe_DemoModeRefusesARealDatabase(t *testing.T) {
	path := realDatabase(t)

	err := serveToCompletion(t, serveConfig(t, path, true))

	if err == nil || !strings.Contains(err.Error(), "BALANCES_DEMO_MODE") {
		t.Fatalf("serve = %v, want a refusal naming BALANCES_DEMO_MODE", err)
	}
	if strings.Contains(err.Error(), "@") {
		t.Errorf("refusal %q prints an email address", err)
	}
	for table, want := range map[string]int{"households": 1, "users": 1, "local_credentials": 0, "assets": 0} {
		if n := count(t, path, table); n != want {
			t.Errorf("%s rows = %d, want %d", table, n, want)
		}
	}
}

// covers: INV-BACKUP-15
func TestServe_AFailedDemoSeedFailsTheBoot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "balances.db")
	pool := testutil.Migrated(t, path)
	if _, err := pool.ExecContext(context.Background(),
		`CREATE TRIGGER die BEFORE INSERT ON assets BEGIN SELECT RAISE(ABORT, 'seed died'); END`); err != nil {
		t.Fatal(err)
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	err := serveToCompletion(t, serveConfig(t, path, true))
	if err == nil || !strings.Contains(err.Error(), "seed died") {
		t.Fatalf("serve = %v, want the seed's failure", err)
	}
}

func TestDemoUptimeIsAnHour(t *testing.T) {
	if demoUptime != time.Hour {
		t.Errorf("demoUptime = %s, want 1h (ADR-0060 R6: no demo state outlives an hour)", demoUptime)
	}
}

// shortUptime stands in for the hour. It has to outlast the first healthy
// /healthz and, below, a dial, on a loaded machine under -race.
const shortUptime = 5 * time.Second

// covers: INV-SERVING-11
func TestServe_DemoExitsCleanlyAfterItsUptime(t *testing.T) {
	started := time.Now()
	r := startServe(t, serveConfig(t, filepath.Join(t.TempDir(), "balances.db"), true), shortUptime)

	// main turns a nil return into exit 0.
	if err := r.result(t, 20*time.Second); err != nil {
		t.Fatalf("serve at the end of its uptime = %v, want nil", err)
	}
	if ran := time.Since(started); ran < shortUptime {
		t.Errorf("serve ran %s, want at least %s", ran, shortUptime)
	}
	if res, err := r.client.Get(r.base + "/healthz"); err == nil {
		_ = res.Body.Close()
		t.Error("still accepting connections after the exit")
	}
}

// holdRequest leaves a request in flight: its handler is reading a body that
// never arrives. The 100 Continue proves the handler got that far.
func holdRequest(t *testing.T, addr string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := fmt.Fprintf(conn, "POST /api/auth/local/login HTTP/1.1\r\nHost: %s\r\n"+
		"Content-Type: application/json\r\nContent-Length: 100\r\nExpect: 100-continue\r\n\r\n", addr); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, "100 Continue") {
		t.Fatalf("held request: read %q, %v, want 100 Continue", line, err)
	}
}

// A non-zero exit would make Fly's on-failure policy restart the machine, so a
// request still running at the drain deadline must not produce one.
//
// covers: INV-SERVING-11
func TestServe_DemoExitsCleanlyWithARequestStillRunning(t *testing.T) {
	r := startServe(t, serveConfig(t, filepath.Join(t.TempDir(), "balances.db"), true), shortUptime)
	holdRequest(t, r.addr)

	if err := r.result(t, 20*time.Second); err != nil {
		t.Fatalf("serve = %v, want nil", err)
	}
}

// SIGTERM behaves as before: a drain that runs out of time is reported. This
// also shows the held request above does outlast the drain deadline.
func TestServe_SIGTERMWithARequestStillRunningReportsTheDeadline(t *testing.T) {
	r := startServe(t, serveConfig(t, filepath.Join(t.TempDir(), "balances.db"), true), time.Hour)
	holdRequest(t, r.addr)

	r.stop()
	if err := r.result(t, 10*time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("serve = %v, want context.DeadlineExceeded", err)
	}
}

package httpserver_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/auth"
	"github.com/kerti/balances-v2/backend/internal/config"
	"github.com/kerti/balances-v2/backend/internal/dbtx"
	"github.com/kerti/balances-v2/backend/internal/email"
	"github.com/kerti/balances-v2/backend/internal/httpserver"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// healthz serves GET /healthz through the real router built over tdb, with the
// config naming the database file the way serve does.
func healthz(t *testing.T, tdb *testutil.TestDB) *httptest.ResponseRecorder {
	t.Helper()
	s := httpserver.New(tdb.Pool, &config.Config{DatabasePath: tdb.Path}, httpserver.Handlers{Auth: localOnlyAuth(t, tdb.Pool)})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	return rec
}

// TestServer_Healthz exercises New → buildRouter → Handler → handleHealthz end
// to end with a real database file. The auth handler is built local-only (no
// Google), so auth.New constructs no OAuth client and makes no OIDC discovery
// call — keeping the test offline while still mounting the real router. The other
// section handlers are nil: their Mount only registers method values (valid on a
// nil receiver) and no request below reaches them. The request carries no session
// cookie, so SessionMiddleware short-circuits before any handler runs.
func TestServer_Healthz(t *testing.T) {
	rec := healthz(t, testutil.NewTestDB(t))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}

	var body struct {
		OK        bool   `json:"ok"`
		Version   string `json:"version"`
		DeployEnv string `json:"deploy_env"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v (raw: %s)", err, rec.Body.String())
	}
	if !body.OK {
		t.Errorf("ok = false, want true")
	}
	// appVersion defaults to "dev" absent the build-time -ldflags -X (#355).
	if body.Version != "dev" {
		t.Errorf("version = %q, want default %q", body.Version, "dev")
	}
	// BALANCES_DEPLOY_ENV defaults to "local" absent the runtime env var (#354).
	if body.DeployEnv != "local" {
		t.Errorf("deploy_env = %q, want default %q", body.DeployEnv, "local")
	}
}

// TestServer_Healthz_DeployEnvFromRuntime proves BALANCES_DEPLOY_ENV is read
// per-request from the environment, not baked at build time — the fix for #354:
// the same built image is deployed to every environment, so the label can't be a
// compile-time constant.
func TestServer_Healthz_DeployEnvFromRuntime(t *testing.T) {
	t.Setenv("BALANCES_DEPLOY_ENV", "self-hosted")

	rec := healthz(t, testutil.NewTestDB(t))

	var body struct {
		DeployEnv string `json:"deploy_env"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v (raw: %s)", err, rec.Body.String())
	}
	if body.DeployEnv != "self-hosted" {
		t.Errorf("deploy_env = %q, want %q", body.DeployEnv, "self-hosted")
	}
}

// /healthz runs no SQL (ADR-0060 R4): the database has one connection, and a
// write that holds it must not read as a dead server. Here a transaction holds
// the connection for the whole request; a probe that queried would block until
// the busy timeout and fail.
//
// covers: INV-SERVING-07
func TestServer_Healthz_RunsNoSQL(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	s := httpserver.New(tdb.Pool, &config.Config{DatabasePath: tdb.Path}, httpserver.Handlers{Auth: localOnlyAuth(t, tdb.Pool)})

	tx, err := tdb.Pool.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		done <- rec
	}()
	select {
	case rec := <-done:
		if rec.Code != http.StatusOK {
			t.Errorf("status = %d, want 200 while a transaction holds the only connection", rec.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("/healthz did not answer while a transaction held the only connection: it ran a query")
	}
}

// A path that no longer names the file the process opened is the failure a probe
// can see: SQLite keeps writing to the unlinked inode, so the server looks fine
// to itself. Deleted and replaced both read as 503, and the body carries no
// error text (#364 CF-21: raw driver errors once leaked to unauthenticated
// callers).
//
// covers: INV-SERVING-07
func TestServer_Healthz_503WhenThePathIsNotTheOpenedFile(t *testing.T) {
	cases := map[string]func(t *testing.T, path string){
		"deleted": func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
		"replaced by another file": func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("not the file we opened"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			tdb := testutil.NewTestDB(t)
			// The pool opens lazily. serve has the file open by now (it migrates
			// first), and only an open file stops Linux reusing its inode.
			if err := tdb.Pool.PingContext(t.Context()); err != nil {
				t.Fatal(err)
			}
			s := httpserver.New(tdb.Pool, &config.Config{DatabasePath: tdb.Path}, httpserver.Handlers{Auth: localOnlyAuth(t, tdb.Pool)})

			breakIt(t, tdb.Path)

			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
			}
			if body := rec.Body.String(); body != "" {
				t.Errorf("503 body = %q, want none", body)
			}
		})
	}
}

// localOnlyAuth builds a real but offline auth handler for router-wiring tests:
// local-only (Google off) means auth.New constructs no OAuth client and makes no
// OIDC discovery call, so the router mounts intact without touching the network.
func localOnlyAuth(t *testing.T, pool *sql.DB) *auth.Handlers {
	t.Helper()
	authH, err := auth.New(context.Background(), dbtx.NewQueries(pool), auth.Config{
		LocalEnabled: true,
		Pool:         pool,
		Mailer:       email.NewNoopMailer(),
		BackendURL:   "http://localhost:8080",
	})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	return authH
}

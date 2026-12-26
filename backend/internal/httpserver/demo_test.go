package httpserver_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/assets"
	"github.com/kerti/balances-v2/backend/internal/auth"
	"github.com/kerti/balances-v2/backend/internal/config"
	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/httpserver"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

const demoSession = "demo-test-session"

// demoServer is the real router over a built SPA, with a signed-in user. The
// assets handlers hold no repo, so a signed-in request to them panics.
func demoServer(t *testing.T, demo bool) http.Handler {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{"index.html": "<!doctype html>", "assets/index-abc.js": "1"} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)
	user := testutil.CreateHouseholdWithUser(t, q, "Demo")
	if _, err := q.CreateSession(context.Background(), db.CreateSessionParams{
		ID:        auth.HashToken(demoSession),
		UserID:    user.ID,
		ExpiresAt: dbtime.NewInstant(time.Now().Add(time.Hour)),
		Now:       testutil.Now(),
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}

	cfg := &config.Config{WebDir: dir, DatabasePath: tdb.Path, DemoMode: demo}
	return httpserver.New(tdb.Pool, cfg, httpserver.Handlers{
		Auth:   localOnlyAuth(t, tdb.Pool),
		Assets: assets.New(nil),
	}).Handler()
}

// demoResponses is one request per way a response leaves the server.
var demoResponses = []struct {
	name   string
	method string
	path   string
	header map[string]string
	signed bool
	want   int
}{
	{name: "health", method: http.MethodGet, path: "/healthz", want: 200},
	{name: "SPA shell", method: http.MethodGet, path: "/", want: 200},
	{name: "client route", method: http.MethodGet, path: "/dashboard", want: 200},
	{name: "asset", method: http.MethodGet, path: "/assets/index-abc.js", want: 200},
	{name: "missing asset", method: http.MethodGet, path: "/assets/gone.js", want: 404},
	{name: "API", method: http.MethodGet, path: "/api/auth/methods", want: 200},
	{name: "unknown API path", method: http.MethodGet, path: "/api/nope", want: 404},
	{name: "method not allowed", method: http.MethodPut, path: "/api/auth/methods", want: 405},
	{name: "not signed in", method: http.MethodGet, path: "/api/me", want: 401},
	{name: "CSRF refusal", method: http.MethodPost, path: "/api/auth/logout",
		header: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: 403},
	{name: "recovered panic", method: http.MethodGet, path: "/api/bank-accounts", signed: true, want: 500},
}

func requestDemo(h http.Handler, method, path string, header map[string]string, signed bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	if signed {
		req.AddCookie(&http.Cookie{Name: "session", Value: demoSession})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// covers: INV-SERVING-12
func TestServer_DemoSendsNoindexOnEveryResponse(t *testing.T) {
	h := demoServer(t, true)
	for _, c := range demoResponses {
		t.Run(c.name, func(t *testing.T) {
			rec := requestDemo(h, c.method, c.path, c.header, c.signed)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d", rec.Code, c.want)
			}
			if got := rec.Header().Get("X-Robots-Tag"); got != "noindex, nofollow" {
				t.Errorf("X-Robots-Tag = %q, want \"noindex, nofollow\"", got)
			}
		})
	}
}

// covers: INV-SERVING-12
func TestServer_WithoutDemoModeSendsNoRobotsHeader(t *testing.T) {
	h := demoServer(t, false)
	for _, c := range demoResponses {
		t.Run(c.name, func(t *testing.T) {
			rec := requestDemo(h, c.method, c.path, c.header, c.signed)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d", rec.Code, c.want)
			}
			if got, ok := rec.Header()["X-Robots-Tag"]; ok {
				t.Errorf("X-Robots-Tag = %q, want none", got)
			}
		})
	}
}

// The reset endpoint is gone: the demo starts over by restarting, and nothing
// over HTTP wipes it.
//
// covers: INV-BACKUP-15
func TestServer_DemoHasNoResetRoute(t *testing.T) {
	rec := requestDemo(demoServer(t, true), http.MethodPost, "/api/admin/demo-reset",
		map[string]string{"Authorization": "Bearer anything"}, false)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

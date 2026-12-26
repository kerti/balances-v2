package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/config"
)

func healthzServer(t *testing.T, status int) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestHealthcheckHealthy(t *testing.T) {
	t.Setenv("BALANCES_PORT", healthzServer(t, http.StatusOK))
	if err := healthcheckCmd(); err != nil {
		t.Fatalf("want healthy, got %v", err)
	}
}

func TestHealthcheckNonOK(t *testing.T) {
	t.Setenv("BALANCES_PORT", healthzServer(t, http.StatusServiceUnavailable))
	err := healthcheckCmd()
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("want a 503 failure, got %v", err)
	}
}

func TestHealthcheckDoesNotFollowRedirects(t *testing.T) {
	srv := httptest.NewServer(http.RedirectHandler("/elsewhere", http.StatusFound))
	t.Cleanup(srv.Close)
	if err := probeHealthz(srv.URL+"/healthz", time.Second); err == nil {
		t.Fatal("a redirect must not count as healthy")
	}
}

func TestHealthcheckConnectionRefused(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	_ = l.Close()
	t.Setenv("BALANCES_PORT", port)
	if err := healthcheckCmd(); err == nil {
		t.Fatal("want a failure on a closed port")
	}
}

func TestHealthcheckDefaultPortMatchesConfig(t *testing.T) {
	f, ok := reflect.TypeFor[config.Config]().FieldByName("Port")
	if !ok {
		t.Fatal("config.Config has no Port field")
	}
	if got := f.Tag.Get("envDefault"); got != defaultPort {
		t.Errorf("config's BALANCES_PORT default is %s, healthcheck's is %s", got, defaultPort)
	}
}

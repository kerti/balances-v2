package config_test

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/config"
)

// clearConfigEnv unsets every key Config reads and every pre-rename name the boot
// refuses (restoring on cleanup), so a developer's sourced .env doesn't leak
// ambient values into the defaults assertions. Empty-string is NOT equivalent to
// unset for caarlos0/env — envDefault only applies when the var is genuinely
// absent — so we Unsetenv rather than t.Setenv("").
func clearConfigEnv(t *testing.T) {
	t.Helper()
	keys := append(configEnvKeys(), "DEMO_RESET_TOKEN")
	for _, r := range config.RefusedNames() {
		keys = append(keys, r.Old)
	}
	for _, k := range os.Environ() {
		if name, _, _ := strings.Cut(k, "="); strings.HasPrefix(name, "POSTGRES_") {
			keys = append(keys, name)
		}
	}
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok {
			_ = os.Unsetenv(k)
			k, v := k, v
			t.Cleanup(func() { _ = os.Setenv(k, v) })
		}
	}
}

// configEnvKeys is every name in an `env:` tag on Config, read from the type so
// it cannot drift from the struct.
func configEnvKeys() []string {
	var keys []string
	rt := reflect.TypeOf(config.Config{})
	for i := 0; i < rt.NumField(); i++ {
		tag := rt.Field(i).Tag.Get("env")
		if tag == "" || tag == "-" {
			continue
		}
		keys = append(keys, strings.Split(tag, ",")[0])
	}
	return keys
}

func TestLoad_Defaults(t *testing.T) {
	clearConfigEnv(t)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DatabasePath != "./balances.db" {
		t.Errorf("DatabasePath = %q, want the dev default ./balances.db", cfg.DatabasePath)
	}
	if cfg.Port != 16710 {
		t.Errorf("Port = %d, want default 16710", cfg.Port)
	}
	if cfg.LogFormat != "text" {
		t.Errorf("LogFormat = %q, want default text", cfg.LogFormat)
	}
	if cfg.OIDCIssuerURL != "https://accounts.google.com" {
		t.Errorf("OIDCIssuerURL = %q", cfg.OIDCIssuerURL)
	}
	if cfg.SessionTTL != 720*time.Hour {
		t.Errorf("SessionTTL = %v, want 720h", cfg.SessionTTL)
	}
	if cfg.ReadTimeout != 30*time.Second {
		t.Errorf("ReadTimeout = %v, want default 30s", cfg.ReadTimeout)
	}
	if cfg.WriteTimeout != 60*time.Second {
		t.Errorf("WriteTimeout = %v, want default 60s", cfg.WriteTimeout)
	}
	if cfg.IdleTimeout != 120*time.Second {
		t.Errorf("IdleTimeout = %v, want default 120s", cfg.IdleTimeout)
	}
	if cfg.CookieSecure {
		t.Errorf("CookieSecure = true, want default false")
	}
	// Trust nothing by default (#363, #755): the TCP peer is the only trustworthy
	// source unless an operator names the proxies that front every request.
	if !cfg.TrustedProxies.Empty() {
		t.Errorf("TrustedProxies is not empty by default, want trust-nothing")
	}
	if cfg.SMTPPort != 16716 {
		t.Errorf("SMTPPort = %d, want default 16716", cfg.SMTPPort)
	}
	if cfg.EmailFromAddress != "noreply@balances.local" {
		t.Errorf("EmailFromAddress = %q", cfg.EmailFromAddress)
	}
	// Mail is on by default (ADR-0037); a self-hoster opts out with EMAIL_ENABLED=false.
	if !cfg.EmailEnabled {
		t.Errorf("EmailEnabled = false, want default true")
	}
	// With neither APP_URL nor the individual URL vars set, the split-origin dev
	// defaults stand (Vite on :16710, proxying /api).
	if cfg.FrontendURL != "http://localhost:16710" {
		t.Errorf("FrontendURL = %q, want default http://localhost:16710", cfg.FrontendURL)
	}
	if cfg.BackendURL != "http://localhost:16710" {
		t.Errorf("BackendURL = %q, want default http://localhost:16710", cfg.BackendURL)
	}
	if cfg.OAuthRedirectURL != "http://localhost:16710/api/auth/google/callback" {
		t.Errorf("OAuthRedirectURL = %q, want default localhost callback", cfg.OAuthRedirectURL)
	}
	// Hosted posture by default (ADR-0039): Google on, local off.
	if !cfg.AuthGoogleEnabled {
		t.Errorf("AuthGoogleEnabled = false, want default true")
	}
	if cfg.AuthLocalEnabled {
		t.Errorf("AuthLocalEnabled = true, want default false")
	}
	// Open by default (#302): a fresh instance must still be able to found its
	// first household.
	if cfg.FoundingDisabled {
		t.Errorf("FoundingDisabled = true, want default false")
	}
}

// TestLoad_FoundingDisabled: an operator flips FOUNDING_DISABLED after founding
// the instance's household(s), freezing further founding while joins stay open
// (#302).
func TestLoad_FoundingDisabled(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_FOUNDING_DISABLED", "true")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.FoundingDisabled {
		t.Error("FoundingDisabled = false, want true")
	}
}

// TestLoad_FailsFastWhenNoProviderEnabled guards the boot check: a server with
// both identity providers disabled cannot sign anyone in, so Load errors rather
// than returning a config that boots a dead instance (ADR-0039).
func TestLoad_FailsFastWhenNoProviderEnabled(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_AUTH_GOOGLE_ENABLED", "false")
	t.Setenv("BALANCES_AUTH_LOCAL_ENABLED", "false")

	if _, err := config.Load(); err == nil {
		t.Fatal("Load: expected an error when no auth provider is enabled")
	}
}

// TestLoad_DemoMode: the public demo (ADR-0041, ADR-0060 R6) needs no token of
// its own now the reset endpoint is gone.
func TestLoad_DemoMode(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_DEMO_MODE", "true")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.DemoMode {
		t.Error("DemoMode = false, want true")
	}
}

// TestLoad_IgnoresTheRetiredResetToken: a demo deployment may still have the
// secret set, and refusing to boot over it would take the demo down.
//
// covers: INV-BACKUP-15
func TestLoad_IgnoresTheRetiredResetToken(t *testing.T) {
	for _, demo := range []string{"true", "false"} {
		clearConfigEnv(t)
		t.Setenv("BALANCES_DEMO_MODE", demo)
		t.Setenv("DEMO_RESET_TOKEN", "left-over")

		if _, err := config.Load(); err != nil {
			t.Errorf("BALANCES_DEMO_MODE=%s with a left-over DEMO_RESET_TOKEN: Load: %v", demo, err)
		}
	}
}

// TestLoad_LocalOnly is the minimal self-host posture: local on, Google off.
func TestLoad_LocalOnly(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_AUTH_GOOGLE_ENABLED", "false")
	t.Setenv("BALANCES_AUTH_LOCAL_ENABLED", "true")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AuthGoogleEnabled || !cfg.AuthLocalEnabled {
		t.Errorf("local-only: got Google=%v Local=%v", cfg.AuthGoogleEnabled, cfg.AuthLocalEnabled)
	}
}

// TestLoad_AppURLDerivesOrigins: APP_URL alone collapses the three single-origin
// URLs to one operator-facing value — the post-login redirect (FrontendURL), the
// invite/welcome-email links (BackendURL), and the OAuth callback all resolve to
// that origin, with the callback suffix derived (no hand-typed path).
func TestLoad_AppURLDerivesOrigins(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_APP_URL", "https://balances.example.com")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.FrontendURL != "https://balances.example.com" {
		t.Errorf("FrontendURL = %q, want APP_URL origin", cfg.FrontendURL)
	}
	if cfg.BackendURL != "https://balances.example.com" {
		t.Errorf("BackendURL = %q, want APP_URL origin", cfg.BackendURL)
	}
	if cfg.OAuthRedirectURL != "https://balances.example.com/api/auth/google/callback" {
		t.Errorf("OAuthRedirectURL = %q, want derived callback", cfg.OAuthRedirectURL)
	}
}

// TestLoad_AppURLTrailingSlash: a trailing slash on APP_URL must not double up
// when the callback suffix is appended.
func TestLoad_AppURLTrailingSlash(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_APP_URL", "https://balances.example.com/")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OAuthRedirectURL != "https://balances.example.com/api/auth/google/callback" {
		t.Errorf("OAuthRedirectURL = %q, want single-slash derived callback", cfg.OAuthRedirectURL)
	}
	if cfg.FrontendURL != "https://balances.example.com" {
		t.Errorf("FrontendURL = %q, want trimmed origin", cfg.FrontendURL)
	}
}

// TestLoad_AppURLWithExplicitOverride: an explicitly-set individual URL still
// wins over the APP_URL-derived default, preserving the split-origin dev path
// and the Fly deployment's per-var configuration.
func TestLoad_AppURLWithExplicitOverride(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_APP_URL", "https://balances.example.com")
	t.Setenv("BALANCES_OAUTH_REDIRECT_URL", "https://auth.example.com/api/auth/google/callback")
	t.Setenv("BALANCES_FRONTEND_URL", "https://app.example.com")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OAuthRedirectURL != "https://auth.example.com/api/auth/google/callback" {
		t.Errorf("OAuthRedirectURL = %q, want explicit override", cfg.OAuthRedirectURL)
	}
	if cfg.FrontendURL != "https://app.example.com" {
		t.Errorf("FrontendURL = %q, want explicit override", cfg.FrontendURL)
	}
	// BackendURL was not overridden, so it still derives from APP_URL.
	if cfg.BackendURL != "https://balances.example.com" {
		t.Errorf("BackendURL = %q, want APP_URL origin", cfg.BackendURL)
	}
}

func TestLoad_Overrides(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_PORT", "9999")
	t.Setenv("BALANCES_LOG_FORMAT", "json")
	t.Setenv("BALANCES_SESSION_TTL", "1h")
	t.Setenv("BALANCES_COOKIE_SECURE", "true")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 9999 {
		t.Errorf("Port = %d, want 9999", cfg.Port)
	}
	if cfg.LogFormat != "json" {
		t.Errorf("LogFormat = %q, want json", cfg.LogFormat)
	}
	if cfg.SessionTTL != time.Hour {
		t.Errorf("SessionTTL = %v, want 1h", cfg.SessionTTL)
	}
	if !cfg.CookieSecure {
		t.Errorf("CookieSecure = false, want true")
	}
}

// TestLoad_EmailDisabled: EMAIL_ENABLED=false flips the gate that main reads to
// wire a no-op Mailer and skip SMTP construction (ADR-0037, self-host).
func TestLoad_EmailDisabled(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_EMAIL_ENABLED", "false")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.EmailEnabled {
		t.Errorf("EmailEnabled = true, want false")
	}
}

// TestLoad_TrustedProxies: the operator names the proxies whose forwarding
// headers the limiter may believe (#755); a bad entry fails the boot naming it.
//
// covers: INV-AUTH-34
func TestLoad_TrustedProxies(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		wantErr string // substring; "" = must load
		wantFly bool
		isEmpty bool
	}{
		{"CIDR list", "172.16.0.0/12, 10.0.0.0/8", "", false, false},
		{"bare IP", "10.1.2.3", "", false, false},
		{"fly preset", "fly", "", true, false},
		{"blank is trust-nothing", "", "", false, true},
		{"bad CIDR names the entry", "10.0.0.0/8,10.0.0.0/99", "10.0.0.0/99", false, false},
		{"garbage names the entry", "proxy.example.com", "proxy.example.com", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("BALANCES_TRUSTED_PROXIES", tc.value)

			cfg, err := config.Load()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Load error = %v, want one naming %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.TrustedProxies.IsFly() != tc.wantFly || cfg.TrustedProxies.Empty() != tc.isEmpty {
				t.Errorf("fly=%v empty=%v, want fly=%v empty=%v", cfg.TrustedProxies.IsFly(), cfg.TrustedProxies.Empty(), tc.wantFly, tc.isEmpty)
			}
		})
	}
}

// TestLoad_RefusesTrustProxyHeaders: the removed boolean must stop the boot
// whatever its value (even "false" or empty) — an upgrade that silently kept a
// forgeable limiter is the failure this guards (#755). The message has to tell
// the operator what to set instead.
//
// covers: INV-AUTH-34
func TestLoad_RefusesTrustProxyHeaders(t *testing.T) {
	for _, v := range []string{"true", "false", "1", ""} {
		t.Run("value="+v, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("TRUST_PROXY_HEADERS", v)

			cfg, err := config.Load()
			if err == nil {
				t.Fatalf("Load succeeded with TRUST_PROXY_HEADERS=%q (cfg=%+v), want an error", v, cfg)
			}
			for _, want := range []string{"TRUST_PROXY_HEADERS", "BALANCES_TRUSTED_PROXIES", "fly"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q should mention %q", err, want)
				}
			}
		})
	}
}

func TestLoad_DatabasePath(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_DATABASE_PATH", "/data/balances.db")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DatabasePath != "/data/balances.db" {
		t.Errorf("DatabasePath = %q", cfg.DatabasePath)
	}
}

func TestLoad_InvalidValue(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_PORT", "not-a-number")

	if _, err := config.Load(); err == nil {
		t.Fatal("Load: want error for non-integer BALANCES_PORT, got nil")
	}
}

// Every name the app read before the rename is refused at boot, never read
// (ADR-0060 R10): the error names the old variable, what replaces it (or that it
// is retired), and the SELF-HOSTING.md section that explains the upgrade. A
// fallback that read the old name would let an old .env half-work.
//
// covers: INV-SERVING-09
func TestLoad_RefusesEveryPreRenameName(t *testing.T) {
	for _, r := range config.RefusedNames() {
		t.Run(r.Old, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv(r.Old, "x")

			cfg, err := config.Load()
			if err == nil {
				t.Fatalf("Load succeeded with %s set (cfg=%+v), want a refusal", r.Old, cfg)
			}
			want := []string{r.Old, "Upgrading from Postgres (v0.10 and earlier)", "#upgrading-from-postgres-v010-and-earlier"}
			if r.New != "" {
				want = append(want, r.New)
			}
			for _, w := range want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q should mention %q", err, w)
				}
			}
		})
	}
}

// A POSTGRES_* variable is the old compose file's, and any of them is refused.
//
// covers: INV-SERVING-09
func TestLoad_RefusesPostgresFamily(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("POSTGRES_PASSWORD", "x")

	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "POSTGRES_PASSWORD") {
		t.Fatalf("Load err = %v, want a refusal naming POSTGRES_PASSWORD", err)
	}
}

// Every name set at once is reported at once, so an operator fixes the .env in
// one pass.
func TestLoad_RefusalListsEveryOldNameSet(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("LOG_FORMAT", "json")
	t.Setenv("SMTP_HOST", "h")

	_, err := config.Load()
	if err == nil {
		t.Fatal("Load: want a refusal")
	}
	for _, w := range []string{"LOG_FORMAT", "BALANCES_LOG_FORMAT", "SMTP_HOST", "BALANCES_SMTP_HOST"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q should mention %q", err, w)
		}
	}
}

// The new names are accepted: a build that refused them too would be unusable.
func TestLoad_AcceptsTheRenamedNames(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BALANCES_PORT", "4242")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 4242 {
		t.Errorf("Port = %d, want 4242", cfg.Port)
	}
}

// Every env tag on Config starts with BALANCES_. A new setting that forgets the
// prefix is the mixed .env the rule exists to stop.
//
// covers: INV-SERVING-10
func TestConfig_EveryEnvTagIsPrefixed(t *testing.T) {
	for _, k := range configEnvKeys() {
		if !strings.HasPrefix(k, "BALANCES_") {
			t.Errorf("env tag %q lacks the BALANCES_ prefix", k)
		}
	}
}

// Every refused name maps to a current name that Config reads, or is marked
// retired with a reason; none maps to nothing, and none is itself a current name
// (which would make the app refuse its own setting).
//
// covers: INV-SERVING-10
func TestRefusedNames_MapToACurrentNameOrAreRetired(t *testing.T) {
	current := map[string]bool{}
	for _, k := range configEnvKeys() {
		current[k] = true
	}
	// Read outside Config, but still ours: the runtime label /healthz reports.
	current["BALANCES_DEPLOY_ENV"] = true

	seen := map[string]bool{}
	for _, r := range config.RefusedNames() {
		if seen[r.Old] {
			t.Errorf("%s is listed twice", r.Old)
		}
		seen[r.Old] = true
		if current[r.Old] {
			t.Errorf("%s is refused but is also a current name", r.Old)
		}
		switch {
		case r.New != "" && r.Retired != "":
			t.Errorf("%s has both a new name and a retirement", r.Old)
		case r.New == "" && r.Retired == "":
			t.Errorf("%s maps to nothing and is not marked retired", r.Old)
		case r.New != "" && !current[r.New]:
			t.Errorf("%s maps to %s, which Config does not read", r.Old, r.New)
		}
	}
	// Every current name that has a bare predecessor is covered: strip the prefix
	// and the old name must be refused, except the names born with the prefix.
	bornPrefixed := map[string]bool{"BALANCES_DATABASE_PATH": true}
	// PORT is ignored, not refused: platforms set it for every process.
	ignoredPredecessor := map[string]bool{"BALANCES_PORT": true}
	for k := range current {
		if bornPrefixed[k] || ignoredPredecessor[k] || !strings.HasPrefix(k, "BALANCES_") {
			continue
		}
		if old := strings.TrimPrefix(k, "BALANCES_"); !seen[old] {
			t.Errorf("%s has no refused predecessor %s: an old .env would be read silently... or ignored", k, old)
		}
	}
}

// The retired names have no current counterpart for the prefix-stripping check
// above to find, so they are pinned here by name: dropping one from the list
// would let an old .env that sets it boot silently.
//
// covers: INV-SERVING-09
func TestLoad_RefusesTheRetiredNamesByName(t *testing.T) {
	for _, old := range []string{"DATABASE_URL", "DB_MAX_CONNS", "DB_STATEMENT_TIMEOUT", "TRUST_PROXY_HEADERS", "POSTGRES_USER"} {
		t.Run(old, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv(old, "x")
			if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), old) {
				t.Fatalf("Load with %s set: err = %v, want a refusal naming it", old, err)
			}
		})
	}
}

// A platform-set PORT is ignored, not refused: refusing it would stop Balances
// booting on a host that sets PORT for every process. BALANCES_PORT still wins.
func TestLoad_IgnoresAPlatformSetPort(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("PORT", "1")
	t.Setenv("BALANCES_PORT", "4242")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load with PORT set: %v, want no refusal", err)
	}
	if cfg.Port != 4242 {
		t.Errorf("Port = %d, want 4242 from BALANCES_PORT", cfg.Port)
	}
}

// The refusal sends the operator to a section of SELF-HOSTING.md, so that section
// has to exist and answer for every name the refusal can print.
//
// covers: INV-SERVING-09
func TestRefusedNames_AreAllInTheUpgradeGuide(t *testing.T) {
	raw, err := os.ReadFile("../../../SELF-HOSTING.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(raw)

	const heading, anchor = "Upgrading from Postgres (v0.10 and earlier)", "#upgrading-from-postgres-v010-and-earlier"
	refusal := config.RefuseOldNames([]string{"DATABASE_URL=x"}).Error()
	if !strings.Contains(refusal, heading) || !strings.Contains(refusal, anchor) {
		t.Errorf("the refusal %q does not name %q (%s)", refusal, heading, anchor)
	}
	if !strings.Contains(guide, "\n### "+heading+"\n") || !strings.Contains(guide, "("+anchor+")") {
		t.Errorf("SELF-HOSTING.md has no %q section linked as %s", heading, anchor)
	}

	// The rows have to be in that section, not just anywhere in the guide.
	_, section, _ := strings.Cut(guide, "\n### "+heading+"\n")
	section, _, _ = strings.Cut(section, "\n### ")
	for _, r := range config.RefusedNames() {
		want := "`" + r.Old + "`"
		if r.New != "" && r.Note == "" {
			want = "| `" + r.Old + "` | `" + r.New + "` |"
		}
		if !strings.Contains(section, want) {
			t.Errorf("SELF-HOSTING.md does not answer for %s: no %q", r.Old, want)
		}
	}
	if !strings.Contains(section, "`POSTGRES_*`") {
		t.Error("SELF-HOSTING.md does not answer for POSTGRES_*")
	}
}

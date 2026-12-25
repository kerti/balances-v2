package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"

	"github.com/kerti/balances-v2/backend/internal/clientip"
)

// Dev defaults: Vite holds the one origin, :16710, and proxies /api to the Go
// server on the dev-only PORT (16711), so the browser and a tunnel see the same
// origin a release serves (ports: Uruni ADR-052). Used when neither APP_URL nor the individual URL var
// is set.
const (
	defaultFrontendURL      = "http://localhost:16710"
	defaultBackendURL       = "http://localhost:16710"
	defaultOAuthRedirectURL = "http://localhost:16710/api/auth/google/callback"
	oauthCallbackPath       = "/api/auth/google/callback"
)

type Config struct {
	DatabaseURL string `env:"DATABASE_URL,required"`
	Port        int    `env:"PORT" envDefault:"16710"`
	LogFormat   string `env:"LOG_FORMAT" envDefault:"text"`

	// WebDir, when set, makes the server serve the built SPA from that directory
	// (single-origin production, ADR-0030) with an index.html fallback for
	// client-side routes. Unset in dev, where Vite serves the SPA and proxies /api.
	WebDir string `env:"WEB_DIR"`

	// ShutdownTimeout bounds how long graceful shutdown waits for in-flight
	// requests to drain before forcing the server closed. Adjustable so dev
	// restarts can use a short grace period; production keeps a longer one.
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT" envDefault:"10s"`

	// ReadTimeout / WriteTimeout / IdleTimeout close the remaining "client
	// holds a goroutine forever" gap that ReadHeaderTimeout (headers-only,
	// hardcoded 5s in main.go) doesn't cover: a slow-body request, a slow
	// reader on the response, or an idle keep-alive connection. Self-host has
	// no fronting proxy, so these are the only line of defense there.
	// WriteTimeout is sized above the largest legitimate response — the
	// in-app whole-Household backup export/restore (ADR-0036), not a typical
	// request.
	ReadTimeout  time.Duration `env:"HTTP_READ_TIMEOUT" envDefault:"30s"`
	WriteTimeout time.Duration `env:"HTTP_WRITE_TIMEOUT" envDefault:"60s"`
	IdleTimeout  time.Duration `env:"HTTP_IDLE_TIMEOUT" envDefault:"120s"`

	GoogleClientID     string `env:"GOOGLE_CLIENT_ID"`
	GoogleClientSecret string `env:"GOOGLE_CLIENT_SECRET"`
	OIDCIssuerURL      string `env:"OIDC_ISSUER_URL" envDefault:"https://accounts.google.com"`

	// AuthGoogleEnabled / AuthLocalEnabled select which identity providers are
	// live (ADR-0039). Both default to the hosted posture — Google on, local off —
	// so existing deployments are unchanged. A self-hoster flips them: local-only
	// (Google off) needs no Google credentials and makes no OIDC discovery call.
	// Load fails fast if neither is enabled (a server with no way to sign in is a
	// misconfiguration, not a runtime surprise).
	AuthGoogleEnabled bool `env:"AUTH_GOOGLE_ENABLED" envDefault:"true"`
	AuthLocalEnabled  bool `env:"AUTH_LOCAL_ENABLED" envDefault:"false"`

	// FoundingDisabled gates the onboarding gate's founder step, not identity
	// verification (#302) — the next defense-in-depth layer after "found the
	// household before exposing the instance" (SELF-HOSTING.md). Default open
	// so a fresh empty instance can still found its first household; an
	// operator flips it after founding to freeze the instance's household
	// population (e.g. a preview that has onboarded its known testers).
	// Invite-based joining is untouched — this only blocks brand-new,
	// zero-invite identities from founding a new household.
	FoundingDisabled bool `env:"FOUNDING_DISABLED" envDefault:"false"`

	// DemoMode is the umbrella flag for the public demo posture (ADR-0041, #217):
	// it blocks household Erasure, exposes the shared demo credentials on the
	// public auth-methods endpoint so the SPA can pre-fill the sign-in form, and
	// mounts the nightly reset endpoint. Not bundled with FoundingDisabled — that
	// flag is general-purpose (any operator may freeze founding); this one is
	// demo-exclusive. DemoResetToken authenticates the reset endpoint's caller
	// (a scheduled CI job) and must be set whenever DemoMode is — an on-but-open
	// reset endpoint is a worse misconfiguration than refusing to boot.
	DemoMode       bool   `env:"DEMO_MODE" envDefault:"false"`
	DemoResetToken string `env:"DEMO_RESET_TOKEN"`
	DemoEmail      string `env:"DEMO_EMAIL" envDefault:"demo@balances.local"`
	DemoPassword   string `env:"DEMO_PASSWORD" envDefault:"BalancesDemo!2026"`

	// AppURL is the operator-facing single-origin URL for a self-host deployment
	// (ADR-0037). When set, it supplies the default origin for FrontendURL and
	// BackendURL and derives OAuthRedirectURL as AppURL + the callback path —
	// removing the OAuth-redirect footgun (one origin, no hand-typed suffix). The
	// three individual vars below remain explicitly overridable, so the
	// split-origin dev path and the Fly deployment are unaffected. Derivation
	// happens in Load (see applyURLDefaults); these fields carry no envDefault so
	// an unset value stays empty and can be distinguished from an explicit one.
	AppURL           string        `env:"APP_URL"`
	OAuthRedirectURL string        `env:"OAUTH_REDIRECT_URL"`
	FrontendURL      string        `env:"FRONTEND_URL"`
	BackendURL       string        `env:"BACKEND_URL"`
	SessionTTL       time.Duration `env:"SESSION_TTL" envDefault:"720h"`
	CookieSecure     bool          `env:"COOKIE_SECURE" envDefault:"false"`

	// TrustedProxies lists the proxies whose forwarding headers the login/reset
	// rate limiter may believe (#363, #755): comma-separated CIDRs (a bare IP is
	// a /32 or /128), or the literal `fly`. Default empty trusts nothing, so the
	// limiter keys on the TCP peer — correct for a bare self-host and for dev.
	// Headers are read only when the peer is inside the list; otherwise a caller
	// could mint a fresh key per request by forging them. Parsed in Load (the
	// raw env string never reaches here); replaces the TRUST_PROXY_HEADERS
	// boolean, which Load now refuses.
	TrustedProxies    clientip.Trusted `env:"-"`
	TrustedProxiesRaw string           `env:"TRUSTED_PROXIES"`

	// EmailEnabled gates all outbound transactional mail (ADR-0037). The default
	// is true, preserving current behaviour. A self-hoster who wants no mail
	// dependency sets EMAIL_ENABLED=false: main wires a no-op Mailer and skips
	// SMTP construction entirely, so the app boots and runs with no SMTP config.
	// The only mail with a hard dependency — invitations — falls back to the
	// "copy invite link" affordance on the invitation flow (the create endpoint
	// already returns the AcceptURL); welcome and restore mails silently no-op.
	EmailEnabled bool `env:"EMAIL_ENABLED" envDefault:"true"`

	SMTPHost         string `env:"SMTP_HOST" envDefault:"localhost"`
	SMTPPort         int    `env:"SMTP_PORT" envDefault:"16716"`
	SMTPUsername     string `env:"SMTP_USERNAME"`
	SMTPPassword     string `env:"SMTP_PASSWORD"`
	EmailFromAddress string `env:"EMAIL_FROM_ADDRESS" envDefault:"noreply@balances.local"`

	// DBMaxConns bounds the connection pool's size explicitly rather than leaving
	// it at database/sql's default (unbounded), which has no notion of a managed
	// Postgres provider's own connection ceiling (e.g. Neon's pooled-connection
	// limit) — an unbounded pool from several app instances can exhaust it.
	// DBStatementTimeout is a server-side backstop (applied via the connection's
	// statement_timeout runtime param) so a runaway query can't hold a
	// connection — and the request goroutine waiting on it — forever.
	DBMaxConns         int32         `env:"DB_MAX_CONNS" envDefault:"10"`
	DBStatementTimeout time.Duration `env:"DB_STATEMENT_TIMEOUT" envDefault:"30s"`
}

func Load() (*Config, error) {
	// The old boolean is refused outright rather than translated: it never said
	// *which* proxy to believe, and silently mapping it to a guess would keep a
	// forgeable limiter alive behind an upgrade nobody noticed (#755).
	if _, set := os.LookupEnv("TRUST_PROXY_HEADERS"); set {
		return nil, errTrustProxyHeadersRemoved
	}
	var cfg Config
	if err := env.Parse(&cfg); err != nil {
		return nil, fmt.Errorf("env parse: %w", err)
	}
	if !cfg.AuthGoogleEnabled && !cfg.AuthLocalEnabled {
		return nil, fmt.Errorf("no auth provider enabled: set AUTH_GOOGLE_ENABLED and/or AUTH_LOCAL_ENABLED")
	}
	if cfg.DemoMode && cfg.DemoResetToken == "" {
		return nil, fmt.Errorf("DEMO_MODE is set but DEMO_RESET_TOKEN is empty")
	}
	trusted, err := clientip.Parse(cfg.TrustedProxiesRaw)
	if err != nil {
		return nil, err
	}
	cfg.TrustedProxies = trusted
	applyURLDefaults(&cfg)
	return &cfg, nil
}

var errTrustProxyHeadersRemoved = errors.New("TRUST_PROXY_HEADERS is no longer supported: remove it and set TRUSTED_PROXIES instead " +
	"(Fly: TRUSTED_PROXIES=fly; docker compose with bundled Caddy or a proxy on the same host: the compose default already covers it, so just delete the line; " +
	"your own proxy elsewhere: TRUSTED_PROXIES=<its IP or CIDR>; no proxy: leave it unset)")

// applyURLDefaults fills the single-origin URL fields. An explicitly-set
// FRONTEND_URL / BACKEND_URL / OAUTH_REDIRECT_URL always wins. Otherwise, when
// APP_URL is set, the missing ones derive from its origin (callback path
// appended); when APP_URL is unset too, the split-origin localhost dev defaults
// stand.
func applyURLDefaults(cfg *Config) {
	if origin := strings.TrimRight(cfg.AppURL, "/"); origin != "" {
		if cfg.FrontendURL == "" {
			cfg.FrontendURL = origin
		}
		if cfg.BackendURL == "" {
			cfg.BackendURL = origin
		}
		if cfg.OAuthRedirectURL == "" {
			cfg.OAuthRedirectURL = origin + oauthCallbackPath
		}
	}
	if cfg.FrontendURL == "" {
		cfg.FrontendURL = defaultFrontendURL
	}
	if cfg.BackendURL == "" {
		cfg.BackendURL = defaultBackendURL
	}
	if cfg.OAuthRedirectURL == "" {
		cfg.OAuthRedirectURL = defaultOAuthRedirectURL
	}
}

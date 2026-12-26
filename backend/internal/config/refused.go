package config

import (
	"fmt"
	"sort"
	"strings"
)

// Where an operator reads how to move from the Postgres-era configuration. The
// section is written in SELF-HOSTING.md by the slice that owns that file (#1078);
// this package only names it.
const (
	upgradeSection = "Upgrading from Postgres (v0.10 and earlier)"
	upgradeAnchor  = "#upgrading-from-postgres-v010-and-earlier"
)

// Refused is one pre-rename environment variable (ADR-0060 R10). Boot refuses
// any of them that is set: an old .env must not keep half-working because a
// fallback quietly read the old name.
//
// Exactly one of New and Retired is set. New is the current name the old one was
// renamed to; Retired is why there is no current name.
type Refused struct {
	Old     string
	New     string
	Retired string
	// Note replaces the generic wording for a name whose upgrade needs more than a
	// rename (TRUST_PROXY_HEADERS).
	Note string
}

// refusedNames is the one list of old names. Every name the app read before the
// rename is here, and nowhere else; TestRefusedNames_* hold it against Config's
// env tags. DEMO_RESET_TOKEN is not listed: it went with the demo's reset
// endpoint and is ignored, so a demo that still has the secret set boots.
//
// PORT is not listed either: hosting platforms set it on their own, so refusing
// it would stop Balances booting there. It is ignored; BALANCES_PORT is the name.
var refusedNames = []Refused{
	{Old: "DATABASE_URL", Retired: "the store is a SQLite file now; set BALANCES_DATABASE_PATH to its path"},
	{Old: "DB_MAX_CONNS", Retired: "SQLite has one connection and one writer, so there is no pool to size"},
	{Old: "DB_STATEMENT_TIMEOUT", Retired: "SQLite has no server-side statement timeout; the busy timeout is fixed"},
	{Old: "TRUST_PROXY_HEADERS", New: "BALANCES_TRUSTED_PROXIES", Note: "the boolean never said which proxy to believe. " +
		"Fly: BALANCES_TRUSTED_PROXIES=fly; docker compose with bundled Caddy or a proxy on the same host: the compose default already covers it, so just delete the line; " +
		"your own proxy elsewhere: BALANCES_TRUSTED_PROXIES=<its IP or CIDR>; no proxy: leave it unset"},
	{Old: "LOG_FORMAT", New: "BALANCES_LOG_FORMAT"},
	{Old: "WEB_DIR", New: "BALANCES_WEB_DIR"},
	{Old: "SHUTDOWN_TIMEOUT", New: "BALANCES_SHUTDOWN_TIMEOUT"},
	{Old: "HTTP_READ_TIMEOUT", New: "BALANCES_HTTP_READ_TIMEOUT"},
	{Old: "HTTP_WRITE_TIMEOUT", New: "BALANCES_HTTP_WRITE_TIMEOUT"},
	{Old: "HTTP_IDLE_TIMEOUT", New: "BALANCES_HTTP_IDLE_TIMEOUT"},
	{Old: "GOOGLE_CLIENT_ID", New: "BALANCES_GOOGLE_CLIENT_ID"},
	{Old: "GOOGLE_CLIENT_SECRET", New: "BALANCES_GOOGLE_CLIENT_SECRET"},
	{Old: "OIDC_ISSUER_URL", New: "BALANCES_OIDC_ISSUER_URL"},
	{Old: "AUTH_GOOGLE_ENABLED", New: "BALANCES_AUTH_GOOGLE_ENABLED"},
	{Old: "AUTH_LOCAL_ENABLED", New: "BALANCES_AUTH_LOCAL_ENABLED"},
	{Old: "FOUNDING_DISABLED", New: "BALANCES_FOUNDING_DISABLED"},
	{Old: "DEMO_MODE", New: "BALANCES_DEMO_MODE"},
	{Old: "DEMO_EMAIL", New: "BALANCES_DEMO_EMAIL"},
	{Old: "DEMO_PASSWORD", New: "BALANCES_DEMO_PASSWORD"},
	{Old: "APP_URL", New: "BALANCES_APP_URL"},
	{Old: "OAUTH_REDIRECT_URL", New: "BALANCES_OAUTH_REDIRECT_URL"},
	{Old: "FRONTEND_URL", New: "BALANCES_FRONTEND_URL"},
	{Old: "BACKEND_URL", New: "BALANCES_BACKEND_URL"},
	{Old: "SESSION_TTL", New: "BALANCES_SESSION_TTL"},
	{Old: "COOKIE_SECURE", New: "BALANCES_COOKIE_SECURE"},
	{Old: "TRUSTED_PROXIES", New: "BALANCES_TRUSTED_PROXIES"},
	{Old: "EMAIL_ENABLED", New: "BALANCES_EMAIL_ENABLED"},
	{Old: "SMTP_HOST", New: "BALANCES_SMTP_HOST"},
	{Old: "SMTP_PORT", New: "BALANCES_SMTP_PORT"},
	{Old: "SMTP_USERNAME", New: "BALANCES_SMTP_USERNAME"},
	{Old: "SMTP_PASSWORD", New: "BALANCES_SMTP_PASSWORD"},
	{Old: "EMAIL_FROM_ADDRESS", New: "BALANCES_EMAIL_FROM_ADDRESS"},
	{Old: "DEPLOY_ENV", New: "BALANCES_DEPLOY_ENV"},
}

// refusedPrefixes are whole families that are gone: the Postgres container's own
// settings (POSTGRES_USER, POSTGRES_PASSWORD, POSTGRES_DB, POSTGRES_PORT).
var refusedPrefixes = []struct{ Prefix, Retired string }{
	{"POSTGRES_", "there is no Postgres container any more; the store is one SQLite file"},
}

// RefusedNames is the list, for tests and for tooling that documents it.
func RefusedNames() []Refused { return append([]Refused(nil), refusedNames...) }

// RefuseOldNames returns an error naming every pre-rename variable present in
// environ ("KEY=value" strings, as os.Environ returns them), each with its new
// name or why it is gone, and where the upgrade is written. It returns nil when
// none is set. A variable set to the empty string still counts: the .env that
// sets it is the thing that is out of date.
func RefuseOldNames(environ []string) error {
	set := make(map[string]bool, len(environ))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		set[name] = true
	}

	var lines []string
	for _, r := range refusedNames {
		if !set[r.Old] {
			continue
		}
		switch {
		case r.Note != "":
			lines = append(lines, fmt.Sprintf("%s is no longer read: rename it to %s (%s)", r.Old, r.New, r.Note))
		case r.New != "":
			lines = append(lines, fmt.Sprintf("%s is no longer read: rename it to %s", r.Old, r.New))
		default:
			lines = append(lines, fmt.Sprintf("%s is no longer read: %s", r.Old, r.Retired))
		}
	}
	var prefixed []string
	for name := range set {
		for _, p := range refusedPrefixes {
			if strings.HasPrefix(name, p.Prefix) {
				prefixed = append(prefixed, fmt.Sprintf("%s is no longer read: %s", name, p.Retired))
			}
		}
	}
	sort.Strings(prefixed)
	lines = append(lines, prefixed...)

	if len(lines) == 0 {
		return nil
	}
	return fmt.Errorf("this build reads no pre-rename environment variable (every setting now takes the BALANCES_ prefix):\n  %s\nsee SELF-HOSTING.md, \"%s\" (%s)",
		strings.Join(lines, "\n  "), upgradeSection, upgradeAnchor)
}

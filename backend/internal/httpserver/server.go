package httpserver

import (
	"database/sql"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/kerti/balances-v2/backend/internal/assets"
	"github.com/kerti/balances-v2/backend/internal/auth"
	"github.com/kerti/balances-v2/backend/internal/backup"
	"github.com/kerti/balances-v2/backend/internal/config"
	"github.com/kerti/balances-v2/backend/internal/dbconn"
	"github.com/kerti/balances-v2/backend/internal/fxrates"
	"github.com/kerti/balances-v2/backend/internal/income"
	"github.com/kerti/balances-v2/backend/internal/inflationrates"
	"github.com/kerti/balances-v2/backend/internal/investments"
	"github.com/kerti/balances-v2/backend/internal/liabilities"
	"github.com/kerti/balances-v2/backend/internal/receivables"
	"github.com/kerti/balances-v2/backend/internal/reports"
	"github.com/kerti/balances-v2/backend/internal/tags"
)

type Server struct {
	pool            *sql.DB
	cfg             *config.Config
	authH           *auth.Handlers
	assetsH         *assets.Handlers
	liabilitiesH    *liabilities.Handlers
	receivablesH    *receivables.Handlers
	investmentsH    *investments.Handlers
	incomeH         *income.Handlers
	reportsH        *reports.Handlers
	fxRatesH        *fxrates.Handlers
	inflationRatesH *inflationrates.Handlers
	tagsH           *tags.Handlers
	backupH         *backup.Handlers
	// dbFile is the database file this process opened, taken when the server is
	// built (after the migrations ran, so the file exists). /healthz compares it
	// with what cfg.DatabasePath names now.
	dbFile *dbconn.FileIdentity
	router chi.Router
}

// Handlers bundles the per-domain HTTP handler groups New wires into the
// router. Passing them as one named struct instead of eleven same-shaped
// positional pointer args removes a whole class of silent transposition bugs —
// the old signature let a caller swap, say, assetsH and liabilitiesH with no
// compiler complaint (issue #366). backupH is not a member: New constructs it
// internally from deps it already holds (pool + cfg + Auth), so requiring every
// caller to build it would only duplicate that wiring.
type Handlers struct {
	Auth           *auth.Handlers
	Assets         *assets.Handlers
	Liabilities    *liabilities.Handlers
	Receivables    *receivables.Handlers
	Investments    *investments.Handlers
	Income         *income.Handlers
	Reports        *reports.Handlers
	FxRates        *fxrates.Handlers
	InflationRates *inflationrates.Handlers
	Tags           *tags.Handlers
}

func New(pool *sql.DB, cfg *config.Config, h Handlers) *Server {
	dbFile, err := dbconn.Identify(cfg.DatabasePath)
	if err != nil && cfg.DatabasePath != "" {
		// Not fatal here: /healthz reports 503 for it, which is the honest answer.
		// (An empty path is the route generator's, which serves nothing.)
		slog.Error("identify database file", "err", err)
	}
	s := &Server{
		dbFile:          dbFile,
		pool:            pool,
		cfg:             cfg,
		authH:           h.Auth,
		assetsH:         h.Assets,
		liabilitiesH:    h.Liabilities,
		receivablesH:    h.Receivables,
		investmentsH:    h.Investments,
		incomeH:         h.Income,
		reportsH:        h.Reports,
		fxRatesH:        h.FxRates,
		inflationRatesH: h.InflationRates,
		tagsH:           h.Tags,
		// Backup reads across every table from the shared pool; it needs the pool,
		// the instance URL (stamped into the envelope), and the auth handler to
		// re-issue the caller's session after a restore wipes it and to send the
		// best-effort post-restore notifications (#176).
		backupH: backup.New(pool, cfg.BackendURL, h.Auth, h.Auth, cfg.AuthLocalEnabled, backup.DemoConfig{
			Enabled:    cfg.DemoMode,
			ResetToken: cfg.DemoResetToken,
			Email:      cfg.DemoEmail,
			Password:   cfg.DemoPassword,
		}),
	}
	s.router = s.buildRouter()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.router
}

func (s *Server) buildRouter() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	// No middleware.RealIP: it trusts X-Forwarded-For / X-Real-IP unconditionally,
	// which any client can spoof, and chi deprecated it for this reason
	// (GHSA-3fxj-6jh8-hvhx). A bare self-host has no trusted source for those
	// headers at all. Where a trusted proxy IS known to front every request (Fly,
	// or an operator's own reverse proxy), the BALANCES_TRUSTED_PROXIES-gated extractor in
	// auth.Handlers.clientIP (#363, #755) is the narrow exception — it believes
	// the headers only from a peer inside that list, and is scoped to the
	// login/reset rate-limit key only, not a blanket RealIP swap here.
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(securityHeaders(s.cfg.CookieSecure))
	r.Use(csrfOriginCheck)
	r.Use(s.authH.SessionMiddleware)

	r.Get("/healthz", s.handleHealthz)

	r.Route("/api", func(r chi.Router) {
		s.authH.Mount(r)
		s.assetsH.Mount(r)
		s.liabilitiesH.Mount(r)
		s.receivablesH.Mount(r)
		s.investmentsH.Mount(r)
		s.incomeH.Mount(r)
		s.reportsH.Mount(r)
		s.fxRatesH.Mount(r)
		s.inflationRatesH.Mount(r)
		s.tagsH.Mount(r)
		s.backupH.Mount(r)
	})

	// Single-origin production: serve the built SPA from BALANCES_WEB_DIR alongside /api
	// (ADR-0030). /api and /healthz are matched above, so this catch-all only sees
	// frontend paths. Unset in dev (Vite serves the SPA and proxies /api here).
	if s.cfg.WebDir != "" {
		r.Handle("/*", spaHandler(s.cfg.WebDir))
	}

	return r
}

// spaHandler serves static files from dir, falling back to index.html for any
// path without a matching file so client-side routes (ADR-0025) resolve on a
// refresh or deep link. The within-dir prefix check guards against path
// traversal; client-route misses fall through to index.html rather than
// leaking the error.
//
// One exception: a miss under /assets/ that names a file (has an extension) is
// a genuinely-absent build chunk (Vite emits content-hashed bundles there), not
// a client route. Falling back to index.html would answer 200 text/html for a
// stale .js request — the browser then tries to parse HTML as a module ("Failed
// to fetch dynamically imported module") and a CDN can cache the shell under the
// chunk URL. So a missing /assets/<file>.<ext> gets a clean 404 the client can
// reason about (#190; pairs with the #191 reload-on-chunk-error boundary).
//
// The extension check matters because the app also has *client routes* under
// /assets/ — the Assets section (e.g. /assets/bank-accounts, App.tsx) collides
// with Vite's build-output dir. Those are extensionless, so a hard refresh on
// one must serve the SPA shell, not 404 (#241).
func spaHandler(dir string) http.HandlerFunc {
	root := filepath.Clean(dir)
	fileServer := http.FileServer(http.Dir(root))
	index := filepath.Join(root, "index.html")
	return func(w http.ResponseWriter, r *http.Request) {
		// Everything outside /assets/ keeps its name across deploys — the shell
		// (which names the current hashed chunks), sw.js (which is how an
		// installed PWA notices a new build at all), the manifest, theme-init.js,
		// icons — so a heuristically-cached copy is how "the phone still shows
		// the old app" happens (ADR-0055). no-cache still caches, it just
		// revalidates: a 304 per launch. A client-route fallback under /assets/
		// is the shell too, so it gets the header on its own branch below.
		if !strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "no-cache")
		}
		full := filepath.Join(root, filepath.Clean("/"+r.URL.Path))
		if info, err := os.Stat(full); err == nil && !info.IsDir() &&
			strings.HasPrefix(full, root+string(os.PathSeparator)) {
			fileServer.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/assets/") && path.Ext(r.URL.Path) != "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, r, index)
	}
}

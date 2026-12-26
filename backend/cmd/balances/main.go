package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/kerti/balances-v2/backend/internal/assets"
	"github.com/kerti/balances-v2/backend/internal/auth"
	"github.com/kerti/balances-v2/backend/internal/backup"
	"github.com/kerti/balances-v2/backend/internal/config"
	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbconn"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/dbtx"
	"github.com/kerti/balances-v2/backend/internal/email"
	"github.com/kerti/balances-v2/backend/internal/fxrates"
	"github.com/kerti/balances-v2/backend/internal/httpserver"
	"github.com/kerti/balances-v2/backend/internal/income"
	"github.com/kerti/balances-v2/backend/internal/inflationrates"
	"github.com/kerti/balances-v2/backend/internal/investments"
	"github.com/kerti/balances-v2/backend/internal/liabilities"
	"github.com/kerti/balances-v2/backend/internal/migrations"
	"github.com/kerti/balances-v2/backend/internal/receivables"
	"github.com/kerti/balances-v2/backend/internal/repo"
	"github.com/kerti/balances-v2/backend/internal/reports"
	"github.com/kerti/balances-v2/backend/internal/tags"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "serve":
		if err := serveCmd(); err != nil {
			slog.Error("server stopped", "err", err)
			os.Exit(1)
		}
	case "migrate":
		if err := migrateCmd(os.Args[2:]); err != nil {
			slog.Error("migrate failed", "err", err)
			os.Exit(1)
		}
	case "reset-password":
		if err := resetPasswordCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "reset-password:", err)
			os.Exit(1)
		}
	case "seed-e2e":
		if err := seedE2ECmd(); err != nil {
			fmt.Fprintln(os.Stderr, "seed-e2e failed:", err)
			os.Exit(1)
		}
	case "session-token":
		if err := sessionTokenCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "session-token:", err)
			os.Exit(1)
		}
	case "healthcheck":
		if err := healthcheckCmd(); err != nil {
			fmt.Fprintln(os.Stderr, "healthcheck:", err)
			os.Exit(1)
		}
	case "mock-oidc":
		if err := mockOIDCCmd(); err != nil {
			fmt.Fprintln(os.Stderr, "mock-oidc failed:", err)
			os.Exit(1)
		}
	default:
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: balances <command> [args]")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "commands:")
	fmt.Fprintln(os.Stderr, "  serve              run the HTTP server")
	fmt.Fprintln(os.Stderr, "  migrate up         apply all pending migrations")
	fmt.Fprintln(os.Stderr, "  migrate up-by-one  apply the next migration")
	fmt.Fprintln(os.Stderr, "  migrate down       roll back one migration")
	fmt.Fprintln(os.Stderr, "  migrate status     show migration status")
	fmt.Fprintln(os.Stderr, "  migrate version    show current revision")
	fmt.Fprintln(os.Stderr, "  reset-password <email>  mint a one-time set-password link for a local account")
	fmt.Fprintln(os.Stderr, "  seed-e2e           reset the balances_e2e.db file with Playwright fixtures")
	fmt.Fprintln(os.Stderr, "  session-token <email>  mint a session and print its bearer token (dev/curl only)")
	fmt.Fprintln(os.Stderr, "  healthcheck        probe this host's /healthz on BALANCES_PORT; exit 0 only on 200 (the image's HEALTHCHECK)")
	fmt.Fprintln(os.Stderr, "  mock-oidc          run the E2E fake OIDC provider (ADR-0024)")
}

func serveCmd() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	slog.SetDefault(newLogger(cfg))

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	return serve(ctx, cfg, demoUptime)
}

// demoUptime is how long a demo serves before it exits 0 (ADR-0060 R6): Fly
// leaves such a machine stopped and the next request starts a fresh one, so no
// demo state outlives it.
const demoUptime = time.Hour

// serve runs the HTTP server until ctx ends (a signal) or, on the demo, until
// uptime has passed since it started listening.
func serve(ctx context.Context, cfg *config.Config, uptime time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	pool, err := openDatabase(ctx, cfg.DatabasePath)
	if err != nil {
		return err
	}
	defer func() { _ = pool.Close() }()

	// Before anything serves or writes: the demo seeds its empty database, and
	// refuses one that is not its own.
	if cfg.DemoMode {
		if err := backup.PrepareDemo(ctx, pool, cfg.DemoEmail, cfg.DemoPassword); err != nil {
			return err
		}
	}

	queries := dbtx.NewQueries(pool)

	// BALANCES_EMAIL_ENABLED=false (ADR-0037, self-host) wires a no-op Mailer and skips
	// SMTP construction entirely, so the app boots with no SMTP config set.
	// Invitations fall back to the "copy invite link" UI affordance (the create
	// endpoint still returns the AcceptURL); welcome/restore mails no-op cleanly.
	var mailer email.Mailer
	if cfg.EmailEnabled {
		smtpMailer, err := email.NewSMTPMailer(email.SMTPConfig{
			Host:     cfg.SMTPHost,
			Port:     cfg.SMTPPort,
			Username: cfg.SMTPUsername,
			Password: cfg.SMTPPassword,
			From:     cfg.EmailFromAddress,
		})
		if err != nil {
			return fmt.Errorf("mailer: %w", err)
		}
		mailer = smtpMailer
	} else {
		slog.Info("BALANCES_EMAIL_ENABLED=false: outbound email disabled; invitations rely on the copy-link fallback")
		mailer = email.NewNoopMailer()
	}

	// Google config is only consulted when BALANCES_AUTH_GOOGLE_ENABLED is true; auth.New
	// constructs no OAuth client (and makes no OIDC discovery call) otherwise, so
	// a local-only self-host needs no Google credentials (ADR-0039).
	authCfg := auth.Config{
		GoogleEnabled:    cfg.AuthGoogleEnabled,
		LocalEnabled:     cfg.AuthLocalEnabled,
		EmailEnabled:     cfg.EmailEnabled,
		FoundingDisabled: cfg.FoundingDisabled,
		DemoMode:         cfg.DemoMode,
		DemoEmail:        cfg.DemoEmail,
		DemoPassword:     cfg.DemoPassword,
		Pool:             pool,
		SessionTTL:       cfg.SessionTTL,
		CookieSecure:     cfg.CookieSecure,
		FrontendURL:      cfg.FrontendURL,
		BackendURL:       cfg.BackendURL,
		EmailFrom:        cfg.EmailFromAddress,
		Mailer:           mailer,
		TrustedProxies:   cfg.TrustedProxies,
	}
	if cfg.AuthGoogleEnabled {
		authCfg.Google = auth.GoogleConfig{
			ClientID:     cfg.GoogleClientID,
			ClientSecret: cfg.GoogleClientSecret,
			RedirectURL:  cfg.OAuthRedirectURL,
			IssuerURL:    cfg.OIDCIssuerURL,
		}
	}
	authH, err := auth.New(ctx, queries, authCfg)
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	go authH.StartHousekeeping(ctx, sessionHousekeepingInterval)

	assetRepo := repo.NewAssetRepo(pool)
	assetsH := assets.New(assetRepo)

	liabilityRepo := repo.NewLiabilityRepo(pool)
	liabilitiesH := liabilities.New(liabilityRepo)

	receivableRepo := repo.NewReceivableRepo(pool)
	receivablesH := receivables.New(receivableRepo)

	investmentRepo := repo.NewInvestmentRepo(pool)
	investmentsH := investments.New(investmentRepo)

	incomeRepo := repo.NewIncomeRepo(pool)
	incomeH := income.New(incomeRepo)

	reportRepo := repo.NewMonthlyReportRepo(pool)
	reportsH := reports.New(reportRepo)

	fxRateRepo := repo.NewFxRateRepo(pool)
	fxRatesH := fxrates.New(fxRateRepo)

	inflationRateRepo := repo.NewInflationRateRepo(pool)
	inflationRatesH := inflationrates.New(inflationRateRepo)

	tagRepo := repo.NewTagRepo(pool)
	tagsH := tags.New(tagRepo, reportRepo)

	srv := httpserver.New(pool, cfg, httpserver.Handlers{
		Auth:           authH,
		Assets:         assetsH,
		Liabilities:    liabilitiesH,
		Receivables:    receivablesH,
		Investments:    investmentsH,
		Income:         incomeH,
		Reports:        reportsH,
		FxRates:        fxRatesH,
		InflationRates: inflationRatesH,
		Tags:           tagsH,
	})

	httpSrv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
	}

	slog.Info("server starting", "addr", httpSrv.Addr)

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	// A nil channel never fires: only the demo has a lifetime.
	var expired <-chan time.Time
	if cfg.DemoMode {
		expired = time.After(uptime)
	}

	select {
	case <-ctx.Done():
		slog.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	case <-expired:
		slog.Info("demo uptime reached: shutting down, the next start is a fresh demo", "uptime", uptime)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		// Always nil: a non-zero exit would have Fly restart the machine instead
		// of leaving it stopped.
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			slog.Warn("demo restart: closing requests still running", "err", err)
			_ = httpSrv.Close()
		}
		return nil
	case err := <-errCh:
		return err
	}
}

// sessionHousekeepingInterval is how often auth.Handlers.StartHousekeeping
// sweeps expired sessions/handshakes/reset-tokens and evicts the login
// rate-limiter's stale entries (#360). Hourly is frequent enough to bound
// unbounded growth without adding meaningful DB load.
const sessionHousekeepingInterval = 1 * time.Hour

// openDatabase is the one way every command opens the file (ADR-0060 R4): the
// directory must be writable, the pragmas ride in the DSN, there is one
// connection, and every pending migration is applied before anything else
// touches it (serve's auto-migrate; goose up is idempotent).
func openDatabase(ctx context.Context, path string) (*sql.DB, error) {
	if err := dbconn.CheckWritable(path); err != nil {
		return nil, err
	}
	pool, err := dbconn.Open(path)
	if err != nil {
		return nil, err
	}
	if err := migrations.Up(ctx, pool); err != nil {
		_ = pool.Close()
		return nil, err
	}
	return pool, nil
}

// openExistingDatabase is for the maintenance commands (reset-password,
// session-token): they act on a database that a server already created, so a
// missing file is a wrong path, never a fresh install. It refuses instead of
// creating and migrating an empty database beside the real one, and it never
// migrates: a newer CLI binary must not move the schema under a running server.
func openExistingDatabase(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no database at %s: check BALANCES_DATABASE_PATH", path)
		}
		return nil, fmt.Errorf("database at %s: %w", path, err)
	}
	return dbconn.Open(path)
}

func migrateCmd(args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	slog.SetDefault(newLogger(cfg))

	if len(args) == 0 {
		args = []string{"status"}
	}

	if err := dbconn.CheckWritable(cfg.DatabasePath); err != nil {
		return err
	}
	dbConn, err := dbconn.Open(cfg.DatabasePath)
	if err != nil {
		return err
	}
	defer func() { _ = dbConn.Close() }()

	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		return fmt.Errorf("set dialect: %w", err)
	}

	cmd := args[0]
	var rest []string
	if len(args) > 1 {
		rest = args[1:]
	}

	return goose.RunContext(context.Background(), cmd, dbConn, ".", rest...)
}

// e2eDatabaseFile is the only database file seed-e2e will touch. The seed
// empties every application table, so a guard against running it anywhere else
// (notably the dev database) is load-bearing, not cosmetic. The guard is the
// file's name: a path whose last element is anything else is refused. See
// ADR-0024.
const e2eDatabaseFile = "balances_e2e.db"

// e2eSessionID is the fixed session cookie value Playwright injects via
// context.addCookies({name:'session', value:e2eSessionID}). It is deterministic
// rather than a random opaque token because it only ever exists in the
// balances_e2e database — never production — so global-setup can rely on a
// constant instead of parsing it back out. We still print it (see below) to
// honour the ADR-0024 contract. The seeded row stores HashToken(e2eSessionID)
// (#361, sessions are hashed at rest); this constant stays the plaintext
// cookie value, matched by SessionMiddleware hashing it on lookup.
const e2eSessionID = "e2e-session-alice"

// Alice's fixture identity is shared between seed-e2e (which inserts the user
// with this google_sub) and mock-oidc (which issues an id_token carrying it).
// They MUST agree: the login-flow E2E test signs in via mock-oidc and expects
// to land as the *seeded* Alice, which only happens if GetUserByGoogleSub finds
// a row with this exact sub.
const (
	e2eAliceGoogleSub = "e2e-alice"
	e2eAliceEmail     = "alice@example.com"
	e2eAliceName      = "Alice"
	// e2eAlicePictureURL points at the 1x1 PNG mock-oidc serves at /avatar.png
	// (see mockoidc.go). Mock-oidc includes this as the `picture` claim in the
	// id_token, so the real OAuth callback runs SetUserPicture against Alice and
	// the UserAvatar component can load a real image instead of falling back to
	// initials. Local URL so the browser can actually fetch it offline.
	e2eAlicePictureURL = "http://localhost:16718/avatar.png"
)

// seedE2ECmd resets the dedicated balances_e2e.db file to a known fixture:
// one household with two users (Alice + Bob) and an active session for Alice.
// It bypasses Google OAuth entirely — the resulting session is a real session
// row that SessionMiddleware will accept, so Playwright authenticates by
// injecting the cookie instead of driving the IdP. See ADR-0024.
func seedE2ECmd() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	if err := checkE2EPath(cfg.DatabasePath); err != nil {
		return err
	}

	ctx := context.Background()

	// Migrating first lets an empty file self-populate, mirroring serve's
	// auto-migrate behaviour.
	pool, err := openDatabase(ctx, cfg.DatabasePath)
	if err != nil {
		return err
	}
	defer func() { _ = pool.Close() }()

	if err := truncateAppTables(ctx, pool); err != nil {
		return fmt.Errorf("truncate: %w", err)
	}

	q := dbtx.NewQueries(pool)
	now := dbtx.Timestamp(time.Now())

	household, err := q.CreateHousehold(ctx, db.CreateHouseholdParams{
		DisplayName:       "E2E Household",
		ReportingCurrency: "IDR",
		NewID:             uuid.New(),
		Now:               now,
	})
	if err != nil {
		return fmt.Errorf("create household: %w", err)
	}

	alice, err := q.CreateUser(ctx, db.CreateUserParams{
		HouseholdID: household.ID,
		DisplayName: e2eAliceName,
		Email:       e2eAliceEmail,
		GoogleSub:   e2eAliceGoogleSub,
		// Pin to en-GB so Playwright specs that assert against the English UI
		// don't drift if the runner's navigator.language ever changes. Specs
		// that need to exercise the ID locale should switch via the Settings
		// UI within the test rather than mutating the seed.
		Locale:    "en-GB",
		TimeZone:  "Asia/Jakarta",
		CreatedBy: nil,
		NewID:     uuid.New(),
		Now:       now,
	})
	if err != nil {
		return fmt.Errorf("create user alice: %w", err)
	}

	if _, err := q.CreateUser(ctx, db.CreateUserParams{
		HouseholdID: household.ID,
		DisplayName: "Bob",
		Email:       "bob@example.com",
		GoogleSub:   "e2e-bob",
		Locale:      "en-GB",
		TimeZone:    "Asia/Jakarta",
		CreatedBy:   nil,
		NewID:       uuid.New(),
		Now:         now,
	}); err != nil {
		return fmt.Errorf("create user bob: %w", err)
	}

	// Carol is a DORMANT member (ADR-0039/#283): a local user with neither a
	// google_sub nor a local_credentials row — the state a local member lands in
	// after a backup→restore. She gives the founder-assisted reactivation e2e a
	// real target to bring back in (local-reactivation.spec.ts). created_by is
	// Alice, so she reads as an invited member, not a founder.
	if _, err := q.CreateLocalUser(ctx, db.CreateLocalUserParams{
		HouseholdID: household.ID,
		DisplayName: "Carol",
		Email:       "carol@example.com",
		Locale:      "en-GB",
		TimeZone:    "Asia/Jakarta",
		CreatedBy:   &alice.ID,
		NewID:       uuid.New(),
		Now:         now,
	}); err != nil {
		return fmt.Errorf("create user carol: %w", err)
	}

	userAgent := "e2e"
	if _, err := q.CreateSession(ctx, db.CreateSessionParams{
		ID:        auth.HashToken(e2eSessionID),
		UserID:    alice.ID,
		ExpiresAt: dbtime.NewInstant(time.Now().Add(cfg.SessionTTL)),
		UserAgent: &userAgent,
		Now:       now,
	}); err != nil {
		return fmt.Errorf("create session: %w", err)
	}

	fmt.Fprintf(os.Stderr, "seeded %s: household=%s, users Alice (%s) + Bob + Carol (dormant), active session for Alice\n",
		e2eDatabaseFile, household.ID, alice.ID)
	// Sole stdout line, machine-readable for Playwright global-setup.
	fmt.Printf("SESSION_ID=%s\n", e2eSessionID)
	return nil
}

// checkE2EPath refuses any database path that is not the end-to-end file.
func checkE2EPath(path string) error {
	if base := filepath.Base(path); base != e2eDatabaseFile {
		return fmt.Errorf("refusing to seed: BALANCES_DATABASE_PATH names %q, expected a file called %q", base, e2eDatabaseFile)
	}
	return nil
}

// truncateAppTables empties every application table except goose's bookkeeping.
// The table list comes from sqlite_schema so new migrations are covered
// automatically. Foreign keys are checked at COMMIT (defer_foreign_keys), because
// the households<->users cycle has no delete order that satisfies it row by row;
// once every table is empty the commit is clean.
func truncateAppTables(ctx context.Context, pool *sql.DB) error {
	rows, err := pool.QueryContext(ctx, `
		SELECT name FROM sqlite_schema
		WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' AND name <> 'goose_db_version'`)
	if err != nil {
		return fmt.Errorf("list tables: %w", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan table name: %w", err)
		}
		tables = append(tables, name)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate tables: %w", err)
	}

	_, tx, err := dbtx.Begin(ctx, pool, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "PRAGMA defer_foreign_keys = ON"); err != nil {
		return fmt.Errorf("defer foreign keys: %w", err)
	}
	for _, name := range tables {
		if _, err := tx.ExecContext(ctx, `DELETE FROM "`+name+`"`); err != nil {
			return fmt.Errorf("empty %s: %w", name, err)
		}
	}
	return tx.Commit()
}

func newLogger(cfg *config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{
		AddSource: true,
		Level:     slog.LevelInfo,
	}
	var handler slog.Handler
	if cfg.LogFormat == "json" {
		handler = slog.NewJSONHandler(os.Stdout, opts)
	} else {
		handler = slog.NewTextHandler(os.Stdout, opts)
	}
	return slog.New(handler)
}

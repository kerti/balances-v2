import { defineConfig, devices } from "@playwright/test";

// The e2e backend must run against the e2e file `make e2e` seeded, never a default
// path: an unset variable would silently fall back to ./balances.db.
function e2eDatabasePath(): string {
  const p = process.env.BALANCES_E2E_DATABASE_PATH;
  if (!p) {
    throw new Error("BALANCES_E2E_DATABASE_PATH is not set: run the e2e suite through `make e2e`");
  }
  return p;
}

// E2E against a dedicated balances_e2e backend (port 16712) + a dedicated vite
// instance (port 16713) so the developer's 16710/16711 dev servers are never
// touched. Auth is injected as a session cookie via storageState (global
// setup) rather than driving Google OAuth — see ADR-0024. The DB is seeded by
// `make e2e` before Playwright launches, so the backend's auto-migrate is a
// no-op and there is no migration race. Entry point is `make e2e`.
const E2E_BACKEND_PORT = 16712;
const E2E_FRONTEND_PORT = 16713;
// The fake OIDC provider (cmd/balances mock-oidc) that `make e2e` launches
// before Playwright boots the backend. Defaults here mirror mock-oidc's own
// defaults; the backend discovers it at boot via BALANCES_OIDC_ISSUER_URL. See ADR-0024.
const E2E_OIDC_ISSUER = "http://localhost:16718";
const E2E_OIDC_CLIENT_ID = "e2e-client";
const E2E_OIDC_CLIENT_SECRET = "e2e-secret";

export default defineConfig({
  testDir: "./e2e",
  // Single household, single shared DB: tests must not run concurrently. The
  // path to parallelism (per-worker Household isolation, and its trigger) is
  // recorded in ADR-0047 — no change until the suite roughly doubles.
  fullyParallel: false,
  workers: 1,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? "github" : "list",
  globalSetup: "./e2e/global-setup.ts",
  use: {
    baseURL: `http://localhost:${E2E_FRONTEND_PORT}`,
    storageState: "e2e/.auth/state.json",
    trace: "on-first-retry",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
  webServer: [
    {
      // `make e2e` passes the binary it already built for seeding; a bare
      // `npm run test:e2e` falls back to compiling via `go run`.
      command: process.env.BALANCES_E2E_BACKEND_BIN
        ? `${process.env.BALANCES_E2E_BACKEND_BIN} serve`
        : "go run ./cmd/balances serve",
      cwd: "../backend",
      env: {
        BALANCES_PORT: String(E2E_BACKEND_PORT),
        // Set by `make e2e`; the seed step has already migrated this DB.
        BALANCES_DATABASE_PATH: e2eDatabasePath(),
        // Point auth at the local mock-oidc instead of accounts.google.com, so
        // boot-time OIDC discovery and the login flow stay offline. These keys
        // override any .env values (Playwright merges process.env then this).
        BALANCES_OIDC_ISSUER_URL: E2E_OIDC_ISSUER,
        BALANCES_GOOGLE_CLIENT_ID: E2E_OIDC_CLIENT_ID,
        BALANCES_GOOGLE_CLIENT_SECRET: E2E_OIDC_CLIENT_SECRET,
        // Callback comes back to the backend directly; the backend then sets the
        // session cookie (host-scoped 'localhost', shared across ports) and
        // redirects to the e2e frontend — mirroring the real dev wiring.
        BALANCES_OAUTH_REDIRECT_URL: `http://localhost:${E2E_BACKEND_PORT}/api/auth/google/callback`,
        BALANCES_FRONTEND_URL: `http://localhost:${E2E_FRONTEND_PORT}`,
        // Enable local password auth alongside Google (ADR-0039) so the
        // local-auth @smoke spec can register a founder and sign back in.
        BALANCES_AUTH_LOCAL_ENABLED: "true",
      },
      url: `http://localhost:${E2E_BACKEND_PORT}/healthz`,
      reuseExistingServer: !process.env.CI,
      timeout: 120_000,
    },
    {
      // --bypass-lock: Vite 8.4.1 refuses a second dev server per project, but
      // this one is meant to run beside the developer's own, on its own port.
      command: `npm run dev -- --port ${E2E_FRONTEND_PORT} --strictPort --bypass-lock`,
      env: { BALANCES_API_PROXY_TARGET: `http://localhost:${E2E_BACKEND_PORT}` },
      url: `http://localhost:${E2E_FRONTEND_PORT}`,
      reuseExistingServer: !process.env.CI,
      timeout: 120_000,
    },
  ],
});

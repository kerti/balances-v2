.PHONY: help brand up down logs ps backend-run backend-build backend-test backend-migrate-up backend-migrate-down backend-migrate-status backend-tidy backend-sqlc backend-sqlc-check backend-gen-ts-types backend-gen-ts-types-check licenses licenses-check frontend-install frontend-dev frontend-build backend-stop backend-restart frontend-stop frontend-restart restart servers-status e2e-build e2e-seed e2e-backend e2e-mock-oidc e2e e2e-ci upgrade-contract preview preview-stop preview-reset start-task check qa-matrix qa-strict qa-gaps session-token hooks-install setup

# `make` with no target prints help.
.DEFAULT_GOAL := help

-include .env
# Every setting the app reads carries the BALANCES_ prefix (ADR-0060 R10); .env is
# exported to every recipe below.
# Dev backend port (port grid: Uruni ADR-052): Vite holds 16710 in dev and proxies /api here.
BALANCES_PORT ?= 16711
# The dev database is one SQLite file at the repo root (gitignored), opened by every
# recipe that runs the backend; a developer's .env can point it elsewhere. The e2e,
# preview and upgrade databases are their own files, never this one.
BALANCES_DATABASE_PATH ?= $(CURDIR)/balances.db
export

# Dev scaffolding (mailpit only: the database is a file) lives in
# docker-compose.dev.yml; the repo-root docker-compose.yml is the operator
# self-host stack (ADR-0037).
DEV_COMPOSE := docker-compose.dev.yml

# Pin the compose project name so mailpit's container name is deterministic
# regardless of the clone directory name (issue #369).
COMPOSE_PROJECT_NAME := balances-v2

# Background dev-server logs. tail -f to follow.
BACKEND_LOG  := /tmp/balances-backend.log
FRONTEND_LOG := /tmp/balances-frontend.log

# Port the backend serves on (matches config default); used by the readiness
# poll in `backend-restart`. Override by setting BALANCES_PORT in .env.
BACKEND_PORT := $(BALANCES_PORT)

# E2E (ADR-0024): a dedicated SQLite file, plus the backend pointed at it. The file
# must be named balances_e2e.db: seed-e2e empties every table and refuses any other
# name, so it cannot be aimed at the dev database. Each clone gets its own file.
E2E_DIR      := $(CURDIR)/.e2e
E2E_DB       := balances_e2e.db
E2E_BIN      := /tmp/balances-e2e
E2E_DATABASE_PATH := $(E2E_DIR)/$(E2E_DB)

# Upgrade contract (#368/#229): a throwaway database file, recreated empty each
# run, that the previous release tag's binary migrates first and HEAD's binary
# migrates on top of — never the dev DB. UPGRADE_PORT keeps the boot check off
# the dev ports. The script skips itself until a release tag is a SQLite build.
UPGRADE_DIR  := $(CURDIR)/.upgrade
UPGRADE_DATABASE_PATH := $(UPGRADE_DIR)/balances_upgrade.db
UPGRADE_PORT := 16715

# Preview (#1032): the release build, locally, on grid role 4. Its own database
# file (kept between runs; `preview-reset` deletes it), never dev or e2e.
PREVIEW_PORT := 16714
PREVIEW_URL  ?= http://localhost:$(PREVIEW_PORT)
PREVIEW_DIR  := $(CURDIR)/.preview
PREVIEW_DATABASE_PATH := $(PREVIEW_DIR)/balances_preview.db
PREVIEW_BIN  := /tmp/balances-preview
PREVIEW_PID  := /tmp/balances-preview.pid
PREVIEW_LOG  := /tmp/balances-preview.log
PREVIEW_VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

help:
	@echo "balances-v2 — make targets (run 'make <target>')"
	@echo ""
	@echo "Docker (compose stack):"
	@echo "  up                      start the dev stack (mailpit) in the background"
	@echo "  down                    stop the stack"
	@echo "  logs                    follow compose logs"
	@echo "  ps                      show compose service status"
	@echo ""
	@echo "Backend (Go):"
	@echo "  backend-run             run the backend in the foreground"
	@echo "  backend-build           build the backend binary to backend/bin/balances"
	@echo "  backend-test            run all Go tests"
	@echo "  backend-migrate-up      apply pending DB migrations"
	@echo "  backend-migrate-down    roll back the last DB migration"
	@echo "  backend-migrate-status  show migration status"
	@echo "  backend-tidy            go mod tidy"
	@echo "  backend-sqlc            regenerate sqlc code (pinned in backend/tools/sqlc.mod)"
	@echo "  backend-sqlc-check      CI gate: fail if internal/db differs from a fresh sqlc generate"
	@echo "  backend-gen-ts-types    regenerate frontend/src/api/generated.types.ts"
	@echo "  backend-gen-ts-types-check  CI gate: fail if generated.types.ts is stale"
	@echo ""
	@echo "Frontend (Vite/React):"
	@echo "  frontend-install        npm install"
	@echo "  frontend-dev            run the vite dev server in the foreground"
	@echo "  frontend-build          production build"
	@echo ""
	@echo "Release artifacts / licensing (issue #345):"
	@echo "  licenses                regenerate THIRD-PARTY-NOTICES from Go + npm deps + fonts"
	@echo "  licenses-check          CI gate: fail if THIRD-PARTY-NOTICES is stale"
	@echo "  brand                   regenerate the brand assets and fan them out to the app"
	@echo ""
	@echo "Background dev servers (see issue #30):"
	@echo "  backend-restart         restart the background backend (logs: $(BACKEND_LOG))"
	@echo "  backend-stop            stop the background backend"
	@echo "  frontend-restart        restart the background frontend (logs: $(FRONTEND_LOG))"
	@echo "  frontend-stop           stop the background frontend"
	@echo "  restart                 restart both background servers"
	@echo "  servers-status          show which dev servers are running"
	@echo ""
	@echo "E2E (Playwright; ADR-0024):"
	@echo "  e2e                     full run — seed the e2e database file, start mock OIDC, run suite"
	@echo "  e2e-ci                  the same run, as CI invokes it"
	@echo "  e2e-build               build the shared e2e backend binary ($(E2E_BIN))"
	@echo "  e2e-seed                migrate + reset the e2e database file to the fixture"
	@echo "  e2e-backend             run the backend against the e2e database file (foreground)"
	@echo "  upgrade-contract        migrate prev release tag -> HEAD on a throwaway DB + boot check (#368; skips until a tag is a SQLite build)"
	@echo "  e2e-mock-oidc           run the fake OIDC provider (foreground, :16718)"
	@echo ""
	@echo "Release build, locally (#1032):"
	@echo "  preview                 build the release binary + SPA, serve on :$(PREVIEW_PORT) in the background (log: $(PREVIEW_LOG))"
	@echo "  preview-stop            stop the preview"
	@echo "  preview-reset           stop the preview and delete its database file"
	@echo ""
	@echo "Workflow helpers (terse output; see docs/agents/dev.md):"
	@echo "  start-task              pre-flight: clean tree? GitHub access? then sync main"
	@echo "  check                   pre-push gate: lint + tests, pass/fail only (logs in /tmp)"
	@echo "  qa-matrix               regenerate docs/qa/coverage/ from invariant annotations"
	@echo "  qa-strict               CI gate: fail if any invariant lacks per-PR coverage"
	@echo "  qa-gaps                 list within-zone test files that carry no covers: annotation"
	@echo "  session-token EMAIL=... mint a session token for that user, for curl smoke tests"
	@echo "  hooks-install           enable the pre-commit pii-guard (run once per clone)"
	@echo "  setup                   first-clone entry point: hooks-install + frontend-install + seed .env"

up:
	docker compose -f $(DEV_COMPOSE) up -d

down:
	docker compose -f $(DEV_COMPOSE) down

logs:
	docker compose -f $(DEV_COMPOSE) logs -f

ps:
	docker compose -f $(DEV_COMPOSE) ps

backend-run:
	( cd backend && go run ./cmd/balances serve )

backend-build:
	( cd backend && go build -o bin/balances ./cmd/balances )

backend-test:
	( cd backend && go test ./... )

backend-migrate-up:
	( cd backend && go run ./cmd/balances migrate up )

backend-migrate-down:
	( cd backend && go run ./cmd/balances migrate down )

backend-migrate-status:
	( cd backend && go run ./cmd/balances migrate status )

backend-tidy:
	( cd backend && go mod tidy )

# sqlc is pinned in its own tool modfile (backend/tools/sqlc.mod, #668) so its
# ~36 transitive deps (incl. the cgo pg_query_go parser) stay out of the app's
# go.mod. Upgrade with:
#   cd backend && go get -modfile=tools/sqlc.mod -tool github.com/sqlc-dev/sqlc/cmd/sqlc@vX.Y.Z
# then `make backend-sqlc` and commit the regenerated internal/db with it.
SQLC := go tool -modfile=tools/sqlc.mod sqlc

backend-sqlc:
	( cd backend && $(SQLC) generate )

# The CI gate: fails if internal/db differs from what the pinned sqlc would
# generate (a hand edit, or a regen with another version). `sqlc diff` compares
# in memory, so nothing is written or repaired.
backend-sqlc-check:
	( cd backend && $(SQLC) diff )

# Regenerate frontend/src/api/generated.types.ts, the structural (field
# names + nullability) mirror of the sqlc/repo wire-facing Go structs. Run
# after a migration/sqlc regen changes one of those structs — see
# backend/tools/gen-ts-types and frontend/src/api/types.ts's header (issue
# #365).
backend-gen-ts-types:
	( cd backend && go run ./tools/gen-ts-types )

# The CI gate: fails if generated.types.ts is stale relative to the Go
# source, without rewriting it.
backend-gen-ts-types-check:
	( cd backend && go run ./tools/gen-ts-types -check )

# Regenerate docs/api-routes.md, the flat inventory of every backend HTTP
# route. Walked from the live chi router (not the source), so it can't drift.
# Run after adding/removing/renaming a route in any handler's Mount. See
# backend/tools/gen-routes and issue #370.
api-routes:
	( cd backend && go run ./tools/gen-routes )

# The CI gate: fails if docs/api-routes.md is stale relative to the router,
# without rewriting it.
api-routes-check:
	( cd backend && go run ./tools/gen-routes -check )

# Regenerate THIRD-PARTY-NOTICES — the aggregated license/copyright texts for
# everything that ships in a release artifact (GHCR image + SPA bundle):
# go-licenses over the linked Go module graph, generate-license-file over the
# production npm deps, and the curated font OFL texts in frontend/licenses/.
# Run after any dependency change. Needs frontend deps installed (make
# frontend-install) and network on first run (fetches the pinned tools). See
# scripts/gen-third-party-notices.sh and issue #345.
licenses:
	@bash scripts/gen-third-party-notices.sh

# Regenerate the brand asset set from docs/brand/gen.py and fan it out to the
# three places the app reads it from — the SPA's bundled imports, the served
# favicon, and the email header raster. Hand-copying those was how the pre-
# rebrand set drifted (docs/brand/svg and frontend/src/assets/brand held
# separately-edited copies of the same files). Needs fontTools; the PNG steps
# additionally need rsvg-convert and are skipped with a warning without it.
brand:
	@python3 docs/brand/gen.py
	@cp docs/brand/svg/glyph-light.svg docs/brand/svg/glyph-dark.svg \
	    docs/brand/svg/wordmark-light.svg docs/brand/svg/wordmark-dark.svg \
	    frontend/src/assets/brand/
	@cp docs/brand/svg/favicon.svg frontend/public/favicon.svg
	@if command -v rsvg-convert >/dev/null 2>&1; then \
	  rsvg-convert -w 280 docs/brand/svg/wordmark-light.svg -o frontend/public/brand/email-logo.png; \
	  rsvg-convert -w 2560 -h 1280 docs/brand/social-card.svg -o docs/brand/social-card.png; \
	  mkdir -p frontend/public/icons; \
	  rsvg-convert -w 192 -h 192 docs/brand/svg/icon-plated.svg -o frontend/public/icons/icon-192.png; \
	  rsvg-convert -w 512 -h 512 docs/brand/svg/icon-plated.svg -o frontend/public/icons/icon-512.png; \
	  rsvg-convert -w 512 -h 512 docs/brand/svg/icon-fullbleed.svg -o frontend/public/icons/icon-maskable-512.png; \
	  rsvg-convert -w 180 -h 180 docs/brand/svg/icon-fullbleed.svg -o frontend/public/icons/apple-touch-icon.png; \
	  echo "✓ brand assets + rasters regenerated"; \
	else \
	  echo "⚠ rsvg-convert not found — SVGs regenerated, email-logo.png and social-card.png left stale" >&2; \
	fi
	@echo "  note: social-card.png must be uploaded by hand (repo Settings → Social preview)"

# The CI gate (also in `make check`): fails if THIRD-PARTY-NOTICES is stale
# relative to the current dependencies, without rewriting it. Mirrors the
# api-routes / gen-ts-types freshness gates.
licenses-check:
	@tmp=$$(mktemp); \
	bash scripts/gen-third-party-notices.sh $$tmp >/dev/null; \
	if ! diff -q THIRD-PARTY-NOTICES $$tmp >/dev/null 2>&1; then \
	  echo "✗ THIRD-PARTY-NOTICES is stale — run 'make licenses' and commit the result" >&2; \
	  diff THIRD-PARTY-NOTICES $$tmp | head -40 >&2; \
	  rm -f $$tmp; exit 1; \
	fi; \
	rm -f $$tmp

frontend-install:
	( cd frontend && npm install )

frontend-dev:
	( cd frontend && npm run dev )

frontend-build:
	( cd frontend && npm run build )

# ----- background dev servers ---------------------------------------------
# `make restart` kills any running backend + frontend dev processes and
# starts fresh ones in the background, redirecting output to log files.
# Useful after schema/migration changes (backend re-runs goose on serve)
# or when iterating on env vars. Per-side variants exist for partial
# restarts; `servers-status` shows what's running.
#
# Stops wait for the process to actually exit (SIGTERM → graceful shutdown,
# bounded by SHUTDOWN_TIMEOUT, then SIGKILL escalation) and starts poll for
# real readiness (backend /healthz; vite's "Local:" line) instead of a blind
# `sleep` — both servers come up in well under a second, so fixed sleeps were
# pure dead time. See issue #30.
#
# Starts fail loud (issue #181): the poll loops exit non-zero if the process
# dies (compile error, panic, port already bound) or never signals readiness
# within the timeout, printing the tail of the log to stderr. A failed
# `backend-restart` short-circuits the `restart` chain, so frontend isn't
# restarted on a backend that never came up.

backend-stop:
	@pkill -f 'go run ./cmd/balances' 2>/dev/null || true
	@pkill -x balances 2>/dev/null || true
	@for i in $$(seq 1 50); do \
	  pgrep -x balances >/dev/null 2>&1 || pgrep -f 'go run ./cmd/balances' >/dev/null 2>&1 || break; \
	  sleep 0.1; \
	done
	@pkill -9 -x balances 2>/dev/null || true
	@echo "backend: stopped"

backend-restart: backend-stop
	@( cd backend && exec nohup go run ./cmd/balances serve ) > $(BACKEND_LOG) 2>&1 < /dev/null &
	@seen=0; for i in $$(seq 1 100); do \
	  curl -fsS http://localhost:$(BACKEND_PORT)/healthz >/dev/null 2>&1 && { echo "backend: started (log: $(BACKEND_LOG))"; exit 0; }; \
	  if pgrep -f 'go run ./cmd/balances serve' >/dev/null 2>&1 || pgrep -x balances >/dev/null 2>&1; then seen=1; elif [ $$seen = 1 ]; then break; fi; \
	  sleep 0.1; \
	done; \
	echo "✗ backend failed to start (died or timed out) — tail of $(BACKEND_LOG):" >&2; \
	tail -n 20 $(BACKEND_LOG) >&2; \
	exit 1

frontend-stop:
	@pkill -f 'frontend/node_modules/.bin/vite' 2>/dev/null || true
	@pkill -f 'npm run dev' 2>/dev/null || true
	@for i in $$(seq 1 50); do \
	  pgrep -f 'frontend/node_modules/.bin/vite' >/dev/null 2>&1 || break; \
	  sleep 0.1; \
	done
	@echo "frontend: stopped"

frontend-restart: frontend-stop
	@: > $(FRONTEND_LOG)
	@( cd frontend && exec nohup npm run dev ) > $(FRONTEND_LOG) 2>&1 < /dev/null &
	@seen=0; for i in $$(seq 1 150); do \
	  grep -q 'Local:' $(FRONTEND_LOG) 2>/dev/null && { echo "frontend: started (log: $(FRONTEND_LOG))"; exit 0; }; \
	  if pgrep -f 'frontend/node_modules/.bin/vite' >/dev/null 2>&1 || pgrep -f 'npm run dev' >/dev/null 2>&1; then seen=1; elif [ $$seen = 1 ]; then break; fi; \
	  sleep 0.1; \
	done; \
	echo "✗ frontend failed to start (died or timed out) — tail of $(FRONTEND_LOG):" >&2; \
	tail -n 20 $(FRONTEND_LOG) >&2; \
	exit 1

# `restart` chains both; make's own error propagation stops the chain (and skips
# the final echo) the moment either side exits non-zero.
restart: backend-restart frontend-restart
	@echo "both servers restarted"

# ----- e2e (Playwright; ADR-0024) -----------------------------------------
# e2e            : full run — create DB, seed it, start the mock OIDC provider,
#                  then Playwright launches its own backend (:16712) + vite
#                  (:16713) and runs the suite
# e2e-db-create  : create balances_e2e in the running container if missing
# e2e-build      : build the backend binary that seed, mock-oidc and Playwright share
# e2e-seed       : migrate + reset balances_e2e to the Playwright fixture, print SESSION_ID
# e2e-backend    : run the backend against balances_e2e (foreground)
# e2e-mock-oidc  : run the fake OIDC provider in the foreground (:16718) for debugging
#
# The seed runs synchronously before Playwright so balances_e2e is fully
# migrated by the time Playwright's backend boots (auto-migrate becomes a
# no-op, no race). The mock OIDC provider (ADR-0024 option B) must be up BEFORE
# the backend boots, because auth.New does OIDC discovery at startup — so `e2e`
# starts it, waits for its discovery endpoint, then hands off to Playwright and
# kills it on exit. Playwright owns the e2e backend/vite lifecycle on dedicated
# ports, so the 16710/16711 dev servers are never touched.

# Build the backend once; seed, mock-oidc and Playwright's webServer all run this
# binary rather than each paying a `go run` compile+link.
e2e-build:
	@( cd backend && go build -o $(E2E_BIN) ./cmd/balances )

e2e: e2e-build
	@mkdir -p $(E2E_DIR)
	@BALANCES_DATABASE_PATH="$(E2E_DATABASE_PATH)" $(E2E_BIN) seed-e2e
	@$(E2E_BIN) mock-oidc & \
	  MOCK_PID=$$!; \
	  trap "kill $$MOCK_PID 2>/dev/null" EXIT; \
	  for i in $$(seq 1 50); do \
	    curl -sf http://localhost:16718/.well-known/openid-configuration >/dev/null && break; \
	    sleep 0.2; \
	  done; \
	  ( cd frontend && BALANCES_E2E_DATABASE_PATH="$(E2E_DATABASE_PATH)" BALANCES_E2E_BACKEND_BIN="$(E2E_BIN)" npm run test:e2e -- $(E2E_ARGS) )

# The CI entry point (issue #70). It used to differ from `e2e` only in skipping the
# docker-exec database create; the database is a file now, so there is nothing to
# skip and the two are one recipe. E2E_ARGS forwards Playwright flags, e.g.
# `make e2e-ci E2E_ARGS='--grep @smoke'` for the per-PR smoke gate.
e2e-ci: e2e

e2e-mock-oidc:
	@( cd backend && go run ./cmd/balances mock-oidc )

e2e-seed:
	@mkdir -p $(E2E_DIR)
	@( cd backend && BALANCES_DATABASE_PATH="$(E2E_DATABASE_PATH)" go run ./cmd/balances seed-e2e )

e2e-backend: e2e-seed
	@( cd backend && BALANCES_DATABASE_PATH="$(E2E_DATABASE_PATH)" go run ./cmd/balances serve )

# upgrade-contract: prove HEAD's migrations apply cleanly on top of the previous
# release tag's schema and the app boots on the result (#368, automates #229).
# Starts from an empty throwaway database file each run; leaves the dev DB
# untouched. PREV_REF overrides the baseline (defaults to the most recent tag
# reachable from HEAD). Until a release tag is itself a SQLite build (the first is
# v0.11.0-alpha.1) there is no SQLite schema to upgrade from, so the script says
# so and exits 0; it un-guards by itself the moment the baseline tag carries
# backend/internal/dbconn.
upgrade-contract:
	@mkdir -p $(UPGRADE_DIR)
	@rm -f $(UPGRADE_DATABASE_PATH) $(UPGRADE_DATABASE_PATH)-wal $(UPGRADE_DATABASE_PATH)-shm
	@BALANCES_DATABASE_PATH="$(UPGRADE_DATABASE_PATH)" HEALTHZ_PORT=$(UPGRADE_PORT) bash scripts/upgrade-contract.sh; \
	  status=$$?; \
	  rm -f $(UPGRADE_DATABASE_PATH) $(UPGRADE_DATABASE_PATH)-wal $(UPGRADE_DATABASE_PATH)-shm; \
	  exit $$status

# ----- preview: the release build, locally (#1032) -------------------------
# Builds the way the Dockerfile does (BALANCES_VITE_APP_VERSION + -ldflags version, SPA
# served from BALANCES_WEB_DIR) and runs it in the background on 16714 against its own
# database file. Local sign-in only (Google off), so it works from a phone too.
# .env is exported to every recipe, so the URL/demo overrides are unset here:
# the preview must look like a release, not the dev backend.
preview: preview-stop
	@if lsof -nP -iTCP:$(PREVIEW_PORT) -sTCP:LISTEN >/dev/null 2>&1; then \
	  echo "✗ :$(PREVIEW_PORT) is held by a process make preview did not start:" >&2; \
	  lsof -nP -iTCP:$(PREVIEW_PORT) -sTCP:LISTEN >&2; exit 1; \
	fi
	@mkdir -p $(PREVIEW_DIR)
	@echo "preview: building $(PREVIEW_VERSION)"
	@( cd frontend && BALANCES_VITE_APP_VERSION=$(PREVIEW_VERSION) npm run build ) > $(PREVIEW_LOG) 2>&1 \
	  || { echo "✗ frontend build failed — tail of $(PREVIEW_LOG):" >&2; tail -n 20 $(PREVIEW_LOG) >&2; exit 1; }
	@( cd backend && CGO_ENABLED=0 go build -trimpath -tags timetzdata \
	  -ldflags="-s -w -X github.com/kerti/balances-v2/backend/internal/version.Version=$(PREVIEW_VERSION)" \
	  -o $(PREVIEW_BIN) ./cmd/balances ) >> $(PREVIEW_LOG) 2>&1 \
	  || { echo "✗ backend build failed — tail of $(PREVIEW_LOG):" >&2; tail -n 20 $(PREVIEW_LOG) >&2; exit 1; }
	@env -u BALANCES_FRONTEND_URL -u BALANCES_BACKEND_URL -u BALANCES_OAUTH_REDIRECT_URL -u BALANCES_DEMO_MODE \
	  BALANCES_DATABASE_PATH="$(PREVIEW_DATABASE_PATH)" BALANCES_PORT=$(PREVIEW_PORT) BALANCES_APP_URL="$(PREVIEW_URL)" \
	  BALANCES_WEB_DIR="$(CURDIR)/frontend/dist" BALANCES_AUTH_GOOGLE_ENABLED=false BALANCES_AUTH_LOCAL_ENABLED=true \
	  nohup $(PREVIEW_BIN) serve >> $(PREVIEW_LOG) 2>&1 < /dev/null & echo $$! > $(PREVIEW_PID)
	@for i in $$(seq 1 100); do \
	  curl -fsS http://localhost:$(PREVIEW_PORT)/healthz >/dev/null 2>&1 && { echo "preview: $(PREVIEW_URL) (pid $$(cat $(PREVIEW_PID)), log: $(PREVIEW_LOG))"; exit 0; }; \
	  kill -0 $$(cat $(PREVIEW_PID)) 2>/dev/null || break; \
	  sleep 0.1; \
	done; \
	echo "✗ preview failed to start — tail of $(PREVIEW_LOG):" >&2; \
	tail -n 20 $(PREVIEW_LOG) >&2; rm -f $(PREVIEW_PID); exit 1

preview-stop:
	@if [ -f $(PREVIEW_PID) ]; then \
	  pid=$$(cat $(PREVIEW_PID)); \
	  if kill -0 $$pid 2>/dev/null && ps -p $$pid -o command= | grep -q '$(PREVIEW_BIN)'; then \
	    kill $$pid; \
	    for i in $$(seq 1 50); do kill -0 $$pid 2>/dev/null || break; sleep 0.1; done; \
	    kill -9 $$pid 2>/dev/null || true; \
	    echo "preview: stopped"; \
	  fi; \
	  rm -f $(PREVIEW_PID); \
	fi

preview-reset: preview-stop
	@rm -f $(PREVIEW_DATABASE_PATH) $(PREVIEW_DATABASE_PATH)-wal $(PREVIEW_DATABASE_PATH)-shm
	@echo "preview db: $(PREVIEW_DATABASE_PATH) deleted (recreated on the next make preview)"

servers-status:
	@if pgrep -f 'cmd/balances serve' >/dev/null; then \
	  echo "backend:  running (pid $$(pgrep -f 'cmd/balances serve' | head -1))"; \
	else \
	  echo "backend:  stopped"; \
	fi
	@if pgrep -f 'frontend/node_modules/.bin/vite' >/dev/null; then \
	  echo "frontend: running (pid $$(pgrep -f 'frontend/node_modules/.bin/vite' | head -1))"; \
	else \
	  echo "frontend: stopped"; \
	fi
	@if [ -f $(PREVIEW_PID) ] && kill -0 $$(cat $(PREVIEW_PID)) 2>/dev/null; then \
	  echo "preview:  running (pid $$(cat $(PREVIEW_PID)), $(PREVIEW_URL))"; \
	else \
	  echo "preview:  stopped"; \
	fi

# ---- Workflow helpers ----------------------------------------------------
# Each emits a single status line per step so they're cheap to read in an
# agent's context; verbose output goes to a /tmp log read only on failure.

# Pre-task pre-flight: refuse on a dirty tree, verify GitHub access, then
# fast-forward main. Run before starting any new piece of work so you never
# branch off a stale local main.
start-task:
	@test -z "$$(git status --porcelain)" || { echo "✗ working tree dirty — commit or stash first, then re-run"; exit 1; }
	@git ls-remote origin HEAD >/dev/null 2>&1 || { echo "✗ no GitHub access — unlock the SSH key (ssh-add) or run 'gh auth login'"; exit 1; }
	@git checkout main >/dev/null 2>&1 || { echo "✗ could not switch to main"; exit 1; }
	@git pull --ff-only >/dev/null 2>&1 || { echo "✗ pull failed (diverged or no upstream) — resolve manually"; exit 1; }
	@echo "✓ on main, up to date @ $$(git rev-parse --short HEAD)"

# Pre-push gate: backend + frontend lint and tests. Each step's full output is
# redirected to $(CHECK_LOGS)/*.log (one dir per checkout, so parallel worktrees
# don't overwrite each other's logs); stdout gets only a pass/fail line.
# e2e is excluded — run `make e2e` separately (it's slow and verbose).
CHECK_LOGS := /tmp/balances-check/$(notdir $(CURDIR))

check:
	@mkdir -p $(CHECK_LOGS); fail=0; \
	printf '%-14s' 'golangci-lint'; (cd backend && golangci-lint run) >$(CHECK_LOGS)/be-lint.log 2>&1 && echo '✓' || { echo '✗ → $(CHECK_LOGS)/be-lint.log'; fail=1; }; \
	printf '%-14s' 'eslint';        (cd frontend && npm run -s lint)   >$(CHECK_LOGS)/fe-lint.log 2>&1 && echo '✓' || { echo '✗ → $(CHECK_LOGS)/fe-lint.log'; fail=1; }; \
	printf '%-14s' 'prettier';      (cd frontend && npm run -s format:check) >$(CHECK_LOGS)/fe-fmt.log 2>&1 && echo '✓' || { echo '✗ → $(CHECK_LOGS)/fe-fmt.log'; fail=1; }; \
	printf '%-14s' 'tsc';           (cd frontend && npx tsc -b)        >$(CHECK_LOGS)/fe-tsc.log  2>&1 && echo '✓' || { echo '✗ → $(CHECK_LOGS)/fe-tsc.log';  fail=1; }; \
	printf '%-14s' 'go test';       (cd backend && go test ./...)      >$(CHECK_LOGS)/be-test.log 2>&1 && echo '✓' || { echo '✗ → $(CHECK_LOGS)/be-test.log'; fail=1; }; \
	printf '%-14s' 'vitest';        (cd frontend && npm run -s test)   >$(CHECK_LOGS)/fe-test.log 2>&1 && echo '✓' || { echo '✗ → $(CHECK_LOGS)/fe-test.log'; fail=1; }; \
	printf '%-14s' 'qa-matrix';     (cd backend && go run ./tools/qa-matrix -report -strict) >$(CHECK_LOGS)/qa.log 2>&1; qa=$$?; \
	  sed -n '1s/^qa-matrix: /  /p' $(CHECK_LOGS)/qa.log; \
	  [ $$qa -eq 0 ] || { echo '              ✗ → $(CHECK_LOGS)/qa.log'; fail=1; }; \
	printf '%-14s' 'gen-ts-types'; (cd backend && go run ./tools/gen-ts-types -check) >$(CHECK_LOGS)/ts-types.log 2>&1 && echo '✓' || { echo '✗ → $(CHECK_LOGS)/ts-types.log'; fail=1; }; \
	printf '%-14s' 'sqlc';         $(MAKE) -s backend-sqlc-check                      >$(CHECK_LOGS)/sqlc.log 2>&1 && echo '✓' || { echo '✗ → $(CHECK_LOGS)/sqlc.log'; fail=1; }; \
	printf '%-14s' 'api-routes';   (cd backend && go run ./tools/gen-routes -check)   >$(CHECK_LOGS)/api-routes.log 2>&1 && echo '✓' || { echo '✗ → $(CHECK_LOGS)/api-routes.log'; fail=1; }; \
	printf '%-14s' 'licenses';     $(MAKE) -s licenses-check                          >$(CHECK_LOGS)/licenses.log 2>&1 && echo '✓' || { echo '✗ → $(CHECK_LOGS)/licenses.log'; fail=1; }; \
	if [ $$fail -eq 0 ]; then echo 'all green'; else echo 'FAILED — read the ✗ log(s) above'; exit 1; fi

# Regenerate docs/qa/coverage/ from the `// covers: INV-...` annotations in the
# test suite, joined against the docs/qa/invariants/ catalog. Advisory: prints
# uncovered / nightly-only invariants but does not fail. See docs/qa/README.md.
qa-matrix:
	@( cd backend && go run ./tools/qa-matrix )

# The CI gate (also run inside `make check`). Fails if any catalogued invariant
# lacks per-PR coverage — uncovered, or covered only by a nightly (non-smoke)
# Playwright spec. -report so it doesn't rewrite the coverage files. See
# docs/qa/how-it-works.md.
qa-strict:
	@( cd backend && go run ./tools/qa-matrix -report -strict )

# Advisory gap-finder: test files with no covers: annotation that sit in a
# directory where another test does carry one — the likeliest within-zone
# stragglers. Excludes wholly-unannotated dirs (uncatalogued zones, expected
# blank). Does not rewrite the coverage files. See docs/qa/README.md.
qa-gaps:
	@( cd backend && go run ./tools/qa-matrix -gaps )

# Mint a fresh session for EMAIL and print its bearer token, for curl smoke
# tests against authenticated endpoints. Session ids are hashed at rest (#361),
# so a raw `SELECT id FROM sessions` can no longer recover a usable token — this
# goes through the `session-token` CLI subcommand, which mints one and prints
# the plaintext once. Usage: make session-token EMAIL=alice@example.com
session-token:
	@if [ -z "$(EMAIL)" ]; then echo "usage: make session-token EMAIL=<email>" >&2; exit 1; fi
	@( cd backend && go run ./cmd/balances session-token "$(EMAIL)" )

# Install the repo git hooks (core.hooksPath=.githooks) and seed the local,
# gitignored .pii-patterns denylist from the template + your git identity, so
# the pre-commit pii-guard protects commits out of the box. Idempotent.
hooks-install:
	@git config core.hooksPath .githooks
	@chmod +x .githooks/pre-commit
	@if [ ! -f .pii-patterns ]; then \
	  cp .pii-patterns.example .pii-patterns; \
	  { git config user.name; git config user.email; } \
	    | sed 's/[][\\.^$$*+?(){}|]/\\&/g' >> .pii-patterns; \
	  echo "hooks-install: seeded .pii-patterns (gitignored) from template + git identity"; \
	fi
	@echo "✓ git hooks installed (core.hooksPath=.githooks); pre-commit pii-guard active"

# First-clone entry point (issue #369): bundles the two separate, missable
# install steps (git hooks + frontend deps) and seeds .env, so a fresh clone
# is one command away from `make up`. Idempotent — safe to re-run.
setup: hooks-install frontend-install
	@if [ ! -f .env ]; then \
	  cp .env.dev.example .env; \
	  echo "setup: created .env from .env.dev.example"; \
	fi
	@echo "✓ setup complete — next: make up && make backend-migrate-up && make backend-run"

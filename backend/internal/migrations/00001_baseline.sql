-- +goose Up
-- The SQLite baseline (ADR-0060 R8). It replaces the 18-file PostgreSQL chain, which cannot run
-- on SQLite: a squash forced by dialect, written by hand, not generated from a dump. Every
-- persistent database is dropped and recreated on the swap and goose_db_version restarts at 1.
--
-- Storage forms (ADR-0060 R1, R3):
--   uuid         TEXT, lowercase canonical 36 characters; a CHECK on each primary key (every other
--                uuid column is a foreign key to one, bar onboarding_handshakes.hint_invitation_id)
--   numeric      INTEGER holding value x 10^scale; a range CHECK per column, written
--                `x BETWEEN lo AND hi` and never abs(x) <= n (abs of the smallest int64 raises
--                before the CHECK runs). Scale and range per column: internal/scaled.Columns
--   date         TEXT 'YYYY-MM-DD'
--   timestamptz  TEXT, UTC, fixed width to the millisecond: 'YYYY-MM-DDTHH:MM:SS.sssZ'
--   boolean      INTEGER 0 or 1
--   jsonb        TEXT, json_valid
-- A nullable date or instant is written `x IS NULL OR (...)`: the bare form refuses NULL
-- (date(NULL) IS NOT NULL is false), and the IS NOT NULL leg cannot be dropped (without it a
-- garbage value makes strftime return NULL, and a CHECK treats NULL as a pass).
--
-- No DEFAULT now() and no gen_random_uuid(): the application supplies every instant and id
-- (ADR-0060 R2). The constraints the chain named keep their names (CONSTRAINT <name> CHECK);
-- the type-form and range CHECKs are unnamed. Every enum CHECK is kept. STRICT coerces a lossless
-- 2.0 or '12' into an INTEGER column, so the Go types own refusing non-integral input.

CREATE TABLE households (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    display_name TEXT NOT NULL,
    reporting_currency TEXT NOT NULL DEFAULT 'IDR',
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    multi_currency_enabled INTEGER NOT NULL DEFAULT 0 CHECK (multi_currency_enabled IN (0, 1)),
    assumed_annual_inflation INTEGER NOT NULL DEFAULT 35000 CHECK (assumed_annual_inflation BETWEEN -999999999 AND 999999999),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE TABLE users (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    household_id TEXT NOT NULL,
    display_name TEXT NOT NULL,
    email TEXT NOT NULL,
    google_sub TEXT,
    locale TEXT NOT NULL DEFAULT 'en-GB',
    time_zone TEXT NOT NULL DEFAULT 'Asia/Jakarta',
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    nickname TEXT,
    picture_url TEXT,
    theme TEXT NOT NULL DEFAULT 'dark',
    CONSTRAINT users_locale_check CHECK (locale IN ('en-GB', 'id-ID')),
    CONSTRAINT users_nickname_check CHECK (nickname IS NULL OR (length(nickname) >= 1 AND length(nickname) <= 32)),
    CONSTRAINT users_theme_check CHECK (theme IN ('light', 'dark')),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (household_id) REFERENCES households (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE UNIQUE INDEX users_email_idx ON users (email) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX users_google_sub_idx ON users (google_sub) WHERE google_sub IS NOT NULL AND deleted_at IS NULL;
CREATE INDEX users_household_id_idx ON users (household_id) WHERE deleted_at IS NULL;

CREATE TABLE local_credentials (
    user_id TEXT NOT NULL PRIMARY KEY CHECK (length(user_id) = 36 AND user_id NOT GLOB '*[^0-9a-f-]*' AND user_id GLOB '????????-????-????-????-????????????'),
    password_hash TEXT NOT NULL,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
) STRICT;

CREATE TABLE sessions (
    id TEXT NOT NULL PRIMARY KEY,
    user_id TEXT NOT NULL,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    expires_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', expires_at) IS NOT NULL AND expires_at = strftime('%Y-%m-%dT%H:%M:%fZ', expires_at)),
    last_seen_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', last_seen_at) IS NOT NULL AND last_seen_at = strftime('%Y-%m-%dT%H:%M:%fZ', last_seen_at)),
    user_agent TEXT,
    FOREIGN KEY (user_id) REFERENCES users (id)
) STRICT;

CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);
CREATE INDEX sessions_user_id_idx ON sessions (user_id);

CREATE TABLE household_invitations (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    household_id TEXT NOT NULL,
    invited_email TEXT NOT NULL,
    token_hash TEXT NOT NULL,
    created_by TEXT NOT NULL,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    expires_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', expires_at) IS NOT NULL AND expires_at = strftime('%Y-%m-%dT%H:%M:%fZ', expires_at)),
    used_at TEXT CHECK (used_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', used_at) IS NOT NULL AND used_at = strftime('%Y-%m-%dT%H:%M:%fZ', used_at))),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (household_id) REFERENCES households (id)
) STRICT;

CREATE INDEX household_invitations_household_id_idx ON household_invitations (household_id) WHERE used_at IS NULL;
CREATE UNIQUE INDEX household_invitations_token_hash_key ON household_invitations (token_hash);

CREATE TABLE onboarding_handshakes (
    id TEXT NOT NULL PRIMARY KEY,
    google_sub TEXT,
    email TEXT NOT NULL,
    display_name TEXT NOT NULL,
    picture_url TEXT,
    seed_locale TEXT NOT NULL,
    hint_invitation_id TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    expires_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', expires_at) IS NOT NULL AND expires_at = strftime('%Y-%m-%dT%H:%M:%fZ', expires_at)),
    password_hash TEXT
) STRICT;

CREATE INDEX onboarding_handshakes_email_idx ON onboarding_handshakes (email);
CREATE INDEX onboarding_handshakes_expires_at_idx ON onboarding_handshakes (expires_at);

CREATE TABLE password_reset_tokens (
    token_hash TEXT NOT NULL PRIMARY KEY,
    user_id TEXT NOT NULL,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    expires_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', expires_at) IS NOT NULL AND expires_at = strftime('%Y-%m-%dT%H:%M:%fZ', expires_at)),
    used_at TEXT CHECK (used_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', used_at) IS NOT NULL AND used_at = strftime('%Y-%m-%dT%H:%M:%fZ', used_at))),
    FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
) STRICT;

CREATE INDEX password_reset_tokens_user_id_idx ON password_reset_tokens (user_id);

CREATE TABLE tags (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    household_id TEXT NOT NULL,
    name TEXT NOT NULL,
    color TEXT NOT NULL,
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (household_id) REFERENCES households (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX tags_household_id_idx ON tags (household_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX tags_household_name_live ON tags (household_id, lower(name)) WHERE deleted_at IS NULL;

CREATE TABLE assets (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    household_id TEXT NOT NULL,
    display_name TEXT NOT NULL,
    description TEXT,
    subtype TEXT NOT NULL,
    ownership_type TEXT NOT NULL,
    sole_owner_user_id TEXT,
    native_currency TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active',
    terminated_at TEXT CHECK (terminated_at IS NULL OR (date(terminated_at) IS NOT NULL AND date(terminated_at) = terminated_at)),
    termination_note TEXT,
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    tag_id TEXT,
    entry_type TEXT NOT NULL DEFAULT 'acquired',
    CONSTRAINT assets_check CHECK ((ownership_type = 'sole') = (sole_owner_user_id IS NOT NULL)),
    CONSTRAINT assets_entry_type_check CHECK (entry_type IN ('acquired', 'newly_tracked')),
    CONSTRAINT assets_lifecycle_chk CHECK ((status = 'active') = (terminated_at IS NULL)),
    CONSTRAINT assets_ownership_type_check CHECK (ownership_type IN ('sole', 'joint')),
    CONSTRAINT assets_status_check CHECK (status IN ('active', 'closed', 'sold', 'disposed', 'untracked')),
    CONSTRAINT assets_subtype_check CHECK (subtype IN ('bank_account', 'property', 'vehicle')),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (household_id) REFERENCES households (id),
    FOREIGN KEY (sole_owner_user_id) REFERENCES users (id),
    FOREIGN KEY (tag_id) REFERENCES tags (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX assets_household_id_idx ON assets (household_id) WHERE deleted_at IS NULL;

CREATE TABLE bank_account_details (
    asset_id TEXT NOT NULL PRIMARY KEY CHECK (length(asset_id) = 36 AND asset_id NOT GLOB '*[^0-9a-f-]*' AND asset_id GLOB '????????-????-????-????-????????????'),
    bank_name TEXT NOT NULL,
    account_number TEXT NOT NULL,
    account_type TEXT NOT NULL,
    CONSTRAINT bank_account_details_account_type_check CHECK (account_type IN ('savings', 'current', 'other')),
    FOREIGN KEY (asset_id) REFERENCES assets (id)
) STRICT;

CREATE TABLE property_details (
    asset_id TEXT NOT NULL PRIMARY KEY CHECK (length(asset_id) = 36 AND asset_id NOT GLOB '*[^0-9a-f-]*' AND asset_id GLOB '????????-????-????-????-????????????'),
    property_type TEXT NOT NULL,
    address TEXT,
    acquisition_date TEXT CHECK (acquisition_date IS NULL OR (date(acquisition_date) IS NOT NULL AND date(acquisition_date) = acquisition_date)),
    acquisition_cost INTEGER CHECK (acquisition_cost IS NULL OR acquisition_cost BETWEEN -9999999999999999 AND 9999999999999999),
    annual_appreciation_rate INTEGER CHECK (annual_appreciation_rate IS NULL OR annual_appreciation_rate BETWEEN -999999999999999999 AND 999999999999999999),
    CONSTRAINT property_details_property_type_check CHECK (property_type IN ('house', 'apartment', 'land', 'commercial')),
    FOREIGN KEY (asset_id) REFERENCES assets (id)
) STRICT;

CREATE TABLE vehicle_details (
    asset_id TEXT NOT NULL PRIMARY KEY CHECK (length(asset_id) = 36 AND asset_id NOT GLOB '*[^0-9a-f-]*' AND asset_id GLOB '????????-????-????-????-????????????'),
    vehicle_type TEXT NOT NULL,
    make TEXT,
    model TEXT,
    year INTEGER,
    plate_number TEXT,
    annual_depreciation_rate INTEGER CHECK (annual_depreciation_rate IS NULL OR annual_depreciation_rate BETWEEN -999999999999999999 AND 999999999999999999),
    CONSTRAINT vehicle_details_vehicle_type_check CHECK (vehicle_type IN ('car', 'motorcycle', 'other')),
    FOREIGN KEY (asset_id) REFERENCES assets (id)
) STRICT;

CREATE TABLE asset_snapshots (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    asset_id TEXT NOT NULL,
    year_month TEXT NOT NULL CHECK (date(year_month) IS NOT NULL AND date(year_month) = year_month),
    amount INTEGER NOT NULL CHECK (amount BETWEEN -9999999999999999 AND 9999999999999999),
    currency TEXT NOT NULL,
    as_of_date TEXT CHECK (as_of_date IS NULL OR (date(as_of_date) IS NOT NULL AND date(as_of_date) = as_of_date)),
    description TEXT,
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    supersedes TEXT,
    CONSTRAINT asset_snapshots_as_of_in_month CHECK (as_of_date IS NULL OR date(as_of_date, 'start of month') = year_month),
    FOREIGN KEY (asset_id) REFERENCES assets (id),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (supersedes) REFERENCES asset_snapshots (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX asset_snapshots_asset_id_idx ON asset_snapshots (asset_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX asset_snapshots_asset_year_month_idx ON asset_snapshots (asset_id, year_month) WHERE deleted_at IS NULL;
CREATE INDEX asset_snapshots_supersedes_idx ON asset_snapshots (supersedes) WHERE supersedes IS NOT NULL;

CREATE TABLE liabilities (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    household_id TEXT NOT NULL,
    display_name TEXT NOT NULL,
    description TEXT,
    subtype TEXT NOT NULL,
    ownership_type TEXT NOT NULL,
    sole_owner_user_id TEXT,
    native_currency TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active',
    terminated_at TEXT CHECK (terminated_at IS NULL OR (date(terminated_at) IS NOT NULL AND date(terminated_at) = terminated_at)),
    termination_note TEXT,
    counterparty_name TEXT NOT NULL,
    principal INTEGER CHECK (principal IS NULL OR principal BETWEEN -9999999999999999 AND 9999999999999999),
    interest_rate INTEGER CHECK (interest_rate IS NULL OR interest_rate BETWEEN -999999999999999999 AND 999999999999999999),
    term_months INTEGER,
    start_date TEXT CHECK (start_date IS NULL OR (date(start_date) IS NOT NULL AND date(start_date) = start_date)),
    maturity_date TEXT CHECK (maturity_date IS NULL OR (date(maturity_date) IS NOT NULL AND date(maturity_date) = maturity_date)),
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    tag_id TEXT,
    entry_type TEXT NOT NULL DEFAULT 'acquired',
    CONSTRAINT liabilities_check CHECK ((ownership_type = 'sole') = (sole_owner_user_id IS NOT NULL)),
    CONSTRAINT liabilities_entry_type_check CHECK (entry_type IN ('acquired', 'newly_tracked')),
    CONSTRAINT liabilities_lifecycle_chk CHECK ((status = 'active') = (terminated_at IS NULL)),
    CONSTRAINT liabilities_ownership_type_check CHECK (ownership_type IN ('sole', 'joint')),
    CONSTRAINT liabilities_status_check CHECK (status IN ('active', 'paid_off', 'forgiven', 'written_off', 'untracked')),
    CONSTRAINT liabilities_subtype_check CHECK (subtype IN ('personal', 'institutional')),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (household_id) REFERENCES households (id),
    FOREIGN KEY (sole_owner_user_id) REFERENCES users (id),
    FOREIGN KEY (tag_id) REFERENCES tags (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX liabilities_household_id_idx ON liabilities (household_id) WHERE deleted_at IS NULL;

CREATE TABLE liability_snapshots (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    liability_id TEXT NOT NULL,
    year_month TEXT NOT NULL CHECK (date(year_month) IS NOT NULL AND date(year_month) = year_month),
    amount INTEGER NOT NULL CHECK (amount BETWEEN -9999999999999999 AND 9999999999999999),
    currency TEXT NOT NULL,
    as_of_date TEXT CHECK (as_of_date IS NULL OR (date(as_of_date) IS NOT NULL AND date(as_of_date) = as_of_date)),
    description TEXT,
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    supersedes TEXT,
    CONSTRAINT liability_snapshots_as_of_in_month CHECK (as_of_date IS NULL OR date(as_of_date, 'start of month') = year_month),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (liability_id) REFERENCES liabilities (id),
    FOREIGN KEY (supersedes) REFERENCES liability_snapshots (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX liability_snapshots_liability_id_idx ON liability_snapshots (liability_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX liability_snapshots_liability_year_month_idx ON liability_snapshots (liability_id, year_month) WHERE deleted_at IS NULL;
CREATE INDEX liability_snapshots_supersedes_idx ON liability_snapshots (supersedes) WHERE supersedes IS NOT NULL;

CREATE TABLE receivables (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    household_id TEXT NOT NULL,
    display_name TEXT NOT NULL,
    description TEXT,
    ownership_type TEXT NOT NULL,
    sole_owner_user_id TEXT,
    native_currency TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active',
    terminated_at TEXT CHECK (terminated_at IS NULL OR (date(terminated_at) IS NOT NULL AND date(terminated_at) = terminated_at)),
    termination_note TEXT,
    counterparty_name TEXT NOT NULL,
    due_date TEXT CHECK (due_date IS NULL OR (date(due_date) IS NOT NULL AND date(due_date) = due_date)),
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    tag_id TEXT,
    entry_type TEXT NOT NULL DEFAULT 'acquired',
    CONSTRAINT receivables_check CHECK ((ownership_type = 'sole') = (sole_owner_user_id IS NOT NULL)),
    CONSTRAINT receivables_entry_type_check CHECK (entry_type IN ('acquired', 'newly_tracked')),
    CONSTRAINT receivables_lifecycle_chk CHECK ((status = 'active') = (terminated_at IS NULL)),
    CONSTRAINT receivables_ownership_type_check CHECK (ownership_type IN ('sole', 'joint')),
    CONSTRAINT receivables_status_check CHECK (status IN ('active', 'collected', 'written_off', 'untracked')),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (household_id) REFERENCES households (id),
    FOREIGN KEY (sole_owner_user_id) REFERENCES users (id),
    FOREIGN KEY (tag_id) REFERENCES tags (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX receivables_household_id_idx ON receivables (household_id) WHERE deleted_at IS NULL;

CREATE TABLE receivable_snapshots (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    receivable_id TEXT NOT NULL,
    year_month TEXT NOT NULL CHECK (date(year_month) IS NOT NULL AND date(year_month) = year_month),
    amount INTEGER NOT NULL CHECK (amount BETWEEN -9999999999999999 AND 9999999999999999),
    currency TEXT NOT NULL,
    as_of_date TEXT CHECK (as_of_date IS NULL OR (date(as_of_date) IS NOT NULL AND date(as_of_date) = as_of_date)),
    description TEXT,
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    supersedes TEXT,
    CONSTRAINT receivable_snapshots_as_of_in_month CHECK (as_of_date IS NULL OR date(as_of_date, 'start of month') = year_month),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (receivable_id) REFERENCES receivables (id),
    FOREIGN KEY (supersedes) REFERENCES receivable_snapshots (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX receivable_snapshots_receivable_id_idx ON receivable_snapshots (receivable_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX receivable_snapshots_receivable_year_month_idx ON receivable_snapshots (receivable_id, year_month) WHERE deleted_at IS NULL;
CREATE INDEX receivable_snapshots_supersedes_idx ON receivable_snapshots (supersedes) WHERE supersedes IS NOT NULL;

CREATE TABLE investments (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    household_id TEXT NOT NULL,
    display_name TEXT NOT NULL,
    description TEXT,
    subtype TEXT NOT NULL,
    ownership_type TEXT NOT NULL,
    sole_owner_user_id TEXT,
    native_currency TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active',
    terminated_at TEXT CHECK (terminated_at IS NULL OR (date(terminated_at) IS NOT NULL AND date(terminated_at) = terminated_at)),
    termination_note TEXT,
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    risk_profile TEXT NOT NULL,
    rolled_from_investment_id TEXT,
    tag_id TEXT,
    entry_type TEXT NOT NULL DEFAULT 'acquired',
    CONSTRAINT investments_check CHECK ((ownership_type = 'sole') = (sole_owner_user_id IS NOT NULL)),
    CONSTRAINT investments_entry_type_check CHECK (entry_type IN ('acquired', 'newly_tracked')),
    CONSTRAINT investments_lifecycle_chk CHECK ((status = 'active') = (terminated_at IS NULL)),
    CONSTRAINT investments_ownership_type_check CHECK (ownership_type IN ('sole', 'joint')),
    CONSTRAINT investments_risk_profile_check CHECK (risk_profile IN ('low', 'medium', 'high')),
    CONSTRAINT investments_status_check CHECK (status IN ('active', 'sold', 'matured', 'untracked')),
    CONSTRAINT investments_subtype_check CHECK (subtype IN ('stock', 'mutual_fund', 'bond', 'gold', 'time_deposit')),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (household_id) REFERENCES households (id),
    FOREIGN KEY (rolled_from_investment_id) REFERENCES investments (id),
    FOREIGN KEY (sole_owner_user_id) REFERENCES users (id),
    FOREIGN KEY (tag_id) REFERENCES tags (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX investments_household_id_idx ON investments (household_id) WHERE deleted_at IS NULL;

CREATE TABLE stock_details (
    investment_id TEXT NOT NULL PRIMARY KEY CHECK (length(investment_id) = 36 AND investment_id NOT GLOB '*[^0-9a-f-]*' AND investment_id GLOB '????????-????-????-????-????????????'),
    ticker TEXT NOT NULL,
    exchange TEXT NOT NULL,
    FOREIGN KEY (investment_id) REFERENCES investments (id)
) STRICT;

CREATE TABLE mutual_fund_details (
    investment_id TEXT NOT NULL PRIMARY KEY CHECK (length(investment_id) = 36 AND investment_id NOT GLOB '*[^0-9a-f-]*' AND investment_id GLOB '????????-????-????-????-????????????'),
    fund_code TEXT NOT NULL,
    fund_manager TEXT,
    fund_type TEXT NOT NULL,
    CONSTRAINT mutual_fund_details_fund_type_check CHECK (fund_type IN ('money_market', 'fixed_income', 'equity', 'mixed', 'index', 'etf', 'target_date', 'commodity', 'other')),
    FOREIGN KEY (investment_id) REFERENCES investments (id)
) STRICT;

CREATE TABLE bond_details (
    investment_id TEXT NOT NULL PRIMARY KEY CHECK (length(investment_id) = 36 AND investment_id NOT GLOB '*[^0-9a-f-]*' AND investment_id GLOB '????????-????-????-????-????????????'),
    bond_type TEXT NOT NULL,
    issuer TEXT NOT NULL,
    coupon_rate INTEGER NOT NULL CHECK (coupon_rate BETWEEN -999999999999999999 AND 999999999999999999),
    coupon_frequency TEXT NOT NULL DEFAULT 'monthly',
    maturity_date TEXT NOT NULL CHECK (date(maturity_date) IS NOT NULL AND date(maturity_date) = maturity_date),
    series_code TEXT,
    coupon_disposition TEXT NOT NULL DEFAULT 'pays_out',
    CONSTRAINT bond_details_bond_type_check CHECK (bond_type IN ('govt_primary', 'secondary_market')),
    CONSTRAINT bond_details_coupon_disposition_check CHECK (coupon_disposition IN ('pays_out', 'accrues')),
    CONSTRAINT bond_details_coupon_frequency_check CHECK (coupon_frequency IN ('monthly', 'quarterly', 'semi_annual', 'annual')),
    FOREIGN KEY (investment_id) REFERENCES investments (id)
) STRICT;

CREATE TABLE gold_details (
    investment_id TEXT NOT NULL PRIMARY KEY CHECK (length(investment_id) = 36 AND investment_id NOT GLOB '*[^0-9a-f-]*' AND investment_id GLOB '????????-????-????-????-????????????'),
    form TEXT NOT NULL,
    purity INTEGER NOT NULL CHECK (purity BETWEEN 1 AND 10000),
    CONSTRAINT gold_details_form_check CHECK (form IN ('bar', 'coin', 'digital', 'jewelry')),
    CONSTRAINT gold_details_purity_check CHECK (purity BETWEEN 1 AND 10000),
    FOREIGN KEY (investment_id) REFERENCES investments (id)
) STRICT;

CREATE TABLE time_deposit_details (
    investment_id TEXT NOT NULL PRIMARY KEY CHECK (length(investment_id) = 36 AND investment_id NOT GLOB '*[^0-9a-f-]*' AND investment_id GLOB '????????-????-????-????-????????????'),
    bank_name TEXT NOT NULL,
    principal INTEGER NOT NULL CHECK (principal BETWEEN -9999999999999999 AND 9999999999999999),
    interest_rate INTEGER NOT NULL CHECK (interest_rate BETWEEN -999999999999999999 AND 999999999999999999),
    term_months INTEGER NOT NULL,
    placement_date TEXT NOT NULL CHECK (date(placement_date) IS NOT NULL AND date(placement_date) = placement_date),
    maturity_date TEXT NOT NULL CHECK (date(maturity_date) IS NOT NULL AND date(maturity_date) = maturity_date),
    rollover_policy TEXT NOT NULL,
    CONSTRAINT time_deposit_details_maturity_after_placement CHECK (maturity_date > placement_date),
    CONSTRAINT time_deposit_details_rollover_policy_check CHECK (rollover_policy IN ('auto_renew_principal', 'auto_renew_with_interest', 'no_rollover')),
    CONSTRAINT time_deposit_details_term_months_check CHECK (term_months > 0),
    FOREIGN KEY (investment_id) REFERENCES investments (id)
) STRICT;

CREATE TABLE investment_snapshots (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    investment_id TEXT NOT NULL,
    year_month TEXT NOT NULL CHECK (date(year_month) IS NOT NULL AND date(year_month) = year_month),
    amount INTEGER NOT NULL CHECK (amount BETWEEN -9999999999999999 AND 9999999999999999),
    currency TEXT NOT NULL,
    quantity INTEGER CHECK (quantity IS NULL OR quantity BETWEEN -999999999999999999 AND 999999999999999999),
    price_per_unit INTEGER CHECK (price_per_unit IS NULL OR price_per_unit BETWEEN -9999999999999999 AND 9999999999999999),
    accrued_interest INTEGER CHECK (accrued_interest IS NULL OR accrued_interest BETWEEN -9999999999999999 AND 9999999999999999),
    as_of_date TEXT CHECK (as_of_date IS NULL OR (date(as_of_date) IS NOT NULL AND date(as_of_date) = as_of_date)),
    description TEXT,
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    supersedes TEXT,
    CONSTRAINT investment_snapshot_shape CHECK ((quantity IS NOT NULL AND price_per_unit IS NOT NULL AND accrued_interest IS NULL)
            OR (quantity IS NULL AND price_per_unit IS NULL AND accrued_interest IS NOT NULL)),
    CONSTRAINT investment_snapshots_as_of_in_month CHECK (as_of_date IS NULL OR date(as_of_date, 'start of month') = year_month),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (investment_id) REFERENCES investments (id),
    FOREIGN KEY (supersedes) REFERENCES investment_snapshots (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX investment_snapshots_investment_id_idx ON investment_snapshots (investment_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX investment_snapshots_investment_year_month_idx ON investment_snapshots (investment_id, year_month) WHERE deleted_at IS NULL;
CREATE INDEX investment_snapshots_supersedes_idx ON investment_snapshots (supersedes) WHERE supersedes IS NOT NULL;

CREATE TABLE investment_transactions (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    investment_id TEXT NOT NULL,
    transaction_type TEXT NOT NULL,
    transaction_date TEXT NOT NULL CHECK (date(transaction_date) IS NOT NULL AND date(transaction_date) = transaction_date),
    currency TEXT NOT NULL,
    description TEXT,
    amount INTEGER CHECK (amount IS NULL OR amount BETWEEN -9999999999999999 AND 9999999999999999),
    quantity INTEGER CHECK (quantity IS NULL OR quantity BETWEEN -999999999999999999 AND 999999999999999999),
    price_per_unit INTEGER CHECK (price_per_unit IS NULL OR price_per_unit BETWEEN -9999999999999999 AND 9999999999999999),
    principal_amount INTEGER CHECK (principal_amount IS NULL OR principal_amount BETWEEN -9999999999999999 AND 9999999999999999),
    interest_amount INTEGER CHECK (interest_amount IS NULL OR interest_amount BETWEEN -9999999999999999 AND 9999999999999999),
    principal_disposition TEXT,
    interest_disposition TEXT,
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    CONSTRAINT investment_transaction_shape CHECK (CASE
            WHEN transaction_type IN ('buy', 'sell') THEN
                amount IS NOT NULL AND quantity IS NOT NULL AND price_per_unit IS NOT NULL
                AND principal_amount IS NULL AND interest_amount IS NULL
                AND principal_disposition IS NULL AND interest_disposition IS NULL
            WHEN transaction_type IN ('coupon', 'dividend', 'distribution') THEN
                amount IS NOT NULL AND quantity IS NULL AND price_per_unit IS NULL
                AND principal_amount IS NULL AND interest_amount IS NULL
                AND principal_disposition IS NULL AND interest_disposition IS NULL
            WHEN transaction_type = 'fee' THEN
                amount IS NOT NULL
                AND ((quantity IS NULL AND price_per_unit IS NULL) OR (quantity IS NOT NULL AND price_per_unit IS NOT NULL))
                AND principal_amount IS NULL AND interest_amount IS NULL
                AND principal_disposition IS NULL AND interest_disposition IS NULL
            WHEN transaction_type = 'maturity' THEN
                principal_amount IS NOT NULL AND interest_amount IS NOT NULL
                AND principal_disposition IS NOT NULL AND interest_disposition IS NOT NULL
                AND amount IS NULL AND quantity IS NULL AND price_per_unit IS NULL
            ELSE 0
        END),
    CONSTRAINT investment_transactions_interest_disposition_check CHECK (interest_disposition IN ('rolled_to_new', 'cash_out')),
    CONSTRAINT investment_transactions_principal_disposition_check CHECK (principal_disposition IN ('rolled_to_new', 'cash_out')),
    CONSTRAINT investment_transactions_transaction_type_check CHECK (transaction_type IN ('buy', 'sell', 'coupon', 'dividend', 'distribution', 'fee', 'maturity')),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (investment_id) REFERENCES investments (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX investment_transactions_investment_date_idx ON investment_transactions (investment_id, transaction_date) WHERE deleted_at IS NULL;
CREATE INDEX investment_transactions_investment_id_idx ON investment_transactions (investment_id) WHERE deleted_at IS NULL;

CREATE TABLE income (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    household_id TEXT NOT NULL,
    date TEXT NOT NULL CHECK (date(date) IS NOT NULL AND date(date) = date),
    amount INTEGER NOT NULL CHECK (amount BETWEEN -9999999999999999 AND 9999999999999999),
    currency TEXT NOT NULL,
    category TEXT NOT NULL,
    description TEXT,
    ownership_type TEXT NOT NULL,
    sole_owner_user_id TEXT,
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    regularity TEXT NOT NULL,
    CONSTRAINT income_amount_check CHECK (amount > 0),
    CONSTRAINT income_category_check CHECK (category IN ('salary', 'business_income', 'rental_income', 'pension', 'interest', 'gift', 'tax_refund', 'insurance_payout', 'other')),
    CONSTRAINT income_check CHECK ((ownership_type = 'sole') = (sole_owner_user_id IS NOT NULL)),
    CONSTRAINT income_ownership_type_check CHECK (ownership_type IN ('sole', 'joint')),
    CONSTRAINT income_regularity_check CHECK (regularity IN ('routine', 'incidental')),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (household_id) REFERENCES households (id),
    FOREIGN KEY (sole_owner_user_id) REFERENCES users (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX income_household_date_idx ON income (household_id, date) WHERE deleted_at IS NULL;

CREATE TABLE fx_rates (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    household_id TEXT NOT NULL,
    year_month TEXT NOT NULL CHECK (date(year_month) IS NOT NULL AND date(year_month) = year_month),
    currency TEXT NOT NULL,
    rate INTEGER NOT NULL CHECK (rate BETWEEN -999999999999999999 AND 999999999999999999),
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (household_id) REFERENCES households (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX fx_rates_household_id_idx ON fx_rates (household_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX fx_rates_household_year_month_currency_idx ON fx_rates (household_id, year_month, currency) WHERE deleted_at IS NULL;

CREATE TABLE inflation_rates (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    household_id TEXT NOT NULL,
    year_month TEXT NOT NULL CHECK (date(year_month) IS NOT NULL AND date(year_month) = year_month),
    rate INTEGER NOT NULL CHECK (rate BETWEEN -999999999 AND 999999999),
    created_by TEXT,
    created_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', created_at) IS NOT NULL AND created_at = strftime('%Y-%m-%dT%H:%M:%fZ', created_at)),
    updated_by TEXT,
    updated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', updated_at) IS NOT NULL AND updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR (strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at) IS NOT NULL AND deleted_at = strftime('%Y-%m-%dT%H:%M:%fZ', deleted_at))),
    FOREIGN KEY (created_by) REFERENCES users (id),
    FOREIGN KEY (household_id) REFERENCES households (id),
    FOREIGN KEY (updated_by) REFERENCES users (id)
) STRICT;

CREATE INDEX inflation_rates_household_id_idx ON inflation_rates (household_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX inflation_rates_household_year_month_idx ON inflation_rates (household_id, year_month) WHERE deleted_at IS NULL;

CREATE TABLE monthly_reports (
    id TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*' AND id GLOB '????????-????-????-????-????????????'),
    household_id TEXT NOT NULL,
    year_month TEXT NOT NULL CHECK (date(year_month) IS NOT NULL AND date(year_month) = year_month),
    generated_at TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', generated_at) IS NOT NULL AND generated_at = strftime('%Y-%m-%dT%H:%M:%fZ', generated_at)),
    nw_total INTEGER NOT NULL DEFAULT 0 CHECK (nw_total BETWEEN -999999999999999999 AND 999999999999999999),
    nw_assets INTEGER NOT NULL DEFAULT 0 CHECK (nw_assets BETWEEN -999999999999999999 AND 999999999999999999),
    nw_liabilities INTEGER NOT NULL DEFAULT 0 CHECK (nw_liabilities BETWEEN -999999999999999999 AND 999999999999999999),
    nw_receivables INTEGER NOT NULL DEFAULT 0 CHECK (nw_receivables BETWEEN -999999999999999999 AND 999999999999999999),
    nw_investments INTEGER NOT NULL DEFAULT 0 CHECK (nw_investments BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_total INTEGER CHECK (earned_income_total IS NULL OR earned_income_total BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_salary INTEGER CHECK (earned_income_salary IS NULL OR earned_income_salary BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_business INTEGER CHECK (earned_income_business IS NULL OR earned_income_business BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_rental INTEGER CHECK (earned_income_rental IS NULL OR earned_income_rental BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_gift INTEGER CHECK (earned_income_gift IS NULL OR earned_income_gift BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_tax_refund INTEGER CHECK (earned_income_tax_refund IS NULL OR earned_income_tax_refund BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_insurance INTEGER CHECK (earned_income_insurance IS NULL OR earned_income_insurance BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_other INTEGER CHECK (earned_income_other IS NULL OR earned_income_other BETWEEN -999999999999999999 AND 999999999999999999),
    investment_return_total INTEGER CHECK (investment_return_total IS NULL OR investment_return_total BETWEEN -999999999999999999 AND 999999999999999999),
    investment_return_stock INTEGER CHECK (investment_return_stock IS NULL OR investment_return_stock BETWEEN -999999999999999999 AND 999999999999999999),
    investment_return_mutual_fund INTEGER CHECK (investment_return_mutual_fund IS NULL OR investment_return_mutual_fund BETWEEN -999999999999999999 AND 999999999999999999),
    investment_return_bond INTEGER CHECK (investment_return_bond IS NULL OR investment_return_bond BETWEEN -999999999999999999 AND 999999999999999999),
    investment_return_gold INTEGER CHECK (investment_return_gold IS NULL OR investment_return_gold BETWEEN -999999999999999999 AND 999999999999999999),
    investment_return_time_deposit INTEGER CHECK (investment_return_time_deposit IS NULL OR investment_return_time_deposit BETWEEN -999999999999999999 AND 999999999999999999),
    asset_value_change INTEGER CHECK (asset_value_change IS NULL OR asset_value_change BETWEEN -999999999999999999 AND 999999999999999999),
    derived_living_expenses INTEGER CHECK (derived_living_expenses IS NULL OR derived_living_expenses BETWEEN -999999999999999999 AND 999999999999999999),
    user_breakdowns TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(user_breakdowns)),
    fx_rates_used TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(fx_rates_used)),
    stale_positions TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(stale_positions)),
    missing_fx TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(missing_fx)),
    earned_income_pension INTEGER CHECK (earned_income_pension IS NULL OR earned_income_pension BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_interest INTEGER CHECK (earned_income_interest IS NULL OR earned_income_interest BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_total_routine INTEGER CHECK (earned_income_total_routine IS NULL OR earned_income_total_routine BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_rental_routine INTEGER CHECK (earned_income_rental_routine IS NULL OR earned_income_rental_routine BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_pension_routine INTEGER CHECK (earned_income_pension_routine IS NULL OR earned_income_pension_routine BETWEEN -999999999999999999 AND 999999999999999999),
    earned_income_interest_routine INTEGER CHECK (earned_income_interest_routine IS NULL OR earned_income_interest_routine BETWEEN -999999999999999999 AND 999999999999999999),
    engine_version INTEGER,
    passive_coupon_cash INTEGER CHECK (passive_coupon_cash IS NULL OR passive_coupon_cash BETWEEN -999999999999999999 AND 999999999999999999),
    investment_return_low INTEGER CHECK (investment_return_low IS NULL OR investment_return_low BETWEEN -999999999999999999 AND 999999999999999999),
    investment_return_medium INTEGER CHECK (investment_return_medium IS NULL OR investment_return_medium BETWEEN -999999999999999999 AND 999999999999999999),
    investment_return_high INTEGER CHECK (investment_return_high IS NULL OR investment_return_high BETWEEN -999999999999999999 AND 999999999999999999),
    investment_value_stock INTEGER CHECK (investment_value_stock IS NULL OR investment_value_stock BETWEEN -999999999999999999 AND 999999999999999999),
    investment_value_mutual_fund INTEGER CHECK (investment_value_mutual_fund IS NULL OR investment_value_mutual_fund BETWEEN -999999999999999999 AND 999999999999999999),
    investment_value_bond INTEGER CHECK (investment_value_bond IS NULL OR investment_value_bond BETWEEN -999999999999999999 AND 999999999999999999),
    investment_value_gold INTEGER CHECK (investment_value_gold IS NULL OR investment_value_gold BETWEEN -999999999999999999 AND 999999999999999999),
    investment_value_time_deposit INTEGER CHECK (investment_value_time_deposit IS NULL OR investment_value_time_deposit BETWEEN -999999999999999999 AND 999999999999999999),
    investment_value_low INTEGER CHECK (investment_value_low IS NULL OR investment_value_low BETWEEN -999999999999999999 AND 999999999999999999),
    investment_value_medium INTEGER CHECK (investment_value_medium IS NULL OR investment_value_medium BETWEEN -999999999999999999 AND 999999999999999999),
    investment_value_high INTEGER CHECK (investment_value_high IS NULL OR investment_value_high BETWEEN -999999999999999999 AND 999999999999999999),
    investment_placement INTEGER CHECK (investment_placement IS NULL OR investment_placement BETWEEN -999999999999999999 AND 999999999999999999),
    write_offs INTEGER CHECK (write_offs IS NULL OR write_offs BETWEEN -999999999999999999 AND 999999999999999999),
    write_off_positions TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(write_off_positions)),
    unsettled_terminations TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(unsettled_terminations)),
    tracking_changes INTEGER CHECK (tracking_changes IS NULL OR tracking_changes BETWEEN -999999999999999999 AND 999999999999999999),
    tracking_change_positions TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(tracking_change_positions)),
    FOREIGN KEY (household_id) REFERENCES households (id)
) STRICT;

CREATE UNIQUE INDEX monthly_reports_household_year_month_idx ON monthly_reports (household_id, year_month);

-- +goose Down
DROP TABLE IF EXISTS monthly_reports;
DROP TABLE IF EXISTS inflation_rates;
DROP TABLE IF EXISTS fx_rates;
DROP TABLE IF EXISTS income;
DROP TABLE IF EXISTS investment_transactions;
DROP TABLE IF EXISTS investment_snapshots;
DROP TABLE IF EXISTS time_deposit_details;
DROP TABLE IF EXISTS gold_details;
DROP TABLE IF EXISTS bond_details;
DROP TABLE IF EXISTS mutual_fund_details;
DROP TABLE IF EXISTS stock_details;
DROP TABLE IF EXISTS investments;
DROP TABLE IF EXISTS receivable_snapshots;
DROP TABLE IF EXISTS receivables;
DROP TABLE IF EXISTS liability_snapshots;
DROP TABLE IF EXISTS liabilities;
DROP TABLE IF EXISTS asset_snapshots;
DROP TABLE IF EXISTS vehicle_details;
DROP TABLE IF EXISTS property_details;
DROP TABLE IF EXISTS bank_account_details;
DROP TABLE IF EXISTS assets;
DROP TABLE IF EXISTS tags;
DROP TABLE IF EXISTS password_reset_tokens;
DROP TABLE IF EXISTS onboarding_handshakes;
DROP TABLE IF EXISTS household_invitations;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS local_credentials;
DROP TABLE IF EXISTS users;
DROP TABLE IF EXISTS households;

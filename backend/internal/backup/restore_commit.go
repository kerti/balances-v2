package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtx"
)

// Commit performs the destructive restore (ADR-0036): in one all-or-nothing
// transaction it wipes the caller's current Household entirely, then loads the
// validated backup verbatim — adopting the backup's Household UUID. Any failure
// rolls the whole thing back, leaving the caller's data exactly as it was
// ("nothing was changed"). The wipe ends every session of the Household, the
// caller's included; the returned restored UUID is the caller's original id in
// the backup, which the handler issues a new session against, so the caller
// stays signed in and everyone else has to sign in again.
//
// For a local (password) caller the credential is carried across the wipe inside
// this transaction (ADR-0039): the bootstrap row's password hash is stashed
// before the wipe and re-inserted against the restored UUID after load, so the
// hash moves DB-row→DB-row and is never read from or written to the backup file.
// A Google caller has no local credential and re-links by google_sub, so nothing
// is carried.
//
// Callers MUST Parse + Validate the envelope first — Commit trusts that the
// graph is internally consistent and that the caller belongs to the backup.
// An Envelope built in Go rather than by Parse carries no key presence, so
// Validate cannot refuse an omitted key in it (INV-BACKUP-20).
func Commit(ctx context.Context, pool *sql.DB, env *Envelope, caller Caller) (uuid.UUID, error) {
	ctx, tx, err := dbtx.Begin(ctx, pool, nil)
	if err != nil {
		return uuid.Nil, fmt.Errorf("restore: begin tx: %w", err)
	}
	// Rollback is a no-op once Commit succeeds; on any early return it undoes the
	// whole wipe+load so the caller's data is left untouched.
	defer func() { _ = tx.Rollback() }()

	q := db.New(tx)

	// Stash the local caller's password hash before the wipe deletes it. A Google
	// caller (or a local caller who somehow lacks a credential row) carries
	// nothing — sql.ErrNoRows is not an error here.
	var stashedHash *string
	if caller.GoogleSub == nil {
		cred, e := q.GetLocalCredentialByUserID(ctx, caller.UserID)
		switch {
		case e == nil:
			stashedHash = &cred.PasswordHash
		case errors.Is(e, sql.ErrNoRows):
			// no credential to carry
		default:
			return uuid.Nil, fmt.Errorf("restore: stash credential: %w", e)
		}
	}

	if err := wipeHousehold(ctx, tx.Tx, caller.HouseholdID); err != nil {
		return uuid.Nil, err
	}
	if err := loadHousehold(ctx, tx.Tx, &env.Household); err != nil {
		return uuid.Nil, err
	}

	// The caller's restored (backup's original) UUID. Validate already proved the
	// match, so a miss here is defensive.
	restoredID, ok := matchCaller(env, caller)
	if !ok {
		return uuid.Nil, ErrNotMemberOfBackup
	}

	// Re-bind the carried credential to the restored UUID so a local restorer keeps
	// their password (DB-row→DB-row, nothing from the file — ADR-0039).
	if stashedHash != nil {
		if _, err := q.UpsertLocalCredential(ctx, db.UpsertLocalCredentialParams{
			UserID:       restoredID,
			PasswordHash: *stashedHash,
			Now:          tx.Now,
		}); err != nil {
			return uuid.Nil, fmt.Errorf("restore: re-bind credential: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return uuid.Nil, fmt.Errorf("restore: commit tx: %w", err)
	}
	return restoredID, nil
}

// wipeDeletes empties one Household in strict child→parent order. The schema has
// no ON DELETE CASCADE rules, so every dependent row is removed explicitly
// before its parent; tables without a household_id column are scoped through
// their parent. Derived/cached and invitation/session rows are not part of a
// backup but reference the Household or its users, so they are wiped too. The
// lone UPDATE breaks the non-deferrable households<->users FK cycle: the
// Household's audit columns point at users we are about to delete. ?1 is the
// Household id.
var wipeDeletes = []string{
	// History: snapshots + the investment ledger (reference positions + users).
	`DELETE FROM asset_snapshots         WHERE asset_id       IN (SELECT id FROM assets      WHERE household_id = ?1)`,
	`DELETE FROM liability_snapshots     WHERE liability_id   IN (SELECT id FROM liabilities WHERE household_id = ?1)`,
	`DELETE FROM receivable_snapshots    WHERE receivable_id  IN (SELECT id FROM receivables WHERE household_id = ?1)`,
	`DELETE FROM investment_snapshots    WHERE investment_id  IN (SELECT id FROM investments WHERE household_id = ?1)`,
	`DELETE FROM investment_transactions WHERE investment_id  IN (SELECT id FROM investments WHERE household_id = ?1)`,
	// Position detail tables (1:1 with their position).
	`DELETE FROM bank_account_details    WHERE asset_id       IN (SELECT id FROM assets      WHERE household_id = ?1)`,
	`DELETE FROM property_details        WHERE asset_id       IN (SELECT id FROM assets      WHERE household_id = ?1)`,
	`DELETE FROM vehicle_details         WHERE asset_id       IN (SELECT id FROM assets      WHERE household_id = ?1)`,
	`DELETE FROM stock_details           WHERE investment_id  IN (SELECT id FROM investments WHERE household_id = ?1)`,
	`DELETE FROM mutual_fund_details     WHERE investment_id  IN (SELECT id FROM investments WHERE household_id = ?1)`,
	`DELETE FROM bond_details            WHERE investment_id  IN (SELECT id FROM investments WHERE household_id = ?1)`,
	`DELETE FROM gold_details            WHERE investment_id  IN (SELECT id FROM investments WHERE household_id = ?1)`,
	`DELETE FROM time_deposit_details    WHERE investment_id  IN (SELECT id FROM investments WHERE household_id = ?1)`,
	// Not in the backup, but they reference the Household/users and would block it.
	`DELETE FROM monthly_reports         WHERE household_id = ?1`,
	`DELETE FROM household_invitations   WHERE household_id = ?1`,
	// Standalone flows.
	`DELETE FROM income                  WHERE household_id = ?1`,
	`DELETE FROM fx_rates                WHERE household_id = ?1`,
	`DELETE FROM inflation_rates         WHERE household_id = ?1`,
	// Positions (now free of detail/history/invitation references).
	`DELETE FROM assets                  WHERE household_id = ?1`,
	`DELETE FROM investments             WHERE household_id = ?1`,
	`DELETE FROM liabilities             WHERE household_id = ?1`,
	`DELETE FROM receivables             WHERE household_id = ?1`,
	// Tags (referenced by positions, now gone).
	`DELETE FROM tags                    WHERE household_id = ?1`,
	// Null the Household's audit columns so deleting its users no longer violates
	// the households<->users FK, then drop sessions → users → the Household.
	`UPDATE households SET created_by = NULL, updated_by = NULL WHERE id = ?1`,
	`DELETE FROM sessions                WHERE user_id        IN (SELECT id FROM users WHERE household_id = ?1)`,
	`DELETE FROM users                   WHERE household_id = ?1`,
	`DELETE FROM households              WHERE id = ?1`,
}

func wipeHousehold(ctx context.Context, tx *sql.Tx, hid uuid.UUID) error {
	for _, stmt := range wipeDeletes {
		if _, err := tx.ExecContext(ctx, stmt, hid); err != nil {
			return fmt.Errorf("restore wipe: %w", err)
		}
	}
	return nil
}

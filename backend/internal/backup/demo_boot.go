package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/kerti/balances-v2/backend/internal/auth"
	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtx"
	"github.com/kerti/balances-v2/backend/internal/identity"
)

var (
	errNotDemoDatabase = errors.New("BALANCES_DEMO_MODE is set, but this database holds a login other than the demo's: " +
		"unset BALANCES_DEMO_MODE, or point BALANCES_DATABASE_PATH at an empty database")
	errUnfinishedDemoDatabase = errors.New("BALANCES_DEMO_MODE is set, but this database holds data without the demo's login " +
		"(a seed that did not finish, or not a demo's database): delete the database file, " +
		"or point BALANCES_DATABASE_PATH at an empty one")
)

// PrepareDemo readies the database for the public demo at boot, after the
// migrations and before the server listens (ADR-0060 R6): it seeds an empty one,
// leaves a seeded one as it is, and refuses any other, so the setting cannot be
// turned on over a real Household. It never wipes.
func PrepareDemo(ctx context.Context, pool *sql.DB, email, password string) error {
	demoEmail, ok := auth.NormalizeEmail(email)
	if !ok {
		return errors.New("BALANCES_DEMO_MODE is set, but BALANCES_DEMO_EMAIL is not an email address")
	}
	q := dbtx.NewQueries(pool)

	accounts, err := q.ListSignInAccountsAllHouseholds(ctx)
	if err != nil {
		return fmt.Errorf("demo boot: list logins: %w", err)
	}
	seeded := false
	for _, a := range accounts {
		if stored, _ := auth.NormalizeEmail(a.Email); stored != demoEmail {
			return errNotDemoDatabase
		}
		seeded = seeded || a.HasPassword
	}
	if seeded {
		return nil
	}

	holdsData, err := q.DatabaseHoldsHouseholdData(ctx)
	if err != nil {
		return fmt.Errorf("demo boot: look for data: %w", err)
	}
	if holdsData {
		return errUnfinishedDemoDatabase
	}
	return seedDemoHousehold(ctx, pool, q, demoEmail, password)
}

// seedDemoHousehold founds the demo Household: a credentialed local User any
// visitor signs in as, a credential-less second member for SoleOwner/Joint
// attribution realism, and the toy history (ADR-0041).
//
// The repos each run their own transaction, so this is not atomic. The
// credential is therefore written last: it is what PrepareDemo reads as "seeded",
// and a seed that dies before it is refused rather than served.
func seedDemoHousehold(ctx context.Context, pool *sql.DB, q *db.Queries, email, password string) error {
	hash, err := auth.HashPassword(password)
	if err != nil {
		return fmt.Errorf("demo seed: hash password: %w", err)
	}
	now := dbtx.Clock(nil).Now()

	household, err := q.CreateHousehold(ctx, db.CreateHouseholdParams{
		DisplayName:       "Demo Household",
		ReportingCurrency: "IDR",
		NewID:             uuid.New(),
		Now:               now,
	})
	if err != nil {
		return fmt.Errorf("demo seed: create household: %w", err)
	}
	// Multi-currency is off by default (CreateHousehold has no such column);
	// flipped on here so the seeded USD positions (demo_seed.go) actually
	// convert into nw_total instead of having their raw digits summed in as
	// if they were IDR (ADR-0002 — the converter no-ops entirely when this is
	// false, silently, with no missing-fx warning either).
	if _, err := q.UpdateHouseholdSettings(ctx, db.UpdateHouseholdSettingsParams{
		ID:                     household.ID,
		DisplayName:            household.DisplayName,
		ReportingCurrency:      household.ReportingCurrency,
		MultiCurrencyEnabled:   true,
		AssumedAnnualInflation: household.AssumedAnnualInflation,
		Now:                    now,
	}); err != nil {
		return fmt.Errorf("demo seed: enable multi-currency: %w", err)
	}

	demoUser, err := q.CreateLocalUser(ctx, db.CreateLocalUserParams{
		HouseholdID: household.ID,
		DisplayName: "Demo",
		Email:       email,
		Locale:      "en-GB",
		TimeZone:    demoTimeZone,
		NewID:       uuid.New(),
		Now:         now,
	})
	if err != nil {
		return fmt.Errorf("demo seed: create demo user: %w", err)
	}

	// A second, credential-less member — never logged into — purely so
	// SoleOwner/Joint ownership attribution has someone besides "Demo" to point
	// at in the UI. Dormant in the ADR-0039 sense: a real row, no
	// local_credentials, created_by ties it to the demo user as the founder.
	member2, err := q.CreateLocalUser(ctx, db.CreateLocalUserParams{
		HouseholdID: household.ID,
		DisplayName: "Alex",
		Email:       "alex+" + email,
		Locale:      "en-GB",
		TimeZone:    demoTimeZone,
		CreatedBy:   &demoUser.ID,
		NewID:       uuid.New(),
		Now:         now,
	})
	if err != nil {
		return fmt.Errorf("demo seed: create second member: %w", err)
	}

	if err := seedDemoData(identity.WithUser(ctx, demoUser), pool, demoUser.ID, member2.ID); err != nil {
		return err
	}

	if _, err := q.UpsertLocalCredential(ctx, db.UpsertLocalCredentialParams{
		UserID:       demoUser.ID,
		PasswordHash: hash,
		Now:          now,
	}); err != nil {
		return fmt.Errorf("demo seed: set demo credential: %w", err)
	}
	return nil
}

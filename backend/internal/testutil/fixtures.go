package testutil

import (
	"context"
	"testing"
	"time"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/dbtx"

	"github.com/google/uuid"
)

// Now is the wall-clock instant a test hands to a query that sets one: tests
// that call the generated queries directly take the clock the way the repos
// do, as a parameter (ADR-0060 R2).
func Now() dbtime.Instant {
	return dbtx.Timestamp(time.Now())
}

// CreateHouseholdWithUser creates a household and a single user within it,
// bypassing the OAuth flow. Returns the persisted User row, suitable for
// passing into identity.WithUser to simulate an authenticated request.
func CreateHouseholdWithUser(t *testing.T, q *db.Queries, displayName string) db.User {
	t.Helper()
	ctx := context.Background()

	household, err := q.CreateHousehold(ctx, db.CreateHouseholdParams{
		DisplayName:       displayName + "'s Household",
		ReportingCurrency: "IDR",
		NewID:             uuid.New(),
		Now:               Now(),
	})
	if err != nil {
		t.Fatalf("CreateHousehold(%s): %v", displayName, err)
	}

	user, err := q.CreateUser(ctx, db.CreateUserParams{
		HouseholdID: household.ID,
		DisplayName: displayName,
		Email:       displayName + "@example.com",
		GoogleSub:   "test-sub-" + displayName,
		Locale:      "id-ID",
		TimeZone:    "Asia/Jakarta",
		CreatedBy:   nil,
		NewID:       uuid.New(),
		Now:         Now(),
	})
	if err != nil {
		t.Fatalf("CreateUser(%s): %v", displayName, err)
	}

	return user
}

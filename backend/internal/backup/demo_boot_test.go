package backup

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/kerti/balances-v2/backend/internal/auth"
	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

const (
	testDemoEmail    = "demo@balances.local"
	testDemoPassword = "BalancesDemo!2026"
)

// demoTables are the tables a seed writes to, enough to show it did or did not.
var demoTables = []string{
	"households", "users", "local_credentials", "tags", "fx_rates", "inflation_rates",
	"assets", "asset_snapshots", "investments", "investment_snapshots", "investment_transactions",
	"liabilities", "receivables", "income",
}

// rowCounts is a raw COUNT(*) per table: no soft-delete or expiry filter can hide
// a row from it.
func rowCounts(t *testing.T, pool *sql.DB) map[string]int {
	t.Helper()
	out := make(map[string]int, len(demoTables))
	for _, table := range demoTables {
		var n int
		if err := pool.QueryRowContext(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		out[table] = n
	}
	return out
}

func assertUnchanged(t *testing.T, before, after map[string]int) {
	t.Helper()
	for _, table := range demoTables {
		if before[table] != after[table] {
			t.Errorf("%s rows = %d, want %d: a refused or repeated boot must write nothing", table, after[table], before[table])
		}
	}
}

var bootedDemo testutil.Template

// demoDatabase is a database of the test's own that the demo has already booted on.
// The seed runs once for the package: every test that needs it starts from a copy.
func demoDatabase(t *testing.T) *testutil.TestDB {
	t.Helper()
	return bootedDemo.Copy(t, func(tdb *testutil.TestDB) {
		if err := PrepareDemo(context.Background(), tdb.Pool, testDemoEmail, testDemoPassword); err != nil {
			t.Fatalf("first boot: %v", err)
		}
	})
}

func addHousehold(t *testing.T, q *db.Queries) db.Household {
	t.Helper()
	h, err := q.CreateHousehold(context.Background(), db.CreateHouseholdParams{
		DisplayName: "Real Household", ReportingCurrency: "IDR", NewID: uuid.New(), Now: testutil.Now(),
	})
	if err != nil {
		t.Fatalf("create household: %v", err)
	}
	return h
}

// addMember adds a user who cannot sign in: no google_sub, no password.
func addMember(t *testing.T, q *db.Queries, hid uuid.UUID, email string) db.User {
	t.Helper()
	u, err := q.CreateLocalUser(context.Background(), db.CreateLocalUserParams{
		HouseholdID: hid, DisplayName: "Member", Email: email, Locale: "en-GB",
		TimeZone: demoTimeZone, NewID: uuid.New(), Now: testutil.Now(),
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	return u
}

func givePassword(t *testing.T, q *db.Queries, uid uuid.UUID) {
	t.Helper()
	hash, err := auth.HashPassword("a-real-persons-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpsertLocalCredential(context.Background(), db.UpsertLocalCredentialParams{
		UserID: uid, PasswordHash: hash, Now: testutil.Now(),
	}); err != nil {
		t.Fatalf("set password: %v", err)
	}
}

func addGoogleUser(t *testing.T, q *db.Queries, hid uuid.UUID, email, sub string) db.User {
	t.Helper()
	u, err := q.CreateUser(context.Background(), db.CreateUserParams{
		HouseholdID: hid, DisplayName: "Real", Email: email, GoogleSub: sub,
		Locale: "en-GB", TimeZone: demoTimeZone, NewID: uuid.New(), Now: testutil.Now(),
	})
	if err != nil {
		t.Fatalf("create google user: %v", err)
	}
	return u
}

// covers: INV-BACKUP-15
func TestPrepareDemo_SeedsAnEmptyDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)

	// The configured email is stored the way sign-in will look it up.
	if err := PrepareDemo(ctx, tdb.Pool, "  Demo@Balances.Local ", testDemoPassword); err != nil {
		t.Fatalf("PrepareDemo: %v", err)
	}

	user, err := q.GetUserByEmail(ctx, testDemoEmail)
	if err != nil {
		t.Fatalf("get demo user: %v", err)
	}
	if user.CreatedBy != nil {
		t.Error("the demo user must be the founder (created_by NULL)")
	}
	cred, err := q.GetLocalCredentialByUserID(ctx, user.ID)
	if err != nil {
		t.Fatalf("get demo credential: %v", err)
	}
	if ok, err := auth.VerifyPassword(testDemoPassword, cred.PasswordHash); err != nil || !ok {
		t.Errorf("configured demo password does not verify: ok=%v err=%v", ok, err)
	}
	household, err := q.GetHouseholdByID(ctx, user.HouseholdID)
	if err != nil {
		t.Fatalf("get household: %v", err)
	}
	if !household.MultiCurrencyEnabled || household.ReportingCurrency != "IDR" {
		t.Errorf("household = %s multi-currency %v, want IDR with multi-currency on (the seed holds USD)",
			household.ReportingCurrency, household.MultiCurrencyEnabled)
	}

	got := rowCounts(t, tdb.Pool)
	if got["households"] != 1 || got["users"] != 2 || got["local_credentials"] != 1 {
		t.Errorf("households/users/credentials = %d/%d/%d, want 1/2/1 (the second member has none)",
			got["households"], got["users"], got["local_credentials"])
	}
	for _, table := range demoTables {
		if got[table] == 0 {
			t.Errorf("%s is empty after the seed", table)
		}
	}
}

// covers: INV-BACKUP-15
func TestPrepareDemo_DoesNotReseedADemoDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tdb := demoDatabase(t)
	// What a visitor did must survive a second boot on the same file.
	if _, err := tdb.Pool.ExecContext(ctx, "UPDATE households SET display_name = 'Visitor Was Here'"); err != nil {
		t.Fatal(err)
	}
	before := rowCounts(t, tdb.Pool)

	if err := PrepareDemo(ctx, tdb.Pool, testDemoEmail, testDemoPassword); err != nil {
		t.Fatalf("second boot: %v", err)
	}

	assertUnchanged(t, before, rowCounts(t, tdb.Pool))
	var name string
	if err := tdb.Pool.QueryRowContext(ctx, "SELECT display_name FROM households").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "Visitor Was Here" {
		t.Errorf("household name = %q: the demo was wiped or reseeded", name)
	}
}

func assertRefused(t *testing.T, pool *sql.DB, emails ...string) {
	t.Helper()
	before := rowCounts(t, pool)

	err := PrepareDemo(context.Background(), pool, testDemoEmail, testDemoPassword)
	if err == nil {
		t.Fatal("PrepareDemo: booted a database that is not the demo's")
	}
	if !strings.Contains(err.Error(), "BALANCES_DEMO_MODE") {
		t.Errorf("error %q does not name BALANCES_DEMO_MODE", err)
	}
	// The error lands in a log: nobody's address goes with it.
	for _, email := range append(emails, "@") {
		if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(email)) {
			t.Errorf("error %q prints an email address", err)
		}
	}
	assertUnchanged(t, before, rowCounts(t, pool))
}

// covers: INV-BACKUP-21
func TestPrepareDemo_RefusesAnotherLogin(t *testing.T) {
	t.Parallel()
	t.Run("a Google account", func(t *testing.T) {
		tdb := testutil.NewTestDB(t)
		q := db.New(tdb.Pool)
		addGoogleUser(t, q, addHousehold(t, q).ID, "someone@example.com", "sub-1")
		assertRefused(t, tdb.Pool, "someone@example.com")
	})
	t.Run("a password account", func(t *testing.T) {
		tdb := testutil.NewTestDB(t)
		q := db.New(tdb.Pool)
		givePassword(t, q, addMember(t, q, addHousehold(t, q).ID, "someone@example.com").ID)
		assertRefused(t, tdb.Pool, "someone@example.com")
	})
	t.Run("another household beside the demo", func(t *testing.T) {
		tdb := demoDatabase(t)
		q := db.New(tdb.Pool)
		addGoogleUser(t, q, addHousehold(t, q).ID, "someone@example.com", "sub-1")
		assertRefused(t, tdb.Pool, "someone@example.com")
	})
}

// Anything already in the file that is not a finished demo is left alone: the
// seed never writes on top of data.
//
// covers: INV-BACKUP-21
func TestPrepareDemo_RefusesDataWithoutTheDemoLogin(t *testing.T) {
	t.Run("a household with no users", func(t *testing.T) {
		tdb := testutil.NewTestDB(t)
		addHousehold(t, db.New(tdb.Pool))
		assertRefused(t, tdb.Pool)
	})
	t.Run("members who cannot sign in", func(t *testing.T) {
		tdb := testutil.NewTestDB(t)
		q := db.New(tdb.Pool)
		addMember(t, q, addHousehold(t, q).ID, "someone@example.com")
		assertRefused(t, tdb.Pool, "someone@example.com")
	})
	t.Run("the demo's email without a password", func(t *testing.T) {
		tdb := testutil.NewTestDB(t)
		q := db.New(tdb.Pool)
		addGoogleUser(t, q, addHousehold(t, q).ID, testDemoEmail, "sub-1")
		assertRefused(t, tdb.Pool)
	})
	t.Run("only a removed login", func(t *testing.T) {
		tdb := testutil.NewTestDB(t)
		q := db.New(tdb.Pool)
		u := addGoogleUser(t, q, addHousehold(t, q).ID, "someone@example.com", "sub-1")
		softDeleteUser(t, tdb.Pool, u.ID)
		assertRefused(t, tdb.Pool, "someone@example.com")
	})
}

func softDeleteUser(t *testing.T, pool *sql.DB, id uuid.UUID) {
	t.Helper()
	if _, err := pool.ExecContext(context.Background(),
		"UPDATE users SET deleted_at = ?2 WHERE id = ?1", id, testutil.Now()); err != nil {
		t.Fatalf("soft-delete user: %v", err)
	}
}

// An account that cannot sign in is not a login: a removed one, or a member with
// no credential.
//
// covers: INV-BACKUP-21
func TestPrepareDemo_BootsBesideAccountsThatCannotSignIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tdb := demoDatabase(t)
	q := db.New(tdb.Pool)
	other := addHousehold(t, q).ID
	addMember(t, q, other, "dormant@example.com")
	removed := addGoogleUser(t, q, other, "removed@example.com", "sub-1")
	softDeleteUser(t, tdb.Pool, removed.ID)
	before := rowCounts(t, tdb.Pool)

	// The stored address and the configured one are compared as sign-in compares them.
	if err := PrepareDemo(ctx, tdb.Pool, " DEMO@balances.local ", testDemoPassword); err != nil {
		t.Fatalf("PrepareDemo: %v", err)
	}
	assertUnchanged(t, before, rowCounts(t, tdb.Pool))
}

// A seed that dies, even at its last step, fails the boot and leaves no login,
// so the next boot on that file refuses it instead of serving a partial demo.
//
// covers: INV-BACKUP-15, INV-BACKUP-21
func TestPrepareDemo_AHalfSeededDatabaseIsNeitherServedNorToppedUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tdb := testutil.NewTestDB(t)
	if _, err := tdb.Pool.ExecContext(ctx,
		`CREATE TRIGGER die BEFORE INSERT ON inflation_rates BEGIN SELECT RAISE(ABORT, 'seed died'); END`); err != nil {
		t.Fatal(err)
	}

	err := PrepareDemo(ctx, tdb.Pool, testDemoEmail, testDemoPassword)
	if err == nil || !strings.Contains(err.Error(), "seed died") {
		t.Fatalf("PrepareDemo: err = %v, want the seed's failure", err)
	}
	got := rowCounts(t, tdb.Pool)
	if got["households"] != 1 || got["assets"] == 0 {
		t.Fatalf("households/assets = %d/%d: the test needs a seed that got part of the way", got["households"], got["assets"])
	}
	if got["local_credentials"] != 0 {
		t.Error("a half-seeded database has a working login")
	}

	if _, err := tdb.Pool.ExecContext(ctx, "DROP TRIGGER die"); err != nil {
		t.Fatal(err)
	}
	assertRefused(t, tdb.Pool)
}

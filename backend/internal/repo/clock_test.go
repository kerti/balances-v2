package repo_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/identity"
	"github.com/kerti/balances-v2/backend/internal/repo"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// The application's clock replaces the database's clock (ADR-0060 R2). A unit
// of work reads it once and every row it writes carries that one instant,
// because the cascade-undo queries and `archivedWith` match rows by *equal*
// instants. These tests drive the repos with a fake clock that advances once per
// reading, so a unit that read twice would stamp two instants and fail, and a
// frozen-by-accident instant could not hide behind the real clock's ordering.

// stepClock advances 90 minutes per reading. Instants keep a microsecond
// fraction so a stored value that lost precision would not equal the reading.
type stepClock struct {
	mu    sync.Mutex
	at    time.Time
	reads int
}

func newStepClock() *stepClock {
	return &stepClock{at: time.Date(2026, time.March, 10, 9, 0, 0, 123456000, time.UTC)}
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	c.at = c.at.Add(90 * time.Minute)
	return c.at
}

// last is the most recent reading, i.e. the instant the unit of work just run
// stamped (when it read exactly once).
func (c *stepClock) last() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *stepClock) readCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

// instantOf reads one timestamptz column of one row by raw SQL, so a guarded
// getter that hides archived rows cannot fake the answer.
func instantOf(t *testing.T, pool *sql.DB, table, col string, id uuid.UUID) *time.Time {
	t.Helper()
	var at dbtime.Instant
	if err := pool.QueryRowContext(context.Background(), "SELECT "+col+" FROM "+table+" WHERE id = ?1", id).Scan(&at); err != nil {
		t.Fatalf("read %s.%s: %v", table, col, err)
	}
	if !at.Valid {
		return nil
	}
	return &at.Time
}

func requireInstant(t *testing.T, what string, got *time.Time, want time.Time) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = NULL, want %s", what, want.Format(time.RFC3339Nano))
		return
	}
	// An instant is stored at the millisecond (R3): the loss is declared here.
	want = dbtime.NewInstant(want).Truncated().Time
	if !got.Equal(want) {
		t.Errorf("%s = %s, want %s", what, got.UTC().Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
}

// requireOneReading fails unless exactly one clock reading happened since
// before: the unit of work read the clock once, not once per statement.
func requireOneReading(t *testing.T, clk *stepClock, before int, what string) {
	t.Helper()
	if got := clk.readCount() - before; got != 1 {
		t.Fatalf("%s read the clock %d times, want exactly once per unit of work", what, got)
	}
}

func countRows(t *testing.T, pool *sql.DB, sql string, args ...any) int {
	t.Helper()
	var n int
	// A time.Time argument is an instant: it goes in as the stored form.
	for i, a := range args {
		if at, ok := a.(time.Time); ok {
			args[i] = dbtime.NewInstant(at)
		}
	}
	if err := pool.QueryRowContext(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

// TestClock_CascadeDeleteAndUndo_OneInstant: deleting a Position stamps the
// parent and every child it cascades to with the one instant the unit of work
// read, and the undo finds exactly those children by it (the five un-cascade
// queries), restoring them and leaving a child archived earlier alone.
//
// covers: INV-SOFT-DELETE-05, INV-SOFT-DELETE-12
func TestClock_CascadeDeleteAndUndo_OneInstant(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)
	alice := identity.WithUser(context.Background(), testutil.CreateHouseholdWithUser(t, q, "Alice"))

	clk := newStepClock()
	opt := repo.WithClock(clk.Now)
	undoFor := map[string]func(context.Context, uuid.UUID) error{
		"asset":      repo.NewAssetRepo(tdb.Pool, opt).UndoDeleteBankAccount,
		"liability":  repo.NewLiabilityRepo(tdb.Pool, opt).UndoDeleteLiability,
		"receivable": repo.NewReceivableRepo(tdb.Pool, opt).UndoDeleteReceivable,
		"investment": repo.NewInvestmentRepo(tdb.Pool, opt).UndoDeleteStock,
	}

	for _, g := range cascadeGroups() {
		t.Run(g.name, func(t *testing.T) {
			id, del := g.build(alice, t, tdb.Pool, "Clocked "+g.name, opt)

			before := clk.readCount()
			if err := del(alice); err != nil {
				t.Fatalf("delete: %v", err)
			}
			requireOneReading(t, clk, before, "the delete")
			deletedAt := clk.last()

			requireInstant(t, g.parent+".deleted_at", instantOf(t, tdb.Pool, g.parent, "deleted_at", id), deletedAt)
			requireInstant(t, g.parent+".updated_at", instantOf(t, tdb.Pool, g.parent, "updated_at", id), deletedAt)
			for _, c := range g.children {
				total := countRows(t, tdb.Pool, "SELECT count(*) FROM "+c.table+" WHERE "+c.fkCol+" = ?1", id)
				stamped := countRows(t, tdb.Pool, "SELECT count(*) FROM "+c.table+" WHERE "+c.fkCol+" = ?1 AND deleted_at = ?2", id, deletedAt)
				if total == 0 || stamped != total {
					t.Errorf("%s: %d of %d children carry the delete's instant, want all", c.table, stamped, total)
				}
			}

			before = clk.readCount()
			if err := undoFor[g.name](alice, id); err != nil {
				t.Fatalf("undo: %v", err)
			}
			requireOneReading(t, clk, before, "the undo")

			if ts := instantOf(t, tdb.Pool, g.parent, "deleted_at", id); ts != nil {
				t.Errorf("%s still deleted after its undo", g.parent)
			}
			requireInstant(t, g.parent+".updated_at after undo", instantOf(t, tdb.Pool, g.parent, "updated_at", id), clk.last())
			for _, c := range g.children {
				if live := countLiveChildren(t, tdb.Pool, c.table, c.fkCol, id); live == 0 {
					t.Errorf("%s: no child came back with its parent", c.table)
				}
			}
		})
	}

	t.Run("a child archived earlier keeps its own instant", func(t *testing.T) {
		r := repo.NewAssetRepo(tdb.Pool, opt)
		acct := newBankAccount(alice, t, r, "Earlier archive")
		var keep, gone uuid.UUID
		for i, ym := range []time.Time{ymUTC(2026, time.January), ymUTC(2026, time.February)} {
			snap, err := r.CreateAssetSnapshot(alice, repo.CreateAssetSnapshotParams{
				AssetID: acct.Asset.ID, YearMonth: ym, Amount: decimal.NewFromInt(100), Currency: "IDR",
			})
			if err != nil {
				t.Fatalf("CreateAssetSnapshot: %v", err)
			}
			if i == 0 {
				keep = snap.ID
			} else {
				gone = snap.ID
			}
		}
		before := clk.readCount()
		if err := r.DeleteAssetSnapshot(alice, gone); err != nil {
			t.Fatalf("DeleteAssetSnapshot: %v", err)
		}
		requireOneReading(t, clk, before, "the snapshot delete")
		earlier := clk.last()

		if err := r.DeleteBankAccount(alice, acct.Asset.ID); err != nil {
			t.Fatalf("DeleteBankAccount: %v", err)
		}
		cascade := clk.last()
		if cascade.Equal(earlier) {
			t.Fatal("the position delete read the same instant as the earlier snapshot delete")
		}
		requireInstant(t, "earlier-archived snapshot after the cascade", instantOf(t, tdb.Pool, "asset_snapshots", "deleted_at", gone), earlier)
		requireInstant(t, "cascaded snapshot", instantOf(t, tdb.Pool, "asset_snapshots", "deleted_at", keep), cascade)

		if err := r.UndoDeleteBankAccount(alice, acct.Asset.ID); err != nil {
			t.Fatalf("UndoDeleteBankAccount: %v", err)
		}
		if ts := instantOf(t, tdb.Pool, "asset_snapshots", "deleted_at", keep); ts != nil {
			t.Error("the cascaded snapshot stayed archived after the undo")
		}
		requireInstant(t, "earlier-archived snapshot after the undo", instantOf(t, tdb.Pool, "asset_snapshots", "deleted_at", gone), earlier)
	})
}

// TestClock_ReplaceUndoAndMove_ShareOneInstant: a replace (Edit) and a move each
// archive the old row and insert the new one inside one unit of work, so the
// archived row's deleted_at equals the new row's created_at, and the two undos
// accept exactly those pairs. A row archived by an earlier unit of work carries
// a different instant and is refused.
//
// covers: INV-SOFT-DELETE-09, INV-SOFT-DELETE-10, INV-SOFT-DELETE-13
func TestClock_ReplaceUndoAndMove_ShareOneInstant(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)
	alice := identity.WithUser(context.Background(), testutil.CreateHouseholdWithUser(t, q, "Alice"))

	clk := newStepClock()
	opt := repo.WithClock(clk.Now)
	groups := replaceGroups(tdb.Pool, opt)
	undos := undoSnapOpsFor(tdb.Pool, opt)
	moves := moveOpsFor(tdb.Pool, opt)

	for i, g := range groups {
		t.Run(g.name, func(t *testing.T) {
			t.Run("replace and undo-replace", func(t *testing.T) {
				pos := g.newPosition(t, alice)
				orig := g.create(t, alice, pos, replSep, rd("100"))

				before := clk.readCount()
				repl, replaced, err := g.edit(alice, orig, rd("250"), "IDR", nil)
				if err != nil || replaced == nil || *replaced != orig {
					t.Fatalf("edit: replacement=%v replaced=%v err=%v", repl, replaced, err)
				}
				requireOneReading(t, clk, before, "the replace")
				at := clk.last()
				requireInstant(t, "archived original deleted_at", instantOf(t, tdb.Pool, g.table, "deleted_at", orig), at)
				requireInstant(t, "replacement created_at", instantOf(t, tdb.Pool, g.table, "created_at", repl), at)

				// A third write archives the replacement in a later unit of work: the
				// original is now an *older* archived row of the slot, and the pair
				// (original, newest) no longer shares an instant.
				newest, _, err := g.edit(alice, repl, rd("400"), "IDR", nil)
				if err != nil {
					t.Fatalf("second edit: %v", err)
				}
				if err := undos[i].undoReplace(alice, orig, newest); !errors.Is(err, repo.ErrUndoReplacementChanged) {
					t.Fatalf("undo of an older archived row = %v, want ErrUndoReplacementChanged", err)
				}
				requireOneLive(t, tdb.Pool, g, pos, replSep, &newest, "400", 2)

				// The row the newest write archived is accepted.
				before = clk.readCount()
				if err := undos[i].undoReplace(alice, repl, newest); err != nil {
					t.Fatalf("undo of the row the write archived: %v", err)
				}
				requireOneReading(t, clk, before, "the undo-replace")
				requireOneLive(t, tdb.Pool, g, pos, replSep, &repl, "250", 2)
			})

			t.Run("move and undo-move", func(t *testing.T) {
				pos := g.newPosition(t, alice)
				taken := g.create(t, alice, pos, replSep, rd("50"))
				orig := g.create(t, alice, pos, replOct, rd("100"))

				before := clk.readCount()
				live, displaced, err := moves[i].move(alice, orig, replSep)
				if err != nil || displaced == nil || *displaced != taken {
					t.Fatalf("move: live=%s displaced=%v err=%v", live, displaced, err)
				}
				requireOneReading(t, clk, before, "the move")
				at := clk.last()
				requireInstant(t, "archived original deleted_at", instantOf(t, tdb.Pool, g.table, "deleted_at", orig), at)
				requireInstant(t, "displaced target deleted_at", instantOf(t, tdb.Pool, g.table, "deleted_at", taken), at)
				requireInstant(t, "moved row created_at", instantOf(t, tdb.Pool, g.table, "created_at", live), at)

				before = clk.readCount()
				if err := moves[i].undoMove(alice, orig, live, displaced); err != nil {
					t.Fatalf("undo move: %v", err)
				}
				requireOneReading(t, clk, before, "the undo-move")
				requireOneLive(t, tdb.Pool, g, pos, replOct, &orig, "100", 0)
				requireOneLive(t, tdb.Pool, g, pos, replSep, &taken, "50", 1)
			})
		})
	}
}

// TestClock_TaggableItems_MonthStartInUserZone: the Tags page's "active or
// terminated this month" boundary is the first of the month in the requesting
// User's time zone at the app's clock, not the database session's zone and not
// UTC (ADR-0060 R2). A position terminated on 20 January is listed while it is
// still January for the User and gone once it is February for them.
//
// covers: INV-TAGS-08
func TestClock_TaggableItems_MonthStartInUserZone(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	q := db.New(tdb.Pool)
	user := testutil.CreateHouseholdWithUser(t, q, "Alice")
	alice := identity.WithUser(context.Background(), user)

	ar := repo.NewAssetRepo(tdb.Pool)
	ended := newBankAccount(alice, t, ar, "Ended in January")
	live := newBankAccount(alice, t, ar, "Still open")
	endedOn := time.Date(2026, time.January, 20, 0, 0, 0, 0, time.UTC)
	if _, err := ar.UpdateAssetLifecycle(alice, ended.Asset.ID, repo.LifecycleParams{Status: "untracked", TerminatedAt: &endedOn}); err != nil {
		t.Fatalf("terminate: %v", err)
	}

	cases := []struct {
		name       string
		zone       string
		at         time.Time
		wantListed bool
	}{
		{"Jakarta, 01:00 on 1 Feb already February", "Asia/Jakarta", time.Date(2026, time.January, 31, 18, 0, 0, 0, time.UTC), false},
		{"Jakarta, 23:00 on 31 Jan still January", "Asia/Jakarta", time.Date(2026, time.January, 31, 16, 0, 0, 0, time.UTC), true},
		{"Los Angeles, 19:00 on 31 Jan still January though UTC says February", "America/Los_Angeles", time.Date(2026, time.February, 1, 3, 0, 0, 0, time.UTC), true},
		{"Los Angeles, 01:00 on 1 Feb February", "America/Los_Angeles", time.Date(2026, time.February, 1, 9, 0, 0, 0, time.UTC), false},
		{"an unknown zone falls back to UTC", "Mars/Olympus_Mons", time.Date(2026, time.February, 1, 0, 30, 0, 0, time.UTC), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := tdb.Pool.ExecContext(context.Background(), "UPDATE users SET time_zone = ?1 WHERE id = ?2", c.zone, user.ID); err != nil {
				t.Fatalf("set zone: %v", err)
			}
			at := c.at
			tr := repo.NewTagRepo(tdb.Pool, repo.WithClock(func() time.Time { return at }))
			items, err := tr.ListTaggableItems(alice)
			if err != nil {
				t.Fatalf("ListTaggableItems: %v", err)
			}
			listed := map[uuid.UUID]bool{}
			for _, it := range items {
				listed[it.ID] = true
			}
			if !listed[live.Asset.ID] {
				t.Error("an open position must always be listed")
			}
			if got := listed[ended.Asset.ID]; got != c.wantListed {
				t.Errorf("position terminated 20 Jan listed = %v at %s in %s, want %v", got, c.at.Format(time.RFC3339), c.zone, c.wantListed)
			}
		})
	}
}

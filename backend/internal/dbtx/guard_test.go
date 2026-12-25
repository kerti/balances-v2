package dbtx_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtx"
	"github.com/kerti/balances-v2/backend/internal/testutil"
)

// panicOf runs f and returns what it panicked with (nil if it did not).
func panicOf(f func()) (v any) {
	defer func() { v = recover() }()
	f()
	return nil
}

// The pool has one connection, and a transaction holds it. A call that goes to
// the pool from inside a transaction would wait on a connection its own caller
// holds, and nothing would fail: the request would hang. The guard makes that
// mistake fail at once, in production and in tests alike (ADR-0060 R4).
//
// covers: INV-INTEGRITY-10
func TestGuard_APoolCallInsideATransactionFailsFastInsteadOfHanging(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	pq := dbtx.NewQueries(tdb.Pool)

	ctx, tx, err := dbtx.Begin(context.Background(), tdb.Pool, nil)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	got := panicOf(func() { _, _ = pq.GetUserByEmail(ctx, "nobody@example.com") })
	if s, _ := got.(string); !strings.Contains(s, "connection pool inside a transaction") {
		t.Fatalf("a pool query inside a transaction: panic = %v, want the guard's message", got)
	}

	// Every one of the four DBTX methods is guarded, not only the one above.
	for name, call := range map[string]func(){
		"exec":     func() { _, _ = dbtx.GuardForTest(tdb.Pool).ExecContext(ctx, "SELECT 1") },
		"query":    func() { _, _ = dbtx.GuardForTest(tdb.Pool).QueryContext(ctx, "SELECT 1") },
		"queryrow": func() { _ = dbtx.GuardForTest(tdb.Pool).QueryRowContext(ctx, "SELECT 1") },
		"prepare":  func() { _, _ = dbtx.GuardForTest(tdb.Pool).PrepareContext(ctx, "SELECT 1") },
	} {
		if panicOf(call) == nil {
			t.Errorf("%s inside a transaction did not fail", name)
		}
	}
}

// The transaction's own Queries are the right way and are never refused; and the
// mark lifts at Commit and at Rollback, so the pool is ordinary again afterwards.
//
// covers: INV-INTEGRITY-10
func TestGuard_TheTransactionsOwnQueriesAndTheEndOfTheTransactionAreFine(t *testing.T) {
	tdb := testutil.NewTestDB(t)
	pq := dbtx.NewQueries(tdb.Pool)

	for _, end := range []string{"commit", "rollback"} {
		t.Run(end, func(t *testing.T) {
			ctx, tx, err := dbtx.Begin(context.Background(), tdb.Pool, nil)
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			if _, err := db.New(tx).CreateHousehold(ctx, db.CreateHouseholdParams{
				DisplayName: "H " + end, ReportingCurrency: "IDR", NewID: uuid.New(), Now: tx.Now,
			}); err != nil {
				t.Fatalf("the transaction's own query was refused: %v", err)
			}
			if end == "commit" {
				err = tx.Commit()
			} else {
				err = tx.Rollback()
			}
			if err != nil {
				t.Fatalf("%s: %v", end, err)
			}
			if got := panicOf(func() { _, _ = pq.GetUserByEmail(ctx, "nobody@example.com") }); got != nil {
				t.Errorf("a pool query after %s still panics: %v", end, got)
			}
		})
	}

	// A context that never began a transaction is never refused.
	if got := panicOf(func() { _, _ = pq.GetUserByEmail(context.Background(), "nobody@example.com") }); got != nil {
		t.Errorf("a pool query outside any transaction panicked: %v", got)
	}
}

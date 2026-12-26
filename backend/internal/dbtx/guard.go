package dbtx

import (
	"context"
	"database/sql"
	"sync/atomic"

	"github.com/kerti/balances-v2/backend/internal/db"
)

// The pool has exactly one connection (ADR-0060 R4). A function that holds a
// transaction owns it, so a statement that goes to the *pool* instead of the
// transaction waits on a connection its own caller holds, and nothing fails: the
// request hangs. The guard makes that mistake fail fast.
//
// Begin returns a context marked as "inside a transaction"; the pool-bound
// Queries every repository and handler holds is built over Guard, which refuses
// any call made with a marked context. Calls made through the transaction itself
// (Queries.WithTx(tx.Tx)) never reach the guard, and the mark lifts at Commit or
// Rollback. It is on in production, not only in tests: what it prevents is a hung
// server, and the check is one context lookup per call.

type txKey struct{}

type txState struct{ done atomic.Bool }

// PoolCallInTx is what the guard panics with. It is a programmer error that would
// otherwise hang the request, so it is loud rather than a returned error (a
// *sql.Row cannot carry one); the HTTP Recoverer turns it into a 500.
const PoolCallInTx = "dbtx: a call went to the connection pool inside a transaction (the one connection is held by the transaction, so it would hang); use the transaction's Queries (WithTx)"

type guard struct{ pool *sql.DB }

// NewQueries is db.New over the guarded pool: the one constructor of a pool-bound
// Queries.
func NewQueries(pool *sql.DB) *db.Queries { return db.New(guard{pool}) }

func (g guard) check(ctx context.Context) {
	if s, ok := ctx.Value(txKey{}).(*txState); ok && !s.done.Load() {
		panic(PoolCallInTx)
	}
}

func (g guard) ExecContext(ctx context.Context, q string, args ...interface{}) (sql.Result, error) {
	g.check(ctx)
	return g.pool.ExecContext(ctx, q, args...)
}

func (g guard) PrepareContext(ctx context.Context, q string) (*sql.Stmt, error) {
	g.check(ctx)
	return g.pool.PrepareContext(ctx, q)
}

func (g guard) QueryContext(ctx context.Context, q string, args ...interface{}) (*sql.Rows, error) {
	g.check(ctx)
	return g.pool.QueryContext(ctx, q, args...)
}

func (g guard) QueryRowContext(ctx context.Context, q string, args ...interface{}) *sql.Row {
	g.check(ctx)
	return g.pool.QueryRowContext(ctx, q, args...)
}

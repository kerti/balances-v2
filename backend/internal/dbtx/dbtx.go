// Package dbtx is the one place a unit of work gets its instant (ADR-0060 R2).
//
// The database's clock is never asked: every statement that sets an instant is
// given it as a parameter. Rows written by one unit of work must carry the
// *identical* instant, because the cascade-undo machinery finds a parent's
// children by equal `deleted_at` and the Undo of a replace or a move matches a
// displaced Snapshot's `deleted_at` to the replacement's `created_at`. So a unit
// of work reads the clock exactly once, through Begin (or Clock.Now for a
// single statement), and hands that value to every statement in it.
package dbtx

import (
	"context"
	"database/sql"
	"time"

	"github.com/kerti/balances-v2/backend/internal/dbtime"
)

// Clock is the application's clock. A nil Clock is the wall clock; tests
// inject a fake that advances once per unit of work.
type Clock func() time.Time

// Time reads the clock. Call it once per unit of work, never once per statement.
func (c Clock) Time() time.Time {
	if c == nil {
		return time.Now()
	}
	return c()
}

// Now is Time as a query parameter.
func (c Clock) Now() dbtime.Instant {
	return Timestamp(c.Time())
}

// Timestamp wraps an instant for a query parameter.
func Timestamp(t time.Time) dbtime.Instant {
	return dbtime.NewInstant(t)
}

// Beginner is what Begin needs of a handle: a *sql.DB.
type Beginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// Tx is a transaction that carries the unit of work's single clock reading.
type Tx struct {
	*sql.Tx
	// Now is the instant every statement in this transaction is given.
	Now dbtime.Instant

	state *txState
}

// Commit commits and lifts the pool guard's mark: once the transaction is over a
// call that goes to the pool is ordinary again.
func (t *Tx) Commit() error {
	t.state.done.Store(true)
	return t.Tx.Commit()
}

// Rollback rolls back and lifts the pool guard's mark.
func (t *Tx) Rollback() error {
	t.state.done.Store(true)
	return t.Tx.Rollback()
}

// Begin opens the transaction and only then reads the clock. The order is the
// point: SQLite's BEGIN IMMEDIATE (the DSN's _txlock, dbconn) takes the write
// lock at BeginTx, so once the lock is held no other writer can commit between
// the reading and this transaction's first statement, and instant order agrees
// with commit order (ADR-0060 R2). A reading taken before a wait of up to
// busy_timeout would date a row earlier than one a competing transaction
// committed meanwhile.
//
// It returns the context to use for every statement of the unit of work: the one
// it was given, marked as inside a transaction (see Guard). Rebind it
// (`ctx, tx, err := dbtx.Begin(ctx, ...)`).
func Begin(ctx context.Context, pool Beginner, clock Clock) (context.Context, *Tx, error) {
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		return ctx, nil, err
	}
	state := &txState{}
	return context.WithValue(ctx, txKey{}, state), &Tx{Tx: tx, Now: clock.Now(), state: state}, nil
}

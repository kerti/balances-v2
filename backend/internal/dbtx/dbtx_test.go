package dbtx_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kerti/balances-v2/backend/internal/dbtx"
)

type stubTx struct{ pgx.Tx }

// orderedPool records the order of "begin" and the clock reading.
type orderedPool struct {
	events *[]string
	err    error
}

func (p orderedPool) Begin(context.Context) (pgx.Tx, error) {
	*p.events = append(*p.events, "begin")
	if p.err != nil {
		return nil, p.err
	}
	return stubTx{}, nil
}

// TestBegin_ReadsTheClockAfterTheTransactionBegins: the lock comes first, the
// instant second (ADR-0060 R2). A reading taken before a wait for the lock would
// date a row earlier than one a competing transaction committed meanwhile.
//
// covers: INV-SOFT-DELETE-14
func TestBegin_ReadsTheClockAfterTheTransactionBegins(t *testing.T) {
	var events []string
	at := time.Date(2026, time.March, 10, 9, 0, 0, 123456000, time.UTC)
	clock := dbtx.Clock(func() time.Time {
		events = append(events, "clock")
		return at
	})

	tx, err := dbtx.Begin(context.Background(), orderedPool{events: &events}, clock)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if len(events) != 2 || events[0] != "begin" || events[1] != "clock" {
		t.Fatalf("order = %v, want [begin clock]: one reading, after the transaction begins", events)
	}
	if !tx.Now.Valid || !tx.Now.Time.Equal(at) {
		t.Errorf("tx.Now = %+v, want the one reading %s", tx.Now, at)
	}
}

// TestBegin_FailedBeginNeverReadsTheClock: no transaction, no reading.
func TestBegin_FailedBeginNeverReadsTheClock(t *testing.T) {
	var events []string
	boom := errors.New("pool exhausted")
	clock := dbtx.Clock(func() time.Time {
		events = append(events, "clock")
		return time.Now()
	})

	if _, err := dbtx.Begin(context.Background(), orderedPool{events: &events, err: boom}, clock); !errors.Is(err, boom) {
		t.Fatalf("Begin err = %v, want %v", err, boom)
	}
	if len(events) != 1 || events[0] != "begin" {
		t.Errorf("events = %v, want only [begin]", events)
	}
}

// TestClock_NilIsTheWallClock: repos built without WithClock stamp real time.
func TestClock_NilIsTheWallClock(t *testing.T) {
	var c dbtx.Clock
	before := time.Now()
	got := c.Now()
	after := time.Now()
	if !got.Valid || got.Time.Before(before) || got.Time.After(after) {
		t.Errorf("nil Clock.Now() = %v, want a reading between %v and %v", got.Time, before, after)
	}
}

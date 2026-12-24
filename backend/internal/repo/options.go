package repo

import (
	"time"

	"github.com/kerti/balances-v2/backend/internal/dbtx"
)

// Option configures a repo at construction. The only option is the clock.
type Option func(*dbtx.Clock)

// WithClock replaces the wall clock a repo stamps its writes with (ADR-0060 R2).
// The repo reads it once per unit of work (dbtx.Begin) and hands that one
// instant to every statement in it, so a test's fake clock advances once per
// unit of work, not once per call.
func WithClock(now func() time.Time) Option {
	return func(c *dbtx.Clock) { *c = now }
}

func clockOf(opts []Option) dbtx.Clock {
	var c dbtx.Clock
	for _, o := range opts {
		o(&c)
	}
	return c
}

package repo_test

import (
	"sync"
	"time"

	"github.com/kerti/balances-v2/backend/internal/repo"
)

// Instants are stored at the millisecond and two writes in one millisecond carry
// the same instant (ADR-0060 R2, R3: equal instants are ordinary). That is fine in
// production, where writes are a person's clicks apart, but a test that makes
// several writes back to back and then asserts "this archive is older than that
// one" would be flaky on a fast machine. Those tests take their repos' clock from
// here instead: the wall clock cut to the millisecond and strictly increasing, so
// each unit of work gets its own instant, the way a human-paced sequence would.
var (
	tickMu   sync.Mutex
	lastTick time.Time
)

func tick() time.Time {
	tickMu.Lock()
	defer tickMu.Unlock()
	now := time.Now().UTC().Truncate(time.Millisecond)
	if !now.After(lastTick) {
		now = lastTick.Add(time.Millisecond)
	}
	lastTick = now
	return now
}

// distinct is the repo option that gives every unit of work its own instant.
func distinct() repo.Option { return repo.WithClock(tick) }

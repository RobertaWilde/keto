// Package delegation implements time-bounded delegations on top of the Keto
// relation model.
//
// A Delegation is a relational fact (namespace/object/relation plus a
// delegator and a delegatee) carrying a half-open time window
// [EffectiveAt, ExpiresAt) and a lifecycle Status. Expiry decisions are made
// exclusively through an injected Clock (a logical clock): production wires
// SystemClock, tests inject ManualClock so boundary and concurrency cases are
// deterministic.
package delegation

import (
	"sync"
	"time"
)

// Clock is the single source of current time for every delegation time
// decision. Implementations must be safe for concurrent use.
type Clock interface {
	Now() time.Time
}

// SystemClock is the wall-clock backed Clock used by production code. All
// returned instants are normalized to UTC.
type SystemClock struct{}

// Now implements Clock.
func (SystemClock) Now() time.Time { return time.Now().UTC() }

// ManualClock is a deterministic logical clock. Time only moves when a test
// explicitly sets or advances it, which makes expiry boundary tests
// reproducible and keeps expiry判定 independent of the wall clock.
type ManualClock struct {
	mu  sync.Mutex
	now time.Time
}

// NewManualClock returns a ManualClock initialized at now (normalized to UTC).
func NewManualClock(now time.Time) *ManualClock {
	return &ManualClock{now: now.UTC()}
}

// Now implements Clock.
func (c *ManualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Set moves the logical clock to t.
func (c *ManualClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t.UTC()
}

// Advance moves the logical clock forward by d and returns the new instant.
func (c *ManualClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d).UTC()
	return c.now
}

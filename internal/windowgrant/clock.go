package windowgrant

import "time"

// Clock is the injectable time source used by expiry propagation. Production
// code uses SystemClock; tests use FakeClock to exercise exact boundaries.
type Clock interface {
	Now() time.Time
}

// SystemClock returns the current wall-clock time in UTC.
type SystemClock struct{}

// Now implements Clock.
func (SystemClock) Now() time.Time { return time.Now().UTC() }

// FakeClock is a mutable clock for deterministic boundary tests.
type FakeClock struct {
	t time.Time
}

// NewFakeClock creates a fake clock pinned at t.
func NewFakeClock(t time.Time) *FakeClock {
	return &FakeClock{t: t.UTC()}
}

// Now returns the pinned time.
func (c *FakeClock) Now() time.Time {
	if c == nil {
		return time.Time{}
	}
	return c.t
}

// Set moves the clock to t.
func (c *FakeClock) Set(t time.Time) { c.t = t.UTC() }

// Advance moves the clock forward by d.
func (c *FakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

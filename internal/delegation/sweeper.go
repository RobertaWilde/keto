package delegation

import (
	"context"
	"time"
)

// Ticker schedules periodic sweeps. The scheduling clock is intentionally
// separate from the logical Clock used for expiry decisions: a deployment may
// schedule scans with a real ticker while every expiry judgment still reads the
// injected Clock (deterministic in tests via ManualClock).
type Ticker interface {
	C() <-chan time.Time
	Stop()
}

// RealTicker wraps time.Ticker as a Ticker.
type RealTicker struct {
	t *time.Ticker
}

// NewRealTicker creates a real time.Ticker-backed Ticker.
func NewRealTicker(d time.Duration) *RealTicker {
	return &RealTicker{t: time.NewTicker(d)}
}

// C implements Ticker.
func (t *RealTicker) C() <-chan time.Time { return t.t.C }

// Stop implements Ticker.
func (t *RealTicker) Stop() { t.t.Stop() }

// ManualTicker is a deterministic Ticker for tests; ticks are delivered by
// calling Tick. The channel is buffered so Tick never blocks before Run reads.
type ManualTicker struct {
	ch chan time.Time
}

// NewManualTicker creates a ManualTicker.
func NewManualTicker() *ManualTicker {
	return &ManualTicker{ch: make(chan time.Time, 16)}
}

// C implements Ticker.
func (m *ManualTicker) C() <-chan time.Time { return m.ch }

// Stop implements Ticker (no-op for the manual ticker).
func (m *ManualTicker) Stop() {}

// Tick delivers a tick to the sweeper.
func (m *ManualTicker) Tick(at time.Time) { m.ch <- at }

// SweepHook is invoked after each sweep with the transition result. A typical
// hook is Syncer.HandleSweep, which removes the backing Keto relation tuples of
// expired delegations.
type SweepHook func(ctx context.Context, result *SweepResult) error

// Sweeper periodically runs Store.Sweep and optionally a hook. It provides the
// automatic expiry loop for deployments that use the in-process Store.
type Sweeper struct {
	store    *Store
	interval time.Duration
	ticker   Ticker
	hook     SweepHook
}

// SweeperOption configures a Sweeper.
type SweeperOption func(*Sweeper)

// WithTicker overrides the default real ticker (used in tests).
func WithTicker(ticker Ticker) SweeperOption {
	return func(s *Sweeper) { s.ticker = ticker }
}

// WithSweepHook attaches a post-sweep hook (e.g. tuple synchronization).
func WithSweepHook(hook SweepHook) SweeperOption {
	return func(s *Sweeper) { s.hook = hook }
}

// NewSweeper creates a Sweeper for store running at interval. interval must be
// positive when the default real ticker is used.
func NewSweeper(store *Store, interval time.Duration, opts ...SweeperOption) *Sweeper {
	s := &Sweeper{
		store:    store,
		interval: interval,
		ticker:   NewRealTicker(interval),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// RunOnce performs a single clock-driven sweep and invokes the hook.
func (s *Sweeper) RunOnce(ctx context.Context) (*SweepResult, error) {
	result := s.store.Sweep()
	if s.hook != nil {
		if err := s.hook(ctx, result); err != nil {
			return result, err
		}
	}
	return result, nil
}

// Run runs sweeps on every tick until ctx is canceled. It returns the ctx
// error on shutdown or the first hook error.
func (s *Sweeper) Run(ctx context.Context) error {
	defer s.ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.ticker.C():
			if _, err := s.RunOnce(ctx); err != nil {
				return err
			}
		}
	}
}

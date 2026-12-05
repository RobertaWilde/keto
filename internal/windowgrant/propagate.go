package windowgrant

import (
	"context"
	"strconv"
	"sync"
	"time"
)

// ExpiryReport describes one propagation pass.
type ExpiryReport struct {
	// At is the logical instant of the pass.
	At time.Time
	// ExpiredEdges are live grant edges whose exclusive end boundary has
	// been reached at At (Window.End <= At). This includes zero-length
	// windows whose point is at or before At.
	ExpiredEdges []*Edge
	// ExpiredDerived are inherited edges computed from the current graph
	// whose intersected interval sets no longer contain At.
	ExpiredDerived []DerivedEdge
	// Cascaded are previously materialized inherited permissions that
	// disappeared from the valid set during this pass because an upstream
	// grant expired or was deleted. This is the propagation of expiry
	// through the inheritance graph.
	Cascaded []DerivedEdge
	// DeletedEdges are the expired grant edges whose backing Keto tuples
	// were deleted through the sink during this pass.
	DeletedEdges []*Edge
	// DeletedTuples is the number of relation tuples deleted via the sink.
	DeletedTuples int
	// AlreadyPropagated is the number of expired edges skipped because an
	// earlier pass already deleted their backing tuple.
	AlreadyPropagated int
}

// DerivedKey is the stable identity of a derived permission edge.
func DerivedKey(subject, target NodeRef) string {
	return string(subject) + "->" + string(target)
}

// Propagator recomputes inheritance from the edge store, prunes derived edges
// against the pass instant, and propagates expiry in two directions:
//
//   - Down to Keto storage: expired grant edges are mapped back to relation
//     tuples and deleted through the TupleSink, so the unchanged Keto check
//     engine stops traversing the expired grant.
//   - Through inheritance: derived indirect permissions whose path
//     intersection has ended are removed from the materialized derived index
//     and reported as cascaded expiries.
//
// A zero TupleSink performs graph-only propagation (useful for tests and
// embedders that own tuple deletion themselves).
type Propagator struct {
	store    *Store
	clock    Clock
	sink     TupleSink
	maxDepth int

	// runMu serializes propagation passes so the propagated marker and the
	// sink deletion decision are atomic across concurrent callers.
	runMu sync.Mutex

	mu           sync.Mutex
	materialized map[string]*DerivedEdge
	propagated   map[string]struct{}
}

// NewPropagator creates a propagator backed by store. If clock is nil,
// SystemClock is used.
func NewPropagator(store *Store, clock Clock, sink TupleSink) *Propagator {
	if clock == nil {
		clock = SystemClock{}
	}
	return &Propagator{
		store:        store,
		clock:        clock,
		sink:         sink,
		maxDepth:     DefaultMaxDepth,
		materialized: make(map[string]*DerivedEdge),
		propagated:   make(map[string]struct{}),
	}
}

// SetMaxDepth overrides the inheritance traversal depth.
func (p *Propagator) SetMaxDepth(depth int) {
	p.mu.Lock()
	p.maxDepth = depth
	p.mu.Unlock()
}

// Materialized returns the derived permission currently held in the
// propagator's materialized index for subject->target. The index reflects the
// last successful propagation pass.
func (p *Propagator) Materialized(subject, target NodeRef) (*DerivedEdge, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.materialized[DerivedKey(subject, target)]
	return d, ok
}

// MaterializedCount returns the number of currently materialized derived
// permissions.
func (p *Propagator) MaterializedCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.materialized)
}

// PropagationKey identifies a specific expired edge window for idempotent
// tuple deletion. The window end is part of the key so a renewed edge with a
// new window is propagated again.
func PropagationKey(e *Edge) string {
	return e.EdgeID() + "#end=" + strconv.FormatInt(e.Window.End, 10)
}

// Propagate runs one expiry propagation pass at now. If now is the zero time,
// the injected clock is consulted. The pass is safe for concurrent use with
// store mutations and with other Propagate calls.
func (p *Propagator) Propagate(ctx context.Context, now time.Time) (ExpiryReport, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	if now.IsZero() {
		now = p.clock.Now()
	}
	nowNano := NowNanos(now)
	report := ExpiryReport{At: now}

	edges := p.store.Snapshot()

	for _, e := range edges {
		// Due when the exclusive end boundary has been reached. This covers
		// positive windows at expiry and zero-length windows at their point.
		if e.Window.End <= nowNano {
			report.ExpiredEdges = append(report.ExpiredEdges, e)
		}
	}

	p.mu.Lock()
	depth := p.maxDepth
	p.mu.Unlock()
	derived := BuildInheritance(edges, depth)
	validNow := make(map[string]*DerivedEdge, len(derived))
	for i := range derived {
		d := derived[i]
		if !d.Windows.IsEmpty() && !d.ValidAt(nowNano) {
			report.ExpiredDerived = append(report.ExpiredDerived, d)
		}
		if d.ValidAt(nowNano) {
			key := DerivedKey(d.Subject, d.Target)
			dCopy := d
			validNow[key] = &dCopy
		}
	}

	p.mu.Lock()
	for key, previous := range p.materialized {
		if _, stillValid := validNow[key]; !stillValid {
			report.Cascaded = append(report.Cascaded, *previous)
		}
	}
	toDelete := make([]*Edge, 0, len(report.ExpiredEdges))
	for _, e := range report.ExpiredEdges {
		key := PropagationKey(e)
		if _, done := p.propagated[key]; done {
			report.AlreadyPropagated++
			continue
		}
		toDelete = append(toDelete, e)
	}
	p.materialized = validNow
	p.mu.Unlock()

	if p.sink.Deleter != nil && len(toDelete) > 0 {
		deleted, err := p.sink.DeleteEdges(ctx, toDelete)
		if err != nil {
			return report, err
		}
		report.DeletedTuples = deleted
		report.DeletedEdges = toDelete
		p.mu.Lock()
		for _, e := range toDelete {
			p.propagated[PropagationKey(e)] = struct{}{}
		}
		p.mu.Unlock()
	} else {
		// No sink: mark as handled so repeated graph-only passes stay
		// idempotent in their reporting.
		p.mu.Lock()
		for _, e := range toDelete {
			p.propagated[PropagationKey(e)] = struct{}{}
		}
		report.DeletedEdges = toDelete
		p.mu.Unlock()
	}

	return report, nil
}

// Sweeper runs propagation passes on a fixed interval against an injected
// clock-independent ticker (the pass time comes from the propagator clock).
type Sweeper struct {
	propagator *Propagator
	interval   time.Duration
}

// NewSweeper creates a sweeper that calls Propagator.Propagate every interval.
func NewSweeper(propagator *Propagator, interval time.Duration) *Sweeper {
	if interval <= 0 {
		interval = time.Minute
	}
	return &Sweeper{propagator: propagator, interval: interval}
}

// SweepOnce runs a single propagation pass using the propagator's clock.
func (w *Sweeper) SweepOnce(ctx context.Context) (ExpiryReport, error) {
	return w.propagator.Propagate(ctx, time.Time{})
}

// Run runs sweeps until ctx is canceled. Each tick runs one pass; a pass error
// is returned to the caller only via the optional error handler? Here errors
// are swallowed after the pass is attempted so a transient database failure
// does not kill the sweep loop; callers can use SweepOnce for explicit error
// handling. The loop returns when ctx is done.
func (w *Sweeper) Run(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = w.propagator.Propagate(ctx, time.Time{})
		}
	}
}

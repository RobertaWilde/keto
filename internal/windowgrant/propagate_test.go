package windowgrant

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/ory/keto/internal/relationtuple"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeTupleSink records deleted tuples and optionally returns an error.
type fakeTupleSink struct {
	mu      sync.Mutex
	deleted []*relationtuple.RelationTuple
	err     error
	calls   int
}

func (f *fakeTupleSink) DeleteRelationTuples(_ context.Context, rs ...*relationtuple.RelationTuple) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.deleted = append(f.deleted, rs...)
	return f.err
}

func (f *fakeTupleSink) snapshot() []*relationtuple.RelationTuple {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*relationtuple.RelationTuple, len(f.deleted))
	copy(out, f.deleted)
	return out
}

// TestPropagator_ExpiryPropagatesThroughInheritance drives the exact
// production loop: an inside-window pass materializes the inherited edge;
// the pass at the expiry boundary deletes the expired grant's backing tuple
// and cascades the removal to the derived indirect permission; a repeat pass
// is idempotent.
func TestPropagator_ExpiryPropagatesThroughInheritance(t *testing.T) {
	s := newRoleScenario(t)
	store := NewStore()
	require.NoError(t, store.Upsert(s.memberEdge))
	require.NoError(t, store.Upsert(s.grantEdge))

	sink := &fakeTupleSink{}
	clock := NewFakeClock(s.t0.Add(30 * time.Minute))
	prop := NewPropagator(store, clock, NewTupleSink(sink))

	// Inside the window: nothing expires, nothing is deleted, the inherited
	// permission is materialized.
	insideReport, err := prop.Propagate(context.Background(), clock.Now())
	require.NoError(t, err)
	assert.Empty(t, insideReport.ExpiredEdges)
	assert.Equal(t, 0, insideReport.DeletedTuples)
	assert.Empty(t, sink.snapshot())
	derived, ok := prop.Materialized(s.alice, s.docView)
	require.True(t, ok, "inherited doc permission must be materialized while valid")
	assert.True(t, derived.ValidAt(NowNanos(clock.Now())))
	assert.Equal(t, 2, prop.MaterializedCount(), "direct role and inherited doc are both materialized")

	// Move to the exclusive expiry boundary and sweep.
	clock.Set(s.t1)
	expiryReport, err := prop.Propagate(context.Background(), clock.Now())
	require.NoError(t, err)

	require.Len(t, expiryReport.ExpiredEdges, 1, "only the temporary grant is due at t1")
	assert.Same(t, s.grantEdge, expiryReport.ExpiredEdges[0])
	assert.Equal(t, 1, expiryReport.DeletedTuples)

	deleted := sink.snapshot()
	require.Len(t, deleted, 1)
	assert.Equal(t, s.grantEdge.Key.Namespace, deleted[0].Namespace)
	assert.Equal(t, s.grantEdge.Key.Object, deleted[0].Object.String())
	assert.Equal(t, s.grantEdge.Key.Relation, deleted[0].Relation)
	subjectSet, ok := deleted[0].Subject.(*relationtuple.SubjectSet)
	require.True(t, ok)
	assert.Equal(t, "keto", subjectSet.Namespace)
	assert.Equal(t, s.roleNode.String(), SubjectSetNode(subjectSet.Namespace, subjectSet.Object.String(), subjectSet.Relation).String())

	// Cascade: the previously materialized indirect permission is reported
	// removed and is no longer in the materialized index.
	require.Len(t, expiryReport.Cascaded, 1)
	assert.Equal(t, DerivedKey(s.alice, s.docView), DerivedKey(expiryReport.Cascaded[0].Subject, expiryReport.Cascaded[0].Target))
	_, ok = prop.Materialized(s.alice, s.docView)
	assert.False(t, ok, "expired inherited permission must be pruned from the materialized index")
	_, ok = prop.Materialized(s.alice, s.roleNode)
	assert.True(t, ok, "the long-lived direct membership stays materialized")

	// The current graph still computes the derived path, but it is expired at
	// now and reported as such.
	require.Len(t, expiryReport.ExpiredDerived, 1)
	assert.False(t, expiryReport.ExpiredDerived[0].ValidAt(NowNanos(clock.Now())))

	// A second sweep at the same instant does not delete tuples twice.
	repeatReport, err := prop.Propagate(context.Background(), clock.Now())
	require.NoError(t, err)
	assert.Equal(t, 0, repeatReport.DeletedTuples)
	assert.Equal(t, 1, repeatReport.AlreadyPropagated)
	assert.Equal(t, 1, sink.calls, "sink must be called once for the expired grant")
}

// TestPropagator_SinkErrorDoesNotMarkPropagated ensures a failed tuple
// deletion can be retried on the next pass.
func TestPropagator_SinkErrorDoesNotMarkPropagated(t *testing.T) {
	s := newRoleScenario(t)
	store := NewStore()
	require.NoError(t, store.Upsert(s.grantEdge))

	sink := &fakeTupleSink{err: assert.AnError}
	prop := NewPropagator(store, NewFakeClock(s.t1), NewTupleSink(sink))

	_, err := prop.Propagate(context.Background(), s.t1)
	require.ErrorIs(t, err, assert.AnError)

	sink.err = nil
	report, err := prop.Propagate(context.Background(), s.t1)
	require.NoError(t, err)
	assert.Equal(t, 1, report.DeletedTuples)
	assert.Equal(t, 2, sink.calls, "the failed deletion is retried once the sink recovers")
}

// TestPropagator_ZeroLengthEdgePropagates verifies a zero-length grant window
// whose point is at/before the pass instant is treated as due and its tuple
// deleted through the sink.
func TestPropagator_ZeroLengthEdgePropagates(t *testing.T) {
	objectID := "44444444-4444-4444-4444-444444444444"
	userID := "55555555-5555-5555-5555-555555555555"
	store := NewStore()
	zero := &Edge{
		Key:    EdgeKey{Namespace: "ns", Object: objectID, Relation: "view", Subject: UserNode(userID)},
		Window: Interval{Start: 100, End: 100},
	}
	require.NoError(t, store.Upsert(zero))

	sink := &fakeTupleSink{}
	prop := NewPropagator(store, NewFakeClock(time.Unix(0, 100).UTC()), NewTupleSink(sink))
	report, err := prop.Propagate(context.Background(), time.Unix(0, 100).UTC())
	require.NoError(t, err)
	require.Len(t, report.ExpiredEdges, 1)
	assert.Equal(t, 1, report.DeletedTuples)
	deleted := sink.snapshot()
	require.Len(t, deleted, 1)
	assert.Equal(t, objectID, deleted[0].Object.String())
	subjectID, ok := deleted[0].Subject.(*relationtuple.SubjectID)
	require.True(t, ok)
	assert.Equal(t, userID, subjectID.ID.String())
}

// TestSweeper_RunTicks drives the background loop with a short interval and
// confirms a due expiry is propagated without calling SweepOnce directly.
func TestSweeper_RunTicks(t *testing.T) {
	s := newRoleScenario(t)
	store := NewStore()
	require.NoError(t, store.Upsert(s.memberEdge))
	require.NoError(t, store.Upsert(s.grantEdge))

	sink := &fakeTupleSink{}
	clock := NewFakeClock(s.t1.Add(time.Minute))
	prop := NewPropagator(store, clock, NewTupleSink(sink))
	sweeper := NewSweeper(prop, 5*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go sweeper.Run(ctx)

	require.Eventually(t, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return sink.calls >= 1
	}, 2*time.Second, 10*time.Millisecond, "sweeper must propagate the expired grant on a tick")

	cancel()
}

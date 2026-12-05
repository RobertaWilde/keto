package windowgrant

import (
	"fmt"
	"math/rand"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBoundary_ConcurrentDeletion covers the 边被并发删除 boundary: pruning
// runs on immutable snapshots while other goroutines delete edges. The test
// is intended to be run with -race; it asserts no data race, no panic, and
// that every edge returned by a fresh prune still satisfies the intersection
// predicate.
func TestBoundary_ConcurrentDeletion(t *testing.T) {
	const n = 4000
	window := Interval{Start: 10_000, End: 20_000}

	store := NewStore()
	for i := 0; i < n; i++ {
		// Every fixture window overlaps [10000, 20000): starts spread over
		// [-2000, 1999] and each window is 15000 long.
		start := int64(i%4_000) - 2_000
		e := &Edge{
			ID:     fmt.Sprintf("edge-%d", i),
			Key:    EdgeKey{Namespace: "ns", Object: fmt.Sprintf("obj-%d", i), Relation: "view", Subject: UserNode(fmt.Sprintf("user-%d", i%200))},
			Window: Interval{Start: start, End: start + 15_000},
		}
		require.NoError(t, store.Upsert(e))
	}
	require.Equal(t, n, store.Len())

	targetID := "edge-123"
	target, ok := store.Get(targetID)
	require.True(t, ok)
	require.True(t, target.Window.Intersect(window).Valid(), "fixture target must overlap the window")
	require.True(t, store.Delete(targetID))
	assert.True(t, store.IsDeleted(targetID))
	for _, e := range store.Prune(window) {
		assert.NotEqual(t, targetID, e.EdgeID(), "a deleted edge must not appear in a fresh prune")
	}
	assert.False(t, store.Delete(targetID), "deleting an already-deleted edge is idempotent")

	stop := make(chan struct{})
	var pruneWg sync.WaitGroup
	for p := 0; p < 4; p++ {
		pruneWg.Add(1)
		go func(worker int) {
			defer pruneWg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				snapshot := store.Snapshot()
				kept := PruneEdges(snapshot, window)
				for _, e := range kept {
					if !e.Window.Intersect(window).Valid() {
						t.Errorf("worker %d: prune returned edge %s outside the window", worker, e.EdgeID())
					}
				}
				_ = store.PruneAt(window.Start + 500)
				_ = store.Len()
			}
		}(p)
	}

	var deleteWg sync.WaitGroup
	for d := 0; d < 4; d++ {
		deleteWg.Add(1)
		go func(seed int64) {
			defer deleteWg.Done()
			r := rand.New(rand.NewSource(seed))
			for i := 0; i < 1500; i++ {
				store.Delete(fmt.Sprintf("edge-%d", r.Intn(n)))
			}
		}(int64(1000 + d))
	}

	deleteWg.Wait()
	close(stop)
	pruneWg.Wait()

	for _, e := range PruneEdges(store.Snapshot(), window) {
		assert.False(t, store.IsDeleted(e.EdgeID()), "pruned edge %s is tombstoned", e.EdgeID())
		assert.True(t, e.Window.Intersect(window).Valid())
	}

	var upsertWg sync.WaitGroup
	for u := 0; u < 4; u++ {
		upsertWg.Add(1)
		go func(base int) {
			defer upsertWg.Done()
			for i := 0; i < 500; i++ {
				id := fmt.Sprintf("new-%d-%d", base, i)
				_ = store.Upsert(&Edge{
					ID:     id,
					Key:    EdgeKey{Namespace: "ns", Object: id, Relation: "view", Subject: UserNode(id)},
					Window: window,
				})
			}
		}(u)
	}
	upsertWg.Wait()

	liveOriginal := 0
	for i := 0; i < n; i++ {
		if _, ok := store.Get(fmt.Sprintf("edge-%d", i)); ok {
			liveOriginal++
		}
	}
	assert.Equal(t, liveOriginal+2000, store.Len(), "all concurrent upserts must be visible")
}

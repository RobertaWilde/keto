package windowgrant

import (
	"sort"
	"sync"
)

// Store is the concurrency-safe repository of windowed relation edges.
//
// Reads take a snapshot under the read lock and operate on immutable Edge
// pointers afterwards, so window pruning can run without holding the lock for
// the whole (up to 1M-edge) scan while another goroutine deletes edges.
// Deletion removes the edge from the index and records its id in a tombstone
// set; snapshots taken before a deletion keep their pointers alive (Go
// garbage collection keeps the referenced objects), while fresh snapshots no
// longer contain the deleted edge.
type Store struct {
	mu sync.RWMutex
	// byID is the primary index: stable edge row id -> edge.
	byID map[string]*Edge
	// order keeps insertion order for deterministic snapshots and sweeps.
	order []string
	// tombstones records ids removed via Delete. It is kept for the lifetime
	// of the store so concurrent pruners/propagators can distinguish a deleted
	// row from a never-seen id if they hold a stale reference.
	tombstones map[string]struct{}
}

// NewStore creates an empty edge store.
func NewStore() *Store {
	return &Store{
		byID:       make(map[string]*Edge),
		tombstones: make(map[string]struct{}),
	}
}

// Upsert inserts or replaces the edge with the same EdgeID. A replaced edge
// drops any tombstone marker for its id (a re-created row is live again).
// The store stores the pointer directly; callers must not mutate the Edge
// after handing it to the store.
func (s *Store) Upsert(e *Edge) error {
	if e == nil {
		return ErrInvalidEdge
	}
	if !e.Key.Valid() {
		return ErrInvalidEdge
	}
	id := e.EdgeID()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byID[id]; !exists {
		s.order = append(s.order, id)
	}
	e.ID = id
	delete(s.tombstones, id)
	s.byID[id] = e
	return nil
}

// Delete removes the edge with the given id. It is idempotent: deleting an
// unknown or already-deleted id returns nil.
func (s *Store) Delete(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byID[id]; !ok {
		// Still record the tombstone so a late Delete of a replaced/unknown
		// row is observable to concurrent readers.
		s.tombstones[id] = struct{}{}
		return false
	}
	delete(s.byID, id)
	s.tombstones[id] = struct{}{}
	return true
}

// DeleteEdge removes an edge identified by its relational key and window.
func (s *Store) DeleteEdge(key EdgeKey, window Interval) bool {
	return s.Delete((&Edge{Key: key, Window: window}).EdgeID())
}

// Get returns the edge with the given id.
func (s *Store) Get(id string) (*Edge, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.byID[id]
	return e, ok
}

// IsDeleted reports whether id has been deleted.
func (s *Store) IsDeleted(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.tombstones[id]
	return ok
}

// Len returns the number of live edges.
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.byID)
}

// Snapshot returns the live edges in insertion order. The returned slice is a
// fresh allocation and the Edge values are immutable, so callers may prune
// or traverse it without holding the store lock.
func (s *Store) Snapshot() []*Edge {
	s.mu.RLock()
	order := make([]string, len(s.order))
	copy(order, s.order)
	snapshot := make([]*Edge, 0, len(order))
	for _, id := range order {
		if e, ok := s.byID[id]; ok {
			snapshot = append(snapshot, e)
		}
	}
	s.mu.RUnlock()
	return snapshot
}

// SnapshotSorted returns the live edges sorted by (Start, End, key). It is
// useful for deterministic tests and bulk interval indexing.
func (s *Store) SnapshotSorted() []*Edge {
	snapshot := s.Snapshot()
	sort.Slice(snapshot, func(i, j int) bool {
		a, b := snapshot[i], snapshot[j]
		if a.Window.Start != b.Window.Start {
			return a.Window.Start < b.Window.Start
		}
		if a.Window.End != b.Window.End {
			return a.Window.End < b.Window.End
		}
		return a.Key.String() < b.Key.String()
	})
	return snapshot
}

// Prune snapshots the store and returns the edges valid within window. This
// is the concurrency-safe entry point for the window pruning operation.
func (s *Store) Prune(window Interval) []*Edge {
	return PruneEdges(s.Snapshot(), window)
}

// PruneAt snapshots the store and returns edges valid at instant now.
func (s *Store) PruneAt(now int64) []*Edge {
	return PruneEdgesAt(s.Snapshot(), now)
}

// Expired returns the live edges whose window ends at or before now, i.e. the
// grants that have reached their exclusive expiry boundary.
func (s *Store) Expired(now int64) []*Edge {
	snapshot := s.Snapshot()
	expired := make([]*Edge, 0)
	for _, e := range snapshot {
		if e.Window.Valid() && e.Window.End <= now {
			expired = append(expired, e)
		}
	}
	return expired
}

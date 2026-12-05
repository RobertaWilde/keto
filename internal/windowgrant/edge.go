package windowgrant

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrInvalidEdge is returned when an edge cannot be modeled as a windowed
// relation edge.
var ErrInvalidEdge = errors.New("windowgrant: invalid relation edge")

// NodeRef identifies a node in the Keto relation inheritance graph.
//
// A concrete subject is encoded as "user:<id>". A subject-set pointer (the
// inheritance edge target of a tuple's Subject) is encoded as
// "<namespace>:<object>#<relation>", using the same notation as
// relationtuple.SubjectSet.String.
type NodeRef string

// UserNode returns the node reference for a concrete subject id.
func UserNode(id string) NodeRef { return NodeRef("user:" + id) }

// SubjectSetNode returns the node reference for a subject-set pointer.
func SubjectSetNode(namespace, object, relation string) NodeRef {
	return NodeRef(namespace + ":" + object + "#" + relation)
}

// RelationNode returns the node reference of a tuple's relation side, i.e.
// the node that subjects inherit through: "<namespace>:<object>#<relation>".
func RelationNode(namespace, object, relation string) NodeRef {
	return SubjectSetNode(namespace, object, relation)
}

// String returns the canonical node notation.
func (n NodeRef) String() string { return string(n) }

// IsUser reports whether the node is a concrete subject node.
func (n NodeRef) IsUser() bool { return strings.HasPrefix(string(n), "user:") }

// UserID returns the concrete subject id for a user node.
func (n NodeRef) UserID() string { return strings.TrimPrefix(string(n), "user:") }

// EdgeKey is the relational identity of a relation edge. It mirrors the
// identity columns of a Keto relation tuple (namespace/object/relation plus
// the subject) and is independent of the time window.
type EdgeKey struct {
	Namespace string
	Object    string
	Relation  string
	Subject   NodeRef
}

// Valid reports whether every identity component is present.
func (k EdgeKey) Valid() bool {
	return k.Namespace != "" && k.Object != "" && k.Relation != "" && k.Subject != ""
}

// String returns a stable, collision-free canonical form used as the map key
// and as the basis for edge row ids. The unit separator 0x1f cannot appear
// in Keto identifiers.
func (k EdgeKey) String() string {
	var b strings.Builder
	b.Grow(len(k.Namespace) + len(k.Object) + len(k.Relation) + len(k.Subject) + 4)
	b.WriteString(k.Namespace)
	b.WriteByte(0x1f)
	b.WriteString(k.Object)
	b.WriteByte(0x1f)
	b.WriteString(k.Relation)
	b.WriteByte(0x1f)
	b.WriteString(string(k.Subject))
	return b.String()
}

// Edge is one relation edge row in the window-grant graph. Its Window is the
// single effective half-open interval during which this row is valid. The
// collection of all edge rows sharing an EdgeKey is that relation fact's
// interval set (see EdgeSet.IntervalSetFor); renewals and re-grants are
// additional rows/windows rather than mutable timestamps.
//
// Edge values are treated as immutable after insertion: the Store never
// mutates an Edge in place, which lets pruning run on a snapshot while
// another goroutine deletes edges.
type Edge struct {
	// Key is the relational identity of the edge.
	Key EdgeKey
	// Window is the effective interval [Start, End) of this edge row.
	Window Interval
	// ID is the stable unique row identifier. When empty it is derived from
	// Key.String and the window bounds.
	ID string
	// Version is the optimistic concurrency version of the row, incremented
	// by the store on replacement.
	Version int64
}

// EdgeID returns the explicit ID or a deterministic id derived from the
// relational key and window.
func (e *Edge) EdgeID() string {
	if e == nil {
		return ""
	}
	if e.ID != "" {
		return e.ID
	}
	return e.Key.String() + "@" + fmt.Sprintf("%d-%d", e.Window.Start, e.Window.End)
}

// Valid reports whether the edge has a complete identity and a positive-length
// window. Zero-length windows are structurally representable but never grant.
func (e *Edge) Valid() bool {
	return e != nil && e.Key.Valid() && e.Window.Valid()
}

// Contains reports whether the edge is valid at Unix-nanosecond instant t.
func (e *Edge) Contains(t int64) bool {
	return e != nil && e.Window.Contains(t)
}

// ContainsTime reports whether the edge is valid at t.
func (e *Edge) ContainsTime(t time.Time) bool { return e.Contains(NowNanos(t)) }

// ClippedEdge pairs an edge with the interval it contributes inside a pruning
// window: Window is Edge.Window ∩ QueryWindow and is always valid.
type ClippedEdge struct {
	Edge   *Edge
	Window Interval
}

// EdgeSet is a set of relationship edges that each carry an effective
// interval. It is the structural realization of "relation edges modeled as
// interval sets": pruning is interval intersection, and grouping by EdgeKey
// reconstructs the IntervalSet of a single relational fact.
type EdgeSet struct {
	edges []*Edge
}

// NewEdgeSet creates an EdgeSet from the supplied edges. The slice is retained
// read-only by the set; callers should not mutate edge windows afterwards.
func NewEdgeSet(edges ...*Edge) *EdgeSet {
	return &EdgeSet{edges: edges}
}

// Len returns the number of edge rows.
func (s *EdgeSet) Len() int {
	if s == nil {
		return 0
	}
	return len(s.edges)
}

// Edges returns a copy of the underlying edge slice.
func (s *EdgeSet) Edges() []*Edge {
	if s == nil || len(s.edges) == 0 {
		return nil
	}
	out := make([]*Edge, len(s.edges))
	copy(out, s.edges)
	return out
}

// Prune returns the edges whose effective window intersects window. The
// returned slice shares the original Edge pointers; the input is not
// modified. This is the million-edge hot path and is O(n) with scalar
// comparisons only.
func (s *EdgeSet) Prune(window Interval) []*Edge {
	if s == nil {
		return nil
	}
	return PruneEdges(s.edges, window)
}

// Clip returns every edge together with its clipped interval inside window.
// Only edges with a non-empty intersection are returned.
func (s *EdgeSet) Clip(window Interval) []ClippedEdge {
	if s == nil {
		return nil
	}
	return ClipEdges(s.edges, window)
}

// PruneAt returns the edges whose window contains the instant now. This is
// the point-in-time authorization predicate; it is distinct from clipping
// against a zero-length window, which would use intersection semantics.
func (s *EdgeSet) PruneAt(now int64) []*Edge {
	if s == nil {
		return nil
	}
	return PruneEdgesAt(s.edges, now)
}

// IntervalSetFor groups all window rows of the same relational identity key
// into one normalized IntervalSet. This is the interval-set view of a single
// relation fact across grants and renewals.
func (s *EdgeSet) IntervalSetFor(key EdgeKey) IntervalSet {
	if s == nil {
		return IntervalSet{}
	}
	var intervals []Interval
	for _, e := range s.edges {
		if e != nil && e.Key == key {
			intervals = append(intervals, e.Window)
		}
	}
	return NewIntervalSet(intervals...)
}

// GroupByKey groups edge rows by their relational identity.
func (s *EdgeSet) GroupByKey() map[EdgeKey][]*Edge {
	if s == nil {
		return nil
	}
	out := make(map[EdgeKey][]*Edge, len(s.edges))
	for _, e := range s.edges {
		if e == nil {
			continue
		}
		out[e.Key] = append(out[e.Key], e)
	}
	return out
}

// PruneEdges is the allocation-conscious window pruning routine. It keeps
// every edge whose Window intersects window (half-open intersection is
// non-empty), preserving order. The result slice is pre-sized to the input
// length so the hot path performs a single allocation.
func PruneEdges(edges []*Edge, window Interval) []*Edge {
	if len(edges) == 0 {
		return nil
	}
	kept := make([]*Edge, 0, len(edges))
	for _, e := range edges {
		if e == nil {
			continue
		}
		if e.Window.Intersect(window).Valid() {
			kept = append(kept, e)
		}
	}
	return kept
}

// PruneEdgesAt keeps edges valid at the instant now.
func PruneEdgesAt(edges []*Edge, now int64) []*Edge {
	if len(edges) == 0 {
		return nil
	}
	kept := make([]*Edge, 0, len(edges))
	for _, e := range edges {
		if e != nil && e.Window.Contains(now) {
			kept = append(kept, e)
		}
	}
	return kept
}

// ClipEdges returns the clipped view of every edge overlapping window.
func ClipEdges(edges []*Edge, window Interval) []ClippedEdge {
	if len(edges) == 0 {
		return nil
	}
	clipped := make([]ClippedEdge, 0, len(edges))
	for _, e := range edges {
		if e == nil {
			continue
		}
		overlap := e.Window.Intersect(window)
		if overlap.Valid() {
			clipped = append(clipped, ClippedEdge{Edge: e, Window: overlap})
		}
	}
	return clipped
}

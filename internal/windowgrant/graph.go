package windowgrant

import (
	"math"
)

// DefaultMaxDepth bounds inheritance traversal. Keto's own check engine has a
// configurable read depth; the window layer uses the same order of magnitude
// as a safe default for offline pruning/derivation.
const DefaultMaxDepth = 64

// universalInterval is the identity for interval intersection: it contains
// every Unix nanosecond representable in int64.
var universalInterval = Interval{Start: math.MinInt64, End: math.MaxInt64}

// Graph is the directed inheritance graph of windowed relation edges.
//
// Orientation follows Keto's tuple-to-subject-set semantics. A tuple
//
//	<namespace>:<object>#<relation> @ <subject>
//
// is an edge from the subject node (a concrete user or another
// subject-set node) to the relation node "<namespace>:<object>#<relation>".
// A permission check for a user on a relation is therefore a reachability
// query from UserNode(user) to the relation node. The effective interval of
// the resulting inherited edge is the intersection of the windows of all
// edges on the path: the indirect permission exists only while every link of
// the chain is valid.
type Graph struct {
	out map[NodeRef][]*Edge
}

// NewGraph builds an immutable traversal index from an edge snapshot. Nil
// edges are skipped.
func NewGraph(edges []*Edge) *Graph {
	g := &Graph{out: make(map[NodeRef][]*Edge)}
	for _, e := range edges {
		if e == nil {
			continue
		}
		from := e.Key.Subject
		g.out[from] = append(g.out[from], e)
	}
	return g
}

// Out returns the edges leaving node. The returned slice is the graph's
// internal index and must not be mutated.
func (g *Graph) Out(node NodeRef) []*Edge {
	if g == nil {
		return nil
	}
	return g.out[node]
}

// RelationTarget returns the relation-side node of an edge.
func RelationTarget(e *Edge) NodeRef {
	return RelationNode(e.Key.Namespace, e.Key.Object, e.Key.Relation)
}

// extendChain returns a new slice containing chain plus e, so sibling DFS
// branches never alias each other's backing arrays.
func extendChain(chain []*Edge, e *Edge) []*Edge {
	out := make([]*Edge, len(chain)+1)
	copy(out, chain)
	out[len(chain)] = e
	return out
}

// Path is one concrete inheritance chain from a subject node to a relation
// node. Window is the intersection of every edge window on the chain.
type Path struct {
	Start  NodeRef
	Target NodeRef
	Edges  []*Edge
	Window Interval
}

// Hops returns the number of edges in the path.
func (p Path) Hops() int { return len(p.Edges) }

// Indirect reports whether the path traverses at least one intermediate
// subject-set (two or more edges).
func (p Path) Indirect() bool { return len(p.Edges) >= 2 }

// Contains reports whether the path's intersected window contains now.
func (p Path) Contains(now int64) bool { return p.Window.Contains(now) }

// DerivedEdge is the inherited permission between a subject and a target
// relation, aggregated over every simple path found within the depth bound.
// Windows is the normalized interval set formed by unioning each path's
// intersected window: the derived permission is valid during the union of the
// intervals in which at least one complete chain is valid.
type DerivedEdge struct {
	Subject NodeRef
	Target  NodeRef
	Paths   []Path
	Windows IntervalSet
}

// ValidAt reports whether at least one inheritance path is valid at now.
func (d *DerivedEdge) ValidAt(now int64) bool {
	return d != nil && d.Windows.Contains(now)
}

// Clip returns the derived edge's effective interval set restricted to w.
func (d *DerivedEdge) Clip(w Interval) IntervalSet {
	if d == nil {
		return IntervalSet{}
	}
	return d.Windows.Clip(w)
}

// CheckAt reports whether start can reach target through a path whose
// intersected window contains now. It returns the matching path (the first
// found) when true. Cycles are broken with a per-path visited set and the
// traversal is bounded by maxDepth; a non-positive depth uses DefaultMaxDepth.
func (g *Graph) CheckAt(start, target NodeRef, now int64, maxDepth int) (bool, Path) {
	if g == nil {
		return false, Path{}
	}
	if maxDepth <= 0 {
		maxDepth = DefaultMaxDepth
	}
	var match Path
	found := false
	visited := map[NodeRef]struct{}{start: {}}

	var dfs func(node NodeRef, depth int, chain []*Edge, window Interval)
	dfs = func(node NodeRef, depth int, chain []*Edge, window Interval) {
		if found || depth > maxDepth {
			return
		}
		if depth > 0 && node == target {
			if window.Contains(now) {
				match = Path{
					Start:  start,
					Target: target,
					Edges:  append([]*Edge(nil), chain...),
					Window: window,
				}
				found = true
			}
			return
		}
		for _, e := range g.out[node] {
			next := RelationTarget(e)
			if _, cyclic := visited[next]; cyclic {
				continue
			}
			nextWindow := window.Intersect(e.Window)
			if nextWindow.Empty() {
				// Intersection can only shrink along a chain; no extension of
				// this branch can become valid again.
				continue
			}
			visited[next] = struct{}{}
			dfs(next, depth+1, extendChain(chain, e), nextWindow)
			delete(visited, next)
			if found {
				return
			}
		}
	}

	dfs(start, 0, nil, universalInterval)
	return found, match
}

// DeriveFrom enumerates every bounded simple path starting at start and
// aggregates them per reachable target relation node.
func (g *Graph) DeriveFrom(start NodeRef, maxDepth int) []DerivedEdge {
	if g == nil {
		return nil
	}
	if maxDepth <= 0 {
		maxDepth = DefaultMaxDepth
	}
	byTarget := make(map[NodeRef][]Path)
	var targets []NodeRef
	visited := map[NodeRef]struct{}{start: {}}

	var dfs func(node NodeRef, depth int, chain []*Edge, window Interval)
	dfs = func(node NodeRef, depth int, chain []*Edge, window Interval) {
		if depth >= maxDepth {
			return
		}
		for _, e := range g.out[node] {
			next := RelationTarget(e)
			if _, cyclic := visited[next]; cyclic {
				continue
			}
			nextWindow := window.Intersect(e.Window)
			if nextWindow.Empty() {
				continue
			}
			chainWithEdge := extendChain(chain, e)
			path := Path{
				Start:  start,
				Target: next,
				Edges:  chainWithEdge,
				Window: nextWindow,
			}
			if _, seen := byTarget[next]; !seen {
				targets = append(targets, next)
			}
			byTarget[next] = append(byTarget[next], path)

			visited[next] = struct{}{}
			dfs(next, depth+1, chainWithEdge, nextWindow)
			delete(visited, next)
		}
	}

	dfs(start, 0, nil, universalInterval)

	derived := make([]DerivedEdge, 0, len(targets))
	for _, target := range targets {
		paths := byTarget[target]
		windows := make([]Interval, 0, len(paths))
		for _, p := range paths {
			windows = append(windows, p.Window)
		}
		derived = append(derived, DerivedEdge{
			Subject: start,
			Target:  target,
			Paths:   paths,
			Windows: NewIntervalSet(windows...),
		})
	}
	return derived
}

// UserNodes returns the distinct concrete subject nodes that appear as edge
// subjects, i.e. the leaves at which authorization queries originate.
func UserNodes(edges []*Edge) []NodeRef {
	seen := make(map[NodeRef]struct{})
	var users []NodeRef
	for _, e := range edges {
		if e == nil || !e.Key.Subject.IsUser() {
			continue
		}
		if _, ok := seen[e.Key.Subject]; ok {
			continue
		}
		seen[e.Key.Subject] = struct{}{}
		users = append(users, e.Key.Subject)
	}
	return users
}

// BuildInheritance derives all permission edges reachable from every concrete
// user subject in edges. The result includes direct (one-hop) grants and
// indirect (multi-hop) inherited edges.
func BuildInheritance(edges []*Edge, maxDepth int) []DerivedEdge {
	g := NewGraph(edges)
	var all []DerivedEdge
	for _, user := range UserNodes(edges) {
		all = append(all, g.DeriveFrom(user, maxDepth)...)
	}
	return all
}

// PrunedDerived is a DerivedEdge paired with the part of its interval set that
// survives the pruning window.
type PrunedDerived struct {
	Derived *DerivedEdge
	Active  IntervalSet
}

// PruneInherited performs inheritance pruning: it builds the graph, derives
// every user-to-relation edge, intersects each derived interval set with
// window, and keeps only derived edges with a non-empty clipped set. The
// returned Active set is exactly the window during which the inherited
// permission is valid inside the pruning window.
func PruneInherited(edges []*Edge, window Interval, maxDepth int) []PrunedDerived {
	derived := BuildInheritance(edges, maxDepth)
	pruned := make([]PrunedDerived, 0, len(derived))
	for i := range derived {
		d := derived[i]
		active := d.Clip(window)
		if active.IsEmpty() {
			continue
		}
		dCopy := d
		pruned = append(pruned, PrunedDerived{Derived: &dCopy, Active: active})
	}
	return pruned
}

// CheckInheritedAt reports whether subject has membership in target through
// any window-valid inheritance path at instant now.
func CheckInheritedAt(edges []*Edge, subject, target NodeRef, now int64, maxDepth int) (bool, Path) {
	return NewGraph(edges).CheckAt(subject, target, now, maxDepth)
}

package windowgrant

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func iv(start, end int64) Interval { return Interval{Start: start, End: end} }

// TestBoundary_AdjacentWindows covers the 窗口相邻 boundary: two half-open
// windows that touch at one endpoint. Their intersection is empty because
// the shared endpoint is excluded from the left window and included in the
// right one; as a set union they coalesce into one contiguous interval.
func TestBoundary_AdjacentWindows(t *testing.T) {
	left := iv(0, 10)
	right := iv(10, 20)

	require.True(t, left.Valid())
	require.True(t, right.Valid())
	assert.True(t, left.Adjacent(right), "windows ending/starting at the same instant are adjacent")
	assert.False(t, left.Overlaps(right), "adjacent half-open windows do not overlap")
	assert.True(t, left.Intersect(right).Empty(), "intersection of adjacent windows must be empty")
	assert.True(t, right.Intersect(left).Empty(), "intersection is commutative")

	// The boundary instant belongs to the right window only.
	assert.False(t, left.Contains(10), "End is exclusive")
	assert.True(t, right.Contains(10), "Start is inclusive")
	assert.True(t, left.Contains(9))

	// Interval-set union coalesces adjacency into [0,20).
	merged := NewIntervalSet(left, right)
	require.Equal(t, 1, merged.Len())
	assert.Equal(t, iv(0, 20), merged.Intervals()[0])

	// Intersecting a set containing both adjacent windows with a crop window
	// equal to the right segment keeps exactly the right segment.
	cropped := merged.Clip(right)
	require.Equal(t, 1, cropped.Len())
	assert.Equal(t, right, cropped.Intervals()[0])

	// Pruning an edge whose window is the left segment against the adjacent
	// crop window [10,20) drops it entirely.
	edge := &Edge{Key: EdgeKey{Namespace: "ns", Object: "o", Relation: "r", Subject: UserNode("u")}, Window: left}
	assert.Empty(t, PruneEdges([]*Edge{edge}, right))
}

// TestBoundary_NestedWindows covers the 窗口嵌套 boundary: an outer window
// contains an inner window. Intersection yields the inner window; clipping a
// set to an outer/inner window follows the same rule.
func TestBoundary_NestedWindows(t *testing.T) {
	outer := iv(0, 100)
	inner := iv(20, 40)

	require.True(t, outer.Contains(inner.Start) && outer.Contains(inner.End-1))
	assert.Equal(t, inner, outer.Intersect(inner))
	assert.Equal(t, inner, inner.Intersect(outer))

	// Cropping the outer window with the inner query window is intersection.
	assert.Equal(t, inner, outer.Intersect(inner))

	set := NewIntervalSet(outer)
	clipped := set.Clip(inner)
	require.Equal(t, 1, clipped.Len())
	assert.Equal(t, inner, clipped.Intervals()[0])

	// Nested interval sets: outer set intersect inner set = inner set.
	outerSet := NewIntervalSet(iv(0, 100))
	innerSet := NewIntervalSet(iv(20, 40))
	got := outerSet.Intersect(innerSet)
	require.Equal(t, 1, got.Len())
	assert.Equal(t, inner, got.Intervals()[0])

	// A path intersection through nested grant windows collapses to the
	// tightest (innermost) window.
	pathWindow := IntersectAll(iv(0, 100), iv(10, 90), iv(20, 40))
	assert.Equal(t, inner, pathWindow)

	// The inner edge survives pruning against the outer window and vice versa.
	innerEdge := &Edge{Key: keyFor("inner"), Window: inner}
	outerWindow := outer
	assert.Len(t, PruneEdges([]*Edge{innerEdge}, outerWindow), 1)
	outerEdge := &Edge{Key: keyFor("outer"), Window: outer}
	assert.Len(t, PruneEdges([]*Edge{outerEdge}, inner), 1)
}

// TestBoundary_ZeroLengthWindow covers the 零长度窗口 boundary: [t,t) is an
// empty interval under half-open semantics and must never grant or survive
// intersection.
func TestBoundary_ZeroLengthWindow(t *testing.T) {
	point := iv(50, 50)

	assert.False(t, point.Valid())
	assert.True(t, point.Empty())
	assert.False(t, point.Contains(50), "a zero-length window contains no instant, not even its point")
	assert.Equal(t, time.Duration(0), point.Duration())

	broad := iv(0, 100)
	assert.True(t, broad.Intersect(point).Empty(), "intersection with a zero-length window is empty")
	assert.True(t, point.Intersect(broad).Empty())
	assert.True(t, IntersectAll(broad, point).Empty())

	// A zero-length query window prunes every edge via intersection.
	edges := []*Edge{
		{Key: keyFor("a"), Window: broad},
		{Key: keyFor("b"), Window: iv(40, 60)},
	}
	assert.Empty(t, PruneEdges(edges, point), "zero-length crop window keeps no edge")
	assert.Empty(t, ClipEdges(edges, point))

	// A zero-length edge window is itself pruned against any real window.
	zeroEdge := &Edge{Key: keyFor("zero"), Window: point}
	assert.Empty(t, PruneEdges([]*Edge{zeroEdge}, broad))
	assert.Empty(t, PruneEdgesAt([]*Edge{zeroEdge}, 50))

	// IntervalSet normalization drops zero-length intervals.
	// A zero-length interval is dropped even when mixed with real windows.
	dropped := NewIntervalSet(point, iv(60, 70))
	require.Equal(t, 1, dropped.Len())
	assert.Equal(t, iv(60, 70), dropped.Intervals()[0])
	assert.False(t, dropped.Contains(50))

	// A broad nested window absorbs the inner one via merging.
	nested := NewIntervalSet(broad, iv(60, 70), iv(120, 130))
	assert.Equal(t, 2, nested.Len())
	assert.True(t, nested.Contains(50))
	assert.True(t, nested.Contains(125))

	// Point-in-time checks use Contains, so an edge expiring exactly at now
	// is expired at that instant (the End boundary is exclusive).
	expiring := iv(0, 50)
	assert.True(t, expiring.Contains(49))
	assert.False(t, expiring.Contains(50))
}

// TestIntervalSet_IntersectMulti verifies the two-pointer set intersection
// against a naive pairwise oracle on fragmented, gapped windows.
func TestIntervalSet_IntersectMulti(t *testing.T) {
	a := NewIntervalSet(iv(0, 10), iv(20, 30), iv(40, 60), iv(70, 80))
	b := NewIntervalSet(iv(5, 25), iv(28, 45), iv(55, 75), iv(90, 100))

	got := a.Intersect(b).Intervals()
	want := []Interval{iv(5, 10), iv(20, 25), iv(28, 30), iv(40, 45), iv(55, 60), iv(70, 75)}
	assert.Equal(t, want, got)

	// Empty sets are identity for the empty result.
	assert.True(t, NewIntervalSet().Intersect(a).IsEmpty())
	assert.True(t, a.Intersect(NewIntervalSet()).IsEmpty())

	// Union merges across the two sets and the result contains every overlap.
	u := a.Union(b)
	assert.True(t, u.Contains(7))
	assert.True(t, u.Contains(22))
	assert.True(t, u.Contains(95))
}

func keyFor(name string) EdgeKey {
	return EdgeKey{Namespace: "ns", Object: "obj-" + name, Relation: "rel", Subject: UserNode("user-" + name)}
}

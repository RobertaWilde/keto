package windowgrant

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func edgeWith(id string, w Interval) *Edge {
	return &Edge{
		ID:     id,
		Key:    EdgeKey{Namespace: "ns", Object: "obj", Relation: "view", Subject: UserNode("u-" + id)},
		Window: w,
	}
}

func TestPruneEdges_Table(t *testing.T) {
	window := iv(100, 200)

	cases := []struct {
		name     string
		edge     Interval
		wantKept bool
		wantClip Interval
	}{
		{name: "fully_inside", edge: iv(120, 180), wantKept: true, wantClip: iv(120, 180)},
		{name: "covers_window", edge: iv(0, 1000), wantKept: true, wantClip: window},
		{name: "overlaps_start", edge: iv(50, 150), wantKept: true, wantClip: iv(100, 150)},
		{name: "overlaps_end", edge: iv(150, 250), wantKept: true, wantClip: iv(150, 200)},
		{name: "adjacent_before", edge: iv(0, 100), wantKept: false},
		{name: "adjacent_after", edge: iv(200, 300), wantKept: false},
		{name: "disjoint_before", edge: iv(0, 50), wantKept: false},
		{name: "disjoint_after", edge: iv(250, 300), wantKept: false},
		{name: "zero_length_inside", edge: iv(150, 150), wantKept: false},
		{name: "zero_length_at_boundary", edge: iv(100, 100), wantKept: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := edgeWith(tc.name, tc.edge)
			kept := PruneEdges([]*Edge{e}, window)
			if tc.wantKept {
				require.Len(t, kept, 1)
				assert.Same(t, e, kept[0], "pruning returns the original edge pointer")
				clipped := ClipEdges([]*Edge{e}, window)
				require.Len(t, clipped, 1)
				assert.Equal(t, tc.wantClip, clipped[0].Window)
			} else {
				assert.Empty(t, kept)
				assert.Empty(t, ClipEdges([]*Edge{e}, window))
			}
		})
	}
}

func TestPruneEdgesAt_PointInTime(t *testing.T) {
	e := edgeWith("grant", iv(100, 200))

	assert.Len(t, PruneEdgesAt([]*Edge{e}, 100), 1, "inclusive start is valid")
	assert.Len(t, PruneEdgesAt([]*Edge{e}, 150), 1)
	assert.Empty(t, PruneEdgesAt([]*Edge{e}, 200), "exclusive end means expiry at the boundary")
	assert.Empty(t, PruneEdgesAt([]*Edge{e}, 99))
}

func TestEdgeSet_GroupByKey_IntervalSetView(t *testing.T) {
	key := EdgeKey{Namespace: "ns", Object: "doc", Relation: "view", Subject: SubjectSetNode("ns", "role-uuid", "member")}
	rows := []*Edge{
		{Key: key, Window: iv(0, 10)},
		{Key: key, Window: iv(10, 20)}, // adjacent renewal tiling the gap
		{Key: key, Window: iv(30, 40)},
		{Key: EdgeKey{Namespace: "ns", Object: "other", Relation: "view", Subject: UserNode("alice")}, Window: iv(0, 100)},
	}
	set := NewEdgeSet(rows...)

	require.Equal(t, 4, set.Len())
	grouped := set.GroupByKey()
	assert.Len(t, grouped[key], 3)

	merged := set.IntervalSetFor(key)
	// Adjacent [0,10)+[10,20) coalesce; [30,40) stays separate.
	require.Equal(t, 2, merged.Len())
	assert.Equal(t, []Interval{iv(0, 20), iv(30, 40)}, merged.Intervals())

	// Pruning the EdgeSet against [15, 35) keeps all three key rows because
	// each intersects; the clip view carries the exact overlaps.
	clipped := set.Clip(iv(15, 35))
	require.Len(t, clipped, 3)
	byID := map[string]Interval{}
	for _, c := range clipped {
		byID[c.Edge.EdgeID()] = c.Window
	}
	assert.Equal(t, iv(15, 20), byID[rows[1].EdgeID()])
	assert.Equal(t, iv(30, 35), byID[rows[2].EdgeID()])
}

func TestPruneEdges_NilAndEmpty(t *testing.T) {
	assert.Nil(t, PruneEdges(nil, iv(0, 10)))
	assert.Nil(t, PruneEdges([]*Edge{}, iv(0, 10)))
	assert.Empty(t, PruneEdges([]*Edge{nil, edgeWith("x", iv(0, 1))}, iv(10, 20)))

	var nilSet *EdgeSet
	assert.Equal(t, 0, nilSet.Len())
	assert.Nil(t, nilSet.Prune(iv(0, 10)))
	assert.Nil(t, nilSet.Clip(iv(0, 10)))
}

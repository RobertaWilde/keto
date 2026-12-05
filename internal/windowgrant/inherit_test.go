package windowgrant

import (
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roleScenario builds the report's motivating graph:
//
//	user:alice ──(long-lived membership)──▶ keto:<role>#member
//	                                            │
//	                            (temporary grant [t0,t1))
//	                                            ▼
//	                                   keto:<doc>#view
//
// The indirect permission alice -> doc#view is only valid for the
// intersection of the two edge windows, i.e. the temporary grant window.
type roleScenario struct {
	t0, t1, t2 time.Time
	alice      NodeRef
	roleNode   NodeRef
	docView    NodeRef
	memberEdge *Edge
	grantEdge  *Edge
	edges      []*Edge
}

func newRoleScenario(t *testing.T) *roleScenario {
	t.Helper()
	roleID := uuid.Must(uuid.FromString("11111111-1111-1111-1111-111111111111"))
	docID := uuid.Must(uuid.FromString("22222222-2222-2222-2222-222222222222"))
	aliceID := uuid.Must(uuid.FromString("33333333-3333-3333-3333-333333333333"))

	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)      // temporary grant expiry (exclusive)
	t2 := t0.Add(24 * time.Hour) // role membership is long-lived

	alice := UserNode(aliceID.String())
	roleNode := SubjectSetNode("keto", roleID.String(), "member")
	docView := RelationNode("keto", docID.String(), "view")

	memberEdge := &Edge{
		Key:    EdgeKey{Namespace: "keto", Object: roleID.String(), Relation: "member", Subject: alice},
		Window: NewInterval(t0.Add(-time.Hour), t2),
	}
	grantEdge := &Edge{
		Key:    EdgeKey{Namespace: "keto", Object: docID.String(), Relation: "view", Subject: roleNode},
		Window: NewInterval(t0, t1),
	}
	return &roleScenario{
		t0: t0, t1: t1, t2: t2,
		alice: alice, roleNode: roleNode, docView: docView,
		memberEdge: memberEdge, grantEdge: grantEdge,
		edges: []*Edge{memberEdge, grantEdge},
	}
}

func (s *roleScenario) pathWindow() Interval {
	return IntersectAll(s.memberEdge.Window, s.grantEdge.Window)
}

// TestInheritance_TemporaryRoleGrantExpiry is the end-to-end semantics of the
// bug report: while the temporary role grant is alive the inherited indirect
// permission exists; at the expiry boundary and afterwards it is pruned even
// though the user's role membership is still valid.
func TestInheritance_TemporaryRoleGrantExpiry(t *testing.T) {
	s := newRoleScenario(t)

	require.Equal(t, NewInterval(s.t0, s.t1), s.pathWindow())

	inside := s.t0.Add(30 * time.Minute)
	ok, path := CheckInheritedAt(s.edges, s.alice, s.docView, NowNanos(inside), 0)
	require.True(t, ok, "inherited view must be allowed inside the grant window")
	require.Equal(t, 2, path.Hops())
	assert.True(t, path.Indirect())
	assert.Equal(t, NewInterval(s.t0, s.t1), path.Window)
	assert.True(t, path.Contains(NowNanos(inside)))

	// The inclusive start is already effective.
	ok, _ = CheckInheritedAt(s.edges, s.alice, s.docView, NowNanos(s.t0), 0)
	assert.True(t, ok, "grant start is inclusive")

	// Exactly at the exclusive expiry boundary the indirect permission is gone.
	ok, _ = CheckInheritedAt(s.edges, s.alice, s.docView, NowNanos(s.t1), 0)
	assert.False(t, ok, "indirect permission must not survive the grant's exclusive end")

	after := s.t1.Add(time.Second)
	ok, _ = CheckInheritedAt(s.edges, s.alice, s.docView, NowNanos(after), 0)
	assert.False(t, ok, "indirect permission must be pruned after expiry")

	// Before the grant becomes effective the chain intersection does not cover now.
	before := s.t0.Add(-30 * time.Minute)
	ok, _ = CheckInheritedAt(s.edges, s.alice, s.docView, NowNanos(before), 0)
	assert.False(t, ok, "pending grant must not confer the inherited permission")

	// The direct role membership remains valid throughout (long window), so the
	// pruning is surgical: only the window-constrained inherited edge is cut.
	ok, _ = CheckInheritedAt(s.edges, s.alice, s.roleNode, NowNanos(after), 0)
	assert.True(t, ok, "direct role membership is unaffected by the temporary grant expiry")
}

// TestPruneInherited_ClipsToWindow verifies the pruning operation keeps only
// the window-valid derived edges and reports the exact intersection interval.
func TestPruneInherited_ClipsToWindow(t *testing.T) {
	s := newRoleScenario(t)

	// Query window strictly inside the grant: the inherited edge survives and
	// its active interval is the nested intersection.
	qStart := s.t0.Add(15 * time.Minute)
	qEnd := s.t0.Add(45 * time.Minute)
	pruned := PruneInherited(s.edges, NewInterval(qStart, qEnd), 0)

	var docDerived *PrunedDerived
	var roleDerived *PrunedDerived
	for i := range pruned {
		switch DerivedKey(pruned[i].Derived.Subject, pruned[i].Derived.Target) {
		case DerivedKey(s.alice, s.docView):
			docDerived = &pruned[i]
		case DerivedKey(s.alice, s.roleNode):
			roleDerived = &pruned[i]
		}
	}
	require.NotNil(t, docDerived, "doc inheritance must survive an overlapping window")
	require.Equal(t, 1, docDerived.Active.Len())
	assert.Equal(t, NewInterval(qStart, qEnd), docDerived.Active.Intervals()[0])

	require.NotNil(t, roleDerived)
	assert.Equal(t, 1, roleDerived.Active.Len())
	assert.Equal(t, NewInterval(qStart, qEnd), roleDerived.Active.Intervals()[0])
	// The unclipped role membership remains valid well past the query window.
	assert.True(t, roleDerived.Derived.ValidAt(NowNanos(s.t1.Add(-time.Minute))))

	// Query window adjacent after the grant end [t1, t1+1h): intersection with
	// the path window [t0,t1) is empty, so the inherited doc edge is pruned;
	// the long-lived role edge still survives.
	afterWindow := NewInterval(s.t1, s.t1.Add(time.Hour))
	prunedAfter := PruneInherited(s.edges, afterWindow, 0)
	for _, pd := range prunedAfter {
		assert.NotEqual(t, DerivedKey(s.alice, s.docView), DerivedKey(pd.Derived.Subject, pd.Derived.Target),
			"expired inherited edge must not be returned for a post-expiry window")
	}
	foundRole := false
	for _, pd := range prunedAfter {
		if DerivedKey(pd.Derived.Subject, pd.Derived.Target) == DerivedKey(s.alice, s.roleNode) {
			foundRole = true
		}
	}
	assert.True(t, foundRole, "the still-valid direct membership must survive pruning")

	// A zero-length query window prunes every derived edge.
	assert.Empty(t, PruneInherited(s.edges, NewInterval(s.t0.Add(30*time.Minute), s.t0.Add(30*time.Minute)), 0))
}

// TestInheritance_DiamondPathUnion verifies that multiple paths to the same
// target aggregate into an interval set union: the derived edge is valid when
// any complete chain is valid.
func TestInheritance_DiamondPathUnion(t *testing.T) {
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	alice := UserNode("alice")
	roleA := SubjectSetNode("ns", "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", "member")
	roleB := SubjectSetNode("ns", "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", "member")
	target := RelationNode("ns", "cccccccc-cccc-cccc-cccc-cccccccccccc", "doc")

	edges := []*Edge{
		{Key: EdgeKey{Namespace: "ns", Object: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", Relation: "member", Subject: alice}, Window: NewInterval(base, base.Add(10*time.Hour))},
		{Key: EdgeKey{Namespace: "ns", Object: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", Relation: "member", Subject: alice}, Window: NewInterval(base, base.Add(10*time.Hour))},
		// Path via A is only valid in [0,2h); path via B in [3h,5h).
		{Key: EdgeKey{Namespace: "ns", Object: "cccccccc-cccc-cccc-cccc-cccccccccccc", Relation: "doc", Subject: roleA}, Window: NewInterval(base, base.Add(2*time.Hour))},
		{Key: EdgeKey{Namespace: "ns", Object: "cccccccc-cccc-cccc-cccc-cccccccccccc", Relation: "doc", Subject: roleB}, Window: NewInterval(base.Add(3*time.Hour), base.Add(5*time.Hour))},
	}

	derived := BuildInheritance(edges, 0)
	var doc *DerivedEdge
	for i := range derived {
		if DerivedKey(derived[i].Subject, derived[i].Target) == DerivedKey(alice, target) {
			doc = &derived[i]
		}
	}
	require.NotNil(t, doc)
	assert.Len(t, doc.Paths, 2)
	require.Equal(t, 2, doc.Windows.Len(), "disjoint path windows stay as two intervals")

	assert.True(t, doc.ValidAt(NowNanos(base.Add(1*time.Hour))), "path A window is active")
	assert.False(t, doc.ValidAt(NowNanos(base.Add(2*time.Hour+30*time.Minute))), "gap between the two path windows")
	assert.True(t, doc.ValidAt(NowNanos(base.Add(4*time.Hour))), "path B window is active")
	assert.False(t, doc.ValidAt(NowNanos(base.Add(6*time.Hour))), "both paths expired")
}

// TestInheritance_CycleTerminates ensures cyclic subject-set graphs cannot
// hang traversal or derivation.
func TestInheritance_CycleTerminates(t *testing.T) {
	a := SubjectSetNode("ns", "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", "r")
	b := SubjectSetNode("ns", "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", "r")
	alice := UserNode("alice")
	edges := []*Edge{
		{Key: EdgeKey{Namespace: "ns", Object: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", Relation: "r", Subject: alice}, Window: NewInterval(time.Now().Add(-time.Hour), time.Now().Add(time.Hour))},
		{Key: EdgeKey{Namespace: "ns", Object: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", Relation: "r", Subject: b}, Window: NewInterval(time.Now().Add(-time.Hour), time.Now().Add(time.Hour))},
		{Key: EdgeKey{Namespace: "ns", Object: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", Relation: "r", Subject: a}, Window: NewInterval(time.Now().Add(-time.Hour), time.Now().Add(time.Hour))},
	}

	done := make(chan struct{})
	var ok bool
	go func() {
		ok, _ = CheckInheritedAt(edges, alice, b, NowNanos(time.Now()), 8)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cyclic graph traversal did not terminate")
	}
	assert.True(t, ok, "the cycle still contains a valid reachable path alice->a->b")

	derived := BuildInheritance(edges, 8)
	assert.NotEmpty(t, derived)
}

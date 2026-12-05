package windowgrant_test

import (
	"fmt"
	"time"

	"github.com/ory/keto/internal/windowgrant"
)

// ExampleCheckInheritedAt shows the fix for the reported bug: a temporary
// role grant expires, and the indirect permission inherited through that
// role is pruned at the exact exclusive expiry boundary even though the
// user's membership in the role is still valid.
func ExampleCheckInheritedAt() {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)

	alice := windowgrant.UserNode("33333333-3333-3333-3333-333333333333")
	role := windowgrant.SubjectSetNode("keto", "11111111-1111-1111-1111-111111111111", "member")
	docView := windowgrant.RelationNode("keto", "22222222-2222-2222-2222-222222222222", "view")

	edges := []*windowgrant.Edge{
		{
			Key:    windowgrant.EdgeKey{Namespace: "keto", Object: "11111111-1111-1111-1111-111111111111", Relation: "member", Subject: alice},
			Window: windowgrant.NewInterval(t0.Add(-time.Hour), t0.Add(24*time.Hour)),
		},
		{
			Key:    windowgrant.EdgeKey{Namespace: "keto", Object: "22222222-2222-2222-2222-222222222222", Relation: "view", Subject: role},
			Window: windowgrant.NewInterval(t0, t1),
		},
	}

	inside := t0.Add(30 * time.Minute)
	ok, path := windowgrant.CheckInheritedAt(edges, alice, docView, windowgrant.NowNanos(inside), 0)
	fmt.Printf("inside window: allowed=%v hops=%d pathEndsAtExpiry=%v\n", ok, path.Hops(), path.Window.End == windowgrant.NowNanos(t1))

	atExpiry, _ := windowgrant.CheckInheritedAt(edges, alice, docView, windowgrant.NowNanos(t1), 0)
	fmt.Printf("at expiry boundary: allowed=%v\n", atExpiry)

	// Output:
	// inside window: allowed=true hops=2 pathEndsAtExpiry=true
	// at expiry boundary: allowed=false
}

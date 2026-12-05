package windowgrant_test

import (
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ory/keto/internal/check"
	"github.com/ory/keto/internal/driver"
	"github.com/ory/keto/internal/namespace"
	"github.com/ory/keto/internal/namespace/ast"
	"github.com/ory/keto/internal/relationtuple"
	"github.com/ory/keto/internal/windowgrant"
)

// TestPropagation_EndToEndCheckEngine is the full story from the bug report:
//
//	alice is a member of role admins (long-lived); the role is attached to
//	the document through a temporary grant that has expired.
//
// The unmodified Keto check engine cannot see time windows, so it still
// returns the inherited permission. The windowgrant layer computes the path
// intersection and flags the grant expired; propagation deletes the expired
// grant tuple through the real SQLite manager; after that the real check
// engine denies the inherited permission.
func TestPropagation_EndToEndCheckEngine(t *testing.T) {
	ctx := t.Context()
	const nsName = "wgrant_engine"

	nsDef := &namespace.Namespace{
		Name: nsName,
		Relations: []ast.Relation{
			// Direct role membership.
			{Name: "member"},
			// The document -> role subject-set pointer (the temporary grant).
			{Name: "role"},
			// view inherits through the role pointer: load doc#role tuples and
			// check the subject against the role's member relation.
			{
				Name: "view",
				SubjectSetRewrite: &ast.SubjectSetRewrite{
					Operation: ast.OperatorOr,
					Children: ast.Children{
						&ast.TupleToSubjectSet{Relation: "role", ComputedSubjectSetRelation: "member"},
					},
				},
			},
		},
	}

	reg := driver.NewSqliteTestRegistry(t, driver.WithNamespaces([]*namespace.Namespace{nsDef}))
	manager := reg.RelationTupleManager()
	engine := check.NewEngine(reg)

	docID := uuid.Must(uuid.NewV4())
	roleID := uuid.Must(uuid.NewV4())
	aliceID := uuid.Must(uuid.NewV4())

	tempGrantTuple := &relationtuple.RelationTuple{
		Namespace: nsName,
		Object:    docID,
		Relation:  "role",
		Subject:   &relationtuple.SubjectSet{Namespace: nsName, Object: roleID, Relation: "member"},
	}
	membershipTuple := &relationtuple.RelationTuple{
		Namespace: nsName,
		Object:    roleID,
		Relation:  "member",
		Subject:   &relationtuple.SubjectID{ID: aliceID},
	}
	require.NoError(t, manager.WriteRelationTuples(ctx, tempGrantTuple, membershipTuple))

	query := &relationtuple.RelationTuple{
		Namespace: nsName,
		Object:    docID,
		Relation:  "view",
		Subject:   &relationtuple.SubjectID{ID: aliceID},
	}

	// The stock engine sees the graph without time awareness and grants the
	// inherited permission while both tuples exist.
	before := engine.CheckRelationTuple(ctx, query, 10)
	require.NoError(t, before.Err)
	assert.Equal(t, check.IsMember, before.Membership, "the role chain grants view before propagation")

	now := time.Now().UTC()
	grantWindow := windowgrant.NewInterval(now.Add(-2*time.Hour), now.Add(-time.Hour))
	membershipWindow := windowgrant.NewInterval(now.Add(-2*time.Hour), now.Add(24*time.Hour))

	grantEdge, err := windowgrant.EdgeFromTuple(tempGrantTuple, grantWindow)
	require.NoError(t, err)
	membershipEdge, err := windowgrant.EdgeFromTuple(membershipTuple, membershipWindow)
	require.NoError(t, err)

	store := windowgrant.NewStore()
	require.NoError(t, store.Upsert(grantEdge))
	require.NoError(t, store.Upsert(membershipEdge))

	alice := windowgrant.UserNode(aliceID.String())
	roleLinkTarget := windowgrant.RelationNode(nsName, docID.String(), "role")

	// The interval algebra agrees with the clock: the chain was valid inside
	// the grant window but is expired at now.
	inside := now.Add(-90 * time.Minute)
	okInside, path := windowgrant.CheckInheritedAt(store.Snapshot(), alice, roleLinkTarget, windowgrant.NowNanos(inside), 0)
	require.True(t, okInside, "path intersection is valid inside the temporary grant window")
	assert.Equal(t, grantWindow, path.Window)
	okNow, _ := windowgrant.CheckInheritedAt(store.Snapshot(), alice, roleLinkTarget, windowgrant.NowNanos(now), 0)
	assert.False(t, okNow, "path intersection is expired at the propagation instant")

	// Propagate expiry into the real Keto tuple store.
	propagator := windowgrant.NewPropagator(store, windowgrant.SystemClock{}, windowgrant.NewTupleSink(manager))
	report, err := propagator.Propagate(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, 1, report.DeletedTuples)

	// The expired grant tuple is gone; the membership tuple survives.
	exists, err := manager.ExistsRelationTuples(ctx, tempGrantTuple.ToQuery())
	require.NoError(t, err)
	assert.False(t, exists)
	memberExists, err := manager.ExistsRelationTuples(ctx, membershipTuple.ToQuery())
	require.NoError(t, err)
	assert.True(t, memberExists)

	// The real check engine now denies the inherited indirect permission.
	after := engine.CheckRelationTuple(ctx, query, 10)
	require.NoError(t, after.Err)
	assert.NotEqual(t, check.IsMember, after.Membership, "expiry propagation must prune the inherited permission at the engine")

	allowed, err := engine.CheckIsMember(ctx, query, 10)
	require.NoError(t, err)
	assert.False(t, allowed, "CheckIsMember must report false after propagation")
}

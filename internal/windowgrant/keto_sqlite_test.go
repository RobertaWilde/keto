package windowgrant_test

import (
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ory/keto/internal/driver"
	"github.com/ory/keto/internal/relationtuple"
	"github.com/ory/keto/internal/windowgrant"
)

// TestPropagator_SQLiteTupleStore is the end-to-end storage half of expiry
// propagation: windowed edges are the in-process model; when the temporary
// grant reaches its end, the propagator maps it back to the ordinary Keto
// relation tuple and deletes it through the real SQLite-backed manager. The
// unchanged Keto check path would then no longer traverse the expired grant,
// so the inherited indirect permission cannot stay attached.
func TestPropagator_SQLiteTupleStore(t *testing.T) {
	ctx := t.Context()
	reg := driver.NewSqliteTestRegistry(t)
	manager := reg.RelationTupleManager()

	docID := uuid.Must(uuid.NewV4())
	roleID := uuid.Must(uuid.NewV4())
	aliceID := uuid.Must(uuid.NewV4())
	ns := "windowgrant_sqlite"

	grantTuple := &relationtuple.RelationTuple{
		Namespace: ns,
		Object:    docID,
		Relation:  "view",
		Subject: &relationtuple.SubjectSet{
			Namespace: ns,
			Object:    roleID,
			Relation:  "member",
		},
	}
	membershipTuple := &relationtuple.RelationTuple{
		Namespace: ns,
		Object:    roleID,
		Relation:  "member",
		Subject:   &relationtuple.SubjectID{ID: aliceID},
	}
	require.NoError(t, manager.WriteRelationTuples(ctx, grantTuple, membershipTuple))

	now := time.Now().UTC()
	// The temporary doc grant expired one hour ago; the role membership is
	// still valid for another day.
	grantWindow := windowgrant.NewInterval(now.Add(-2*time.Hour), now.Add(-time.Hour))
	membershipWindow := windowgrant.NewInterval(now.Add(-2*time.Hour), now.Add(24*time.Hour))

	grantEdge, err := windowgrant.EdgeFromTuple(grantTuple, grantWindow)
	require.NoError(t, err)
	membershipEdge, err := windowgrant.EdgeFromTuple(membershipTuple, membershipWindow)
	require.NoError(t, err)

	store := windowgrant.NewStore()
	require.NoError(t, store.Upsert(grantEdge))
	require.NoError(t, store.Upsert(membershipEdge))

	// Before propagation the graph layer already rejects the indirect path at
	// now because the grant intersection ended in the past.
	alice := windowgrant.UserNode(aliceID.String())
	docView := windowgrant.RelationNode(ns, docID.String(), "view")
	ok, _ := windowgrant.CheckInheritedAt(store.Snapshot(), alice, docView, windowgrant.NowNanos(now), 0)
	assert.False(t, ok, "window pruning rejects the expired inheritance before tuple deletion")

	propagator := windowgrant.NewPropagator(store, windowgrant.SystemClock{}, windowgrant.NewTupleSink(manager))
	report, err := propagator.Propagate(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, 1, report.DeletedTuples, "exactly the expired grant tuple is deleted")
	require.Len(t, report.ExpiredEdges, 1)

	// The expired grant tuple is gone from the real Keto store...
	grantQuery := grantTuple.ToQuery()
	exists, err := manager.ExistsRelationTuples(ctx, grantQuery)
	require.NoError(t, err)
	assert.False(t, exists, "expired temporary grant tuple must be deleted from Keto storage")

	// ...while the long-lived role membership tuple remains.
	membershipExists, err := manager.ExistsRelationTuples(ctx, membershipTuple.ToQuery())
	require.NoError(t, err)
	assert.True(t, membershipExists, "valid role membership must not be deleted by grant expiry propagation")

	all, _, err := manager.GetRelationTuples(ctx, &relationtuple.RelationQuery{Namespace: &ns})
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, membershipTuple.String(), all[0].String())

	// A second sweep is idempotent against the SQL store.
	repeat, err := propagator.Propagate(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, 0, repeat.DeletedTuples)
}

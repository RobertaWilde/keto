package windowgrant_test

import (
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ory/keto/internal/relationtuple"
	"github.com/ory/keto/internal/windowgrant"
)

func TestKetoAdapter_TupleEdgeRoundTrip(t *testing.T) {
	docID := uuid.Must(uuid.NewV4())
	roleID := uuid.Must(uuid.NewV4())
	aliceID := uuid.Must(uuid.NewV4())
	window := windowgrant.NewInterval(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))

	t.Run("subject-set inheritance edge", func(t *testing.T) {
		rt := &relationtuple.RelationTuple{
			Namespace: "keto",
			Object:    docID,
			Relation:  "view",
			Subject: &relationtuple.SubjectSet{
				Namespace: "keto",
				Object:    roleID,
				Relation:  "member",
			},
		}
		edge, err := windowgrant.EdgeFromTuple(rt, window)
		require.NoError(t, err)
		assert.Equal(t, "keto", edge.Key.Namespace)
		assert.Equal(t, docID.String(), edge.Key.Object)
		assert.Equal(t, "view", edge.Key.Relation)
		assert.Equal(t, windowgrant.SubjectSetNode("keto", roleID.String(), "member"), edge.Key.Subject)
		assert.Equal(t, window, edge.Window)

		back, err := windowgrant.TupleFromEdge(edge)
		require.NoError(t, err)
		assert.Equal(t, rt, back)
	})

	t.Run("concrete user edge", func(t *testing.T) {
		rt := &relationtuple.RelationTuple{
			Namespace: "keto",
			Object:    roleID,
			Relation:  "member",
			Subject:   &relationtuple.SubjectID{ID: aliceID},
		}
		edge, err := windowgrant.EdgeFromTuple(rt, window)
		require.NoError(t, err)
		assert.Equal(t, windowgrant.UserNode(aliceID.String()), edge.Key.Subject)

		back, err := windowgrant.TupleFromEdge(edge)
		require.NoError(t, err)
		assert.Equal(t, rt, back)
	})

	t.Run("invalid inputs", func(t *testing.T) {
		_, err := windowgrant.EdgeFromTuple(nil, window)
		require.Error(t, err)

		badObject := &windowgrant.Edge{Key: windowgrant.EdgeKey{
			Namespace: "ns", Object: "not-a-uuid", Relation: "r", Subject: windowgrant.UserNode(aliceID.String()),
		}, Window: window}
		_, err = windowgrant.TupleFromEdge(badObject)
		require.Error(t, err)

		badSubject := &windowgrant.Edge{Key: windowgrant.EdgeKey{
			Namespace: "ns", Object: docID.String(), Relation: "r", Subject: windowgrant.NodeRef("garbage-node"),
		}, Window: window}
		_, err = windowgrant.TupleFromEdge(badSubject)
		require.Error(t, err)

		_, err = windowgrant.ParseNodeRef(windowgrant.NodeRef("user/not-a-uuid"))
		require.Error(t, err)
	})
}

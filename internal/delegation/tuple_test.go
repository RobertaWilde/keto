package delegation_test

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ory/keto/internal/delegation"
	"github.com/ory/keto/internal/relationtuple"
)

// fakeTupleManager records the tuple operations driven by the Syncer.
type fakeTupleManager struct {
	written []*relationtuple.RelationTuple
	deleted []*relationtuple.RelationTuple
	present map[string]struct{}
}

func newFakeTupleManager() *fakeTupleManager {
	return &fakeTupleManager{present: make(map[string]struct{})}
}

func tupleKey(rt *relationtuple.RelationTuple) string { return rt.String() }

func (f *fakeTupleManager) WriteRelationTuples(_ context.Context, rs ...*relationtuple.RelationTuple) error {
	f.written = append(f.written, rs...)
	for _, rt := range rs {
		f.present[tupleKey(rt)] = struct{}{}
	}
	return nil
}

func (f *fakeTupleManager) DeleteRelationTuples(_ context.Context, rs ...*relationtuple.RelationTuple) error {
	f.deleted = append(f.deleted, rs...)
	for _, rt := range rs {
		delete(f.present, tupleKey(rt))
	}
	return nil
}

func (f *fakeTupleManager) ExistsRelationTuples(_ context.Context, q *relationtuple.RelationQuery) (bool, error) {
	if q == nil || q.Namespace == nil || q.Object == nil || q.Relation == nil {
		return false, nil
	}
	subject := ""
	if q.Subject != nil {
		subject = q.Subject.String()
	}
	key := *q.Namespace + ":" + q.Object.String() + "#" + *q.Relation + "@" + subject
	_, ok := f.present[key]
	return ok, nil
}

func validDelegationKey() delegation.Key {
	return delegation.Key{
		Namespace: "files",
		Object:    "00000000-0000-0000-0000-000000000001",
		Relation:  "view",
		Delegator: "11111111-1111-1111-1111-000000000001",
		Delegatee: "22222222-2222-2222-2222-000000000002",
	}
}

func TestTupleMapperRoundTrip(t *testing.T) {
	mapper := delegation.NewTupleMapper()
	store := delegation.NewStore(delegation.NewManualClock(testBaseTime))
	d := createWindow(t, store, validDelegationKey(), testBaseTime, testBaseTime.Add(time.Hour))

	rt, err := mapper.ToRelationTuple(d)
	require.NoError(t, err)
	assert.Equal(t, "files", rt.Namespace)
	assert.Equal(t, "view", rt.Relation)
	assert.Equal(t, uuid.Must(uuid.FromString("00000000-0000-0000-0000-000000000001")), rt.Object)
	subjectID, ok := rt.Subject.(*relationtuple.SubjectID)
	require.True(t, ok)
	assert.Equal(t, uuid.Must(uuid.FromString("22222222-2222-2222-2222-000000000002")), subjectID.ID)

	// Subject-set delegatee maps to a SubjectSet.
	setKey := validDelegationKey()
	setKey.Delegatee = "groups:00000000-0000-0000-0000-000000000009#members"
	dSet := createWindow(t, store, setKey, testBaseTime, testBaseTime.Add(time.Hour))
	rtSet, err := mapper.ToRelationTuple(dSet)
	require.NoError(t, err)
	subjectSet, ok := rtSet.Subject.(*relationtuple.SubjectSet)
	require.True(t, ok)
	assert.Equal(t, "groups", subjectSet.Namespace)
	assert.Equal(t, "members", subjectSet.Relation)

	// Non-UUID object is a hard mapping error rather than silently corrupting
	// the relation model.
	bad := d
	bad.Key.Object = "not-a-uuid"
	_, err = mapper.ToRelationTuple(bad)
	require.Error(t, err)
}

func TestSyncerLifecycle(t *testing.T) {
	ctx := context.Background()
	clock := delegation.NewManualClock(testBaseTime)
	store := delegation.NewStore(clock)
	tuples := newFakeTupleManager()
	syncer := delegation.NewSyncer(store, tuples)

	d := createWindow(t, store, validDelegationKey(), testBaseTime, testBaseTime.Add(time.Hour))

	// Inside the window: EnsureTuple writes the backing relation tuple.
	require.NoError(t, syncer.EnsureTuple(ctx, d))
	require.Len(t, tuples.written, 1)
	assert.Empty(t, tuples.deleted)
	assert.Equal(t, "files:00000000-0000-0000-0000-000000000001#view@22222222-2222-2222-2222-000000000002", tuples.written[0].String())

	// Idempotent: the tuple already exists, so no second write.
	require.NoError(t, syncer.EnsureTuple(ctx, d))
	assert.Len(t, tuples.written, 1)

	// At the expiry boundary the sweep expires the delegation and the syncer
	// removes the backing tuple so the existing check engine denies access.
	clock.Set(d.ExpiresAt)
	result := store.Sweep()
	require.Equal(t, 1, result.CountExpired())
	require.NoError(t, syncer.HandleSweep(ctx, result))
	require.Len(t, tuples.deleted, 1)
	assert.Equal(t, tuples.written[0].String(), tuples.deleted[0].String())

	// Ensuring an expired delegation removes any lingering tuple.
	tuples.present[tuples.written[0].String()] = struct{}{} // simulate drift
	expired, err := store.Get(d.ID)
	require.NoError(t, err)
	require.NoError(t, syncer.EnsureTuple(ctx, expired))
	assert.Len(t, tuples.deleted, 2)
}

func TestSyncerReconcile(t *testing.T) {
	ctx := context.Background()
	clock := delegation.NewManualClock(testBaseTime)
	store := delegation.NewStore(clock)
	tuples := newFakeTupleManager()
	syncer := delegation.NewSyncer(store, tuples)

	active := createWindow(t, store, validDelegationKey(), testBaseTime, testBaseTime.Add(2*time.Hour))
	expiredKey := validDelegationKey()
	expiredKey.Object = "00000000-0000-0000-0000-000000000002"
	expiredKey.Delegatee = "22222222-2222-2222-2222-000000000003"
	expired := createWindow(t, store, expiredKey, testBaseTime, testBaseTime.Add(30*time.Minute))

	// First reconcile: both are within window at base time -> two writes.
	written, removed, err := syncer.Reconcile(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, written)
	assert.Equal(t, 0, removed)
	assert.Len(t, tuples.written, 2)

	// Advance past the short window and mark it expired via sweep.
	clock.Set(testBaseTime.Add(time.Hour))
	res := store.Sweep()
	require.Equal(t, 1, res.CountExpired())

	// Reconcile aligns: writes nothing new, removes the expired tuple.
	written, removed, err = syncer.Reconcile(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, written)
	assert.Equal(t, 1, removed)

	// active is still granted; its tuple remains.
	_ = active
	_ = expired
	assert.Len(t, tuples.deleted, 1)
}

func TestFromRelationTuple(t *testing.T) {
	rt := &relationtuple.RelationTuple{
		Namespace: "docs",
		Object:    uuid.Must(uuid.FromString("00000000-0000-0000-0000-00000000000a")),
		Relation:  "edit",
		Subject:   &relationtuple.SubjectID{ID: uuid.Must(uuid.FromString("22222222-2222-2222-2222-00000000000b"))},
	}
	d := delegation.NewTupleMapper().FromRelationTuple(rt, "11111111-1111-1111-1111-00000000000c", testBaseTime, testBaseTime.Add(time.Hour))
	require.NotNil(t, d)
	assert.Equal(t, "docs", d.Key.Namespace)
	assert.Equal(t, "edit", d.Key.Relation)
	assert.Equal(t, "11111111-1111-1111-1111-00000000000c", d.Key.Delegator)
	assert.Equal(t, "22222222-2222-2222-2222-00000000000b", d.Key.Delegatee)
	assert.True(t, d.Validate() == nil)
}

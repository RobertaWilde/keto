package delegation_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ory/keto/internal/delegation"
)

var testBaseTime = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func testKey(i int) delegation.Key {
	return delegation.Key{
		Namespace: "files",
		Object:    fmt.Sprintf("00000000-0000-0000-0000-%012d", i),
		Relation:  "view",
		Delegator: fmt.Sprintf("11111111-1111-1111-1111-%012d", i%97),
		Delegatee: fmt.Sprintf("22222222-2222-2222-2222-%012d", i),
	}
}

func createWindow(t *testing.T, store *delegation.Store, key delegation.Key, effective, expires time.Time) *delegation.Delegation {
	t.Helper()
	d, err := store.Create(delegation.CreateInput{
		Key:         key,
		EffectiveAt: effective,
		ExpiresAt:   expires,
	})
	require.NoError(t, err)
	return d
}

// TestBoundary_ExpiryEqualsCurrentTime verifies the inclusive expiry boundary:
// ExpiresAt == clock.Now() is already expired.
func TestBoundary_ExpiryEqualsCurrentTime(t *testing.T) {
	clock := delegation.NewManualClock(testBaseTime)
	store := delegation.NewStore(clock)

	expires := testBaseTime.Add(2 * time.Hour)
	d := createWindow(t, store, testKey(1), testBaseTime, expires)

	// One nanosecond before the boundary: still inside the window.
	before := expires.Add(-time.Nanosecond)
	assert.True(t, d.InWindow(before))
	assert.False(t, d.ExpiredAt(before))
	assert.Equal(t, delegation.PhaseActive, d.PhaseAt(before))

	// Exactly at the expiry instant: expired (equality is the boundary).
	assert.False(t, d.InWindow(expires))
	assert.True(t, d.ExpiredAt(expires))
	assert.Equal(t, delegation.PhaseExpired, d.PhaseAt(expires))
	assert.False(t, d.GrantsAt(expires))

	// The sweep driven by the logical clock at the equality instant flips it.
	clock.Set(expires)
	result := store.Sweep()
	require.Equal(t, 1, result.CountExpired())
	assert.Equal(t, expires, result.Now)
	assert.Equal(t, delegation.StatusExpired, result.Expired[0].Status)

	got, err := store.Get(d.ID)
	require.NoError(t, err)
	assert.Equal(t, delegation.StatusExpired, got.Status)
	assert.Equal(t, int64(2), got.Version)

	// A second sweep is a no-op for the already-expired record.
	again := store.Sweep()
	assert.Equal(t, 0, again.CountExpired())
}

// TestBoundary_EffectiveEqualsCurrentTime verifies the inclusive start boundary.
func TestBoundary_EffectiveEqualsCurrentTime(t *testing.T) {
	clock := delegation.NewManualClock(testBaseTime)
	store := delegation.NewStore(clock)

	effective := testBaseTime.Add(time.Hour)
	d := createWindow(t, store, testKey(2), effective, effective.Add(time.Hour))

	clock.Set(effective.Add(-time.Nanosecond))
	assert.False(t, d.GrantsAt(clock.Now()))
	assert.Equal(t, delegation.PhasePending, d.PhaseAt(clock.Now()))

	clock.Set(effective)
	got, err := store.Get(d.ID)
	require.NoError(t, err)
	assert.True(t, got.GrantsAt(clock.Now()), "effective instant is inclusive")
	assert.Equal(t, delegation.PhaseActive, got.PhaseAt(clock.Now()))
}

// TestBoundary_NegativeWindowRejected covers negative and zero time windows.
func TestBoundary_NegativeWindowRejected(t *testing.T) {
	store := delegation.NewStore(delegation.NewManualClock(testBaseTime))

	t.Run("negative", func(t *testing.T) {
		_, err := store.Create(delegation.CreateInput{
			Key:         testKey(3),
			EffectiveAt: testBaseTime,
			ExpiresAt:   testBaseTime.Add(-time.Hour),
		})
		require.Error(t, err)
		assert.True(t, errors.Is(err, delegation.ErrInvalidWindow), "expected ErrInvalidWindow, got %v", err)
	})

	t.Run("zero", func(t *testing.T) {
		_, err := store.Create(delegation.CreateInput{
			Key:         testKey(4),
			EffectiveAt: testBaseTime,
			ExpiresAt:   testBaseTime,
		})
		require.Error(t, err)
		assert.True(t, errors.Is(err, delegation.ErrInvalidWindow))
	})

	t.Run("invalid identity", func(t *testing.T) {
		_, err := store.Create(delegation.CreateInput{
			Key:         delegation.Key{Namespace: "files", Relation: "view"},
			EffectiveAt: testBaseTime,
			ExpiresAt:   testBaseTime.Add(time.Hour),
		})
		require.Error(t, err)
		assert.True(t, errors.Is(err, delegation.ErrInvalidIdentity))
	})

	// No partial state was registered.
	assert.Equal(t, 0, store.Index().Len())
}

// TestRenewAfterExpiry verifies that renewing an expired delegation revives it.
func TestRenewAfterExpiry(t *testing.T) {
	clock := delegation.NewManualClock(testBaseTime)
	store := delegation.NewStore(clock)

	expiry := testBaseTime.Add(time.Hour)
	d := createWindow(t, store, testKey(5), testBaseTime, expiry)

	clock.Set(expiry.Add(time.Minute))
	swept := store.Sweep()
	require.Equal(t, 1, swept.CountExpired())

	// Renew with a new absolute window covering the logical now.
	newExpiry := clock.Now().Add(2 * time.Hour)
	renewed, err := store.Renew(d.ID, newExpiry)
	require.NoError(t, err)
	assert.Equal(t, delegation.StatusActive, renewed.Status)
	assert.Equal(t, newExpiry, renewed.ExpiresAt)
	assert.Equal(t, int64(3), renewed.Version) // create(1) -> sweep(2) -> renew(3)
	assert.True(t, renewed.GrantsAt(clock.Now()))

	// The sweep must not re-expire the renewed delegation at the same clock.
	assert.Equal(t, 0, store.Sweep().CountExpired())

	// Advancing to the new expiry boundary expires it again (equality).
	clock.Set(newExpiry)
	assert.Equal(t, 1, store.Sweep().CountExpired())
}

// TestBoundary_RenewAfterRevoked verifies revocation is terminal.
func TestBoundary_RenewAfterRevoked(t *testing.T) {
	clock := delegation.NewManualClock(testBaseTime)
	store := delegation.NewStore(clock)

	t.Run("active then revoked then renew", func(t *testing.T) {
		d := createWindow(t, store, testKey(6), testBaseTime, testBaseTime.Add(time.Hour))
		revoked, err := store.Revoke(d.ID, "manual cleanup")
		require.NoError(t, err)
		assert.Equal(t, delegation.StatusRevoked, revoked.Status)
		require.NotNil(t, revoked.RevokedAt)
		assert.Equal(t, "manual cleanup", revoked.RevokeReason)

		_, err = store.Renew(d.ID, testBaseTime.Add(48*time.Hour))
		require.Error(t, err)
		assert.True(t, errors.Is(err, delegation.ErrRevoked), "expected ErrRevoked, got %v", err)

		// Sweeps must not touch revoked records.
		clock.Set(testBaseTime.Add(24 * time.Hour))
		result := store.Sweep()
		assert.Equal(t, 0, result.CountExpired())

		got, err := store.Get(d.ID)
		require.NoError(t, err)
		assert.Equal(t, delegation.StatusRevoked, got.Status)
	})

	t.Run("expired then revoked then renew", func(t *testing.T) {
		d := createWindow(t, store, testKey(7), testBaseTime, testBaseTime.Add(time.Hour))
		clock.Set(testBaseTime.Add(2 * time.Hour))
		require.Equal(t, 1, store.Sweep().CountExpired())
		_, err := store.Revoke(d.ID, "revoke after expiry")
		require.NoError(t, err)

		_, err = store.Renew(d.ID, testBaseTime.Add(72*time.Hour))
		require.Error(t, err)
		assert.True(t, errors.Is(err, delegation.ErrRevoked))
	})

	t.Run("revoke is idempotent", func(t *testing.T) {
		d := createWindow(t, store, testKey(8), testBaseTime, testBaseTime.Add(time.Hour))
		first, err := store.Revoke(d.ID, "first")
		require.NoError(t, err)
		second, err := store.Revoke(d.ID, "second")
		require.NoError(t, err)
		assert.Equal(t, first.Version, second.Version)
		assert.Equal(t, "first", second.RevokeReason)
	})

	t.Run("renew missing and revoke missing", func(t *testing.T) {
		_, err := store.Renew(uuid.Must(uuid.NewV4()), testBaseTime.Add(time.Hour))
		assert.True(t, errors.Is(err, delegation.ErrNotFound))
		_, err = store.Revoke(uuid.Must(uuid.NewV4()), "")
		assert.True(t, errors.Is(err, delegation.ErrNotFound))
	})
}

// TestRenewInvalidWindow guards renewal validation.
func TestRenewInvalidWindow(t *testing.T) {
	store := delegation.NewStore(delegation.NewManualClock(testBaseTime))
	d := createWindow(t, store, testKey(9), testBaseTime, testBaseTime.Add(time.Hour))

	_, err := store.Renew(d.ID, testBaseTime.Add(-time.Minute))
	require.Error(t, err)
	assert.True(t, errors.Is(err, delegation.ErrInvalidWindow))

	_, err = store.RenewTTL(d.ID, 0)
	require.Error(t, err)
	assert.True(t, errors.Is(err, delegation.ErrInvalidWindow))

	// Record unchanged after failed renewal.
	got, err := store.Get(d.ID)
	require.NoError(t, err)
	assert.Equal(t, testBaseTime.Add(time.Hour), got.ExpiresAt)
	assert.Equal(t, int64(1), got.Version)
}

// TestLogicalClockOnly proves expiry follows the injected logical clock, not
// the real wall clock.
func TestLogicalClockOnly(t *testing.T) {
	logical := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := delegation.NewManualClock(logical)
	store := delegation.NewStore(clock)

	d := createWindow(t, store, testKey(10), logical, logical.Add(24*time.Hour))

	// The real wall clock is 2026, but the logical clock says 2000-01-01 noon:
	// the delegation is mid-window and must not be swept.
	clock.Set(logical.Add(12 * time.Hour))
	assert.Equal(t, 0, store.Sweep().CountExpired())
	assert.True(t, d.GrantsAt(clock.Now()))

	// Advancing the logical clock to the expiry instant triggers expiry.
	clock.Set(logical.Add(24 * time.Hour))
	res := store.Sweep()
	assert.Equal(t, 1, res.CountExpired())
	assert.Equal(t, logical.Add(24*time.Hour), res.Now)
}

// TestCompositeIndex verifies the mandated
// (delegation, effective_at, expires_at, status) index is structurally present
// and usable for exact lookups.
func TestCompositeIndex(t *testing.T) {
	clock := delegation.NewManualClock(testBaseTime)
	store := delegation.NewStore(clock)
	d := createWindow(t, store, testKey(11), testBaseTime, testBaseTime.Add(time.Hour))

	key := delegation.NewWindowIndexKey(d)
	assert.Equal(t, d.Key.Canonical(), key.Delegation)
	assert.Equal(t, d.EffectiveAt.UnixNano(), key.EffectiveNano)
	assert.Equal(t, d.ExpiresAt.UnixNano(), key.ExpiresNano)
	assert.Equal(t, delegation.StatusActive, key.Status)

	looked, ok := store.Index().Lookup(key)
	require.True(t, ok)
	assert.Equal(t, d.ID, looked.ID)

	byRel, ok := store.Index().GetByRelation(d.Key)
	require.True(t, ok)
	assert.Equal(t, d.ID, byRel.ID)

	// After a sweep the composite key moves to the expired status.
	clock.Set(d.ExpiresAt)
	require.Equal(t, 1, store.Sweep().CountExpired())

	_, ok = store.Index().Lookup(key)
	assert.False(t, ok, "old active composite key must be removed")
	newKey := delegation.WindowIndexKey{
		Delegation:    d.Key.Canonical(),
		EffectiveNano: d.EffectiveAt.UnixNano(),
		ExpiresNano:   d.ExpiresAt.UnixNano(),
		Status:        delegation.StatusExpired,
	}
	looked, ok = store.Index().Lookup(newKey)
	require.True(t, ok)
	assert.Equal(t, d.ID, looked.ID)
}

// TestCreateDuplicateRelationRejected ensures one mutable window aggregate per
// relational identity (compatible with tuple uniqueness).
func TestCreateDuplicateRelationRejected(t *testing.T) {
	store := delegation.NewStore(delegation.NewManualClock(testBaseTime))
	key := testKey(12)
	createWindow(t, store, key, testBaseTime, testBaseTime.Add(time.Hour))

	_, err := store.Create(delegation.CreateInput{
		Key:         key,
		EffectiveAt: testBaseTime,
		ExpiresAt:   testBaseTime.Add(2 * time.Hour),
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, delegation.ErrAlreadyExists))
}

// TestListFilters exercises status and granting filters.
func TestListFilters(t *testing.T) {
	clock := delegation.NewManualClock(testBaseTime)
	store := delegation.NewStore(clock)

	active := createWindow(t, store, testKey(20), testBaseTime, testBaseTime.Add(2*time.Hour))
	expiring := createWindow(t, store, testKey(21), testBaseTime, testBaseTime.Add(30*time.Minute))
	revoked := createWindow(t, store, testKey(22), testBaseTime, testBaseTime.Add(2*time.Hour))

	clock.Set(testBaseTime.Add(time.Hour))
	require.Equal(t, 1, store.Sweep().CountExpired()) // expiring
	_, err := store.Revoke(revoked.ID, "nope")
	require.NoError(t, err)

	assert.Len(t, store.List(delegation.ListFilter{Status: delegation.StatusActive}), 1)
	assert.Len(t, store.List(delegation.ListFilter{Status: delegation.StatusExpired}), 1)
	assert.Len(t, store.List(delegation.ListFilter{Status: delegation.StatusRevoked}), 1)

	granting := store.List(delegation.ListFilter{GrantingAt: clock.Now()})
	require.Len(t, granting, 1)
	assert.Equal(t, active.ID, granting[0].ID)

	key := expiring.Key
	byKey := store.List(delegation.ListFilter{Key: &key})
	require.Len(t, byKey, 1)
	assert.Equal(t, delegation.StatusExpired, byKey[0].Status)
}

// TestRenewConcurrentWithSweep is the concurrency boundary: renewals and
// expiry sweeps run simultaneously against the same records. It is designed
// to be run under `go test -race` as well as normally.
func TestRenewConcurrentWithSweep(t *testing.T) {
	const n = 32
	const rounds = 64

	// Logical clock pinned exactly at the original expiry instant so the first
	// sweeps see the equality boundary.
	clock := delegation.NewManualClock(testBaseTime)
	store := delegation.NewStore(clock)
	ids := make([]uuid.UUID, n)
	for i := 0; i < n; i++ {
		d := createWindow(t, store, testKey(100+i), testBaseTime.Add(-time.Hour), testBaseTime)
		ids[i] = d.ID
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	var renewErrs []error
	renewTo := testBaseTime.Add(time.Hour)

	// Renewers race the sweepers.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for round := 0; round < rounds; round++ {
				for _, id := range ids {
					if _, err := store.Renew(id, renewTo); err != nil {
						mu.Lock()
						renewErrs = append(renewErrs, err)
						mu.Unlock()
					}
				}
			}
		}()
	}
	for s := 0; s < 4; s++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for round := 0; round < rounds*2; round++ {
				_ = store.Sweep()
			}
		}()
	}
	wg.Wait()

	require.Empty(t, renewErrs, "renewal must never fail for non-revoked records")

	// Every record was renewed to the far-future window; the final sweep at the
	// pinned logical time must not expire any of them, and all must converge to
	// active with the renewed expiry (linearizable convergence).
	final := store.Sweep()
	assert.Equal(t, 0, final.CountExpired())
	for _, id := range ids {
		got, err := store.Get(id)
		require.NoError(t, err)
		assert.Equal(t, delegation.StatusActive, got.Status, "id=%s", id)
		assert.Equal(t, renewTo, got.ExpiresAt, "id=%s", id)
		assert.True(t, got.GrantsAt(clock.Now()), "id=%s", id)
	}
}

// TestRenewTTLsemantics checks TTL renewal extends a valid window from its
// current expiry and an expired window from the logical now.
func TestRenewTTLsemantics(t *testing.T) {
	clock := delegation.NewManualClock(testBaseTime)
	store := delegation.NewStore(clock)

	d := createWindow(t, store, testKey(200), testBaseTime, testBaseTime.Add(time.Hour))
	renewed, err := store.RenewTTL(d.ID, 30*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, testBaseTime.Add(90*time.Minute), renewed.ExpiresAt)

	clock.Advance(2 * time.Hour) // now past the extended expiry
	require.Equal(t, 1, store.Sweep().CountExpired())
	revived, err := store.RenewTTL(d.ID, time.Hour)
	require.NoError(t, err)
	assert.Equal(t, clock.Now().Add(time.Hour), revived.ExpiresAt)
	assert.Equal(t, delegation.StatusActive, revived.Status)
}

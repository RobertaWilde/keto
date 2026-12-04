package sql_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ory/keto/internal/delegation"
	"github.com/ory/keto/internal/driver"
	"github.com/ory/keto/internal/persistence/sql"
	"github.com/ory/keto/internal/x/dbx"
)

var sqlDelegationBaseTime = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func newSQLDelegationFixture(t *testing.T) (*sql.DelegationStore, *sql.Persister, *delegation.ManualClock) {
	t.Helper()
	dsn := dbx.GetSqlite(t)
	reg := driver.NewTestRegistry(t, dsn) // applies all migrations, including keto_delegations
	persister, ok := reg.Persister().(*sql.Persister)
	require.True(t, ok, "expected *sql.Persister, got %T", reg.Persister())
	clock := delegation.NewManualClock(sqlDelegationBaseTime)
	store := sql.NewDelegationStoreWithClock(persister, clock)
	return store, persister, clock
}

func sqlDelegationKey(i int) delegation.Key {
	return delegation.Key{
		Namespace: "files",
		Object:    fmt.Sprintf("00000000-0000-0000-0000-%012d", i),
		Relation:  "view",
		Delegator: fmt.Sprintf("11111111-1111-1111-1111-%012d", i%97),
		Delegatee: fmt.Sprintf("22222222-2222-2222-2222-%012d", i),
	}
}

func newSQLDelegation(t *testing.T, store *sql.DelegationStore, key delegation.Key, effective, expires time.Time) *delegation.Delegation {
	t.Helper()
	d := &delegation.Delegation{
		ID:          uuid.Must(uuid.NewV4()),
		Key:         key,
		EffectiveAt: effective.UTC(),
		ExpiresAt:   expires.UTC(),
		Status:      delegation.StatusActive,
		Version:     1,
		CreatedAt:   sqlDelegationBaseTime,
		UpdatedAt:   sqlDelegationBaseTime,
	}
	require.NoError(t, store.Create(context.Background(), d))
	return d
}

// TestDelegationMigrationCompositeIndex asserts the mandated
// (delegation, effective_at, expires_at, status) index exists with exactly
// that column order after migrations.
func TestDelegationMigrationCompositeIndex(t *testing.T) {
	ctx := context.Background()
	_, persister, _ := newSQLDelegationFixture(t)

	type pragmaIndexInfo struct {
		Seqno int    `db:"seqno"`
		Cid   int    `db:"cid"`
		Name  string `db:"name"`
	}
	var info []pragmaIndexInfo
	require.NoError(t, persister.Connection(ctx).
		RawQuery("PRAGMA index_info(keto_delegations_window_idx)").
		All(&info))
	require.Len(t, info, 4)
	assert.Equal(t, []string{"delegation_key", "effective_at", "expires_at", "status"},
		[]string{info[0].Name, info[1].Name, info[2].Name, info[3].Name})

	type masterRow struct {
		Name string `db:"name"`
		SQL  string `db:"index_sql"`
	}
	var rows []masterRow
	require.NoError(t, persister.Connection(ctx).RawQuery(
		`SELECT name AS name, sql AS index_sql FROM sqlite_master
		 WHERE type = 'index' AND name IN ('keto_delegations_window_idx','keto_delegations_expiry_idx','keto_delegations_network_key_uidx')`,
	).All(&rows))
	names := map[string]string{}
	for _, r := range rows {
		names[r.Name] = strings.Join(strings.Fields(r.SQL), " ")
	}
	assert.Contains(t, names, "keto_delegations_window_idx")
	assert.Contains(t, names["keto_delegations_window_idx"],
		"ON keto_delegations (delegation_key, effective_at, expires_at, status)")
	assert.Contains(t, names, "keto_delegations_expiry_idx")
	assert.Contains(t, names, "keto_delegations_network_key_uidx")
}

// TestDelegationSQLBoundaryExpiryEquality covers the inclusive expiry boundary
// and the renewal/revocation state machine against the real SQL store.
func TestDelegationSQLBoundaryExpiryEquality(t *testing.T) {
	ctx := context.Background()
	store, _, clock := newSQLDelegationFixture(t)

	expires := sqlDelegationBaseTime.Add(2 * time.Hour)
	d := newSQLDelegation(t, store, sqlDelegationKey(1), sqlDelegationBaseTime, expires)

	// Before the boundary nothing is due.
	clock.Set(expires.Add(-time.Second))
	n, err := store.SweepDue(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)

	// Exactly at the expiry instant the inclusive predicate expires the row.
	clock.Set(expires)
	n, err = store.SweepDue(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	got, err := store.Get(ctx, d.ID)
	require.NoError(t, err)
	assert.Equal(t, delegation.StatusExpired, got.Status)
	assert.Equal(t, int64(2), got.Version)

	// Sweep is idempotent.
	n, err = store.SweepDue(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)

	// Renewal after expiry revives the row with a future window.
	newExpiry := clock.Now().Add(3 * time.Hour)
	renewed, err := store.Renew(ctx, d.ID, newExpiry)
	require.NoError(t, err)
	assert.Equal(t, delegation.StatusActive, renewed.Status)
	assert.Equal(t, newExpiry, renewed.ExpiresAt)

	// Revocation is terminal: renew must fail with ErrRevoked.
	revoked, err := store.Revoke(ctx, d.ID, "sql cleanup")
	require.NoError(t, err)
	assert.Equal(t, delegation.StatusRevoked, revoked.Status)
	_, err = store.Renew(ctx, d.ID, sqlDelegationBaseTime.Add(48*time.Hour))
	require.Error(t, err)
	assert.True(t, errors.Is(err, delegation.ErrRevoked))

	// Revoking again is idempotent.
	again, err := store.Revoke(ctx, d.ID, "sql cleanup")
	require.NoError(t, err)
	assert.Equal(t, delegation.StatusRevoked, again.Status)
}

// TestDelegationSQLNegativeWindowAndDuplicate covers validation and the unique
// relational index at the persistence layer.
func TestDelegationSQLNegativeWindowAndDuplicate(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newSQLDelegationFixture(t)

	err := store.Create(ctx, &delegation.Delegation{
		ID:          uuid.Must(uuid.NewV4()),
		Key:         sqlDelegationKey(2),
		EffectiveAt: sqlDelegationBaseTime,
		ExpiresAt:   sqlDelegationBaseTime.Add(-time.Hour),
		Status:      delegation.StatusActive,
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, delegation.ErrInvalidWindow))

	key := sqlDelegationKey(3)
	newSQLDelegation(t, store, key, sqlDelegationBaseTime, sqlDelegationBaseTime.Add(time.Hour))

	// Same network + delegation_key violates the unique index.
	err = store.Create(ctx, &delegation.Delegation{
		ID:          uuid.Must(uuid.NewV4()),
		Key:         key,
		EffectiveAt: sqlDelegationBaseTime,
		ExpiresAt:   sqlDelegationBaseTime.Add(2 * time.Hour),
		Status:      delegation.StatusActive,
	})
	require.Error(t, err)

	byKey, err := store.GetByKey(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, key.Canonical(), byKey.Key.Canonical())

	all, err := store.List(ctx, "")
	require.NoError(t, err)
	assert.Len(t, all, 1)

	active, err := store.List(ctx, delegation.StatusActive)
	require.NoError(t, err)
	assert.Len(t, active, 1)
}

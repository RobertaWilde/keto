package sql

import (
	"context"
	"database/sql"
	"time"

	"github.com/gofrs/uuid"
	"github.com/pkg/errors"

	"github.com/ory/x/sqlcon"

	"github.com/ory/keto/internal/delegation"
)

// DelegationRow is the persistence row for the keto_delegations table. The
// table carries the mandated (delegation_key, effective_at, expires_at, status)
// composite index created by the delegation migrations.
type DelegationRow struct {
	ID            uuid.UUID    `db:"id"`
	NetworkID     uuid.UUID    `db:"nid"`
	DelegationKey string       `db:"delegation_key"`
	Namespace     string       `db:"namespace"`
	Object        string       `db:"object"`
	Relation      string       `db:"relation"`
	Delegator     string       `db:"delegator"`
	Delegatee     string       `db:"delegatee"`
	EffectiveAt   time.Time    `db:"effective_at"`
	ExpiresAt     time.Time    `db:"expires_at"`
	Status        string       `db:"status"`
	Version       int64        `db:"version"`
	CreatedAt     time.Time    `db:"created_at"`
	UpdatedAt     time.Time    `db:"updated_at"`
	RevokedAt     sql.NullTime `db:"revoked_at"`
	RevokeReason  string       `db:"revoke_reason"`
}

// TableName implements pop model naming.
func (DelegationRow) TableName() string { return "keto_delegations" }

type delegationRows []DelegationRow

// DelegationStore is the SQL-backed delegation repository. It mirrors the
// semantics of the in-memory delegation.Store and uses the injected logical
// clock for every expiry decision.
type DelegationStore struct {
	p     *Persister
	clock delegation.Clock
}

// NewDelegationStore creates a SQL DelegationStore using the wall-clock clock.
func NewDelegationStore(p *Persister) *DelegationStore {
	return NewDelegationStoreWithClock(p, delegation.SystemClock{})
}

// NewDelegationStoreWithClock creates a SQL DelegationStore with an explicit
// logical clock (typically delegation.NewManualClock in tests).
func NewDelegationStoreWithClock(p *Persister, clock delegation.Clock) *DelegationStore {
	if clock == nil {
		clock = delegation.SystemClock{}
	}
	return &DelegationStore{p: p, clock: clock}
}

func delegationRowFromDomain(d *delegation.Delegation) DelegationRow {
	row := DelegationRow{
		ID:            d.ID,
		DelegationKey: d.Key.Canonical(),
		Namespace:     d.Key.Namespace,
		Object:        d.Key.Object,
		Relation:      d.Key.Relation,
		Delegator:     d.Key.Delegator,
		Delegatee:     d.Key.Delegatee,
		EffectiveAt:   d.EffectiveAt.UTC(),
		ExpiresAt:     d.ExpiresAt.UTC(),
		Status:        string(d.Status),
		Version:       d.Version,
		CreatedAt:     d.CreatedAt.UTC(),
		UpdatedAt:     d.UpdatedAt.UTC(),
		RevokeReason:  d.RevokeReason,
	}
	if d.RevokedAt != nil {
		row.RevokedAt = sql.NullTime{Time: d.RevokedAt.UTC(), Valid: true}
	}
	return row
}

func delegationRowToDomain(row *DelegationRow) *delegation.Delegation {
	d := &delegation.Delegation{
		ID: row.ID,
		Key: delegation.Key{
			Namespace: row.Namespace,
			Object:    row.Object,
			Relation:  row.Relation,
			Delegator: row.Delegator,
			Delegatee: row.Delegatee,
		},
		EffectiveAt:  row.EffectiveAt.UTC(),
		ExpiresAt:    row.ExpiresAt.UTC(),
		Status:       delegation.Status(row.Status),
		Version:      row.Version,
		CreatedAt:    row.CreatedAt.UTC(),
		UpdatedAt:    row.UpdatedAt.UTC(),
		RevokeReason: row.RevokeReason,
	}
	if row.RevokedAt.Valid {
		revokedAt := row.RevokedAt.Time.UTC()
		d.RevokedAt = &revokedAt
	}
	return d
}

const delegationInsertColumns = `(id, nid, delegation_key, namespace, object, relation, delegator, delegatee,
	effective_at, expires_at, status, version, created_at, updated_at, revoked_at, revoke_reason)`

// Create persists a new delegation. Validation follows the domain rules.
func (s *DelegationStore) Create(ctx context.Context, d *delegation.Delegation) error {
	if err := d.Validate(); err != nil {
		return err
	}
	row := delegationRowFromDomain(d)
	row.NetworkID = s.p.NetworkID(ctx)
	query := `INSERT INTO keto_delegations ` + delegationInsertColumns + ` VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	args := []any{
		row.ID, row.NetworkID, row.DelegationKey, row.Namespace, row.Object, row.Relation,
		row.Delegator, row.Delegatee, row.EffectiveAt, row.ExpiresAt, row.Status, row.Version,
		row.CreatedAt, row.UpdatedAt, row.RevokedAt, row.RevokeReason,
	}
	if err := s.p.Connection(ctx).RawQuery(query, args...).Exec(); err != nil {
		return sqlcon.HandleError(err)
	}
	return nil
}

// Get loads a delegation by primary key within the current network.
func (s *DelegationStore) Get(ctx context.Context, id uuid.UUID) (*delegation.Delegation, error) {
	var row DelegationRow
	err := s.p.Connection(ctx).
		Where("nid = ? AND id = ?", s.p.NetworkID(ctx), id).
		First(&row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, delegation.ErrNotFound
		}
		return nil, sqlcon.HandleError(err)
	}
	return delegationRowToDomain(&row), nil
}

// GetByKey loads a delegation by its relational identity within the network.
func (s *DelegationStore) GetByKey(ctx context.Context, key delegation.Key) (*delegation.Delegation, error) {
	var row DelegationRow
	err := s.p.Connection(ctx).
		Where("nid = ? AND delegation_key = ?", s.p.NetworkID(ctx), key.Canonical()).
		First(&row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, delegation.ErrNotFound
		}
		return nil, sqlcon.HandleError(err)
	}
	return delegationRowToDomain(&row), nil
}

// List returns delegations optionally filtered by stored status, ordered by the
// window columns for stable output.
func (s *DelegationStore) List(ctx context.Context, status delegation.Status) ([]*delegation.Delegation, error) {
	q := s.p.Connection(ctx).Where("nid = ?", s.p.NetworkID(ctx))
	if status != "" {
		q = q.Where("status = ?", string(status))
	}
	var rows delegationRows
	if err := q.Order("effective_at ASC, expires_at ASC, id ASC").All(&rows); err != nil {
		return nil, sqlcon.HandleError(err)
	}
	out := make([]*delegation.Delegation, len(rows))
	for i := range rows {
		out[i] = delegationRowToDomain(&rows[i])
	}
	return out, nil
}

// Renew extends the window of a non-revoked delegation using an optimistic
// version compare-and-set. A revoked delegation is rejected with
// delegation.ErrRevoked; a stale version returns delegation.ErrConcurrentUpdate.
func (s *DelegationStore) Renew(ctx context.Context, id uuid.UUID, newExpiresAt time.Time) (*delegation.Delegation, error) {
	current, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.Status == delegation.StatusRevoked {
		return nil, &delegation.RevokedError{ID: id}
	}
	newExpiresAt = newExpiresAt.UTC()
	if !newExpiresAt.After(current.EffectiveAt) {
		return nil, &delegation.InvalidWindowError{
			EffectiveAt: current.EffectiveAt,
			ExpiresAt:   newExpiresAt,
			Reason:      "renewed expires_at must be strictly after effective_at",
		}
	}
	now := s.clock.Now().UTC()
	newStatus := delegation.StatusActive
	if !now.Before(newExpiresAt) {
		newStatus = delegation.StatusExpired
	}
	affected, err := s.p.Connection(ctx).RawQuery(
		`UPDATE keto_delegations
		 SET expires_at = ?, status = ?, version = version + 1, updated_at = ?
		 WHERE nid = ? AND id = ? AND version = ? AND status <> 'revoked'`,
		newExpiresAt, string(newStatus), now, s.p.NetworkID(ctx), id, current.Version,
	).ExecWithCount()
	if err != nil {
		return nil, sqlcon.HandleError(err)
	}
	if affected == 0 {
		latest, getErr := s.Get(ctx, id)
		if getErr == nil && latest.Status == delegation.StatusRevoked {
			return nil, &delegation.RevokedError{ID: id}
		}
		return nil, delegation.ErrConcurrentUpdate
	}
	return s.Get(ctx, id)
}

// Revoke terminalizes a delegation. Revoking an already revoked delegation is
// idempotent and returns the current record.
func (s *DelegationStore) Revoke(ctx context.Context, id uuid.UUID, reason string) (*delegation.Delegation, error) {
	current, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.Status == delegation.StatusRevoked {
		return current, nil
	}
	now := s.clock.Now().UTC()
	affected, err := s.p.Connection(ctx).RawQuery(
		`UPDATE keto_delegations
		 SET status = 'revoked', revoked_at = ?, revoke_reason = ?, version = version + 1, updated_at = ?
		 WHERE nid = ? AND id = ? AND status <> 'revoked'`,
		now, reason, now, s.p.NetworkID(ctx), id,
	).ExecWithCount()
	if err != nil {
		return nil, sqlcon.HandleError(err)
	}
	if affected == 0 {
		return nil, delegation.ErrConcurrentUpdate
	}
	return s.Get(ctx, id)
}

// SweepDue bulk-expires active delegations whose expiry boundary is reached at
// the logical clock instant now (inclusive: expires_at <= now, so equality
// expires). Revoked records are excluded by the status predicate. It returns
// the number of rows transitioned.
func (s *DelegationStore) SweepDue(ctx context.Context) (int64, error) {
	now := s.clock.Now().UTC()
	affected, err := s.p.Connection(ctx).RawQuery(
		`UPDATE keto_delegations
		 SET status = 'expired', version = version + 1, updated_at = ?
		 WHERE nid = ? AND status = 'active' AND expires_at <= ?`,
		now, s.p.NetworkID(ctx), now,
	).ExecWithCount()
	if err != nil {
		return 0, sqlcon.HandleError(err)
	}
	return int64(affected), nil
}

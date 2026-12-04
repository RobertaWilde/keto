package delegation

import (
	"sort"
	"sync"
	"time"

	"github.com/gofrs/uuid"
)

// CreateInput is the input for Store.Create.
type CreateInput struct {
	// ID optionally pins the primary key; a random UUID is generated when Nil.
	ID uuid.UUID
	// Key is the relational identity of the delegation.
	Key Key
	// EffectiveAt is the inclusive window start. Zero defaults to Clock.Now.
	EffectiveAt time.Time
	// ExpiresAt is the exclusive window end and must be strictly after
	// EffectiveAt.
	ExpiresAt time.Time
}

// SweepResult summarizes an expiry sweep.
type SweepResult struct {
	// Scanned is the number of delegation records examined.
	Scanned int
	// Expired is the list of records transitioned from active to expired.
	// The pointers alias the store's live records: they are valid for reading
	// immediately after Sweep returns and must not be mutated by callers.
	// Use Store.Get for an independent snapshot when the result outlives the
	// sweep call or concurrent updates are possible.
	Expired []*Delegation
	// Now is the logical clock instant used for the decision.
	Now time.Time
}

// CountExpired returns the number of newly expired delegations.
func (r *SweepResult) CountExpired() int { return len(r.Expired) }

// ListFilter narrows Store.List results.
type ListFilter struct {
	// Status, when non-empty, keeps only records with the stored status.
	Status Status
	// Key, when non-zero, keeps only the record with that relational identity.
	Key *Key
	// GrantingAt, when non-zero, keeps only records whose GrantsAt predicate
	// holds at that logical instant.
	GrantingAt time.Time
}

// Store is the in-process delegation aggregate store.
//
// All state transitions are serialized by a single mutex, so a renewal racing
// an expiry sweep is linearizable: either the sweep commits the expiry first
// and the renewal revives the record, or the renewal extends the window first
// and the sweep no longer sees the record as due. The expiry decision itself
// uses only the injected Clock.
type Store struct {
	clock Clock
	mu    sync.RWMutex
	index *WindowIndex
}

// NewStore creates a Store backed by the given logical clock. clock must not
// be nil; use NewSystemStore for the wall clock.
func NewStore(clock Clock) *Store {
	if clock == nil {
		clock = SystemClock{}
	}
	return &Store{clock: clock, index: NewWindowIndex()}
}

// NewSystemStore creates a Store using the wall-clock SystemClock.
func NewSystemStore() *Store { return NewStore(SystemClock{}) }

// Clock returns the store's logical clock (useful for callers that need to
// evaluate predicates at the same logical instant).
func (s *Store) Clock() Clock { return s.clock }

// Index exposes the structural window index (primarily for inspection and
// tests). The returned index must not be mutated outside Store methods.
func (s *Store) Index() *WindowIndex { return s.index }

// Create validates and registers a new active delegation.
func (s *Store) Create(in CreateInput) (*Delegation, error) {
	if !in.Key.Valid() {
		return nil, ErrInvalidIdentity
	}
	effectiveAt := in.EffectiveAt
	if effectiveAt.IsZero() {
		effectiveAt = s.clock.Now()
	}
	effectiveAt = effectiveAt.UTC()
	expiresAt := in.ExpiresAt.UTC()
	if !expiresAt.After(effectiveAt) {
		return nil, &InvalidWindowError{
			EffectiveAt: effectiveAt,
			ExpiresAt:   expiresAt,
			Reason:      "negative or zero window: expires_at must be strictly after effective_at",
		}
	}
	id := in.ID
	if id == uuid.Nil {
		var err error
		id, err = uuid.NewV4()
		if err != nil {
			return nil, err
		}
	}
	now := s.clock.Now()
	d := &Delegation{
		ID:          id,
		Key:         in.Key,
		EffectiveAt: effectiveAt,
		ExpiresAt:   expiresAt,
		Status:      StatusActive,
		Version:     1,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.index.Get(id); ok {
		return nil, ErrAlreadyExists
	}
	if _, ok := s.index.GetByRelation(in.Key); ok {
		return nil, ErrAlreadyExists
	}
	if err := s.index.Register(d); err != nil {
		return nil, err
	}
	return cloneDelegation(d), nil
}

// Get returns a copy of the delegation with the given id.
func (s *Store) Get(id uuid.UUID) (*Delegation, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.index.Get(id)
	if !ok {
		return nil, ErrNotFound
	}
	return cloneDelegation(d), nil
}

// GetByKey returns a copy of the delegation for the relational identity.
func (s *Store) GetByKey(key Key) (*Delegation, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.index.GetByRelation(key)
	if !ok {
		return nil, ErrNotFound
	}
	return cloneDelegation(d), nil
}

// List returns copies of delegations matching filter. The result is sorted by
// (EffectiveAt, ExpiresAt, ID) for stable output.
func (s *Store) List(filter ListFilter) []*Delegation {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cohort := s.index.Cohort()
	out := make([]*Delegation, 0, len(cohort))
	for _, d := range cohort {
		if filter.Status != "" && d.Status != filter.Status {
			continue
		}
		if filter.Key != nil && d.Key.Canonical() != filter.Key.Canonical() {
			continue
		}
		if !filter.GrantingAt.IsZero() && !d.GrantsAt(filter.GrantingAt) {
			continue
		}
		out = append(out, cloneDelegation(d))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].EffectiveAt.Equal(out[j].EffectiveAt) {
			return out[i].EffectiveAt.Before(out[j].EffectiveAt)
		}
		if !out[i].ExpiresAt.Equal(out[j].ExpiresAt) {
			return out[i].ExpiresAt.Before(out[j].ExpiresAt)
		}
		return out[i].ID.String() < out[j].ID.String()
	})
	return out
}

// Revoke permanently terminates a delegation. Revoking an already revoked
// delegation is idempotent and returns the current record. A revoked
// delegation can never be renewed.
func (s *Store) Revoke(id uuid.UUID, reason string) (*Delegation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.index.Get(id)
	if !ok {
		return nil, ErrNotFound
	}
	if d.Status == StatusRevoked {
		return cloneDelegation(d), nil
	}
	now := s.clock.Now()
	s.index.RemoveEntry(d)
	d.Status = StatusRevoked
	revokedAt := now
	d.RevokedAt = &revokedAt
	d.RevokeReason = reason
	d.Version++
	d.UpdatedAt = now
	s.index.AddEntry(d)
	return cloneDelegation(d), nil
}

// Renew extends the window of a delegation to the absolute newExpiresAt.
//
// Renewal is allowed for active and expired delegations (an expired
// delegation is revived when the new window covers the logical now). It is
// rejected with ErrRevoked for revoked delegations. The new expiry must remain
// strictly after the original EffectiveAt (negative/zero windows are invalid).
func (s *Store) Renew(id uuid.UUID, newExpiresAt time.Time) (*Delegation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.index.Get(id)
	if !ok {
		return nil, ErrNotFound
	}
	if d.Status == StatusRevoked {
		return nil, &RevokedError{ID: id}
	}
	newExpiresAt = newExpiresAt.UTC()
	if !newExpiresAt.After(d.EffectiveAt) {
		return nil, &InvalidWindowError{
			EffectiveAt: d.EffectiveAt,
			ExpiresAt:   newExpiresAt,
			Reason:      "renewed expires_at must be strictly after effective_at",
		}
	}
	now := s.clock.Now()
	s.index.RemoveEntry(d)
	d.ExpiresAt = newExpiresAt
	d.Version++
	d.UpdatedAt = now
	// Reconcile the stored lifecycle status with the logical clock so a
	// renewal after expiry revives the record and a renewal that still ends in
	// the past leaves it expired.
	if now.Before(d.ExpiresAt) {
		d.Status = StatusActive
	} else {
		d.Status = StatusExpired
	}
	s.index.AddEntry(d)
	return cloneDelegation(d), nil
}

// RenewTTL renews the delegation for ttl starting from the later of the
// logical now and the current ExpiresAt, so renewing a still-valid window
// extends its remaining lifetime while renewing an expired delegation starts
// a fresh window from now. ttl must be positive.
func (s *Store) RenewTTL(id uuid.UUID, ttl time.Duration) (*Delegation, error) {
	if ttl <= 0 {
		return nil, &InvalidWindowError{Reason: "ttl must be positive", ExpiresAt: ttl}
	}
	s.mu.RLock()
	d, ok := s.index.Get(id)
	if !ok {
		s.mu.RUnlock()
		return nil, ErrNotFound
	}
	base := s.clock.Now()
	if d.ExpiresAt.After(base) {
		base = d.ExpiresAt
	}
	s.mu.RUnlock()
	return s.Renew(id, base.Add(ttl))
}

// Sweep runs the expiry scan against the logical clock. Every active record
// with ExpiresAt <= now (equality included) is transitioned to StatusExpired.
// Revoked records are never touched. The scan is a single linear pass over the
// contiguous index cohort and performs no wall-clock reads. The composite
// (delegation, effective_at, expires_at, status) index is reconciled either
// per changed record (few expirations) or by one bulk rebuild (mass expiry),
// keeping the 500k-record scan well inside its latency budget.
func (s *Store) Sweep() *SweepResult {
	now := s.clock.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	result := &SweepResult{Now: now}
	result.Scanned = s.index.Len()
	cohort := s.index.Cohort()
	for _, d := range cohort {
		if d.Status != StatusActive || !d.ExpiredAt(now) {
			continue
		}
		d.Status = StatusExpired
		d.Version++
		d.UpdatedAt = now
		result.Expired = append(result.Expired, d)
	}
	if len(result.Expired) == 0 {
		return result
	}
	// Reconcile the four-column composite index. A bulk rebuild is cheaper
	// than 2 map operations per record when a large share of the cohort due.
	if len(result.Expired)*2 >= len(cohort) {
		s.index.RebuildComposite()
	} else {
		for _, d := range result.Expired {
			s.index.RekeyStatus(d, StatusActive)
		}
	}
	return result
}

// cloneDelegation returns a deep-enough copy for safe external use. The only
// pointer field is RevokedAt, which is copied by value.
func cloneDelegation(d *Delegation) *Delegation {
	if d == nil {
		return nil
	}
	cp := *d
	if d.RevokedAt != nil {
		t := *d.RevokedAt
		cp.RevokedAt = &t
	}
	return &cp
}

// RevokedError wraps ErrRevoked with the delegation id.
type RevokedError struct {
	ID uuid.UUID
}

func (e *RevokedError) Error() string {
	return ErrRevoked.Error() + ": id=" + e.ID.String()
}

// Unwrap enables errors.Is(err, ErrRevoked).
func (e *RevokedError) Unwrap() error { return ErrRevoked }

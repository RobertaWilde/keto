package delegation

import (
	"github.com/gofrs/uuid"
)

// WindowIndexKey is the key of the mandatory structural index
//
//	(delegation, effective_at, expires_at, status)
//
// where Delegation is the canonical relational identity (Key.Canonical).
// Time instants are normalized to UTC and stored as Unix nanoseconds so the
// key is a comparable struct with stable equality independent of time.Location.
type WindowIndexKey struct {
	Delegation    string
	EffectiveNano int64
	ExpiresNano   int64
	Status        Status
}

// NewWindowIndexKey builds the composite index key for a delegation record.
func NewWindowIndexKey(d *Delegation) WindowIndexKey {
	return WindowIndexKey{
		Delegation:    d.CanonicalKey(),
		EffectiveNano: d.EffectiveAt.UTC().UnixNano(),
		ExpiresNano:   d.ExpiresAt.UTC().UnixNano(),
		Status:        d.Status,
	}
}

// WindowIndex is the in-process realization of the
// (delegation, effective_at, expires_at, status) index.
//
// It provides:
//   - composite point lookup by the full four-column key,
//   - unique lookup by relational identity (the leading index column),
//   - a contiguous scan cohort used by the expiry sweep. The cohort holds
//     pointers to the same Delegation values mutated under the store lock, so
//     status/window transitions are visible to scans without rebuilding.
//
// The index is not itself concurrency-safe; the Store guards it with a mutex.
type WindowIndex struct {
	// composite is the four-column index: delegation -> effective -> expiry -> status.
	composite map[WindowIndexKey]*Delegation
	// byRelation maps the leading delegation column (canonical Key) to the
	// current record, enforcing one mutable window aggregate per relation.
	byRelation map[string]*Delegation
	// byID is the primary-key index.
	byID map[uuid.UUID]*Delegation
	// cohort is the append-only scan order.
	cohort []*Delegation
}

// NewWindowIndex creates an empty WindowIndex.
func NewWindowIndex() *WindowIndex {
	return &WindowIndex{
		composite:  make(map[WindowIndexKey]*Delegation),
		byRelation: make(map[string]*Delegation),
		byID:       make(map[uuid.UUID]*Delegation),
	}
}

// Register inserts a newly created delegation into every index structure.
// It returns ErrAlreadyExists if the id or relation identity is already
// indexed.
func (idx *WindowIndex) Register(d *Delegation) error {
	if d == nil {
		return ErrInvalidIdentity
	}
	rel := d.CanonicalKey()
	if _, ok := idx.byID[d.ID]; ok {
		return ErrAlreadyExists
	}
	if _, ok := idx.byRelation[rel]; ok {
		return ErrAlreadyExists
	}
	key := NewWindowIndexKey(d)
	if _, ok := idx.composite[key]; ok {
		return ErrAlreadyExists
	}
	idx.byID[d.ID] = d
	idx.byRelation[rel] = d
	idx.composite[key] = d
	idx.cohort = append(idx.cohort, d)
	return nil
}

// RemoveEntry removes the composite entry for the record's CURRENT field
// values. Callers must remove before mutating the indexed columns and
// re-add with AddEntry afterwards. The primary/relation indexes and the scan
// cohort are intentionally left intact because the same aggregate record is
// updated in place.
func (idx *WindowIndex) RemoveEntry(d *Delegation) {
	if d == nil {
		return
	}
	delete(idx.composite, NewWindowIndexKey(d))
}

// AddEntry inserts the composite entry reflecting the record's current fields.
func (idx *WindowIndex) AddEntry(d *Delegation) {
	if d == nil {
		return
	}
	idx.composite[NewWindowIndexKey(d)] = d
}

// Get returns the record with the given primary key.
func (idx *WindowIndex) Get(id uuid.UUID) (*Delegation, bool) {
	d, ok := idx.byID[id]
	return d, ok
}

// GetByRelation returns the record for the canonical relational identity.
func (idx *WindowIndex) GetByRelation(key Key) (*Delegation, bool) {
	d, ok := idx.byRelation[key.Canonical()]
	return d, ok
}

// Lookup performs an exact four-column composite index lookup.
func (idx *WindowIndex) Lookup(key WindowIndexKey) (*Delegation, bool) {
	d, ok := idx.composite[key]
	return d, ok
}

// Cohort returns the contiguous scan cohort. The returned slice must not be
// modified by callers; iteration is safe while the Store lock is held.
func (idx *WindowIndex) Cohort() []*Delegation {
	return idx.cohort
}

// Len returns the number of registered delegations.
func (idx *WindowIndex) Len() int {
	return len(idx.cohort)
}

// RebuildComposite reconstructs the four-column composite index from the scan
// cohort after a bulk status transition. It is used by the expiry sweep when a
// large fraction of records change status at once, which is cheaper than
// deleting and re-inserting every changed key individually. The primary and
// relation indexes keyed by immutable identity are untouched.
func (idx *WindowIndex) RebuildComposite() {
	composite := make(map[WindowIndexKey]*Delegation, len(idx.cohort))
	for _, d := range idx.cohort {
		composite[NewWindowIndexKey(d)] = d
	}
	idx.composite = composite
}

// RekeyStatus moves a single record's composite entry from oldStatus to its
// current status. The window columns are unchanged by status transitions.
func (idx *WindowIndex) RekeyStatus(d *Delegation, oldStatus Status) {
	if d == nil {
		return
	}
	oldKey := NewWindowIndexKey(d)
	oldKey.Status = oldStatus
	delete(idx.composite, oldKey)
	idx.AddEntry(d)
}

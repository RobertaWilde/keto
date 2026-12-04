package delegation

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gofrs/uuid"

	"github.com/ory/keto/internal/relationtuple"
)

// TupleManager is the subset of relationtuple.Manager needed to materialize
// delegations as ordinary Keto relation tuples. *sql.Persister implements it.
type TupleManager interface {
	WriteRelationTuples(ctx context.Context, rs ...*relationtuple.RelationTuple) error
	DeleteRelationTuples(ctx context.Context, rs ...*relationtuple.RelationTuple) error
	ExistsRelationTuples(ctx context.Context, query *relationtuple.RelationQuery) (bool, error)
}

// TupleMapper converts between Delegation aggregates and the existing
// relationtuple.RelationTuple model. The delegation's target relation is the
// relation granted to the delegatee; the delegator is retained on the
// Delegation as the grantor/audit identity.
type TupleMapper struct{}

// NewTupleMapper returns the default mapper.
func NewTupleMapper() TupleMapper { return TupleMapper{} }

// ToRelationTuple maps a delegation to the relation tuple that enforces it
// through Keto's unchanged check engine. The Object and the Delegatee must be
// UUIDs (or the Delegatee may be a subject-set string
// "namespace:object#uuid-relation").
func (TupleMapper) ToRelationTuple(d *Delegation) (*relationtuple.RelationTuple, error) {
	if d == nil {
		return nil, ErrInvalidIdentity
	}
	objectID, err := uuid.FromString(d.Key.Object)
	if err != nil {
		return nil, fmt.Errorf("delegation %s: object %q is not a UUID: %w", d.ID, d.Key.Object, err)
	}
	subject, err := parseSubject(d.Key.Delegatee)
	if err != nil {
		return nil, fmt.Errorf("delegation %s: delegatee %q: %w", d.ID, d.Key.Delegatee, err)
	}
	return &relationtuple.RelationTuple{
		Namespace: d.Key.Namespace,
		Object:    objectID,
		Relation:  d.Key.Relation,
		Subject:   subject,
	}, nil
}

// RelationQuery builds the query used to detect whether the backing tuple exists.
func (m TupleMapper) RelationQuery(d *Delegation) (*relationtuple.RelationQuery, error) {
	rt, err := m.ToRelationTuple(d)
	if err != nil {
		return nil, err
	}
	return rt.ToQuery(), nil
}

// FromRelationTuple builds a Delegation Key from a relation tuple. The
// delegator is supplied explicitly because a tuple has only one subject (the
// delegatee); the window and status come from the delegation machinery.
func (TupleMapper) FromRelationTuple(rt *relationtuple.RelationTuple, delegator string, effectiveAt, expiresAt time.Time) *Delegation {
	if rt == nil {
		return nil
	}
	key := Key{
		Namespace: rt.Namespace,
		Object:    rt.Object.String(),
		Relation:  rt.Relation,
		Delegator: delegator,
		Delegatee: rt.Subject.String(),
	}
	return &Delegation{
		Key:         key,
		EffectiveAt: effectiveAt.UTC(),
		ExpiresAt:   expiresAt.UTC(),
		Status:      StatusActive,
	}
}

func parseSubject(raw string) (relationtuple.Subject, error) {
	if raw == "" {
		return nil, ErrInvalidIdentity
	}
	// Subject-set notation: namespace:object#relation (object is a UUID).
	if ns, rest, ok := strings.Cut(raw, ":"); ok {
		objectPart, relation, found := strings.Cut(rest, "#")
		if found && ns != "" && relation != "" {
			objectID, err := uuid.FromString(objectPart)
			if err != nil {
				return nil, fmt.Errorf("subject-set object %q is not a UUID", objectPart)
			}
			return &relationtuple.SubjectSet{
				Namespace: ns,
				Object:    objectID,
				Relation:  relation,
			}, nil
		}
	}
	id, err := uuid.FromString(raw)
	if err != nil {
		return nil, fmt.Errorf("subject %q is neither a UUID nor a subject-set", raw)
	}
	return &relationtuple.SubjectID{ID: id}, nil
}

// Syncer keeps the ordinary Keto relation tuples backing delegations in sync
// with the delegation window state. Because authorization then flows through
// the existing relation-tuple check path, no change to the OPL/check engine
// is required for time-bounded delegations to take effect.
type Syncer struct {
	store  *Store
	tuples TupleManager
	mapper TupleMapper
}

// NewSyncer creates a Syncer for store and tuples.
func NewSyncer(store *Store, tuples TupleManager) *Syncer {
	return &Syncer{store: store, tuples: tuples, mapper: NewTupleMapper()}
}

// Mapper returns the configured tuple mapper.
func (s *Syncer) Mapper() TupleMapper { return s.mapper }

// EnsureTuple materializes or removes the backing tuple for d according to the
// logical clock: an active in-window delegation gets its tuple written
// (if absent); any other state/window removes it (if present).
func (s *Syncer) EnsureTuple(ctx context.Context, d *Delegation) error {
	rt, err := s.mapper.ToRelationTuple(d)
	if err != nil {
		return err
	}
	now := s.store.Clock().Now()
	query, err := s.mapper.RelationQuery(d)
	if err != nil {
		return err
	}
	exists, err := s.tuples.ExistsRelationTuples(ctx, query)
	if err != nil {
		return err
	}
	if d.GrantsAt(now) {
		if exists {
			return nil
		}
		return s.tuples.WriteRelationTuples(ctx, rt)
	}
	if !exists {
		return nil
	}
	return s.tuples.DeleteRelationTuples(ctx, rt)
}

// RemoveTuple deletes the backing tuple for d. Deleting a tuple that does not
// exist is not an error at the persistence layer.
func (s *Syncer) RemoveTuple(ctx context.Context, d *Delegation) error {
	rt, err := s.mapper.ToRelationTuple(d)
	if err != nil {
		return err
	}
	return s.tuples.DeleteRelationTuples(ctx, rt)
}

// HandleSweep removes the backing tuples of every delegation expired by a
// Sweep result.
func (s *Syncer) HandleSweep(ctx context.Context, result *SweepResult) error {
	if result == nil {
		return nil
	}
	for _, d := range result.Expired {
		if err := s.RemoveTuple(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

// Reconcile aligns all delegation backing tuples with their current window
// state and returns the number of tuples written and removed.
func (s *Syncer) Reconcile(ctx context.Context) (written int, removed int, err error) {
	for _, d := range s.store.List(ListFilter{}) {
		rt, mapErr := s.mapper.ToRelationTuple(d)
		if mapErr != nil {
			return written, removed, mapErr
		}
		now := s.store.Clock().Now()
		query, qErr := s.mapper.RelationQuery(d)
		if qErr != nil {
			return written, removed, qErr
		}
		exists, qErr := s.tuples.ExistsRelationTuples(ctx, query)
		if qErr != nil {
			return written, removed, qErr
		}
		granting := d.GrantsAt(now)
		switch {
		case granting && !exists:
			if wErr := s.tuples.WriteRelationTuples(ctx, rt); wErr != nil {
				return written, removed, wErr
			}
			written++
		case !granting && exists:
			if dErr := s.tuples.DeleteRelationTuples(ctx, rt); dErr != nil {
				return written, removed, dErr
			}
			removed++
		}
	}
	return written, removed, nil
}

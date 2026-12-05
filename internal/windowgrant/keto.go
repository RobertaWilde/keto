package windowgrant

import (
	"context"
	"fmt"
	"strings"

	"github.com/gofrs/uuid"

	"github.com/ory/keto/internal/relationtuple"
)

// TupleDeleter is the subset of relationtuple.Manager needed to propagate
// expiry into Keto's backing tuple store. *sql.Persister and the full
// relationtuple.Manager satisfy it.
type TupleDeleter interface {
	DeleteRelationTuples(ctx context.Context, rs ...*relationtuple.RelationTuple) error
}

// TupleSink adapts a Keto tuple deleter to the propagation seam.
type TupleSink struct {
	Deleter TupleDeleter
}

// NewTupleSink wraps a relation tuple manager as a propagation sink.
func NewTupleSink(deleter TupleDeleter) TupleSink {
	return TupleSink{Deleter: deleter}
}

// DeleteEdges maps expired windowed edges back to Keto relation tuples and
// deletes them through the manager. Edges whose identity cannot be mapped
// (e.g. a non-UUID object) are reported as errors rather than silently
// dropped.
func (s TupleSink) DeleteEdges(ctx context.Context, edges []*Edge) (int, error) {
	if s.Deleter == nil || len(edges) == 0 {
		return 0, nil
	}
	tuples := make([]*relationtuple.RelationTuple, 0, len(edges))
	for _, e := range edges {
		rt, err := TupleFromEdge(e)
		if err != nil {
			return len(tuples), fmt.Errorf("windowgrant: cannot map expired edge %s to a relation tuple: %w", e.EdgeID(), err)
		}
		tuples = append(tuples, rt)
	}
	if err := s.Deleter.DeleteRelationTuples(ctx, tuples...); err != nil {
		return 0, fmt.Errorf("windowgrant: delete expired relation tuples: %w", err)
	}
	return len(tuples), nil
}

// SubjectNodeRef projects a Keto subject onto a graph node reference.
func SubjectNodeRef(subject relationtuple.Subject) NodeRef {
	switch s := subject.(type) {
	case *relationtuple.SubjectID:
		if s == nil {
			return ""
		}
		return UserNode(s.ID.String())
	case *relationtuple.SubjectSet:
		if s == nil {
			return ""
		}
		return SubjectSetNode(s.Namespace, s.Object.String(), s.Relation)
	default:
		if subject == nil {
			return ""
		}
		return NodeRef(subject.String())
	}
}

// EdgeFromTuple projects a Keto relation tuple and its effective interval into
// a windowed graph edge.
func EdgeFromTuple(rt *relationtuple.RelationTuple, window Interval) (*Edge, error) {
	if rt == nil {
		return nil, fmt.Errorf("%w: nil relation tuple", ErrInvalidEdge)
	}
	if rt.Subject == nil {
		return nil, fmt.Errorf("%w: tuple %s has no subject", ErrInvalidEdge, rt.String())
	}
	return &Edge{
		Key: EdgeKey{
			Namespace: rt.Namespace,
			Object:    rt.Object.String(),
			Relation:  rt.Relation,
			Subject:   SubjectNodeRef(rt.Subject),
		},
		Window: window,
	}, nil
}

// TupleFromEdge reconstructs the Keto relation tuple represented by an edge.
// The object and any subject-set object must be UUIDs, matching Keto's
// RelationTuple model.
func TupleFromEdge(e *Edge) (*relationtuple.RelationTuple, error) {
	if e == nil {
		return nil, fmt.Errorf("%w: nil edge", ErrInvalidEdge)
	}
	if !e.Key.Valid() {
		return nil, fmt.Errorf("%w: incomplete identity %q", ErrInvalidEdge, e.Key.String())
	}
	objectID, err := uuid.FromString(e.Key.Object)
	if err != nil {
		return nil, fmt.Errorf("object %q is not a UUID: %w", e.Key.Object, err)
	}
	subject, err := ParseNodeRef(e.Key.Subject)
	if err != nil {
		return nil, err
	}
	return &relationtuple.RelationTuple{
		Namespace: e.Key.Namespace,
		Object:    objectID,
		Relation:  e.Key.Relation,
		Subject:   subject,
	}, nil
}

// ParseNodeRef parses a graph node reference back into a Keto Subject. The
// supported forms are "user:<uuid>" (or a bare UUID) and
// "<namespace>:<uuid-object>#<relation>" subject-set notation.
func ParseNodeRef(ref NodeRef) (relationtuple.Subject, error) {
	raw := string(ref)
	if raw == "" {
		return nil, fmt.Errorf("%w: empty subject node", ErrInvalidEdge)
	}
	if strings.HasPrefix(raw, "user:") {
		id, err := uuid.FromString(strings.TrimPrefix(raw, "user:"))
		if err != nil {
			return nil, fmt.Errorf("user id %q is not a UUID: %w", raw, err)
		}
		return &relationtuple.SubjectID{ID: id}, nil
	}
	if ns, rest, ok := strings.Cut(raw, ":"); ok {
		objectPart, relation, found := strings.Cut(rest, "#")
		if found && ns != "" && relation != "" {
			objectID, err := uuid.FromString(objectPart)
			if err != nil {
				return nil, fmt.Errorf("subject-set object %q is not a UUID: %w", objectPart, err)
			}
			return &relationtuple.SubjectSet{
				Namespace: ns,
				Object:    objectID,
				Relation:  relation,
			}, nil
		}
	}
	// Bare UUID: treat as a concrete user subject.
	if id, err := uuid.FromString(raw); err == nil {
		return &relationtuple.SubjectID{ID: id}, nil
	}
	return nil, fmt.Errorf("%w: unparseable subject node %q", ErrInvalidEdge, raw)
}

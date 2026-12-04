package delegation

import (
	"errors"
	"fmt"
)

// Sentinel errors returned by the delegation store. Callers should use
// errors.Is to branch on them.
var (
	// ErrInvalidIdentity is returned when a delegation key misses one of the
	// relation-model identity components.
	ErrInvalidIdentity = errors.New("delegation: invalid delegation identity")
	// ErrInvalidWindow is returned when a time window is non-positive, i.e.
	// ExpiresAt is not strictly after EffectiveAt (this includes negative
	// windows where ExpiresAt precedes EffectiveAt).
	ErrInvalidWindow = errors.New("delegation: invalid time window: expires_at must be strictly after effective_at")
	// ErrNotFound is returned when no delegation exists for the given id/key.
	ErrNotFound = errors.New("delegation: delegation not found")
	// ErrAlreadyExists is returned when a delegation with the same relational
	// identity already exists.
	ErrAlreadyExists = errors.New("delegation: delegation already exists for the relation identity")
	// ErrRevoked is returned when a terminal-revoked delegation is renewed.
	ErrRevoked = errors.New("delegation: delegation has been revoked and cannot be renewed")
	// ErrInvalidStatus is returned when a record carries an unknown status.
	ErrInvalidStatus = errors.New("delegation: invalid delegation status")
	// ErrConcurrentUpdate is returned by optimistic-concurrency guarded SQL
	// transitions when the record version no longer matches.
	ErrConcurrentUpdate = errors.New("delegation: concurrent update detected")
)

// InvalidWindowError carries the offending instants for diagnostics.
type InvalidWindowError struct {
	EffectiveAt any
	ExpiresAt   any
	Reason      string
}

func (e *InvalidWindowError) Error() string {
	return fmt.Sprintf("%s: %s (effective_at=%v expires_at=%v)", ErrInvalidWindow.Error(), e.Reason, e.EffectiveAt, e.ExpiresAt)
}

// Unwrap enables errors.Is(err, ErrInvalidWindow).
func (e *InvalidWindowError) Unwrap() error { return ErrInvalidWindow }

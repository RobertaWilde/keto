package delegation

import (
	"strings"
	"time"

	"github.com/gofrs/uuid"
)

// Status is the lifecycle state of a delegation record.
type Status string

const (
	// StatusActive means the record is managed by the window machinery: it may
	// be pending (before EffectiveAt), granting (inside the window), or due
	// for expiry (at/after ExpiresAt until a sweep flips the stored status).
	StatusActive Status = "active"
	// StatusExpired is the terminal-for-now state produced by an expiry sweep.
	// An expired delegation can be brought back to StatusActive by a renewal
	// that extends the window beyond the logical now.
	StatusExpired Status = "expired"
	// StatusRevoked is the terminal state produced by an explicit revocation.
	// A revoked delegation can never be renewed.
	StatusRevoked Status = "revoked"
)

// Phase is the time-derived phase of a delegation at a given logical instant.
type Phase string

const (
	PhasePending Phase = "pending"
	PhaseActive  Phase = "active"
	PhaseExpired Phase = "expired"
	PhaseRevoked Phase = "revoked"
)

// Key is the relational identity of a delegation. It mirrors the identity
// columns of a Keto relation tuple (namespace/object/relation plus the
// subject) and adds the delegator (the grantor) so the two parties of the
// delegation are explicit.
type Key struct {
	Namespace string `json:"namespace"`
	Object    string `json:"object"`
	Relation  string `json:"relation"`
	// Delegator is the party granting the permission (the relation owner).
	Delegator string `json:"delegator"`
	// Delegatee is the party receiving the temporary permission (the subject).
	Delegatee string `json:"delegatee"`
}

// Valid reports whether every identity component is present.
func (k Key) Valid() bool {
	return k.Namespace != "" && k.Object != "" && k.Relation != "" &&
		k.Delegator != "" && k.Delegatee != ""
}

// Canonical returns the stable, collision-free string form used as the
// leading column of the delegation window index and as the unique relation
// identity.
func (k Key) Canonical() string {
	var b strings.Builder
	b.Grow(len(k.Namespace) + len(k.Object) + len(k.Relation) + len(k.Delegator) + len(k.Delegatee) + 4)
	b.WriteString(k.Namespace)
	b.WriteByte(0x1f)
	b.WriteString(k.Object)
	b.WriteByte(0x1f)
	b.WriteString(k.Relation)
	b.WriteByte(0x1f)
	b.WriteString(k.Delegator)
	b.WriteByte(0x1f)
	b.WriteString(k.Delegatee)
	return b.String()
}

// HumanString renders the key in the familiar Keto tuple-ish notation.
func (k Key) HumanString() string {
	return k.Namespace + ":" + k.Object + "#" + k.Relation + "@" + k.Delegatee + " (by " + k.Delegator + ")"
}

// Delegation is a time-bounded delegation relationship.
type Delegation struct {
	// ID is the primary key of the delegation aggregate.
	ID uuid.UUID `json:"id"`
	// Key is the relational identity of the delegated fact.
	Key Key `json:"key"`
	// EffectiveAt is the inclusive start of the time window.
	EffectiveAt time.Time `json:"effective_at"`
	// ExpiresAt is the exclusive end of the time window: at
	// ExpiresAt == now the delegation is already expired.
	ExpiresAt time.Time `json:"expires_at"`
	// Status is the stored lifecycle status maintained by Create/Sweep/
	// Renew/Revoke.
	Status Status `json:"status"`
	// Version is the optimistic concurrency version, incremented on every
	// state transition.
	Version   int64     `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// RevokedAt is set when Status becomes StatusRevoked.
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	// RevokeReason records why the delegation was revoked.
	RevokeReason string `json:"revoke_reason,omitempty"`

	// canonicalKey caches Key.Canonical(). The relational identity is immutable
	// for the lifetime of an aggregate and the composite index hashes this
	// string on every state transition; caching avoids rebuilding it in the
	// 500k-record expiry scan hot path.
	canonicalKey string
}

// CanonicalKey returns the canonical relational identity, computing and
// caching it on first use.
func (d *Delegation) CanonicalKey() string {
	if d.canonicalKey == "" {
		d.canonicalKey = d.Key.Canonical()
	}
	return d.canonicalKey
}

// WindowDuration returns the length of the time window.
func (d *Delegation) WindowDuration() time.Duration {
	return d.ExpiresAt.Sub(d.EffectiveAt)
}

// Validate checks the identity and the time window. The window must be
// strictly positive; a negative window (ExpiresAt before EffectiveAt) is
// rejected with ErrInvalidWindow.
func (d *Delegation) Validate() error {
	if d == nil {
		return ErrInvalidIdentity
	}
	if !d.Key.Valid() {
		return ErrInvalidIdentity
	}
	if !d.ExpiresAt.After(d.EffectiveAt) {
		return &InvalidWindowError{
			EffectiveAt: d.EffectiveAt,
			ExpiresAt:   d.ExpiresAt,
			Reason:      "expires_at must be later than effective_at; negative or zero windows are not allowed",
		}
	}
	switch d.Status {
	case StatusActive, StatusExpired, StatusRevoked:
	default:
		return ErrInvalidStatus
	}
	return nil
}

// EffectiveAtReached reports whether now is at or after the inclusive
// EffectiveAt boundary.
func (d *Delegation) EffectiveAtReached(now time.Time) bool {
	return !now.Before(d.EffectiveAt)
}

// ExpiredAt reports whether the expiry boundary has been reached at logical
// time now. The comparison is inclusive: ExpiresAt.Equal(now) means expired.
func (d *Delegation) ExpiredAt(now time.Time) bool {
	return !d.ExpiresAt.After(now)
}

// InWindow reports whether now lies inside the half-open window
// [EffectiveAt, ExpiresAt). The equality boundaries are deliberate:
// EffectiveAt == now is effective, ExpiresAt == now is expired.
func (d *Delegation) InWindow(now time.Time) bool {
	return d.EffectiveAtReached(now) && now.Before(d.ExpiresAt)
}

// GrantsAt is the authorization predicate: the delegation confers access at
// now only when it is not revoked/expired as a stored status and its time
// window contains now. The clock instant is the only time input; callers must
// pass a value obtained from the injected Clock.
func (d *Delegation) GrantsAt(now time.Time) bool {
	if d.Status == StatusRevoked || d.Status == StatusExpired {
		return false
	}
	return d.InWindow(now)
}

// PhaseAt derives the time/status phase at logical time now without mutating
// the record.
func (d *Delegation) PhaseAt(now time.Time) Phase {
	if d.Status == StatusRevoked {
		return PhaseRevoked
	}
	if !d.EffectiveAtReached(now) {
		return PhasePending
	}
	if d.ExpiredAt(now) {
		return PhaseExpired
	}
	return PhaseActive
}

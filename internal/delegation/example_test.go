package delegation_test

import (
	"errors"
	"fmt"
	"time"

	"github.com/gofrs/uuid"

	"github.com/ory/keto/internal/delegation"
)

// ExampleStore demonstrates the full delegation lifecycle with a deterministic
// logical clock: create a time-bounded delegation, let the clock reach the
// expiry boundary, sweep it, renew the expired delegation, and finally revoke
// it (renewal after revocation is rejected).
func ExampleStore() {
	clock := delegation.NewManualClock(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))
	store := delegation.NewStore(clock)

	id := uuid.Must(uuid.FromString("00000000-0000-0000-0000-000000000001"))
	d, err := store.Create(delegation.CreateInput{
		ID: id,
		Key: delegation.Key{
			Namespace: "files",
			Object:    "00000000-0000-0000-0000-00000000000a",
			Relation:  "view",
			Delegator: "11111111-1111-1111-1111-000000000001",
			Delegatee: "22222222-2222-2222-2222-000000000002",
		},
		EffectiveAt: clock.Now(),
		ExpiresAt:   clock.Now().Add(time.Hour),
	})
	if err != nil {
		panic(err)
	}
	fmt.Println("created:", d.Status, d.GrantsAt(clock.Now()))

	// Advancing the logical clock exactly to ExpiresAt triggers the inclusive
	// expiry boundary (ExpiresAt == now means expired).
	clock.Advance(time.Hour)
	swept := store.Sweep()
	fmt.Println("swept:", swept.CountExpired(), d.ExpiresAt.Format(time.RFC3339))

	// Renewal after expiry revives the delegation with a new window.
	renewed, err := store.Renew(d.ID, clock.Now().Add(2*time.Hour))
	if err != nil {
		panic(err)
	}
	fmt.Println("renewed:", renewed.Status, renewed.GrantsAt(clock.Now()))

	// Revocation is terminal: a subsequent renewal is rejected.
	revoked, err := store.Revoke(d.ID, "temporary access ended")
	if err != nil {
		panic(err)
	}
	_, err = store.Renew(d.ID, clock.Now().Add(time.Hour))
	fmt.Println("revoked:", revoked.Status, errors.Is(err, delegation.ErrRevoked))

	// Output:
	// created: active true
	// swept: 1 2026-12-05T13:00:00Z
	// renewed: active true
	// revoked: revoked true
}

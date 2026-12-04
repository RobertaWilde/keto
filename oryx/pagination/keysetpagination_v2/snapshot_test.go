// Copyright © 2026 Ory Corp
// SPDX-License-Identifier: Apache-2.0

package keysetpagination

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSnapshotToken(t *testing.T) {
	key := [32]byte{1, 2, 3}
	plain := NewPageToken(Column{Name: "id", Value: "item-1"})
	plainRaw := plain.Encrypt([][32]byte{key})
	_, err := ParsePageToken([][32]byte{key}, plainRaw)
	require.NoError(t, err, "plain token must round-trip")

	token := NewPageToken(Column{Name: "id", Value: "item-1"}).
		WithSnapshot(Snapshot{Version: 7, ExpiresAt: time.Now().Add(time.Hour).UTC()})

	raw := token.Encrypt([][32]byte{key})
	keys := [][32]byte{key}
	decoded, err := ParsePageToken(keys, raw)
	require.NoError(t, err)

	snapshot, ok := decoded.Snapshot()
	require.True(t, ok)
	assert.Equal(t, int64(7), snapshot.Version)

	paginator, err := NewPaginator(WithToken(decoded), WithDefaultToken(NewPageToken(decoded.Columns()...)))
	require.NoError(t, err)
	paginator = paginator.WithSnapshot(snapshot)
	roundTripped, err := NewPaginator(paginator.ToOptions()...)
	require.NoError(t, err)
	roundTrippedSnapshot, ok := roundTripped.Snapshot()
	require.True(t, ok)
	assert.Equal(t, snapshot, roundTrippedSnapshot)

	next := NewPageToken(Column{Name: "id", Value: "item-2"}).
		WithSnapshot(snapshot)
	rawNext := next.Encrypt([][32]byte{key})
	decodedNext, err := ParsePageToken([][32]byte{key}, rawNext)
	require.NoError(t, err)
	nextSnapshot, ok := decodedNext.Snapshot()
	require.True(t, ok)
	assert.Equal(t, snapshot.ExpiresAt, nextSnapshot.ExpiresAt,
		"re-encrypting a page must not extend the snapshot lifetime")
}

func TestExpiredSnapshotIsRejected(t *testing.T) {
	key := [32]byte{1, 2, 3}
	token := NewPageToken(Column{Name: "id", Value: "item-1"}).
		WithSnapshot(Snapshot{
			Version:   7,
			ExpiresAt: time.Now().Add(-time.Minute),
		})

	raw := token.Encrypt([][32]byte{key})
	_, err := ParsePageToken([][32]byte{key}, raw)
	require.Error(t, err)
	require.ErrorContains(t, err, "snapshot expired")
}

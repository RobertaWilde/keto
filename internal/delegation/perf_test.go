package delegation_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ory/keto/internal/delegation"
)

// perfDelegationCount is the performance gate size from the task contract.
const perfDelegationCount = 500_000

// perfBudget is the maximum allowed wall time for one expiry scan over
// 500k delegations. The scan decision itself still uses the logical clock;
// this outer measurement is only the test harness timing.
const perfBudget = 400 * time.Millisecond

// seedPerfStore builds a store with n delegations whose expiry instant equals
// the pinned logical clock, so the measured sweep is the worst case: a full
// scan plus a status transition and index re-key for every record.
func seedPerfStore(t *testing.T, n int) (*delegation.Store, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	clock := delegation.NewManualClock(now)
	store := delegation.NewStore(clock)

	for i := 0; i < n; i++ {
		key := delegation.Key{
			Namespace: "perf",
			Object:    fmt.Sprintf("00000000-0000-0000-0000-%012d", i),
			Relation:  "view",
			Delegator: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
			Delegatee: fmt.Sprintf("bbbbbbbb-bbbb-bbbb-bbbb-%012d", i),
		}
		_, err := store.Create(delegation.CreateInput{
			Key:         key,
			EffectiveAt: now.Add(-time.Hour),
			ExpiresAt:   now, // equality boundary: every record is due
		})
		require.NoError(t, err)
	}
	require.Equal(t, n, store.Index().Len())
	return store, now
}

// TestSweep500kWithin400ms is the acceptance performance gate: one expiry scan
// over 500k delegations must complete within 400 ms. It runs in normal builds;
// under -race the instrumentation overhead makes the raw wall-clock gate
// inappropriate, and the concurrent test suite covers race safety.
func TestSweep500kWithin400ms(t *testing.T) {
	if raceDetectorEnabled() {
		t.Skip("400ms performance gate is not asserted under the race detector")
	}
	store, _ := seedPerfStore(t, perfDelegationCount)

	start := time.Now()
	result := store.Sweep()
	elapsed := time.Since(start)

	require.Equal(t, perfDelegationCount, result.Scanned)
	require.Equal(t, perfDelegationCount, result.CountExpired())
	t.Logf("expiry scan over %d delegations took %s (budget %s)", perfDelegationCount, elapsed, perfBudget)
	assert.LessOrEqual(t, elapsed, perfBudget,
		"500k delegation expiry scan exceeded the 400ms budget: %s", elapsed)
}

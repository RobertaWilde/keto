package delegation

import (
	"fmt"
	"testing"
	"time"
)

const benchDelegationCount = 500_000

func seedBenchStore(b *testing.B, n int, allDue bool) *Store {
	b.Helper()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	clock := NewManualClock(now)
	store := NewStore(clock)
	for i := 0; i < n; i++ {
		expires := now.Add(time.Hour)
		if allDue {
			expires = now
		}
		_, err := store.Create(CreateInput{
			Key: Key{
				Namespace: "bench",
				Object:    fmt.Sprintf("00000000-0000-0000-0000-%012d", i),
				Relation:  "view",
				Delegator: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				Delegatee: fmt.Sprintf("bbbbbbbb-bbbb-bbbb-bbbb-%012d", i),
			},
			EffectiveAt: now.Add(-time.Hour),
			ExpiresAt:   expires,
		})
		if err != nil {
			b.Fatalf("seed %d: %v", i, err)
		}
	}
	return store
}

// resetBenchActive re-keys every record back to StatusActive so each measured
// sweep performs the full due transition path. It runs outside the timer.
func resetBenchActive(store *Store) {
	now := store.clock.Now()
	store.mu.Lock()
	defer store.mu.Unlock()
	for _, d := range store.index.Cohort() {
		store.index.RemoveEntry(d)
		d.Status = StatusActive
		d.Version++
		d.UpdatedAt = now
		store.index.AddEntry(d)
	}
}

// BenchmarkSweepDue_500k measures the worst-case expiry scan: all 500k records
// are at their expiry equality boundary and transition to expired.
func BenchmarkSweepDue_500k(b *testing.B) {
	store := seedBenchStore(b, benchDelegationCount, true)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		resetBenchActive(store)
		b.StartTimer()
		result := store.Sweep()
		if result.CountExpired() != benchDelegationCount {
			b.Fatalf("expected %d expired, got %d", benchDelegationCount, result.CountExpired())
		}
	}
}

// BenchmarkSweepNotDue_500k measures the pure scan path where no record is due.
func BenchmarkSweepNotDue_500k(b *testing.B) {
	store := seedBenchStore(b, benchDelegationCount, false)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		result := store.Sweep()
		if result.CountExpired() != 0 {
			b.Fatalf("expected 0 expired, got %d", result.CountExpired())
		}
	}
}

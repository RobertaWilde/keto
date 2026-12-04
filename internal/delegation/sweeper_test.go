package delegation_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ory/keto/internal/delegation"
)

func waitForCondition(t *testing.T, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition was not met before timeout")
}

// TestSweeperAutoExpiry verifies the background loop drives clock-based expiry
// and invokes the hook with the sweep result.
func TestSweeperAutoExpiry(t *testing.T) {
	clock := delegation.NewManualClock(testBaseTime)
	store := delegation.NewStore(clock)
	d := createWindow(t, store, testKey(401), testBaseTime, testBaseTime.Add(time.Hour))

	var mu sync.Mutex
	var hooked []*delegation.SweepResult
	hook := func(_ context.Context, result *delegation.SweepResult) error {
		mu.Lock()
		defer mu.Unlock()
		hooked = append(hooked, result)
		return nil
	}

	ticker := delegation.NewManualTicker()
	sweeper := delegation.NewSweeper(store, time.Second,
		delegation.WithTicker(ticker),
		delegation.WithSweepHook(hook),
	)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sweeper.Run(ctx) }()

	// Advance the logical clock to the expiry equality instant and fire a tick.
	clock.Set(d.ExpiresAt)
	ticker.Tick(time.Now())

	waitForCondition(t, 2*time.Second, func() bool {
		got, err := store.Get(d.ID)
		return err == nil && got.Status == delegation.StatusExpired
	})

	mu.Lock()
	require.NotEmpty(t, hooked)
	assert.Equal(t, 1, hooked[0].CountExpired())
	mu.Unlock()

	// A second tick with nothing due still runs the scan and hooks a zero result.
	ticker.Tick(time.Now())
	waitForCondition(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(hooked) >= 2 && hooked[len(hooked)-1].CountExpired() == 0
	})

	cancel()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("sweeper did not stop after context cancellation")
	}
}

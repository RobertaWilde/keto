package windowgrant

import (
	"fmt"
	"testing"
	"time"
)

// MillionEdges is the performance gate size from the task: window pruning of
// one million relation edges must finish within two seconds.
const MillionEdges = 1_000_000

// millionPruneWindow is a one-hour crop window anchored at a fixed instant.
func millionPruneWindow() Interval {
	base := int64(1_767_225_600_000_000_000) // 2026-01-01T00:00:00Z in Unix nanos
	return Interval{Start: base, End: base + int64(time.Hour)}
}

// buildMillionEdges deterministically builds one million interval-bearing
// edges around the pruning window. The distribution includes overlapping,
// adjacent-before, adjacent-after and zero-length windows so the hot path is
// not optimized for a trivially uniform input.
func buildMillionEdges(n int) ([]*Edge, Interval) {
	w := millionPruneWindow()
	hour := int64(time.Hour)
	span := 4 * hour
	edges := make([]*Edge, n)
	for i := 0; i < n; i++ {
		var window Interval
		switch {
		case i%17 == 0:
			// Adjacent before the crop window: [w.Start-hour, w.Start).
			window = Interval{Start: w.Start - hour, End: w.Start}
		case i%19 == 0:
			// Adjacent after the crop window: [w.End, w.End+hour).
			window = Interval{Start: w.End, End: w.End + hour}
		case i%23 == 0:
			// Zero-length window at the crop start.
			window = Interval{Start: w.Start, End: w.Start}
		default:
			// Spread starts in one-minute buckets across a four-hour range
			// centered on the crop window, so roughly half of the one-hour
			// edges overlap W and the rest sit before or after it.
			offset := int64(i%240) * (span / 240)
			start := w.Start - 2*hour + offset
			window = Interval{Start: start, End: start + hour}
		}
		edges[i] = &Edge{
			Key: EdgeKey{
				Namespace: "keto",
				Object:    fmt.Sprintf("object-%08d", i),
				Relation:  "view",
				Subject:   SubjectSetNode("keto", "role-"+fmt.Sprintf("%08d", i%1000), "member"),
			},
			Window: window,
		}
	}
	return edges, w
}

// TestPruneMillionEdgesUnderTwoSeconds is the explicit performance gate. It
// times the canonical O(n) window pruning routine over 1,000,000 edges and
// fails if the wall-clock duration reaches the 2 s threshold.
func TestPruneMillionEdgesUnderTwoSeconds(t *testing.T) {
	edges, w := buildMillionEdges(MillionEdges)

	start := time.Now()
	kept := PruneEdges(edges, w)
	elapsed := time.Since(start)

	t.Logf("PruneEdges: %d edges -> %d kept in %s (%.0f edges/s)",
		len(edges), len(kept), elapsed.Round(time.Microsecond),
		float64(len(edges))/elapsed.Seconds())

	if len(kept) == 0 || len(kept) == len(edges) {
		t.Fatalf("prune result should be a non-empty proper subset for the mixed fixture, got %d/%d", len(kept), len(edges))
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("window pruning of %d edges took %s; the performance gate is 2s", MillionEdges, elapsed)
	}
}

// TestStorePruneMillionEdgesUnderTwoSeconds times the concurrency-safe store
// entry point including the snapshot copy.
func TestStorePruneMillionEdgesUnderTwoSeconds(t *testing.T) {
	edges, w := buildMillionEdges(MillionEdges)
	store := NewStore()
	for _, e := range edges {
		if err := store.Upsert(e); err != nil {
			t.Fatal(err)
		}
	}

	start := time.Now()
	kept := store.Prune(w)
	elapsed := time.Since(start)
	t.Logf("Store.Prune (snapshot+prune): %d edges -> %d kept in %s", len(edges), len(kept), elapsed.Round(time.Microsecond))

	if elapsed >= 2*time.Second {
		t.Fatalf("store window pruning of %d edges took %s; the performance gate is 2s", MillionEdges, elapsed)
	}
}

// BenchmarkPruneEdges_Million measures the hot pruning path at the gate size.
func BenchmarkPruneEdges_Million(b *testing.B) {
	edges, w := buildMillionEdges(MillionEdges)
	b.ReportAllocs()
	b.ResetTimer()
	var sink []*Edge
	for i := 0; i < b.N; i++ {
		sink = PruneEdges(edges, w)
	}
	if sink == nil {
		b.Fatal("prune returned nil")
	}
}

// BenchmarkStorePrune_Million measures snapshot plus prune through the store.
func BenchmarkStorePrune_Million(b *testing.B) {
	edges, w := buildMillionEdges(MillionEdges)
	store := NewStore()
	for _, e := range edges {
		if err := store.Upsert(e); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	var sink []*Edge
	for i := 0; i < b.N; i++ {
		sink = store.Prune(w)
	}
	if sink == nil {
		b.Fatal("prune returned nil")
	}
}

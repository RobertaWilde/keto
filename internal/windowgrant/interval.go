// Package windowgrant implements time-window pruning for Keto's relation
// inheritance graph and propagation of grant expiry through inherited edges.
//
// The structural core is the interval algebra in this file. Every relation
// edge carries an effective half-open interval [Start, End), encoded as Unix
// nanoseconds so the million-edge pruning hot path stays allocation-free and
// independent of time.Location. A relational identity may carry several
// disjoint windows (renewals or re-grants); those are modeled as an
// IntervalSet. Both window pruning and inheritance reduce to intersection of
// interval sets:
//
//   - Window pruning keeps an edge exactly when edge.Window ∩ queryWindow is
//     non-empty and reports the clipped interval.
//   - An inherited edge over a path of edges is valid only for the
//     intersection of every edge window on the path.
//   - Expiry propagation is the time-driven removal of edges/paths whose
//     intersected window no longer contains the logical now.
package windowgrant

import (
	"sort"
	"time"
)

// Interval is a half-open effective interval [Start, End) expressed as Unix
// nanoseconds. The half-open convention makes the boundary semantics exact:
// Start is included, End is excluded, so an edge expiring at t is no longer
// valid at t.
type Interval struct {
	Start int64
	End   int64
}

// NewInterval builds an Interval from wall-clock bounds, normalizing both to
// UTC before converting to Unix nanoseconds.
func NewInterval(start, end time.Time) Interval {
	return Interval{Start: start.UTC().UnixNano(), End: end.UTC().UnixNano()}
}

// IntervalNanos builds an Interval from raw Unix nanosecond bounds.
func IntervalNanos(start, end int64) Interval {
	return Interval{Start: start, End: end}
}

// NowNanos returns the Unix nanosecond representation of t in UTC.
func NowNanos(t time.Time) int64 { return t.UTC().UnixNano() }

// Valid reports whether the interval has positive length. A zero-length
// interval (Start == End) and any inverted interval (Start > End) are not
// valid and contain no instant.
func (i Interval) Valid() bool { return i.Start < i.End }

// Empty reports whether the interval contains no instants.
func (i Interval) Empty() bool { return i.Start >= i.End }

// Contains reports whether the Unix-nanosecond instant t lies in [Start, End).
func (i Interval) Contains(t int64) bool {
	return i.Start <= t && t < i.End
}

// ContainsTime reports whether t lies in the half-open interval.
func (i Interval) ContainsTime(t time.Time) bool {
	return i.Contains(t.UTC().UnixNano())
}

// Duration returns the interval length. Empty/inverted intervals yield zero.
func (i Interval) Duration() time.Duration {
	if i.End <= i.Start {
		return 0
	}
	return time.Duration(i.End - i.Start)
}

// Adjacent reports whether the two intervals tile the timeline without an
// overlap or a gap: one interval ends exactly where the other begins.
// Adjacent half-open intervals are disjoint under Intersect.
func (i Interval) Adjacent(other Interval) bool {
	if !i.Valid() || !other.Valid() {
		return false
	}
	return i.End == other.Start || other.End == i.Start
}

// Overlaps reports whether the intervals share at least one instant. Adjacent
// intervals do not overlap because the shared boundary belongs to the
// right-hand interval's inclusive start and the left-hand interval's
// exclusive end.
func (i Interval) Overlaps(other Interval) bool {
	return i.Start < other.End && other.Start < i.End
}

// Intersect returns the overlap [max(Start), min(End)). When the intervals are
// disjoint, adjacent, or either is zero-length, the result is the zero
// Interval (an empty interval). Intersection is commutative.
func (i Interval) Intersect(other Interval) Interval {
	start := maxInt64(i.Start, other.Start)
	end := minInt64(i.End, other.End)
	if start >= end {
		return Interval{}
	}
	return Interval{Start: start, End: end}
}

// IntersectAll returns the intersection of all supplied intervals. The
// intersection of an inheritance path is exactly this reduction over the
// windows of its edges. A nil/empty input yields an empty interval; any
// empty member makes the whole result empty.
func IntersectAll(intervals ...Interval) Interval {
	if len(intervals) == 0 {
		return Interval{}
	}
	result := intervals[0]
	for _, next := range intervals[1:] {
		result = result.Intersect(next)
		if result.Empty() {
			return Interval{}
		}
	}
	return result
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// IntervalSet is a sorted, disjoint, merged collection of half-open intervals.
// Overlapping intervals and adjacent intervals are coalesced: [0, 10) and
// [10, 20) merge into [0, 20) because their union covers every instant of
// that range with no gap.
//
// The zero value is an empty set ready for use. Instances returned by the
// constructors and algebra methods are normalized.
type IntervalSet struct {
	intervals []Interval
}

// NewIntervalSet builds a normalized IntervalSet from the supplied intervals.
// Empty/inverted intervals are dropped; the rest are sorted by start and
// merged (overlap or adjacency coalesces).
func NewIntervalSet(intervals ...Interval) IntervalSet {
	return IntervalSet{intervals: mergeIntervals(intervals)}
}

// Len returns the number of merged intervals in the set.
func (s IntervalSet) Len() int { return len(s.intervals) }

// IsEmpty reports whether the set contains no valid interval.
func (s IntervalSet) IsEmpty() bool { return len(s.intervals) == 0 }

// Intervals returns a copy of the normalized merged intervals.
func (s IntervalSet) Intervals() []Interval {
	if len(s.intervals) == 0 {
		return nil
	}
	out := make([]Interval, len(s.intervals))
	copy(out, s.intervals)
	return out
}

// Contains reports whether the instant t belongs to any interval in the set.
// The merged representation is sorted, so the lookup is a binary search.
func (s IntervalSet) Contains(t int64) bool {
	ivs := s.intervals
	if len(ivs) == 0 {
		return false
	}
	// Last interval with Start <= t.
	idx := sort.Search(len(ivs), func(i int) bool { return ivs[i].Start > t }) - 1
	return idx >= 0 && ivs[idx].Contains(t)
}

// ContainsTime reports whether t belongs to the set.
func (s IntervalSet) ContainsTime(t time.Time) bool {
	return s.Contains(t.UTC().UnixNano())
}

// Clip returns the set restricted to window w, i.e. s ∩ {w}. Intervals are
// intersected one by one in the sorted merged representation; the result is
// normalized. A zero-length or empty window yields the empty set.
func (s IntervalSet) Clip(w Interval) IntervalSet {
	if !w.Valid() || len(s.intervals) == 0 {
		return IntervalSet{}
	}
	clipped := make([]Interval, 0, len(s.intervals))
	for _, iv := range s.intervals {
		if overlap := iv.Intersect(w); overlap.Valid() {
			clipped = append(clipped, overlap)
		}
	}
	return IntervalSet{intervals: mergeSorted(clipped)}
}

// Intersect returns the set intersection s ∩ other using the linear
// two-pointer merge of the two sorted merged interval lists.
func (s IntervalSet) Intersect(other IntervalSet) IntervalSet {
	if len(s.intervals) == 0 || len(other.intervals) == 0 {
		return IntervalSet{}
	}
	out := make([]Interval, 0, minInt(len(s.intervals), len(other.intervals)))
	i, j := 0, 0
	for i < len(s.intervals) && j < len(other.intervals) {
		a := s.intervals[i]
		b := other.intervals[j]
		if overlap := a.Intersect(b); overlap.Valid() {
			out = append(out, overlap)
		}
		// Advance the interval that ends first; ties advance the left list
		// and the right list on the next iteration without losing overlap
		// because each list is merged and disjoint.
		if a.End < b.End {
			i++
		} else {
			j++
		}
	}
	return IntervalSet{intervals: mergeSorted(out)}
}

// Union returns the merged union of the two sets.
func (s IntervalSet) Union(other IntervalSet) IntervalSet {
	combined := make([]Interval, 0, len(s.intervals)+len(other.intervals))
	combined = append(combined, s.intervals...)
	combined = append(combined, other.intervals...)
	return NewIntervalSet(combined...)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// mergeIntervals normalizes an arbitrary interval slice: drops empty
// intervals, sorts by start (then end), and coalesces overlapping or adjacent
// intervals.
func mergeIntervals(intervals []Interval) []Interval {
	if len(intervals) == 0 {
		return nil
	}
	valid := make([]Interval, 0, len(intervals))
	for _, iv := range intervals {
		if iv.Valid() {
			valid = append(valid, iv)
		}
	}
	if len(valid) == 0 {
		return nil
	}
	sort.Slice(valid, func(i, j int) bool {
		if valid[i].Start != valid[j].Start {
			return valid[i].Start < valid[j].Start
		}
		return valid[i].End < valid[j].End
	})
	return mergeSorted(valid)
}

// mergeSorted coalesces a slice that is already sorted by Start.
func mergeSorted(sorted []Interval) []Interval {
	if len(sorted) == 0 {
		return nil
	}
	merged := make([]Interval, 0, len(sorted))
	current := sorted[0]
	for _, iv := range sorted[1:] {
		if iv.Start <= current.End {
			// Overlap (iv.Start < current.End) or adjacency
			// (iv.Start == current.End): the union stays contiguous.
			if iv.End > current.End {
				current.End = iv.End
			}
			continue
		}
		merged = append(merged, current)
		current = iv
	}
	merged = append(merged, current)
	return merged
}

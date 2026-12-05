# windowgrant

Time-window pruning for Keto's relation inheritance graph and propagation of
grant expiry through inherited (indirect) permissions.

The motivating bug: a role is granted temporarily on an object. When the
grant window ends, the role membership itself may still be valid, but the
indirect permission inherited through the expired grant stays attached in a
time-unaware check path. This package makes the time dimension structural.

## Model

- `Interval` is a half-open effective interval `[Start, End)` in Unix
  nanoseconds. `Start` is inclusive, `End` is exclusive, so a grant expiring
  at `t` is already invalid at `t`.
- `IntervalSet` is a sorted, disjoint, merged set of intervals. Overlapping
  and adjacent intervals coalesce. Its `Intersect` / `Clip` methods implement
  interval-set intersection with the linear two-pointer merge.
- `Edge` is a Keto relation tuple projected onto the inheritance graph plus
  one effective `Interval`. All edge rows sharing an `EdgeKey` are that
  relation fact's interval set (`EdgeSet.IntervalSetFor`); renewals are extra
  rows/windows.
- Edge orientation follows Keto tuple-to-subject-set semantics: tuple
  `ns:obj#rel @ subject` is an edge `subject -> ns:obj#rel`. A user's
  inherited permission on a relation is a path; the derived edge's window is
  `IntersectAll` of every edge window on the path.

## Requirement map

- Window pruning (keep only edges valid inside the window):
  `PruneEdges`, `ClipEdges`, `EdgeSet.Prune`, `Store.Prune` in `prune`-style
  code (`edge.go`, `store.go`).
- Inheritance pruning via intersection: `Graph.CheckAt`, `Graph.DeriveFrom`,
  `BuildInheritance`, `PruneInherited` in `graph.go`.
- Expiry propagation and cascade: `Propagator.Propagate` and `Sweeper` in
  `propagate.go`; expired grant edges are mapped back to Keto tuples and
  deleted through `TupleSink` (backed by `relationtuple.Manager` in
  `keto.go`), and derived permissions that lost their intersected window are
  removed from the materialized index and reported as cascaded.
- Concurrency: `Store` guards the indexes with `sync.RWMutex`; pruning runs
  on immutable snapshots, so deletion during pruning is safe.

## Boundary coverage

All four required boundaries have named tests:

- `TestBoundary_AdjacentWindows` — adjacent `[0,10)` / `[10,20)` intersect to
  empty but merge as a set union into `[0,20)`.
- `TestBoundary_NestedWindows` — outer/inner windows intersect to the inner
  window, including path intersection.
- `TestBoundary_ZeroLengthWindow` — `[t,t)` is empty, contains no instant,
  and prunes/gets pruned by intersection.
- `TestBoundary_ConcurrentDeletion` — pruners run against snapshots while
  deleters and upserts hammer the store; run with `-race`.

The scenario from the bug report is covered by
`TestInheritance_TemporaryRoleGrantExpiry`,
`TestPropagator_ExpiryPropagatesThroughInheritance`, and
`TestPropagation_EndToEndCheckEngine`, the last of which drives the real Keto
check engine and the SQLite tuple manager: after propagation deletes the
expired grant tuple, `check.Engine` denies the inherited permission.

## Performance gate

`TestPruneMillionEdgesUnderTwoSeconds` builds 1,000,000 mixed edges and
asserts `PruneEdges` finishes under 2 s. On the authoring machine the direct
prune takes roughly 9-15 ms (~1e8 edges/s) and the snapshot-plus-store path
roughly 90-110 ms. The benchmark is `BenchmarkPruneEdges_Million`.

## Run

```sh
go test ./internal/windowgrant/... -count=1
go test -race ./internal/windowgrant/... -count=1
go test ./internal/windowgrant/ -run 'TestPruneMillionEdgesUnderTwoSeconds|TestStorePruneMillionEdgesUnderTwoSeconds' -v
go test ./internal/windowgrant/ -run '^$' -bench 'BenchmarkPruneEdges_Million|BenchmarkStorePrune_Million' -benchtime=20x
```

package sql_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ory/keto/internal/driver"
	"github.com/ory/keto/internal/relationtuple"
	"github.com/ory/keto/internal/x/dbx"
	"github.com/ory/keto/ketoapi"
)

const testInsertChunkSize = 3000

func TestBatchRelationWriteFailureScopeAndRollback(t *testing.T) {
	t.Parallel()

	for _, dsn := range dbx.GetDSNs(t) {
		t.Run("dsn="+dsn.Name, func(t *testing.T) {
			t.Parallel()

			reg := driver.NewTestRegistry(t, dsn)
			persister := reg.Persister()
			ctx := t.Context()
			namespace := "batch-failure-" + uuid.Must(uuid.NewV4()).String()
			id := func(label string) uuid.UUID {
				return uuid.NewV5(uuid.Nil, namespace+"/"+label)
			}
			newTuple := func(label, relation string, subject uuid.UUID) *relationtuple.RelationTuple {
				return &relationtuple.RelationTuple{
					Namespace: namespace,
					Object:    id(label + "-object"),
					Relation:  relation,
					Subject:   &relationtuple.SubjectID{ID: subject},
				}
			}
			listTuples := func() []*relationtuple.RelationTuple {
				actual, _, err := persister.GetRelationTuples(ctx, &relationtuple.RelationQuery{Namespace: &namespace})
				require.NoError(t, err)
				return actual
			}
			assertBatchError := func(t *testing.T, err error, action string, actionIndex int) {
				t.Helper()
				require.Error(t, err)
				var batchErr *relationtuple.BatchWriteError
				require.ErrorAs(t, err, &batchErr)
				_, parseErr := uuid.FromString(batchErr.BatchID)
				require.NoError(t, parseErr)
				assert.Equal(t, action, batchErr.Action)
				assert.True(t, batchErr.HasActionIndex)
				assert.Equal(t, actionIndex, batchErr.ActionIndex)
				require.ErrorIs(t, err, ketoapi.ErrNilSubject())
			}

			seed := newTuple("seed", "member", id("seed-subject"))
			require.NoError(t, persister.WriteRelationTuples(ctx, seed))

			t.Run("invalid insert rolls back paired delete and prior insert", func(t *testing.T) {
				validInsert := newTuple("valid-insert", "member", id("valid-insert-subject"))
				invalidInsert := &relationtuple.RelationTuple{
					Namespace: namespace,
					Object:    id("invalid-insert-object"),
					Relation:  "member",
				}

				err := persister.TransactRelationTuples(ctx,
					[]*relationtuple.RelationTuple{validInsert, invalidInsert},
					[]*relationtuple.RelationTuple{seed},
				)
				assertBatchError(t, err, relationtuple.BatchActionInsert, 1)
				assert.ElementsMatch(t, []*relationtuple.RelationTuple{seed}, listTuples())
			})

			t.Run("invalid delete rolls back paired insert", func(t *testing.T) {
				validInsert := newTuple("valid-delete-case", "member", id("valid-delete-subject"))
				invalidDelete := &relationtuple.RelationTuple{
					Namespace: namespace,
					Object:    id("invalid-delete-object"),
					Relation:  "member",
				}

				err := persister.TransactRelationTuples(ctx,
					[]*relationtuple.RelationTuple{validInsert},
					[]*relationtuple.RelationTuple{seed, invalidDelete},
				)
				assertBatchError(t, err, relationtuple.BatchActionDelete, 1)
				assert.ElementsMatch(t, []*relationtuple.RelationTuple{seed}, listTuples())
			})

			t.Run("successful batch commits insert and delete atomically", func(t *testing.T) {
				insertA := newTuple("success-a", "member", id("success-a-subject"))
				insertB := newTuple("success-b", "member", id("success-b-subject"))
				require.NoError(t, persister.TransactRelationTuples(ctx,
					[]*relationtuple.RelationTuple{insertA, insertB},
					[]*relationtuple.RelationTuple{seed},
				))
				assert.ElementsMatch(t, []*relationtuple.RelationTuple{insertA, insertB}, listTuples())
			})

			if dsn.Name != "sqlite" {
				t.Logf("chunk failure injection is SQLite-specific; atomicity is covered by the contract suite on %s", dsn.Name)
				return
			}

			t.Run("failure in later chunk rolls back earlier chunk", func(t *testing.T) {
				chunkNamespace := "batch-chunk-failure-" + uuid.Must(uuid.NewV4()).String()
				chunkID := func(label string) uuid.UUID {
					return uuid.NewV5(uuid.Nil, chunkNamespace+"/"+label)
				}
				chunkTuple := func(label, relation string, subject uuid.UUID) *relationtuple.RelationTuple {
					return &relationtuple.RelationTuple{
						Namespace: chunkNamespace,
						Object:    chunkID(label + "-object"),
						Relation:  relation,
						Subject:   &relationtuple.SubjectID{ID: subject},
					}
				}

				triggerName := "batch_failure_" + strings.ReplaceAll(uuid.Must(uuid.NewV4()).String(), "-", "_")
				triggerSQL := fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON keto_relation_tuples
					WHEN NEW.relation = 'injected-boom'
					BEGIN SELECT RAISE(ABORT, 'injected batch failure'); END;`, triggerName)
				require.NoError(t, persister.Connection(ctx).RawQuery(triggerSQL).Exec())
				t.Cleanup(func() {
					_ = persister.Connection(context.Background()).
						RawQuery("DROP TRIGGER IF EXISTS " + triggerName).Exec()
				})

				tuples := make([]*relationtuple.RelationTuple, testInsertChunkSize+1)
				for i := range testInsertChunkSize {
					tuples[i] = chunkTuple(fmt.Sprintf("ok-%d", i), "batch-ok", chunkID(fmt.Sprintf("subject-%d", i)))
				}
				tuples[testInsertChunkSize] = chunkTuple("boom", "injected-boom", chunkID("boom-subject"))

				err := persister.TransactRelationTuples(ctx, tuples, nil)
				require.Error(t, err)
				assert.Contains(t, err.Error(), "injected batch failure")

				var batchErr *relationtuple.BatchWriteError
				require.ErrorAs(t, err, &batchErr)
				assert.Equal(t, relationtuple.BatchActionInsert, batchErr.Action)
				assert.True(t, batchErr.HasChunkRange)
				assert.Equal(t, testInsertChunkSize, batchErr.ChunkStart)
				assert.Equal(t, testInsertChunkSize+1, batchErr.ChunkEnd)
				assert.False(t, batchErr.HasActionIndex)

				actual, _, err := persister.GetRelationTuples(ctx, &relationtuple.RelationQuery{Namespace: &chunkNamespace})
				require.NoError(t, err)
				assert.Empty(t, actual)
			})
		})
	}
}

func TestBatchRelationWriteConcurrentBatches(t *testing.T) {
	t.Parallel()

	for _, dsn := range dbx.GetDSNs(t) {
		t.Run("dsn="+dsn.Name, func(t *testing.T) {
			t.Parallel()

			reg := driver.NewTestRegistry(t, dsn)
			persister := reg.Persister()
			ctx := t.Context()
			namespace := "batch-concurrent-" + uuid.Must(uuid.NewV4()).String()
			id := func(label string) uuid.UUID {
				return uuid.NewV5(uuid.Nil, namespace+"/"+label)
			}
			newTuple := func(label string) *relationtuple.RelationTuple {
				return &relationtuple.RelationTuple{
					Namespace: namespace,
					Object:    id(label + "-object"),
					Relation:  "member",
					Subject:   &relationtuple.SubjectID{ID: id(label + "-subject")},
				}
			}

			const workers = 16
			oldTuples := make([]*relationtuple.RelationTuple, workers)
			for i := range workers {
				oldTuples[i] = newTuple(fmt.Sprintf("old-%d", i))
			}
			require.NoError(t, persister.WriteRelationTuples(ctx, oldTuples...))

			errCh := make(chan error, workers+8)
			stopReaders := make(chan struct{})
			checkAtomicSnapshot := func() error {
				actual, _, err := persister.GetRelationTuples(ctx, &relationtuple.RelationQuery{Namespace: &namespace})
				if err != nil {
					return err
				}
				objects := make(map[uuid.UUID]struct{}, len(actual))
				for _, tuple := range actual {
					objects[tuple.Object] = struct{}{}
				}
				for i := range workers {
					oldObject := id(fmt.Sprintf("old-%d-object", i))
					newObjects := []uuid.UUID{
						id(fmt.Sprintf("new-%d-a-object", i)),
						id(fmt.Sprintf("new-%d-b-object", i)),
						id(fmt.Sprintf("new-%d-c-object", i)),
					}
					_, oldPresent := objects[oldObject]
					newPresent := 0
					for _, object := range newObjects {
						if _, ok := objects[object]; ok {
							newPresent++
						}
					}
					if oldPresent && newPresent != 0 {
						return fmt.Errorf("worker %d observed old and partial new relationships: new=%d/3", i, newPresent)
					}
					if !oldPresent && newPresent != len(newObjects) {
						return fmt.Errorf("worker %d observed a partially committed batch: new=%d/3", i, newPresent)
					}
				}
				return nil
			}
			var readerWG sync.WaitGroup
			for range 4 {
				readerWG.Add(1)
				go func() {
					defer readerWG.Done()
					ticker := time.NewTicker(time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-stopReaders:
							return
						case <-ticker.C:
						}
						if err := checkAtomicSnapshot(); err != nil {
							errCh <- err
							return
						}
					}
				}()
			}

			var writerWG sync.WaitGroup
			for i := range workers {
				writerWG.Add(1)
				go func(i int) {
					defer writerWG.Done()
					inserts := []*relationtuple.RelationTuple{
						newTuple(fmt.Sprintf("new-%d-a", i)),
						newTuple(fmt.Sprintf("new-%d-b", i)),
						newTuple(fmt.Sprintf("new-%d-c", i)),
					}
					if err := persister.TransactRelationTuples(ctx, inserts, []*relationtuple.RelationTuple{oldTuples[i]}); err != nil {
						errCh <- err
					}
				}(i)
			}

			writerWG.Wait()
			close(stopReaders)
			readerWG.Wait()
			close(errCh)
			for err := range errCh {
				require.NoError(t, err)
			}

			expected := make([]*relationtuple.RelationTuple, 0, workers*3)
			for i := range workers {
				expected = append(expected,
					newTuple(fmt.Sprintf("new-%d-a", i)),
					newTuple(fmt.Sprintf("new-%d-b", i)),
					newTuple(fmt.Sprintf("new-%d-c", i)),
				)
			}
			actual, _, err := persister.GetRelationTuples(ctx, &relationtuple.RelationQuery{Namespace: &namespace})
			require.NoError(t, err)
			assert.ElementsMatch(t, expected, actual)
		})
	}
}

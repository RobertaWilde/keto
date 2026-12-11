package relationtuple

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatchWriteErrorScopeAndRequestIndex(t *testing.T) {
	t.Parallel()

	t.Run("action index maps to original request delta", func(t *testing.T) {
		err := &BatchWriteError{
			BatchID:        "batch-1",
			Action:         BatchActionDelete,
			ActionIndex:    1,
			HasActionIndex: true,
		}

		annotateBatchRequestIndex(err, []int{2, 3}, []int{10, 20})

		assert.True(t, err.HasRequestDeltaIndex)
		assert.Equal(t, 20, err.RequestDeltaIndex)
		assert.Contains(t, err.Error(), "batch_id=batch-1")
		assert.Contains(t, err.Error(), "request_delta_index=20")
		assert.Contains(t, err.Error(), "action_index=1")

		details := err.Details()
		assert.Equal(t, "batch-1", details["batch_id"])
		assert.Equal(t, BatchActionDelete, details["batch_action"])
		assert.Equal(t, 20, details["request_delta_index"])
	})

	t.Run("chunk range maps to first request delta", func(t *testing.T) {
		err := &BatchWriteError{
			Action:        BatchActionInsert,
			ChunkStart:    2,
			ChunkEnd:      4,
			HasChunkRange: true,
		}

		annotateBatchRequestIndex(err, []int{0, 1, 2, 3}, nil)

		require.True(t, err.HasRequestDeltaIndex)
		assert.Equal(t, 2, err.RequestDeltaIndex)
		assert.Contains(t, err.Error(), "chunk=[2,4)")
	})

	t.Run("non batch error is untouched", func(t *testing.T) {
		err := assert.AnError
		annotateBatchRequestIndex(err, nil, nil)
		assert.Same(t, assert.AnError, err)
	})
}

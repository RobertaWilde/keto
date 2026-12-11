package sql

import (
	stderrors "errors"

	"github.com/gofrs/uuid"

	"github.com/ory/keto/internal/relationtuple"
)

func newBatchWriteID() string {
	return uuid.Must(uuid.NewV4()).String()
}

// enrichBatchWriteError adds the batch identity and chunk scope to an error.
// Validation errors produced by the query builders already identify the exact
// tuple; driver errors are bounded to the chunk that was being executed.
func enrichBatchWriteError(
	err error,
	batchID string,
	action string,
	chunkStart int,
	chunkEnd int,
) error {
	if err == nil {
		return nil
	}

	var batchErr *relationtuple.BatchWriteError
	if stderrors.As(err, &batchErr) {
		if batchErr.BatchID == "" {
			batchErr.BatchID = batchID
		}
		if batchErr.Action == "" {
			batchErr.Action = action
		}
		if batchErr.HasActionIndex {
			batchErr.ActionIndex += chunkStart
		}
		if !batchErr.HasChunkRange {
			batchErr.ChunkStart = chunkStart
			batchErr.ChunkEnd = chunkEnd
			batchErr.HasChunkRange = true
		}
		return err
	}

	return &relationtuple.BatchWriteError{
		BatchID:       batchID,
		Action:        action,
		ChunkStart:    chunkStart,
		ChunkEnd:      chunkEnd,
		HasChunkRange: true,
		Err:           err,
	}
}

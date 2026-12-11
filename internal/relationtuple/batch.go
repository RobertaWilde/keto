package relationtuple

import (
	"fmt"
	"strings"
)

const (
	BatchActionInsert = "insert"
	BatchActionDelete = "delete"
)

// BatchWriteError identifies the bounded scope of a failed batch relationship
// write. The containing database transaction is rolled back by the persistence
// layer before this error reaches the caller.
type BatchWriteError struct {
	BatchID string
	Action  string

	// RequestDeltaIndex is the position in the original API delta list.
	RequestDeltaIndex    int
	HasRequestDeltaIndex bool

	// ActionIndex is the position within the insert or delete slice.
	ActionIndex    int
	HasActionIndex bool

	// ChunkStart and ChunkEnd identify a chunk when a driver error cannot
	// attribute the failure to one tuple.
	ChunkStart    int
	ChunkEnd      int
	HasChunkRange bool

	Tuple *RelationTuple
	Err   error
}

func (e *BatchWriteError) Error() string {
	var scope strings.Builder
	fmt.Fprintf(&scope, "batch %s relationship write failed", e.Action)

	fields := make([]string, 0, 5)
	if e.BatchID != "" {
		fields = append(fields, "batch_id="+e.BatchID)
	}
	if e.HasRequestDeltaIndex {
		fields = append(fields, fmt.Sprintf("request_delta_index=%d", e.RequestDeltaIndex))
	}
	if e.HasActionIndex {
		fields = append(fields, fmt.Sprintf("action_index=%d", e.ActionIndex))
	}
	if e.HasChunkRange {
		fields = append(fields, fmt.Sprintf("chunk=[%d,%d)", e.ChunkStart, e.ChunkEnd))
	}
	if e.Tuple != nil {
		fields = append(fields, "tuple="+e.Tuple.String())
	}
	if len(fields) > 0 {
		scope.WriteString(" (")
		scope.WriteString(strings.Join(fields, ", "))
		scope.WriteString(")")
	}
	if e.Err != nil {
		fmt.Fprintf(&scope, ": %s", e.Err.Error())
	}
	return scope.String()
}

func (e *BatchWriteError) Unwrap() error {
	return e.Err
}

// Details allows herodot's error conversion to expose the locator fields in
// the structured error response.
func (e *BatchWriteError) Details() map[string]interface{} {
	details := map[string]interface{}{
		"batch_action": e.Action,
	}
	if e.BatchID != "" {
		details["batch_id"] = e.BatchID
	}
	if e.HasRequestDeltaIndex {
		details["request_delta_index"] = e.RequestDeltaIndex
	}
	if e.HasActionIndex {
		details["action_index"] = e.ActionIndex
	}
	if e.HasChunkRange {
		details["chunk_start"] = e.ChunkStart
		details["chunk_end"] = e.ChunkEnd
	}
	if e.Tuple != nil {
		details["tuple"] = e.Tuple.String()
	}
	return details
}

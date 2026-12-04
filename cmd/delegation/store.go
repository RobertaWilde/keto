package delegation

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/ory/keto/internal/driver"
	"github.com/ory/keto/internal/persistence/sql"
	"github.com/ory/keto/ketoctx"
)

// newDelegationStore builds the SQL delegation store for the command's config,
// ensuring migrations are applied (idempotent) and the network is resolved.
func newDelegationStore(cmd *cobra.Command, opts []ketoctx.Option) (*sql.DelegationStore, error) {
	ctx := cmd.Context()
	reg, err := driver.NewDefaultRegistry(ctx, cmd.Flags(), true, opts)
	if err != nil {
		return nil, err
	}
	rd, ok := reg.(*driver.RegistryDefault)
	if !ok {
		return nil, fmt.Errorf("unexpected registry implementation %T", reg)
	}
	if err := rd.MigrateUp(ctx); err != nil {
		return nil, err
	}
	persister, ok := reg.Persister().(*sql.Persister)
	if !ok {
		return nil, fmt.Errorf("unexpected persister implementation %T", reg.Persister())
	}
	return sql.NewDelegationStore(persister), nil
}

// writeJSON prints v as indented JSON to w.
func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// parseTimeFlag parses an RFC3339 timestamp flag value.
func parseTimeFlag(value, flagName string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid --%s %q: expected RFC3339 timestamp: %w", flagName, value, err)
	}
	return parsed, nil
}

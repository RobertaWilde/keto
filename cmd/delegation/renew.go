package delegation

import (
	"fmt"
	"time"

	"github.com/gofrs/uuid"
	"github.com/spf13/cobra"

	"github.com/ory/keto/ketoctx"
)

func newRenewCmd(opts []ketoctx.Option) *cobra.Command {
	var (
		expiresAt string
		ttl       string
	)
	cmd := &cobra.Command{
		Use:   "renew <delegation-id>",
		Short: "Renew a delegation by extending its expiry",
		Long: `Renew an active or expired delegation. An expired delegation is
revived when the new window covers the current time. Renewal of a revoked
delegation is rejected.

Provide either --expires-at (RFC3339 absolute instant) or --ttl (Go
duration from now).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := uuid.FromString(args[0])
			if err != nil {
				return fmt.Errorf("invalid delegation id %q: %w", args[0], err)
			}
			if expiresAt != "" && ttl != "" {
				return fmt.Errorf("--expires-at and --ttl are mutually exclusive")
			}
			var newExpiry time.Time
			if expiresAt != "" {
				newExpiry, err = parseTimeFlag(expiresAt, "expires-at")
				if err != nil {
					return err
				}
			} else if ttl != "" {
				duration, err := time.ParseDuration(ttl)
				if err != nil {
					return fmt.Errorf("invalid --ttl %q: %w", ttl, err)
				}
				if duration <= 0 {
					return fmt.Errorf("--ttl must be positive")
				}
				newExpiry = time.Now().UTC().Add(duration)
			} else {
				return fmt.Errorf("one of --expires-at or --ttl is required")
			}

			store, err := newDelegationStore(cmd, opts)
			if err != nil {
				return err
			}
			renewed, err := store.Renew(cmd.Context(), id, newExpiry)
			if err != nil {
				return err
			}
			return writeJSON(cmd.OutOrStdout(), renewed)
		},
	}
	cmd.Flags().StringVar(&expiresAt, "expires-at", "", "new expiry instant, RFC3339")
	cmd.Flags().StringVar(&ttl, "ttl", "", "extend for this Go duration from now (e.g. 72h)")
	return cmd
}

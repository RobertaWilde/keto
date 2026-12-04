package delegation

import (
	"fmt"

	"github.com/gofrs/uuid"
	"github.com/spf13/cobra"

	"github.com/ory/keto/ketoctx"
)

func newRevokeCmd(opts []ketoctx.Option) *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:   "revoke <delegation-id>",
		Short: "Permanently revoke a delegation",
		Long: `Revoke a delegation immediately. Revocation is terminal: a revoked
delegation cannot be renewed and is never touched by expiry sweeps. Revoking
an already revoked delegation is idempotent.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := uuid.FromString(args[0])
			if err != nil {
				return fmt.Errorf("invalid delegation id %q: %w", args[0], err)
			}
			store, err := newDelegationStore(cmd, opts)
			if err != nil {
				return err
			}
			revoked, err := store.Revoke(cmd.Context(), id, reason)
			if err != nil {
				return err
			}
			return writeJSON(cmd.OutOrStdout(), revoked)
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "optional human-readable revocation reason")
	return cmd
}

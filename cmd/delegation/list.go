package delegation

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/ory/keto/internal/delegation"
	"github.com/ory/keto/ketoctx"
)

func newListCmd(opts []ketoctx.Option) *cobra.Command {
	var status string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List delegations, optionally filtered by status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if status != "" {
				switch delegation.Status(status) {
				case delegation.StatusActive, delegation.StatusExpired, delegation.StatusRevoked:
				default:
					return fmt.Errorf("invalid --status %q: must be one of active, expired, revoked", status)
				}
			}
			store, err := newDelegationStore(cmd, opts)
			if err != nil {
				return err
			}
			rows, err := store.List(cmd.Context(), delegation.Status(status))
			if err != nil {
				return err
			}
			if rows == nil {
				rows = []*delegation.Delegation{}
			}
			return writeJSON(cmd.OutOrStdout(), rows)
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "filter by status: active, expired, revoked")
	return cmd
}

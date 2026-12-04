// Package delegation implements the `keto delegation` administration commands
// for time-bounded delegations: create, list, renew, revoke and the periodic
// expiry sweep entrypoint.
package delegation

import (
	"github.com/spf13/cobra"

	"github.com/ory/keto/ketoctx"
)

// NewDelegationCmd builds the `keto delegation` command group.
func NewDelegationCmd(opts []ketoctx.Option) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delegation",
		Short: "Manage time-bounded delegations and their expiry",
		Long: `Manage delegation relationships with explicit effective/expiry time
windows and status (active, expired, revoked).

Use "keto delegation sweep" as the periodic expiry job (for example from a
cron job or sidecar): it marks delegations whose expiry instant has been
reached at or before the current logical time as expired.`,
	}
	cmd.AddCommand(
		newCreateCmd(opts),
		newListCmd(opts),
		newRenewCmd(opts),
		newRevokeCmd(opts),
		newSweepCmd(opts),
	)
	return cmd
}

// RegisterCommandsRecursive registers the delegation command group on parent.
func RegisterCommandsRecursive(parent *cobra.Command, opts []ketoctx.Option) {
	parent.AddCommand(NewDelegationCmd(opts))
}

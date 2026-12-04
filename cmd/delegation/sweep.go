package delegation

import (
	"github.com/spf13/cobra"

	"github.com/ory/keto/ketoctx"
)

// sweepOutput is the JSON result of a sweep run.
type sweepOutput struct {
	Expired int64 `json:"expired"`
}

func newSweepCmd(opts []ketoctx.Option) *cobra.Command {
	return &cobra.Command{
		Use:   "sweep",
		Short: "Expire delegations whose expiry instant has been reached",
		Long: `Run one expiry scan against the database.

Every active delegation with expires_at <= now (the expiry instant equal to
the current time is considered expired) is transitioned to the expired status.
Revoked delegations are never touched.

Schedule this command periodically (cron, k8s CronJob or a sidecar) to make
expiry automatic.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, err := newDelegationStore(cmd, opts)
			if err != nil {
				return err
			}
			expired, err := store.SweepDue(cmd.Context())
			if err != nil {
				return err
			}
			return writeJSON(cmd.OutOrStdout(), sweepOutput{Expired: expired})
		},
	}
}

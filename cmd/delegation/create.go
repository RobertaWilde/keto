package delegation

import (
	"fmt"
	"time"

	"github.com/gofrs/uuid"
	"github.com/spf13/cobra"

	"github.com/ory/keto/internal/delegation"
	"github.com/ory/keto/ketoctx"
)

func newCreateCmd(opts []ketoctx.Option) *cobra.Command {
	var (
		namespace   string
		object      string
		relation    string
		delegator   string
		delegatee   string
		effectiveAt string
		expiresAt   string
		ttl         string
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a time-bounded delegation",
		Long: `Create a delegation for the relational identity
namespace:object#relation between a delegator (grantor) and a delegatee (grantee),
with an explicit time window [effective-at, expires-at).

The window must be strictly positive: expires-at must be later than
effective-at (a negative window is rejected). If --effective-at is omitted it
defaults to the current time. Provide either --expires-at (RFC3339) or
--ttl (Go duration, e.g. 24h).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if namespace == "" || object == "" || relation == "" || delegator == "" || delegatee == "" {
				return fmt.Errorf("all of --namespace, --object, --relation, --delegator and --delegatee are required")
			}
			if expiresAt != "" && ttl != "" {
				return fmt.Errorf("--expires-at and --ttl are mutually exclusive")
			}

			effective, err := parseTimeFlag(effectiveAt, "effective-at")
			if err != nil {
				return err
			}
			if effective.IsZero() {
				effective = time.Now().UTC()
			}

			var expires time.Time
			if expiresAt != "" {
				expires, err = parseTimeFlag(expiresAt, "expires-at")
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
				expires = effective.Add(duration)
			} else {
				return fmt.Errorf("one of --expires-at or --ttl is required")
			}

			d := &delegation.Delegation{
				ID: uuid.Must(uuid.NewV4()),
				Key: delegation.Key{
					Namespace: namespace,
					Object:    object,
					Relation:  relation,
					Delegator: delegator,
					Delegatee: delegatee,
				},
				EffectiveAt: effective.UTC(),
				ExpiresAt:   expires.UTC(),
				Status:      delegation.StatusActive,
				Version:     1,
				CreatedAt:   time.Now().UTC(),
				UpdatedAt:   time.Now().UTC(),
			}
			if err := d.Validate(); err != nil {
				return err
			}

			store, err := newDelegationStore(cmd, opts)
			if err != nil {
				return err
			}
			if err := store.Create(cmd.Context(), d); err != nil {
				return err
			}
			return writeJSON(cmd.OutOrStdout(), d)
		},
	}

	cmd.Flags().StringVar(&namespace, "namespace", "", "relation namespace (required)")
	cmd.Flags().StringVar(&object, "object", "", "relation object id (required)")
	cmd.Flags().StringVar(&relation, "relation", "", "relation name (required)")
	cmd.Flags().StringVar(&delegator, "delegator", "", "grantor subject id or subject-set (required)")
	cmd.Flags().StringVar(&delegatee, "delegatee", "", "grantee subject id or subject-set (required)")
	cmd.Flags().StringVar(&effectiveAt, "effective-at", "", "inclusive window start, RFC3339 (default: now)")
	cmd.Flags().StringVar(&expiresAt, "expires-at", "", "exclusive window end, RFC3339 (must be after effective-at)")
	cmd.Flags().StringVar(&ttl, "ttl", "", "window length as a Go duration (e.g. 24h); alternative to --expires-at")
	return cmd
}

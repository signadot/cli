package subscription

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/signadot/cli/internal/config"
	"github.com/signadot/cli/internal/print"
	usageclient "github.com/signadot/go-sdk/client/usage"
	"github.com/signadot/go-sdk/transport"
	"github.com/spf13/cobra"
)

func newUsage(sub *config.Subscription) *cobra.Command {
	cfg := &config.SubscriptionUsage{Subscription: sub}

	cmd := &cobra.Command{
		Use:   "usage",
		Short: "Show plan quota and limit usage",
		Long: `Show how much of each plan quota and limit the org has used, the same
numbers the Billing page and enforcement see.

Quotas (monthlySandboxes, monthlyJobs, monthlyTestInvocations) count activity in
the current UTC calendar month and reset at the window end; limits (numClusters,
numResourcePlugins, concurrentDevboxes) count what exists right now.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runUsage(cfg, cmd.OutOrStdout())
		},
	}

	cfg.AddFlags(cmd)

	return cmd
}

func runUsage(cfg *config.SubscriptionUsage, out io.Writer) error {
	if err := cfg.InitAPIConfig(); err != nil {
		return err
	}

	// A past month reads the closed-month history endpoint (/usage/history);
	// with no --month we report the live current-month usage (/usage).
	if cfg.Month != "" {
		if err := validateClosedMonth(cfg.Month); err != nil {
			return err
		}
		return runUsageHistory(cfg, out)
	}

	params := usageclient.NewGetUsageParams().WithOrgName(cfg.Org)
	if len(cfg.IDs) > 0 {
		params = params.WithID(cfg.IDs)
	}

	resp, err := cfg.Client.Usage.GetUsage(params, nil)
	if err != nil {
		return apiErrorMessage(err)
	}

	switch cfg.OutputFormat {
	case config.OutputFormatDefault:
		return printUsageTable(out, resp.Payload)
	case config.OutputFormatJSON:
		return print.RawJSON(out, toJSONUsage(resp.Payload))
	case config.OutputFormatYAML:
		return print.RawYAML(out, toJSONUsage(resp.Payload))
	default:
		return fmt.Errorf("unsupported output format: %q", cfg.OutputFormat)
	}
}

// validateClosedMonth rejects a --month that is the current or a future UTC
// month, client-side, with CLI-oriented wording (the server's error cites the
// HTTP endpoint, which is meaningless to a CLI user).
func validateClosedMonth(month string) error {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return fmt.Errorf("--month must be a UTC month as YYYY-MM, got %q", month)
	}
	now := time.Now().UTC()
	current := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if !t.Before(current) {
		return fmt.Errorf("--month %q must be a closed past month; omit --month to see the current month", month)
	}
	return nil
}

// apiErrorMessage unwraps the go-sdk's "<HTTP status>: <server message>"
// wrapping to the server message alone, so e.g. an unknown --id surfaces the
// server's "unknown usage id ...; one of: ..." without a leaking
// "400 Bad Request:" prefix. Non-API errors (transport, timeouts) pass through.
func apiErrorMessage(err error) error {
	var apiErr *transport.APIError
	if errors.As(err, &apiErr) && apiErr.Error() != "" {
		return errors.New(apiErr.Error())
	}
	return err
}

func runUsageHistory(cfg *config.SubscriptionUsage, out io.Writer) error {
	params := usageclient.NewGetUsageHistoryParams().
		WithOrgName(cfg.Org).
		WithMonth(cfg.Month)
	if len(cfg.IDs) > 0 {
		params = params.WithID(cfg.IDs)
	}

	resp, err := cfg.Client.Usage.GetUsageHistory(params, nil)
	if err != nil {
		return apiErrorMessage(err)
	}

	switch cfg.OutputFormat {
	case config.OutputFormatDefault:
		return printUsageHistoryTable(out, resp.Payload)
	case config.OutputFormatJSON:
		return print.RawJSON(out, toJSONUsageHistory(resp.Payload))
	case config.OutputFormatYAML:
		return print.RawYAML(out, toJSONUsageHistory(resp.Payload))
	default:
		return fmt.Errorf("unsupported output format: %q", cfg.OutputFormat)
	}
}

package jobs

import (
	"fmt"
	"io"

	"github.com/signadot/cli/internal/config"
	"github.com/signadot/cli/internal/print"
	"github.com/signadot/go-sdk/client/jobs"
	"github.com/signadot/go-sdk/models"
	"github.com/spf13/cobra"
)

func newList(job *config.Job) *cobra.Command {
	cfg := &config.JobList{Job: job}

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List jobs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return list(cfg, cmd.OutOrStdout())
		},
	}

	cfg.AddFlags(cmd)

	return cmd
}

func list(cfg *config.JobList, out io.Writer) error {
	if err := cfg.InitAPIConfig(); err != nil {
		return err
	}
	// The v2 list endpoint returns a paginated {items,nextCursor,hasMore}
	// envelope (the go-sdk transport sends signadot-api-opt-in: pagination on
	// every request). --limit alone
	// controls fetching: default 500 (the old server-side cap), requested as a
	// single page (server max 500) so the common case is one request; --limit 0
	// walks every page, which can be very slow on a large org. --all only
	// selects which phases the table shows, not how much is fetched.
	const maxPageSize = int64(500)
	limit := cfg.Limit
	if limit < 0 {
		return fmt.Errorf("--limit must be 0 (no limit) or positive")
	}
	unbounded := limit == 0
	pageSize := maxPageSize
	if !unbounded && int64(limit) < pageSize {
		pageSize = int64(limit)
	}

	items := []*models.Job{}
	var cursor *string
	for {
		params := jobs.NewListJobsParams().WithOrgName(cfg.Org).WithPageSize(&pageSize)
		if cursor != nil {
			params = params.WithCursor(cursor)
		}
		resp, err := cfg.Client.Jobs.ListJobs(params, nil)
		if err != nil {
			return err
		}
		items = append(items, resp.Payload.Items...)
		if !unbounded && len(items) >= limit {
			items = items[:limit]
			break
		}
		if !resp.Payload.HasMore || resp.Payload.NextCursor == "" {
			break
		}
		next := resp.Payload.NextCursor
		cursor = &next
	}

	switch cfg.OutputFormat {
	case config.OutputFormatDefault:
		return printJobTable(cfg, out, items)
	case config.OutputFormatJSON:
		return print.RawJSON(out, items)
	case config.OutputFormatYAML:
		return print.RawYAML(out, items)
	default:
		return fmt.Errorf("unsupported output format: %q", cfg.OutputFormat)
	}
}

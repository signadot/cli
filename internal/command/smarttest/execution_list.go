package smarttest

import (
	"errors"
	"fmt"
	"io"

	"github.com/signadot/cli/internal/config"
	"github.com/signadot/cli/internal/print"
	"github.com/signadot/go-sdk/client/test_executions"
	"github.com/signadot/go-sdk/models"
	"github.com/spf13/cobra"
)

func newXList(tConfig *config.SmartTestExec) *cobra.Command {
	cfg := &config.SmartTestExecList{
		SmartTestExec: tConfig,
	}
	cmd := &cobra.Command{
		Use:   "list [filter-opts]",
		Short: "List test executions",
		RunE: func(cmd *cobra.Command, args []string) error {
			return xList(cfg, cmd.OutOrStdout(), cmd.ErrOrStderr(), args)
		},
	}
	cfg.AddFlags(cmd)
	return cmd
}

func xList(cfg *config.SmartTestExecList, wOut, wErr io.Writer, args []string) error {
	if err := cfg.InitAPIConfig(); err != nil {
		return err
	}
	// Bound the walk to --limit (default 200, the old cap): newest-first, a
	// single 200-item page by default, and stop once the limit is reached.
	// --limit 0 walks the org's whole execution history (can be very slow).
	const maxPageSize = int64(200)
	limit := cfg.Limit
	if limit < 0 {
		return fmt.Errorf("--limit must be 0 (no limit) or positive")
	}
	unbounded := limit == 0
	pageSize := maxPageSize
	if !unbounded && int64(limit) < pageSize {
		pageSize = int64(limit)
	}
	orderDir := "desc"

	params := test_executions.NewQueryTestExecutionsParams().
		WithOrgName(cfg.Org).
		WithPageSize(&pageSize).
		WithOrderDir(&orderDir)
	if cfg.RunID != "" {
		params.WithRunID(&cfg.RunID)
	}
	if cfg.TestName != "" {
		params.WithTestName(&cfg.TestName)
	}
	if cfg.Sandbox != "" {
		params.WithTargetSandbox(&cfg.Sandbox)
	}
	if cfg.Repo != "" {
		params.WithRepo(&cfg.Repo)
	}
	if cfg.RepoPath != "" {
		params.WithRepoPath(&cfg.RepoPath)
	}
	if cfg.RepoCommitSHA != "" {
		params.WithRepoCommitSHA(&cfg.RepoCommitSHA)
	}
	if cfg.ExecutionPhase != "" {
		params.WithExecutionPhase(&cfg.ExecutionPhase)
	}
	if len(cfg.Labels) > 0 {
		params.WithLabel(cfg.Labels.ToQueryFilter())
	}
	// The query endpoint returns a paginated {items,nextCursor,hasMore}
	// envelope (the go-sdk transport sends signadot-api-opt-in: pagination on
	// every request); page through up to the limit set above.
	var txs []*models.TestExecution
	var cursor *string
	for {
		if cursor != nil {
			params = params.WithCursor(cursor)
		}
		result, err := cfg.Client.TestExecutions.QueryTestExecutions(params, nil)
		if err != nil {
			return err
		}
		if !result.IsSuccess() {
			return errors.New(result.Error())
		}
		txs = append(txs, result.Payload.Items...)
		if !unbounded && len(txs) >= limit {
			txs = txs[:limit]
			break
		}
		if !result.Payload.HasMore || result.Payload.NextCursor == "" {
			break
		}
		next := result.Payload.NextCursor
		cursor = &next
	}
	switch cfg.OutputFormat {
	case config.OutputFormatDefault:
		return printTestExecutionsTable(wOut, txs)
	case config.OutputFormatJSON:
		return print.RawJSON(wOut, wrapExecutions(txs))
	case config.OutputFormatYAML:
		return print.RawYAML(wOut, wrapExecutions(txs))
	default:
		return fmt.Errorf("unsupported output format: %q", cfg.OutputFormat)
	}
}

// execListItem preserves the historical {"execution": {...}} wrapper for
// -o json/yaml output, so scripts using `.[].execution.id` keep working. Only
// the per-item "cursor" is dropped: the API no longer returns it and the CLI
// never accepted it back.
type execListItem struct {
	Execution *models.TestExecution `json:"execution"`
}

func wrapExecutions(txs []*models.TestExecution) []execListItem {
	items := make([]execListItem, len(txs))
	for i, tx := range txs {
		items[i] = execListItem{Execution: tx}
	}
	return items
}

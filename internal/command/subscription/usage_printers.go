package subscription

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/signadot/cli/internal/sdtab"
	"github.com/signadot/go-sdk/models"
)

// --- current-month usage (/usage) ---

type usageRow struct {
	Name    string `sdtab:"NAME"`
	Kind    string `sdtab:"KIND"`
	Used    string `sdtab:"USED"`
	Cap     string `sdtab:"CAP"`
	Percent string `sdtab:"%USED"`
	Resets  string `sdtab:"RESETS"`
}

func printUsageTable(out io.Writer, resp *models.UsageResponse) error {
	t := sdtab.New[usageRow](out)
	t.AddHeader()
	for _, it := range resp.Items {
		t.AddRow(usageRow{
			Name:    usageName(it.DisplayName, it.ID),
			Kind:    string(it.Kind),
			Used:    usedCell(it.Used, it.UsedBreakdown),
			Cap:     capCell(it),
			Percent: percentCell(it.PercentUsed),
			Resets:  windowEnd(it.Window),
		})
	}
	return t.Flush()
}

// capCell shows the cap, or "unlimited" when the plan sets no cap. When add-ons
// raise the cap it is expanded as "total (base+additional)" so the make-up is
// visible; a zero cap means the plan does not include this item.
func capCell(it *models.UsageItem) string {
	if it.Unlimited {
		return "unlimited"
	}
	if it.Cap == nil {
		return "-"
	}
	if it.Base != nil && it.Additional != nil && *it.Additional != 0 {
		return fmt.Sprintf("%d (%d+%d)", *it.Cap, *it.Base, *it.Additional)
	}
	return strconv.FormatInt(*it.Cap, 10)
}

// --- closed-month usage history (/usage/history) ---
// History items carry usage only: no cap/base/remaining/percentUsed.

type usageHistoryRow struct {
	Name string `sdtab:"NAME"`
	Used string `sdtab:"USED"`
}

func printUsageHistoryTable(out io.Writer, resp *models.UsageHistoryResponse) error {
	if resp.Month != "" {
		fmt.Fprintf(out, "Usage for %s (closed month)\n\n", resp.Month)
	}
	t := sdtab.New[usageHistoryRow](out)
	t.AddHeader()
	for _, it := range resp.Items {
		t.AddRow(usageHistoryRow{
			Name: usageName(it.DisplayName, it.ID),
			Used: usedCell(it.Used, it.UsedBreakdown),
		})
	}
	return t.Flush()
}

// --- shared cell helpers ---

// usageName prefers the human display name, falling back to the stable id so a
// row is never blank.
func usageName(displayName, id string) string {
	if displayName != "" {
		return displayName
	}
	return id
}

// usedCell renders the used count, appending a compact breakdown when present,
// e.g. "5 (testCount=3, jobCount=2)".
func usedCell(used int64, breakdown []*models.UsageUsedBreakdownEntry) string {
	s := strconv.FormatInt(used, 10)
	if suffix := breakdownSuffix(breakdown); suffix != "" {
		s += " " + suffix
	}
	return s
}

func breakdownSuffix(breakdown []*models.UsageUsedBreakdownEntry) string {
	parts := make([]string, 0, len(breakdown))
	for _, e := range breakdown {
		if e == nil {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%d", e.ID, e.Value))
	}
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// percentCell is blank when there is no cap to measure against (unlimited, or a
// cap of 0), so the column never shows a misleading +Inf% or 0%.
func percentCell(pct *float64) string {
	if pct == nil {
		return ""
	}
	return strconv.FormatFloat(*pct, 'f', -1, 64) + "%"
}

// windowEnd shows when a quota's window resets; limits have no window.
func windowEnd(w *models.UsageWindow) string {
	if w == nil {
		return ""
	}
	return w.End
}

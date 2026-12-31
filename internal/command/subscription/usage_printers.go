package subscription

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/signadot/go-sdk/models"
)

// CLI-owned output types.
//
// The go-sdk models are generated with `omitempty` on every field, so a `-o
// json` built from them silently drops `used: 0`, a breakdown `value: 0`, and
// the explicit `null`s the API sends for cap/base/window on unlimited items —
// scripts can't then tell "zero" from "missing". These structs mirror the API
// response faithfully: scalars are always emitted, nullable fields are pointers
// without `omitempty`, and `usedBreakdown` is omitted only when the API omits
// it (never rendered as `null`/`[]`).

type jsonUsage struct {
	AsOf  string     `json:"asOf"`
	Items []jsonItem `json:"items"`
}

type jsonItem struct {
	ID            string          `json:"id"`
	DisplayName   string          `json:"displayName"`
	Kind          string          `json:"kind"`
	Window        *jsonWindow     `json:"window"`
	Unlimited     bool            `json:"unlimited"`
	Cap           *int64          `json:"cap"`
	Base          *int64          `json:"base"`
	Additional    *int64          `json:"additional"`
	Used          int64           `json:"used"`
	Remaining     *int64          `json:"remaining"`
	PercentUsed   *float64        `json:"percentUsed"`
	UsedBreakdown []jsonBreakdown `json:"usedBreakdown,omitempty"`
}

type jsonWindow struct {
	Period string `json:"period"`
	Start  string `json:"start"`
	End    string `json:"end"`
}

type jsonBreakdown struct {
	ID    string `json:"id"`
	Value int64  `json:"value"`
}

type jsonHistory struct {
	Month string            `json:"month"`
	AsOf  string            `json:"asOf"`
	Items []jsonHistoryItem `json:"items"`
}

type jsonHistoryItem struct {
	ID            string          `json:"id"`
	DisplayName   string          `json:"displayName"`
	Window        *jsonWindow     `json:"window"`
	Used          int64           `json:"used"`
	UsedBreakdown []jsonBreakdown `json:"usedBreakdown,omitempty"`
}

func toJSONUsage(r *models.UsageResponse) jsonUsage {
	out := jsonUsage{AsOf: r.AsOf, Items: make([]jsonItem, 0, len(r.Items))}
	for _, it := range r.Items {
		if it == nil {
			continue
		}
		out.Items = append(out.Items, jsonItem{
			ID:            it.ID,
			DisplayName:   it.DisplayName,
			Kind:          string(it.Kind),
			Window:        toJSONWindow(it.Window),
			Unlimited:     it.Unlimited,
			Cap:           it.Cap,
			Base:          it.Base,
			Additional:    it.Additional,
			Used:          it.Used,
			Remaining:     it.Remaining,
			PercentUsed:   it.PercentUsed,
			UsedBreakdown: toJSONBreakdown(it.UsedBreakdown),
		})
	}
	return out
}

func toJSONUsageHistory(r *models.UsageHistoryResponse) jsonHistory {
	out := jsonHistory{Month: r.Month, AsOf: r.AsOf, Items: make([]jsonHistoryItem, 0, len(r.Items))}
	for _, it := range r.Items {
		if it == nil {
			continue
		}
		out.Items = append(out.Items, jsonHistoryItem{
			ID:            it.ID,
			DisplayName:   it.DisplayName,
			Window:        toJSONWindow(it.Window),
			Used:          it.Used,
			UsedBreakdown: toJSONBreakdown(it.UsedBreakdown),
		})
	}
	return out
}

func toJSONWindow(w *models.UsageWindow) *jsonWindow {
	if w == nil {
		return nil
	}
	return &jsonWindow{Period: w.Period, Start: w.Start, End: w.End}
}

// toJSONBreakdown returns nil (so the field is omitted) when the API carried no
// breakdown, preserving a zero-valued entry otherwise.
func toJSONBreakdown(bs []*models.UsageUsedBreakdownEntry) []jsonBreakdown {
	if len(bs) == 0 {
		return nil
	}
	out := make([]jsonBreakdown, 0, len(bs))
	for _, b := range bs {
		if b == nil {
			continue
		}
		out = append(out, jsonBreakdown{ID: b.ID, Value: b.Value})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// --- current-month usage table (/usage): two sections, quotas then limits ---

func printUsageTable(out io.Writer, resp *models.UsageResponse) error {
	var quotas, limits []*models.UsageItem
	for _, it := range resp.Items {
		if it == nil {
			continue
		}
		if it.Kind == models.UsageKindLimit {
			limits = append(limits, it)
		} else {
			quotas = append(quotas, it)
		}
	}

	if len(quotas) == 0 && len(limits) == 0 {
		fmt.Fprintln(out, "No matching usage items.")
		return nil
	}

	if len(quotas) > 0 {
		fmt.Fprintf(out, "Quotas%s\n\n", resetSuffix(firstWindowEnd(quotas)))
		tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		io.WriteString(tw, "NAME\tUSED\tCAP\t%USED\tBASE\tADDONS\n")
		for _, it := range quotas {
			writeUsageRow(tw, it)
		}
		tw.Flush()
	}

	if len(limits) > 0 {
		if len(quotas) > 0 {
			fmt.Fprintln(out)
		}
		fmt.Fprint(out, "Limits (enforced continuously, no reset)\n\n")
		tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		io.WriteString(tw, "NAME\tUSED\tCAP\t%USED\tBASE\tADDONS\n")
		for _, it := range limits {
			writeUsageRow(tw, it)
		}
		tw.Flush()
	}

	return nil
}

// writeUsageRow prints one quota or limit row. Quotas and limits share the same
// columns (NAME/USED/CAP/%USED/BASE/ADDONS) and the same nil/unlimited cap
// rendering, so the two sections line up and never disagree on what "no cap"
// looks like.
func writeUsageRow(tw io.Writer, it *models.UsageItem) {
	fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
		usageName(it.DisplayName, it.ID),
		comma(it.Used),
		capCell(it),
		percentCell(it.PercentUsed),
		ptrComma(it.Base),
		ptrComma(it.Additional),
	)
	writeBreakdownRows(tw, it.UsedBreakdown, 6)
}

// --- closed-month usage history (/usage/history): usage only ---

func printUsageHistoryTable(out io.Writer, resp *models.UsageHistoryResponse) error {
	if len(resp.Items) == 0 {
		fmt.Fprintln(out, "No matching usage items.")
		return nil
	}
	if resp.Month != "" {
		fmt.Fprintf(out, "Usage for %s (closed month)\n\n", resp.Month)
	}
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, "NAME\tUSED")
	for _, it := range resp.Items {
		if it == nil {
			continue
		}
		fmt.Fprintf(tw, "%s\t%s\n", usageName(it.DisplayName, it.ID), comma(it.Used))
		writeBreakdownRows(tw, it.UsedBreakdown, 2)
	}
	return tw.Flush()
}

// --- cell helpers ---

func usageName(displayName, id string) string {
	if displayName != "" {
		return displayName
	}
	return id
}

// capCell is the cap for any usage row. A quota and a limit render a missing
// cap the same way: an explicit Unlimited flag, or no cap at all, both show
// "unlimited" (the API sends a null cap precisely when the item is uncapped).
func capCell(it *models.UsageItem) string {
	if it.Unlimited || it.Cap == nil {
		return "unlimited"
	}
	return comma(*it.Cap)
}

// writeBreakdownRows prints indented sub-rows for a used breakdown, but only
// when more than one part is non-zero (so a single-source total stays on one
// line). cols is the number of table columns, so the trailing tabs line up.
func writeBreakdownRows(tw io.Writer, breakdown []*models.UsageUsedBreakdownEntry, cols int) {
	nonZero := 0
	for _, e := range breakdown {
		if e != nil && e.Value != 0 {
			nonZero++
		}
	}
	if nonZero < 2 {
		return
	}
	trailing := strings.Repeat("\t", cols-2)
	for _, e := range breakdown {
		if e == nil {
			continue
		}
		fmt.Fprintf(tw, "  %s\t%s%s\n", breakdownLabel(e.ID), comma(e.Value), trailing)
	}
}

func breakdownLabel(id string) string {
	switch id {
	case "testCount":
		return "tests"
	case "jobCount":
		return "jobs"
	case "devboxCount":
		return "devboxes"
	case "legacyDevboxCount":
		return "legacy devboxes"
	default:
		return id
	}
}

// percentCell is blank when there is no cap to measure against.
func percentCell(pct *float64) string {
	if pct == nil {
		return ""
	}
	return strconv.FormatFloat(*pct, 'f', -1, 64) + "%"
}

// ptrComma renders a *int64 with thousands separators, or "-" when nil.
func ptrComma(n *int64) string {
	if n == nil {
		return "-"
	}
	return comma(*n)
}

func firstWindowEnd(items []*models.UsageItem) string {
	for _, it := range items {
		if it != nil && it.Window != nil && it.Window.End != "" {
			return it.Window.End
		}
	}
	return ""
}

// resetSuffix turns a window end into " (reset 2027-01-01 00:00 UTC, in 14
// days)", or "" when there is no window end.
func resetSuffix(end string) string {
	if end == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, end)
	if err != nil {
		return fmt.Sprintf(" (reset %s)", end)
	}
	return fmt.Sprintf(" (reset %s%s)", t.UTC().Format("2006-01-02 15:04 MST"), relFuture(t))
}

func relFuture(t time.Time) string {
	d := time.Until(t)
	if d <= 0 {
		return ""
	}
	if days := int(d.Hours() / 24); days >= 1 {
		return fmt.Sprintf(", in %d %s", days, plural(days, "day"))
	}
	hours := int(d.Hours())
	if hours < 1 {
		hours = 1
	}
	return fmt.Sprintf(", in %d %s", hours, plural(hours, "hour"))
}

func plural(n int, unit string) string {
	if n == 1 {
		return unit
	}
	return unit + "s"
}

// comma formats an integer with thousands separators (table display only;
// JSON/YAML stay raw).
func comma(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(s[i])
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

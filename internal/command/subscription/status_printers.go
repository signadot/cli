package subscription

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/docker/go-units"
	"github.com/signadot/go-sdk/models"
)

// CLI-owned output type mirroring the subscription API response. The SDK model
// is omitempty on the scalars, so a disabled feature would lose "enabled":
// false — jsonFeature below forces those through. Presence matches the API:
// features is omitted when empty, and trial is omitted when absent (the API
// sends no key rather than null).
type jsonSubscription struct {
	Plan     *jsonPlan        `json:"plan"`
	Features []jsonFeature    `json:"features,omitempty"`
	Trial    *jsonTrialStatus `json:"trial,omitempty"`
}

type jsonPlan struct {
	Name    string `json:"name"`
	Version int64  `json:"version"`
}

type jsonFeature struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Enabled     bool   `json:"enabled"`
}

type jsonTrialStatus struct {
	EndsAt string `json:"endsAt"`
}

func toJSONSubscription(sub *models.BillingSubscriptionInfo) jsonSubscription {
	out := jsonSubscription{Features: make([]jsonFeature, 0, len(sub.Features))}
	if sub.Plan != nil {
		out.Plan = &jsonPlan{Name: sub.Plan.Name, Version: sub.Plan.Version}
	}
	if sub.Trial != nil {
		out.Trial = &jsonTrialStatus{EndsAt: sub.Trial.EndsAt}
	}
	for _, f := range sub.Features {
		if f == nil {
			continue
		}
		out.Features = append(out.Features, jsonFeature{ID: f.ID, DisplayName: f.DisplayName, Enabled: f.Enabled})
	}
	return out
}

func printSubscriptionDetails(out io.Writer, sub *models.BillingSubscriptionInfo) error {
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)

	fmt.Fprintf(tw, "Plan:\t%s\n", planName(sub.Plan))
	if sub.Trial != nil && sub.Trial.EndsAt != "" {
		fmt.Fprintf(tw, "Trial ends:\t%s\n", formatTrialEnd(sub.Trial.EndsAt))
	}
	if feats := enabledFeatures(sub.Features); feats != "" {
		fmt.Fprintf(tw, "Features:\t%s\n", feats)
	}

	return tw.Flush()
}

// formatTrialEnd renders a trial end date with a relative hint. Unlike the
// shared utils.FormatTimestamp, it handles future dates: the trial end is in
// the future, where time.Since would be negative and print "(... ago)".
func formatTrialEnd(ts string) string {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return ts
	}
	local := t.Local().Format(time.RFC1123)
	d := time.Until(t)
	if d > 0 {
		return fmt.Sprintf("%s (in %s)", local, units.HumanDuration(d))
	}
	return fmt.Sprintf("%s (ended %s ago)", local, units.HumanDuration(-d))
}

// planName renders the plan as "name (vN)", falling back cleanly when the plan
// or its version is absent.
func planName(plan *models.BillingSubscriptionInfoPlan) string {
	if plan == nil || plan.Name == "" {
		return "-"
	}
	if plan.Version != 0 {
		return fmt.Sprintf("%s (v%d)", plan.Name, plan.Version)
	}
	return plan.Name
}

// enabledFeatures lists the display names of the features that are turned on.
func enabledFeatures(features []*models.BillingSubscriptionFeature) string {
	names := make([]string, 0, len(features))
	for _, f := range features {
		if f == nil || !f.Enabled {
			continue
		}
		name := f.DisplayName
		if name == "" {
			name = f.ID
		}
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

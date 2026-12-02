package subscription

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/signadot/cli/internal/utils"
	"github.com/signadot/go-sdk/models"
)

func printSubscriptionDetails(out io.Writer, sub *models.BillingSubscriptionInfo) error {
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)

	fmt.Fprintf(tw, "Plan:\t%s\n", planName(sub.Plan))
	if sub.Trial != nil && sub.Trial.EndsAt != "" {
		fmt.Fprintf(tw, "Trial ends:\t%s\n", utils.FormatTimestamp(sub.Trial.EndsAt))
	}
	if feats := enabledFeatures(sub.Features); feats != "" {
		fmt.Fprintf(tw, "Features:\t%s\n", feats)
	}

	return tw.Flush()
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

package config

import (
	"github.com/spf13/cobra"
)

type Subscription struct {
	*API
}

type SubscriptionStatus struct {
	*Subscription
}

type SubscriptionUsage struct {
	*Subscription

	// Flags
	IDs   []string
	Month string
}

func (c *SubscriptionUsage) AddFlags(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&c.IDs, "id", nil,
		"only return these quota or limit ids, e.g. --id monthlySandboxes --id numClusters (repeatable)")
	cmd.Flags().StringVar(&c.Month, "month", "",
		"read a closed past UTC month as YYYY-MM from usage history; default is the live current month")
}

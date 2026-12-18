package subscription

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/signadot/go-sdk/models"
)

func i64(v int64) *int64     { return &v }
func f64(v float64) *float64 { return &v }

// zeros, false, and explicit nulls must survive into -o json (the SDK models
// are omitempty, which is what dropped them before).
func TestToJSONUsagePreservesZerosAndNulls(t *testing.T) {
	resp := &models.UsageResponse{
		AsOf: "2026-12-17T18:00:00Z",
		Items: []*models.UsageItem{
			{ // quota, zero usage, no breakdown
				ID: "monthlyJobs", DisplayName: "Jobs", Kind: models.UsageKindQuota,
				Window: &models.UsageWindow{Period: "month", Start: "s", End: "e"},
				Cap:    i64(8000), Base: i64(5000), Additional: i64(3000),
				Used: 0, Remaining: i64(8000), PercentUsed: f64(0),
			},
			{ // unlimited limit, null cap-derived fields + null window
				ID: "numClusters", DisplayName: "Clusters", Kind: models.UsageKindLimit,
				Unlimited: true, Used: 26,
			},
			{ // breakdown with a zero-valued entry
				ID: "concurrentDevboxes", DisplayName: "Concurrent Devboxes", Kind: models.UsageKindLimit,
				Unlimited: true, Used: 1,
				UsedBreakdown: []*models.UsageUsedBreakdownEntry{
					{ID: "devboxCount", Value: 1}, {ID: "legacyDevboxCount", Value: 0},
				},
			},
		},
	}
	b, err := json.Marshal(toJSONUsage(resp))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`"used":0`, `"cap":null`, `"base":null`, `"additional":null`, `"window":null`, `"remaining":null`, `"percentUsed":null`, `"value":0`} {
		if !strings.Contains(s, want) {
			t.Errorf("json missing %s\n%s", want, s)
		}
	}
	var parsed jsonUsage
	if err := json.Unmarshal(b, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Items[0].UsedBreakdown != nil {
		t.Error("item without breakdown should omit usedBreakdown")
	}
	if len(parsed.Items[2].UsedBreakdown) != 2 {
		t.Errorf("devboxes breakdown should have 2 entries, got %d", len(parsed.Items[2].UsedBreakdown))
	}
}

func TestPrintUsageTableTwoSections(t *testing.T) {
	end := "2999-01-01T00:00:00Z"
	resp := &models.UsageResponse{Items: []*models.UsageItem{
		{ID: "monthlySandboxes", DisplayName: "Sandboxes", Kind: models.UsageKindQuota,
			Window: &models.UsageWindow{End: end}, Cap: i64(26000), Base: i64(1000), Additional: i64(25000), Used: 11111, PercentUsed: f64(42.7)},
		{ID: "monthlyTestInvocations", DisplayName: "Test Invocations", Kind: models.UsageKindQuota,
			Window: &models.UsageWindow{End: end}, Cap: i64(1000), Base: i64(1000), Additional: i64(0), Used: 812, PercentUsed: f64(81.2),
			UsedBreakdown: []*models.UsageUsedBreakdownEntry{{ID: "testCount", Value: 601}, {ID: "jobCount", Value: 211}}},
		{ID: "numClusters", DisplayName: "Clusters", Kind: models.UsageKindLimit, Unlimited: true, Used: 26},
	}}
	var buf bytes.Buffer
	if err := printUsageTable(&buf, resp); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"Quotas (reset 2999-01-01 00:00 UTC", "Limits (enforced continuously, no reset)",
		"BASE", "ADDONS", "11,111", "26,000", "42.7%", "1,000", "25,000",
		"tests", "601", "jobs", "211", "Clusters", "unlimited",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("table missing %q\n%s", want, out)
		}
	}
	// the Clusters limit has no breakdown and must not render indented rows
	if strings.Contains(out, "devboxCount") {
		t.Errorf("unexpected breakdown id in output\n%s", out)
	}
}

// A capped limit renders the same columns as a quota (USED/CAP/%USED/BASE/
// ADDONS) — not just NAME/USED/CAP — so a limit with add-ons shows its split.
func TestPrintUsageTableLimitWithCap(t *testing.T) {
	resp := &models.UsageResponse{Items: []*models.UsageItem{
		{ID: "concurrentDevboxes", DisplayName: "Concurrent Devboxes", Kind: models.UsageKindLimit,
			Cap: i64(60), Base: i64(50), Additional: i64(10), Used: 24, PercentUsed: f64(40)},
	}}
	var buf bytes.Buffer
	if err := printUsageTable(&buf, resp); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"Limits (enforced continuously, no reset)",
		"NAME", "USED", "CAP", "%USED", "BASE", "ADDONS",
		"Concurrent Devboxes", "24", "60", "40%", "50", "10",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("capped-limit table missing %q\n%s", want, out)
		}
	}
}

// An --id filter that matches nothing prints a friendly line instead of empty
// output (and exit 0), for both the current-month and closed-month tables.
func TestPrintUsageTableNoMatchingItems(t *testing.T) {
	var buf bytes.Buffer
	if err := printUsageTable(&buf, &models.UsageResponse{}); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "No matching usage items.") {
		t.Errorf("empty usage should print a no-match line, got %q", out)
	}
	buf.Reset()
	if err := printUsageHistoryTable(&buf, &models.UsageHistoryResponse{Month: "2026-01"}); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "No matching usage items.") {
		t.Errorf("empty history should print a no-match line, got %q", out)
	}
}

// a breakdown with a single non-zero part collapses to the total (no sub-rows).
func TestBreakdownRowsSuppressedForSingleSource(t *testing.T) {
	resp := &models.UsageResponse{Items: []*models.UsageItem{
		{ID: "concurrentDevboxes", DisplayName: "Concurrent Devboxes", Kind: models.UsageKindLimit, Unlimited: true, Used: 1,
			UsedBreakdown: []*models.UsageUsedBreakdownEntry{{ID: "devboxCount", Value: 1}, {ID: "legacyDevboxCount", Value: 0}}},
	}}
	var buf bytes.Buffer
	if err := printUsageTable(&buf, resp); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); strings.Contains(out, "devboxes") && strings.Count(out, "\n") > 3 {
		t.Errorf("single-source breakdown should not add indented rows\n%s", out)
	}
}

func TestToJSONSubscriptionPreservesDisabledFeatureAndOmitsTrial(t *testing.T) {
	sub := &models.BillingSubscriptionInfo{
		Plan: &models.BillingSubscriptionInfoPlan{Name: "enterprise", Version: 16},
		Features: []*models.BillingSubscriptionFeature{
			{ID: "sso", DisplayName: "Single Sign-On", Enabled: true},
			{ID: "scim", DisplayName: "Directory Sync", Enabled: false},
		},
	}
	b, _ := json.Marshal(toJSONSubscription(sub))
	s := string(b)
	if !strings.Contains(s, `"enabled":false`) {
		t.Errorf("disabled feature lost enabled:false\n%s", s)
	}
	// Match the API, which omits the "trial" key when there's no trial rather
	// than emitting "trial": null.
	if strings.Contains(s, `"trial"`) {
		t.Errorf("absent trial should be omitted, not serialized\n%s", s)
	}
}

func TestToJSONSubscriptionIncludesTrialWhenPresent(t *testing.T) {
	sub := &models.BillingSubscriptionInfo{
		Plan:  &models.BillingSubscriptionInfoPlan{Name: "team", Version: 3},
		Trial: &models.SubscriptionsTrial{EndsAt: "2026-12-26T10:06:35Z"},
	}
	b, _ := json.Marshal(toJSONSubscription(sub))
	s := string(b)
	if !strings.Contains(s, `"endsAt":"2026-12-26T10:06:35Z"`) {
		t.Errorf("present trial should be serialized\n%s", s)
	}
}

func TestFormatTrialEnd(t *testing.T) {
	now := time.Now()
	future := now.Add(9 * 24 * time.Hour).Format(time.RFC3339)
	past := now.Add(-48 * time.Hour).Format(time.RFC3339)

	if got := formatTrialEnd(future); !strings.Contains(got, "(in ") {
		t.Errorf("future trial end should read \"(in ...)\": %q", got)
	}
	if got := formatTrialEnd(past); !strings.Contains(got, "(ended ") || !strings.Contains(got, "ago)") {
		t.Errorf("past trial end should read \"(ended ... ago)\": %q", got)
	}
	if got := formatTrialEnd("not-a-timestamp"); got != "not-a-timestamp" {
		t.Errorf("unparseable timestamp should be returned as-is, got %q", got)
	}
}

func TestValidateClosedMonth(t *testing.T) {
	if err := validateClosedMonth("2019-01"); err != nil {
		t.Errorf("past month should be valid: %v", err)
	}
	cur := time.Now().UTC().Format("2006-01")
	if err := validateClosedMonth(cur); err == nil {
		t.Error("current month should be rejected")
	} else if strings.Contains(err.Error(), "GET /") {
		t.Errorf("error should be CLI-friendly, not cite the HTTP endpoint: %v", err)
	}
	if err := validateClosedMonth("nonsense"); err == nil {
		t.Error("malformed month should error")
	}
}

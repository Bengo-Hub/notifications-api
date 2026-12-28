package main

import (
	"encoding/json"
	"testing"
)

// The payloads are the ones treasury-api's budget sweep writes (modules/budgets/scheduler.go).
func budgetPayload(t *testing.T, extra string) map[string]any {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal([]byte(`{"budget_id": "b1", "budget_name": "Shops 2027", "budget_line_id": "l1",
		"line_name": "Town shop", "currency": "KES", "tenant_slug": "demo", `+extra+`}`), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBudgetAlertEmails(t *testing.T) {
	t.Setenv("NOTIFICATIONS_TREASURY_APP_URL", "https://books.example")
	link := "https://books.example/demo/budgets/b1"

	m := treasuryMappings["budget.threshold_crossed"]
	out := renderEmail(t, m.TemplateID, m.DataBuilder(budgetPayload(t,
		`"threshold_pct": 80, "utilisation_pct": 85.5, "planned": "100000.00", "actual": "80000.00", "committed": "5500.00"`), ""))
	mustContain(t, "threshold", out, "Town shop in Shops 2027", "80%", "KES 100,000", "KES 85,500", "KES 14,500", link)

	m = treasuryMappings["budget.sales_behind_target"]
	out = renderEmail(t, m.TemplateID, m.DataBuilder(budgetPayload(t,
		`"month": "2027-01", "reached_pct": 71, "target": "140000.00", "actual": "100000.00"`), ""))
	mustContain(t, "sales", out, "Town shop reached 71%", "January 2027", "KES 140,000", "KES 100,000", link)
}

// One budget sends several alerts. They share the aggregate id, so the key must tell them apart, or
// the second one is dropped as a repeat of the first.
func TestBudgetAlertsHaveTheirOwnKey(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range []struct{ event, extra string }{
		{"budget.threshold_crossed", `"threshold_pct": 80`},
		{"budget.threshold_crossed", `"threshold_pct": 100`},
		{"budget.sales_behind_target", `"month": "2027-01"`},
		{"budget.sales_behind_target", `"month": "2027-02"`},
	} {
		key := treasuryMessageKey(c.event, "b1", budgetPayload(t, c.extra))
		if seen[key] {
			t.Errorf("%s with %s repeats the key %s", c.event, c.extra, key)
		}
		seen[key] = true
	}
}

func TestStaffLinksCarryTheTenant(t *testing.T) {
	t.Setenv("NOTIFICATIONS_TREASURY_APP_URL", "https://books.example")
	for event, want := range map[string]string{
		"tax.deadline_reminder": "https://books.example/demo/tax/calendar",
		"payout.completed":      "https://books.example/demo/settlements",
	} {
		m := treasuryMappings[event]
		mustContain(t, event, renderEmail(t, m.TemplateID, m.DataBuilder(map[string]any{"tenant_slug": "demo"}, "")), want)
	}
}

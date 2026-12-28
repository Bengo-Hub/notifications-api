package main

import (
	"fmt"
	"strconv"
	"time"

	"github.com/bengobox/notifications-api/internal/moneyfmt"
)

// Budget alerts from treasury-api's hourly budget sweep. They go to the tenant's own contact.
const (
	budgetThresholdEvent   = "budget.threshold_crossed"
	salesBehindTargetEvent = "budget.sales_behind_target"
)

// treasuryAdminEvents are for the tenant itself, so without an address in the event they go to the
// tenant's contact email. A customer's event never does.
var treasuryAdminEvents = map[string]bool{
	"payout.completed":      true,
	"tax.deadline_reminder": true,
	budgetThresholdEvent:    true,
	salesBehindTargetEvent:  true,
}

var budgetThresholdMapping = treasuryNotificationMapping{
	TemplateID:   "finance/budget_threshold",
	EmailSubject: "A budget is almost used up",
	DataBuilder: func(payload map[string]any, tenantWebsite string) map[string]any {
		planned, used := payloadAmount(payload, "planned"), payloadAmount(payload, "actual")+payloadAmount(payload, "committed")
		return map[string]any{
			"name":              "there",
			"line_name":         payload["line_name"],
			"budget_name":       payload["budget_name"],
			"threshold_percent": payload["threshold_pct"],
			"budget_amount":     formatMoney(planned, payload["currency"]),
			"spent_amount":      formatMoney(used, payload["currency"]),
			"remaining_amount":  formatMoney(max(planned-used, 0), payload["currency"]),
			"budget_link":       booksLink(payload, tenantWebsite, fmt.Sprintf("/budgets/%v", payload["budget_id"])),
		}
	},
}

var salesBehindTargetMapping = treasuryNotificationMapping{
	TemplateID:   "finance/sales_behind_target",
	EmailSubject: "Sales are behind the target",
	DataBuilder: func(payload map[string]any, tenantWebsite string) map[string]any {
		month, _ := payload["month"].(string)
		if t, err := time.Parse("2006-01", month); err == nil {
			month = t.Format("January 2006")
		}
		return map[string]any{
			"line_name":   payload["line_name"],
			"budget_name": payload["budget_name"],
			"month":       month,
			"reached_pct": payload["reached_pct"],
			"target":      moneyfmt.Format(payloadAmount(payload, "target"), firstNonEmpty(payload["currency"])),
			"sold":        moneyfmt.Format(payloadAmount(payload, "actual"), firstNonEmpty(payload["currency"])),
			"budget_link": booksLink(payload, tenantWebsite, fmt.Sprintf("/budgets/%v", payload["budget_id"])),
		}
	},
}

// budgetAlertKey names one alert. The events all carry the budget as their aggregate, and one budget
// alerts for each line, at each level and in each month.
func budgetAlertKey(eventType string, payload map[string]any) string {
	step := payload["threshold_pct"]
	if eventType == salesBehindTargetEvent {
		step = payload["month"]
	}
	return fmt.Sprintf("treasury-%s-%v-%v", eventType, payload["budget_line_id"], step)
}

// payloadAmount reads a money amount that treasury sends as text ("1200.00").
func payloadAmount(payload map[string]any, key string) float64 {
	s, _ := payload[key].(string)
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

// booksLink is a page of treasury-ui for the event's tenant. Every page there is under the tenant's
// slug, which the consumer adds to the payload.
func booksLink(payload map[string]any, tenantWebsite, path string) string {
	slug, _ := payload["tenant_slug"].(string)
	return serviceURLWithSlug("NOTIFICATIONS_TREASURY_APP_URL", slug, tenantWebsite) + path
}

package occasions

import (
	"encoding/json"
	"sync"
	"time"
)

// Expected dates. The Idd holidays follow the moon, so their date is official only once the Kenya
// Gazette declares it. Until then the occasions page shows the astronomical date as "expected"
// (owner, 15 December 2026). An expected date lives outside the occasion's Rule, and DueSoon and
// the drafter read only the Rule, so nothing is drafted or sent on one. The official date, entered
// in the ERP public holidays or on the occasion, replaces it.

var catalogExpected = sync.OnceValue(func() map[string]map[string]string {
	var entries []catalogEntry
	out := map[string]map[string]string{}
	if err := json.Unmarshal(catalogJSON, &entries); err != nil {
		return out // Seed reports a broken catalogue at startup
	}
	for _, e := range entries {
		if len(e.ExpectedDates) > 0 {
			out[e.Key] = e.ExpectedDates
		}
	}
	return out
})

// withExpectedDate fills ExpectedDate on an occasion that has no confirmed date.
func withExpectedDate(v View, now time.Time, loc *time.Location) View {
	if !v.NeedsDate {
		return v
	}
	d, err := Rule{Type: RuleExplicit, Dates: catalogExpected()[v.Key]}.NextOccurrence(now, loc)
	if err == nil {
		v.ExpectedDate = d.Format("2006-01-02")
	}
	return v
}

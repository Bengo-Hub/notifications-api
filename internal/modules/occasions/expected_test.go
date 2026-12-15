package occasions

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func iddView(key string) View {
	return View{Key: key, Rule: Rule{Type: RuleExplicit, Dates: map[string]string{"2026": "2026-01-01"}}}
}

func TestExpectedDateIsShownOnlyWhileUnconfirmed(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	for key, want := range map[string]string{"idd_ul_fitr": "2027-03-10", "idd_ul_azha": "2027-05-17"} {
		v := withExpectedDate(withNextDate(iddView(key), now, time.UTC), now, time.UTC)
		if v.ExpectedDate != want || !v.NeedsDate || v.NextDate != "" {
			t.Fatalf("%s: expected %q needs=%v next=%q", key, v.ExpectedDate, v.NeedsDate, v.NextDate)
		}
	}

	confirmed := iddView("idd_ul_fitr")
	confirmed.Rule.Dates["2027"] = "2027-03-09"
	v := withExpectedDate(withNextDate(confirmed, now, time.UTC), now, time.UTC)
	if v.ExpectedDate != "" || v.NextDate != "2027-03-09" || v.NeedsDate {
		t.Fatalf("an official date must replace the expected one: %+v", v)
	}

	after := time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC)
	if v := withExpectedDate(withNextDate(iddView("idd_ul_fitr"), after, time.UTC), after, time.UTC); v.ExpectedDate != "" {
		t.Fatalf("a past expected date must not be shown, got %q", v.ExpectedDate)
	}
}

// The planner and "Prepare this year's" take their date from the Rule. An expected date must never
// reach it, so an unconfirmed occasion has no send date even on the expected day itself.
func TestExpectedDateNeverReachesTheSendRule(t *testing.T) {
	var entries []catalogEntry
	if err := json.Unmarshal(catalogJSON, &entries); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		for year, d := range e.ExpectedDates {
			day, err := time.Parse("2006-01-02", d)
			if err != nil || day.Format("2006") != year {
				t.Fatalf("%s: bad expected date %s for %s", e.Key, d, year)
			}
			v := View{Key: e.Key, Rule: RuleFromMap(e.Rule)}
			if _, confirmed := v.Rule.Dates[year]; confirmed {
				continue
			}
			v = withExpectedDate(withNextDate(v, day, time.UTC), day, time.UTC)
			if v.ExpectedDate != d {
				t.Fatalf("%s: shown %q, want %q", e.Key, v.ExpectedDate, d)
			}
			if _, err := v.Rule.NextOccurrence(day, time.UTC); !errors.Is(err, ErrNoDate) {
				t.Fatalf("%s: the send rule has a date from an expected one (err %v)", e.Key, err)
			}
			checked++
		}
	}
	if checked < 2 {
		t.Fatalf("checked %d expected dates, want both Idd holidays", checked)
	}
}

package main

import (
	"testing"
	"time"
)

// The owner email names the date only while a legal version is still to come (hadia-api gives
// owners 14 days' notice of a material change).
func TestUpcomingDate(t *testing.T) {
	now := time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)
	for _, c := range []struct{ name, in, want string }{
		{"two weeks ahead", "2026-12-29T18:00:00Z", "29 December 2026"},
		{"late evening UTC is the next day in Nairobi", "2026-12-29T22:30:00Z", "30 December 2026"},
		{"already in effect", "2026-12-15T17:00:00Z", ""},
		{"missing", "", ""},
		{"unreadable", "29/12/2026", ""},
	} {
		if got := upcomingDate(c.in, now); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestHadiaLegalUpdatedSubject(t *testing.T) {
	subject := hadiaMappings["legal.updated"][0].Subject
	ahead := time.Now().AddDate(0, 0, 14).UTC().Format(time.RFC3339)
	if got := subject(map[string]any{"title": "Terms of service", "effective_at": ahead}); got != "We are updating our terms of service" {
		t.Errorf("upcoming: %q", got)
	}
	if got := subject(map[string]any{"title": "Terms of service"}); got != "We have updated our terms of service" {
		t.Errorf("in effect: %q", got)
	}
}

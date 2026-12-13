package broadcasts

import (
	"strings"
	"testing"
)

// Every starter uses only allowed placeholders, and its gaps are what UnfilledGaps finds.
func TestStartersAndGaps(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range Starters {
		if seen[s.Key] {
			t.Fatalf("duplicate starter %s", s.Key)
		}
		seen[s.Key] = true
		if err := ValidateText(map[string]string{"subject": s.Email.Subject, "body": s.Email.Body, "sms": s.SMS,
			"title": s.Banner.Title, "summary": s.Banner.Summary}); err != nil {
			t.Fatalf("%s: %v", s.Key, err)
		}
		if len(s.SMS) > 160 {
			t.Fatalf("%s: SMS longer than 160", s.Key)
		}
	}
	c := Content{Email: &EmailContent{Subject: "Offer for {first_name}", Body: "Ends on [date]. Visit [place] or [date]."},
		SMS: &SMSContent{Body: "Hi [name"}}
	if got := UnfilledGaps(c, []string{"email", "sms"}); strings.Join(got, ",") != "[date],[place]" {
		t.Fatalf("got %v", got)
	}
	if got := UnfilledGaps(c, []string{"sms"}); len(got) != 0 {
		t.Fatalf("an unclosed bracket is not a gap: %v", got)
	}
	if got := UnfilledGaps(Content{Email: &EmailContent{Body: "Prices [1] apply"}}, []string{"email"}); len(got) != 0 {
		t.Fatalf("a numeric footnote is not a gap: %v", got)
	}
}

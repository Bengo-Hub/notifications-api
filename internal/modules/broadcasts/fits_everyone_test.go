package broadcasts

import (
	"regexp"
	"strings"
	"testing"

	"github.com/bengobox/notifications-api/internal/modules/occasions"
	"github.com/bengobox/notifications-api/internal/whatsapp/templatesync"
)

// A supplied greeting goes out for businesses of every shape (a shop, a kitchen that only delivers,
// one person working from home) and to every kind of reader, so it names no premises, hours or visits,
// does not tell a customer about their business or team, and does not call everyone a mother or a
// father (owner, 1 January 2027: "you opened early, closed late ... what about people with no physical
// shops").
func TestGreetingsFitEveryone(t *testing.T) {
	premises := regexp.MustCompile(`(?i)\b(doors?|shops?|stores?|counter|chairs?|seats?|kitchen|pass(ing)? by|drop by|come in|visit us|(see|seeing|host|hosting) you|open(ed)? early|closed? late)\b`)
	business := regexp.MustCompile(`(?i)\b(your (business|team|customers|clients)|businesses|(building|growing) with us|growing with us|building your)\b`)
	role := regexp.MustCompile(`(?i)happy (mother|father)'s day to you and`)

	check := func(where, text string, toBusinesses bool) {
		t.Helper()
		// An offer would turn the greeting into marketing and leave out everyone who never agreed.
		found := []string{premises.FindString(text), role.FindString(text), offerWords.FindString(text)}
		if !toBusinesses {
			found = append(found, business.FindString(text))
		}
		for _, w := range found {
			if w != "" {
				t.Errorf("%s says %q: %q", where, w, text)
			}
		}
	}
	general, byType := occasions.SuppliedNow()
	for key, vs := range general {
		for _, v := range vs {
			check("general "+key, v.Subject+" | "+v.Body+" | "+v.SMS, false)
		}
	}
	for useCase, byKey := range byType {
		for key, vs := range byKey {
			for _, v := range vs {
				if useCase == "library" { // "growing with us" is about readers here
					v.Body = strings.ReplaceAll(v.Body, "learning and growing with us", "")
				}
				check(useCase+" "+key, v.Subject+" | "+v.Body+" | "+v.SMS, useCase == occasions.PlatformProfile)
			}
		}
	}

	defs, err := templatesync.LoadManifest()
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, d := range defs {
		_, replaced := occasions.ReplacementTemplate(d.Name)
		if !strings.HasPrefix(d.Name, "occasion_") || replaced {
			continue
		}
		seen++
		check("WhatsApp "+d.Name, d.Body, strings.HasPrefix(d.Name, "occasion_business_"))
		if _, known := OccasionTemplateParams[d.Name]; !known {
			t.Errorf("%s: no values known for it, so nothing can send it", d.Name)
		}
	}
	if len(general) == 0 || len(byType) == 0 || seen < 10 {
		t.Fatalf("nothing checked: %d occasions, %d business types, %d templates", len(general), len(byType), seen)
	}
}

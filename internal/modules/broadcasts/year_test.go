package broadcasts

import (
	"testing"
	"time"

	"github.com/bengobox/notifications-api/internal/ent"
	entbroadcast "github.com/bengobox/notifications-api/internal/ent/broadcast"
)

// A greeting made by hand for midnight in Nairobi goes out while UTC is still on 31 December. On
// 1 January 2027 Hadia's said "Whatever 2026 holds".
func TestYearForFollowsTheSendersCalendar(t *testing.T) {
	midnight := time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC) // 00:00 on 1 January 2027 in Nairobi
	at := func(s string) *time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return &v
	}
	year := func(y int) *int { return &y }
	newYear := map[string]any{"whatsapp": map[string]any{"template": "occasion_gift_registry_new_year_v2"}}
	nairobi := map[string]any{"timezone": "Africa/Nairobi"}
	for name, c := range map[string]struct {
		b    *ent.Broadcast
		want int
	}{
		"made by hand for midnight in Nairobi": {&ent.Broadcast{SendAt: &midnight, Content: newYear, Metadata: nairobi}, 2027},
		"any other notice at that moment":      {&ent.Broadcast{SendAt: &midnight, Title: "Holiday hours", Metadata: nairobi}, 2027},
		"no timezone kept reads as Nairobi":    {&ent.Broadcast{SendAt: &midnight, Title: "Holiday hours"}, 2027},
		"New Year's Eve, by its template":      {&ent.Broadcast{SendAt: at("2026-12-31T18:00:00+03:00"), Content: newYear, Metadata: nairobi}, 2027},
		"New Year's Eve, by its title": {&ent.Broadcast{SendAt: at("2026-12-31T18:00:00+03:00"), Title: "Happy New Year",
			Kind: entbroadcast.KindGreeting, Metadata: nairobi}, 2027},
		"a December notice":      {&ent.Broadcast{SendAt: at("2026-12-20T10:00:00+03:00"), Title: "Holiday hours", Metadata: nairobi}, 2026},
		"the occasion's year":    {&ent.Broadcast{SendAt: &midnight, OccasionYear: year(2027), Content: newYear}, 2027},
		"a daily occasion's day": {&ent.Broadcast{SendAt: at("2026-12-14T09:00:00+03:00"), OccasionYear: year(20261214)}, 2026},
		"sent without a date":    {&ent.Broadcast{Metadata: nairobi}, 2027},
	} {
		if got := yearFor(c.b, midnight); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

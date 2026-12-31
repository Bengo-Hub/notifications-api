package broadcasts

import (
	"testing"
	"time"

	"github.com/bengobox/notifications-api/internal/ent"
)

func TestSendWindow(t *testing.T) {
	loc := mustLoc("Africa/Nairobi")
	at := func(day, hour, minute int) time.Time { return time.Date(2027, 1, day, hour, minute, 0, 0, loc) }
	midnight := at(1, 0, 0)
	meta := func(chosen bool) map[string]any {
		m := map[string]any{"timezone": "Africa/Nairobi"}
		if chosen {
			m[metaChosenHour] = true
		}
		return m
	}
	for _, c := range []struct {
		name   string
		chosen bool
		now    time.Time
		want   bool
	}{
		{"marketing waits at night", false, midnight, false},
		{"marketing goes in the day", false, at(1, 8, 0), true},
		{"a greeting timed for midnight goes at midnight", true, midnight, true},
		{"and still an hour later", true, at(1, 1, 59), true},
		{"what is left waits", true, at(1, 2, 0), false},
		{"for the morning", true, at(1, 8, 0), true},
		{"never before its time", true, midnight.Add(-time.Minute), false},
	} {
		if got := inSendWindow(&ent.Broadcast{Metadata: meta(c.chosen), SendAt: &midnight}, c.now); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

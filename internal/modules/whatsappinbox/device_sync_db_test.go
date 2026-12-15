package whatsappinbox

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent/whatsappmessage"
	"github.com/bengobox/notifications-api/internal/testdb"
)

func TestSyncCursorRoundTrip(t *testing.T) {
	want := SyncCursor{At: time.Date(2026, 12, 15, 9, 0, 0, 123456000, time.UTC), ID: uuid.New()}
	got, err := ParseSyncCursor(want.String())
	if err != nil || !got.At.Equal(want.At) || got.ID != want.ID {
		t.Fatalf("round trip %+v %v, want %+v", got, err, want)
	}
	if c, err := ParseSyncCursor(""); err != nil || c.ID != uuid.Nil {
		t.Fatalf("empty cursor %+v %v", c, err)
	}
	for _, bad := range []string{"x", "2026-12-15T09:00:00Z", "yesterday_" + uuid.NewString(), "2026-12-15T09:00:00Z_nope", "2026-12-15T09:00:00Z_" + uuid.Nil.String()} {
		if _, err := ParseSyncCursor(bad); !errors.Is(err, ErrBadSyncCursor) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// A device that follows the feed gets each of its tenant's messages once, in order, across
// conversations, and keeps its place when the message at the cursor is deleted.
func TestListMessagesAfter(t *testing.T) {
	client := testdb.Open(t).Client
	ctx := context.Background()
	svc := NewService(client, nil, nil, nil, eventsCfgZero, zap.NewNop())
	tenant, other := uuid.New(), uuid.New()
	conv := func(tid uuid.UUID, wa string) uuid.UUID {
		c, err := client.WhatsAppConversation.Create().SetTenantID(tid).SetPhoneNumberID("pn").SetCustomerWaID(wa).Save(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	add := func(tid, cid uuid.UUID, at time.Time) uuid.UUID {
		m, err := client.WhatsAppMessage.Create().SetConversationID(cid).SetTenantID(tid).
			SetDirection(whatsappmessage.DirectionInbound).SetBody("m").SetCreatedAt(at).Save(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	a, b, foreign := conv(tenant, "2541"), conv(tenant, "2542"), conv(other, "2543")
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	want := map[uuid.UUID]bool{}
	for i := range 5 {
		// Pairs share an instant, so the id has to break the tie across pages.
		at := base.Add(time.Duration(i/2) * time.Minute)
		cid := a
		if i%2 == 1 {
			cid = b
		}
		want[add(tenant, cid, at)] = true
	}
	add(other, foreign, base)
	fresh := add(tenant, a, time.Now().UTC())

	seen := map[uuid.UUID]bool{}
	var cur SyncCursor
	var last time.Time
	for page := 0; ; page++ {
		if page > 5 {
			t.Fatal("the feed does not end")
		}
		rows, next, more, err := svc.ListMessagesAfter(ctx, tenant, cur, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rows {
			if seen[m.ID] || !want[m.ID] || m.CreatedAt.Before(last) {
				t.Fatalf("message %s: repeated, foreign, too new or out of order", m.ID)
			}
			seen[m.ID], last = true, m.CreatedAt
		}
		cur = next
		if !more {
			break
		}
	}
	if len(seen) != len(want) || seen[fresh] {
		t.Fatalf("saw %d of %d (fresh one included: %v)", len(seen), len(want), seen[fresh])
	}

	// Caught up: nothing new and the same cursor, also after its message is gone.
	if err := client.WhatsAppMessage.DeleteOneID(cur.ID).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, next, more, err := svc.ListMessagesAfter(ctx, tenant, cur, 2); err != nil || len(rows) != 0 || more || next != cur {
		t.Fatalf("caught up: %d rows, more %v, %v", len(rows), more, err)
	}
}

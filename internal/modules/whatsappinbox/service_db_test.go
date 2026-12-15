package whatsappinbox

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Bengo-Hub/pagination"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/ent/whatsappmessage"
	"github.com/bengobox/notifications-api/internal/testdb"
)

var eventsCfgZero = config.EventsConfig{}

func TestListConversationsSearch(t *testing.T) {
	client := testdb.Open(t).Client
	ctx := context.Background()
	svc := NewService(client, nil, nil, nil, eventsCfgZero, zap.NewNop())
	tenant, other := uuid.New(), uuid.New()
	mk := func(tid uuid.UUID, wa, name, preview string) {
		if err := client.WhatsAppConversation.Create().SetTenantID(tid).SetPhoneNumberID("pn").
			SetCustomerWaID(wa).SetCustomerName(name).SetLastMessagePreview(preview).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	mk(tenant, "254712000111", "Amina Otieno", "Is my order ready?")
	mk(tenant, "254733000222", "Brian", "Thanks")
	mk(other, "254712000999", "Amina Other Tenant", "hi")

	cases := map[string]int{"amina": 1, "+254 712": 1, "ORDER": 1, "254": 2, "": 2, "nobody": 0}
	for term, want := range cases {
		got, total, err := svc.ListConversations(ctx, tenant, term, pagination.Params{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != want || total != want {
			t.Errorf("search %q: %d rows (total %d), want %d", term, len(got), total, want)
		}
		for _, c := range got {
			if c.TenantID != tenant {
				t.Fatalf("search %q leaked another tenant's conversation", term)
			}
		}
	}
}

func TestListMessagesBeforePagesBackwards(t *testing.T) {
	client := testdb.Open(t).Client
	ctx := context.Background()
	svc := NewService(client, nil, nil, nil, eventsCfgZero, zap.NewNop())
	tenant := uuid.New()
	conv, err := client.WhatsAppConversation.Create().SetTenantID(tenant).SetPhoneNumberID("pn").SetCustomerWaID("2547").Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var ids []uuid.UUID
	for i := range 7 {
		at := base.Add(time.Duration(i) * time.Minute)
		if i == 4 {
			at = base.Add(3 * time.Minute) // same instant as message 3: the id breaks the tie
		}
		m, err := client.WhatsAppMessage.Create().SetConversationID(conv.ID).SetTenantID(tenant).
			SetDirection(whatsappmessage.DirectionInbound).SetBody("m").SetCreatedAt(at).Save(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}

	seen := map[uuid.UUID]bool{}
	before := uuid.Nil
	pages := 0
	for {
		page, more, err := svc.ListMessagesBefore(ctx, tenant, conv.ID, before, 3)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for i, m := range page {
			if seen[m.ID] {
				t.Fatalf("message %s repeated", m.ID)
			}
			seen[m.ID] = true
			if i > 0 && m.CreatedAt.Before(page[i-1].CreatedAt) {
				t.Fatal("page not oldest first")
			}
		}
		if !more {
			break
		}
		before = page[0].ID
		if pages > 5 {
			t.Fatal("pagination does not end")
		}
	}
	if len(seen) != 7 || pages != 3 {
		t.Fatalf("saw %d messages in %d pages", len(seen), pages)
	}

	// The newest page ends with the newest message.
	first, _, _ := svc.ListMessagesBefore(ctx, tenant, conv.ID, uuid.Nil, 3)
	if first[len(first)-1].ID != ids[6] {
		t.Fatal("first page is not the newest")
	}
	// Another tenant cannot read the thread, and a foreign cursor is refused.
	if _, _, err := svc.ListMessagesBefore(ctx, uuid.New(), conv.ID, uuid.Nil, 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other tenant: %v", err)
	}
	if _, _, err := svc.ListMessagesBefore(ctx, tenant, conv.ID, uuid.New(), 3); !errors.Is(err, ErrBadCursor) {
		t.Fatalf("bad cursor: %v", err)
	}
	if _, err := svc.GetConversation(ctx, uuid.New(), conv.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get other tenant: %v", err)
	}
}

func TestStatusAdvances(t *testing.T) {
	cases := []struct {
		cur, next string
		want      bool
	}{
		{"sent", "delivered", true},
		{"delivered", "read", true},
		{"read", "delivered", false},
		{"read", "failed", true},
		{"failed", "read", false},
		{"sent", "sent", false},
		{"sent", "something_new", true},
	}
	for _, c := range cases {
		if got := statusAdvances(c.cur, c.next); got != c.want {
			t.Errorf("%s -> %s: %v", c.cur, c.next, got)
		}
	}
}

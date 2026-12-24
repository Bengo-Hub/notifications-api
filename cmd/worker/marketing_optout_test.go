package main

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/broadcasts"
	"github.com/bengobox/notifications-api/internal/modules/suppression"
	"github.com/bengobox/notifications-api/internal/testdb"
)

func TestOptOutHashMatchesStoredForm(t *testing.T) {
	stored := optOutHash("sms", "+254712345678", "")
	for _, written := range []string{"0712345678", "0712 345 678", "254712345678", "+254 712 345 678"} {
		if got := optOutHash("sms", written, "254"); got != stored {
			t.Errorf("%q hashes apart from +254712345678", written)
		}
	}
	if optOutHash("email", "Amina@Example.com", "") != optOutHash("email", "amina@example.com", "") {
		t.Error("email case changes the hash")
	}
}

func TestMarketingOptOut(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	supp := suppression.NewService(db.Client, []byte("0123456789abcdef0123456789abcdef"))
	tenant := uuid.New()
	for _, o := range []struct{ channel, address string }{{"email", "gone@example.com"}, {"sms", "+254711000000"}} {
		if err := supp.OptOut(ctx, &tenant, o.channel, o.address, "", "unsubscribed", "test"); err != nil {
			t.Fatal(err)
		}
	}
	dial := func() string { return "254" }
	const public = "https://notifications.test"

	// One opted out of three: the others still get it, without one shared unsubscribe link.
	msg := &messaging.Message{Channel: "email", TemplateID: "the_nook/year_in_review", To: []string{"gone@example.com", "stay@example.com", "also@example.com"}, Data: map[string]any{}}
	keep, err := marketingOptOut(ctx, supp, public, msg, tenant.String(), dial)
	if err != nil || !keep || len(msg.To) != 2 || msg.To[0] != "stay@example.com" || msg.To[1] != "also@example.com" {
		t.Fatalf("three recipients: keep=%v err=%v to=%v", keep, err, msg.To)
	}
	if _, ok := msg.Data["unsubscribe_url"]; ok {
		t.Fatal("one link was added for two recipients")
	}

	// One recipient: an unsubscribe link for that address, in the body and the headers.
	msg = &messaging.Message{Channel: "email", TemplateID: "the_nook/year_in_review", To: []string{"stay@example.com"}, Data: map[string]any{"brand_name": "The Nook"}}
	if keep, err := marketingOptOut(ctx, supp, public, msg, tenant.String(), dial); err != nil || !keep {
		t.Fatalf("one recipient: keep=%v err=%v", keep, err)
	}
	link, _ := msg.Data["unsubscribe_url"].(string)
	if !strings.HasPrefix(link, public+"/api/v1/public/unsubscribe/") || msg.Metadata[broadcasts.MetaUnsubscribe] != link {
		t.Fatalf("unsubscribe link %q, header %v", link, msg.Metadata[broadcasts.MetaUnsubscribe])
	}

	// Everyone opted out (a local number matches the stored international one): nothing to send.
	msg = &messaging.Message{Channel: "sms", TemplateID: "the_nook/year_in_review", To: []string{"0711 000 000"}}
	if keep, err := marketingOptOut(ctx, supp, public, msg, tenant.String(), dial); err != nil || keep {
		t.Fatalf("opted-out phone: keep=%v err=%v", keep, err)
	}

	// Another tenant's opt-out does not count, and a non-marketing template is never checked.
	msg = &messaging.Message{Channel: "email", TemplateID: "the_nook/year_in_review", To: []string{"gone@example.com"}}
	if keep, _ := marketingOptOut(ctx, supp, public, msg, uuid.NewString(), dial); !keep {
		t.Fatal("another tenant's opt-out stopped the send")
	}
	msg = &messaging.Message{Channel: "email", TemplateID: "the_nook/review_request", To: []string{"gone@example.com"}}
	if keep, _ := marketingOptOut(ctx, supp, public, msg, tenant.String(), dial); !keep || len(msg.To) != 1 {
		t.Fatal("a non-marketing template was filtered")
	}
}

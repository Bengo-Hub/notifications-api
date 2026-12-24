package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	httpware "github.com/Bengo-Hub/httpware"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	platformtemplates "github.com/bengobox/notifications-api/internal/platform/templates"
)

const templateRoot = "../../../templates"

// nookData is the full data contract The Nook sends (docs/api-contracts.md, "The Nook messages").
func nookData() map[string]any {
	return map[string]any{
		"brand_name": "The Nook Busia", "brand_primary_color": "#4A5A2C", "brand_header_bg": "#F7F3EA",
		"brand_email": "bookings@example.com", "brand_phone": "+254 700 000 000", "brand_note": "Busia, Kenya",
		"first_name": "Amina", "guest_name": "Amina O'Neil", "guest_phone": "0712 345 678", "reference": "NK-24817",
		"check_in": "Fri 9 Jan 2027", "check_out": "Sun 11 Jan 2027", "check_in_short": "Fri 9 Jan", "check_out_short": "Sun 11 Jan",
		"check_in_time": "2:00 PM", "check_out_time": "10:00 AM", "guests": "2", "total": "KES 11,000",
		"booking_url": "https://thenookbusia.com/booking/6f1c2b9e0a3d4e5f8a7b6c5d4e3f2a1b", "panel_url": "https://thenookbusia.com/admin/bookings/6f1c2b9e-0a3d-4e5f-8a7b-6c5d4e3f2a1b",
		"refund_note": "We are refunding KES 11,000 to your M-Pesa number.", "amount": "KES 11,000",
		"directions": "We are on Hospital Road, past the market.", "arrival_note": "Call us when you reach the gate.",
		"review_url":   "https://g.page/r/test-review",
		"year": "2026", "year_url": "https://thenookbusia.com/booking/6f1c2b9e0a3d4e5f8a7b6c5d4e3f2a1b/year",
		"channel_name": "Airbnb", "unit_name": "The Studio", "nights": "Fri 9 Jan 2027 to Sat 10 Jan 2027", "clash_with": "booking NK-24817",
		"failures": "5", "last_error": "The calendar address answered 404.",
	}
}

func renderHandler(branding BrandingFunc) http.Handler {
	h := &NotificationHandler{log: zap.NewNop(), platformID: "platform"}
	h.SetRenderer(platformtemplates.New(config.TemplateConfig{Directory: templateRoot, CacheTTL: time.Minute}), templateRoot, branding)
	return httpware.TenantV2(httpware.TenantConfig{
		ClaimsExtractor: func(context.Context) (string, string, bool, bool) { return "the-nook", "", false, true },
		URLParamFunc:    func(*http.Request, string) string { return "" },
	})(http.HandlerFunc(h.Render))
}

func postRender(t *testing.T, h http.Handler, body any) (*httptest.ResponseRecorder, RenderMessageResponse) {
	t.Helper()
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/notifications/messages/render", bytes.NewReader(raw)))
	var out RenderMessageResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

// Every The Nook template renders a subject, an email in the layout and an SMS within two parts,
// with no field left empty for the data The Nook sends.
func TestRenderAllNookTemplates(t *testing.T) {
	h := renderHandler(nil)
	want := map[string][2]string{ // template: words in the subject, words in the SMS
		"booking_confirmed": {"Booking confirmed: NK-24817", "you're booked at The Nook Busia"},
		"dates_gone":        {"About your payment for NK-24817", "arrived after the dates were released"},
		"booking_cancelled": {"Booking cancelled: NK-24817", "is cancelled. We are refunding"},
		"booking_moved":     {"New dates for NK-24817", "now runs Fri 9 Jan to Sun 11 Jan"},
		"refund_sent":       {"Refund sent for NK-24817", "refund of KES 11,000"},
		"arrival_reminder":  {"See you soon at The Nook", "from 2:00 PM"},
		"review_request":    {"Thank you for staying at The Nook", "https://g.page/r/test-review"},
		"year_in_review":    {"Your 2026 with us", "Here is your year with us: https://thenookbusia.com/booking/6f1c2b9e0a3d4e5f8a7b6c5d4e3f2a1b/year"},
		"owner_new_booking": {"New booking NK-24817", "Amina O'Neil"},
		"owner_attention":   {"Please check booking NK-24817", "needs your attention"},
		"calendar_clash":    {"Double booking risk: Airbnb, The Studio", "clashes with booking NK-24817"},
		"calendar_down":     {"Airbnb calendar is not syncing", "failed 5 times in a row"},
	}
	for name, w := range want {
		rec, out := postRender(t, h, map[string]any{"template": "the_nook/" + name, "data": nookData()})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d %s", name, rec.Code, rec.Body.String())
		}
		if out.Subject != w[0] {
			t.Errorf("%s: subject %q", name, out.Subject)
		}
		if !strings.Contains(out.SMS, w[1]) || len(out.SMS) > 306 || strings.Contains(out.SMS, "\n") {
			t.Errorf("%s: sms %q (%d chars)", name, out.SMS, len(out.SMS))
		}
		for _, s := range []string{out.HTML, out.Text, out.SMS} {
			if strings.Contains(s, "<no value>") || strings.Contains(s, "&#39;") && s != out.HTML {
				t.Errorf("%s: missing data or escaped text in %q", name, s)
			}
		}
		if !strings.Contains(out.HTML, "The Nook Busia") || !strings.Contains(out.HTML, "#4A5A2C") || !strings.Contains(out.HTML, "Busia, Kenya") {
			t.Errorf("%s: the layout must carry The Nook's name, colour and address", name)
		}
		if out.Text == "" || strings.Contains(out.Text, "<") {
			t.Errorf("%s: plain text %q", name, out.Text)
		}
	}
}

func TestRenderNookWhatsappAndOptionalLines(t *testing.T) {
	h := renderHandler(nil)
	_, out := postRender(t, h, map[string]any{"template": "the_nook/booking_confirmed", "data": nookData()})
	if !strings.Contains(out.WhatsApp, "confirmed under booking reference *NK-24817*") {
		t.Fatalf("whatsapp %q", out.WhatsApp)
	}
	d := nookData()
	delete(d, "refund_note")
	_, out = postRender(t, h, map[string]any{"template": "the_nook/booking_cancelled", "data": d})
	if out.SMS != "The Nook: booking NK-24817 is cancelled." {
		t.Fatalf("an empty refund line must leave no gap, got %q", out.SMS)
	}
}

func TestRenderAppliesTenantBranding(t *testing.T) {
	h := renderHandler(func(_ context.Context, tenant, _ string) (platformtemplates.Branding, bool) {
		if tenant != "the-nook" {
			t.Errorf("branding asked for %q, the tenant must come from the credential", tenant)
		}
		return platformtemplates.Branding{Name: "The Nook"}, true
	})
	_, out := postRender(t, h, map[string]any{"template": "the_nook/refund_sent", "tenant": "someone-else", "data": nookData()})
	if !strings.Contains(out.HTML, ">The Nook<") {
		t.Fatalf("the saved tenant name wins, as when the worker sends: %s", out.HTML)
	}
}

func TestRenderRefusesBadAndUnknownTemplates(t *testing.T) {
	h := renderHandler(nil)
	for body, code := range map[string]int{
		`{"template":"../secrets","data":{}}`:       http.StatusBadRequest,
		`{"template":"the_nook","data":{}}`:         http.StatusBadRequest,
		`not json`:                                  http.StatusBadRequest,
		`{"template":"the_nook/nothing","data":{}}`: http.StatusNotFound,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/render", strings.NewReader(body)))
		if rec.Code != code {
			t.Errorf("%s: status %d, want %d", body, rec.Code, code)
		}
	}
}

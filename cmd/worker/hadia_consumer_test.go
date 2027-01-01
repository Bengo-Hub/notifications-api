package main

import (
	"encoding/json"
	"html/template"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Buttons open hadiafrica.com only; a link on any other host gives no button.
// FR-41: a link check notice goes to the owner's email only and says which way the link changed.
func TestHadiaItemLinkChanged(t *testing.T) {
	msgs := hadiaMappings["item.link_changed"]
	if len(msgs) != 1 || msgs[0].PhoneKey != "" || msgs[0].EmailKey != "owner_email" {
		t.Fatalf("mapping: %+v", msgs)
	}
	m := msgs[0]
	changed := map[string]any{"owner_name": "Amina", "item_title": "Kettle", "registry_title": "Wedding", "store_name": "Jumia",
		"link_status": "changed", "price_seen": "2500.00", "price_now": "2899.00", "owner_email": "a@example.com"}
	d := m.Data(changed, &tenantInfo{})
	if d["gone"] != false || d["price_now"] == "" || d["store"] != "Jumia" {
		t.Fatalf("changed data: %+v", d)
	}
	if !strings.Contains(m.Subject(changed), "price") {
		t.Fatalf("subject: %s", m.Subject(changed))
	}
	gone := m.Data(map[string]any{"link_status": "unavailable", "owner_email": "a@example.com"}, &tenantInfo{})
	if gone["gone"] != true || gone["store"] != "the shop" {
		t.Fatalf("gone data: %+v", gone)
	}
	if !m.Skip(map[string]any{"owner_phone": "+254700000000"}) {
		t.Fatal("a notice with no email must be skipped")
	}
	tpl, err := template.ParseFiles("../../templates/email/shared/base.html", "../../templates/email/hadia/item_link_changed.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		data map[string]any
		want string
	}{{d, "now shows"}, {gone, "not there any more"}} {
		var out strings.Builder
		if err := tpl.ExecuteTemplate(&out, "base.html", c.data); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), c.want) {
			t.Fatalf("%q did not render", c.want)
		}
	}
}

// Every Hadia email names the real address, through the shared footer (Sprint 08, look-alike sites).
func TestHadiaTrustNoteInFooter(t *testing.T) {
	if !strings.Contains(hadiaTrustNote, "hadiafrica.com") {
		t.Fatalf("note does not name the domain: %q", hadiaTrustNote)
	}
	if got := (giftDigest{}).data()["brand_note"]; got != hadiaTrustNote {
		t.Fatalf("digest brand_note = %v", got)
	}
	tpl, err := template.ParseFiles("../../templates/email/shared/base.html", "../../templates/email/hadia/gift_receipt.html")
	if err != nil {
		t.Fatal(err)
	}
	var withNote, without strings.Builder
	if err := tpl.ExecuteTemplate(&withNote, "base.html", map[string]any{"brand_note": hadiaTrustNote}); err != nil {
		t.Fatal(err)
	}
	if err := tpl.ExecuteTemplate(&without, "base.html", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(withNote.String(), "only ever use hadiafrica.com") {
		t.Fatal("the footer does not show the note")
	}
	if strings.Contains(without.String(), "hadiafrica.com") {
		t.Fatal("other tenants' emails must not carry Hadia's note")
	}
}

func TestHadiaPath(t *testing.T) {
	for in, want := range map[string]string{
		"https://hadiafrica.com/r/AB12CD34":                 "r/AB12CD34",
		"https://www.hadiafrica.com/r/AB12CD34/reserved/tk": "r/AB12CD34/reserved/tk",
		"https://hadiafrica.com/app/registries/42/":         "app/registries/42",
		"https://evil.example/r/AB12CD34":                   "",
		"https://hadiafrica.com.evil.example/r/x":           "",
		"r/AB12CD34": "",
		"":           "",
	} {
		if got := hadiaPath(in); got != want {
			t.Errorf("hadiaPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// Every mapped message has its email and WhatsApp template files, every WhatsApp template it
// names is declared for Meta in templates.json, and a _btn template has a link to fill.
func TestHadiaMappingsHaveTemplates(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "whatsapp", "templatesync", "templates.json"))
	if err != nil {
		t.Fatal(err)
	}
	var declared []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &declared); err != nil {
		t.Fatal(err)
	}
	meta := map[string]bool{}
	for _, d := range declared {
		meta[d.Name] = true
	}
	for event, msgs := range hadiaMappings {
		for _, m := range msgs {
			if _, err := os.Stat(filepath.Join("..", "..", "templates", "email", m.TemplateID+".html")); err != nil {
				t.Errorf("%s: email template %s missing", event, m.TemplateID)
			}
			if m.PhoneKey == "" {
				continue // an email-only message (staff.invited) has no WhatsApp template
			}
			wa := m.TemplateID
			if m.WATemplateID != "" {
				wa = m.WATemplateID
			}
			if _, err := os.Stat(filepath.Join("..", "..", "templates", "whatsapp", wa+".txt")); err != nil {
				t.Errorf("%s: whatsapp template %s missing", event, wa)
			}
			if m.WAVariant != nil {
				continue // TestHadiaPayoutCompletedShort checks the variants
			}
			if !meta[m.WATemplate] {
				t.Errorf("%s: %s is not declared in templates.json", event, m.WATemplate)
			}
			if strings.HasSuffix(m.WATemplate, "_btn") && m.PathKey == "" && m.FixedPath == "" {
				t.Errorf("%s: %s needs a PathKey or a FixedPath for its button", event, m.WATemplate)
			}
		}
	}
}

// A split payout that stopped early says what went back, in a template of its own.
func TestHadiaPayoutCompletedShort(t *testing.T) {
	m := hadiaMappings["payout.completed"][0]
	base := map[string]any{"owner_name": "Amina", "registry_title": "Wedding", "gross": "150000.00", "net": "150000.00", "currency": "KES", "reference": "ESC-A-1"}
	if name, params := m.WAVariant(m.Data(base, &tenantInfo{})); name != "hadia_payout_completed_v1_btn" || len(params) != 4 {
		t.Fatalf("%s %v", name, params)
	}
	base["returned"] = "300000.00"
	name, params := m.WAVariant(m.Data(base, &tenantInfo{}))
	if name != "hadia_payout_completed_part_v1_btn" || len(params) != 5 {
		t.Fatalf("%s %v", name, params)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "whatsapp", "templatesync", "templates.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"hadia_payout_completed_part_v1_btn"`) || !strings.Contains(string(raw), `"hadia_payout_completed_v1_btn"`) {
		t.Error("a payout variant is not declared in templates.json")
	}
}

// A new case goes to the tenant's contact, on WhatsApp only when it is high or urgent, and the
// summary stays out of WhatsApp.
func TestHadiaCaseOpened(t *testing.T) {
	m := hadiaMappings["case.opened"][0]
	if !m.Staff || m.FixedPath != "admin/exceptions" {
		t.Fatalf("staff %v, path %q", m.Staff, m.FixedPath)
	}
	for priority, want := range map[string]bool{"urgent": true, "high": true, "normal": false, "low": false, "": false} {
		if got := m.WhatsAppIf(map[string]any{"priority": priority}); got != want {
			t.Errorf("priority %q: WhatsApp %v", priority, got)
		}
	}
	d := m.Data(map[string]any{"priority": "urgent", "kind": "manual_refund", "summary": "A card gift was charged back", "case_id": "c1"}, &tenantInfo{})
	if d["kind"] != "manual refund" || d["summary"] != "A card gift was charged back" {
		t.Fatalf("data %v", d)
	}
	params := m.WAParams(d)
	if strings.Contains(strings.Join(params, " "), "charged back") {
		t.Errorf("the summary reached WhatsApp: %v", params)
	}
	if subject := m.Subject(map[string]any{"priority": "urgent", "kind": "manual_refund"}); !strings.Contains(subject, "manual refund") {
		t.Errorf("subject %q", subject)
	}
}

// hadia-api registry/expiry_payout.go: a registry closed at expiry with money owed and no verified
// payout number asks its owner, by email and WhatsApp, to add one, with the payouts page as the button.
// Optional fields left out of the payload never render a blank.
func TestHadiaPayoutNumberNeeded(t *testing.T) {
	msgs := hadiaMappings["payout.number_needed"]
	if len(msgs) != 1 || msgs[0].Staff || msgs[0].PathKey != "owner_url" || msgs[0].PhoneKey != "owner_phone" || msgs[0].EmailKey != "owner_email" {
		t.Fatalf("mapping: %+v", msgs)
	}
	m := msgs[0]
	p := map[string]any{"registry_id": "0b6c2b8e", "registry_title": "Wedding", "amount": "45000.00", "currency": "KES",
		"owner_name": "Amina", "owner_phone": "+254700000000", "owner_email": "a@example.com",
		"owner_url": "https://hadiafrica.com/app/registries/0b6c2b8e/payouts", "tenant_id": "t1"}
	if got := hadiaPath(mStr(p, "owner_url")); got != "app/registries/0b6c2b8e/payouts" {
		t.Fatalf("button path %q", got)
	}
	d := m.Data(p, &tenantInfo{})
	if got := strings.Join(m.WAParams(d), "|"); got != "Amina|Wedding|KES 45,000" {
		t.Fatalf("WhatsApp params %q", got)
	}
	if !strings.Contains(m.Subject(p), "payout number") {
		t.Fatalf("subject %q", m.Subject(p))
	}
	d["action_link"] = "https://hadiafrica.com/app/registries/0b6c2b8e/payouts"
	out := renderEmail(t, m.TemplateID, d)
	mustContain(t, "payout number needed", out, "Hello Amina", "Wedding has closed", "<strong>KES 45,000</strong>", "48 hours", "Add your payout number")

	bare := m.Data(map[string]any{"owner_email": "a@example.com"}, &tenantInfo{})
	out = renderEmail(t, m.TemplateID, bare)
	mustContain(t, "payout number needed, bare", out, "Hello esteemed client", "Your registry has closed", "with money still to be paid to you")
	for _, blank := range []string{"<strong></strong>", "Hello ,", " has closed after your event with  ", "Add your payout number</a>"} {
		if strings.Contains(out, blank) {
			t.Fatalf("bare payload renders %q:\n%s", blank, out)
		}
	}
	if !m.Skip(map[string]any{}) || m.Skip(map[string]any{"owner_phone": "+254700000000"}) {
		t.Fatal("skip only when there is neither a phone nor an email")
	}
	// Another currency is named, not shown as shillings.
	if got := m.Data(map[string]any{"amount": "120.50", "currency": "USD"}, &tenantInfo{})["amount"]; got != "USD 120.50" {
		t.Fatalf("USD amount %v", got)
	}
}

// A payout number change alerts the OLD number (and the email), never the new one.
func TestHadiaPayoutChangeAlertsOldNumber(t *testing.T) {
	m := hadiaMappings["payout_destination.changed"][0]
	if m.PhoneKey != "old_phone" || m.EmailKey != "owner_email" {
		t.Fatalf("alert goes to %s and %s, want old_phone and owner_email", m.PhoneKey, m.EmailKey)
	}
	d := m.Data(map[string]any{"owner_name": "Amina", "old_phone_masked": "+254 7** *** 901", "new_phone_masked": "+254 7** *** 345"}, &tenantInfo{})
	if d["old_number"] != "+254 7** *** 901" || d["new_number"] != "+254 7** *** 345" {
		t.Errorf("data %v", d)
	}
}

// The owner sees the guest's name only when the registry shows reserver names (FR-15).
func TestHadiaOwnerAlertHidesGuestName(t *testing.T) {
	alert := hadiaMappings["reservation.created"][1]
	hidden := alert.Data(map[string]any{"guest_name": "Wanjiru", "item_title": "Kettle"}, &tenantInfo{})
	if hidden["guest"] != "A guest" {
		t.Errorf("hidden names: guest = %v", hidden["guest"])
	}
	shown := alert.Data(map[string]any{"guest_name": "Wanjiru", "item_title": "Kettle", "show_reserver_names": true}, &tenantInfo{})
	if shown["guest"] != "Wanjiru" {
		t.Errorf("shown names: guest = %v", shown["guest"])
	}
}

// The guest receipt goes only to a known guest phone and shows gift, fee and total (T5).
func TestHadiaGiftReceipt(t *testing.T) {
	receipt := hadiaMappings["gift.received"][0]
	if !receipt.Skip(map[string]any{"guest_name": "Jane"}) {
		t.Error("a gift with no guest phone must send no receipt")
	}
	d := receipt.Data(map[string]any{"guest_name": "Jane", "registry_title": "Wedding", "amount": "5000.00", "fee": "52.00", "total": "5052.00", "receipt_ref": "TK41AB2CDE"}, &tenantInfo{})
	if d["fee"] != "KES 52" || d["total"] != "KES 5,052" || d["receipt"] != "TK41AB2CDE" {
		t.Errorf("receipt data %v", d)
	}
	// Before treasury prices the fee the payload may carry none: the total is the gift.
	d = receipt.Data(map[string]any{"amount": "5000.00"}, &tenantInfo{})
	if d["fee"] != "KES 0" || d["total"] != "KES 5,000" {
		t.Errorf("no-fee receipt data %v", d)
	}
}

// With auto_thank the receipt is the owner's thank-you as well, one message for one gift; without it,
// or when only a stand-in name is known, it stays the plain receipt.
func TestHadiaReceiptThanksInTheOwnersName(t *testing.T) {
	m := hadiaMappings["gift.received"][0]
	for _, c := range []struct {
		auto  any
		owner string
		want  string
		n     int
	}{
		{true, "Amina", "hadia_gift_receipt_v2_btn", 7},
		{true, "Registry owner", "hadia_gift_receipt_v1_btn", 6},
		{true, "", "hadia_gift_receipt_v1_btn", 6},
		{false, "Amina", "hadia_gift_receipt_v1_btn", 6},
		{nil, "Amina", "hadia_gift_receipt_v1_btn", 6},
	} {
		p := map[string]any{"guest_name": "Jane", "owner_name": c.owner, "registry_title": "Wedding", "amount": "5000.00"}
		if c.auto != nil {
			p["auto_thank"] = c.auto
		}
		name, params := m.WAVariant(m.Data(p, &tenantInfo{}))
		if name != c.want || len(params) != c.n || (c.n == 7 && params[1] != "Amina") {
			t.Errorf("auto_thank %v, owner %q: %s %v", c.auto, c.owner, name, params)
		}
	}
}

// A guest who bought a gift is thanked by name, in the owner's name or "your host".
func TestHadiaBoughtGiftThankYou(t *testing.T) {
	m := hadiaMappings["thankyou.guest"][0]
	if !m.Skip(map[string]any{"guest_name": "Jane"}) {
		t.Error("nobody to thank without a phone or an email")
	}
	p := map[string]any{"guest_name": "Jane", "guest_phone": "+254700000001", "owner_name": "Amina", "item_title": "Dinner set", "registry_title": "Wedding"}
	if got := strings.Join(m.WAParams(m.Data(p, &tenantInfo{})), "|"); got != "Jane|Amina|Dinner set|Wedding" {
		t.Errorf("params %q", got)
	}
	p["owner_name"], p["guest_name"] = "Registry owner", "Registry"
	if got := strings.Join(m.WAParams(m.Data(p, &tenantInfo{})), "|"); got != "esteemed client|your host|Dinner set|Wedding" {
		t.Errorf("params with stand-in names %q", got)
	}
}

// Exactly one message per reason, and an unconfirmed payout never claims the money is safe.
func TestHadiaPayoutFailureMessages(t *testing.T) {
	msgs := hadiaMappings["payout.delayed"]
	for reason, want := range map[string]string{
		"insufficient wallet balance": "hadia/payout_delayed",
		"":                            "hadia/payout_delayed",
		"approval_rejected":           "hadia/payout_declined",
		"payout_refused":              "hadia/payout_declined",
		"not_confirmed":               "hadia/payout_unconfirmed",
	} {
		var sent []string
		for _, m := range msgs {
			if !m.Skip(map[string]any{"reason": reason}) {
				sent = append(sent, m.TemplateID)
			}
		}
		if len(sent) != 1 || sent[0] != want {
			t.Errorf("reason %q sent %v, want only %s", reason, sent, want)
		}
	}
	for _, name := range []string{"email/hadia/payout_unconfirmed.html", "whatsapp/hadia/payout_unconfirmed.txt"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "templates", filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if lower := strings.ToLower(string(raw)); strings.Contains(lower, "safe") || strings.Contains(lower, "back in your registry") {
			t.Errorf("%s must not say the money is safe", name)
		}
	}
	// A failure before treasury answered has no net: the gross is shown, not KES 0.
	d := msgs[1].Data(map[string]any{"net": "0.00", "gross": "5000.00", "registry_title": "Wedding"}, &tenantInfo{})
	if d["amount"] != "KES 5,000" {
		t.Errorf("amount %v", d["amount"])
	}
}

// A guest release tells the owner, with the guest's note, by email; an expiry or an owner's own
// release does not (owner, 9 November 2026). The reminder's subject says when it is the last day.
func TestHadiaReservationReleasedOwner(t *testing.T) {
	msgs := hadiaMappings["reservation.released"]
	if len(msgs) != 2 || msgs[1].TemplateID != "hadia/reservation_released_owner" || msgs[1].PhoneKey != "" {
		t.Fatalf("mapping: %+v", msgs)
	}
	owner := msgs[1]
	p := map[string]any{"reason": "cancelled", "owner_email": "o@example.com", "owner_name": "Trae", "guest_name": "Juma",
		"show_reserver_names": false, "item_title": "Dinner set", "registry_title": "House warming", "note": "Sorry, budget changed"}
	if owner.Skip(p) {
		t.Fatal("a guest release was skipped")
	}
	d := owner.Data(p, &tenantInfo{})
	if d["guest"] != "A guest" || d["note"] != "Sorry, budget changed" {
		t.Fatalf("data: %+v", d)
	}
	for _, reason := range []string{"expired", "owner"} {
		p["reason"] = reason
		if !owner.Skip(p) {
			t.Fatalf("%s release reached the owner", reason)
		}
	}
	tpl, err := template.ParseFiles(filepath.Join("..", "..", "templates", "email", "hadia", "reservation_released_owner.html"))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := tpl.ExecuteTemplate(&b, "content", d); err != nil || !strings.Contains(b.String(), "Sorry, budget changed") {
		t.Fatalf("render: %v %s", err, b.String())
	}
	rem := hadiaMappings["reservation.reminder"][0]
	if !strings.Contains(rem.Subject(map[string]any{"last_day": true}), "Last day") || strings.Contains(rem.Subject(map[string]any{}), "Last day") {
		t.Fatal("reminder subject")
	}
}

// Owner progress alerts render the figures and say when a fund keeps taking gifts (9 November 2026).
func TestHadiaFundAlerts(t *testing.T) {
	render := func(id string, data map[string]any) string {
		tpl, err := template.ParseFiles(filepath.Join("..", "..", "templates", "email", "hadia", id+".html"))
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		if err := tpl.ExecuteTemplate(&b, "content", data); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	m := hadiaMappings["fund.milestone"][0]
	p := map[string]any{"owner_email": "o@example.com", "owner_name": "Faith", "item_title": "Graduation party fund", "registry_title": "Graduation",
		"raised": "75.00", "target": "100.00", "percent": float64(75), "early": true, "kind": "cash_fund"}
	if got := m.Subject(p); got != "Graduation party fund is 75% funded" {
		t.Fatalf("subject %q", got)
	}
	if html := render("fund_milestone", m.Data(p, &tenantInfo{})); !strings.Contains(html, "75%") || !strings.Contains(html, "not yet halfway") {
		t.Fatalf("milestone: %s", html)
	}
	over := hadiaMappings["fund.over_target"][0]
	p["over_by"], p["raised"] = "420.00", "520.00"
	if html := render("fund_over_target", over.Data(p, &tenantInfo{})); !strings.Contains(html, "keeps taking gifts") {
		t.Fatalf("over: %s", html)
	}
	behind := hadiaMappings["registry.funds_behind"][0]
	bp := map[string]any{"owner_email": "o@example.com", "registry_title": "Wedding", "kind": "near_7", "event_date": "2026-12-12",
		"funds": []any{map[string]any{"title": "Honeymoon", "raised": "100000.00", "target": "800000.00", "percent": float64(12)}}}
	html := render("funds_behind", behind.Data(bp, &tenantInfo{}))
	if !strings.Contains(html, "Honeymoon") || !strings.Contains(html, "12%") || !strings.Contains(behind.Subject(bp), "coming up") {
		t.Fatalf("behind: %s", html)
	}
}

// Meta refused hadia_member_invited_v1_btn as INCORRECT_CATEGORY (14 November 2026). The invite now
// goes out as v2, a co-owner notice in UTILITY with the same two params and the sign-in button, and
// v1 is no longer declared so the sync never submits it again.
func TestHadiaMemberInvitedV2(t *testing.T) {
	m := hadiaMappings["registry.member_invited"][0].maskaniMapping
	if m.WATemplate != "hadia_member_invited_v2_btn" {
		t.Fatalf("WATemplate = %s, want hadia_member_invited_v2_btn", m.WATemplate)
	}
	params := m.WAParams(m.Data(map[string]any{"inviter_name": "Amina", "registry_title": "Wedding", "invitee_phone": "254700000000"}, &tenantInfo{}))
	if len(params) != 2 || params[0] != "Amina" || params[1] != "Wedding" {
		t.Fatalf("params = %v", params)
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "whatsapp", "templatesync", "templates.json"))
	if err != nil {
		t.Fatal(err)
	}
	var declared []struct {
		Name     string   `json:"name"`
		Category string   `json:"category"`
		Body     string   `json:"body"`
		Example  []string `json:"example"`
		Buttons  []struct {
			Text string `json:"text"`
		} `json:"buttons"`
	}
	if err := json.Unmarshal(raw, &declared); err != nil {
		t.Fatal(err)
	}
	// Owner, 14 November 2026: no "sign in" anywhere (the policy's INCORRECT_CATEGORY word list).
	want := "Hello,\n\n{{1}} added you as a co-owner of the Hadia gift registry *{{2}}*. Your access is ready: open Hadia with this phone number to manage it. Hadia will never ask for your M-Pesa PIN."
	found := false
	for _, d := range declared {
		switch d.Name {
		case "hadia_member_invited_v1_btn":
			t.Error("the rejected v1 is still declared")
		case "hadia_member_invited_v2_btn":
			found = true
			if d.Category != "UTILITY" || d.Body != want || len(d.Example) != 2 || len(d.Buttons) != 1 || d.Buttons[0].Text != "Open Hadia" {
				t.Errorf("v2 = %+v", d)
			}
		}
	}
	if !found {
		t.Fatal("hadia_member_invited_v2_btn is not declared")
	}
	txt, err := os.ReadFile(filepath.Join("..", "..", "templates", "whatsapp", "hadia", "member_invited.txt"))
	if err != nil || !strings.Contains(string(txt), "added you as a co-owner") {
		t.Fatalf("member_invited.txt not updated: %v", err)
	}
}

// Gift Hadia (hadia-api a4fad1b8, referrals/qualify.go): an owner referrer's reward goes to their
// email with the step, the floor and the end date; a guest referrer's reward names nobody, so it
// sends nothing; qualified is not mapped because rewarded follows it in the same transaction.
func TestHadiaReferralRewarded(t *testing.T) {
	if _, ok := hadiaMappings["referral.qualified"]; ok {
		t.Fatal("referral.qualified must stay unmapped: rewarded already tells the referrer")
	}
	msgs := hadiaMappings["referral.rewarded"]
	if len(msgs) != 1 || msgs[0].Staff || msgs[0].EmailKey != "owner_email" || msgs[0].PhoneKey != "" || msgs[0].PathKey != "owner_url" {
		t.Fatalf("mapping: %+v", msgs)
	}
	m := msgs[0]
	p := map[string]any{"referral_id": "5f0c2b8e-1111-4c4c-9c9c-000000000001", "reward_kind": "owner_step",
		"rewarded_at": "2026-11-15T09:00:00Z", "reward_expires_at": "2027-11-15T09:00:00Z",
		"referrer_owner_id": "7a1d", "owner_name": "Amina", "owner_phone": "+254700000000", "owner_email": "a@example.com",
		"step_points": "0.50", "floor_rate": "2.00", "owner_url": "https://hadiafrica.com/app/account/gift-hadia", "tenant_id": "t1"}
	if m.Skip(p) {
		t.Fatal("an owner reward was skipped")
	}
	if got := hadiaPath(mStr(p, "owner_url")); got != "app/account/gift-hadia" {
		t.Fatalf("link path %q", got)
	}
	if got := m.Subject(p); got != "Your Hadia commission is now lower" {
		t.Fatalf("subject %q", got)
	}
	d := m.Data(p, &tenantInfo{})
	if d["step"] != "0.5" || d["floor"] != "2%" || d["valid_until"] != "15 November 2027" {
		t.Fatalf("data %+v", d)
	}
	d["action_link"] = "https://hadiafrica.com/app/account/gift-hadia"
	out := renderEmail(t, m.TemplateID, d)
	mustContain(t, "referral rewarded", out, "Hello Amina", "has received their first payout",
		"<strong>0.5 percentage points lower</strong>", "no less than 2%", "lasts until 15 November 2027",
		"gifts made from now on", "including money already in the registry", "not cash or credit", "See your Gift Hadia page")

	// No expiry (reward_valid_days 0) says so; a bare payload never renders a blank.
	bare := m.Data(map[string]any{"reward_kind": "owner_step", "owner_email": "a@example.com", "reward_expires_at": nil}, &tenantInfo{})
	out = renderEmail(t, m.TemplateID, bare)
	mustContain(t, "referral rewarded, bare", out, "Hello esteemed client", "registries is now lower.", "has no end date")
	for _, blank := range []string{"<strong></strong>", "Hello ,", "no less than .", "lasts until .", "See your Gift Hadia page"} {
		if strings.Contains(out, blank) {
			t.Fatalf("bare payload renders %q:\n%s", blank, out)
		}
	}
	for _, skip := range []map[string]any{
		{"reward_kind": "guest_discount", "discount_percent": "50.00"},
		{"reward_kind": "owner_step", "owner_phone": "+254700000000"},
	} {
		if !m.Skip(skip) {
			t.Fatalf("not skipped: %v", skip)
		}
	}
}

// A referrer with 3 or more rewards in 7 days alerts Hadia's staff at the tenant contact, never the
// owner, by email only, with the referrals report as its link.
func TestHadiaReferralSpike(t *testing.T) {
	msgs := hadiaMappings["referral.spike"]
	if len(msgs) != 1 || !msgs[0].Staff || msgs[0].PhoneKey != "" || msgs[0].EmailKey != "" || msgs[0].WATemplate != "" {
		t.Fatalf("mapping: %+v", msgs)
	}
	m := msgs[0]
	if m.FixedPath != "admin/reports?report=referrals" {
		t.Fatalf("path %q", m.FixedPath)
	}
	p := map[string]any{"referral_id": "5f0c2b8e-1111-4c4c-9c9c-000000000001", "referrer_kind": "owner", "rewards_7d": float64(3),
		"at": "2026-11-15T09:00:00Z", "referrer_owner_id": "7a1d0000-0000-4000-8000-000000000002", "tenant_id": "t1"}
	if got := m.Subject(p); got != "Gift Hadia check: one referrer gained 3 rewards in 7 days" {
		t.Fatalf("subject %q", got)
	}
	d := m.Data(p, &tenantInfo{})
	d["action_link"] = "https://hadiafrica.com/admin/reports?report=referrals"
	out := renderEmail(t, m.TemplateID, d)
	mustContain(t, "referral spike", out, "Hello Hadia team", "One registry owner has gained <strong>3 rewards</strong>",
		"15 Nov 12:00 Nairobi time", "Nothing has been stopped", "5f0c2b8e-1111-4c4c-9c9c-000000000001",
		"7a1d0000-0000-4000-8000-000000000002", "Open the referrals report")

	// A guest referrer has no owner id; a bare payload never renders a blank.
	guest := m.Data(map[string]any{"referrer_kind": "guest", "rewards_7d": float64(4)}, &tenantInfo{})
	out = renderEmail(t, m.TemplateID, guest)
	mustContain(t, "referral spike, guest", out, "One guest has gained <strong>4 rewards</strong>")
	bare := renderEmail(t, m.TemplateID, m.Data(map[string]any{}, &tenantInfo{}))
	for _, blank := range []string{"<strong> rewards</strong>", "owner id is .", "referral is .", ", the latest at  Nairobi"} {
		if strings.Contains(out+bare, blank) {
			t.Fatalf("renders %q:\n%s\n%s", blank, out, bare)
		}
	}
	mustContain(t, "referral spike, bare", bare, "<strong>3 or more rewards</strong>")
	if !strings.Contains(m.Subject(map[string]any{}), "many rewards") {
		t.Fatal("bare subject")
	}
}

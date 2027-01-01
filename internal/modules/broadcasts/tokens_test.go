package broadcasts

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestRender(t *testing.T) {
	text := "Dear {first_name}, you are the reason we keep going the extra mile. Happy {occasion} from all of us at {sender_name}."
	got := Render(text, Vars{FirstName: "Titus", SenderName: "Codevertex Africa", Occasion: "Customer Service Week"})
	want := "Dear Titus, you are the reason we keep going the extra mile. Happy Customer Service Week from all of us at Codevertex Africa."
	if got != want {
		t.Fatalf("got %q", got)
	}
	if got := Render("Dear {first_name},", Vars{BusinessName: "Urban Loft"}); got != "Dear Urban Loft team," {
		t.Errorf("business fallback: %q", got)
	}
	// "Registry owner" is what an account is called before its owner types a name (1 January 2027).
	for _, v := range []Vars{{}, {FirstName: "Registry", Name: "Registry owner"}, {Name: "Walk-in Customer"}} {
		if got := Render("Dear {first_name},", v); got != "Dear esteemed client," {
			t.Errorf("no real name: %q", got)
		}
		if got := Render("{first_name}, thank you. {name}, karibu.", v); got != "Esteemed client, thank you. Esteemed client, karibu." {
			t.Errorf("start of a sentence: %q", got)
		}
		if got := whatsappParam("first_name", v, ""); got != "esteemed client" {
			t.Errorf("template value: %q", got)
		}
	}
	if got := Render("Dear {first_name}, {name}", Vars{FirstName: "MR", Name: "MR JOHN MBALE"}); got != "Dear Mr John, MR JOHN MBALE" {
		t.Errorf("title alone in the first name: %q", got)
	}
	if got := Render("Dear {first_name},", Vars{FirstName: "Registry", BusinessName: "Urban Loft"}); got != "Dear Urban Loft team," {
		t.Errorf("a business is still named: %q", got)
	}
	if got := Render("Happy {year}!", Vars{Year: 2027}); got != "Happy 2027!" {
		t.Errorf("year: %q", got)
	}
	if got := Render("Literal {unknown} stays", Vars{}); got != "Literal {unknown} stays" {
		t.Errorf("unknown token must stay visible: %q", got)
	}
}

func TestLinkToken(t *testing.T) {
	v := Vars{FirstName: "Amina", Link: "https://marketflow.codevertexafrica.com/r/abc"}
	if got := Render("{first_name}, your year: {link}", v); got != "Amina, your year: https://marketflow.codevertexafrica.com/r/abc" {
		t.Fatalf("got %q", got)
	}
	if back := VarsFromMap(v.Map()); back.Link != v.Link {
		t.Fatalf("link lost on the recipient row: %+v", back)
	}
	if _, ok := (Vars{FirstName: "A"}).Map()["link"]; ok {
		t.Fatal("an empty link must not be stored")
	}
	if err := ValidateText(map[string]string{"sms.body": "See {link}"}); err != nil {
		t.Fatal(err)
	}
	if !ContentUsesLink(map[string]any{"sms": map[string]any{"body": "See {link}"}}) {
		t.Fatal("{link} in the SMS body not seen")
	}
	if ContentUsesLink(map[string]any{"sms": map[string]any{"body": "Hi {first_name}"}}) {
		t.Fatal("a message without {link} needs no links")
	}
	if !ContentUsesLink(map[string]any{"whatsapp": map[string]any{"template": "broadcast_year_recap_v1", "params": []any{"first_name"}, "buttons": []any{"link_path"}}}) {
		t.Fatal("a WhatsApp button taking link_path needs links")
	}
	if ContentUsesLink(map[string]any{"whatsapp": map[string]any{"template": "broadcast_update_v1", "params": []any{"first_name"}}}) {
		t.Fatal("a WhatsApp template without a link button needs no links")
	}
}

// A WhatsApp URL button keeps the host fixed, so it takes the link's path (and query).
func TestLinkPath(t *testing.T) {
	cases := map[string]string{
		"https://marketflow.codevertexafrica.com/r/abc-_123":  "r/abc-_123",
		" https://marketflow.codevertexafrica.com/r/abc?x=1 ": "r/abc?x=1",
		"https://marketflow.codevertexafrica.com/":            "",
		"r/abc":                         "",
		"javascript:alert(1)":           "",
		"":                              "",
		"ftp://marketflow.example/r/ab": "",
	}
	for in, want := range cases {
		if got := LinkPath(in); got != want {
			t.Errorf("LinkPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUnknownTokensAndValidate(t *testing.T) {
	if u := UnknownTokens("Hi {firstname} and {first_name} {firstname}"); len(u) != 1 || u[0] != "firstname" {
		t.Fatalf("got %v", u)
	}
	if err := ValidateText(map[string]string{"email.body": "Hi {first_name}", "sms.body": "Hi {fname}"}); err == nil || !strings.Contains(err.Error(), "{fname} in sms.body") {
		t.Fatalf("expected error naming the field, got %v", err)
	}
	if err := ValidateText(map[string]string{"email.body": "Hi {first_name} from {sender_name}"}); err != nil {
		t.Fatal(err)
	}
}

func TestMarketingConsentRules(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name               string
		consent            *bool
		basis              string
		recorded, attested bool
		want               string
	}{
		{"not tracked (tenants, staff)", nil, "", false, false, ""},
		{"opted in with a record", &yes, "", true, false, ""},
		{"opted in, older contact, no attestation", &yes, "", false, false, "no recorded marketing consent"},
		{"opted in, older contact, sender attests", &yes, "", false, true, ""},
		{"opted out, even with an attestation", &no, "", true, true, "opted out of marketing"},
		{"never asked, greetings only, even with an attestation", &no, "default", false, true, "has not agreed to offers"},
		{"agreed", &yes, "agreed", false, false, ""},
		{"switched on with no record", &yes, "unrecorded", false, false, "no recorded marketing consent"},
		{"turned it off, even with an attestation", &no, "turned_off", false, true, "opted out of marketing"},
		{"never asked, default switched off", &no, "not_agreed", false, true, "has not agreed to offers"},
	}
	for _, c := range cases {
		if got := marketingBlocked(c.consent, c.basis, c.recorded, c.attested); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestWithSMSOptOut(t *testing.T) {
	if got := WithSMSOptOut("Happy New Year"); got != "Happy New Year\nReply STOP to opt out" {
		t.Errorf("got %q", got)
	}
	if got := WithSMSOptOut("Offer ends Friday. Reply STOP to unsubscribe"); strings.Count(got, "STOP") != 1 {
		t.Errorf("must not add a second opt-out: %q", got)
	}
}

// A WhatsApp URL button may take only link_path.
func TestValidateWhatsAppButtons(t *testing.T) {
	s := &Service{}
	tenant := uuid.New()
	in := Input{Title: "Year in Review", Kind: "marketing", Channels: []string{"whatsapp"},
		Content: Content{WhatsApp: &WhatsAppContent{Template: "broadcast_year_recap_v1",
			Params: []string{"first_name", "sender_name"}, Buttons: []string{"link_path"}}},
		Audience: map[string]any{"type": AudienceTenantCustomers}}
	if err := s.Validate(in, Sender{TenantID: &tenant}); err != nil {
		t.Fatalf("a link_path button: %v", err)
	}
	in.Content.WhatsApp.Buttons = []string{"link"}
	if err := s.Validate(in, Sender{TenantID: &tenant}); err == nil || !strings.Contains(err.Error(), "link_path") {
		t.Fatalf("an unknown button value must be refused, got %v", err)
	}
}

package broadcasts

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/bengobox/notifications-api/internal/ent"
	entbroadcast "github.com/bengobox/notifications-api/internal/ent/broadcast"
)

// Channels follow what is valid on file: both valid gets every channel, email only gets email,
// phone only gets one phone channel (WhatsApp before SMS), nothing valid gets nothing.
func TestPersonChannels(t *testing.T) {
	all := []string{"email", "sms", "whatsapp"}
	cases := []struct {
		name            string
		channels        []string
		hasEmail, phone bool
		want            []string
	}{
		{"both valid", all, true, true, all},
		{"email only", all, true, false, []string{"email"}},
		{"phone only prefers whatsapp", all, false, true, []string{"whatsapp"}},
		{"phone only, sms broadcast", []string{"email", "sms"}, false, true, []string{"sms"}},
		{"email only, phone broadcast", []string{"whatsapp"}, true, false, nil},
		{"nothing valid", all, false, false, nil},
	}
	for _, c := range cases {
		if got := personChannels(c.channels, c.hasEmail, c.phone); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSelectCandidatesSkipsUnreachablePeople(t *testing.T) {
	b := &ent.Broadcast{Class: entbroadcast.ClassMarketing, Metadata: map[string]any{}}
	people := []Person{
		{Key: "both", Region: "KE", Emails: []Address{{Value: "a@b.co.ke"}}, Phones: []Address{{Value: "0712345678"}}},
		{Key: "email", Region: "KE", Emails: []Address{{Value: "c@d.co.ke"}}, Phones: []Address{{Value: "12"}}},
		{Key: "phone", Region: "KE", Emails: []Address{{Value: "broken"}}, Phones: []Address{{Value: "0722000111"}}},
		{Key: "none", Region: "KE", Emails: []Address{{Value: "broken"}}, Phones: []Address{{Value: "12"}}},
	}
	got := map[string][]string{}
	for _, c := range selectCandidates(b, people, []string{"email", "whatsapp"}, nil) {
		got[c.person.Key] = append(got[c.person.Key], c.channel)
	}
	want := map[string][]string{"both": {"email", "whatsapp"}, "email": {"email"}, "phone": {"whatsapp"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The platform's own tenant is the sender of platform broadcasts, never a recipient, and partner
// tenants on the exclusion list are never reached either.
func TestAuthReachLeavesOutThePlatformTenant(t *testing.T) {
	const platform = "4414b8d9-6b00-4ad1-a0b4-3094cbc5e398"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
			{"key": platform, "tenant_id": platform, "business_name": "CodeVertex Africa Limited"},
			{"key": "6f1c1f0e-0000-4000-8000-000000000001", "tenant_id": "6f1c1f0e-0000-4000-8000-000000000001", "business_name": "Urban Loft"},
			{"key": "6f1c1f0e-0000-4000-8000-000000000002", "tenant_id": "6f1c1f0e-0000-4000-8000-000000000002", "slug": "kura-hq", "business_name": "KURA"},
			{"key": "6f1c1f0e-0000-4000-8000-000000000003", "tenant_id": "6f1c1f0e-0000-4000-8000-000000000003", "slug": "mccl", "business_name": "Migori County Creameries"},
		}, "next": "6f1c1f0e-0000-4000-8000-000000000001"})
	}))
	defer srv.Close()
	a := &AuthReach{BaseURL: srv.URL, APIKey: "k", HTTP: srv.Client(), PlatformTenantID: platform, ExcludedTenants: []string{"masterspace", "kura", "mccl", "migori"}}
	people, next, err := a.Page(context.Background(), map[string]any{"type": AudiencePlatformTenants}, nil, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(people) != 1 || people[0].BusinessName != "Urban Loft" {
		t.Errorf("platform tenant and excluded partner tenants must be left out: %+v", people)
	}
	if next == "" {
		t.Error("paging cursor must still advance past a filtered page")
	}
}

// One admin who sits in several tenants (an FBO upline in each downline's tenant) must not swallow
// the other tenants' copies: the second tenant falls through to its own address. A placeholder
// login email is never chosen. A page processed again picks the same addresses as the first time.
func TestSelectCandidatesSharedAdminPlaceholderAndRerun(t *testing.T) {
	b := &ent.Broadcast{Class: entbroadcast.ClassTransactional, Metadata: map[string]any{}}
	people := []Person{
		{Key: "upline", Region: "KE", Emails: []Address{{Value: "upline@gmail.com", Verified: true}}},
		{Key: "downline", Region: "KE", Emails: []Address{{Value: "upline@gmail.com", Verified: true}, {Value: "downline@gmail.com", Verified: true}}},
		{Key: "phone-signup", Region: "KE", Emails: []Address{{Value: "p254700000001@placeholder.local", Verified: true}, {Value: "real@gmail.com", Verified: true}}},
	}
	pick := func(taken map[string]map[string]string) map[string]string {
		out := map[string]string{}
		for _, c := range selectCandidates(b, people, []string{"email"}, taken) {
			out[c.person.Key] = c.address
			if c.address != "" && !c.verified {
				t.Errorf("%s: verified flag lost", c.person.Key)
			}
		}
		return out
	}
	taken := map[string]map[string]string{}
	first := pick(taken)
	want := map[string]string{"upline": "upline@gmail.com", "downline": "downline@gmail.com", "phone-signup": "real@gmail.com"}
	if !reflect.DeepEqual(first, want) {
		t.Fatalf("first pass got %v, want %v", first, want)
	}
	// taken now holds what the first pass claimed, as the recipient table would.
	if again := pick(taken); !reflect.DeepEqual(again, want) {
		t.Errorf("re-run got %v, want %v", again, want)
	}
}

// A business number has no name behind it: the WhatsApp greeting uses the name the email greets,
// so one business is not "Dear Taka" by email and "Dear The Nook Busia BnB team" on WhatsApp.
func TestSelectCandidatesBusinessPhoneGreetsEmailName(t *testing.T) {
	b := &ent.Broadcast{Class: entbroadcast.ClassTransactional, Metadata: map[string]any{}}
	people := []Person{
		{Key: "nook", Region: "KE", BusinessName: "The Nook Busia BnB",
			Emails: []Address{{Value: "taka@gmail.com", Source: "owner", FirstName: "Taka"}},
			Phones: []Address{{Value: "0711000156", Source: "tenant"}}},
		{Key: "own", Region: "KE",
			Emails: []Address{{Value: "ann@gmail.com", FirstName: "Ann"}},
			Phones: []Address{{Value: "0722000740", FirstName: "Tracey"}}},
	}
	got := map[string]string{}
	for _, c := range selectCandidates(b, people, []string{"email", "whatsapp"}, nil) {
		got[c.person.Key+":"+c.channel] = c.first
	}
	want := map[string]string{"nook:email": "Taka", "nook:whatsapp": "Taka", "own:email": "Ann", "own:whatsapp": "Tracey"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// An email greeting lists everyone in the audience, in order: a phone-only customer shows with
// "no email on file" instead of vanishing (Hadia's New Year greeting listed 1 of 9 hosts).
func TestReviewListsPeopleWithoutAnAddress(t *testing.T) {
	b := &ent.Broadcast{Class: entbroadcast.ClassTransactional, Channels: []string{"email"},
		Metadata: map[string]any{"excluded": []any{"ryan"}}}
	res := fakeResolver{people: []Person{
		{Key: "ryan", Name: "Ryan", Region: "KE", Emails: []Address{{Value: "254700000288@placeholder.local"}},
			Phones: []Address{{Value: "0700000288"}}},
		{Key: "titus", Name: "Titus", Region: "KE", Emails: []Address{{Value: "titus@example.co.ke", FirstName: "Titus"}}},
		{Key: "walk-in", Name: "Walk-in", Region: "KE"},
	}}
	rows, next, err := Review(context.Background(), res, nil, b, "", 50)
	if err != nil || next != "" {
		t.Fatalf("review: %v, next %q", err, next)
	}
	type row struct {
		key, reason string
		sends, out  bool
	}
	var got []row
	for _, r := range rows {
		got = append(got, row{r.Key, r.Channels["email"].Reason, r.Channels["email"].Sends, r.Excluded})
	}
	want := []row{{"ryan", "no email on file", false, true}, {"titus", "", true, false}, {"walk-in", "no email on file", false, false}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// A customer who was never asked gets holiday and birthday greetings, and news and offers only after
// a yes (owner, 1 January 2027; Kenya's Data Protection (General) Regulations, 2021, regulation
// 15(4)). A greeting with an offer in it is an offer, and whoever turned messages off gets neither.
func TestGreetingsGoToAllAndOffersToThoseWhoAgreed(t *testing.T) {
	yes, no := true, false
	person := func(consent *bool, basis string, greet bool) Person {
		return Person{Key: "a", EmailConsent: consent, EmailBasis: basis, GreetEmail: greet, Emails: []Address{{Value: "a@gmail.com"}}}
	}
	broadcast := func(kind entbroadcast.Kind, body string) *ent.Broadcast {
		return &ent.Broadcast{Class: entbroadcast.ClassMarketing, Kind: kind, Content: contentMap(Content{
			Email:    &EmailContent{Subject: "Happy New Year", Body: body},
			WhatsApp: &WhatsAppContent{Template: "special_offer_v1", Params: []string{"first_name"}}})}
	}
	greeting := broadcast(entbroadcast.KindGreeting, "Dear {first_name}, a great year to you.")
	selling := broadcast(entbroadcast.KindGreeting, "Dear {first_name}, a great year to you. Enjoy 20% off this week.")
	news := broadcast(entbroadcast.KindAnnouncement, "Dear {first_name}, we have moved.")
	neverAsked, turnedOff, agreed := person(&no, "default", true), person(&no, "turned_off", false), person(&yes, "agreed", true)
	for _, c := range []struct {
		name string
		b    *ent.Broadcast
		p    Person
		want string
	}{
		{"greeting, never asked", greeting, neverAsked, ""},
		{"greeting, agreed", greeting, agreed, ""},
		{"greeting, turned off", greeting, turnedOff, "opted out of marketing"},
		{"greeting with an offer, never asked", selling, neverAsked, "has not agreed to offers"},
		{"greeting with an offer, agreed", selling, agreed, ""},
		{"news, never asked", news, neverAsked, "has not agreed to offers"},
	} {
		got := selectCandidates(c.b, []Person{c.p}, []string{"email"}, nil)
		if len(got) != 1 || got[0].reason != c.want || (got[0].address != "") != (c.want == "") {
			t.Errorf("%s: %+v, want reason %q", c.name, got, c.want)
		}
	}
}

// A person who emptied the WhatsApp box gets no marketing there, and their email and SMS stay.
func TestWhatsAppRefusal(t *testing.T) {
	yes := true
	phoneOnly := Person{Key: "a", Region: "KE", SMSConsent: &yes, SMSBasis: "agreed", WhatsAppRefused: true,
		Phones: []Address{{Value: "0712345678"}}}
	both := phoneOnly
	both.Key, both.EmailConsent, both.EmailBasis = "b", &yes, "agreed"
	both.Emails, both.Phones = []Address{{Value: "b@gmail.com"}}, []Address{{Value: "0712345679"}}
	got := func(class entbroadcast.Class, p Person, channels ...string) map[string]string {
		out := map[string]string{}
		for _, c := range selectCandidates(&ent.Broadcast{Class: class}, []Person{p}, channels, nil) {
			out[c.channel] = c.reason
		}
		return out
	}
	no := "said no to WhatsApp"
	for name, c := range map[string]struct{ got, want map[string]string }{
		"SMS instead":       {got(entbroadcast.ClassMarketing, phoneOnly, "whatsapp", "sms"), map[string]string{"sms": ""}},
		"nothing else":      {got(entbroadcast.ClassMarketing, phoneOnly, "whatsapp"), map[string]string{"whatsapp": no}},
		"email stays":       {got(entbroadcast.ClassMarketing, both, "email", "whatsapp"), map[string]string{"email": "", "whatsapp": no}},
		"service notice go": {got(entbroadcast.ClassTransactional, phoneOnly, "whatsapp"), map[string]string{"whatsapp": ""}},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s: %v, want %v", name, c.got, c.want)
		}
	}
}

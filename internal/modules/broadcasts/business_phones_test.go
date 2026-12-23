package broadcasts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

// The fake reads the request the way MarketFlow's WhatsAppNumbersInternal does (path, comma
// separated tenant_ids, X-API-Key) and answers in its shape.
func TestMarketflowBusinessPhonesRequestShape(t *testing.T) {
	a, b := uuid.NewString(), uuid.NewString()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/internal/tenants/whatsapp-numbers" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Header.Get("X-API-Key") != "k" {
			t.Errorf("missing service key")
		}
		ids := strings.Split(r.URL.Query().Get("tenant_ids"), ",")
		if len(ids) != 2 || ids[0] != a || ids[1] != b {
			t.Errorf("tenant_ids %v", ids)
		}
		_, _ = w.Write([]byte(`{"data":[{"tenant_id":"` + a + `","whatsapp_number":" +254711000250 "}]}`))
	}))
	defer srv.Close()

	got, err := NewMarketflowBusinessPhones(srv.URL+"/", "k", zap.NewNop()).WhatsAppNumbers(context.Background(), []string{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[a] != "+254711000250" {
		t.Fatalf("got %v", got)
	}
	if NewMarketflowBusinessPhones("", "k", nil) != nil || NewMarketflowBusinessPhones(srv.URL, "", nil) != nil {
		t.Error("an unconfigured MarketFlow gives no fallback")
	}
}

// A MarketFlow without the route answers 404: an error, never a silent empty answer.
func TestMarketflowBusinessPhonesOldMarketflow(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if _, err := NewMarketflowBusinessPhones(srv.URL, "k", nil).WhatsAppNumbers(context.Background(), []string{uuid.NewString()}); err == nil {
		t.Fatal("404 must be an error")
	}
}

type fakeBusinessPhones struct {
	numbers map[string]string
	err     error
	asked   [][]string
}

func (f *fakeBusinessPhones) WhatsAppNumbers(_ context.Context, ids []string) (map[string]string, error) {
	f.asked = append(f.asked, ids)
	return f.numbers, f.err
}

func TestAddBusinessPhones(t *testing.T) {
	flavia, moses := uuid.New(), uuid.New()
	people := []Person{
		{Key: "f", RecipientTenantID: &flavia, Region: "KE", Emails: []Address{{Value: "flavia@gmail.com", FirstName: "Flavia"}}},
		{Key: "m", RecipientTenantID: &moses, Region: "KE", Phones: []Address{{Value: "0722000797"}}},
	}
	src := &fakeBusinessPhones{numbers: map[string]string{flavia.String(): "+254711000250", moses.String(): "+254799999999"}}
	addBusinessPhones(context.Background(), src, nil, people)

	if len(src.asked) != 1 || len(src.asked[0]) != 1 || src.asked[0][0] != flavia.String() {
		t.Fatalf("only tenants without a number are looked up, once: %v", src.asked)
	}
	if len(people[0].Phones) != 1 || people[0].Phones[0].Value != "+254711000250" ||
		people[0].Phones[0].Source != "business_whatsapp" || people[0].Phones[0].FirstName != "Flavia" || people[0].Phones[0].Verified {
		t.Errorf("Flavia: %+v", people[0].Phones)
	}
	if len(people[1].Phones) != 1 {
		t.Errorf("a business with a number keeps only its own: %+v", people[1].Phones)
	}

	// MarketFlow down: the page goes out unchanged (email only for those businesses).
	people[0].Phones = nil
	addBusinessPhones(context.Background(), &fakeBusinessPhones{err: errors.New("down")}, zap.NewNop(), people)
	if len(people[0].Phones) != 0 {
		t.Errorf("a failed lookup adds nothing: %+v", people[0].Phones)
	}
	// No source configured: nothing happens.
	addBusinessPhones(context.Background(), nil, nil, people)
}

func TestMissingChannelReason(t *testing.T) {
	none := Person{Key: "b", Region: "KE", Emails: []Address{{Value: "ben@gmail.com"}}}
	if r := missingChannelReason(none, "whatsapp", nil); r != "no number on file" {
		t.Errorf("no phone: %q", r)
	}
	withPhone := Person{Key: "t", Region: "KE", Phones: []Address{{Value: "0711000740"}}}
	if r := missingChannelReason(withPhone, "email", nil); r != "no email on file" {
		t.Errorf("no email: %q", r)
	}
	if r := missingChannelReason(withPhone, "sms", map[string]ReviewChannel{"whatsapp": {Sends: true}}); r != "sent on WhatsApp instead" {
		t.Errorf("sms beside whatsapp: %q", r)
	}
	if r := missingChannelReason(withPhone, "whatsapp", nil); r != "number already used for another recipient" {
		t.Errorf("taken number: %q", r)
	}
}

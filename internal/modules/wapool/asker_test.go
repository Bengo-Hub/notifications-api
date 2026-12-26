package wapool

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

type sent struct {
	body string
	meta map[string]any
}

func newAsker(t *testing.T, ans *Answer, lookupErr *error) (*Asker, *[]sent, *[]string) {
	t.Helper()
	r, _ := newRouter(t)
	out, filed := &[]sent{}, &[]string{}
	return &Asker{
		Router: r,
		Config: func(context.Context) (Config, bool) {
			return Config{PhoneNumberID: "pool-1", UseCases: []string{"fbo"}, AskDailyLimit: 2}, true
		},
		Lookup: func(context.Context, string, string, string) (Answer, error) {
			if lookupErr != nil && *lookupErr != nil {
				return Answer{}, *lookupErr
			}
			return *ans, nil
		},
		Send: func(_ context.Context, _, _, body string, meta map[string]any) error {
			*out = append(*out, sent{body, meta})
			return nil
		},
		Record: func(_ context.Context, id uuid.UUID, m Inbound) error {
			*filed = append(*filed, id.String()+" "+m.Text)
			return nil
		},
		Name: func(context.Context, uuid.UUID) string { return "Jane Aloe" },
		Log:  zap.NewNop(),
	}, out, filed
}

func msg(id, text string) Inbound {
	return Inbound{PhoneNumberID: "pool-1", MessageID: id, From: "254712000111", Text: text}
}

func TestAskerOffersMatchesThenFilesTheFirstQuestionWithThePickedBusiness(t *testing.T) {
	tenant := uuid.New()
	ans := &Answer{Matches: []Business{{TenantID: tenant.String(), Name: "Jane Aloe"}}}
	a, out, filed := newAsker(t, ans, nil)
	ctx := context.Background()

	if err := a.Handle(ctx, msg("wamid.1", "do you have aloe gel?")); err != nil {
		t.Fatal(err)
	}
	if len(*out) != 1 || len(*filed) != 0 {
		t.Fatalf("want one question and nothing filed, got %d sent, %d filed", len(*out), len(*filed))
	}
	rows := (*out)[0].meta["interactive_list_rows"].([]map[string]any)
	if rows[0]["id"] != "pool:"+tenant.String() {
		t.Fatalf("row id = %v", rows[0]["id"])
	}

	*ans = Answer{TenantID: tenant.String()}
	if err := a.Handle(ctx, msg("wamid.2", "Jane Aloe")); err != nil {
		t.Fatal(err)
	}
	want := []string{tenant.String() + " do you have aloe gel?", tenant.String() + " Jane Aloe"}
	if strings.Join(*filed, "|") != strings.Join(want, "|") {
		t.Fatalf("filed = %v", *filed)
	}
	if got := a.Router.Resolve(ctx, "254712000111", ""); got != tenant.String() {
		t.Fatalf("next message routes to %q", got)
	}
}

func TestAskerHandlesAMessageOnceAndRetriesAFailure(t *testing.T) {
	down := errors.New("crm down")
	lookupErr := down
	a, out, _ := newAsker(t, &Answer{}, &lookupErr)
	ctx := context.Background()

	if err := a.Handle(ctx, msg("wamid.1", "hi")); !errors.Is(err, down) {
		t.Fatalf("err = %v", err)
	}
	lookupErr = nil
	for range 2 {
		if err := a.Handle(ctx, msg("wamid.1", "hi")); err != nil {
			t.Fatal(err)
		}
	}
	if len(*out) != 1 {
		t.Fatalf("sent %d times, want once", len(*out))
	}
}

func TestAskerStopsAskingAtTheDailyLimit(t *testing.T) {
	a, out, _ := newAsker(t, &Answer{}, nil)
	for _, id := range []string{"a", "b", "c", "d"} {
		if err := a.Handle(context.Background(), msg(id, "hello")); err != nil {
			t.Fatal(err)
		}
	}
	if len(*out) != 2 {
		t.Fatalf("asked %d times, want 2", len(*out))
	}
}

func TestParseInbound(t *testing.T) {
	m, err := ParseInbound([]byte(`{"payload":{"wa_message_id":"w","from":"254","text":"hi","reply_id":"pool:x","received_at":"2026-12-26T00:00:00Z"}}`))
	if err != nil || m.MessageID != "w" || m.ReplyID != "pool:x" {
		t.Fatalf("got %+v, %v", m, err)
	}
}

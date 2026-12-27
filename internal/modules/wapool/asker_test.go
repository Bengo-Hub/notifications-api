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
			return Config{PhoneNumberID: "pool-1", UseCases: []string{"fbo"}, AskDailyLimit: 3}, true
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

func TestAskerFollowsTheConversationThenFilesAllOfIt(t *testing.T) {
	tenant := uuid.New()
	ans := &Answer{}
	a, out, filed := newAsker(t, ans, nil)
	ctx := context.Background()

	if err := a.Handle(ctx, msg("wamid.1", "do you have aloe gel?")); err != nil {
		t.Fatal(err)
	}
	if len(*out) != 1 || len(*filed) != 0 {
		t.Fatalf("want one question and nothing filed, got %d sent, %d filed", len(*out), len(*filed))
	}
	first := (*out)[0].body
	if !strings.Contains(first, "type their full name") || strings.Contains(strings.ToLower(first), "shared") {
		t.Fatalf("greeting = %q", first)
	}

	// A name nobody has: the greeting is not repeated.
	if err := a.Handle(ctx, msg("wamid.2", "Jayne Alo")); err != nil {
		t.Fatal(err)
	}
	if second := (*out)[1].body; second == first || !strings.Contains(second, "could not match") {
		t.Fatalf("second reply = %q", second)
	}

	// A close name is offered for one tap.
	*ans = Answer{Named: true, Matches: []Business{{TenantID: tenant.String(), Name: "Jane Aloe", Detail: "Aloe Glow"}}}
	if err := a.Handle(ctx, msg("wamid.3", "Jane")); err != nil {
		t.Fatal(err)
	}
	if third := (*out)[2].body; !strings.HasPrefix(third, "Did you mean Jane Aloe?") {
		t.Fatalf("third reply = %q", third)
	}
	rows := (*out)[2].meta["interactive_list_rows"].([]map[string]any)
	if rows[0]["id"] != "pool:"+tenant.String() || rows[0]["description"] != "Aloe Glow" {
		t.Fatalf("row = %v", rows[0])
	}

	*ans = Answer{TenantID: tenant.String(), Name: "Jane Aloe"}
	if err := a.Handle(ctx, msg("wamid.4", "Jane Aloe")); err != nil {
		t.Fatal(err)
	}
	if last := (*out)[3].body; !strings.Contains(last, "chatting with *Jane Aloe*") {
		t.Fatalf("confirmation = %q", last)
	}
	var want []string
	for _, text := range []string{"do you have aloe gel?", "Jayne Alo", "Jane", "Jane Aloe"} {
		want = append(want, tenant.String()+" "+text)
	}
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

func TestAskerGreetsAgainWhenTheGreetingWasNotSent(t *testing.T) {
	a, out, _ := newAsker(t, &Answer{}, nil)
	send, down := a.Send, true
	a.Send = func(ctx context.Context, id, to, body string, meta map[string]any) error {
		if down {
			return errors.New("meta down")
		}
		return send(ctx, id, to, body, meta)
	}
	if err := a.Handle(context.Background(), msg("w1", "hi")); err == nil {
		t.Fatal("a failed send must be tried again")
	}
	down = false
	if err := a.Handle(context.Background(), msg("w1", "hi")); err != nil {
		t.Fatal(err)
	}
	if len(*out) != 1 || !strings.HasPrefix((*out)[0].body, defaultIntro) {
		t.Fatalf("sent %+v", *out)
	}
}

func TestAskerStopsAskingAtTheDailyLimit(t *testing.T) {
	a, out, _ := newAsker(t, &Answer{}, nil)
	for _, id := range []string{"a", "b", "c", "d"} {
		if err := a.Handle(context.Background(), msg(id, "hello")); err != nil {
			t.Fatal(err)
		}
	}
	if len(*out) != 3 {
		t.Fatalf("asked %d times, want 3", len(*out))
	}
}

func TestParseInbound(t *testing.T) {
	m, err := ParseInbound([]byte(`{"payload":{"wa_message_id":"w","from":"254","text":"hi","reply_id":"pool:x","received_at":"2026-12-26T00:00:00Z"}}`))
	if err != nil || m.MessageID != "w" || m.ReplyID != "pool:x" {
		t.Fatalf("got %+v, %v", m, err)
	}
}

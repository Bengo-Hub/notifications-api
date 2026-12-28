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

// handed is what the business's assistant, or its owner, gets for each filed chat.
type handed struct {
	tenant      uuid.UUID
	text        string
	canReply    bool
	connectedAs string
}

func newAsker(t *testing.T, ans *Answer, lookupErr *error) (*Asker, *[]sent, *[]string) {
	a, out, filed, _ := newAskerWith(t, ans, lookupErr, true)
	return a, out, filed
}

func newAskerWith(t *testing.T, ans *Answer, lookupErr *error, canReply bool) (*Asker, *[]sent, *[]string, *[]handed) {
	t.Helper()
	r, _ := newRouter(t)
	out, filed, on := &[]sent{}, &[]string{}, &[]handed{}
	return &Asker{
		Router: r,
		Config: func(context.Context) (Config, bool) {
			return Config{PhoneNumberID: "pool-1", UseCases: []string{"fbo"}, AskDailyLimit: 3}, true
		},
		Lookup: func(context.Context, Inbound) (Answer, error) {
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
		CanReply:     func(context.Context, uuid.UUID) bool { return canReply },
		Ready:        func(context.Context, Config) ([]uuid.UUID, error) { return nil, nil },
		HasOwnNumber: func(context.Context, uuid.UUID) bool { return false },
		Filed: func(_ context.Context, id uuid.UUID, m Inbound, can bool) {
			*on = append(*on, handed{id, m.Text, can, m.ConnectedAs})
		},
		Name: func(context.Context, uuid.UUID) string { return "Jane Aloe" },
		Log:  zap.NewNop(),
	}, out, filed, on
}

// inChat is a message from a person already in a chat with tenant.
func inChat(tenant uuid.UUID, id, text string) Inbound {
	m := msg(id, text)
	m.TenantID = tenant.String()
	return m
}

func TestAskerMovesTheChatToAnotherBusinessByName(t *testing.T) {
	jane, brian := uuid.New(), uuid.New()
	ans := &Answer{}
	a, out, filed, on := newAskerWith(t, ans, nil, true)
	ctx := context.Background()

	// An ordinary message stays, and nothing is said about it.
	if err := a.Handle(ctx, inChat(jane, "w1", "how much is the gel?")); err != nil {
		t.Fatal(err)
	}
	if len(*out) != 0 || len(*on) != 1 || (*on)[0].tenant != jane || (*on)[0].connectedAs != "" {
		t.Fatalf("sent %v, handed on %v", *out, *on)
	}

	*ans = Answer{TenantID: brian.String(), Name: "Brian Kariba"}
	if err := a.Handle(ctx, inChat(jane, "w2", "Hello Brian")); err != nil {
		t.Fatal(err)
	}
	if got := (*filed)[len(*filed)-1]; got != brian.String()+" Hello Brian" {
		t.Fatalf("filed = %q, want it only with Brian", got)
	}
	if body := (*out)[0].body; !strings.Contains(body, "chatting with *Brian Kariba*, your authorised Forever Living Products distributor and wellness coach.") {
		t.Fatalf("confirmation = %q", body)
	}
	if last := (*on)[1]; last.connectedAs != "Brian Kariba" {
		t.Fatalf("handed on %+v, want who they were just connected with", last)
	}
	if got, sure := a.Router.Resolve(ctx, "254712000111", ""); got != brian.String() || sure {
		t.Fatalf("next message routes to %q (sure %v)", got, sure)
	}

	// A reply to one of Jane's own messages is Jane's, whatever it says.
	reply := inChat(jane, "w3", "Hello Brian")
	reply.Sure = true
	if err := a.Handle(ctx, reply); err != nil {
		t.Fatal(err)
	}
	if last := (*on)[len(*on)-1]; last.tenant != jane {
		t.Fatalf("a reply to Jane went to %v", last.tenant)
	}
}

func TestAskerOffersAnotherBusinessAndWaitsForTheChoice(t *testing.T) {
	jane, brian := uuid.New(), uuid.New()
	offered := Answer{Named: true, Matches: []Business{{TenantID: brian.String(), Name: "Brian Kariba"}}}
	tap := func(id string, tenant uuid.UUID, title string) Inbound {
		m := inChat(jane, id, title)
		m.ReplyID = pickPrefix + tenant.String()
		return m
	}
	for name, c := range map[string]struct {
		next   Inbound
		answer Answer
		tenant uuid.UUID
		said   string
	}{
		"picks the other": {tap("w2", brian, "Brian Kariba"), Answer{TenantID: brian.String(), Name: "Brian Kariba"}, brian, "Brian"},
		"stays":           {tap("w2", jane, "Jane Aloe"), Answer{TenantID: jane.String(), Name: "Jane Aloe"}, jane, "Brian"},
		"keeps typing":    {inChat(jane, "w2", "is the gel there?"), Answer{}, jane, "Brian\nis the gel there?"},
	} {
		ans := offered
		a, out, filed, on := newAskerWith(t, &ans, nil, true)
		ctx := context.Background()
		if err := a.Handle(ctx, inChat(jane, "w1", "Brian")); err != nil {
			t.Fatal(err)
		}
		if len(*out) != 1 || !strings.Contains((*out)[0].body, "talk to Brian Kariba?") || len(*filed) != 0 || len(*on) != 0 {
			t.Fatalf("%s: sent %v, filed %v", name, *out, *filed)
		}
		rows := (*out)[0].meta["interactive_list_rows"].([]map[string]any)
		if len(rows) != 2 || rows[1]["id"] != pickPrefix+jane.String() {
			t.Fatalf("%s: rows = %v, want a way to stay", name, rows)
		}
		ans = c.answer
		if err := a.Handle(ctx, c.next); err != nil {
			t.Fatal(err)
		}
		if len(*on) != 1 || (*on)[0].tenant != c.tenant || (*on)[0].text != c.said {
			t.Fatalf("%s: handed on %+v", name, *on)
		}
		if left := a.Router.Held(ctx, "254712000111"); len(left) != 0 {
			t.Fatalf("%s: still held %v", name, left)
		}
	}
}

func TestAskerKeepsTheChatWhenNamesCannotBeRead(t *testing.T) {
	jane, down := uuid.New(), errors.New("crm down")
	a, out, _, on := newAskerWith(t, &Answer{}, &down, true)
	if err := a.Handle(context.Background(), inChat(jane, "w1", "Hello Brian")); err != nil {
		t.Fatal(err)
	}
	if len(*out) != 0 || len(*on) != 1 || (*on)[0].tenant != jane {
		t.Fatalf("sent %v, handed on %v", *out, *on)
	}
}

// A business that cannot pay for a reply is not said to be chatting, and is told somebody waits.
func TestAskerWithoutCredits(t *testing.T) {
	jane := uuid.New()
	a, out, _, on := newAskerWith(t, &Answer{TenantID: jane.String(), Name: "Jane Aloe"}, nil, false)
	if err := a.Handle(context.Background(), msg("w1", "Hello Jane")); err != nil {
		t.Fatal(err)
	}
	if body := (*out)[0].body; strings.Contains(body, "now chatting") || !strings.Contains(body, "passed your message to *Jane Aloe*") {
		t.Fatalf("confirmation = %q", body)
	}
	if len(*on) != 1 || (*on)[0].canReply {
		t.Fatalf("handed on %+v", *on)
	}
}

// A business that linked its own number answers there: the person is told where, once a day in a
// chat already going, and nobody answers for it here.
func TestAskerPointsToTheBusinesssOwnNumber(t *testing.T) {
	jane := uuid.New()
	ans := &Answer{TenantID: jane.String(), Name: "Jane Aloe"}
	a, out, filed, on := newAskerWith(t, ans, nil, true)
	number, reads := "254712000222", 0
	a.HasOwnNumber = func(context.Context, uuid.UUID) bool { return true }
	a.OwnNumber = func(context.Context, uuid.UUID) string { reads++; return number }
	ctx := context.Background()

	if err := a.Handle(ctx, msg("w1", "Hello Jane")); err != nil {
		t.Fatal(err)
	}
	if body := (*out)[0].body; !strings.Contains(body, "*Jane Aloe*") || !strings.Contains(body, "https://wa.me/254712000222") ||
		strings.Contains(body, "chatting with") || strings.Contains(strings.ToLower(body), "shared") {
		t.Fatalf("told %q", body)
	}
	*ans = Answer{}
	for _, id := range []string{"w2", "w3"} {
		if err := a.Handle(ctx, inChat(jane, id, "is the gel there?")); err != nil {
			t.Fatal(err)
		}
	}
	if len(*out) != 1 || reads != 1 {
		t.Fatalf("told %d times in a day and asked Meta %d times, want once", len(*out), reads)
	}
	if len(*filed) != 3 || len(*on) != 0 {
		t.Fatalf("filed %v, handed on %v: want all three in the inbox and no answer here", *filed, *on)
	}

	// Asking by name again is answered again, and an unreadable number is not made up.
	number = ""
	*ans = Answer{TenantID: jane.String(), Name: "Jane Aloe"}
	if err := a.Handle(ctx, msg("w4", "Hello Jane")); err != nil {
		t.Fatal(err)
	}
	if body := (*out)[1].body; strings.Contains(body, "wa.me") || !strings.Contains(body, "passed your message to *Jane Aloe*") {
		t.Fatalf("told %q", body)
	}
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
	if !strings.Contains(first, "contacting Forever Living Products East Africa.") || !strings.Contains(first, "type their full name") ||
		strings.Contains(strings.ToLower(first), "shared") {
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
	if got, _ := a.Router.Resolve(ctx, "254712000111", ""); got != tenant.String() {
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

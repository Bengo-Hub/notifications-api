package wapool

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func from(phone, id, text string) Inbound {
	m := msg(id, text)
	m.From = phone
	return m
}

func hasAnyone(s sent) bool {
	rows, _ := s.meta["interactive_list_rows"].([]map[string]any)
	return slices.ContainsFunc(rows, func(r map[string]any) bool { return r["id"] == pickAnyone })
}

func TestPeopleWhoWantAnyoneGoInTurn(t *testing.T) {
	x, y, late, broke := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	ready := []uuid.UUID{x, y, broke}
	a, out, _, on := newAskerWith(t, &Answer{Anyone: true}, nil, true)
	a.Ready = func(context.Context, Config) ([]uuid.UUID, error) { return ready, nil }
	a.CanReply = func(_ context.Context, id uuid.UUID) bool { return id != broke }
	ctx := context.Background()

	var got []uuid.UUID
	next := func() uuid.UUID {
		t.Helper()
		n := len(got)
		time.Sleep(2 * time.Millisecond) // turns are kept to the millisecond
		phone := fmt.Sprintf("2547120001%02d", n)
		if err := a.Handle(ctx, from(phone, fmt.Sprintf("w%d", n), "any distributor please")); err != nil {
			t.Fatal(err)
		}
		if len(*on) != n+1 {
			t.Fatalf("person %d was not handed on: sent %v", n, *out)
		}
		id := (*on)[n].tenant
		if routed, _ := a.Router.Resolve(ctx, phone, ""); routed != id.String() {
			t.Fatalf("person %d: the next message goes to %q, want %v", n, routed, id)
		}
		got = append(got, id)
		return id
	}
	for range 4 {
		next()
	}
	if want := []uuid.UUID{x, y, x, y}; !slices.Equal(got, want) {
		t.Fatalf("turns = %v, want %v and never the one that cannot answer (%v)", got, want, broke)
	}
	// One that has just bought credits has waited longest.
	ready = append(ready, late)
	if id := next(); id != late {
		t.Fatalf("new business: %v, want %v", id, late)
	}
	if id := next(); id != x {
		t.Fatalf("after the new business: %v, want %v", id, x)
	}
	if body := (*out)[0].body; !strings.Contains(body, "now chatting with *Jane Aloe*") {
		t.Fatalf("confirmation = %q", body)
	}
}

// Somebody who already knows the person comes before whoever is next in turn.
func TestAnyoneIsFirstSomebodyWhoKnowsThem(t *testing.T) {
	x, knows := uuid.New(), uuid.New()
	a, _, _, on := newAskerWith(t, &Answer{Anyone: true, Matches: []Business{{TenantID: knows.String(), Name: "Brian"}}}, nil, true)
	a.Ready = func(context.Context, Config) ([]uuid.UUID, error) { return []uuid.UUID{x, knows}, nil }
	if err := a.Handle(context.Background(), msg("w1", "any distributor")); err != nil {
		t.Fatal(err)
	}
	if len(*on) != 1 || (*on)[0].tenant != knows {
		t.Fatalf("handed on %+v, want %v", *on, knows)
	}
}

// A person who never says who they want is asked twice, with a row to tap for anyone, then taken
// to the next business with everything they wrote.
func TestNoNameIsAskedTwiceThenGoesInTurn(t *testing.T) {
	x := uuid.New()
	for name, third := range map[string]Inbound{
		"keeps typing": msg("w3", "for dry skin"),
		"taps":         {PhoneNumberID: "pool-1", MessageID: "w3", From: "254712000111", Text: anyoneRow.Name, ReplyID: pickAnyone},
	} {
		a, out, filed, on := newAskerWith(t, &Answer{}, nil, true)
		a.Ready = func(context.Context, Config) ([]uuid.UUID, error) { return []uuid.UUID{x}, nil }
		ctx := context.Background()
		for i, text := range []string{"hello", "do you have a gel?"} {
			if err := a.Handle(ctx, msg(fmt.Sprintf("w%d", i+1), text)); err != nil {
				t.Fatal(err)
			}
			if len(*on) != 0 || !hasAnyone((*out)[i]) || !strings.Contains((*out)[i].body, "nobody in mind") {
				t.Fatalf("%s: message %d: sent %+v, handed on %v", name, i+1, *out, *on)
			}
		}
		if err := a.Handle(ctx, third); err != nil {
			t.Fatal(err)
		}
		want := "hello\ndo you have a gel?"
		if !third.tapped() {
			want += "\nfor dry skin"
		}
		if len(*on) != 1 || (*on)[0].tenant != x || (*on)[0].text != want || len(*filed) != 3 {
			t.Fatalf("%s: handed on %+v, filed %v", name, *on, *filed)
		}
	}
}

func TestATapOnAnyoneNeedsNoWaiting(t *testing.T) {
	x := uuid.New()
	a, _, _, on := newAskerWith(t, &Answer{}, nil, true)
	a.Ready = func(context.Context, Config) ([]uuid.UUID, error) { return []uuid.UUID{x}, nil }
	tap := msg("w1", anyoneRow.Name)
	tap.ReplyID = pickAnyone
	if err := a.Handle(context.Background(), tap); err != nil {
		t.Fatal(err)
	}
	if len(*on) != 1 || (*on)[0].tenant != x {
		t.Fatalf("handed on %+v", *on)
	}
}

// While no business can answer, people are asked for a name and offered nothing else.
func TestAnyoneIsAskedForANameWhileNobodyCanAnswer(t *testing.T) {
	for name, ready := range map[string]func(context.Context, Config) ([]uuid.UUID, error){
		"none has credits":  func(context.Context, Config) ([]uuid.UUID, error) { return nil, nil },
		"credits not read":  func(context.Context, Config) ([]uuid.UUID, error) { return nil, errors.New("down") },
		"refused when used": func(context.Context, Config) ([]uuid.UUID, error) { return []uuid.UUID{uuid.New()}, nil },
	} {
		a, out, _, on := newAskerWith(t, &Answer{Anyone: true}, nil, false)
		a.Ready = ready
		if err := a.Handle(context.Background(), msg("w1", "any distributor")); err != nil {
			t.Fatal(err)
		}
		if len(*on) != 0 || len(*out) != 1 || hasAnyone((*out)[0]) || !strings.HasSuffix((*out)[0].body, "we will connect you.") {
			t.Fatalf("%s: sent %+v, handed on %v", name, *out, *on)
		}
	}
}

// A name that could be somebody is always asked about, however often the person wrote.
func TestANearNameIsNeverGivenAway(t *testing.T) {
	a, out, _, on := newAskerWith(t, &Answer{Named: true, Matches: []Business{{TenantID: uuid.NewString(), Name: "Jane Aloe"}}}, nil, true)
	a.Ready = func(context.Context, Config) ([]uuid.UUID, error) { return []uuid.UUID{uuid.New()}, nil }
	for i := range 3 {
		if err := a.Handle(context.Background(), msg(fmt.Sprintf("w%d", i), "Jayne")); err != nil {
			t.Fatal(err)
		}
	}
	if len(*on) != 0 || len(*out) != 3 || hasAnyone((*out)[2]) {
		t.Fatalf("sent %+v, handed on %v", *out, *on)
	}
}

// A message tried again after a fault goes to the business that has part of it, not to the next.
func TestARetryKeepsTheTurn(t *testing.T) {
	x, y := uuid.New(), uuid.New()
	a, _, filed, on := newAskerWith(t, &Answer{Anyone: true}, nil, true)
	a.Ready = func(context.Context, Config) ([]uuid.UUID, error) { return []uuid.UUID{x, y}, nil }
	record, down := a.Record, true
	a.Record = func(ctx context.Context, id uuid.UUID, m Inbound) error {
		if down {
			return errors.New("db down")
		}
		return record(ctx, id, m)
	}
	ctx := context.Background()
	if err := a.Handle(ctx, msg("w1", "anyone there?")); err == nil {
		t.Fatal("a message that was not filed must be tried again")
	}
	down = false
	if err := a.Handle(ctx, msg("w1", "anyone there?")); err != nil {
		t.Fatal(err)
	}
	if len(*on) != 1 || (*on)[0].tenant != x || len(*filed) != 1 {
		t.Fatalf("handed on %+v, filed %v, want %v", *on, *filed, x)
	}
}

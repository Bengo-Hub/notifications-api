package wapool

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func newRouter(t *testing.T) (*Router, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	return NewRouter(redis.NewClient(&redis.Options{Addr: mr.Addr()})), mr
}

func TestResolveRepliedMessageBeatsLastSender(t *testing.T) {
	r, mr := newRouter(t)
	ctx := context.Background()
	r.Remember(ctx, "+254 712 000111", "fbo-a", "wamid.A")
	mr.FastForward(time.Second)
	r.Remember(ctx, "254712000111", "fbo-b", "wamid.B")

	if got, sure := r.Resolve(ctx, "254712000111", "wamid.A"); got != "fbo-a" || !sure {
		t.Fatalf("reply to A's message: got %q (sure %v)", got, sure)
	}
	if got, sure := r.Resolve(ctx, "254712000111", ""); got != "fbo-b" || sure {
		t.Fatalf("no reply context: got %q (sure %v), want the last sender", got, sure)
	}
}

// A business hears about a waiting person once a day, and about a limited number of people.
func TestNoticeOncePerPersonAndDay(t *testing.T) {
	r, _ := newRouter(t)
	ctx := context.Background()
	allow := func(phone string) bool {
		ok, err := r.AllowNotice(ctx, "fbo-a", phone, 2)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !allow("254711111111") || allow("+254 711 111 111") || !allow("254722222222") || allow("254733333333") {
		t.Fatal("want each person once and two people at most")
	}
	r.ForgetNotice(ctx, "fbo-a", "254722222222")
	r.ForgetNotice(ctx, "fbo-a", "254733333333")
	if !allow("254722222222") {
		t.Fatal("a notice that was not sent may be tried again")
	}
}

func TestResolveUnknownPhone(t *testing.T) {
	r, _ := newRouter(t)
	if got, _ := r.Resolve(context.Background(), "254700000000", "wamid.none"); got != "" {
		t.Fatalf("got %q, want unknown", got)
	}
}

// Another customer's message id never routes this person to that FBO.
func TestResolveIgnoresAnotherPersonsMessageID(t *testing.T) {
	r, _ := newRouter(t)
	ctx := context.Background()
	r.Remember(ctx, "254711111111", "fbo-a", "wamid.A")
	if got, _ := r.Resolve(ctx, "254722222222", "wamid.A"); got != "" {
		t.Fatalf("got %q, want unknown", got)
	}
}

func TestConfigMembership(t *testing.T) {
	c, ok := ParseConfig(`{"phone_number_id":"150","waba_id":"263","use_cases":["fbo"]}`)
	if !ok || !c.Member("FBO") || c.Member("retail") || c.Member("") {
		t.Fatalf("config %+v ok=%v", c, ok)
	}
	for _, bad := range []string{"", "{", `{"use_cases":["fbo"]}`, `{"phone_number_id":"150"}`} {
		if _, ok := ParseConfig(bad); ok {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestDailyCap(t *testing.T) {
	r, _ := newRouter(t)
	ctx := context.Background()
	for i, want := range []bool{true, true, false} {
		if got, err := r.Allow(ctx, "fbo-a", 1, 2); err != nil || got != want {
			t.Fatalf("send %d: got %v %v", i, got, err)
		}
	}
	if got, _ := r.Allow(ctx, "fbo-b", 1, 2); !got {
		t.Fatal("another business has its own cap")
	}
}

package messaging

import "testing"

func TestOutlet(t *testing.T) {
	cases := []struct {
		meta map[string]any
		want string
	}{
		{nil, ""},
		{map[string]any{"outlet_id": " o-1 "}, "o-1"},
		{map[string]any{"outlet_code": "NOOK"}, "NOOK"},
		{map[string]any{"outlet_id": "o-1", "outlet_code": "NOOK"}, "o-1"},
		{map[string]any{"outlet_id": 7}, ""},
	}
	for _, c := range cases {
		if got := Outlet(c.meta); got != c.want {
			t.Errorf("Outlet(%v) = %q, want %q", c.meta, got, c.want)
		}
	}
}

// A key bound to The Nook's outlet sends as The Nook even when the caller names another outlet,
// and the caller's own metadata is not changed underneath it.
func TestPinOutlet(t *testing.T) {
	in := map[string]any{"subject": "Booking", "outlet_code": "HQ", "outlet_id": "o-hq"}
	got := PinOutlet(in, "o-nook")
	if got["outlet_id"] != "o-nook" || got["subject"] != "Booking" {
		t.Fatalf("pinned metadata = %v", got)
	}
	if _, ok := got["outlet_code"]; ok {
		t.Fatalf("outlet_code kept: %v", got)
	}
	if in["outlet_id"] != "o-hq" || in["outlet_code"] != "HQ" {
		t.Fatalf("caller's metadata changed: %v", in)
	}
	if out := PinOutlet(in, ""); out["outlet_id"] != "o-hq" {
		t.Fatalf("no outlet must leave metadata as it was: %v", out)
	}
	if out := PinOutlet(nil, "o-nook"); out["outlet_id"] != "o-nook" {
		t.Fatalf("nil metadata: %v", out)
	}
}

// An order at a branch is sent as that branch; a payload without an outlet, or with the nil id some
// producers write for "none", stays the business's.
func TestEventOutlet(t *testing.T) {
	const nook = "510c8e2e-b96a-4349-8c0b-534cfa76c406"
	for _, c := range []struct {
		name    string
		md      map[string]any
		payload map[string]any
		want    string
	}{
		{"named", map[string]any{"subject": "Order"}, map[string]any{"outlet_id": nook}, nook},
		{"none", map[string]any{"subject": "Order"}, map[string]any{}, ""},
		{"nil id", nil, map[string]any{"outlet_id": "00000000-0000-0000-0000-000000000000"}, ""},
		{"not an id", nil, map[string]any{"outlet_id": "main"}, ""},
		{"already named", map[string]any{"outlet_code": "HQ"}, map[string]any{"outlet_id": nook}, "HQ"},
	} {
		if got := Outlet(EventOutlet(c.md, c.payload)); got != c.want {
			t.Errorf("%s: outlet %q, want %q", c.name, got, c.want)
		}
	}
}

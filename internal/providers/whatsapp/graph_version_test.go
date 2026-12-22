package whatsapp

import "testing"

// The platform's version is the floor: a newer setting is used, an older or broken one is lifted.
func TestGraphVersion(t *testing.T) {
	t.Setenv("META_GRAPH_API_VERSION", "")
	for configured, want := range map[string]string{
		"":         "v27.0",
		" v28.0 ":  "v28.0",
		"v27.0":    "v27.0",
		"v25.0":    "v27.0", // the two tenant rows found on 2026-12-22
		"v9.0":     "v27.0",
		"latest":   "v27.0",
		"v27.1":    "v27.1",
		"v100.0":   "v100.0",
		"27.0":     "v27.0",
		"v27.0.1":  "v27.0",
	} {
		if got := GraphVersion(configured); got != want {
			t.Errorf("GraphVersion(%q) = %q, want %q", configured, got, want)
		}
	}
	t.Setenv("META_GRAPH_API_VERSION", "v28.0")
	if got := GraphVersion("v27.0"); got != "v28.0" {
		t.Errorf("env floor lifts an older setting: got %q", got)
	}
	if got := GraphVersion(""); got != "v28.0" {
		t.Errorf("env = %q, want v28.0", got)
	}
	t.Setenv("META_GRAPH_API_VERSION", "garbage")
	if got := GraphVersion(""); got != "v27.0" {
		t.Errorf("a broken env falls back to the default: got %q", got)
	}
}

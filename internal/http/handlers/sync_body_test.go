package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A broken sync body is refused (never a live sync); an empty one is the documented live sync.
func TestDecodeSyncBody(t *testing.T) {
	cases := []struct {
		body   string
		ok     bool
		dryRun bool
	}{
		{"", true, false},
		{`{"dry_run":true,"names":["mf_x"]}`, true, true},
		{`{"dry_run":true,`, false, false},
		{`{"dry_run":"yes"}`, false, false},
	}
	for _, c := range cases {
		var req syncTemplatesRequest
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(c.body))
		ok := decodeSyncBody(w, r, &req)
		if ok != c.ok || req.DryRun != c.dryRun {
			t.Errorf("%q: ok=%v dry_run=%v, want ok=%v dry_run=%v", c.body, ok, req.DryRun, c.ok, c.dryRun)
		}
		if !ok && w.Code != http.StatusBadRequest {
			t.Errorf("%q: status %d, want 400", c.body, w.Code)
		}
	}
}

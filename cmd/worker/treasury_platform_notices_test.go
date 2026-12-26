package main

import (
	"html/template"
	"strings"
	"testing"
)

func TestTaxProposalsData(t *testing.T) {
	t.Setenv("NOTIFICATIONS_TREASURY_APP_URL", "")
	d := taxProposalsData(map[string]any{"count": float64(2), "codes": []any{"WHT_GOODS_PUBLIC", " ", "VAT_STANDARD"}})
	if d["count"] != 2 || d["codes"] != "WHT_GOODS_PUBLIC, VAT_STANDARD" {
		t.Fatalf("data = %v", d)
	}
	if d["review_link"] != "https://books.codevertexafrica.com/codevertex/tax/advisor?section=updates" {
		t.Fatalf("review_link = %v", d["review_link"])
	}

	many := make([]any, 13)
	for i := range many {
		many[i] = "C" + strings.Repeat("X", i+1)
	}
	if got := taxProposalsData(map[string]any{"codes": many})["codes"].(string); !strings.HasSuffix(got, "and 3 more") {
		t.Fatalf("long code lists are shortened, got %q", got)
	}
}

func TestPlatformAlertRecipients(t *testing.T) {
	got := platformAlertRecipients(" ops@codevertexafrica.com, OPS@codevertexafrica.com,,not-an-email, owner@example.com ")
	if len(got) != 2 || got[0] != "ops@codevertexafrica.com" || got[1] != "owner@example.com" {
		t.Fatalf("got %v", got)
	}
	if len(platformAlertRecipients("")) != 0 {
		t.Fatal("an empty list sends nothing")
	}
}

func TestPayoutUnresolvedData(t *testing.T) {
	t.Setenv("NOTIFICATIONS_TREASURY_APP_URL", "")
	d := payoutUnresolvedData(map[string]any{"reference": "EQUITY-1", "reason": "no_answer"})
	if d["reference"] != "EQUITY-1" || d["paid_after_failed"] != false || d["review_link"] != "https://books.codevertexafrica.com/codevertex/platform/payouts" {
		t.Fatalf("data = %v", d)
	}
	if d := payoutUnresolvedData(map[string]any{"reason": "paid_after_failed", "pot_code": "P1"}); d["paid_after_failed"] != true || d["pot_code"] != "P1" {
		t.Fatalf("data = %v", d)
	}
}

func TestTaxSourcesFailingData(t *testing.T) {
	pages := []any{map[string]any{"url": "https://kra.example/a", "title": "KRA"}, map[string]any{"url": "https://icpak.example/b"}, map[string]any{"title": "no address"}, "x"}
	d := taxSourcesFailingData(map[string]any{"pages": pages})
	got := d["pages"].([]map[string]any)
	if d["count"] != 2 || d["more"] != 0 || len(got) != 2 || got[0]["title"] != "KRA" || got[1]["title"] != "https://icpak.example/b" {
		t.Fatalf("data = %v", d)
	}
	many := make([]any, 14)
	for i := range many {
		many[i] = map[string]any{"url": "https://x.example"}
	}
	if d := taxSourcesFailingData(map[string]any{"pages": many}); d["count"] != 14 || d["more"] != 4 || len(d["pages"].([]map[string]any)) != 10 {
		t.Fatalf("a long list: %v", d)
	}
	if d := taxSourcesFailingData(nil); d["count"] != 0 {
		t.Fatalf("no pages: %v", d)
	}
}

// Every platform notice has a mapping, and its template is in the repo and renders with its own data.
func TestPlatformNoticesHaveMappingAndTemplate(t *testing.T) {
	for event := range treasuryPlatformNotices {
		m, ok := treasuryMappings[event]
		if !ok || m.EmailSubject == "" {
			t.Errorf("%s: mapping missing: %+v", event, m)
			continue
		}
		tpl, err := template.ParseFiles("../../templates/email/" + m.TemplateID + ".html")
		if err != nil {
			t.Errorf("%s: %v", event, err)
			continue
		}
		data := m.DataBuilder(map[string]any{"reference": "R1", "reason": "no_answer", "count": 1.0,
			"pages": []any{map[string]any{"url": "https://kra.example/a"}}}, "")
		var out strings.Builder
		if err := tpl.ExecuteTemplate(&out, "content", data); err != nil || strings.Contains(out.String(), "no value") {
			t.Errorf("%s: %v\n%s", event, err, out.String())
		}
	}
}

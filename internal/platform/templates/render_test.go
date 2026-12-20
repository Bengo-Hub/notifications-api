package templates

import (
	"strings"
	"testing"
	"time"
)

func TestRenderEmailUsesLayoutAndTemplateSubject(t *testing.T) {
	base := `<html>{{ .brand_name }}|{{ template "content" . }}</html>`
	content := `{{ define "subject" }}  Booking   for {{ .name }} {{ end }}{{ define "content" }}<p>Hi {{ .name }}</p>{{ end }}`
	body, subject, err := RenderEmail(base, content, map[string]any{"brand_name": "Nook", "name": "O'Brien & Co"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(body, "<html>Nook|<p>Hi O&#39;Brien &amp; Co</p>") {
		t.Fatalf("body = %q", body)
	}
	if subject != "Booking for O'Brien & Co" {
		t.Fatalf("subject must be plain text on one line, got %q", subject)
	}
}

func TestRenderEmailWithoutSubjectOrLayout(t *testing.T) {
	body, subject, err := RenderEmail(`{{ broken`, `{{ define "content" }}<p>x</p>{{ end }}`, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if body != "<p>x</p>" || subject != "" {
		t.Fatalf("a broken layout falls back to the content alone: body %q subject %q", body, subject)
	}
}

func TestRenderTextKeepsPlainCharacters(t *testing.T) {
	got, err := RenderText("Hi {{ .name }}, see {{ .url }}\n", map[string]any{"name": "O'Brien", "url": "https://x.test/a?b=1&c=2"})
	if err != nil {
		t.Fatal(err)
	}
	if got != "Hi O'Brien, see https://x.test/a?b=1&c=2" {
		t.Fatalf("SMS text must not be HTML escaped or end in a newline, got %q", got)
	}
}

func TestBrandingOverridesOnlySavedFields(t *testing.T) {
	data := map[string]any{"brand_name": "Caller", "brand_primary_color": "#4A5A2C"}
	ApplyBranding(data, Branding{Name: "The Nook"})
	EmailDefaults(data, time.Unix(0, 0))
	if data["brand_name"] != "The Nook" || data["brand"] != "The Nook" || data["brand_primary_color"] != "#4A5A2C" || data["sent_at"] == nil {
		t.Fatalf("got %v", data)
	}
}

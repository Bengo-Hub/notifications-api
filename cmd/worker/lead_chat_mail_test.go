package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bengobox/notifications-api/internal/platform/templates"
)

// The chat summary and hand-off mail of MarketFlow, drawn from the very data marketflow-worker
// sends. testdata/chat_mail.json is a copy of marketflow-api's internal/worker/testdata/chat_mail.json,
// which its own test holds to the code.
func TestLeadChatMailRenders(t *testing.T) {
	read := func(p string) string {
		t.Helper()
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	base, content := read("../../templates/email/shared/base.html"), read("../../templates/email/leads/chat_summary.html")
	draw := func(change func(map[string]any)) string {
		t.Helper()
		data := map[string]any{}
		if err := json.Unmarshal([]byte(read("testdata/chat_mail.json")), &data); err != nil {
			t.Fatal(err)
		}
		if change != nil {
			change(data)
		}
		templates.EmailDefaults(data, time.Now())
		html, _, err := templates.RenderEmail(base, content, data)
		if err != nil {
			t.Fatal(err)
		}
		return html
	}

	html := draw(nil)
	if out := os.Getenv("CHAT_MAIL_OUT"); out != "" {
		if err := os.WriteFile(out, []byte(html), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{
		"2 chats with Vera have finished", "Chat 1 of 2", "Jane Example", "In your leads", "No contact details",
		"Do this first", "Send the total with delivery to Kisumu",
		`href="https://wa.me/254700000001"`, `href="tel:&#43;254700000001"`, "Reply on WhatsApp", `href="mailto:jane@example.com"`,
		"Visitor</strong>, 15:05", "Vera</strong>, 15:05", "Visitor</strong>, 1 January, 08:10",
		"&bull; G4S, about KES 490", `<a href="https://shop.example/toothgel?ref=1"`, ">Order online</a>",
		"Monday to Saturday, 8:00 to 18:00.", "To stop these emails",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the mail lacks %q", want)
		}
	}
	for _, bad := range []string{"ZgotmplZ", "<no value>", "**"} {
		if strings.Contains(html, bad) {
			t.Errorf("the mail shows %q", bad)
		}
	}
	// The box and the buttons belong to the first chat only: the second has nothing to do or to call.
	if strings.Count(html, "Do this first") != 1 || strings.Count(html, ">Call</a>") != 1 {
		t.Error("a chat without a promise or a number shows an empty box or button")
	}

	// What a visitor types stays text, and a link they send cannot run anything.
	html = draw(func(d map[string]any) {
		chat := d["chats"].([]any)[0].(map[string]any)
		chat["name"] = `<script>alert(1)</script>`
		chat["messages"] = []any{map[string]any{"visitor": true, "lines": []any{map[string]any{"parts": []any{map[string]any{"text": "x", "url": "javascript:alert(1)"}}}}}}
	})
	if strings.Contains(html, "<script>") || strings.Contains(html, "javascript:") {
		t.Error("a visitor's text runs in the mail")
	}
}

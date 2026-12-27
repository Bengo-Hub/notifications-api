package whatsapp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type captureTransport struct{ sent []map[string]any }

func (c *captureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	c.sent = append(c.sent, body)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
		Body: io.NopCloser(strings.NewReader(`{"messages":[{"id":"wamid.1"}]}`))}, nil
}

func signingProvider(signAs string) (*MetaCloudProvider, *captureTransport) {
	c := &captureTransport{}
	p := NewMetaCloudProvider(MetaCloudConfig{AccessToken: "t", PhoneNumberID: "150", SignAs: signAs})
	p.httpClient = &http.Client{Transport: c}
	return p, c
}

func TestSharedNumberMessagesCarryTheBusinessName(t *testing.T) {
	ctx := context.Background()
	const want = "*Grace Achieng*\nYour order is ready"
	text := func(m map[string]any) string { s, _ := m["text"].(map[string]any)["body"].(string); return s }
	interactive := func(m map[string]any) string {
		s, _ := m["interactive"].(map[string]any)["body"].(map[string]any)["text"].(string)
		return s
	}

	p, c := signingProvider(" Grace Achieng ")
	if _, err := p.SendTextMessage(ctx, "254712345678", "Your order is ready"); err != nil {
		t.Fatal(err)
	}
	sends := []map[string]any{
		nil,
		{"cta_button_text": "Track", "cta_button_url": "https://example.com"},
		{"interactive_buttons": []any{map[string]any{"id": "a", "title": "Yes"}}},
	}
	for _, md := range sends {
		if err := p.SendWhatsApp(ctx, "", []string{"254712345678"}, "Your order is ready", md); err != nil {
			t.Fatal(err)
		}
	}
	for i, read := range []func(map[string]any) string{text, text, interactive, interactive} {
		if got := read(c.sent[i]); got != want {
			t.Errorf("send %d: got %q, want %q", i, got, want)
		}
	}

	// A template is approved text: Meta gets its name and values only.
	if err := p.SendWhatsApp(ctx, "", []string{"254712345678"}, "ignored", map[string]any{"template_name": "hello"}); err != nil {
		t.Fatal(err)
	}
	if last := c.sent[len(c.sent)-1]; last["type"] != "template" || last["text"] != nil {
		t.Errorf("template payload: %v", last)
	}
}

func TestOwnNumberMessagesAreNotSigned(t *testing.T) {
	p, c := signingProvider("")
	if _, err := p.SendTextMessage(context.Background(), "254712345678", "Hello"); err != nil {
		t.Fatal(err)
	}
	if got := c.sent[0]["text"].(map[string]any)["body"]; got != "Hello" {
		t.Errorf("got %q", got)
	}
}

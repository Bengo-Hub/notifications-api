package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const simCallback = "https://notify.example.com/api/v1/webhooks/whatsapp/meta"

// appWebhookSim is Meta's app subscriptions edge for one app.
type appWebhookSim struct {
	fields   []string // nil means the app has no WhatsApp webhook
	replaces bool     // a POST replaces the list instead of adding to it, until restored
	refuse   bool
	posts    []map[string]any
	auth     string
	calls    int
}

func (s *appWebhookSim) handler(t *testing.T) *WhatsAppEmbeddedSignupHandler {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls++
		s.auth = r.Header.Get("Authorization")
		if r.URL.Path != "/v27.0/app-1/subscriptions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Method == http.MethodPost {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			s.posts = append(s.posts, body)
			if s.refuse {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"(#2200) callback verification failed for app-1|shh","code":2200}}`))
				return
			}
			names, _ := body["fields"].(string)
			sent := strings.Split(names, ",")
			if s.replaces && len(s.posts) == 1 {
				s.fields = nil
			}
			for _, f := range sent {
				if !slices.Contains(s.fields, f) {
					s.fields = append(s.fields, f)
				}
			}
			_, _ = w.Write([]byte(`{"success":true}`))
			return
		}
		data := []map[string]any{{"object": "page", "callback_url": "https://other.example.com", "active": true,
			"fields": []map[string]string{{"name": "leadgen", "version": "v27.0"}}}}
		if s.fields != nil {
			var fields []map[string]string
			for _, f := range s.fields {
				fields = append(fields, map[string]string{"name": f, "version": "v27.0"})
			}
			data = append(data, map[string]any{"object": "whatsapp_business_account", "callback_url": simCallback, "active": true, "fields": fields})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	h, _ := newSimHandler(t, srv.URL)
	return h
}

func webhookFieldsCall(t *testing.T, fn http.HandlerFunc, method string) webhookFieldsState {
	t.Helper()
	w := httptest.NewRecorder()
	fn(w, ownerRequest(method, "/api/v1/billing/whatsapp/webhook-fields", "", ""))
	mustOK(t, "webhook fields", w)
	var s webhookFieldsState
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestWebhookFieldsAddsOnlyWhatIsMissing(t *testing.T) {
	sim := &appWebhookSim{fields: []string{"messages", "account_update"}}
	h := sim.handler(t)
	if s := webhookFieldsCall(t, h.WebhookFields, http.MethodGet); len(s.Missing) != 2 || len(sim.posts) != 0 {
		t.Fatalf("a look changed something or missed what is off: %+v, %d posts", s, len(sim.posts))
	}
	s := webhookFieldsCall(t, h.SubscribeWebhookFields, http.MethodPost)
	want := []string{"account_update", "message_template_status_update", "messages", "template_category_update"}
	if !slices.Equal(s.Fields, want) || len(s.Missing) != 0 || len(s.Added) != 2 {
		t.Fatalf("got %+v, want %v", s, want)
	}
	if len(sim.posts) != 1 {
		t.Fatalf("%d posts, want 1", len(sim.posts))
	}
	p := sim.posts[0]
	if p["object"] != "whatsapp_business_account" || p["callback_url"] != simCallback || p["verify_token"] != metaWebhookVerifyToken() {
		t.Fatalf("the webhook address or its token changed: %v", p)
	}
	if p["fields"] != "message_template_status_update,template_category_update" {
		t.Fatalf("sent %v, want only the missing fields", p["fields"])
	}
	if sim.auth != "Bearer app-1|shh" {
		t.Fatal("the app's own token was not used")
	}
	if s := webhookFieldsCall(t, h.SubscribeWebhookFields, http.MethodPost); len(s.Added) != 0 || len(sim.posts) != 1 {
		t.Fatalf("a second call sent something again: %+v", s)
	}
}

// Losing "messages" would stop every incoming WhatsApp message, so a list Meta replaced is put back.
func TestWebhookFieldsRestoresWhatMetaDropped(t *testing.T) {
	sim := &appWebhookSim{fields: []string{"messages", "account_update"}, replaces: true}
	s := webhookFieldsCall(t, sim.handler(t).SubscribeWebhookFields, http.MethodPost)
	for _, f := range []string{"messages", "account_update", "template_category_update"} {
		if !slices.Contains(s.Fields, f) {
			t.Fatalf("%s is off after the change: %+v", f, s)
		}
	}
	if len(sim.posts) != 2 {
		t.Fatalf("%d posts, want the change and the repair", len(sim.posts))
	}
}

func TestWebhookFieldsRefusals(t *testing.T) {
	call := func(h *WhatsAppEmbeddedSignupHandler, r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.SubscribeWebhookFields(w, r)
		return w
	}
	owner := func() *http.Request { return ownerRequest(http.MethodPost, "/", "", "") }

	sim := &appWebhookSim{fields: []string{"messages"}}
	h := sim.handler(t)
	if w := call(h, httptest.NewRequest(http.MethodPost, "/", nil)); w.Code != http.StatusForbidden || sim.calls != 0 {
		t.Fatalf("a tenant user got %d after %d calls to Meta, want 403 and none", w.Code, sim.calls)
	}
	h.creds = func(context.Context) (map[string]string, error) { return map[string]string{"app_id": "app-1"}, nil }
	if w := call(h, owner()); w.Code != http.StatusServiceUnavailable || sim.calls != 0 {
		t.Fatalf("without the app secret: %d after %d calls, want 503 and none", w.Code, sim.calls)
	}

	none := &appWebhookSim{}
	if w := call(none.handler(t), owner()); w.Code != http.StatusConflict || len(none.posts) != 0 {
		t.Fatalf("an app with no WhatsApp webhook: %d and %d posts, want 409 and none", w.Code, len(none.posts))
	}

	refused := &appWebhookSim{fields: []string{"messages"}, refuse: true}
	w := call(refused.handler(t), owner())
	if w.Code < 400 || strings.Contains(w.Body.String(), "shh") {
		t.Fatalf("Meta's refusal: %d %s", w.Code, w.Body.String())
	}
}

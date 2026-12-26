package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/bengobox/notifications-api/internal/modules/wapool"
)

const poolPhone = "1505184636017729"

func sharedNumberSim(t *testing.T) (*WhatsAppEmbeddedSignupHandler, *simStore, *metaSim) {
	t.Helper()
	sim := newMetaSim(map[string][]string{portfolioWABA: {poolPhone}})
	h, st := newSimHandler(t, sim.server(t).URL)
	h.sharedConfig = func(context.Context) (wapool.Config, bool) {
		return wapool.Config{PhoneNumberID: poolPhone, WABAID: portfolioWABA, UseCases: []string{"fbo"}}, true
	}
	return h, st, sim
}

func sharedNumberCall(t *testing.T, fn http.HandlerFunc, method string) sharedNumberState {
	t.Helper()
	w := httptest.NewRecorder()
	fn(w, ownerRequest(method, "/api/v1/billing/whatsapp/shared-number", "", ""))
	mustOK(t, "shared number", w)
	var s sharedNumberState
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestActivateSharedNumber(t *testing.T) {
	h, st, sim := sharedNumberSim(t)
	if s := sharedNumberCall(t, h.SharedNumber, http.MethodGet); s.Registered || s.Status != "PENDING" {
		t.Fatalf("a number only named in the setting is not on WhatsApp yet: %+v", s)
	}
	if s := sharedNumberCall(t, h.ActivateSharedNumber, http.MethodPost); !s.Registered {
		t.Fatalf("not registered after activation: %+v", s)
	}
	if !sim.subscribed[portfolioWABA] {
		t.Fatal("our webhook is not subscribed, so replies would never arrive")
	}
	pin := st.rows[wapool.OptOutTenant.String()]["registration_pin"]
	if pin == "" || pin != sim.number(poolPhone).pin {
		t.Fatal("the PIN Meta now holds was not kept")
	}

	// A second call leaves a connected number alone; one Meta released registers with the same PIN.
	registers := func() int {
		n := 0
		for _, c := range sim.calls {
			if c == "POST /v27.0/"+poolPhone+"/register" {
				n++
			}
		}
		return n
	}
	sharedNumberCall(t, h.ActivateSharedNumber, http.MethodPost)
	if registers() != 1 {
		t.Fatalf("registered %d times, want 1 (%v)", registers(), slices.Compact(sim.calls))
	}
	sim.numbers[poolPhone].status = "DISCONNECTED"
	if s := sharedNumberCall(t, h.ActivateSharedNumber, http.MethodPost); !s.Registered {
		t.Fatalf("not registered again: %+v", s)
	}
}

func TestSharedNumberRefusals(t *testing.T) {
	h, _, sim := sharedNumberSim(t)
	for _, fn := range []http.HandlerFunc{h.SharedNumber, h.ActivateSharedNumber} {
		w := httptest.NewRecorder()
		fn(w, httptest.NewRequest(http.MethodPost, "/", nil))
		if w.Code != http.StatusForbidden {
			t.Fatalf("a tenant user got %d, want 403", w.Code)
		}
	}
	h.sharedConfig = func(context.Context) (wapool.Config, bool) { return wapool.Config{}, false }
	w := httptest.NewRecorder()
	h.ActivateSharedNumber(w, ownerRequest(http.MethodPost, "/", "", ""))
	if w.Code != http.StatusNotFound {
		t.Fatalf("no shared number set up answered %d, want 404", w.Code)
	}
	if len(sim.calls) != 0 {
		t.Fatalf("Meta was called: %v", sim.calls)
	}
}

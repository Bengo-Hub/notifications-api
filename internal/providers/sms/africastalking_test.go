package sms

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type answer string

func (a answer) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(a)))}, nil
}

// Africa's Talking answers 201 and refuses the sender name in the body, for the whole request or
// per number. Both must say what to fix.
func TestSendSMSSenderNameNotApproved(t *testing.T) {
	whole := answer(`{"SMSMessageData":{"Message":"InvalidSenderId","Recipients":[]}}`)
	perNumber := answer(`{"SMSMessageData":{"Message":"Sent to 0/1","Recipients":[{"number":"+254700000001","status":"InvalidSenderId","statusCode":402}]}}`)
	for _, tc := range []struct {
		name, from string
		reply      answer
		want       string
	}{
		{"named sender", "codevertex", whole, `the sender name "codevertex" is not approved`},
		{"no sender", "", whole, "has no approved sender name"},
		{"refused per number", "codevertex", perNumber, `the sender name "codevertex" is not approved`},
	} {
		p := NewAfricasTalking(AfricasTalkingConfig{Username: "codevertex", APIKey: "k", From: tc.from})
		p.cl = &http.Client{Transport: tc.reply}
		err := p.SendSMS(context.Background(), "", []string{"+254700000001"}, "hi")
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "InvalidSenderId") {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}

	p := NewAfricasTalking(AfricasTalkingConfig{Username: "codevertex", APIKey: "k"})
	p.cl = &http.Client{Transport: answer(`{"SMSMessageData":{"Message":"Sent to 1/1","Recipients":[{"number":"+254700000001","status":"Success","statusCode":101}]}}`)}
	if err := p.SendSMS(context.Background(), "", []string{"+254700000001"}, "hi"); err != nil {
		t.Errorf("an accepted message failed: %v", err)
	}
	p.cl = &http.Client{Transport: answer(`{"SMSMessageData":{"Message":"Sent to 0/1","Recipients":[{"number":"+254700000001","status":"InsufficientBalance","statusCode":405}]}}`)}
	if err := p.SendSMS(context.Background(), "", []string{"+254700000001"}, "hi"); err == nil || !strings.Contains(err.Error(), "InsufficientBalance") {
		t.Errorf("another refusal lost its reason: %v", err)
	}
}

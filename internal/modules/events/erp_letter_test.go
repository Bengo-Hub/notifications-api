package events

import (
	"encoding/json"
	"strings"
	"testing"
)

// On 31 December 2026 payslip emails showed "<p>Dear ...</p>" as text.
func TestERPLetterShowsNoTags(t *testing.T) {
	const sent = "<p>Dear Ann Doe,</p><p>Your payslip for <b>December 2026</b> is attached.</p><p>Regards,<br/>Human Resources</p>"
	for name, text := range map[string]string{"in the message": letterText(sent, ""), "as html": letterText("", sent)} {
		if strings.ContainsAny(text, "<>") {
			t.Errorf("%s: tags are left: %q", name, text)
		}
	}
	if got := letterText("Pay is < 5,000 & due\r\nsoon", ""); got != "Pay is < 5,000 & due\nsoon" {
		t.Errorf("a plain text changed: %q", got)
	}
}

func TestERPLetterReadsWell(t *testing.T) {
	raw := `{"heading":"Your payslip for December 2026","greeting":"Dear Ann,","facts":[{"label":"Month","value":"December 2026"},
		{"label":"Staff number","value":""}],"files":["Payslip-December-2026.pdf"],"closing":"Kind regards,","sign_name":"Ben Doe","sign_role":"HR Manager",
		"note":"Only you should read this email."}`
	var l erpLetter
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		t.Fatal(err)
	}
	// The data crosses NATS as JSON before the worker renders it.
	b, _ := json.Marshal(letterData("Payslip", "Your payslip is attached.\nThank you.\n\nAsk HR when <something> is wrong.", l))
	data := map[string]any{}
	if err := json.Unmarshal(b, &data); err != nil {
		t.Fatal(err)
	}
	html := renderEmail(t, erpLetterTemplate, data)
	for _, want := range []string{">Your payslip for December 2026</h1>", ">Dear Ann,</p>", ">Your payslip is attached.<br>Thank you.</p>",
		">Ask HR when &lt;something&gt; is wrong.</p>", "December 2026</td>", "Payslip-December-2026.pdf", "<strong>Ben Doe</strong><br>HR Manager", "Only you should read this email."} {
		if !strings.Contains(html, want) {
			t.Errorf("%q is missing:\n%s", want, html)
		}
	}
	for _, not := range []string{"Hello", "Staff number", "<no value>"} {
		if strings.Contains(html, not) {
			t.Errorf("%q should not be there", not)
		}
	}
	// A message alone is a whole letter.
	plain := renderEmail(t, erpLetterTemplate, letterData("Your payment voucher", "Dear Ann,\n\nYour voucher is attached.\n\nRegards,\nAccounts", erpLetter{}))
	if !strings.Contains(plain, ">Your payment voucher</h1>") || !strings.Contains(plain, ">Regards,<br>Accounts</p>") || strings.Contains(plain, "Attached</div>") {
		t.Errorf("a plain letter:\n%s", plain)
	}
}

// A letter can ask for one thing, with a button. Only a secure address becomes one.
func TestERPLetterButton(t *testing.T) {
	const link = "https://accounts.codevertexafrica.com/reset-password?token=abc&tenant=acme"
	render := func(a *erpAction) string {
		b, _ := json.Marshal(letterData("Your login", "Press the button.", erpLetter{Action: a}))
		data := map[string]any{}
		if err := json.Unmarshal(b, &data); err != nil {
			t.Fatal(err)
		}
		return renderEmail(t, erpLetterTemplate, data)
	}
	html := render(&erpAction{Label: "Choose your password", URL: link})
	if !strings.Contains(html, `href="https://accounts.codevertexafrica.com/reset-password?token=abc&amp;tenant=acme"`) || !strings.Contains(html, ">Choose your password</a>") {
		t.Errorf("no button:\n%s", html)
	}
	for _, bad := range []*erpAction{nil, {Label: "Open", URL: "http://erp.codevertexafrica.com"}, {Label: "Open", URL: "javascript:alert(1)"}, {URL: link}} {
		if html := render(bad); strings.Contains(html, "If the button does not open") {
			t.Errorf("%+v became a button", bad)
		}
	}
}

package events

import (
	"bytes"
	"html/template"
	"strings"
	"testing"
)

// The receipt email showed "Download Receipt" as bare text when the sale event carried no link
// (owner, 8 December 2026). With a link it is a styled button; without one there is no button.
func TestReceiptShareEmailButton(t *testing.T) {
	tpl, err := template.ParseFiles("../../../templates/email/pos/receipt_share.html")
	if err != nil {
		t.Fatal(err)
	}
	render := func(data map[string]any) string {
		var out bytes.Buffer
		if err := tpl.ExecuteTemplate(&out, "content", data); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	base := map[string]any{"name": "Taka", "brand_name": "The Urban Loft", "order_number": "CC-000012",
		"total_amount": 250.0, "total_display": "KES 250.00"}

	withLink := map[string]any{"download_link": "https://r.codevertexafrica.com/7Kq9mZ2xT4bNw1"}
	for k, v := range base {
		withLink[k] = v
	}
	html := render(withLink)
	for _, want := range []string{`href="https://r.codevertexafrica.com/7Kq9mZ2xT4bNw1"`, "background:", ">Download receipt</a>", "KES 250.00"} {
		if !strings.Contains(html, want) {
			t.Errorf("receipt with a link lacks %q:\n%s", want, html)
		}
	}

	html = render(base)
	if strings.Contains(html, "Download receipt") || strings.Contains(html, "<a ") {
		t.Errorf("no link means no button:\n%s", html)
	}
	if !strings.Contains(html, "if you need a copy of your receipt") {
		t.Errorf("without a link the customer is told how to get a copy:\n%s", html)
	}
}

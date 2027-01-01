package events

import (
	"reflect"
	"strings"
	"testing"

	"github.com/bengobox/notifications-api/internal/platform/templates"
	"github.com/bengobox/notifications-api/internal/whatsapp/templatesync"
)

func TestERPNoticeByWhatsApp(t *testing.T) {
	page := "https://erp.codevertexafrica.com/acme/approvals?request=1"
	notice := func(kind string) erpNotificationPayload {
		return erpNotificationPayload{Name: "Amina", Phone: "0712345678", NotificationType: kind, ActionURL: &page,
			Data: map[string]any{"reference": "Payroll Dec 2026,\n14 payslips", "status": "approved", "year": "2026", "deadline": "30 April 2027"}}
	}
	for kind, want := range map[string][]string{
		"approval.requested":      {"Amina", "Payroll Dec 2026, 14 payslips", "Acme Traders"},
		"approval.step_approved":  {"Amina", "Payroll Dec 2026, 14 payslips", "Acme Traders"},
		"approval.approved":       {"Amina", "Payroll Dec 2026, 14 payslips", "Acme Traders", "approved"},
		"hrm.tax_return_reminder": {"Amina", "2026", "Acme Traders", "30 April 2027"},
	} {
		m, why := erpWhatsApp(notice(kind), "t", "Acme Traders")
		if why != "" {
			t.Fatalf("%s: %s", kind, why)
		}
		if got := m.Metadata["template_params"]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: parameters %v, want %v", kind, got, want)
		}
		if m.Metadata["template_button_param"] != "acme/approvals?request=1" || m.To[0] != "0712345678" {
			t.Errorf("%s: message %+v", kind, m)
		}
	}

	other := "https://example.com/acme/approvals"
	noPhone, elsewhere, noPage := notice("approval.requested"), notice("approval.requested"), notice("approval.requested")
	noPhone.Phone, elsewhere.ActionURL, noPage.ActionURL = " ", &other, nil
	noDate := notice("hrm.tax_return_reminder")
	delete(noDate.Data, "deadline")
	for name, p := range map[string]erpNotificationPayload{
		"no phone": noPhone, "a page elsewhere": elsewhere, "no page": noPage, "a reminder without its date": noDate,
		"withdrawn": notice("approval.cancelled"), "a grievance": notice("grievance"),
	} {
		if m, why := erpWhatsApp(p, "t", "Acme Traders"); why == "" {
			t.Errorf("%s went out: %+v", name, m)
		}
	}
}

// Meta counts the parameters and the text on file is what the delivery log shows, so the three places
// a notice is worded in have to agree.
func TestERPWhatsAppTemplatesAgree(t *testing.T) {
	defs, err := templatesync.LoadManifest()
	if err != nil {
		t.Fatal(err)
	}
	page := erpAppBase + "acme/approvals?request=1"
	loader := templates.New(templateConfig())
	for kind, n := range erpWhatsAppNotices {
		m, why := erpWhatsApp(erpNotificationPayload{Name: "Amina", Phone: "0712345678", NotificationType: kind, ActionURL: &page,
			Data: map[string]any{"reference": "Payroll Dec 2026", "status": "rejected", "year": "2026", "deadline": "30 April 2027"}}, "t", "Acme Traders")
		if why != "" {
			t.Fatalf("%s: %s", kind, why)
		}
		found := false
		for _, d := range defs {
			if d.Name != n.template {
				continue
			}
			found = true
			params := m.Metadata["template_params"].([]string)
			if len(d.Example) != len(params) || d.Category != "UTILITY" {
				t.Errorf("%s: %d parameters, the template takes %d (%s)", d.Name, len(params), len(d.Example), d.Category)
			}
			if len(d.Buttons) != 1 || d.Buttons[0].URL != erpAppBase+"{{1}}" {
				t.Errorf("%s: button %+v", d.Name, d.Buttons)
			}
			content, err := loader.Get(t.Context(), "whatsapp/"+n.textID)
			if err != nil {
				t.Fatal(err)
			}
			onFile, err := templates.RenderText(content, m.Data)
			if err != nil {
				t.Fatal(err)
			}
			sent := d.Body
			for i, p := range params {
				sent = strings.ReplaceAll(sent, "{{"+string(rune('1'+i))+"}}", p)
			}
			if strings.TrimSpace(onFile) != sent {
				t.Errorf("%s: on file\n%s\nsent\n%s", d.Name, onFile, sent)
			}
		}
		if !found {
			t.Errorf("%s: %s is not in the list of templates", kind, n.template)
		}
	}
}

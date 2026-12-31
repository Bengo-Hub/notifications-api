package events

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/platform/templates"
)

func templateConfig() config.TemplateConfig {
	return config.TemplateConfig{Directory: filepath.Join("..", "..", "..", "templates")}
}

// The worker drops a message whose template has no file. On 31 December 2026 every ERP notice was
// lost that way: it asked for "email/approval.requested", which exists nowhere.
func TestERPNoticeAlwaysHasATemplate(t *testing.T) {
	loader := templates.New(templateConfig())
	s :=(&Subscriber{log: zap.NewNop()}).WithTemplates(loader)
	named := func(id string) *string { return &id }
	for _, c := range []struct {
		explicit *string
		kind     string
		want     string
	}{
		{nil, "approval.requested", genericEmailTemplate},
		{nil, "employee_exit", genericEmailTemplate},
		{nil, "", genericEmailTemplate},
		{nil, "hrm/leave_pending", "hrm/leave_pending"},
		{named("payroll/payroll_processed"), "approval.requested", "payroll/payroll_processed"},
		{named("email/payroll/payroll_processed"), "", "payroll/payroll_processed"},
		{named("payroll/does_not_exist"), "approval.requested", genericEmailTemplate},
	} {
		got := s.erpTemplate(context.Background(), c.explicit, c.kind, "email", genericEmailTemplate)
		if got != c.want {
			t.Errorf("kind %q: template %q, want %q", c.kind, got, c.want)
		}
		if _, err := loader.Get(context.Background(), "email/"+got); err != nil {
			t.Errorf("kind %q: the worker cannot load %q: %v", c.kind, got, err)
		}
	}
	if got := s.erpTemplate(context.Background(), nil, "approval.requested", "push", ""); got != "" {
		t.Errorf("push template %q, want none", got)
	}
	// Without a loader the notice still goes out.
	if got := (&Subscriber{}).erpTemplate(context.Background(), nil, "approval.requested", "email", genericEmailTemplate); got != genericEmailTemplate {
		t.Errorf("without a loader: %q", got)
	}
}

// A notice carries no name, so the greeting must read well without one.
func TestERPNoticeEmailReadsWell(t *testing.T) {
	html := renderEmail(t, genericEmailTemplate, map[string]any{"title": "Payroll waiting for your approval",
		"message": "Payroll Dec 2026 is waiting for you to review and approve.", "action_link": "https://erp.example.com/acme/approvals?request=1"})
	for _, want := range []string{"<p>Hello,</p>", "Payroll waiting for your approval", "https://erp.example.com/acme/approvals?request=1"} {
		if !strings.Contains(html, want) {
			t.Errorf("%q is missing:\n%s", want, html)
		}
	}
}

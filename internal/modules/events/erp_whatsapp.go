package events

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/messaging"
)

// Approval notices of the ERP by WhatsApp, next to the e-mail. Meta only takes a template it has
// approved, so each kind of notice has its own UTILITY template (internal/whatsapp/templatesync). They
// carry facts only: who, what, which company and the outcome. A company without a WhatsApp plan or
// credits gets the e-mail alone, because messaging.Publish refuses a paid channel without cover.

// erpAppBase is the ERP app. The WhatsApp buttons are fixed to this domain.
const erpAppBase = "https://erp.codevertexafrica.com/"

// erpWhatsAppNotice is the text file and the Meta template of one kind of notice.
type erpWhatsAppNotice struct {
	textID   string
	template string
	decided  bool // tells the outcome as well
}

var (
	erpApprovalRequested = erpWhatsAppNotice{textID: "hrm/approval_requested", template: "hrm_approval_requested_v1_btn"}
	erpApprovalDecided   = erpWhatsAppNotice{textID: "hrm/approval_decided", template: "hrm_approval_decided_v1_btn", decided: true}
)

// erpWhatsAppNotices are the kinds of notice that have a template. A step that was approved leaves the
// request waiting for the next person. A request that was withdrawn goes by e-mail only.
var erpWhatsAppNotices = map[string]erpWhatsAppNotice{
	"approval.requested":     erpApprovalRequested,
	"approval.step_approved": erpApprovalRequested,
	"approval.approved":      erpApprovalDecided,
	"approval.rejected":      erpApprovalDecided,
}

// erpWhatsApp turns a notice into its WhatsApp message. The second value says why there is none.
func erpWhatsApp(p erpNotificationPayload, tenantID, company string) (messaging.Message, string) {
	kind, ok := erpWhatsAppNotices[p.NotificationType]
	if !ok {
		return messaging.Message{}, "this kind of notice has no WhatsApp template"
	}
	phone := strings.TrimSpace(p.Phone)
	if phone == "" {
		return messaging.Message{}, "the person has no phone number"
	}
	link := ""
	if p.ActionURL != nil {
		link = strings.TrimSpace(*p.ActionURL)
	}
	page, onApp := strings.CutPrefix(link, erpAppBase)
	if !onApp || page == "" {
		return messaging.Message{}, "the notice has no page in the ERP"
	}
	text := func(key, fallback string) string {
		v, _ := p.Data[key].(string)
		// Meta refuses a parameter with a line break.
		return nonEmpty(strings.Join(strings.Fields(v), " "), fallback)
	}
	data := map[string]any{
		"name":      nonEmpty(p.Name, "there"),
		"reference": text("reference", "A request"),
		"company":   nonEmpty(company, "your company"),
	}
	params := []string{data["name"].(string), data["reference"].(string), data["company"].(string)}
	if kind.decided {
		data["outcome"] = text("status", "decided")
		params = append(params, data["outcome"].(string))
	}
	return messaging.Message{
		TenantID: tenantID, Channel: "whatsapp", TemplateID: kind.textID,
		SenderScope: messaging.SenderScopeTenant, Target: messaging.TargetStaff, To: []string{phone}, Data: data,
		Metadata: map[string]any{
			"service_id": "erp", "template_name": kind.template, "template_language": "en_US",
			"template_params": params, "template_button_param": page,
		},
	}, ""
}

// sendERPWhatsApp queues the WhatsApp copy of a notice. It never holds up the e-mail: whatever keeps
// it from going is logged and nothing more.
func (s *Subscriber) sendERPWhatsApp(ctx context.Context, env erpEnvelope, p erpNotificationPayload) bool {
	m, why := erpWhatsApp(p, env.TenantID, s.companyName(ctx, env.TenantID))
	if why == "" {
		why = messaging.BlockedReason(ctx, m)
	}
	if why == "" {
		m.IdempotencyKey = erpIdempotencyKey("erp-notif", env.ID, "whatsapp")
		if err := s.publishMessage(m); err != nil {
			why = err.Error()
		}
	}
	if why != "" {
		s.log.Info("erp.notification.requested: no WhatsApp copy", zap.String("reason", why),
			zap.String("tenant_id", env.TenantID), zap.String("event_id", env.ID))
	}
	return why == ""
}

func (s *Subscriber) companyName(ctx context.Context, tenantID string) string {
	id, err := uuid.Parse(tenantID)
	if err != nil || s.entClient == nil {
		return ""
	}
	t, err := s.entClient.Tenant.Get(ctx, id)
	if err != nil {
		return ""
	}
	return t.Name
}

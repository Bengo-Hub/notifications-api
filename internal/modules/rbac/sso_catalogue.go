package rbac

import (
	"slices"

	"github.com/bengobox/notifications-api/internal/rolesync"
)

// ServiceTag is notifications' service name and role scope in auth-api's role registry.
const ServiceTag = "notifications"

// SystemRole is one global notification role: cmd/seed writes it, and the ones auth does not own
// are pushed to auth (SSOCatalogue).
type SystemRole struct {
	Code        string
	Name        string
	Description string
	Permissions []string
}

// systemRoles are the global (tenant_id NULL) notification roles and their permission codes. auth
// seeds the same codes for notifications_admin, operator and viewer (auth-api cmd/seed
// seed_permissions.go), so a token carries them; keep the two in step.
var systemRoles = []SystemRole{
	{Code: "notifications_admin", Name: "Notifications Admin", Description: "Full administrative access to all notification features",
		Permissions: []string{
			"notifications.notifications.add",
			"notifications.notifications.view",
			"notifications.notifications.view_own",
			"notifications.notifications.change",
			"notifications.notifications.delete",
			"notifications.notifications.manage",
			"notifications.templates.add",
			"notifications.templates.view",
			"notifications.templates.change",
			"notifications.templates.delete",
			"notifications.templates.manage",
			"notifications.providers.view",
			"notifications.providers.change",
			"notifications.providers.manage",
			"notifications.billing.view",
			"notifications.billing.manage",
			"notifications.delivery_logs.view",
			"notifications.delivery_logs.view_own",
			"notifications.delivery_logs.delete",
			"notifications.config.view",
			"notifications.config.change",
			"notifications.config.manage",
			"notifications.users.view",
			"notifications.users.view_own",
			"notifications.users.change",
			"notifications.users.manage",
			"notifications.analytics.view",
			"notifications.analytics.manage",
			"notifications.whatsapp_inbox.view",
			"notifications.whatsapp_inbox.reply",
			"notifications.broadcasts.manage",
			"notifications.broadcasts.approve",
		}},
	{Code: "operator", Name: "Operator", Description: "Can send notifications, manage templates and providers",
		Permissions: []string{
			"notifications.notifications.add",
			"notifications.notifications.view",
			"notifications.notifications.view_own",
			"notifications.notifications.change",
			"notifications.templates.add",
			"notifications.templates.view",
			"notifications.templates.change",
			"notifications.templates.manage",
			"notifications.providers.view",
			"notifications.providers.change",
			"notifications.billing.view",
			"notifications.delivery_logs.view",
			"notifications.delivery_logs.view_own",
			"notifications.config.view",
			"notifications.users.view",
			"notifications.users.view_own",
			"notifications.analytics.view",
			"notifications.analytics.manage",
			"notifications.whatsapp_inbox.view",
			"notifications.whatsapp_inbox.reply",
			"notifications.broadcasts.manage",
		}},
	{Code: "viewer", Name: "Viewer", Description: "Read-only access to notifications, templates, and analytics",
		Permissions: []string{
			"notifications.notifications.view_own",
			"notifications.templates.view",
			"notifications.providers.view",
			"notifications.billing.view",
			"notifications.delivery_logs.view_own",
			"notifications.config.view",
			"notifications.users.view_own",
			"notifications.analytics.view",
			"notifications.whatsapp_inbox.view",
		}},
}

// authCoreRoles are roles auth-api owns as core platform roles; auth keeps them as it seeds them and
// would list a push of them as a conflict, so they are not pushed.
var authCoreRoles = map[string]bool{"viewer": true}

// SystemRoles returns the global notification roles (copies the caller may keep).
func SystemRoles() []SystemRole {
	out := make([]SystemRole, 0, len(systemRoles))
	for _, r := range systemRoles {
		r.Permissions = slices.Clone(r.Permissions)
		out = append(out, r)
	}
	return out
}

// SSOCatalogue is the role catalogue pushed to auth-api's POST /api/v1/s2s/roles/sync
// (internal/rolesync): notifications_admin and operator, scope notifications, with their permission
// codes. viewer is auth's core role and stays as auth seeds it (with the same notifications codes).
func SSOCatalogue() []rolesync.Role {
	out := make([]rolesync.Role, 0, len(systemRoles))
	for _, r := range systemRoles {
		if authCoreRoles[r.Code] {
			continue
		}
		out = append(out, rolesync.Role{Code: r.Code, Name: r.Name, Description: r.Description, Scope: ServiceTag,
			Permissions: slices.Clone(r.Permissions)})
	}
	return out
}

package main

import (
	"os"
	"strings"
	"testing"

	"github.com/bengobox/notifications-api/internal/modules/rbac"
)

// Every permission a system role holds (rbac.SystemRoles, also pushed to auth) must be seeded in
// seedNotificationPermissions, or the role's permission refresh points at a missing row.
func TestEverySystemRolePermissionIsSeeded(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rbac.SystemRoles() {
		for _, p := range r.Permissions {
			if !strings.Contains(string(src), `{"`+p+`", "`) {
				t.Errorf("%s: permission %s is not seeded in seedNotificationPermissions", r.Code, p)
			}
		}
	}
}

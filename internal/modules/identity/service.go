package identity

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/modules/rbac"
	"github.com/bengobox/notifications-api/internal/modules/tenant"
)

// Service coordinates identity workflows across persistence and token services.
// Authentication is handled entirely by the SSO (auth-service) via OIDC.
// This service manages local user records synced from auth-service via NATS events.
type Service struct {
	repo         Repository
	logger       *zap.Logger
	now          func() time.Time
	tenantSyncer *tenant.Syncer
	// rbacSvc resolves this service's OWN local role assignments (Settings > Users & Roles,
	// UserRoleAssignment) — optional (nil-tolerant); when set, GetUser merges their permissions
	// into the returned user. This is the FALLBACK/local-addition tier only: auth-service's own
	// JWT-embedded roles/permissions (checked first, in authenticator.go's RequireRoles/
	// RequirePermissions) always take precedence when present — local assignments can only ADD
	// notifications-specific capability on top, never override or reduce what auth-service grants,
	// and can never reach platform-wide permissions (no seeded local role includes
	// notifications.platform.* — see cmd/seed's rolePermissions).
	rbacSvc *rbac.Service
}

// NewService constructs the identity service with provided dependencies. rbacSvc is optional.
func NewService(repo Repository, logger *zap.Logger, tenantSyncer *tenant.Syncer, rbacSvc *rbac.Service) *Service {
	return &Service{
		repo:         repo,
		logger:       logger.Named("identity.Service"),
		now:          time.Now,
		tenantSyncer: tenantSyncer,
		rbacSvc:      rbacSvc,
	}
}

// mergeLocalRolePermissions augments user.Permissions with whatever this service's own local RBAC
// module (Settings > Users & Roles) has assigned for user.TenantID — additive only, never removes
// anything auth-service already granted. Best-effort: any lookup failure just leaves the user
// unchanged rather than failing the request over a local-permission enrichment step.
func (s *Service) mergeLocalRolePermissions(ctx context.Context, user *User) *User {
	if s.rbacSvc == nil || user == nil {
		return user
	}
	tenantID, err := uuid.Parse(user.TenantID)
	if err != nil {
		return user
	}
	perms, err := s.rbacSvc.GetUserPermissions(ctx, tenantID, user.ID)
	if err != nil || len(perms) == 0 {
		return user
	}
	have := make(map[Permission]bool, len(user.Permissions))
	for _, p := range user.Permissions {
		have[p] = true
	}
	for _, p := range perms {
		perm := Permission(p.PermissionCode)
		if !have[perm] {
			user.Permissions = append(user.Permissions, perm)
			have[perm] = true
		}
	}
	return user
}

// SyncUserFromAuthService syncs user data from auth-service to local database.
func (s *Service) SyncUserFromAuthService(ctx context.Context, authServiceUserID uuid.UUID, tenantID string, authUserData map[string]interface{}) (*User, error) {
	return s.syncUserFromAuthService(ctx, authServiceUserID, tenantID, authUserData)
}

// EnsureUserFromToken (JIT provisioning): returns the local user for the given auth-service user ID,
// creating a minimal user from token claims if not found.
func (s *Service) EnsureUserFromToken(ctx context.Context, authServiceUserID uuid.UUID, tenantIDOrSlug string, authUserData map[string]interface{}) (*User, error) {
	user, err := s.repo.FindUserByAuthServiceID(ctx, authServiceUserID)
	if err == nil && user != nil {
		return s.mergeLocalRolePermissions(ctx, user), nil
	}
	tenantID := tenantIDOrSlug
	if tenantIDOrSlug != "" {
		if _, err := uuid.Parse(tenantIDOrSlug); err != nil {
			// JIT Sync Tenant before we hit DB for it.
			if s.tenantSyncer != nil {
				realTenantID, syncErr := s.tenantSyncer.SyncTenant(ctx, tenantIDOrSlug)
				if syncErr != nil {
					s.logger.Warn("tenant sync failed during JIT user provisioning", zap.Error(syncErr))
				} else {
					tenantID = realTenantID.String()
				}
			}

			// If tenantID is still the slug, resolve from local DB
			if tenantID == tenantIDOrSlug {
				t, err := s.repo.FindTenantBySlug(ctx, tenantIDOrSlug)
				if err != nil {
					return nil, fmt.Errorf("identity: resolve tenant for JIT: %w", err)
				}
				tenantID = t.ID.String()
			}
		}
	}
	if authUserData == nil {
		authUserData = map[string]interface{}{}
	}
	return s.createUserFromAuthService(ctx, authServiceUserID, tenantID, authUserData)
}

// ListUsersByTenant returns the local user directory for one tenant — used by Settings > Users &
// Roles to populate the role-assignment picker (see repository_ent.go's ListUsersByTenant for the
// "JIT-synced local cache" caveat).
func (s *Service) ListUsersByTenant(ctx context.Context, tenantID uuid.UUID) ([]*User, error) {
	return s.repo.ListUsersByTenant(ctx, tenantID)
}

// GetUser returns a user by identifier, with local RBAC-assigned permissions merged in (see
// mergeLocalRolePermissions) — called on every authenticated request via RequireAuth, so a role
// assigned/revoked via Settings > Users & Roles takes effect on the user's very next request, no
// re-login required.
func (s *Service) GetUser(ctx context.Context, id uuid.UUID) (*User, error) {
	user, err := s.repo.FindUserByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.mergeLocalRolePermissions(ctx, user), nil
}

func (s *Service) syncUserFromAuthService(ctx context.Context, authServiceUserID uuid.UUID, tenantID string, authUserData map[string]interface{}) (*User, error) {
	// Try to find existing user by auth_service_user_id
	user, err := s.repo.FindUserByAuthServiceID(ctx, authServiceUserID)
	if err == nil && user != nil {
		return s.updateUserFromAuthService(ctx, user, authUserData)
	}

	// Try to find by email
	email, _ := authUserData["email"].(string)
	if email != "" {
		user, err = s.repo.FindUserByEmail(ctx, email)
		if err == nil && user != nil {
			user.AuthServiceUserID = &authServiceUserID
			now := s.now()
			user.SyncAt = &now
			user.SyncStatus = "synced"
			if err := s.repo.UpdateUser(ctx, user); err != nil {
				return nil, fmt.Errorf("identity: update user with auth-service ID: %w", err)
			}
			return s.updateUserFromAuthService(ctx, user, authUserData)
		}
	}

	return s.createUserFromAuthService(ctx, authServiceUserID, tenantID, authUserData)
}

func (s *Service) updateUserFromAuthService(ctx context.Context, user *User, authUserData map[string]interface{}) (*User, error) {
	if email, ok := authUserData["email"].(string); ok && email != "" {
		user.Email = email
	}
	if fullName, ok := authUserData["full_name"].(string); ok && fullName != "" {
		user.FullName = fullName
	}
	if phone, ok := authUserData["phone"].(string); ok {
		user.Phone = phone
	}
	if status, ok := authUserData["status"].(string); ok {
		user.Status = status
	}
	if verified, ok := authUserData["email_verified"].(bool); ok {
		user.EmailVerified = verified
	}

	now := s.now()
	user.SyncAt = &now
	user.SyncStatus = "synced"
	user.UpdatedAt = now
	user.LastLoginAt = &now
	user.Metadata = withAuthRoles(user.Metadata, authUserData)

	rolesFromAuth := extractRolesFromAuthServiceUser(authUserData, user.Email)
	permissionsFromAuth := extractPermissionsFromAuthServiceUser(authUserData)
	if len(rolesFromAuth) > 0 {
		user.Roles = mergeRoles(user.Roles, rolesFromAuth)
	}
	if len(permissionsFromAuth) > 0 {
		user.Permissions = mergePermissions(user.Permissions, permissionsFromAuth)
	} else if len(rolesFromAuth) > 0 {
		user.Permissions = ConsolidatePermissions(user.Roles)
	}

	if err := s.repo.UpdateUser(ctx, user); err != nil {
		return nil, fmt.Errorf("identity: update user from auth-service: %w", err)
	}

	return user, nil
}

func (s *Service) createUserFromAuthService(ctx context.Context, authServiceUserID uuid.UUID, tenantID string, authUserData map[string]interface{}) (*User, error) {
	email, _ := authUserData["email"].(string)
	fullName, _ := authUserData["full_name"].(string)
	if fullName == "" {
		if name, ok := authUserData["name"].(string); ok {
			fullName = name
		}
	}
	if fullName == "" {
		fullName = email
	}

	phone, _ := authUserData["phone"].(string)
	status, _ := authUserData["status"].(string)
	if status == "" {
		status = "active"
	}

	// Default role for notifications-service is viewer, for staff only: a person whose auth roles
	// are all customer-facing (customer, student, parent, member, driver) gets no local role, so
	// a storefront customer never reads the tenant's notifications, templates, billing or inbox.
	var roles []Role
	if !customerOnly(rawAuthRoles(authUserData)) {
		roles = []Role{RoleViewer}
	}
	rolesFromAuth := extractRolesFromAuthServiceUser(authUserData, email)
	if len(rolesFromAuth) > 0 {
		roles = mergeRoles(roles, rolesFromAuth)
	}

	permissionsFromAuth := extractPermissionsFromAuthServiceUser(authUserData)
	var permissions []Permission
	if len(permissionsFromAuth) > 0 {
		permissions = permissionsFromAuth
	} else {
		permissions = ConsolidatePermissions(roles)
	}

	emailVerified, _ := authUserData["email_verified"].(bool)

	now := s.now()
	user := &User{
		ID:                authServiceUserID,
		TenantID:          tenantID,
		AuthServiceUserID: &authServiceUserID,
		Email:             email,
		EmailVerified:     emailVerified,
		FullName:          fullName,
		Phone:             phone,
		Status:            status,
		Roles:             roles,
		Permissions:       permissions,
		SyncStatus:        "synced",
		SyncAt:            &now,
		CreatedAt:         now,
		UpdatedAt:         now,
		Metadata:          withAuthRoles(nil, authUserData),
	}

	if err := s.repo.CreateUser(ctx, user); err != nil {
		return nil, fmt.Errorf("identity: create user from auth-service: %w", err)
	}

	return user, nil
}

// extractRolesFromAuthServiceUser extracts roles from auth-service user data.
func extractRolesFromAuthServiceUser(authUserData map[string]interface{}, email string) []Role {
	var roles []Role

	// Platform owner with superuser role gets full admin access
	isPlatformOwner, _ := authUserData["is_platform_owner"].(bool)
	if isPlatformOwner {
		return []Role{RoleSuperAdmin, RoleAdmin}
	}

	// Check for roles array ([]interface{} from JSON)
	if rolesData, ok := authUserData["roles"].([]interface{}); ok {
		for _, r := range rolesData {
			if roleStr, ok := r.(string); ok {
				switch roleStr {
				case "superuser":
					roles = append(roles, RoleSuperAdmin)
				case "admin":
					roles = append(roles, RoleAdmin)
				case "manager":
					roles = append(roles, RoleManager)
				case "viewer", "user":
					roles = append(roles, RoleViewer)
				}
			}
		}
	}

	// Also check for string roles
	if rolesData, ok := authUserData["roles"].([]string); ok {
		for _, roleStr := range rolesData {
			switch strings.ToLower(roleStr) {
			case "superuser":
				roles = append(roles, RoleSuperAdmin)
			case "admin":
				roles = append(roles, RoleAdmin)
			case "manager":
				roles = append(roles, RoleManager)
			case "viewer", "user":
				roles = append(roles, RoleViewer)
			}
		}
	}

	return roles
}

// customerOnly reports whether every auth role is customer-facing (CustomerFacingRoles). No
// roles at all is not customer-only: an event without roles keeps the staff default.
func customerOnly(authRoles []string) bool {
	if len(authRoles) == 0 {
		return false
	}
	facing := map[string]bool{}
	for _, r := range customerFacingRoles {
		facing[r] = true
	}
	for _, r := range authRoles {
		if !facing[r] {
			return false
		}
	}
	return true
}

// extractPermissionsFromAuthServiceUser extracts permissions from auth-service user data.
func extractPermissionsFromAuthServiceUser(authUserData map[string]interface{}) []Permission {
	var permissions []Permission

	if permsData, ok := authUserData["permissions"].([]interface{}); ok {
		for _, p := range permsData {
			if permStr, ok := p.(string); ok {
				permissions = append(permissions, Permission(permStr))
			}
		}
	}

	if permsData, ok := authUserData["permissions"].([]string); ok {
		for _, permStr := range permsData {
			permissions = append(permissions, Permission(permStr))
		}
	}

	return permissions
}

// mergePermissions merges two permission slices, removing duplicates.
func mergePermissions(existing []Permission, newPerms []Permission) []Permission {
	permMap := make(map[Permission]bool)
	for _, p := range existing {
		permMap[p] = true
	}
	for _, p := range newPerms {
		permMap[p] = true
	}
	var merged []Permission
	for p := range permMap {
		merged = append(merged, p)
	}
	return merged
}

// mergeRoles merges two role slices, removing duplicates.
func mergeRoles(existing []Role, newRoles []Role) []Role {
	roleMap := make(map[Role]bool)
	for _, r := range existing {
		roleMap[r] = true
	}
	for _, r := range newRoles {
		roleMap[r] = true
	}
	var merged []Role
	for r := range roleMap {
		merged = append(merged, r)
	}
	return merged
}

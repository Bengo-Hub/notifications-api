package providers

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/bengobox/notifications-api/internal/modules/wapool"
)

// SharedPool is the shared WhatsApp number tenantID sends from: the platform configured one, the
// tenant's business type is a member and it has no number of its own.
func (m *Manager) SharedPool(ctx context.Context, tenantID string) (wapool.Config, bool) {
	if tenantID == "" || tenantID == m.PlatformID {
		return wapool.Config{}, false
	}
	s, err := m.loadTenantOnlyWhatsApp(ctx, tenantID)
	if err != nil || strings.TrimSpace(s["phone_number_id"]) != "" {
		return wapool.Config{}, false
	}
	raw, useCase, err := m.poolLookup(ctx, tenantID)
	if err != nil {
		return wapool.Config{}, false
	}
	c, ok := wapool.ParseConfig(raw)
	if !ok || !c.Member(useCase) {
		return wapool.Config{}, false
	}
	return c, true
}

// SignsAs is the name heading what tenantID writes from the shared number, "" when unknown.
func (m *Manager) SignsAs(ctx context.Context, tenantID string) string {
	id, err := uuid.Parse(tenantID)
	if err != nil || m.SignerName == nil {
		return ""
	}
	return m.SignerName(ctx, id)
}

// poolLookup reads the platform's shared-number setting and the tenant's business type.
func (m *Manager) poolLookup(ctx context.Context, tenantID string) (raw, useCase string, err error) {
	if m.sharedPool != nil {
		return m.sharedPool(ctx, tenantID)
	}
	id, err := uuid.Parse(tenantID)
	if err != nil || m.db == nil {
		return "", "", errors.New("no tenant lookup")
	}
	err = m.db.QueryRow(ctx, `SELECT c.config_value, COALESCE(t.use_case, '')
		FROM service_configs c, tenants t
		WHERE c.config_key = $1 AND c.tenant_id IS NULL AND t.id = $2`, wapool.ConfigKey, id).Scan(&raw, &useCase)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	return raw, useCase, err
}

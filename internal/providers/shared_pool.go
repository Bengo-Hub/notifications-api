package providers

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/bengobox/notifications-api/internal/modules/wapool"
	"github.com/bengobox/notifications-api/internal/providers/whatsapp"
)

type chatNumberKey struct{}

// WithChatNumber marks ctx as answering a chat held on phoneNumberID. WhatsApp takes a free answer
// only from the number the person wrote to, so a chat on the shared number is answered from it
// even by a business that has linked a number of its own since.
func WithChatNumber(ctx context.Context, phoneNumberID string) context.Context {
	return context.WithValue(ctx, chatNumberKey{}, phoneNumberID)
}

// HasOwnNumber reports whether tenantID linked a WhatsApp number that can send. One saved without
// a token to send with cannot, so it takes nothing over.
func (m *Manager) HasOwnNumber(ctx context.Context, tenantID string) (bool, error) {
	id, err := m.ownNumberID(ctx, tenantID)
	return id != "", err
}

func (m *Manager) ownNumberID(ctx context.Context, tenantID string) (string, error) {
	s, err := m.loadTenantOnlyWhatsApp(ctx, tenantID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(s["access_token"]) == "" && strings.TrimSpace(s[TokenSourceKey]) != TokenSourcePlatform {
		return "", nil
	}
	return strings.TrimSpace(s["phone_number_id"]), nil
}

// AssistantNumber is the number on which MarketFlow's assistant answers everybody who writes to
// tenantID: its own, else the shared one (owner, 28 December 2026). It is false for a business
// type that does not share a number; there the assistant answers only leads in a follow-up.
func (m *Manager) AssistantNumber(ctx context.Context, tenantID string) (string, bool) {
	c, ok := m.memberPool(ctx, tenantID)
	if !ok {
		return "", false
	}
	own, err := m.ownNumberID(ctx, tenantID)
	if err != nil {
		return "", false
	}
	if own != "" {
		return own, true
	}
	return c.PhoneNumberID, true
}

// memberPool is the shared number's settings when tenantID's business type is one it serves.
func (m *Manager) memberPool(ctx context.Context, tenantID string) (wapool.Config, bool) {
	if tenantID == "" || tenantID == m.PlatformID {
		return wapool.Config{}, false
	}
	raw, useCase, err := m.poolLookup(ctx, tenantID)
	if err != nil {
		return wapool.Config{}, false
	}
	c, ok := wapool.ParseConfig(raw)
	return c, ok && c.Member(useCase)
}

// OwnNumber is the number tenantID linked, with its country code and digits only, "" when Meta
// does not say.
func (m *Manager) OwnNumber(ctx context.Context, tenantID string) string {
	p, err := m.GetWhatsAppProvider(ctx, tenantID, "")
	if err != nil {
		return ""
	}
	reader, ok := p.(AccountInfoProvider)
	if !ok {
		return ""
	}
	info, err := reader.AccountInfo(ctx)
	if err != nil {
		return ""
	}
	shown, _ := info["display_phone_number"].(string)
	return whatsapp.InternationalNumber(shown, "")
}

// SharedPool is the shared WhatsApp number tenantID sends from: the platform configured one, the
// tenant's business type is a member and it linked no number of its own, which always comes first.
func (m *Manager) SharedPool(ctx context.Context, tenantID string) (wapool.Config, bool) {
	chat, _ := ctx.Value(chatNumberKey{}).(string)
	own, err := m.HasOwnNumber(ctx, tenantID)
	if err != nil || (own && chat == "") {
		return wapool.Config{}, false
	}
	c, ok := m.memberPool(ctx, tenantID)
	if !ok || (own && chat != c.PhoneNumberID) {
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

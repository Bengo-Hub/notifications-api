// Package devices finds the phones and browsers a push message goes to.
package devices

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/devicetoken"
	"github.com/bengobox/notifications-api/internal/ent/predicate"
	entuser "github.com/bengobox/notifications-api/internal/ent/user"
	"github.com/bengobox/notifications-api/internal/messaging"
)

// Tokens are the active push tokens these people registered in the tenant. Devices are kept under
// the auth-service user id, which is not always the id of the local users row.
func Tokens(ctx context.Context, client *ent.Client, tenantID uuid.UUID, authUserIDs ...uuid.UUID) ([]string, error) {
	if client == nil || len(authUserIDs) == 0 {
		return nil, nil
	}
	rows, err := client.DeviceToken.Query().
		Where(devicetoken.TenantID(tenantID), devicetoken.UserIDIn(authUserIDs...), devicetoken.IsActive(true)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	toks := make([]string, 0, len(rows))
	for _, r := range rows {
		toks = append(toks, r.Token)
	}
	return messaging.NormalizeRecipients(toks, "push"), nil
}

// TokensWhere is Tokens for the tenant's users that match.
func TokensWhere(ctx context.Context, client *ent.Client, tenantID uuid.UUID, match predicate.User) ([]string, error) {
	if client == nil {
		return nil, nil
	}
	people, err := client.User.Query().Where(entuser.TenantID(tenantID), match).All(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(people))
	for _, p := range people {
		if p.AuthServiceUserID != uuid.Nil {
			ids = append(ids, p.AuthServiceUserID)
		}
	}
	return Tokens(ctx, client, tenantID, ids...)
}

// TokensByEmail is Tokens for the tenant's user with this email. Someone without an account has none.
func TokensByEmail(ctx context.Context, client *ent.Client, tenantID uuid.UUID, email string) ([]string, error) {
	if email = strings.TrimSpace(email); email == "" {
		return nil, nil
	}
	return TokensWhere(ctx, client, tenantID, entuser.EmailEqualFold(email))
}

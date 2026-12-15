package whatsappinbox

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/whatsappmessage"
)

// A staff device can keep its own copy of the inbox (docs/whatsapp-inbox-device-storage.md). It
// catches up through this feed: every message of the tenant, oldest first, after a cursor.

// syncSettle holds back the newest messages. created_at is set by the pod before its transaction
// commits, so a message can appear behind one already handed out; a cursor that had moved past it
// would never return it. The open thread shows new messages at once, from its own request.
const syncSettle = 10 * time.Second

// ErrBadSyncCursor is returned for a cursor this feed did not issue.
var ErrBadSyncCursor = errors.New("invalid sync cursor")

// SyncCursor is the place of one message in the feed. It carries the time and the id, not only the
// id, so it stays valid after the message itself has been deleted.
type SyncCursor struct {
	At time.Time
	ID uuid.UUID
}

func (c SyncCursor) String() string {
	if c.ID == uuid.Nil {
		return ""
	}
	return c.At.UTC().Format(time.RFC3339Nano) + "_" + c.ID.String()
}

// ParseSyncCursor reads a cursor; empty is the start of the feed.
func ParseSyncCursor(s string) (SyncCursor, error) {
	if s == "" {
		return SyncCursor{}, nil
	}
	at, id, ok := strings.Cut(s, "_")
	if !ok {
		return SyncCursor{}, ErrBadSyncCursor
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return SyncCursor{}, ErrBadSyncCursor
	}
	u, err := uuid.Parse(id)
	if err != nil || u == uuid.Nil {
		return SyncCursor{}, ErrBadSyncCursor
	}
	return SyncCursor{At: t, ID: u}, nil
}

// ListMessagesAfter returns up to limit of the tenant's messages after the cursor, oldest first
// across all conversations, the cursor for the next call and whether more are ready now. With
// nothing new the cursor comes back unchanged.
func (s *Service) ListMessagesAfter(ctx context.Context, tenantID uuid.UUID, after SyncCursor, limit int) ([]*ent.WhatsAppMessage, SyncCursor, bool, error) {
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	q := s.client.WhatsAppMessage.Query().
		Where(whatsappmessage.TenantID(tenantID), whatsappmessage.CreatedAtLT(time.Now().Add(-syncSettle)))
	if after.ID != uuid.Nil {
		q = q.Where(whatsappmessage.Or(
			whatsappmessage.CreatedAtGT(after.At),
			whatsappmessage.And(whatsappmessage.CreatedAt(after.At), whatsappmessage.IDGT(after.ID)),
		))
	}
	rows, err := q.Order(ent.Asc(whatsappmessage.FieldCreatedAt), ent.Asc(whatsappmessage.FieldID)).
		Limit(limit + 1).
		All(ctx)
	if err != nil {
		return nil, after, false, err
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	if n := len(rows); n > 0 {
		after = SyncCursor{At: rows[n-1].CreatedAt, ID: rows[n-1].ID}
	}
	return rows, after, more, nil
}

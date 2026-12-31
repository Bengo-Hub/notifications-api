package maildelivery

import (
	"context"
	"time"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/deliverylog"
)

// lookback bounds the fallback match: a bounce without a usable Message-ID is attributed to the
// newest sent email to that address within the queue's retry life, never to older mail.
const lookback = 7 * 24 * time.Hour

// EntStore is the delivery log backed Store.
type EntStore struct{ client *ent.Client }

// NewEntStore wraps the ent client.
func NewEntStore(client *ent.Client) *EntStore { return &EntStore{client: client} }

// MarkBounced implements Store.
func (s *EntStore) MarkBounced(ctx context.Context, token, recipient string) ([]Marked, error) {
	if token != "" {
		rows, err := s.client.DeliveryLog.Query().
			Where(
				deliverylog.Channel("email"),
				deliverylog.MessageID(token),
				deliverylog.RecipientEqualFold(recipient),
			).
			All(ctx)
		if err != nil {
			return nil, err
		}
		// The mail server sends a batch again when it got no answer: a row that is flagged already is
		// this same bounce, not one of another email.
		if len(rows) > 0 {
			return s.flag(ctx, rows)
		}
	}
	row, err := s.client.DeliveryLog.Query().
		Where(
			deliverylog.Channel("email"),
			deliverylog.Status("sent"),
			deliverylog.RecipientEqualFold(recipient),
			deliverylog.CreatedAtGTE(time.Now().Add(-lookback)),
		).
		Order(ent.Desc(deliverylog.FieldCreatedAt)).
		First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.flag(ctx, []*ent.DeliveryLog{row})
}

// flag marks the rows that are not marked yet and returns those.
func (s *EntStore) flag(ctx context.Context, rows []*ent.DeliveryLog) ([]Marked, error) {
	var out []Marked
	for _, r := range rows {
		if r.Status == StatusBounced {
			continue
		}
		if err := s.client.DeliveryLog.UpdateOneID(r.ID).SetStatus(StatusBounced).Exec(ctx); err != nil {
			return out, err
		}
		out = append(out, Marked{TenantID: r.TenantID, Template: r.TemplateID, RequestID: r.MessageID, Recipient: r.Recipient, Metadata: r.Metadata})
	}
	return out, nil
}

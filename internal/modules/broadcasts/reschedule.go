package broadcasts

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent"
	entbroadcast "github.com/bengobox/notifications-api/internal/ent/broadcast"
)

const (
	// metaChosenHour marks a greeting that goes out at its send time even at night.
	metaChosenHour = "any_hour"
	// chosenHourFor is how long after the send time a greeting may still go out at night.
	chosenHourFor = 2 * time.Hour
)

// Reschedule moves an approved broadcast that has not started to another time. Marketing keeps the
// daytime hours; anyHour lets a greeting take another one, such as midnight on New Year.
func (s *Service) Reschedule(ctx context.Context, id uuid.UUID, at time.Time, anyHour bool, sender Sender) (*ent.Broadcast, error) {
	b, err := s.Get(ctx, id, sender.TenantID)
	if err != nil {
		return nil, err
	}
	if b.Status != entbroadcast.StatusScheduled {
		return nil, ErrBadTransition
	}
	if at.Before(time.Now()) {
		return nil, Invalid(errors.New("the send time has passed"))
	}
	meta := cloneMap(b.Metadata)
	delete(meta, metaChosenHour)
	if b.Class == entbroadcast.ClassMarketing && !inDaytime(b, at) {
		switch {
		case b.Kind != entbroadcast.KindGreeting:
			return nil, Invalid(errors.New("offers and updates go out in the daytime only; pick a time between 08:00 and 20:00"))
		case !anyHour:
			return nil, Invalid(errors.New("that time is outside 08:00 to 20:00; confirm it with any_hour to send the greeting at night"))
		}
		meta[metaChosenHour] = true
	}
	n, err := s.client.Broadcast.Update().
		Where(entbroadcast.ID(b.ID), entbroadcast.StatusEQ(entbroadcast.StatusScheduled)).
		SetSendAt(at).SetMetadata(meta).Save(ctx)
	if err != nil {
		return nil, err
	}
	if n == 0 { // it started in the meantime
		return nil, ErrBadTransition
	}
	s.log.Info("broadcast rescheduled", zap.String("broadcast", b.ID.String()), zap.Time("send_at", at), zap.String("by", sender.By))
	return s.client.Broadcast.Get(ctx, b.ID)
}

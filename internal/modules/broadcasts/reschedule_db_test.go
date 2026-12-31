package broadcasts

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	entbroadcast "github.com/bengobox/notifications-api/internal/ent/broadcast"
)

func TestReschedule(t *testing.T) {
	client, _ := testDB(t)
	ctx := context.Background()
	tenant := uuid.New()
	svc, sender := NewService(client, zap.NewNop()), Sender{TenantID: &tenant, By: "admin@example.com"}
	loc := mustLoc("Africa/Nairobi")
	next := time.Now().In(loc).AddDate(0, 0, 2)
	midnight := time.Date(next.Year(), next.Month(), next.Day(), 0, 0, 0, 0, loc)
	add := func(kind entbroadcast.Kind, status entbroadcast.Status) uuid.UUID {
		return client.Broadcast.Create().SetScope(entbroadcast.ScopeTenant).SetTenantID(tenant).SetKind(kind).
			SetClass(entbroadcast.ClassMarketing).SetStatus(status).SetTitle("New Year").SetChannels([]string{"email"}).
			SetContent(map[string]any{}).SetAudience(map[string]any{"type": AudienceTenantCustomers}).SetRequestedBy("planner").
			SetSendAt(midnight.Add(9 * time.Hour)).SetMetadata(map[string]any{"timezone": "Africa/Nairobi", "occasion_key": "new_year"}).
			SaveX(ctx).ID
	}
	greeting := add(entbroadcast.KindGreeting, entbroadcast.StatusScheduled)
	offer := add(entbroadcast.KindMarketing, entbroadcast.StatusScheduled)
	started := add(entbroadcast.KindGreeting, entbroadcast.StatusSending)

	var invalid *ValidationError
	if _, err := svc.Reschedule(ctx, greeting, midnight, false, sender); !errors.As(err, &invalid) {
		t.Errorf("a night time nobody confirmed: %v", err)
	}
	if _, err := svc.Reschedule(ctx, offer, midnight, true, sender); !errors.As(err, &invalid) {
		t.Errorf("an offer at night: %v", err)
	}
	if _, err := svc.Reschedule(ctx, greeting, time.Now().Add(-time.Minute), true, sender); !errors.As(err, &invalid) {
		t.Errorf("a time that has passed: %v", err)
	}
	if _, err := svc.Reschedule(ctx, started, midnight, true, sender); !errors.Is(err, ErrBadTransition) {
		t.Errorf("a broadcast that has started: %v", err)
	}
	other := uuid.New()
	if _, err := svc.Reschedule(ctx, greeting, midnight, true, Sender{TenantID: &other}); !errors.Is(err, ErrNotFound) {
		t.Errorf("another company's broadcast: %v", err)
	}

	b, err := svc.Reschedule(ctx, greeting, midnight, true, sender)
	if err != nil {
		t.Fatal(err)
	}
	if !b.SendAt.Equal(midnight) || !inSendWindow(b, midnight.Add(time.Minute)) || b.Metadata["occasion_key"] != "new_year" {
		t.Errorf("moved to %v with %v", b.SendAt, b.Metadata)
	}
	// Moved back to the day, it keeps the daytime hours again.
	b, err = svc.Reschedule(ctx, greeting, midnight.Add(10*time.Hour), true, sender)
	if err != nil || inSendWindow(b, midnight.Add(23*time.Hour)) {
		t.Errorf("back in the day: %v %v", err, b)
	}
}

package tenantmerge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	eventslib "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent"
	entbroadcast "github.com/bengobox/notifications-api/internal/ent/broadcast"
	"github.com/bengobox/notifications-api/internal/testdb"
)

type nookShape struct {
	client *ent.Client
	db     *sql.DB
	svc    *Service
	req    Request
}

// openNook seeds The Nook's production shape (24 December 2026): 2 broadcasts, 3 recipients,
// 5 delivery logs and 1 user, plus one sender setting and two opt-outs, one of which Urban Loft
// already holds.
func openNook(t *testing.T, history bool) nookShape {
	t.Helper()
	tdb := testdb.Open(t)
	db, err := sql.Open("pgx", tdb.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	c := tdb.Client
	nook, loft, outlet := uuid.New(), uuid.New(), uuid.New()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(c.Tenant.Create().SetID(nook).SetName("The Nook").SetSlug("the-nook").Exec(ctx))
	must(c.Tenant.Create().SetID(loft).SetName("Urban Loft").SetSlug("urban-loft").Exec(ctx))
	var bcasts []uuid.UUID
	for _, title := range []string{"Easter offer", "Christmas"} {
		b, err := c.Broadcast.Create().SetScope(entbroadcast.ScopeTenant).SetTenantID(nook).SetTitle(title).
			SetChannels([]string{"email"}).SetContent(map[string]any{}).SetAudience(map[string]any{}).Save(ctx)
		must(err)
		bcasts = append(bcasts, b.ID)
	}
	for i, b := range []uuid.UUID{bcasts[0], bcasts[0], bcasts[1]} {
		must(c.BroadcastRecipient.Create().SetBroadcastID(b).SetTenantID(nook).SetChannel("email").
			SetAddressHash(uuid.NewString()[:8] + string(rune('a'+i))).Exec(ctx))
	}
	for i := 0; i < 5; i++ {
		must(c.DeliveryLog.Create().SetTenantID(nook.String()).SetTemplateID("the_nook/booking_confirmed").
			SetChannel("email").SetRecipient("guest@example.com").Exec(ctx))
	}
	must(c.User.Create().SetTenantID(nook).SetEmail("desk@thenook.test").SetFullName("Front desk").Exec(ctx))
	must(c.User.Create().SetTenantID(loft).SetEmail("owner@loft.test").SetFullName("Owner").Exec(ctx))
	must(c.ProviderSetting.Create().SetTenantID(nook.String()).SetChannel("email").SetProvider("smtp").
		SetProviderType("email").SetProviderName("smtp").SetKey("from").SetValue("hello@thenook.test").Exec(ctx))
	must(c.ProviderSetting.Create().SetTenantID(loft.String()).SetChannel("email").SetProvider("smtp").
		SetProviderType("email").SetProviderName("smtp").SetKey("from").SetValue("hello@loft.test").Exec(ctx))
	must(c.Suppression.Create().SetTenantID(nook).SetChannel("email").SetAddressHash("both").Exec(ctx))
	must(c.Suppression.Create().SetTenantID(loft).SetChannel("email").SetAddressHash("both").Exec(ctx))
	must(c.Suppression.Create().SetTenantID(nook).SetChannel("email").SetAddressHash("nook-only").Exec(ctx))

	req := Request{
		MergeID: uuid.New(), SourceID: nook, SourceSlug: "the-nook", TargetID: loft, TargetSlug: "urban-loft",
		HQOutletID: outlet, Steps: []Step{{Service: "subscriptions"}, {Service: StepName, History: history}},
	}
	return nookShape{client: c, db: db, svc: New(db, eventslib.NewSQLOutboxRepository(db), nil, zap.NewNop()), req: req}
}

func (n nookShape) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var c int
	if err := n.db.QueryRow(query, args...).Scan(&c); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return c
}

func (n nookShape) answers(t *testing.T, outcome string) []map[string]any {
	t.Helper()
	rows, err := n.db.Query(`SELECT payload FROM outbox_events WHERE aggregate_type = $1 AND event_type = $2 AND tenant_id = $3`,
		answerAggregate, outcome, n.req.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var ev struct {
			Payload map[string]any `json:"payload"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatal(err)
		}
		out = append(out, ev.Payload)
	}
	return out
}

func TestHandleMovesTheNook(t *testing.T) {
	n := openNook(t, true)
	ctx := context.Background()
	res, err := n.svc.Handle(ctx, n.req)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"provider_settings": 1, "suppressions": 1, "users": 1, "broadcasts": 2, "broadcast_recipients": 3, "delivery_logs": 5}
	if res.Rows != 13 || len(res.Moved) != len(want) {
		t.Fatalf("result %+v", res)
	}
	for k, v := range want {
		if res.Moved[k] != v {
			t.Errorf("moved %s = %d, want %d", k, res.Moved[k], v)
		}
	}
	if len(res.Left) != 1 || res.Left["suppressions"] != 1 {
		t.Errorf("left %v, want the one opt-out Urban Loft already had", res.Left)
	}

	loft, hq := n.req.TargetID, n.req.HQOutletID.String()
	if got := n.count(t, `SELECT count(*) FROM broadcasts WHERE tenant_id = $1 AND metadata->>'outlet_id' = $2`, loft, hq); got != 2 {
		t.Errorf("broadcasts on Urban Loft for the outlet = %d", got)
	}
	if got := n.count(t, `SELECT count(*) FROM delivery_logs WHERE tenant_id = $1 AND metadata->>'outlet_id' = $2`, loft.String(), hq); got != 5 {
		t.Errorf("delivery logs on Urban Loft for the outlet = %d", got)
	}
	if got := n.count(t, `SELECT count(*) FROM provider_settings WHERE tenant_id = $1 AND outlet_id = $2 AND value = 'hello@thenook.test'`, loft.String(), hq); got != 1 {
		t.Error("The Nook's sender is not an outlet setting of Urban Loft")
	}
	if got := n.count(t, `SELECT count(*) FROM provider_settings WHERE tenant_id = $1 AND outlet_id = '' AND value = 'hello@loft.test'`, loft.String()); got != 1 {
		t.Error("Urban Loft's own sender changed")
	}
	if a := n.answers(t, answerCompleted); len(a) != 1 || a[0]["rows"] != float64(13) || a[0]["service"] != StepName || a[0]["merge_id"] != n.req.MergeID.String() {
		t.Fatalf("answers %v", a)
	}

	// A redelivery answers again and moves nothing.
	again, err := n.svc.Handle(ctx, n.req)
	if err != nil || !again.Already || again.Rows != 13 {
		t.Fatalf("redelivery %+v, %v", again, err)
	}
	if got := n.count(t, `SELECT count(*) FROM broadcasts WHERE tenant_id = $1`, loft); got != 2 {
		t.Errorf("broadcasts after redelivery = %d", got)
	}
	if a := n.answers(t, answerCompleted); len(a) != 2 {
		t.Fatalf("answers after redelivery = %d, want 2", len(a))
	}
}

func TestHandleWithoutHistoryKeepsLogs(t *testing.T) {
	n := openNook(t, false)
	res, err := n.svc.Handle(context.Background(), n.req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Rows != 3 || res.Moved["broadcasts"] != 0 || res.Moved["delivery_logs"] != 0 {
		t.Fatalf("without history %+v", res)
	}
	if got := n.count(t, `SELECT count(*) FROM delivery_logs WHERE tenant_id = $1`, n.req.SourceID.String()); got != 5 {
		t.Errorf("delivery logs left on The Nook = %d, want 5", got)
	}
}

func TestHandleIgnoresOtherSteps(t *testing.T) {
	n := openNook(t, true)
	n.req.Steps = []Step{{Service: "subscriptions"}}
	res, err := n.svc.Handle(context.Background(), n.req)
	if err != nil || !res.Skipped {
		t.Fatalf("%+v, %v", res, err)
	}
	if len(n.answers(t, answerCompleted)) != 0 {
		t.Fatal("answered a step that is not ours")
	}
}

func TestHandleNeedsOutletAndFailAnswers(t *testing.T) {
	n := openNook(t, true)
	n.req.HQOutletID = uuid.Nil
	if _, err := n.svc.Handle(context.Background(), n.req); !errors.Is(err, ErrCannotMerge) {
		t.Fatalf("no outlet: %v, want ErrCannotMerge", err)
	}
	if err := n.svc.Fail(context.Background(), n.req, "no outlet"); err != nil {
		t.Fatal(err)
	}
	if a := n.answers(t, answerFailed); len(a) != 1 || a[0]["reason"] != "no outlet" {
		t.Fatalf("failed answers %v", a)
	}
}

func TestHandleSyncsTargetFirst(t *testing.T) {
	n := openNook(t, true)
	var asked uuid.UUID
	n.svc.ensureTenant = func(_ context.Context, id uuid.UUID) error {
		asked = id
		return errors.New("auth down")
	}
	if _, err := n.svc.Handle(context.Background(), n.req); err == nil || errors.Is(err, ErrCannotMerge) {
		t.Fatalf("sync failure: %v, want a retryable error", err)
	}
	if asked != n.req.TargetID {
		t.Fatalf("synced %s, want the target %s", asked, n.req.TargetID)
	}
	if got := n.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1`, n.req.SourceID); got != 1 {
		t.Fatalf("moved users without the target row: %d left on the source", got)
	}
}

func TestParseRequest(t *testing.T) {
	id, s, tgt := uuid.New(), uuid.New(), uuid.New()
	raw, _ := json.Marshal(map[string]any{"payload": map[string]any{
		"merge_id": id, "source_tenant_id": s, "target_tenant_id": tgt, "source_slug": "the-nook",
		"steps": []map[string]any{{"service": StepName, "history": true}},
	}})
	r, err := ParseRequest(raw)
	if st, ok := r.step(); err != nil || r.MergeID != id || !ok || !st.History {
		t.Fatalf("%+v %v", r, err)
	}
	same, _ := json.Marshal(map[string]any{"payload": map[string]any{"merge_id": id, "source_tenant_id": s, "target_tenant_id": s}})
	if _, err := ParseRequest(same); err == nil {
		t.Fatal("a merge into the same tenant parsed")
	}
}

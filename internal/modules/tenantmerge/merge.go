// Package tenantmerge is notifications-api's step of a tenant merge: when auth merges a business
// (S) into another (T) as one more of its outlets, this moves what S holds here to T and answers
// auth. Design: auth-api docs/superpowers/specs/2026-12-19-tenant-merge-design.md; event contract:
// auth-api docs/integrations.md, "Merge events"; plan:
// docs/superpowers/plans/2026-12-24-tenant-merge-notifications.md, Task 4.
//
// What moves, in one transaction:
//   - always: S's provider settings (as settings of the outlet S became, so S keeps its own sender
//     without touching T's), its opt-outs (a guest who said stop stays stopped), its users and
//     their push devices;
//   - with history: its broadcasts and their recipients, its delivery log and its WhatsApp inbox,
//     each broadcast and log row stamped with the outlet in metadata.
//
// A row T already holds under the same key stays T's; S's copy is left on S and counted in the
// answer. S's own settings (service_configs), roles, occasions, announcements and digests stay on
// S: T's settings govern the merged business.
package tenantmerge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	eventslib "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// StepName is this service's step in a merge request.
const StepName = "notifications"

// The answer auth reads: subject notifications.tenant.merge.completed or .failed.
const (
	answerAggregate = "notifications.tenant.merge"
	answerCompleted = "completed"
	answerFailed    = "failed"
)

// markerKey is the service_configs key (tenant T) recording a merge done here, so a redelivered
// request answers again without moving anything twice.
func markerKey(mergeID uuid.UUID) string { return "tenant_merge." + mergeID.String() }

// ErrCannotMerge marks a reason the platform owner must act on. It is answered as failed at once
// instead of being retried.
var ErrCannotMerge = errors.New("cannot merge")

// Step is one service's entry in the request.
type Step struct {
	Service string `json:"service"`
	History bool   `json:"history"`
}

// Request is auth.tenant.merge.requested.
type Request struct {
	MergeID    uuid.UUID `json:"merge_id"`
	SourceID   uuid.UUID `json:"source_tenant_id"`
	SourceSlug string    `json:"source_slug"`
	TargetID   uuid.UUID `json:"target_tenant_id"`
	TargetSlug string    `json:"target_slug"`
	// HQOutletID is the outlet S as a whole became in T.
	HQOutletID uuid.UUID `json:"hq_outlet_id"`
	Steps      []Step    `json:"steps"`
}

// ParseRequest reads the shared-events envelope of a merge request.
func ParseRequest(data []byte) (Request, error) {
	var env struct {
		Payload Request `json:"payload"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return Request{}, err
	}
	r := env.Payload
	switch {
	case r.MergeID == uuid.Nil:
		return r, errors.New("merge request without merge_id")
	case r.SourceID == uuid.Nil || r.TargetID == uuid.Nil:
		return r, errors.New("merge request without both tenants")
	case r.SourceID == r.TargetID:
		return r, errors.New("merge request into the same tenant")
	}
	return r, nil
}

// step is this service's entry, false when the request does not ask for it.
func (r Request) step() (Step, bool) {
	for _, st := range r.Steps {
		if st.Service == StepName {
			return st, true
		}
	}
	return Step{}, false
}

// Result is what one request did.
type Result struct {
	Rows    int            `json:"rows"`
	Moved   map[string]int `json:"moved"`
	Left    map[string]int `json:"left,omitempty"` // S rows T already had under the same key
	Already bool           `json:"-"`              // done before; answered again, nothing moved
	Skipped bool           `json:"-"`              // not our step
}

// Service runs this service's merge step.
type Service struct {
	db     *sql.DB
	outbox eventslib.OutboxRepository
	// ensureTenant makes sure T has its local tenants row (users point at it). nil skips the check.
	ensureTenant func(context.Context, uuid.UUID) error
	log          *zap.Logger
}

// New builds the step. ensureTenant is the tenant syncer's lookup by id; a T this service has
// never seen is fetched from auth before its users move in.
func New(db *sql.DB, outbox eventslib.OutboxRepository, ensureTenant func(context.Context, uuid.UUID) error, log *zap.Logger) *Service {
	return &Service{db: db, outbox: outbox, ensureTenant: ensureTenant, log: log.Named("tenant-merge")}
}

// Handle runs the step and writes the completed answer in the same transaction.
func (s *Service) Handle(ctx context.Context, req Request) (Result, error) {
	st, ok := req.step()
	if !ok {
		return Result{Skipped: true}, nil
	}
	if req.HQOutletID == uuid.Nil {
		return Result{}, fmt.Errorf("%w: the request names no outlet for %s", ErrCannotMerge, req.SourceSlug)
	}
	if s.ensureTenant != nil {
		if err := s.ensureTenant(ctx, req.TargetID); err != nil {
			return Result{}, fmt.Errorf("sync %s before the merge: %w", req.TargetSlug, err)
		}
	}
	var res Result
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		if res, err = s.handleTx(ctx, tx, req, st.History); err != nil {
			return err
		}
		return s.answer(ctx, tx, req, answerCompleted, map[string]any{"rows": res.Rows, "moved": res.Moved, "left": res.Left})
	})
	return res, err
}

// Fail answers auth that this step failed, with the reason.
func (s *Service) Fail(ctx context.Context, req Request, reason string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		return s.answer(ctx, tx, req, answerFailed, map[string]any{"reason": reason})
	})
}

func (s *Service) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Service) answer(ctx context.Context, tx *sql.Tx, req Request, outcome string, extra map[string]any) error {
	payload := map[string]any{"merge_id": req.MergeID.String(), "service": StepName}
	for k, v := range extra {
		payload[k] = v
	}
	ev := eventslib.NewEvent(outcome, answerAggregate, req.MergeID, req.TargetID, payload)
	return eventslib.CreateOutboxRecordInTx(ctx, tx, s.outbox, ev)
}

func (s *Service) handleTx(ctx context.Context, tx *sql.Tx, req Request, history bool) (Result, error) {
	// One merge at a time per target, and a done merge answers from its marker.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "tenant_merge:"+req.TargetID.String()); err != nil {
		return Result{}, err
	}
	var recorded string
	err := tx.QueryRowContext(ctx, `SELECT config_value FROM service_configs WHERE tenant_id = $1 AND config_key = $2`,
		req.TargetID, markerKey(req.MergeID)).Scan(&recorded)
	switch {
	case err == nil:
		var res Result
		if jerr := json.Unmarshal([]byte(recorded), &res); jerr != nil {
			return Result{}, jerr
		}
		res.Already = true
		return res, nil
	case !errors.Is(err, sql.ErrNoRows):
		return Result{}, err
	}

	res := Result{Moved: map[string]int{}, Left: map[string]int{}}
	for _, m := range moves(history) {
		moved, left, err := m.run(ctx, tx, req)
		if err != nil {
			return Result{}, err
		}
		if moved > 0 {
			res.Moved[m.table] = moved
			res.Rows += moved
		}
		if left > 0 {
			res.Left[m.table] = left
		}
	}
	if len(res.Left) == 0 {
		res.Left = nil
	}
	rec, err := json.Marshal(res)
	if err != nil {
		return Result{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO service_configs (id, tenant_id, config_key, config_value, config_type, description, is_secret, created_at, updated_at)
		VALUES ($1, $2, $3, $4, 'json', $5, false, now(), now())`,
		uuid.New(), req.TargetID, markerKey(req.MergeID), string(rec), "Tenant merge "+req.SourceSlug+" into "+req.TargetSlug); err != nil {
		return Result{}, err
	}
	return res, nil
}

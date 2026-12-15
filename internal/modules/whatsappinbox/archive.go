package whatsappinbox

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"time"

	sharedcache "github.com/Bengo-Hub/cache"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/whatsappconversation"
	"github.com/bengobox/notifications-api/internal/ent/whatsappmessage"
	"github.com/bengobox/notifications-api/internal/providers/gdrive"
)

// The monthly inbox backup: every month that has left the retention window is zipped (CSV and JSON
// per conversation) and stored in the Google Drive the business connected. Deleting the stored
// messages from our database is a separate switch. Conversations and newer messages always stay.
// See docs/whatsapp-inbox-device-storage.md.

// ArchiveStore keeps a tenant's archive files outside our servers.
type ArchiveStore interface {
	// Connected reports whether the tenant has a store, and the newest month already in it.
	Connected(ctx context.Context, tenantID uuid.UUID) (ok bool, lastMonth string, err error)
	// Save stores one new file. A nil error means the store confirmed it holds the whole file; only
	// then may the messages in it be deleted.
	Save(ctx context.Context, tenantID uuid.UUID, filename string, zip []byte) error
	// Record notes a finished month, or why the backup failed, for the inbox to show.
	Record(ctx context.Context, tenantID uuid.UUID, month string, failure error) error
}

// Archiver runs the monthly backup. Zero values take the defaults below.
type Archiver struct {
	Client   *ent.Client
	Store    ArchiveStore
	Redis    redis.UniversalClient // nil: single instance, no fleet lock
	Log      *zap.Logger
	Location *time.Location // month boundaries; default Africa/Nairobi

	MaxFileBytes int           // per zip; default 20 MiB
	MaxParts     int           // zips per tenant per month; default 20
	MaxMonths    int           // months per tenant per run; default 36
	DeleteBatch  int           // rows per DELETE; default 500
	SaveAttempts int           // per file; default 3
	BackoffBase  time.Duration // default 5s
	BackoffMax   time.Duration // default 1m

	// Sleep waits between attempts; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

const archiveLockPrefix = "notifications:whatsapp:inbox-archive"

// ArchiveResult is the outcome for one tenant.
type ArchiveResult struct {
	TenantID uuid.UUID
	Months   []string // stored in this run, oldest first
	Messages int
	Files    int
	Deleted  int
	Skipped  string // why nothing was done
	Err      error
}

func (a *Archiver) defaults() {
	if a.Log == nil {
		a.Log = zap.NewNop()
	}
	if a.Location == nil {
		loc, err := time.LoadLocation("Africa/Nairobi")
		if err != nil {
			loc = time.FixedZone("EAT", 3*60*60)
		}
		a.Location = loc
	}
	if a.MaxFileBytes <= 0 {
		a.MaxFileBytes = 20 << 20
	}
	if a.MaxParts <= 0 {
		a.MaxParts = 20
	}
	if a.MaxMonths <= 0 {
		a.MaxMonths = 36
	}
	if a.DeleteBatch <= 0 {
		a.DeleteBatch = 500
	}
	if a.SaveAttempts <= 0 {
		a.SaveAttempts = 3
	}
	if a.BackoffBase <= 0 {
		a.BackoffBase = 5 * time.Second
	}
	if a.BackoffMax <= 0 {
		a.BackoffMax = time.Minute
	}
	if a.Sleep == nil {
		a.Sleep = sleepCtx
	}
}

// monthOf is the calendar month that holds t, moved by offset months.
func monthOf(t time.Time, loc *time.Location, offset int) archivePeriod {
	local := t.In(loc)
	from := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, loc).AddDate(0, offset, 0)
	return archivePeriod{From: from, To: from.AddDate(0, 1, 0)}
}

// RunMonthly backs up every tenant that has inbox messages from before the current month.
func (a *Archiver) RunMonthly(ctx context.Context, now time.Time) []ArchiveResult {
	a.defaults()
	var rows []struct {
		TenantID uuid.UUID `json:"tenant_id"`
	}
	if err := a.Client.WhatsAppMessage.Query().
		Where(whatsappmessage.CreatedAtLT(monthOf(now, a.Location, 0).From)).
		GroupBy(whatsappmessage.FieldTenantID).
		Scan(ctx, &rows); err != nil {
		a.Log.Error("inbox backup: tenant list failed", zap.Error(err))
		return []ArchiveResult{{Err: err}}
	}
	out := make([]ArchiveResult, 0, len(rows))
	for _, r := range rows {
		if ctx.Err() != nil {
			break
		}
		res := a.ArchiveTenant(ctx, r.TenantID, now)
		a.logResult(res)
		out = append(out, res)
	}
	return out
}

// ArchiveTenant stores the tenant's months that left the retention window, oldest first, and stops
// at the first failure. With deletion on, a month's messages are deleted once all its files are
// confirmed, and only the messages that were in those files.
func (a *Archiver) ArchiveTenant(ctx context.Context, tenantID uuid.UUID, now time.Time) ArchiveResult {
	a.defaults()
	res := ArchiveResult{TenantID: tenantID}
	settings, err := LoadArchiveSettings(ctx, a.Client, tenantID)
	if err != nil {
		res.Err = fmt.Errorf("read backup settings: %w", err)
		return res
	}
	ok, lastMonth, err := a.Store.Connected(ctx, tenantID)
	if err != nil {
		res.Err = err
		return res
	}
	if !ok {
		res.Skipped = "no drive connected"
		return res
	}
	newest := monthOf(now, a.Location, -settings.RetentionMonths)
	for range a.MaxMonths {
		period, found, err := a.nextMonth(ctx, tenantID, newest, lastMonth, settings.DeleteAfterBackup, res.Months)
		if err != nil {
			res.Err = err
			return res
		}
		if !found {
			break
		}
		err = a.archiveMonth(ctx, tenantID, period, settings.DeleteAfterBackup, &res)
		if rerr := a.Store.Record(ctx, tenantID, period.Slug(), err); rerr != nil {
			a.Log.Warn("inbox backup: status not saved", zap.String("tenant_id", tenantID.String()), zap.Error(rerr))
			err = errors.Join(err, rerr)
		}
		if err != nil {
			res.Err = fmt.Errorf("%s: %w", period.Slug(), err)
			return res
		}
		res.Months = append(res.Months, period.Slug())
	}
	if len(res.Months) == 0 {
		res.Skipped = "nothing to store"
	}
	return res
}

// nextMonth is the oldest month up to newest that still has work: messages to delete, or, with
// deletion off, messages of a month after the last one stored.
func (a *Archiver) nextMonth(ctx context.Context, tenantID uuid.UUID, newest archivePeriod, lastMonth string, deleting bool, done []string) (archivePeriod, bool, error) {
	from := time.Time{}
	if len(done) > 0 {
		lastMonth = done[len(done)-1]
	}
	if (!deleting || len(done) > 0) && lastMonth != "" {
		last, err := time.ParseInLocation("2006-01", lastMonth, a.Location)
		if err != nil {
			return archivePeriod{}, false, fmt.Errorf("read last backup month: %w", err)
		}
		from = last.AddDate(0, 1, 0)
	}
	m, err := a.Client.WhatsAppMessage.Query().
		Where(whatsappmessage.TenantID(tenantID), whatsappmessage.CreatedAtGTE(from), whatsappmessage.CreatedAtLT(newest.To)).
		Order(ent.Asc(whatsappmessage.FieldCreatedAt)).
		First(ctx)
	if ent.IsNotFound(err) {
		return archivePeriod{}, false, nil
	}
	if err != nil {
		return archivePeriod{}, false, fmt.Errorf("find next month: %w", err)
	}
	return monthOf(m.CreatedAt, a.Location, 0), true, nil
}

func (a *Archiver) archiveMonth(ctx context.Context, tenantID uuid.UUID, period archivePeriod, deleting bool, res *ArchiveResult) error {
	convs, total, err := a.loadMonth(ctx, tenantID, period)
	if err != nil {
		return err
	}
	parts, err := buildArchiveParts(convs, period, a.MaxFileBytes, a.MaxParts)
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	for i, p := range parts {
		if err := a.saveWithRetry(ctx, tenantID, p); err != nil {
			return fmt.Errorf("store file %d of %d: %w (nothing deleted)", i+1, len(parts), err)
		}
		ids = append(ids, p.MessageIDs...)
	}
	res.Messages += total
	res.Files += len(parts)
	if !deleting {
		return nil
	}
	n, err := a.deleteArchived(ctx, tenantID, period, ids)
	res.Deleted += n
	return err
}

// loadMonth reads the tenant's messages of the period grouped by conversation, oldest first.
func (a *Archiver) loadMonth(ctx context.Context, tenantID uuid.UUID, period archivePeriod) ([]archiveConversation, int, error) {
	msgs, err := a.Client.WhatsAppMessage.Query().
		Where(
			whatsappmessage.TenantID(tenantID),
			whatsappmessage.CreatedAtGTE(period.From),
			whatsappmessage.CreatedAtLT(period.To),
		).
		Order(ent.Asc(whatsappmessage.FieldCreatedAt), ent.Asc(whatsappmessage.FieldID)).
		All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("load messages: %w", err)
	}
	if len(msgs) == 0 {
		return nil, 0, nil
	}
	byConv := map[uuid.UUID][]*ent.WhatsAppMessage{}
	for _, m := range msgs {
		byConv[m.ConversationID] = append(byConv[m.ConversationID], m)
	}
	ids := make([]uuid.UUID, 0, len(byConv))
	for id := range byConv {
		ids = append(ids, id)
	}
	convs, err := a.Client.WhatsAppConversation.Query().
		Where(whatsappconversation.TenantID(tenantID), whatsappconversation.IDIn(ids...)).
		All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("load conversations: %w", err)
	}
	sort.Slice(convs, func(i, j int) bool { return convs[i].CustomerWaID < convs[j].CustomerWaID })
	out := make([]archiveConversation, 0, len(convs))
	total := 0
	for _, c := range convs {
		out = append(out, archiveConversation{Conv: c, Messages: byConv[c.ID]})
		total += len(byConv[c.ID])
	}
	return out, total, nil
}

// saveWithRetry tries the file a bounded number of times with exponential backoff and jitter. A
// removed access is final: only the business can connect again.
func (a *Archiver) saveWithRetry(ctx context.Context, tenantID uuid.UUID, p archivePart) error {
	var last error
	for attempt := 0; attempt < a.SaveAttempts; attempt++ {
		if attempt > 0 {
			if err := a.Sleep(ctx, backoff(a.BackoffBase, a.BackoffMax, attempt)); err != nil {
				return err
			}
		}
		sctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		last = a.Store.Save(sctx, tenantID, p.Filename, p.Zip)
		cancel()
		if last == nil || errors.Is(last, gdrive.ErrAccessRevoked) || errors.Is(last, ErrNoBackup) {
			return last
		}
		a.Log.Warn("inbox backup: upload attempt failed", zap.String("tenant_id", tenantID.String()),
			zap.Int("attempt", attempt+1), zap.Error(last))
	}
	return last
}

// backoff is base*2^(attempt-1) capped at max, with up to half of it as random jitter.
func backoff(base, max time.Duration, attempt int) time.Duration {
	d := base << (attempt - 1)
	if d <= 0 || d > max {
		d = max
	}
	half := d / 2
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

// deleteArchived hard-deletes exactly the stored messages, in batches. The tenant and the period
// are repeated in the filter so a wrong id can never touch another tenant or a newer message.
func (a *Archiver) deleteArchived(ctx context.Context, tenantID uuid.UUID, period archivePeriod, ids []uuid.UUID) (int, error) {
	deleted := 0
	for start := 0; start < len(ids); start += a.DeleteBatch {
		end := min(start+a.DeleteBatch, len(ids))
		n, err := a.Client.WhatsAppMessage.Delete().
			Where(
				whatsappmessage.IDIn(ids[start:end]...),
				whatsappmessage.TenantID(tenantID),
				whatsappmessage.CreatedAtGTE(period.From),
				whatsappmessage.CreatedAtLT(period.To),
			).
			Exec(ctx)
		deleted += n
		if err != nil {
			return deleted, fmt.Errorf("delete stored messages (batch at %d): %w", start, err)
		}
	}
	return deleted, nil
}

func (a *Archiver) logResult(r ArchiveResult) {
	fields := []zap.Field{zap.String("tenant_id", r.TenantID.String()), zap.Strings("months", r.Months),
		zap.Int("messages", r.Messages), zap.Int("files", r.Files), zap.Int("deleted", r.Deleted)}
	switch {
	case r.Err != nil:
		a.Log.Error("inbox backup failed", append(fields, zap.Error(r.Err))...)
	case r.Skipped != "":
		a.Log.Debug("inbox backup skipped", append(fields, zap.String("reason", r.Skipped))...)
	default:
		a.Log.Info("inbox backup stored", fields...)
	}
}

// Start checks hourly and runs once a day, fleet-wide. A finished month has no work left, so most
// days do nothing; they pick up failures and businesses that have just connected a Drive.
func (a *Archiver) Start(ctx context.Context) {
	a.defaults()
	lastDay := ""
	tick := func() {
		now := time.Now()
		run := func(ctx context.Context) error {
			a.RunMonthly(ctx, now)
			return nil
		}
		if a.Redis == nil {
			day := now.In(a.Location).Format("2006-01-02")
			if day == lastDay {
				return
			}
			lastDay = day
			_ = run(ctx)
			return
		}
		if _, err := sharedcache.RunOnce(ctx, a.Redis, a.Log, sharedcache.PeriodKey(archiveLockPrefix+":daily", 24*time.Hour), 24*time.Hour, run); err != nil {
			a.Log.Debug("inbox backup tick not run here", zap.Error(err))
		}
	}
	go func() {
		tick()
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				tick()
			}
		}
	}()
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

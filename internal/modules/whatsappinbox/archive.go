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
	"github.com/bengobox/notifications-api/internal/providers/email"
)

// The monthly inbox archive: on the 1st of each month every tenant's inbox messages of the month
// that just left the retention window are zipped (CSV and JSON per conversation), emailed to the
// tenant's admins and, only once every email was accepted, deleted from our database.
// Conversations and newer messages stay. See docs/whatsapp-inbox-archive.md.

// ArchiveMailer sends one archive email with its zip. A nil error means the mail provider
// accepted it; only then may the archived messages be deleted.
type ArchiveMailer interface {
	SendArchive(ctx context.Context, tenantID uuid.UUID, to []string, subject, html, text string, attachment email.Attachment) error
}

// ArchiveRecipients are the people a tenant's archive goes to.
type ArchiveRecipients struct {
	Emails       []string
	BusinessName string
}

// ArchiveDirectory finds a tenant's owner and admin emails.
type ArchiveDirectory interface {
	ArchiveRecipients(ctx context.Context, tenantID uuid.UUID) (ArchiveRecipients, error)
}

// ErrNoArchiveRecipients is returned when a tenant has no admin email: nothing is deleted.
var ErrNoArchiveRecipients = errors.New("no admin email to send the inbox archive to")

// Archiver runs the monthly archive. Zero values take the defaults below.
type Archiver struct {
	Client    *ent.Client
	Mailer    ArchiveMailer
	Directory ArchiveDirectory
	Redis     redis.UniversalClient // nil: single instance, no fleet lock
	Log       *zap.Logger
	Location  *time.Location // month boundaries; default Africa/Nairobi

	MaxAttachmentBytes int           // per email; default 5 MiB
	MaxParts           int           // emails per tenant per month; default 10
	DeleteBatch        int           // rows per DELETE; default 500
	SendAttempts       int           // per email; default 3
	BackoffBase        time.Duration // default 5s
	BackoffMax         time.Duration // default 1m
	CatchUpDays        int           // days after the 1st a missed run still happens; default 7

	// Sleep waits between send attempts; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

const (
	defaultArchiveMaxBytes = 5 << 20
	defaultArchiveMaxParts = 10
	archiveLockPrefix      = "notifications:whatsapp:inbox-archive"
)

// ArchiveResult is the outcome for one tenant.
type ArchiveResult struct {
	TenantID uuid.UUID
	Month    string
	Messages int
	Parts    int
	Deleted  int
	Skipped  string // why nothing was done (disabled, nothing to archive, already done)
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
	if a.MaxAttachmentBytes <= 0 {
		a.MaxAttachmentBytes = defaultArchiveMaxBytes
	}
	if a.MaxParts <= 0 {
		a.MaxParts = defaultArchiveMaxParts
	}
	if a.DeleteBatch <= 0 {
		a.DeleteBatch = 500
	}
	if a.SendAttempts <= 0 {
		a.SendAttempts = 3
	}
	if a.BackoffBase <= 0 {
		a.BackoffBase = 5 * time.Second
	}
	if a.BackoffMax <= 0 {
		a.BackoffMax = time.Minute
	}
	if a.CatchUpDays <= 0 {
		a.CatchUpDays = 7
	}
	if a.Sleep == nil {
		a.Sleep = sleepCtx
	}
}

// archiveWindow is the calendar month archived at now for a retention of n months.
func archiveWindow(now time.Time, loc *time.Location, retention int) archivePeriod {
	local := now.In(loc)
	thisMonth := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, loc)
	from := thisMonth.AddDate(0, -retention, 0)
	return archivePeriod{From: from, To: from.AddDate(0, 1, 0)}
}

// RunMonthly archives every tenant that has inbox messages before the current month.
func (a *Archiver) RunMonthly(ctx context.Context, now time.Time) []ArchiveResult {
	a.defaults()
	// Retention is at least one month, so only tenants with messages before this month qualify.
	cutoff := archiveWindow(now, a.Location, 0).From
	var rows []struct {
		TenantID uuid.UUID `json:"tenant_id"`
	}
	if err := a.Client.WhatsAppMessage.Query().
		Where(whatsappmessage.CreatedAtLT(cutoff)).
		GroupBy(whatsappmessage.FieldTenantID).
		Scan(ctx, &rows); err != nil {
		a.Log.Error("inbox archive: tenant list failed", zap.Error(err))
		return []ArchiveResult{{Err: err}}
	}
	out := make([]ArchiveResult, 0, len(rows))
	for _, r := range rows {
		if ctx.Err() != nil {
			break
		}
		res := a.archiveTenantOnce(ctx, r.TenantID, now)
		a.logResult(res)
		out = append(out, res)
	}
	return out
}

// archiveTenantOnce runs ArchiveTenant under a fleet-wide lock held for the month after success,
// so replicas and later ticks never repeat a finished month. A failure frees the lock for the
// next daily tick.
func (a *Archiver) archiveTenantOnce(ctx context.Context, tenantID uuid.UUID, now time.Time) ArchiveResult {
	if a.Redis == nil {
		return a.ArchiveTenant(ctx, tenantID, now)
	}
	// A switched-off tenant must not take the monthly lock, or switching the archive on later in
	// the month would be ignored until the next one.
	settings, err := LoadArchiveSettings(ctx, a.Client, tenantID)
	if err != nil {
		return ArchiveResult{TenantID: tenantID, Err: fmt.Errorf("read archive settings: %w", err)}
	}
	if !settings.Enabled {
		return ArchiveResult{TenantID: tenantID, Skipped: "archive switched off"}
	}
	var res ArchiveResult
	key := fmt.Sprintf("%s:%s:%s", archiveLockPrefix, tenantID, now.In(a.Location).Format("2006-01"))
	ran, err := sharedcache.RunOnce(ctx, a.Redis, a.Log, key, 32*24*time.Hour, func(ctx context.Context) error {
		res = a.ArchiveTenant(ctx, tenantID, now)
		return res.Err
	})
	if !ran {
		return ArchiveResult{TenantID: tenantID, Skipped: "already archived this month or running elsewhere", Err: err}
	}
	return res
}

// ArchiveTenant archives one tenant's month. Nothing is deleted unless every email was accepted,
// and only the messages that were in the emailed zips are deleted.
func (a *Archiver) ArchiveTenant(ctx context.Context, tenantID uuid.UUID, now time.Time) ArchiveResult {
	a.defaults()
	res := ArchiveResult{TenantID: tenantID}
	settings, err := LoadArchiveSettings(ctx, a.Client, tenantID)
	if err != nil {
		res.Err = fmt.Errorf("read archive settings: %w", err)
		return res
	}
	if !settings.Enabled {
		res.Skipped = "archive switched off"
		return res
	}
	period := archiveWindow(now, a.Location, settings.RetentionMonths)
	res.Month = period.Slug()

	convs, total, err := a.loadMonth(ctx, tenantID, period)
	if err != nil {
		res.Err = err
		return res
	}
	res.Messages = total
	if total == 0 {
		res.Skipped = "nothing to archive"
		return res
	}

	recipients, err := a.Directory.ArchiveRecipients(ctx, tenantID)
	if err == nil && len(recipients.Emails) == 0 {
		err = ErrNoArchiveRecipients
	}
	if err != nil {
		res.Err = fmt.Errorf("archive recipients: %w", err)
		return res
	}

	parts, err := buildArchiveParts(convs, period, a.MaxAttachmentBytes, a.MaxParts)
	if err != nil {
		res.Err = err
		return res
	}
	res.Parts = len(parts)

	for i, p := range parts {
		subject, html, text := archiveEmail(recipients.BusinessName, period, i+1, len(parts), p.Conversations, len(p.MessageIDs))
		att := email.Attachment{Filename: p.Filename, ContentType: "application/zip", Content: p.Zip}
		if err := a.sendWithRetry(ctx, tenantID, recipients.Emails, subject, html, text, att); err != nil {
			res.Err = fmt.Errorf("email part %d of %d: %w (nothing deleted)", i+1, len(parts), err)
			return res
		}
	}

	var ids []uuid.UUID
	for _, p := range parts {
		ids = append(ids, p.MessageIDs...)
	}
	res.Deleted, res.Err = a.deleteArchived(ctx, tenantID, period, ids)
	return res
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

// sendWithRetry tries the email a bounded number of times with exponential backoff and jitter.
func (a *Archiver) sendWithRetry(ctx context.Context, tenantID uuid.UUID, to []string, subject, html, text string, att email.Attachment) error {
	var last error
	for attempt := 0; attempt < a.SendAttempts; attempt++ {
		if attempt > 0 {
			if err := a.Sleep(ctx, backoff(a.BackoffBase, a.BackoffMax, attempt)); err != nil {
				return err
			}
		}
		sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		last = a.Mailer.SendArchive(sctx, tenantID, to, subject, html, text, att)
		cancel()
		if last == nil {
			return nil
		}
		a.Log.Warn("inbox archive: email attempt failed", zap.String("tenant_id", tenantID.String()),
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

// deleteArchived hard-deletes exactly the emailed messages, in batches. The tenant and the period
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
			return deleted, fmt.Errorf("delete archived messages (batch at %d): %w", start, err)
		}
	}
	return deleted, nil
}

func (a *Archiver) logResult(r ArchiveResult) {
	fields := []zap.Field{zap.String("tenant_id", r.TenantID.String()), zap.String("month", r.Month),
		zap.Int("messages", r.Messages), zap.Int("parts", r.Parts), zap.Int("deleted", r.Deleted)}
	switch {
	case r.Err != nil:
		a.Log.Error("inbox archive failed; messages kept", append(fields, zap.Error(r.Err))...)
	case r.Skipped != "":
		a.Log.Debug("inbox archive skipped", append(fields, zap.String("reason", r.Skipped))...)
	default:
		a.Log.Info("inbox archive emailed and deleted", fields...)
	}
}

// Start checks hourly and runs once a day, fleet-wide, from the 1st to the CatchUpDays-th of the
// month (a worker that was down on the 1st catches up). Finished tenants are held by their
// monthly lock, so the later days only retry the ones that failed.
func (a *Archiver) Start(ctx context.Context) {
	a.defaults()
	lastDay := ""
	tick := func() {
		now := time.Now()
		local := now.In(a.Location)
		if local.Day() > a.CatchUpDays {
			return
		}
		run := func(ctx context.Context) error {
			a.RunMonthly(ctx, now)
			return nil
		}
		if a.Redis == nil {
			day := local.Format("2006-01-02")
			if day == lastDay {
				return
			}
			lastDay = day
			_ = run(ctx)
			return
		}
		if _, err := sharedcache.RunOnce(ctx, a.Redis, a.Log, sharedcache.PeriodKey(archiveLockPrefix+":daily", 24*time.Hour), 24*time.Hour, run); err != nil {
			a.Log.Debug("inbox archive tick not run here", zap.Error(err))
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

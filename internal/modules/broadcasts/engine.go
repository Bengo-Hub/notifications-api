package broadcasts

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	sharedcache "github.com/Bengo-Hub/cache"
	"github.com/Bengo-Hub/httpware/contact"
	"github.com/Bengo-Hub/httpware/pii"
	ratelimit "github.com/Bengo-Hub/shared-ratelimit"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/ent"
	entannouncement "github.com/bengobox/notifications-api/internal/ent/announcement"
	entbroadcast "github.com/bengobox/notifications-api/internal/ent/broadcast"
	entrecipient "github.com/bengobox/notifications-api/internal/ent/broadcastrecipient"
	"github.com/bengobox/notifications-api/internal/messaging"
	"github.com/bengobox/notifications-api/internal/modules/occasions"
	"github.com/bengobox/notifications-api/internal/modules/suppression"
	"github.com/bengobox/notifications-api/internal/modules/tenant"
)

// Message metadata keys the worker reads to report a broadcast send's outcome.
const (
	MetaRecipientID = "broadcast_recipient_id"
	MetaBroadcastID = "broadcast_id"
	// MetaAddressVerified tells the worker the audience source (auth-api) already vouched for this
	// email, so its own users table, a projection that can lag behind auth, must not gate it.
	MetaAddressVerified = "address_verified"
	MetaUnsubscribe     = "list_unsubscribe_url"
	// TemplateID is the template every broadcast message renders through.
	TemplateID = "broadcast/message"
)

// Pacing defaults, per sending account. Email stays under the worker's own SMTP guard; SMS and
// WhatsApp stay well under Africa's Talking and Meta Cloud API throughput.
var defaultPace = map[string]ratelimit.Options{
	"email":    {Name: "broadcast-email", Limit: 120, Window: time.Minute, Burst: 20},
	"sms":      {Name: "broadcast-sms", Limit: 10, Window: time.Second, Burst: 10},
	"whatsapp": {Name: "broadcast-whatsapp", Limit: 20, Window: time.Second, Burst: 20},
	"push":     {Name: "broadcast-push", Limit: 50, Window: time.Second, Burst: 50},
}

const (
	pageSize          = 200 // audience page per resolver call
	pagesPerTick      = 10  // materialiser pages per broadcast per tick
	claimBatch        = 50  // most rows claimed per channel per tick
	maxAttempts       = 3   // transient provider failures are retried this many times
	staleDispatching  = 30 * time.Minute
	defaultWindowFrom = 8  // marketing sends start at 08:00 local
	defaultWindowTo   = 20 // and stop at 20:00 local
)

// Engine runs the background work for broadcasts: the occasion planner, the materialiser (turns
// an audience into recipient rows) and the dispatcher (paces recipients into the worker queue).
// It runs in the worker binary on every pod; the jobs are safe to run concurrently.
type Engine struct {
	Client     *ent.Client
	Pool       *pgxpool.Pool
	NATS       *nats.Conn
	Events     config.EventsConfig
	Redis      redis.UniversalClient
	Limiter    *ratelimit.Limiter
	Suppress   *suppression.Service
	Occasions  *occasions.Service
	Resolvers  map[string]Resolver
	PlatformID string // the platform tenant's UUID (platform sends go out on its providers)
	PublicURL  string // this API's public base, for unsubscribe links
	Signer     *tenant.Signer
	Log        *zap.Logger
}

func (e *Engine) drafter() *Drafter {
	return &Drafter{Client: e.Client, Occasions: e.Occasions, PlatformID: e.PlatformID, Log: e.Log, Resolvers: e.Resolvers, Signer: e.Signer}
}

// upgradeTemplates points broadcasts that have not started sending at the replacement of a
// superseded WhatsApp template (see occasions.ReplacementTemplate). Exact names only; safe to
// run on every start and on every pod.
func (e *Engine) upgradeTemplates(ctx context.Context) {
	open, err := e.Client.Broadcast.Query().
		Where(entbroadcast.StatusIn(entbroadcast.StatusDraft, entbroadcast.StatusPendingApproval,
			entbroadcast.StatusRejected, entbroadcast.StatusScheduled, entbroadcast.StatusPaused)).
		All(ctx)
	if err != nil {
		e.Log.Warn("template upgrade: query failed", zap.Error(err))
		return
	}
	for _, b := range open {
		if generated, _ := b.Metadata["generated"].(bool); generated {
			if err := e.refreshGreeting(ctx, b); err != nil {
				e.Log.Warn("greeting not refreshed", zap.String("broadcast", b.ID.String()), zap.Error(err))
			}
			continue // refreshGreeting picks the current template too
		}
		c := ContentOf(b)
		if c.WhatsApp == nil {
			continue
		}
		next, ok := occasions.ReplacementTemplate(c.WhatsApp.Template)
		if !ok {
			continue
		}
		c.WhatsApp.Template = next
		if err := e.Client.Broadcast.UpdateOneID(b.ID).SetContent(contentMap(c)).Exec(ctx); err != nil {
			e.Log.Warn("template upgrade failed", zap.String("broadcast", b.ID.String()), zap.Error(err))
			continue
		}
		e.Log.Info("broadcast moved to the replacement WhatsApp template", zap.String("broadcast", b.ID.String()), zap.String("template", next))
	}
}

// Start runs the loops until ctx ends.
func (e *Engine) Start(ctx context.Context) {
	e.Log = e.Log.Named("broadcasts")
	e.upgradeTemplates(ctx)
	go e.loop(ctx, "planner", time.Hour, func(ctx context.Context) {
		_, _ = sharedcache.RunOnce(ctx, e.Redis, e.Log, sharedcache.PeriodKey("notifications:broadcasts:planner", time.Hour), 10*time.Minute, e.drafter().Plan)
	})
	go e.loop(ctx, "materialiser", 20*time.Second, func(ctx context.Context) { e.materialiseDue(ctx) })
	go e.loop(ctx, "dispatcher", 2*time.Second, func(ctx context.Context) { e.dispatchTick(ctx) })
	go e.loop(ctx, "reaper", 5*time.Minute, func(ctx context.Context) { e.reapStale(ctx) })
}

// refreshGreeting brings a planned greeting up to date before it is sent, a business's or the
// platform's own: the wording and WhatsApp template for its business type, and the name it signs
// as. Words or a name someone typed are theirs to keep.
func (e *Engine) refreshGreeting(ctx context.Context, b *ent.Broadcast) error {
	key, _ := b.Metadata["occasion_key"].(string)
	if key == "" || b.OccasionYear == nil {
		return nil
	}
	loc, now := mustLoc("Africa/Nairobi"), time.Now()
	own, err := e.Occasions.Get(ctx, b.TenantID, key, now, loc)
	if errors.Is(err, occasions.ErrNotFound) {
		return nil // an occasion since removed; its broadcast stays as planned
	}
	if err != nil {
		return err
	}
	var stock []occasions.Variant
	if general, err := e.Occasions.Get(ctx, nil, key, now, loc); err == nil {
		stock = general.Settings.Variants
	} else if !errors.Is(err, occasions.ErrNotFound) {
		return err
	}
	c, meta := ContentOf(b), cloneMap(b.Metadata)
	want, idx := occasions.PickVariant(own.Settings.Variants, *b.OccasionYear)
	if c.Email != nil && want.Body != "" && occasions.IsStockWording(stock, key, c.Email.Body) {
		c.Email = &EmailContent{Subject: want.Subject, Body: want.Body}
		if c.SMS != nil && want.SMS != "" {
			c.SMS = &SMSContent{Body: want.SMS}
		}
		meta["variant_index"] = idx
	}
	// The platform signs with its current name (a rename in auth-api reaches it); a business with
	// the name it signs as, unless someone typed another.
	useCase, stale := occasions.PlatformProfile, true
	if b.TenantID != nil {
		t, err := e.Client.Tenant.Get(ctx, *b.TenantID)
		if err != nil {
			return err
		}
		useCase, stale = "", meta["sender_name"] == t.Name
		if t.UseCase != nil {
			useCase = *t.UseCase
		}
	}
	if stale {
		meta["sender_name"] = e.drafter().SenderName(ctx, b.TenantID)
	}
	if c.WhatsApp != nil {
		w := *c.WhatsApp
		if next, ok := occasions.ReplacementTemplate(w.Template); ok {
			w.Template = next
		}
		w.Template = occasions.TemplateFor(useCase, w.Template)
		c.WhatsApp = &w
	}
	content := contentMap(c)
	if reflect.DeepEqual(content, contentMap(ContentOf(b))) && meta["sender_name"] == b.Metadata["sender_name"] {
		return nil
	}
	return e.Client.Broadcast.UpdateOneID(b.ID).SetContent(content).SetMetadata(meta).Exec(ctx)
}

func (e *Engine) loop(ctx context.Context, name string, every time.Duration, fn func(context.Context)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		func() {
			defer func() {
				if r := recover(); r != nil {
					e.Log.Error("broadcast job panicked", zap.String("job", name), zap.Any("panic", r))
				}
			}()
			fn(ctx)
		}()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ----------------------------------------------------------------------------------------------
// Materialiser: audience pages become recipient rows.

func (e *Engine) materialiseDue(ctx context.Context) {
	now := time.Now()
	due, err := e.Client.Broadcast.Query().
		Where(entbroadcast.StatusIn(entbroadcast.StatusScheduled, entbroadcast.StatusSending), entbroadcast.SendAtLTE(now)).
		Order(ent.Asc(entbroadcast.FieldSendAt)).Limit(200).All(ctx)
	if err != nil {
		e.Log.Warn("materialiser: due query failed", zap.Error(err))
		return
	}
	for _, b := range due {
		if done, _ := b.Metadata["materialised"].(bool); done && b.Status == entbroadcast.StatusSending {
			continue
		}
		// One pod per broadcast at a time; inserts are idempotent anyway.
		lock, ok, err := sharedcache.TryLock(ctx, e.Redis, "notifications:broadcasts:materialise:"+b.ID.String(), 2*time.Minute)
		if err != nil || !ok {
			continue
		}
		if err := e.materialise(ctx, b); err != nil {
			e.Log.Warn("materialise failed", zap.String("broadcast", b.ID.String()), zap.Error(err))
		}
		_ = lock.Release(ctx)
	}
}

func (e *Engine) materialise(ctx context.Context, b *ent.Broadcast) error {
	if b.Status == entbroadcast.StatusScheduled {
		n, err := e.Client.Broadcast.Update().Where(entbroadcast.ID(b.ID), entbroadcast.StatusEQ(entbroadcast.StatusScheduled)).
			SetStatus(entbroadcast.StatusSending).Save(ctx)
		if err != nil || n == 0 {
			return err
		}
		if err := e.publishBanner(ctx, b); err != nil {
			e.Log.Warn("broadcast banner failed", zap.String("broadcast", b.ID.String()), zap.Error(err))
		}
	}
	meta := cloneMap(b.Metadata)
	aType, _ := b.Audience["type"].(string)
	recipientChannels := deliverableChannels(b.Channels)
	if aType == "" || len(recipientChannels) == 0 {
		meta["materialised"] = true
		return e.Client.Broadcast.UpdateOneID(b.ID).SetMetadata(meta).Exec(ctx)
	}
	resolver, ok := e.Resolvers[aType]
	if !ok {
		meta["materialised"] = true
		meta["audience_error"] = ErrAudienceUnavailable.Error()
		return e.Client.Broadcast.UpdateOneID(b.ID).SetMetadata(meta).SetStatus(entbroadcast.StatusFailed).Exec(ctx)
	}
	cursor, _ := meta["cursor"].(string)
	for i := 0; i < pagesPerTick; i++ {
		people, next, err := resolver.Page(ctx, b.Audience, b.TenantID, cursor, pageSize)
		if errors.Is(err, ErrAudienceUnavailable) {
			// Retrying cannot help: stop with the reason the detail view shows.
			meta["audience_error"] = err.Error()
			return e.Client.Broadcast.UpdateOneID(b.ID).SetMetadata(meta).SetStatus(entbroadcast.StatusFailed).
				SetCompletedAt(time.Now()).Exec(ctx)
		}
		if err != nil {
			return err
		}
		if err := e.insertRecipients(ctx, b, people, recipientChannels); err != nil {
			return err
		}
		cursor = next
		meta["cursor"] = cursor
		if next == "" {
			meta["materialised"] = true
			break
		}
	}
	if err := e.Client.Broadcast.UpdateOneID(b.ID).SetMetadata(meta).Exec(ctx); err != nil {
		return err
	}
	return RefreshCounts(ctx, e.Client, b.ID)
}

func deliverableChannels(channels []string) []string {
	var out []string
	for _, c := range channels {
		if c == "email" || c == "sms" || c == "whatsapp" {
			out = append(out, c)
		}
	}
	return out
}

// Recipient vars the engine keeps for itself (never template placeholders).
const (
	// varPersonKey is the audience key of the person a row was chosen for, so a page processed
	// again recognises its own rows and a second person never takes the same address.
	varPersonKey = "person_key"
	// varAddressVerified marks an email the audience source vouched for (auth-api lists only
	// verified addresses), passed to the worker as MetaAddressVerified.
	varAddressVerified = "address_verified"
)

// takenAddresses is, per channel, the address hashes this broadcast already holds among the
// addresses of these people, with the person key each was chosen for ("" for rows from before
// person keys were kept).
func (e *Engine) takenAddresses(ctx context.Context, broadcastID uuid.UUID, people []Person) (map[string]map[string]string, error) {
	taken := map[string]map[string]string{}
	if e.Pool == nil {
		return taken, nil
	}
	var hashes []string
	for _, p := range people {
		for _, a := range p.Emails {
			if addr, err := contact.NormalizeEmail(a.Value); err == nil {
				hashes = append(hashes, pii.HashAddress(addr))
			}
		}
		for _, a := range p.Phones {
			if num, err := contact.NormalizePhone(a.Value, p.Region); err == nil {
				hashes = append(hashes, pii.HashAddress(num))
			}
		}
	}
	if len(hashes) == 0 {
		return taken, nil
	}
	rows, err := e.Pool.Query(ctx, `
		SELECT channel, address_hash, coalesce(vars->>'person_key', '')
		FROM broadcast_recipients WHERE broadcast_id = $1 AND address_hash = ANY($2)`, broadcastID, hashes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ch, hash, key string
		if err := rows.Scan(&ch, &hash, &key); err != nil {
			return nil, err
		}
		if taken[ch] == nil {
			taken[ch] = map[string]string{}
		}
		taken[ch][hash] = key
	}
	return taken, rows.Err()
}

// yearFor is the {year} of a broadcast: the occasion's own, else the year on the sender's calendar
// when it goes out. The server's clock is UTC, still 31 December at midnight in Nairobi: a greeting
// made by hand for 00:00 on 1 January 2027 wished people well for 2026. A New Year greeting sent in
// December means the year ahead, as the planner's own does.
func yearFor(b *ent.Broadcast, now time.Time) int {
	if b.OccasionYear != nil {
		y := *b.OccasionYear
		if y > 9999 { // a daily occasion's day key (20261214)
			y /= 10000
		}
		return y
	}
	at := now
	if b.SendAt != nil {
		at = *b.SendAt
	}
	tz, _ := b.Metadata["timezone"].(string)
	at = at.In(mustLoc(tz))
	if at.Month() == time.December && greetsNewYear(b) {
		return at.Year() + 1
	}
	return at.Year()
}

// greetsNewYear says a broadcast made by hand is a New Year greeting: by its WhatsApp template, or
// by its title.
func greetsNewYear(b *ent.Broadcast) bool {
	if wa, ok := b.Content["whatsapp"].(map[string]any); ok {
		if t, _ := wa["template"].(string); strings.Contains(t, "new_year") {
			return true
		}
	}
	return b.Kind == entbroadcast.KindGreeting && strings.Contains(strings.ToLower(b.Title), "new year")
}

// insertRecipients turns one page of people into recipient rows (selectCandidates decides the
// address per channel; opt-outs and the sender's exclusions applied), one row per address per
// channel. Re-running a page inserts nothing new.
func (e *Engine) insertRecipients(ctx context.Context, b *ent.Broadcast, people []Person, channels []string) error {
	if len(people) == 0 {
		return nil
	}
	senderName, _ := b.Metadata["sender_name"].(string)
	occasionName, _ := b.Metadata["occasion_name"].(string)
	year := yearFor(b, time.Now())
	taken, err := e.takenAddresses(ctx, b.ID, people)
	if err != nil {
		return err
	}
	cands := selectCandidates(b, people, channels, taken)
	// A message with {link} goes only to people the audience gave a link (their own Year in
	// Review page); anyone else would get a broken message. Counted, logged once per page.
	if ContentUsesLink(b.Content) {
		kept, skipped := cands[:0], 0
		for _, c := range cands {
			if strings.TrimSpace(c.person.Link) == "" {
				skipped++
				continue
			}
			kept = append(kept, c)
		}
		cands = kept
		if skipped > 0 && e.Log != nil {
			e.Log.Info("broadcast: recipients without a link skipped",
				zap.String("broadcast_id", b.ID.String()), zap.Int("skipped", skipped))
		}
	}
	if err := markSuppressed(ctx, e.Suppress, b, cands, channels); err != nil {
		return err
	}

	builders := make([]*ent.BroadcastRecipientCreate, 0, len(cands))
	for _, c := range cands {
		vars := Vars{FirstName: c.first, Name: c.person.Name, BusinessName: c.person.BusinessName, SenderName: senderName, Occasion: occasionName, Year: year, Link: c.person.Link}
		vm := vars.Map()
		if len(c.backups) > 0 {
			vm["backups"] = c.backups
		}
		vm[varPersonKey] = c.person.Key
		if c.verified {
			vm[varAddressVerified] = true
		}
		r := e.Client.BroadcastRecipient.Create().
			SetBroadcastID(b.ID).SetChannel(c.channel).SetDisplayName(firstNonEmpty(c.first, c.person.BusinessName, c.person.Name)).SetVars(vm)
		if b.TenantID != nil {
			r.SetTenantID(*b.TenantID)
		}
		if c.person.RecipientTenantID != nil {
			r.SetRecipientTenantID(*c.person.RecipientTenantID)
		}
		switch {
		case c.address == "":
			// Keep a row so the detail view shows who could not be reached and why.
			r.SetAddressHash(pii.HashAddress("none:" + c.channel + ":" + c.person.Key)).
				SetStatus(entrecipient.StatusSkipped).SetError(c.reason)
		case c.suppressed:
			r.SetAddressHash(pii.HashAddress(c.address)).SetStatus(entrecipient.StatusSuppressed).SetError("opted out")
		case c.excluded:
			r.SetAddressHash(pii.HashAddress(c.address)).SetStatus(entrecipient.StatusSkipped).SetError("left out by the sender")
		default:
			r.SetAddress(c.address).SetAddressHash(pii.HashAddress(c.address))
		}
		builders = append(builders, r)
	}
	return e.Client.BroadcastRecipient.CreateBulk(builders...).
		OnConflict(sql.ConflictColumns(entrecipient.FieldBroadcastID, entrecipient.FieldChannel, entrecipient.FieldAddressHash)).
		DoNothing().Exec(ctx)
}

// publishBanner puts an in_app broadcast's banner live as an Announcement for its sender.
func (e *Engine) publishBanner(ctx context.Context, b *ent.Broadcast) error {
	content := ContentOf(b)
	if content.InApp == nil || !contains(b.Channels, "in_app") {
		return nil
	}
	if id, _ := b.Metadata["announcement_id"].(string); id != "" {
		return nil
	}
	ia := content.InApp
	days := ia.Days
	if days <= 0 {
		days = 7
	}
	ends := time.Now().AddDate(0, 0, days)
	audience := entannouncement.AudienceAll
	if ia.Audience == "admins" {
		audience = entannouncement.AudienceAdmins
	}
	tone := entannouncement.ToneInfo
	switch ia.Tone {
	case "feature":
		tone = entannouncement.ToneFeature
	case "warning":
		tone = entannouncement.ToneWarning
	}
	c := e.Client.Announcement.Create().
		SetTitle(ia.Title).SetSummary(ia.Summary).SetServices(ia.Services).SetAudience(audience).SetTone(tone).
		SetEndsAt(ends).SetCreatedBy("broadcast:" + b.ID.String()).SetMetadata(map[string]any{"broadcast_id": b.ID.String()})
	if ia.CTALabel != "" && ia.CTAURL != "" {
		c.SetCtaLabel(ia.CTALabel).SetCtaURL(ia.CTAURL)
	}
	if b.TenantID != nil {
		c.SetTenantID(*b.TenantID)
	}
	a, err := c.Save(ctx)
	if err != nil {
		return err
	}
	meta := cloneMap(b.Metadata)
	meta["announcement_id"] = a.ID.String()
	return e.Client.Broadcast.UpdateOneID(b.ID).SetMetadata(meta).Exec(ctx)
}

// ----------------------------------------------------------------------------------------------
// Dispatcher: pending recipients become queued messages, paced per channel.

type claimedRow struct {
	ID          uuid.UUID
	Channel     string
	Address     string
	DisplayName string
	Vars        map[string]any
}

func (e *Engine) dispatchTick(ctx context.Context) {
	if e.Pool == nil {
		return
	}
	sending, err := e.Client.Broadcast.Query().Where(entbroadcast.StatusEQ(entbroadcast.StatusSending)).
		Order(ent.Asc(entbroadcast.FieldUpdatedAt)).Limit(50).All(ctx)
	if err != nil {
		e.Log.Warn("dispatcher: query failed", zap.Error(err))
		return
	}
	for _, b := range sending {
		if b.Class == entbroadcast.ClassMarketing && !inSendWindow(b, time.Now()) {
			continue
		}
		e.dispatchBroadcast(ctx, b)
	}
}

func (e *Engine) dispatchBroadcast(ctx context.Context, b *ent.Broadcast) {
	content := ContentOf(b)
	sentAny := false
	for _, ch := range deliverableChannels(b.Channels) {
		// A paid channel the sender has no plan or credit for is closed in one statement instead
		// of queueing each recipient for the worker to refuse.
		if reason := messaging.BlockedReason(ctx, e.senderProbe(b, ch)); reason != "" {
			e.skipChannel(ctx, b.ID, ch, reason)
			continue
		}
		budget := e.budget(ctx, b, ch)
		if budget == 0 {
			continue
		}
		rows, err := e.claim(ctx, b.ID, ch, budget)
		if err != nil {
			e.Log.Warn("dispatcher: claim failed", zap.String("broadcast", b.ID.String()), zap.Error(err))
			continue
		}
		for _, r := range rows {
			msg, err := e.buildMessage(b, content, r)
			if err == nil {
				_, err = messaging.Publish(ctx, e.NATS, e.Events, msg)
			}
			if err != nil {
				e.Log.Warn("dispatcher: publish failed", zap.String("recipient", r.ID.String()), zap.Error(err))
				_ = e.Client.BroadcastRecipient.UpdateOneID(r.ID).SetStatus(entrecipient.StatusPending).
					SetNextAttemptAt(time.Now().Add(time.Minute)).SetError(truncate(err.Error())).Exec(ctx)
				continue
			}
			sentAny = true
		}
	}
	if !sentAny {
		e.maybeComplete(ctx, b)
	}
}

// budget is how many messages this channel may queue now: the pacing limiter's tokens, taken one
// at a time up to the batch size. Keyed by the sending account (the platform's, or the tenant's).
func (e *Engine) budget(ctx context.Context, b *ent.Broadcast, channel string) int {
	opts, ok := defaultPace[channel]
	if !ok || e.Limiter == nil {
		return claimBatch
	}
	account := e.PlatformID
	if b.TenantID != nil {
		account = b.TenantID.String()
	}
	n := 0
	for n < claimBatch {
		allowed, _ := e.Limiter.Allow(ctx, "broadcast:"+channel+":"+account, opts, 1)
		if !allowed {
			break
		}
		n++
	}
	return n
}

// claim marks up to n pending rows as dispatching and returns them. SKIP LOCKED lets several
// worker pods claim from the same broadcast without ever taking the same row.
func (e *Engine) claim(ctx context.Context, broadcastID uuid.UUID, channel string, n int) ([]claimedRow, error) {
	rows, err := e.Pool.Query(ctx, `
		UPDATE broadcast_recipients SET status = 'dispatching', attempts = attempts + 1, updated_at = now()
		WHERE id IN (
			SELECT id FROM broadcast_recipients
			WHERE broadcast_id = $1 AND channel = $2 AND status = 'pending'
			  AND (next_attempt_at IS NULL OR next_attempt_at <= now())
			ORDER BY id
			LIMIT $3
			FOR UPDATE SKIP LOCKED)
		RETURNING id, channel, coalesce(address, ''), coalesce(display_name, ''), coalesce(vars, '{}'::jsonb)`,
		broadcastID, channel, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []claimedRow
	for rows.Next() {
		var r claimedRow
		var raw []byte
		if err := rows.Scan(&r.ID, &r.Channel, &r.Address, &r.DisplayName, &raw); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &r.Vars)
		out = append(out, r)
	}
	return out, rows.Err()
}

// senderProbe is the sender side of a broadcast's messages on one channel, for the send gate.
func (e *Engine) senderProbe(b *ent.Broadcast, channel string) messaging.Message {
	probe := messaging.Message{TenantID: e.PlatformID, Channel: channel, SenderScope: messaging.SenderScopePlatform,
		Target: messaging.TargetCustomer}
	if b.TenantID != nil {
		probe.TenantID, probe.SenderScope = b.TenantID.String(), messaging.SenderScopeTenant
	}
	return probe
}

// skipChannel marks every waiting recipient of one channel as not sent, with the reason.
func (e *Engine) skipChannel(ctx context.Context, broadcastID uuid.UUID, channel, reason string) {
	tag, err := e.Pool.Exec(ctx, `
		UPDATE broadcast_recipients SET status = 'skipped', error = $3, updated_at = now()
		WHERE broadcast_id = $1 AND channel = $2 AND status = 'pending'`,
		broadcastID, channel, truncate(reason))
	if err != nil {
		e.Log.Warn("dispatcher: could not close a channel the sender is not entitled to",
			zap.String("broadcast", broadcastID.String()), zap.String("channel", channel), zap.Error(err))
		return
	}
	if n := tag.RowsAffected(); n > 0 {
		e.Log.Info("dispatcher: channel not sent, sender has no plan or credit",
			zap.String("broadcast", broadcastID.String()), zap.String("channel", channel), zap.Int64("recipients", n))
	}
}

// buildMessage renders one recipient's message for the worker.
func (e *Engine) buildMessage(b *ent.Broadcast, content Content, r claimedRow) (messaging.Message, error) {
	vars := VarsFromMap(r.Vars)
	marketing := b.Class == entbroadcast.ClassMarketing
	sender := e.PlatformID
	scope := messaging.SenderScopePlatform
	if b.TenantID != nil {
		sender = b.TenantID.String()
		scope = messaging.SenderScopeTenant
	}
	msg := messaging.Message{
		TenantID:       sender,
		Channel:        r.Channel,
		TemplateID:     TemplateID,
		SenderScope:    scope,
		Target:         messaging.TargetCustomer,
		To:             []string{r.Address},
		Data:           map[string]any{},
		Metadata:       map[string]any{MetaRecipientID: r.ID.String(), MetaBroadcastID: b.ID.String()},
		RequestID:      "bcr-" + r.ID.String(),
		IdempotencyKey: "broadcast-recipient-" + r.ID.String(),
		QueuedAt:       time.Now(),
	}
	if outlet, _ := b.Metadata[messaging.MetaOutletID].(string); outlet != "" {
		msg.Metadata[messaging.MetaOutletID] = outlet
	}
	if v, _ := r.Vars[varAddressVerified].(bool); v && r.Channel == "email" {
		msg.Metadata[MetaAddressVerified] = true
	}
	if b.TenantID == nil {
		msg.Target = messaging.TargetTenantAdmin
	}
	unsubscribe := ""
	if marketing && e.Suppress != nil && (r.Channel == "email") {
		unsubscribe = strings.TrimRight(e.PublicURL, "/") + "/api/v1/public/unsubscribe/" + e.Suppress.TokenFor(b.TenantID, r.Channel, r.Address, vars.SenderName)
	}
	switch r.Channel {
	case "email":
		if content.Email == nil {
			return msg, errors.New("no email content")
		}
		body := Render(content.Email.Body, vars)
		msg.Metadata["subject"] = Render(content.Email.Subject, vars)
		msg.Data["paragraphs"] = paragraphs(body)
		msg.Data["sender_name"] = vars.SenderName
		msg.Data["brand_name"] = vars.SenderName
		if unsubscribe != "" {
			msg.Data["unsubscribe_url"] = unsubscribe
			msg.Metadata[MetaUnsubscribe] = unsubscribe
		}
	case "sms":
		if content.SMS == nil {
			return msg, errors.New("no sms content")
		}
		body := Render(content.SMS.Body, vars)
		if marketing {
			body = WithSMSOptOut(body)
		}
		msg.Data["body"] = body
	case "whatsapp":
		w := content.WhatsApp
		if w == nil {
			return msg, errors.New("no whatsapp content")
		}
		params := make([]string, 0, len(w.Params))
		for _, p := range w.Params {
			params = append(params, whatsappParam(p, vars, w.Message))
		}
		msg.Metadata["template_name"] = w.Template
		msg.Metadata["template_params"] = params
		if len(w.Buttons) > 0 {
			buttons := make([]string, 0, len(w.Buttons))
			for _, b := range w.Buttons {
				v := ""
				if b == "link_path" {
					v = LinkPath(vars.Link)
				}
				if v == "" {
					return msg, errors.New("no value for the WhatsApp button " + b)
				}
				buttons = append(buttons, v)
			}
			msg.Metadata["template_button_params"] = buttons
		}
		msg.Data["body"] = Render(w.Message, vars)
		if backups := stringList(r.Vars["backups"]); len(backups) > 0 {
			msg.Metadata[messaging.MetaFallbackTo] = backups
		}
	}
	return msg, nil
}

func whatsappParam(token string, v Vars, message string) string {
	switch token {
	case "message":
		// Template variables cannot hold newlines; keep paragraphs readable on one line.
		return strings.Join(strings.Fields(Render(message, v)), " ")
	default:
		return v.values()[token] // the template's own words come before it ("Dear {{1}}")
	}
}

func paragraphs(body string) []string {
	var out []string
	for _, p := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n\n") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// maybeComplete closes a broadcast once its audience is fully materialised and nothing is
// pending or in flight.
func (e *Engine) maybeComplete(ctx context.Context, b *ent.Broadcast) {
	fresh, err := e.Client.Broadcast.Get(ctx, b.ID)
	if err != nil {
		return
	}
	if done, _ := fresh.Metadata["materialised"].(bool); !done {
		return
	}
	open, err := e.Client.BroadcastRecipient.Query().Where(entrecipient.BroadcastID(b.ID),
		entrecipient.StatusIn(entrecipient.StatusPending, entrecipient.StatusDispatching)).Exist(ctx)
	if err != nil || open {
		_ = RefreshCounts(ctx, e.Client, b.ID)
		return
	}
	n, err := e.Client.Broadcast.Update().Where(entbroadcast.ID(b.ID), entbroadcast.StatusEQ(entbroadcast.StatusSending)).
		SetStatus(entbroadcast.StatusCompleted).SetCompletedAt(time.Now()).Save(ctx)
	if err != nil || n == 0 {
		return
	}
	_ = RefreshCounts(ctx, e.Client, b.ID)
	e.publishCompleted(b)
}

func (e *Engine) publishCompleted(b *ent.Broadcast) {
	fresh, err := e.Client.Broadcast.Get(context.Background(), b.ID)
	if err != nil {
		fresh = b
	}
	payload := map[string]any{
		"broadcast_id": b.ID.String(), "title": b.Title, "kind": string(b.Kind), "status": "completed",
		"target": fresh.TargetCount, "sent": fresh.SentCount, "failed": fresh.FailedCount,
		"skipped": fresh.SkippedCount, "suppressed": fresh.SuppressedCount,
	}
	// A broadcast another service handed over carries its source, so that service can match the
	// completion to its own record (a Maskani notice, a MarketFlow campaign).
	for _, k := range []string{"source", "source_ref"} {
		if v, ok := fresh.Metadata[k].(string); ok && v != "" {
			payload[k] = v
		}
	}
	PublishEvent(e.NATS, e.Log, SubjectCompleted, "broadcast.completed", b.TenantID, b.ID, payload)
}

// reapStale returns rows stuck in dispatching (a pod died after claiming) to pending, and
// releases broadcasts whose window wait is long past.
func (e *Engine) reapStale(ctx context.Context) {
	cutoff := time.Now().Add(-staleDispatching)
	n, err := e.Client.BroadcastRecipient.Update().
		Where(entrecipient.StatusEQ(entrecipient.StatusDispatching), entrecipient.UpdatedAtLT(cutoff), entrecipient.AttemptsLT(maxAttempts)).
		SetStatus(entrecipient.StatusPending).Save(ctx)
	if err == nil && n > 0 {
		e.Log.Info("requeued stale broadcast recipients", zap.Int("count", n))
	}
	_, _ = e.Client.BroadcastRecipient.Update().
		Where(entrecipient.StatusEQ(entrecipient.StatusDispatching), entrecipient.UpdatedAtLT(cutoff), entrecipient.AttemptsGTE(maxAttempts)).
		SetStatus(entrecipient.StatusFailed).SetError("no result from the sender after several tries").Save(ctx)
}

// inSendWindow keeps marketing sends to daytime in the sender's timezone (default 08:00-20:00). A
// greeting somebody timed for another hour also goes in the two hours after that time; what is
// left by then waits for the morning.
func inSendWindow(b *ent.Broadcast, now time.Time) bool {
	if chosen, _ := b.Metadata[metaChosenHour].(bool); chosen && b.SendAt != nil &&
		!now.Before(*b.SendAt) && now.Before(b.SendAt.Add(chosenHourFor)) {
		return true
	}
	return inDaytime(b, now)
}

func inDaytime(b *ent.Broadcast, at time.Time) bool {
	tz, _ := b.Metadata["timezone"].(string)
	return daytimeHour(b.Metadata, at.In(mustLoc(tz)).Hour())
}

func daytimeHour(meta map[string]any, h int) bool {
	from, to := defaultWindowFrom, defaultWindowTo
	if w, ok := meta["send_window"].(map[string]any); ok {
		if f, ok := w["from"].(float64); ok {
			from = int(f)
		}
		if t, ok := w["to"].(float64); ok {
			to = int(t)
		}
	}
	return h >= from && h < to
}

// ----------------------------------------------------------------------------------------------
// Outcomes, recorded by the worker after each attempt.

// RecordOutcome stores the result of one broadcast message. status is sent, failed or skipped.
// A failed send is retried (back to pending with a growing delay) until maxAttempts.
func RecordOutcome(ctx context.Context, client *ent.Client, msg *messaging.Message, status string, sendErr error) {
	if client == nil || msg == nil || msg.Metadata == nil {
		return
	}
	idStr, _ := msg.Metadata[MetaRecipientID].(string)
	id, err := uuid.Parse(idStr)
	if err != nil {
		return
	}
	row, err := client.BroadcastRecipient.Get(ctx, id)
	if err != nil || row.Status != entrecipient.StatusDispatching {
		return
	}
	up := client.BroadcastRecipient.Update().Where(entrecipient.ID(id), entrecipient.StatusEQ(entrecipient.StatusDispatching))
	switch status {
	case "sent":
		up.SetStatus(entrecipient.StatusSent).SetSentAt(time.Now()).ClearError()
		if mid, _ := msg.Metadata[messaging.MetaSentMessageID].(string); mid != "" {
			up.SetProviderMessageID(mid)
		}
	case "skipped":
		// The worker passes its specific reason (unverified email, no SMS credit, ...).
		reason := "not sent"
		if sendErr != nil && sendErr.Error() != "" {
			reason = truncate(sendErr.Error())
		}
		up.SetStatus(entrecipient.StatusSkipped).SetError(reason)
	default:
		reason := "send failed"
		if sendErr != nil {
			reason = truncate(sendErr.Error())
		}
		if row.Attempts < maxAttempts && !permanent(sendErr) {
			up.SetStatus(entrecipient.StatusPending).SetError(reason).
				SetNextAttemptAt(time.Now().Add(time.Duration(row.Attempts*row.Attempts) * 5 * time.Minute))
		} else {
			up.SetStatus(entrecipient.StatusFailed).SetError(reason)
		}
	}
	_, _ = up.Save(ctx)
}

// permanent is a provider error retrying cannot fix (a bad address, an opted-out or blocked
// number, Meta's per-person marketing cap).
func permanent(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, k := range []string{"131049", "131026", "131050", "invalid", "blacklist", "not a valid", "550 5.1", "user unknown", "does not exist"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

func truncate(s string) string {
	if len(s) > 480 {
		return s[:480]
	}
	return s
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func mustLoc(name string) *time.Location {
	if name == "" {
		name = "Africa/Nairobi"
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.FixedZone("EAT", 3*3600)
}

package broadcasts

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent"
	entbroadcast "github.com/bengobox/notifications-api/internal/ent/broadcast"
	"github.com/bengobox/notifications-api/internal/modules/occasions"
	"github.com/bengobox/notifications-api/internal/modules/tenant"
)

// Drafter turns occasions into broadcast drafts. The worker's planner runs it daily; the API runs
// it when a sender asks for this year's draft now.
type Drafter struct {
	Client     *ent.Client
	Occasions  *occasions.Service
	PlatformID string
	Log        *zap.Logger
	// Resolvers lets the planner check a daily occasion has anyone to greet before drafting it,
	// so a tenant gets a birthday broadcast only on days a customer has a birthday.
	Resolvers map[string]Resolver
	// Signer names the sender of a business's messages; nil uses the business's own name.
	Signer *tenant.Signer
}

// ErrNoOccurrence means the occasion has no date still ahead or under way this year, and next
// year's is too far off to prepare.
var ErrNoOccurrence = errors.New("this occasion has no date near enough to prepare")

// Plan creates this year's broadcast for every enabled occasion whose send date is within its
// lead time. The unique (sender, occasion, year) index makes it safe to run on every pod.
func (dr *Drafter) Plan(ctx context.Context) error {
	loc := mustLoc("Africa/Nairobi")
	due, err := dr.Occasions.DueSoon(ctx, time.Now(), loc)
	if err != nil {
		return err
	}
	created := 0
	for _, d := range due {
		// The platform tenant's occasions are the platform catalogue; a row saved under its
		// tenant id (before the two were unified) must never draft a second copy.
		if d.TenantID != nil && d.TenantID.String() == dr.PlatformID {
			continue
		}
		if d.View.Rule.Type == occasions.RuleDaily {
			if d.TenantID == nil || !dr.anyoneToGreet(ctx, d) {
				continue // the planner runs hourly, so a failed check is tried again next hour
			}
		}
		_, ok, err := dr.Draft(ctx, d, loc)
		if err != nil {
			dr.Log.Warn("occasion draft failed", zap.String("occasion", d.View.Key), zap.Error(err))
			continue
		}
		if ok {
			created++
		}
	}
	if created > 0 {
		dr.Log.Info("occasion drafts created", zap.Int("count", created))
	}
	return nil
}

// birthdayAudience narrows a tenant's customers to the people born on the occurrence's day.
func birthdayAudience(audience map[string]any, day time.Time) map[string]any {
	audience["birth_month"] = int(day.Month())
	audience["birth_day"] = day.Day()
	return audience
}

// defaultGreetingTypes are the CRM contact types a tenant's greeting reaches when it has not
// chosen its own: people who buy from it, not prospects or ad leads (owner, 14 December 2026).
var defaultGreetingTypes = []string{"customer"}

// tenantAudience is who a tenant's occasion reaches: its staff when it chose them, else its CRM
// contacts of the chosen types (customers by default) and segment. A segment chosen without types
// is used as it is. A daily occasion is always about contacts, the ones born that day.
func tenantAudience(d occasions.Due) map[string]any {
	st := d.View.Settings
	daily := d.View.Rule.Type == occasions.RuleDaily
	if st.Audience != "" && st.Audience != AudienceTenantCustomers && !daily {
		return map[string]any{"type": st.Audience}
	}
	audience := map[string]any{"type": AudienceTenantCustomers}
	types := st.ContactTypes
	if len(types) == 0 && st.SegmentID == "" {
		types = defaultGreetingTypes
	}
	if len(types) > 0 {
		// []any, the shape the audience has once read back from the database.
		list := make([]any, len(types))
		for i, t := range types {
			list[i] = t
		}
		audience["contact_types"] = list
	}
	if st.SegmentID != "" {
		audience["segment_id"] = st.SegmentID
	}
	if daily {
		audience = birthdayAudience(audience, d.Start)
	}
	return audience
}

// anyoneToGreet reports whether a daily occasion's audience has at least one person today. Errors
// count as no: nothing is drafted and the next hourly run asks again.
func (dr *Drafter) anyoneToGreet(ctx context.Context, d occasions.Due) bool {
	if dr.Client != nil {
		// Already drafted today: Draft returns it without asking anyone.
		if n, err := dr.Client.Broadcast.Query().Where(entbroadcast.OccasionID(d.View.ID), entbroadcast.OccasionYear(d.Year), entbroadcast.TenantID(*d.TenantID)).Count(ctx); err == nil && n > 0 {
			return true
		}
	}
	r := dr.Resolvers[AudienceTenantCustomers]
	if r == nil {
		return false
	}
	people, _, err := r.Page(ctx, tenantAudience(d), d.TenantID, "", 1)
	if err != nil {
		dr.Log.Warn("birthday check failed", zap.String("tenant", d.TenantID.String()), zap.Error(err))
		return false
	}
	return len(people) > 0
}

// DraftNow creates (or returns) this year's broadcast for one of the sender's occasions, even
// before its lead time, and also while the occasion is under way (Customer Service Week runs five
// days, so a greeting on day three is still on time).
func (dr *Drafter) DraftNow(ctx context.Context, tenantID *uuid.UUID, key string) (*ent.Broadcast, error) {
	loc := mustLoc("Africa/Nairobi")
	now := time.Now().In(loc)
	v, err := dr.Occasions.Get(ctx, tenantID, key, now, loc)
	if err != nil {
		return nil, err
	}
	if v.Rule.Type == occasions.RuleDaily {
		return nil, ErrNoOccurrence // birthdays go out on their own each day
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	start, err := occurrenceNow(v, today, loc)
	if err != nil {
		return nil, err
	}
	sendOn := v.SendDate(start)
	if sendOn.Before(today) {
		sendOn = today
	}
	b, _, err := dr.Draft(ctx, occasions.Due{View: v, TenantID: tenantID, Start: start, SendOn: sendOn, Year: start.Year()}, loc)
	return b, err
}

// occurrenceNow is the date DraftNow prepares: this year's until it is over, then next year's once
// the planner would take it too, so New Year can be prepared in late December.
func occurrenceNow(v occasions.View, today time.Time, loc *time.Location) (time.Time, error) {
	start, err := v.Rule.DateIn(today.Year(), loc)
	if err == nil && today.Before(start.AddDate(0, 0, max(v.DurationDays, 1))) {
		return start, nil
	}
	start, err = v.Rule.NextOccurrence(today, loc)
	if err != nil || v.SendDate(start).After(today.AddDate(0, 0, v.LeadDays)) {
		return time.Time{}, ErrNoOccurrence
	}
	return start, nil
}

// Draft creates the broadcast for one occasion occurrence, or returns the one already made.
// created is false when it already existed.
func (dr *Drafter) Draft(ctx context.Context, d occasions.Due, loc *time.Location) (*ent.Broadcast, bool, error) {
	q := dr.Client.Broadcast.Query().Where(entbroadcast.OccasionID(d.View.ID), entbroadcast.OccasionYear(d.Year))
	if d.TenantID == nil {
		q = q.Where(entbroadcast.TenantIDIsNil())
	} else {
		q = q.Where(entbroadcast.TenantID(*d.TenantID))
	}
	if existing, err := q.First(ctx); err == nil {
		return existing, false, nil
	} else if !ent.IsNotFound(err) {
		return nil, false, err
	}
	in, err := dr.occasionInput(ctx, d, loc)
	if err != nil {
		return nil, false, err
	}
	status := entbroadcast.StatusPendingApproval
	if d.View.Settings.AutoSend {
		status = entbroadcast.StatusScheduled
	}
	scope := entbroadcast.ScopePlatform
	if d.TenantID != nil {
		scope = entbroadcast.ScopeTenant
	}
	meta := senderMeta(nil, in, Sender{Name: in.SenderName})
	_, variantIdx := occasions.PickVariant(d.View.Settings.Variants, d.Year)
	meta["variant_index"] = variantIdx
	meta["occasion_key"] = d.View.Key
	meta["occasion_name"] = d.View.Name
	meta["generated"] = true
	// The occasion's own hour, not the draft's time: one drafted late in the evening still waits.
	if hm, err := time.Parse("15:04", d.View.Settings.SendTime); err == nil && !daytimeHour(meta, hm.Hour()) {
		meta[metaChosenHour] = true
	}
	c := dr.Client.Broadcast.Create().
		SetScope(scope).SetKind(entbroadcast.KindGreeting).SetClass(entbroadcast.ClassMarketing).
		SetStatus(status).SetTitle(in.Title).SetChannels(in.Channels).SetContent(contentMap(in.Content)).
		SetAudience(in.Audience).SetSendAt(*in.SendAt).SetOccasionID(d.View.ID).SetOccasionYear(d.Year).
		SetRequestedBy("occasion planner").SetMetadata(meta)
	if d.TenantID != nil {
		c.SetTenantID(*d.TenantID)
	}
	if status == entbroadcast.StatusScheduled {
		c.SetApprovedBy("auto-send").SetApprovedAt(time.Now())
	}
	b, err := c.Save(ctx)
	if err != nil {
		if ent.IsConstraintError(err) { // another pod made it first
			existing, qerr := q.First(ctx)
			return existing, false, qerr
		}
		return nil, false, err
	}
	return b, true, nil
}

// occasionInput builds the draft for one occasion and year: the year's wording, the sender's
// channels and audience, and the send time on the send day.
func (dr *Drafter) occasionInput(ctx context.Context, d occasions.Due, loc *time.Location) (Input, error) {
	return dr.occasionInputFor(d, loc, dr.SenderName(ctx, d.TenantID))
}

func (dr *Drafter) occasionInputFor(d occasions.Due, loc *time.Location, senderName string) (Input, error) {
	v, _ := occasions.PickVariant(d.View.Settings.Variants, d.Year)
	if strings.TrimSpace(v.Body) == "" {
		return Input{}, errors.New("occasion has no wording")
	}
	channels := d.View.Settings.Channels
	if len(channels) == 0 {
		channels = []string{"email"}
	}
	content := Content{}
	var kept []string
	for _, ch := range channels {
		switch ch {
		case "email":
			subject := v.Subject
			if subject == "" {
				subject = d.View.Name + " greetings from {sender_name}"
			}
			content.Email = &EmailContent{Subject: subject, Body: v.Body}
		case "sms":
			body := v.SMS
			if body == "" {
				body = v.Body
			}
			content.SMS = &SMSContent{Body: body}
		case "whatsapp":
			tpl := d.View.Settings.WhatsAppTemplate
			params, ok := OccasionTemplateParams[tpl]
			if tpl == "" || !ok {
				continue // no approved template for this occasion: email and SMS still go
			}
			content.WhatsApp = &WhatsAppContent{Template: tpl, Params: params}
		default:
			continue
		}
		kept = append(kept, ch)
	}
	if len(kept) == 0 {
		return Input{}, errors.New("occasion has no usable channel")
	}
	audience := map[string]any{"type": AudiencePlatformTenants}
	if d.TenantID != nil {
		audience = tenantAudience(d)
	}
	title := fmt.Sprintf("%s %d", d.View.Name, d.Year)
	if d.View.Rule.Type == occasions.RuleDaily {
		title = fmt.Sprintf("%s %s", d.View.Name, d.Start.Format("2 Jan 2006"))
	}
	sendTime := d.View.Settings.SendTime
	if sendTime == "" {
		sendTime = "09:00"
	}
	hm, _ := time.Parse("15:04", sendTime)
	sendAt := time.Date(d.SendOn.Year(), d.SendOn.Month(), d.SendOn.Day(), hm.Hour(), hm.Minute(), 0, 0, loc)
	if sendAt.Before(time.Now()) {
		sendAt = time.Now()
	}
	return Input{
		Title:      title,
		Kind:       "greeting",
		Channels:   kept,
		Content:    content,
		Audience:   audience,
		SendAt:     &sendAt,
		SenderName: senderName,
		Timezone:   loc.String(),
	}, nil
}

// OccasionTemplateParams maps each approved WhatsApp template to the values filling {{1}}, {{2}}...
var OccasionTemplateParams = map[string][]string{
	"occasion_customer_service_week_v2": {"first_name", "sender_name"},
	"occasion_new_year_v2":              {"first_name", "year", "sender_name"},
	"occasion_idd_v2":                   {"first_name", "occasion", "sender_name"},
	"occasion_easter_v2":                {"first_name", "sender_name"},
	"occasion_labour_day_v2":            {"first_name", "sender_name"},
	"occasion_labour_day_v3":            {"first_name", "sender_name"},
	"occasion_customer_service_week_v3": {"first_name", "sender_name"},
	"occasion_national_day_v2":          {"first_name", "occasion", "sender_name"},
	"occasion_christmas_v2":             {"first_name", "sender_name"},
	"occasion_christmas_v3":             {"first_name", "sender_name"},
	"occasion_new_year_v3":              {"first_name", "year", "sender_name"},
	"occasion_national_day_v3":          {"first_name", "occasion", "sender_name"},
	"occasion_christmas_v4":             {"first_name", "sender_name"},
	"occasion_new_year_v4":              {"first_name", "year", "sender_name"},
	"occasion_birthday_v1":              {"first_name", "sender_name"},
	"broadcast_update_v1":               {"first_name", "sender_name", "message"},
	// One trade's own New Year words, and the platform's to businesses (occasions.TemplateFor).
	"occasion_hospitality_new_year_v2":   {"first_name", "year", "sender_name"},
	"occasion_retail_new_year_v1":        {"first_name", "year", "sender_name"},
	"occasion_gift_registry_new_year_v1": {"first_name", "year", "sender_name"},
	"occasion_business_new_year_v2":      {"first_name", "year", "sender_name"},
	// In the voice of one Forever distributor (occasions.TemplateFor).
	"occasion_fbo_new_year_v2":              {"first_name", "year", "sender_name"},
	"occasion_fbo_christmas_v2":             {"first_name", "sender_name"},
	"occasion_fbo_easter_v2":                {"first_name", "sender_name"},
	"occasion_fbo_idd_v2":                   {"first_name", "occasion", "sender_name"},
	"occasion_fbo_labour_day_v2":            {"first_name", "sender_name"},
	"occasion_fbo_national_day_v2":          {"first_name", "occasion", "sender_name"},
	"occasion_fbo_customer_service_week_v2": {"first_name", "sender_name"},
	"occasion_fbo_birthday_v2":              {"first_name", "sender_name"},
	"broadcast_fbo_update_v2":               {"first_name", "sender_name", "message"},
	"broadcast_service_notice_v1":           {"first_name", "sender_name", "message"},
}

// SenderName is how messages sign off: who the sending tenant signs as, or the platform's name.
func (dr *Drafter) SenderName(ctx context.Context, tenantID *uuid.UUID) string {
	id := dr.PlatformID
	if tenantID != nil {
		id = tenantID.String()
	}
	if tid, err := uuid.Parse(id); err == nil {
		if tenantID != nil && dr.Signer != nil {
			if name := dr.Signer.Name(ctx, tid); name != "" {
				return name
			}
		}
		if t, err := dr.Client.Tenant.Get(ctx, tid); err == nil && t.Name != "" {
			return t.Name
		}
	}
	return "CodeVertex Africa Limited"
}

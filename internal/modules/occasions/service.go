package occasions

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent"
	entoccasion "github.com/bengobox/notifications-api/internal/ent/occasion"
	enttenant "github.com/bengobox/notifications-api/internal/ent/tenant"
)

//go:embed catalog.json
var catalogJSON []byte

// Variant is one wording of an occasion message. Email uses subject and body, SMS uses sms.
type Variant struct {
	Subject string `json:"subject"`
	Body    string `json:"body"`
	SMS     string `json:"sms"`
}

// Settings are the sender's choices for an occasion, kept in Occasion.metadata.
type Settings struct {
	Enabled          bool      `json:"enabled"`
	AutoSend         bool      `json:"auto_send"`
	Channels         []string  `json:"channels"`
	Audience         string    `json:"audience,omitempty"`  // tenant_customers (default for tenants) or tenant_users
	SegmentID        string    `json:"segment_id,omitempty"` // MarketFlow segment for tenant_customers
	// ContactTypes narrows tenant_customers to these CRM contact types. Empty means the default,
	// customers only, or the whole segment when one is chosen.
	ContactTypes     []string  `json:"contact_types,omitempty"`
	SendTime         string    `json:"send_time,omitempty"` // HH:MM local, default 09:00
	WhatsAppTemplate string    `json:"whatsapp_template,omitempty"`
	Variants         []Variant `json:"variants"`
	// TenantDefaultOn (catalogue rows only): every tenant that has not saved its own choice gets
	// this occasion switched on with auto send, inherited, never copied into a tenant row (owner,
	// 14 December 2026). Credits and plan limits still gate each channel at send time.
	// A pointer, so an update that leaves it out keeps the stored value and an explicit false
	// switches it off.
	TenantDefaultOn *bool `json:"tenant_default_on,omitempty"`
}

// DefaultOnForTenants reports the catalogue flag.
func (s Settings) DefaultOnForTenants() bool { return s.TenantDefaultOn != nil && *s.TenantDefaultOn }

// View is an occasion as a sender sees it: the catalogue row merged with their own settings.
type View struct {
	ID             uuid.UUID `json:"id"`
	Key            string    `json:"key"`
	Name           string    `json:"name"`
	Country        string    `json:"country"`
	Rule           Rule      `json:"rule"`
	DurationDays   int       `json:"duration_days"`
	LeadDays       int       `json:"lead_days"`
	SendOffsetDays int       `json:"send_offset_days"`
	Custom         bool      `json:"custom"` // the sender's own occasion, not from the catalogue
	Customised     bool      `json:"customised"`
	Settings       Settings  `json:"settings"`
	NextDate       string    `json:"next_date,omitempty"` // YYYY-MM-DD, empty when no date is set
	NeedsDate      bool      `json:"needs_date"`          // explicit rule with no date for the coming year
	// ExpectedDate is the likely date while NeedsDate is set, for display only (expected.go).
	ExpectedDate string    `json:"expected_date,omitempty"`
	TenantRowID  uuid.UUID `json:"-"`
	CatalogRowID uuid.UUID `json:"-"`
}

// SendDate is the day the greeting goes out for the occurrence starting on start.
func (v View) SendDate(start time.Time) time.Time {
	return start.AddDate(0, 0, v.SendOffsetDays)
}

type catalogEntry struct {
	Key              string         `json:"key"`
	Name             string         `json:"name"`
	Country          string         `json:"country"`
	Rule             map[string]any `json:"rule"`
	DurationDays     int            `json:"duration_days"`
	LeadDays         int            `json:"lead_days"`
	SendOffsetDays   int            `json:"send_offset_days"`
	Enabled          bool           `json:"enabled"`
	Channels         []string       `json:"channels"`
	WhatsAppTemplate string         `json:"whatsapp_template"`
	Variants         []Variant      `json:"variants"`
	TenantDefaultOn  bool           `json:"tenant_default_on"`
	// ExpectedDates are unconfirmed dates per year, shown but never sent on (expected.go).
	ExpectedDates map[string]string `json:"expected_dates"`
}

// Service reads and writes occasions.
type Service struct {
	client   *ent.Client
	log      *zap.Logger
	gazetted GazettedDates
}

// GazettedDates gives the platform calendar's date (YYYY-MM-DD) per occasion key in a year: the
// ERP's public holidays, where a day the Kenya Gazette declares is entered once.
type GazettedDates interface {
	Dates(ctx context.Context, year int) map[string]string
}

// WithGazetted lets explicit-date occasions take a year's missing date from the platform calendar.
// A date confirmed on the occasion itself always wins.
func (s *Service) WithGazetted(g GazettedDates) *Service {
	s.gazetted = g
	return s
}

// gazettedFill is the platform calendar's dates for this year and next, per key then year.
func (s *Service) gazettedFill(ctx context.Context, now time.Time) map[string]map[string]string {
	if s.gazetted == nil {
		return nil
	}
	fill := map[string]map[string]string{}
	for _, y := range []int{now.Year(), now.Year() + 1} {
		for key, d := range s.gazetted.Dates(ctx, y) {
			if fill[key] == nil {
				fill[key] = map[string]string{}
			}
			fill[key][strconv.Itoa(y)] = d
		}
	}
	return fill
}

// withGazetted adds the platform calendar's dates to an explicit rule for the years it has none.
func withGazetted(v View, fill map[string]map[string]string) View {
	if v.Rule.Type != RuleExplicit || len(fill[v.Key]) == 0 {
		return v
	}
	dates := make(map[string]string, len(v.Rule.Dates)+len(fill[v.Key]))
	for y, d := range fill[v.Key] {
		dates[y] = d
	}
	for y, d := range v.Rule.Dates {
		dates[y] = d
	}
	v.Rule.Dates = dates
	return v
}

// NewService builds the service.
func NewService(client *ent.Client, log *zap.Logger) *Service {
	return &Service{client: client, log: log.Named("occasions")}
}

// Seed inserts catalogue occasions that do not exist yet. Existing rows are never changed, so a
// platform admin's edits (wording, dates, switched off) survive every deploy.
func (s *Service) Seed(ctx context.Context) error {
	var entries []catalogEntry
	if err := json.Unmarshal(catalogJSON, &entries); err != nil {
		return fmt.Errorf("parse occasion catalog: %w", err)
	}
	existing, err := s.client.Occasion.Query().Where(entoccasion.TenantIDIsNil()).Select(entoccasion.FieldKey).Strings(ctx)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, k := range existing {
		have[k] = true
	}
	if err := s.upgradeTemplates(ctx); err != nil {
		return err
	}
	if err := s.backfillTenantDefaults(ctx, entries); err != nil {
		return err
	}
	for _, e := range entries {
		if have[e.Key] {
			continue
		}
		if err := RuleFromMap(e.Rule).Validate(); err != nil {
			return fmt.Errorf("catalog %s: %w", e.Key, err)
		}
		meta := settingsToMap(Settings{Enabled: e.Enabled, Channels: e.Channels, WhatsAppTemplate: e.WhatsAppTemplate, Variants: e.Variants, TenantDefaultOn: &e.TenantDefaultOn})
		c := s.client.Occasion.Create().
			SetKey(e.Key).SetName(e.Name).SetCountry(e.Country).SetRule(e.Rule).
			SetLeadDays(orDefault(e.LeadDays, 14)).SetDurationDays(orDefault(e.DurationDays, 1)).
			SetSendOffsetDays(e.SendOffsetDays).SetMetadata(meta)
		if err := c.Exec(ctx); err != nil && !ent.IsConstraintError(err) {
			return fmt.Errorf("seed occasion %s: %w", e.Key, err)
		}
	}
	return nil
}

// supersededTemplates maps a WhatsApp template name Meta refused (or a retired wording) to its
// replacement. The v1 occasion templates ended on a variable ("...at {{2}}."), which Meta rejects
// (error 2388299), so they never existed on Meta; v2 ends with plain text.
//
// v3 (8 December 2026): Labour Day and Customer Service Week v2 assumed the reader runs a
// business ("keeps businesses going", "building your business with us"), wrong for a gift
// registry's guests or a cafe's diners. v3 reads right for every business type. Meta must approve
// v3 (the template sync submits it) before the next Labour Day.
//
// 1 January 2027 (owner): a greeting fits people with no premises too, so "opened early, closed
// late", "your seat is waiting" and "seeing you again" are gone (TestGreetingsFitEveryone).
var supersededTemplates = map[string]string{
	"occasion_customer_service_week_v1": "occasion_customer_service_week_v3",
	"occasion_customer_service_week_v2": "occasion_customer_service_week_v3",
	"occasion_new_year_v1":              "occasion_new_year_v4",
	"occasion_new_year_v2":              "occasion_new_year_v4",
	"occasion_new_year_v3":              "occasion_new_year_v4",
	"occasion_hospitality_new_year_v1":  "occasion_hospitality_new_year_v2",
	"occasion_business_new_year_v1":     "occasion_business_new_year_v2",

	"occasion_gift_registry_new_year_v1": "occasion_gift_registry_new_year_v2",

	"occasion_idd_v1":                   "occasion_idd_v2",
	"occasion_easter_v1":                "occasion_easter_v2",
	"occasion_labour_day_v1":            "occasion_labour_day_v3",
	"occasion_labour_day_v2":            "occasion_labour_day_v3",
	"occasion_national_day_v1":          "occasion_national_day_v3",
	"occasion_national_day_v2":          "occasion_national_day_v3",
	"occasion_christmas_v1":             "occasion_christmas_v4",
	"occasion_christmas_v2":             "occasion_christmas_v4",
	"occasion_christmas_v3":             "occasion_christmas_v4",
	// 28 December 2026: the distributors' new title (FBOTitle).
	"occasion_fbo_new_year_v1":              "occasion_fbo_new_year_v2",
	"occasion_fbo_christmas_v1":             "occasion_fbo_christmas_v2",
	"occasion_fbo_easter_v1":                "occasion_fbo_easter_v2",
	"occasion_fbo_idd_v1":                   "occasion_fbo_idd_v2",
	"occasion_fbo_labour_day_v1":            "occasion_fbo_labour_day_v2",
	"occasion_fbo_national_day_v1":          "occasion_fbo_national_day_v2",
	"occasion_fbo_customer_service_week_v1": "occasion_fbo_customer_service_week_v2",
	"occasion_fbo_birthday_v1":              "occasion_fbo_birthday_v2",
	"broadcast_fbo_update_v1":               "broadcast_fbo_update_v2",
}

// backfillTenantDefaults writes tenant_default_on onto existing catalogue rows that have never
// carried the key, so the catalogue's default reaches rows seeded before it existed. A row whose
// metadata already has the key (a platform admin switched it either way) is never touched.
func (s *Service) backfillTenantDefaults(ctx context.Context, entries []catalogEntry) error {
	want := map[string]bool{}
	for _, e := range entries {
		if e.TenantDefaultOn {
			want[e.Key] = true
		}
	}
	rows, err := s.client.Occasion.Query().Where(entoccasion.TenantIDIsNil()).All(ctx)
	if err != nil {
		return err
	}
	for _, o := range rows {
		if !want[o.Key] {
			continue
		}
		if _, set := o.Metadata["tenant_default_on"]; set {
			continue
		}
		meta := map[string]any{}
		for k, v := range o.Metadata {
			meta[k] = v
		}
		meta["tenant_default_on"] = true
		if err := s.client.Occasion.UpdateOneID(o.ID).SetMetadata(meta).Exec(ctx); err != nil {
			return fmt.Errorf("default occasion %s on for tenants: %w", o.Key, err)
		}
	}
	return nil
}

// ReplacementTemplate returns the template that replaces a superseded name.
func ReplacementTemplate(name string) (string, bool) {
	next, ok := supersededTemplates[name]
	return next, ok
}

// upgradeTemplates points occasions (catalogue and tenant rows) still naming a superseded
// WhatsApp template at its replacement. Only an exact old name is rewritten, so a sender's own
// choice is never touched; running it again changes nothing.
func (s *Service) upgradeTemplates(ctx context.Context) error {
	rows, err := s.client.Occasion.Query().All(ctx)
	if err != nil {
		return err
	}
	for _, o := range rows {
		old, _ := o.Metadata["whatsapp_template"].(string)
		next, ok := supersededTemplates[old]
		if !ok {
			continue
		}
		meta := map[string]any{}
		for k, v := range o.Metadata {
			meta[k] = v
		}
		meta["whatsapp_template"] = next
		if err := s.client.Occasion.UpdateOneID(o.ID).SetMetadata(meta).Exec(ctx); err != nil {
			return fmt.Errorf("upgrade occasion %s template: %w", o.Key, err)
		}
	}
	return nil
}

// List returns the occasions a sender sees, with each one's next date: the platform catalogue
// for the platform (tenantID nil); for a tenant, the catalogue merged with the tenant's own rows
// plus the tenant's custom occasions. Tenants see catalogue occasions switched off until they
// switch them on (their customers, their choice).
func (s *Service) List(ctx context.Context, tenantID *uuid.UUID, now time.Time, loc *time.Location) ([]View, error) {
	catalog, err := s.client.Occasion.Query().Where(entoccasion.TenantIDIsNil(), entoccasion.IsActive(true)).All(ctx)
	if err != nil {
		return nil, err
	}
	var own []*ent.Occasion
	if tenantID != nil {
		own, err = s.client.Occasion.Query().Where(entoccasion.TenantID(*tenantID)).All(ctx)
		if err != nil {
			return nil, err
		}
	}
	byKey := map[string]*ent.Occasion{}
	for _, o := range own {
		byKey[o.Key] = o
	}
	fill := s.gazettedFill(ctx, now)
	useCase := ""
	if tenantID != nil {
		useCase = s.TenantUseCase(ctx, *tenantID)
	}
	var out []View
	for _, c := range catalog {
		v := withGazetted(catalogView(c, tenantID != nil), fill)
		v.CatalogRowID = c.ID
		if tenantID != nil {
			on := v.Settings.DefaultOnForTenants() // the catalogue's Enabled is the platform's own send
			v.Settings.Enabled = on
			v.Settings.AutoSend = on
			v.Settings.TenantDefaultOn = nil
			catalogVariants := v.Settings.Variants
			var own Settings
			if o, ok := byKey[c.Key]; ok {
				own = settingsFromMap(o.Metadata)
				v.Settings = mergeSettings(v.Settings, own)
				v.Customised = true
				v.TenantRowID = o.ID
				delete(byKey, c.Key)
			}
			v.Settings.Variants = tailorVariants(catalogVariants, own.Variants, useCase, c.Key)
			v.Settings.WhatsAppTemplate = TemplateFor(useCase, v.Settings.WhatsAppTemplate)
		}
		out = append(out, withExpectedDate(withNextDate(v, now, loc), now, loc))
	}
	for _, o := range byKey { // the tenant's own occasions
		v := withGazetted(toView(o), fill)
		v.Custom = true
		v.TenantRowID = o.ID
		out = append(out, withNextDate(v, now, loc))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].NextDate == out[j].NextDate {
			return out[i].Name < out[j].Name
		}
		if out[i].NextDate == "" {
			return false
		}
		if out[j].NextDate == "" {
			return true
		}
		return out[i].NextDate < out[j].NextDate
	})
	return out, nil
}

// Get returns one occasion by key as the sender sees it.
func (s *Service) Get(ctx context.Context, tenantID *uuid.UUID, key string, now time.Time, loc *time.Location) (View, error) {
	list, err := s.List(ctx, tenantID, now, loc)
	if err != nil {
		return View{}, err
	}
	for _, v := range list {
		if v.Key == key {
			return v, nil
		}
	}
	return View{}, ErrNotFound
}

// ErrNotFound is returned for an unknown occasion key.
var ErrNotFound = errors.New("occasion not found")

// Update is a sender's change to an occasion. For the platform it edits the catalogue row; for a
// tenant it writes the tenant's own row (customising a catalogue occasion, or a custom one).
type Update struct {
	Name           *string
	Rule           map[string]any
	LeadDays       *int
	SendOffsetDays *int
	Settings       *Settings
}

// Save applies an update. A tenant may only change dates on its own custom occasions; catalogue
// dates are shared and owned by the platform.
func (s *Service) Save(ctx context.Context, tenantID *uuid.UUID, key string, u Update) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("key is required")
	}
	if u.Rule != nil {
		if err := RuleFromMap(u.Rule).Validate(); err != nil {
			return err
		}
	}
	if u.Settings != nil {
		if err := validateSettings(*u.Settings); err != nil {
			return err
		}
	}

	if tenantID == nil {
		row, err := s.client.Occasion.Query().Where(entoccasion.TenantIDIsNil(), entoccasion.Key(key)).Only(ctx)
		if ent.IsNotFound(err) {
			if u.Name == nil || u.Rule == nil {
				return ErrNotFound
			}
			c := s.client.Occasion.Create().SetKey(key).SetName(*u.Name).SetRule(u.Rule).SetCountry("")
			applyCreate(c, u)
			return c.Exec(ctx)
		}
		if err != nil {
			return err
		}
		return applyUpdate(row.Update(), row.Metadata, u).Exec(ctx)
	}

	catalogRow, cerr := s.client.Occasion.Query().Where(entoccasion.TenantIDIsNil(), entoccasion.Key(key)).Only(ctx)
	if cerr != nil && !ent.IsNotFound(cerr) {
		return cerr
	}
	fromCatalog := cerr == nil
	if fromCatalog && (u.Rule != nil || u.LeadDays != nil || u.SendOffsetDays != nil) {
		return errors.New("dates of shared occasions are set by the platform; add your own occasion to use another date")
	}
	row, err := s.client.Occasion.Query().Where(entoccasion.TenantID(*tenantID), entoccasion.Key(key)).Only(ctx)
	if ent.IsNotFound(err) {
		c := s.client.Occasion.Create().SetTenantID(*tenantID).SetKey(key)
		switch {
		case fromCatalog:
			c.SetName(catalogRow.Name).SetRule(catalogRow.Rule).SetCountry(catalogRow.Country).
				SetLeadDays(catalogRow.LeadDays).SetSendOffsetDays(catalogRow.SendOffsetDays).SetDurationDays(catalogRow.DurationDays)
		case u.Name != nil && u.Rule != nil:
			c.SetName(*u.Name).SetRule(u.Rule).SetCountry("")
		default:
			return errors.New("a new occasion needs a name and a date rule")
		}
		applyCreate(c, u)
		return c.Exec(ctx)
	}
	if err != nil {
		return err
	}
	return applyUpdate(row.Update(), row.Metadata, u).Exec(ctx)
}

// Delete removes a tenant's own row (a custom occasion, or its customisation of a catalogue one,
// which then reverts to the shared wording, switched off).
func (s *Service) Delete(ctx context.Context, tenantID uuid.UUID, key string) error {
	_, err := s.client.Occasion.Delete().Where(entoccasion.TenantID(tenantID), entoccasion.Key(key)).Exec(ctx)
	return err
}

// PickVariant chooses the wording for a year: it rotates through the variants by year so the
// same people never get last year's message again (with two or more variants).
func PickVariant(variants []Variant, year int) (Variant, int) {
	if len(variants) == 0 {
		return Variant{}, -1
	}
	i := year % len(variants)
	return variants[i], i
}

// Due is an occasion whose draft should exist now: its send date falls within lead days.
type Due struct {
	View     View
	TenantID *uuid.UUID
	Start    time.Time // occurrence start date
	SendOn   time.Time // the day it is sent
	Year     int
}

// DueSoon lists the enabled occasions of every sender whose send date is within their lead days
// of now. Rows are read in two queries (catalogue, then every tenant row), never per tenant.
func (s *Service) DueSoon(ctx context.Context, now time.Time, loc *time.Location) ([]Due, error) {
	catalog, err := s.client.Occasion.Query().Where(entoccasion.TenantIDIsNil(), entoccasion.IsActive(true)).All(ctx)
	if err != nil {
		return nil, err
	}
	tenantRows, err := s.client.Occasion.Query().Where(entoccasion.TenantIDNotNil(), entoccasion.IsActive(true)).All(ctx)
	if err != nil {
		return nil, err
	}
	catalogByKey := map[string]*ent.Occasion{}
	fill := s.gazettedFill(ctx, now)
	var out []Due
	add := func(v View, tenantID *uuid.UUID) {
		if !v.Settings.Enabled {
			return
		}
		v = withGazetted(v, fill)
		start, err := v.Rule.NextOccurrence(now.AddDate(0, 0, -v.SendOffsetDays), loc)
		if err != nil {
			return
		}
		sendOn := v.SendDate(start)
		today := time.Date(now.In(loc).Year(), now.In(loc).Month(), now.In(loc).Day(), 0, 0, 0, 0, loc)
		if sendOn.Before(today) || sendOn.After(today.AddDate(0, 0, v.LeadDays)) {
			return
		}
		year := start.Year()
		if v.Rule.Type == RuleDaily {
			year = DayKey(start)
		}
		out = append(out, Due{View: v, TenantID: tenantID, Start: start, SendOn: sendOn, Year: year})
	}
	for _, c := range catalog {
		catalogByKey[c.Key] = c
		add(catalogView(c, false), nil)
	}
	useCases := map[uuid.UUID]string{}
	for _, o := range tenantRows {
		v := toView(o)
		if c, ok := catalogByKey[o.Key]; ok {
			base := catalogView(c, true)
			general, own := base.Settings.Variants, v.Settings.Variants
			base.Settings = mergeSettings(Settings{Variants: base.Settings.Variants, Channels: base.Settings.Channels, WhatsAppTemplate: base.Settings.WhatsAppTemplate}, v.Settings)
			uc, seen := useCases[*o.TenantID]
			if !seen {
				uc = s.TenantUseCase(ctx, *o.TenantID)
				useCases[*o.TenantID] = uc
			}
			base.Settings.Variants = tailorVariants(general, own, uc, o.Key)
			base.Settings.WhatsAppTemplate = TemplateFor(uc, base.Settings.WhatsAppTemplate)
			// Keep the catalogue id: a tenant's customised occasion is the same occasion, and the
			// one-broadcast-per-occasion-year guard keys on it. Using the tenant row's id here (as
			// List and DraftNow do not) let the planner and "Prepare this year's" make two drafts.
			v = base
		}
		tid := *o.TenantID
		add(v, &tid)
	}
	// Inherited defaults: catalogue occasions marked tenant_default_on reach every active tenant
	// that has no row of its own for them. Only occasions due now are expanded, so the work is
	// (due occasions x tenants), a handful of rows a day.
	var dueDefaults []*ent.Occasion
	for _, c := range catalog {
		cv := toView(c)
		if !cv.Settings.DefaultOnForTenants() {
			continue
		}
		cv.Settings.Enabled = true // probe the date only; the platform's own switch is separate
		before := len(out)
		add(cv, nil)
		if len(out) > before {
			out = out[:before]
			dueDefaults = append(dueDefaults, c)
		}
	}
	if len(dueDefaults) == 0 {
		return out, nil
	}
	has := map[string]bool{}
	for _, o := range tenantRows {
		has[o.TenantID.String()+"/"+o.Key] = true
	}
	tenants, err := s.client.Tenant.Query().Where(enttenant.Status("active")).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range tenants {
		for _, c := range dueDefaults {
			if has[t.ID.String()+"/"+c.Key] {
				continue
			}
			v := catalogView(c, true)
			v.Settings.Enabled = true
			v.Settings.AutoSend = true
			v.Settings.TenantDefaultOn = nil
			uc := ""
			if t.UseCase != nil {
				uc = *t.UseCase
			}
			v.Settings.Variants = tailorVariants(v.Settings.Variants, nil, uc, c.Key)
			v.Settings.WhatsAppTemplate = TemplateFor(uc, v.Settings.WhatsAppTemplate)
			tid := t.ID
			add(v, &tid)
		}
	}
	return out, nil
}

func withNextDate(v View, now time.Time, loc *time.Location) View {
	start, err := v.Rule.NextOccurrence(now.AddDate(0, 0, -v.SendOffsetDays), loc)
	if err != nil {
		v.NeedsDate = v.Rule.Type == RuleExplicit
		return v
	}
	v.NextDate = start.Format("2006-01-02")
	return v
}

func toView(o *ent.Occasion) View {
	return View{
		ID: o.ID, Key: o.Key, Name: o.Name, Country: o.Country, Rule: RuleFromMap(o.Rule),
		DurationDays: o.DurationDays, LeadDays: o.LeadDays, SendOffsetDays: o.SendOffsetDays,
		Settings: settingsFromMap(o.Metadata),
	}
}

// catalogView is a catalogue row as the platform uses it for its own greeting (tenant false) or as
// tenants inherit it: the wording it stands for (baseVariants) and the matching WhatsApp template.
func catalogView(o *ent.Occasion, tenant bool) View {
	v := toView(o)
	v.Settings.Variants = baseVariants(o.Key, v.Settings.Variants, tenant)
	if tenant {
		v.Settings.WhatsAppTemplate = generalTemplate(v.Settings.WhatsAppTemplate)
	} else {
		v.Settings.WhatsAppTemplate = TemplateFor(PlatformProfile, v.Settings.WhatsAppTemplate)
	}
	return v
}

func mergeSettings(base, own Settings) Settings {
	out := base
	out.Enabled = own.Enabled
	out.AutoSend = own.AutoSend
	if len(own.Channels) > 0 {
		out.Channels = own.Channels
	}
	if own.Audience != "" {
		out.Audience = own.Audience
	}
	if own.SegmentID != "" {
		out.SegmentID = own.SegmentID
	}
	if len(own.ContactTypes) > 0 {
		out.ContactTypes = own.ContactTypes
	}
	if own.SendTime != "" {
		out.SendTime = own.SendTime
	}
	if len(own.Variants) > 0 {
		out.Variants = own.Variants
	}
	return out
}

func settingsFromMap(m map[string]any) Settings {
	var s Settings
	if len(m) == 0 {
		return s
	}
	b, _ := json.Marshal(m)
	_ = json.Unmarshal(b, &s)
	return s
}

func settingsToMap(s Settings) map[string]any {
	b, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

var validChannels = map[string]bool{"email": true, "sms": true, "whatsapp": true, "push": true, "in_app": true}

// validContactTypes are MarketFlow's contact types a greeting may go to.
var validContactTypes = map[string]bool{"customer": true, "prospect": true, "recruit": true, "downline": true}

func validateSettings(s Settings) error {
	for _, t := range s.ContactTypes {
		if !validContactTypes[t] {
			return fmt.Errorf("unknown contact type %q", t)
		}
	}
	for _, c := range s.Channels {
		if !validChannels[c] {
			return fmt.Errorf("unknown channel %q", c)
		}
	}
	if s.SendTime != "" {
		if _, err := time.Parse("15:04", s.SendTime); err != nil {
			return errors.New("send_time must be HH:MM")
		}
	}
	for i, v := range s.Variants {
		if strings.TrimSpace(v.Body) == "" {
			return fmt.Errorf("wording %d has no message", i+1)
		}
	}
	return nil
}

func applyCreate(c *ent.OccasionCreate, u Update) {
	if u.LeadDays != nil {
		c.SetLeadDays(*u.LeadDays)
	}
	if u.SendOffsetDays != nil {
		c.SetSendOffsetDays(*u.SendOffsetDays)
	}
	if u.Settings != nil {
		c.SetMetadata(settingsToMap(*u.Settings))
	}
}

func applyUpdate(up *ent.OccasionUpdateOne, current map[string]any, u Update) *ent.OccasionUpdateOne {
	if u.Name != nil {
		up.SetName(*u.Name)
	}
	if u.Rule != nil {
		up.SetRule(u.Rule)
	}
	if u.LeadDays != nil {
		up.SetLeadDays(*u.LeadDays)
	}
	if u.SendOffsetDays != nil {
		up.SetSendOffsetDays(*u.SendOffsetDays)
	}
	if u.Settings != nil {
		merged := map[string]any{}
		for k, v := range current {
			merged[k] = v
		}
		// Settings arrive whole, and an empty choice is left out of them: clear the audience
		// choices first, so "everyone again" is stored instead of keeping the old segment.
		delete(merged, "segment_id")
		delete(merged, "contact_types")
		for k, v := range settingsToMap(*u.Settings) {
			merged[k] = v
		}
		up.SetMetadata(merged)
	}
	return up
}

func orDefault(v, d int) int {
	if v == 0 {
		return d
	}
	return v
}

package occasions

import (
	"context"
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
)

// Occasion wording per business type (owner, 7 December 2026: a holiday greeting must read right
// for the tenant's own customers; Hadia's guests are not business owners). Keys are auth-api's
// tenant use_case values, then occasion keys. A business type or occasion missing here keeps the
// catalogue wording. WhatsApp sends approved templates, so its wording is chosen by TemplateFor.
//
//go:embed profiles.json
var profilesJSON []byte

// How a Forever distributor is introduced, in place of {sender_title} in profiles.json (owner,
// 28 December 2026). "Authorised" is what their agreement with Forever makes them; "certified"
// would claim a certificate nobody has shown us. The WhatsApp templates carry FBOTitle as fixed
// text, so a change here needs new template names too (TestFBOTemplatesCarryTheTitle).
const (
	FBOTitle       = "your authorised Forever Living Products distributor and wellness coach"
	fboTitleSMS    = "your Forever Living distributor and wellness coach" // keeps a greeting to one SMS
	formerFBOTitle = "your Forever Business Owner"
)

// PlatformProfile is the business type of the platform's own greetings to the businesses it
// serves, in profiles.json and businessTemplates. No tenant has it.
const PlatformProfile = "platform"

// loadProfiles is profiles.json with the distributors' title filled in.
var loadProfiles = sync.OnceValue(func() map[string]map[string][]Variant {
	profiles := map[string]map[string][]Variant{}
	_ = json.Unmarshal(profilesJSON, &profiles) // checked by TestProfilesParse
	for _, vs := range profiles["fbo"] {
		fillTitle(vs)
	}
	return profiles
})

func fillTitle(vs []Variant) {
	for i := range vs {
		vs[i].Body = strings.ReplaceAll(vs[i].Body, "{sender_title}", FBOTitle)
		vs[i].SMS = strings.ReplaceAll(vs[i].SMS, "{sender_title}", fboTitleSMS)
	}
}

// catalogWording is the general wording in catalog.json by occasion. The database's catalogue rows
// were seeded once and may hold an older one (baseVariants).
var catalogWording = sync.OnceValue(func() map[string][]Variant {
	var entries []catalogEntry
	_ = json.Unmarshal(catalogJSON, &entries) // checked by TestProfilesParse
	out := map[string][]Variant{}
	for _, e := range entries {
		out[e.Key] = e.Variants
	}
	return out
})

// retired.json keeps every list of wording supplied before and since rewritten, by occasion. When
// you reword an occasion in catalog.json or profiles.json, move the list it had there: that is how
// a sender's saved copy of it is told from words the sender wrote.
//
//go:embed retired.json
var retiredJSON []byte

// suppliedWording is every list of wording we supply or ever supplied, by occasion.
var suppliedWording = sync.OnceValue(func() map[string][][]Variant {
	out := map[string][][]Variant{}
	_ = json.Unmarshal(retiredJSON, &out) // checked by TestRetiredWordingParses
	for _, lists := range out {
		for _, vs := range lists {
			fillTitle(vs)
		}
	}
	for key, vs := range catalogWording() {
		out[key] = append(out[key], vs)
	}
	for _, byKey := range loadProfiles() {
		for key, vs := range byKey {
			out[key] = append(out[key], vs)
		}
	}
	return out
})

// SuppliedNow is the wording senders get today: the general wording by occasion, and each business
// type's (PlatformProfile included) by occasion.
func SuppliedNow() (general map[string][]Variant, byType map[string]map[string][]Variant) {
	return catalogWording(), loadProfiles()
}

// supplied reports whether vs is a whole list of wording as we supplied it, now or before. Saving
// an occasion stores the wording the sender was shown, so such a list was never typed by anyone.
func supplied(key string, vs []Variant) bool {
	return slices.ContainsFunc(suppliedWording()[key], func(l []Variant) bool { return slices.Equal(l, vs) })
}

// baseVariants is the wording a catalogue row stands for. A row nobody reworded follows the files,
// so new wording reaches rows seeded long ago: the platform's own greeting takes PlatformProfile,
// tenants the general wording. A platform admin's own words stay, and tenants inherit them, without
// the platform's greeting to businesses when it was saved alongside.
func baseVariants(key string, stored []Variant, tenant bool) []Variant {
	general, platform := catalogWording()[key], ProfileVariants(PlatformProfile, key)
	untouched := len(stored) == 0 || supplied(key, stored)
	switch {
	case untouched && !tenant && len(platform) > 0:
		return platform
	case untouched && len(general) > 0:
		return general
	case untouched || !tenant:
		return stored
	}
	kept := make([]Variant, 0, len(stored))
	for _, v := range stored {
		if !slices.Contains(platform, v) {
			kept = append(kept, v)
		}
	}
	return kept
}

// ProfileVariants is the wording for one occasion and business type, nil when there is none.
func ProfileVariants(useCase, key string) []Variant {
	return loadProfiles()[strings.ToLower(strings.TrimSpace(useCase))][key]
}

// tailorVariants picks a tenant's wording for a catalogue occasion: the tenant's own words when it
// wrote some, else its business type's words, else the catalogue's. A saved copy of the catalogue's
// or of any wording we supplied counts as untouched.
func tailorVariants(catalog, own []Variant, useCase, key string) []Variant {
	if len(own) > 0 && !slices.Equal(own, catalog) && !supplied(key, own) {
		return own
	}
	if pv := ProfileVariants(useCase, key); len(pv) > 0 {
		return pv
	}
	return catalog
}

// businessTemplates are the WhatsApp templates written for one business type, by the general
// template each stands in for (same values in the same order). A Forever distributor is one
// person selling another company's brand, so theirs name the person (owner, 28 December 2026).
var businessTemplates = map[string]map[string]string{
	// 31 December 2026: a New Year greeting in the words of each trade, as the emails have.
	"hospitality":   {"occasion_new_year_v4": "occasion_hospitality_new_year_v2"},
	"retail":        {"occasion_new_year_v4": "occasion_retail_new_year_v1"},
	"gift_registry": {"occasion_new_year_v4": "occasion_gift_registry_new_year_v1"},
	PlatformProfile: {"occasion_new_year_v4": "occasion_business_new_year_v2"},
	"fbo": {
		"occasion_new_year_v4":              "occasion_fbo_new_year_v2",
		"occasion_christmas_v4":             "occasion_fbo_christmas_v2",
		"occasion_easter_v2":                "occasion_fbo_easter_v2",
		"occasion_idd_v2":                   "occasion_fbo_idd_v2",
		"occasion_labour_day_v3":            "occasion_fbo_labour_day_v2",
		"occasion_national_day_v3":          "occasion_fbo_national_day_v2",
		"occasion_customer_service_week_v3": "occasion_fbo_customer_service_week_v2",
		"occasion_birthday_v1":              "occasion_fbo_birthday_v2",
		"broadcast_update_v1":               "broadcast_fbo_update_v2",
	},
}

// TemplateFor is the template a business of this type sends in place of name, or name itself.
func TemplateFor(useCase, name string) string {
	if own, ok := businessTemplates[strings.ToLower(strings.TrimSpace(useCase))][name]; ok {
		return own
	}
	return name
}

// generalTemplate undoes TemplateFor for the platform's own templates: a platform admin saving the
// occasion stores the one shown, and tenants must not inherit a greeting written to businesses.
func generalTemplate(name string) string {
	for general, own := range businessTemplates[PlatformProfile] {
		if own == name {
			return general
		}
	}
	return name
}

// TemplateOffered reports whether a business of this type may choose the template: not a replaced
// one, one written for another type, nor one its own type has a version of.
func TemplateOffered(useCase, name string) bool {
	if _, replaced := ReplacementTemplate(name); replaced || TemplateFor(useCase, name) != name {
		return false
	}
	for uc, own := range businessTemplates {
		if strings.EqualFold(uc, strings.TrimSpace(useCase)) {
			continue
		}
		for _, t := range own {
			if t == name {
				return false
			}
		}
	}
	return true
}

// IsStockWording reports whether body is an occasion's supplied wording, now or before (the platform
// catalogue's or a business type's), rather than something a person wrote. Wording supplied before
// the distributors' title changed counts.
func IsStockWording(catalog []Variant, key, body string) bool {
	renamed := strings.ReplaceAll(body, formerFBOTitle, FBOTitle)
	same := func(v Variant) bool { return v.Body == body || v.Body == renamed }
	return slices.ContainsFunc(catalog, same) ||
		slices.ContainsFunc(suppliedWording()[key], func(l []Variant) bool { return slices.ContainsFunc(l, same) })
}

// TenantUseCase is the tenant's business type as synced from auth-api, "" when unknown.
func (s *Service) TenantUseCase(ctx context.Context, id uuid.UUID) string {
	t, err := s.client.Tenant.Get(ctx, id)
	if err != nil || t.UseCase == nil {
		return ""
	}
	return *t.UseCase
}

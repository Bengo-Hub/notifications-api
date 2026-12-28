package occasions

import (
	"context"
	_ "embed"
	"encoding/json"
	"reflect"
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

var (
	profilesOnce sync.Once
	profiles     map[string]map[string][]Variant
)

// How a Forever distributor is introduced, in place of {sender_title} in profiles.json (owner,
// 28 December 2026). "Authorised" is what their agreement with Forever makes them; "certified"
// would claim a certificate nobody has shown us. The WhatsApp templates carry FBOTitle as fixed
// text, so a change here needs new template names too (TestFBOTemplatesCarryTheTitle).
const (
	FBOTitle       = "your authorised Forever Living Products distributor and wellness coach"
	fboTitleSMS    = "your Forever Living distributor and wellness coach" // keeps a greeting to one SMS
	formerFBOTitle = "your Forever Business Owner"
)

func loadProfiles() map[string]map[string][]Variant {
	profilesOnce.Do(func() {
		profiles = map[string]map[string][]Variant{}
		_ = json.Unmarshal(profilesJSON, &profiles) // checked by TestProfilesParse
		for _, vs := range profiles["fbo"] {
			for i := range vs {
				vs[i].Body = strings.ReplaceAll(vs[i].Body, "{sender_title}", FBOTitle)
				vs[i].SMS = strings.ReplaceAll(vs[i].SMS, "{sender_title}", fboTitleSMS)
			}
		}
	})
	return profiles
}

// ProfileVariants is the wording for one occasion and business type, nil when there is none.
func ProfileVariants(useCase, key string) []Variant {
	return loadProfiles()[strings.ToLower(strings.TrimSpace(useCase))][key]
}

// tailorVariants picks a tenant's wording for a catalogue occasion: the tenant's own words when it
// wrote some, else its business type's words, else the catalogue's. Variants equal to the
// catalogue's count as untouched, since saving an occasion stores the wording the sender was shown.
func tailorVariants(catalog, own []Variant, useCase, key string) []Variant {
	if len(own) > 0 && !reflect.DeepEqual(own, catalog) {
		return own
	}
	if pv := ProfileVariants(useCase, key); len(pv) > 0 {
		return pv
	}
	if len(own) > 0 {
		return own
	}
	return catalog
}

// businessTemplates are the WhatsApp templates written for one business type, by the general
// template each stands in for (same values in the same order). A Forever distributor is one
// person selling another company's brand, so theirs name the person (owner, 28 December 2026).
var businessTemplates = map[string]map[string]string{
	"fbo": {
		"occasion_new_year_v3":              "occasion_fbo_new_year_v2",
		"occasion_christmas_v3":             "occasion_fbo_christmas_v2",
		"occasion_easter_v2":                "occasion_fbo_easter_v2",
		"occasion_idd_v2":                   "occasion_fbo_idd_v2",
		"occasion_labour_day_v3":            "occasion_fbo_labour_day_v2",
		"occasion_national_day_v2":          "occasion_fbo_national_day_v2",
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

// IsStockWording reports whether body is an occasion's supplied wording (the platform catalogue's
// or a business type's), rather than something a person wrote. Wording supplied before the
// distributors' title changed counts.
func IsStockWording(catalog []Variant, key, body string) bool {
	body = strings.ReplaceAll(body, formerFBOTitle, FBOTitle)
	lists := [][]Variant{catalog}
	for _, byKey := range loadProfiles() {
		lists = append(lists, byKey[key])
	}
	for _, vs := range lists {
		for _, v := range vs {
			if v.Body == body {
				return true
			}
		}
	}
	return false
}

// TenantUseCase is the tenant's business type as synced from auth-api, "" when unknown.
func (s *Service) TenantUseCase(ctx context.Context, id uuid.UUID) string {
	t, err := s.client.Tenant.Get(ctx, id)
	if err != nil || t.UseCase == nil {
		return ""
	}
	return *t.UseCase
}

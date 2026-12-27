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

func loadProfiles() map[string]map[string][]Variant {
	profilesOnce.Do(func() {
		profiles = map[string]map[string][]Variant{}
		_ = json.Unmarshal(profilesJSON, &profiles) // checked by TestProfilesParse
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
// template each stands in for (same values in the same order). A Forever Business Owner is one
// person selling another company's brand, so theirs name the person (owner, 28 December 2026).
var businessTemplates = map[string]map[string]string{
	"fbo": {
		"occasion_new_year_v3":              "occasion_fbo_new_year_v1",
		"occasion_christmas_v3":             "occasion_fbo_christmas_v1",
		"occasion_easter_v2":                "occasion_fbo_easter_v1",
		"occasion_idd_v2":                   "occasion_fbo_idd_v1",
		"occasion_labour_day_v3":            "occasion_fbo_labour_day_v1",
		"occasion_national_day_v2":          "occasion_fbo_national_day_v1",
		"occasion_customer_service_week_v3": "occasion_fbo_customer_service_week_v1",
		"occasion_birthday_v1":              "occasion_fbo_birthday_v1",
		"broadcast_update_v1":               "broadcast_fbo_update_v1",
	},
}

// TemplateFor is the template a business of this type sends in place of name, or name itself.
func TemplateFor(useCase, name string) string {
	if own, ok := businessTemplates[strings.ToLower(strings.TrimSpace(useCase))][name]; ok {
		return own
	}
	return name
}

// TemplateOffered reports whether a business of this type may choose the template: not one written
// for another type, nor one its own type has a version of.
func TemplateOffered(useCase, name string) bool {
	if TemplateFor(useCase, name) != name {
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
// or a business type's), rather than something a person wrote.
func IsStockWording(catalog []Variant, key, body string) bool {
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

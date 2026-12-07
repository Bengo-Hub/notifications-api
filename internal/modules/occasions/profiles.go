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
// catalogue wording. Only the email and SMS text change: WhatsApp sends the approved template.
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

// tenantUseCase is the tenant's business type as synced from auth-api, "" when unknown.
func (s *Service) tenantUseCase(ctx context.Context, id uuid.UUID) string {
	t, err := s.client.Tenant.Get(ctx, id)
	if err != nil || t.UseCase == nil {
		return ""
	}
	return *t.UseCase
}

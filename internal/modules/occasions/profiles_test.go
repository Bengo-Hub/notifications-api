package occasions

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every profile occasion exists in the catalogue, every variant is complete, and the text uses
// only the placeholders the drafter fills.
func TestProfilesParse(t *testing.T) {
	var p map[string]map[string][]Variant
	if err := json.Unmarshal(profilesJSON, &p); err != nil {
		t.Fatalf("profiles.json: %v", err)
	}
	var catalog []struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(catalogJSON, &catalog); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, c := range catalog {
		keys[c.Key] = true
	}
	for uc, occ := range p {
		allowed := strings.NewReplacer("{first_name}", "", "{sender_name}", "", "{year}", "")
		if uc == "fbo" { // the only type with a title of its own
			allowed = strings.NewReplacer("{first_name}", "", "{sender_name}", "", "{year}", "", "{sender_title}", "")
		}
		for key, vs := range occ {
			if !keys[key] {
				t.Errorf("%s/%s: not a catalogue occasion", uc, key)
			}
			if len(vs) == 0 {
				t.Errorf("%s/%s: no variants", uc, key)
			}
			for i, v := range vs {
				if v.Subject == "" || v.Body == "" || v.SMS == "" {
					t.Errorf("%s/%s[%d]: subject, body and sms are all needed", uc, key, i)
				}
				for _, s := range []string{v.Subject, v.Body, v.SMS} {
					if rest := allowed.Replace(s); strings.ContainsAny(rest, "{}") {
						t.Errorf("%s/%s[%d]: unknown placeholder in %q", uc, key, i, s)
					}
					if strings.Contains(s, "—") {
						t.Errorf("%s/%s[%d]: em dash in %q", uc, key, i, s)
					}
				}
			}
		}
	}
	if len(ProfileVariants("gift_registry", "jamhuri_day")) == 0 || len(ProfileVariants("Hospitality", "christmas")) == 0 {
		t.Fatal("gift_registry and hospitality wording must load")
	}
}

func TestTailorVariants(t *testing.T) {
	catalog := []Variant{{Subject: "s", Body: "building your business", SMS: "x"}}
	own := []Variant{{Subject: "mine", Body: "my words", SMS: "y"}}
	gift := ProfileVariants("gift_registry", "christmas")

	if got := tailorVariants(catalog, nil, "gift_registry", "christmas"); got[0].Body != gift[0].Body {
		t.Fatal("an untouched gift registry tenant gets the gift registry wording")
	}
	if got := tailorVariants(catalog, catalog, "gift_registry", "christmas"); got[0].Body != gift[0].Body {
		t.Fatal("a saved copy of the catalogue wording counts as untouched")
	}
	if got := tailorVariants(catalog, own, "gift_registry", "christmas"); got[0].Body != "my words" {
		t.Fatal("a tenant's own words always win")
	}
	if got := tailorVariants(catalog, nil, "axle_load_enforcement", "christmas"); got[0].Body != catalog[0].Body {
		t.Fatal("a business type with no wording keeps the catalogue")
	}
	if got := tailorVariants(catalog, nil, "", "christmas"); got[0].Body != catalog[0].Body {
		t.Fatal("an unknown business type keeps the catalogue")
	}
}

// retired.json holds whole lists for catalogue occasions, none of them still supplied.
func TestRetiredWordingParses(t *testing.T) {
	var retired map[string][][]Variant
	if err := json.Unmarshal(retiredJSON, &retired); err != nil {
		t.Fatalf("retired.json: %v", err)
	}
	for key, lists := range retired {
		if len(catalogWording()[key]) == 0 {
			t.Errorf("%s: not a catalogue occasion", key)
		}
		for i, vs := range lists {
			if len(vs) == 0 || slices.Equal(vs, catalogWording()[key]) {
				t.Errorf("%s[%d]: empty, or still the catalogue's wording", key, i)
			}
			for uc := range loadProfiles() {
				if slices.Equal(vs, ProfileVariants(uc, key)) {
					t.Errorf("%s[%d]: still the wording of %s", key, i, uc)
				}
			}
		}
	}
}

// Saving an occasion stores the wording shown, so a tenant that saved last month holds a copy of
// wording since rewritten. It gets the new words; one typed line makes the list the tenant's own.
func TestSavedCopyOfEarlierWordingIsUntouched(t *testing.T) {
	general := catalogWording()["new_year"]
	old := []Variant{{Subject: "Happy New Year from {sender_name}",
		Body: "Dear {first_name}, happy New Year. Thank you for every meal, drink and evening you shared with us. We look forward to hosting you again in {year}."}}
	for _, l := range suppliedWording()["new_year"] {
		if l[0].Body == old[0].Body {
			old = l
		}
	}
	want := ProfileVariants("hospitality", "new_year")
	if got := tailorVariants(general, old, "hospitality", "new_year"); !slices.Equal(got, want) {
		t.Fatalf("a saved copy of earlier wording was kept: %+v", got)
	}
	if got := tailorVariants(general, old, "", "new_year"); !slices.Equal(got, general) {
		t.Fatalf("without a business type the saved copy gives the general wording: %+v", got)
	}
	typed := slices.Clone(old)
	typed[0].SMS = "See you soon, {first_name}!"
	if got := tailorVariants(general, typed, "hospitality", "new_year"); !slices.Equal(got, typed) {
		t.Fatalf("typed words were replaced: %+v", got)
	}
}

// The platform greets businesses in its own words, and tenants never inherit those, even after a
// platform admin saved the occasion with them shown.
func TestPlatformWordingStaysThePlatforms(t *testing.T) {
	platform, general := ProfileVariants(PlatformProfile, "new_year"), catalogWording()["new_year"]
	for name, stored := range map[string][]Variant{"new row": nil, "seeded": general, "saved as shown": platform} {
		if got := baseVariants("new_year", stored, false); !slices.Equal(got, platform) {
			t.Errorf("%s: the platform sends %+v", name, got)
		}
		if got := baseVariants("new_year", stored, true); !slices.Equal(got, general) {
			t.Errorf("%s: tenants inherit %+v", name, got)
		}
	}
	mine := Variant{Subject: "s", Body: "An admin's own words, {first_name}.", SMS: "x"}
	edited := append(slices.Clone(platform), mine)
	if got := baseVariants("new_year", edited, false); !slices.Equal(got, edited) {
		t.Errorf("the admin's list changed: %+v", got)
	}
	if got := baseVariants("new_year", edited, true); !slices.Equal(got, []Variant{mine}) {
		t.Errorf("tenants inherit the greeting to businesses: %+v", got)
	}
	if got := generalTemplate(TemplateFor(PlatformProfile, "occasion_new_year_v3")); got != "occasion_new_year_v3" {
		t.Errorf("tenants inherit %s", got)
	}
}

// A New Year SMS with its opt-out line is one SMS (160 GSM characters) even for long names.
func TestNewYearSMSIsOneMessage(t *testing.T) {
	names := strings.NewReplacer("{first_name}", "Alexandria", "{sender_name}", "THE URBAN LOFT CAFE LIMITED", "{year}", "2027")
	lists := map[string][]Variant{"catalogue": catalogWording()["new_year"]}
	for uc := range loadProfiles() {
		if uc != "fbo" { // one person's name, checked in TestFBOWordingIsOnePersonsVoice
			lists[uc] = ProfileVariants(uc, "new_year")
		}
	}
	for uc, vs := range lists {
		for i, v := range vs {
			s := names.Replace(v.SMS) + "\nReply STOP to opt out"
			if len(s) > 160 || strings.ContainsFunc(s, func(r rune) bool { return r > 126 }) {
				t.Errorf("%s[%d]: %d bytes, more than one plain SMS: %q", uc, i, len(s), s)
			}
		}
	}
}

// A Forever distributor is one person: every greeting names them with their title, none speaks for
// a team, and an SMS with its opt-out line is one SMS even for long names.
func TestFBOWordingIsOnePersonsVoice(t *testing.T) {
	names := strings.NewReplacer("{first_name}", "Alexandria", "{sender_name}", "Christopher Kamau Jr", "{year}", "2027")
	var catalog []struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(catalogJSON, &catalog); err != nil {
		t.Fatal(err)
	}
	team := regexp.MustCompile(`(?i)\b(we|us|our|team)\b`)
	for _, c := range catalog {
		vs := ProfileVariants("fbo", c.Key)
		if len(vs) == 0 {
			t.Errorf("%s: no fbo wording", c.Key)
		}
		for i, v := range vs {
			if n := len(names.Replace(v.SMS) + "\nReply STOP to opt out"); n > 160 {
				t.Errorf("%s[%d] is %d characters, over one SMS: %q", c.Key, i, n, v.SMS)
			}
			if old := strings.ReplaceAll(v.Body, FBOTitle, formerFBOTitle); !IsStockWording(nil, c.Key, old) {
				t.Errorf("%s[%d] with the former title must still count as supplied wording", c.Key, i)
			}
			for s, title := range map[string]string{v.Body: FBOTitle, v.SMS: fboTitleSMS} {
				if !strings.Contains(s, "{sender_name}, "+title) {
					t.Errorf("%s[%d] does not say who is writing: %q", c.Key, i, s)
				}
				if w := team.FindString(strings.ReplaceAll(s, "carries all of us", "")); w != "" {
					t.Errorf("%s[%d] speaks for a team (%q): %q", c.Key, i, w, s)
				}
			}
		}
	}
}

func TestTemplateForAndOffered(t *testing.T) {
	if got := TemplateFor("FBO", "occasion_new_year_v3"); got != "occasion_fbo_new_year_v2" {
		t.Fatalf("fbo new year = %s", got)
	}
	if got := TemplateFor("retail", "occasion_new_year_v3"); got != "occasion_retail_new_year_v1" {
		t.Fatalf("retail new year = %s", got)
	}
	if got := TemplateFor("library", "occasion_new_year_v3"); got != "occasion_new_year_v3" {
		t.Fatalf("a type without its own template: %s", got)
	}
	if got := TemplateFor("fbo", ""); got != "" {
		t.Fatalf("no template stays none, got %s", got)
	}
	for _, c := range []struct {
		useCase, name string
		want          bool
	}{
		{"fbo", "broadcast_fbo_update_v2", true},
		{"fbo", "broadcast_fbo_update_v1", false},
		{"fbo", "broadcast_update_v1", false},
		{"fbo", "broadcast_service_notice_v1", true},
		{"retail", "broadcast_fbo_update_v1", false},
		{"retail", "broadcast_fbo_update_v2", false},
		{"retail", "broadcast_update_v1", true},
		{"retail", "occasion_new_year_v2", false},
		{"", "broadcast_fbo_update_v2", false},
		{"", "occasion_new_year_v3", true},
		{"retail", "occasion_retail_new_year_v1", true},
		{"retail", "occasion_business_new_year_v1", false},
		{PlatformProfile, "occasion_business_new_year_v1", true},
		{PlatformProfile, "occasion_new_year_v3", false},
	} {
		if got := TemplateOffered(c.useCase, c.name); got != c.want {
			t.Errorf("%s offered %s = %v", c.useCase, c.name, got)
		}
	}
}

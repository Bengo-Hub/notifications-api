package occasions

import (
	"encoding/json"
	"regexp"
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
	if got := TemplateFor("retail", "occasion_new_year_v3"); got != "occasion_new_year_v3" {
		t.Fatalf("retail new year = %s", got)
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
	} {
		if got := TemplateOffered(c.useCase, c.name); got != c.want {
			t.Errorf("%s offered %s = %v", c.useCase, c.name, got)
		}
	}
}

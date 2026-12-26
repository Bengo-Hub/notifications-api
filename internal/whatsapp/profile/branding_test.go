package profile

import (
	"testing"

	cache "github.com/Bengo-Hub/cache"
)

// Branding comes from auth-api's tenant record: name, logo, contact email and website are fields,
// the tagline, description and address are tenant metadata.
func TestBrandingFromDetails(t *testing.T) {
	b := brandingFromDetails(cache.TenantDetails{
		Name: "Hadia", LogoURL: "https://cdn.example/hadia.png", ContactEmail: "hello@hadia.example", Website: "hadia.example",
		Metadata: map[string]any{"tagline": " Fresh food, fast ", "description": "Home cooked meals", "address": "Moi Ave, Nairobi", "other": 3},
	})
	want := Branding{Name: "Hadia", About: "Fresh food, fast", Description: "Home cooked meals", Address: "Moi Ave, Nairobi",
		Email: "hello@hadia.example", Website: "hadia.example", LogoURL: "https://cdn.example/hadia.png"}
	if b != want {
		t.Fatalf("got %+v\nwant %+v", b, want)
	}
}

func TestBrandingFromDetailsIgnoresNonStringMetadata(t *testing.T) {
	b := brandingFromDetails(cache.TenantDetails{Name: "X", Metadata: map[string]any{"tagline": 5, "address": map[string]any{"city": "Nairobi"}}})
	if b.About != "" || b.Address != "" {
		t.Fatalf("got %+v", b)
	}
}

// An outlet that sends as itself never shows the business's logo, email or website on its number,
// though auth fills the gaps in its brand with them. A branch keeps the business's details.
func TestBrandingForOutlet(t *testing.T) {
	loft := Branding{Name: "Urban Loft", About: "Coffee", Description: "Cafe", Address: "Busia", Email: "hi@loft.example",
		Website: "https://loft.example", LogoURL: "https://cdn.example/loft.png"}
	filled := cache.OutletBranding{Name: "The Nook", Email: "hi@loft.example", Website: "https://loft.example/", LogoURL: "https://cdn.example/loft.png"}

	own := filled
	own.Sender = cache.OutletSenderOwn
	if b := brandingForOutlet(loft, own); b != (Branding{Name: "The Nook"}) {
		t.Fatalf("own outlet = %+v", b)
	}
	own.LogoURL, own.Email = "https://cdn.example/nook.png", "stay@nook.example"
	if b := brandingForOutlet(loft, own); b != (Branding{Name: "The Nook", Email: "stay@nook.example", LogoURL: "https://cdn.example/nook.png"}) {
		t.Fatalf("own outlet with its own brand = %+v", b)
	}
	want := loft
	want.Name, want.Website = "The Nook", "https://loft.example/"
	if b := brandingForOutlet(loft, filled); b != want {
		t.Fatalf("branch = %+v", b)
	}
}

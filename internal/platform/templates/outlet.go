package templates

import cache "github.com/Bengo-Hub/cache"

// FromOutlet is an outlet's effective brand (auth's public outlet list through the shared cache)
// in the renderer's shape. Applied after the tenant's branding, a field the outlet set wins and an
// empty one keeps the tenant's.
func FromOutlet(b cache.OutletBranding) Branding {
	return Branding{
		Name:           b.Name,
		Email:          b.Email,
		Phone:          b.Phone,
		Website:        b.Website,
		LogoURL:        b.LogoURL,
		PrimaryColor:   b.PrimaryColor,
		SecondaryColor: b.SecondaryColor,
	}
}

// Over returns b with every field o sets written over it.
func (b Branding) Over(o Branding) Branding {
	for _, f := range []struct {
		dst *string
		v   string
	}{
		{&b.Name, o.Name}, {&b.Email, o.Email}, {&b.Phone, o.Phone}, {&b.Website, o.Website},
		{&b.LogoURL, o.LogoURL}, {&b.PrimaryColor, o.PrimaryColor}, {&b.SecondaryColor, o.SecondaryColor},
	} {
		if f.v != "" {
			*f.dst = f.v
		}
	}
	return b
}

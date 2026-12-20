package templates

import (
	"bytes"
	"html"
	htmltemplate "html/template"
	"strings"
	texttemplate "text/template"
	"time"
)

// Branding is a tenant's saved look (auth-api branding through the shared cache). Empty fields
// leave the caller's values alone.
type Branding struct {
	Name           string
	Email          string
	Phone          string
	Website        string
	LogoURL        string
	PrimaryColor   string
	SecondaryColor string
}

// ApplyBranding writes the tenant's saved branding over the layout keys of data. The worker and
// the render endpoint both call it, so an email looks the same whichever of them builds it.
func ApplyBranding(data map[string]any, b Branding) {
	set := func(v string, keys ...string) {
		if v == "" {
			return
		}
		for _, k := range keys {
			data[k] = v
		}
	}
	set(b.Name, "brand_name", "brand")
	set(b.Email, "brand_email")
	set(b.Phone, "brand_phone")
	set(b.Website, "brand_website")
	set(b.LogoURL, "brand_logo_url")
	set(b.PrimaryColor, "brand_primary_color")
	set(b.SecondaryColor, "brand_secondary_color")
}

// EmailDefaults fills the layout keys every email needs when nothing else set them.
func EmailDefaults(data map[string]any, now time.Time) {
	if v, _ := data["brand_name"].(string); v == "" {
		data["brand_name"] = "Notifications"
	}
	if _, ok := data["sent_at"]; !ok {
		data["sent_at"] = now.Format(time.RFC1123)
	}
}

// RenderEmail renders an email template inside the shared layout (base). A template may also
// define "subject"; its text (unescaped, on one line) comes back as subject, else subject is "".
// A layout that does not parse is skipped and the content renders on its own, as before.
func RenderEmail(base, content string, data map[string]any) (body, subject string, err error) {
	set := htmltemplate.New("base")
	hasBase := false
	if base != "" {
		if _, perr := set.Parse(base); perr != nil {
			set = htmltemplate.New("base")
		} else {
			hasBase = true
		}
	}
	if _, err := set.Parse(content); err != nil {
		return "", "", err
	}
	var out bytes.Buffer
	if !hasBase && set.Lookup("content") != nil {
		if err := set.ExecuteTemplate(&out, "content", data); err != nil {
			return "", "", err
		}
	} else if err := set.Execute(&out, data); err != nil {
		out.Reset()
		if cerr := set.ExecuteTemplate(&out, "content", data); cerr != nil {
			return "", "", cerr
		}
	}
	if set.Lookup("subject") != nil {
		var s bytes.Buffer
		if err := set.ExecuteTemplate(&s, "subject", data); err != nil {
			return "", "", err
		}
		subject = strings.Join(strings.Fields(html.UnescapeString(s.String())), " ")
	}
	return out.String(), subject, nil
}

// RenderText renders a plain text template (SMS, WhatsApp). It uses text/template: these bodies
// are not HTML, and html/template turned a guest's "O'Brien" into "O&#39;Brien" in an SMS.
func RenderText(content string, data map[string]any) (string, error) {
	t, err := texttemplate.New("msg").Parse(content)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := t.Execute(&out, data); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

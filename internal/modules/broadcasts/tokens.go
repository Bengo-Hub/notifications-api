// Package broadcasts sends one notice to many people (the platform to its tenants, a tenant to its
// customers or staff) over email, SMS, WhatsApp, push and in-app banners, with approval, consent
// and opt-out checks, and paced under each provider's limits.
package broadcasts

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bengobox/notifications-api/internal/personname"
)

// Tokens a message may use. Values come from the recipient (first_name, name, business_name, and
// link: the person's own page when the audience supplies one) and the sender (sender_name), plus
// the occasion being greeted.
var allowedTokens = map[string]bool{
	"first_name":    true,
	"name":          true,
	"business_name": true,
	"sender_name":   true,
	"year":          true,
	"occasion":      true,
	"link":          true,
}

// ContentUsesLink is true when any channel's text in a broadcast's stored content uses {link}, or
// a WhatsApp URL button takes link_path: then every recipient needs a link of their own.
func ContentUsesLink(content map[string]any) bool {
	raw, err := json.Marshal(content)
	if err != nil {
		return false
	}
	if strings.Contains(string(raw), "{link}") {
		return true
	}
	var c Content
	if json.Unmarshal(raw, &c) != nil || c.WhatsApp == nil {
		return false
	}
	for _, b := range c.WhatsApp.Buttons {
		if b == "link_path" {
			return true
		}
	}
	return false
}

// LinkPath is a link without its scheme and host ("r/abc?x=1" for https://host/r/abc?x=1): the
// dynamic suffix of a WhatsApp URL button whose fixed part is "https://host/". Empty when the
// link is not an absolute http(s) URL.
func LinkPath(link string) string {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	p := strings.TrimPrefix(u.EscapedPath(), "/")
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}

var tokenRe = regexp.MustCompile(`\{([a-z_]+)\}`)

// UnknownTokens lists the {tokens} in text that are not allowed, so a typo ("{firstname}") is
// caught when the message is saved rather than sent to thousands of people as written.
func UnknownTokens(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range tokenRe.FindAllStringSubmatch(text, -1) {
		if !allowedTokens[m[1]] && !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	sort.Strings(out)
	return out
}

// Vars are the personalisation values for one recipient.
type Vars struct {
	FirstName    string
	Name         string
	BusinessName string
	SenderName   string
	Occasion     string
	Year         int
	Link         string
}

// Map is the form stored on a recipient row.
func (v Vars) Map() map[string]any {
	m := map[string]any{
		"first_name":    v.FirstName,
		"name":          v.Name,
		"business_name": v.BusinessName,
		"sender_name":   v.SenderName,
		"occasion":      v.Occasion,
		"year":          v.Year,
	}
	if v.Link != "" {
		m["link"] = v.Link
	}
	return m
}

// VarsFromMap reads a recipient row's vars.
func VarsFromMap(m map[string]any) Vars {
	s := func(k string) string { v, _ := m[k].(string); return v }
	y := 0
	switch n := m["year"].(type) {
	case float64:
		y = int(n)
	case int:
		y = n
	}
	return Vars{FirstName: s("first_name"), Name: s("name"), BusinessName: s("business_name"),
		SenderName: s("sender_name"), Occasion: s("occasion"), Year: y, Link: s("link")}
}

// greetingName is who "Dear ..." addresses: the person's first name, else their business
// ("Urban Loft team"), else "esteemed client". A field that holds no name counts as empty.
func (v Vars) greetingName() string {
	if n := personname.Of(v.FirstName, v.Name); n != "" {
		return n
	}
	if b := strings.TrimSpace(v.BusinessName); b != "" {
		return b + " team"
	}
	if n := personname.Of(v.Name, v.Name); n != "" {
		return n
	}
	return personname.Esteemed
}

// values are the words each token stands for.
func (v Vars) values() map[string]string {
	year := v.Year
	if year == 0 {
		year = time.Now().In(mustLoc("")).Year() // previews and test sends; a broadcast sets it (yearFor)
	}
	name := strings.TrimSpace(v.Name)
	if personname.Of(name, name) == "" {
		name = v.greetingName()
	}
	return map[string]string{
		"first_name":    v.greetingName(),
		"name":          name,
		"business_name": strings.TrimSpace(v.BusinessName),
		"sender_name":   strings.TrimSpace(v.SenderName),
		"year":          strconv.Itoa(year),
		"occasion":      strings.TrimSpace(v.Occasion),
		"link":          strings.TrimSpace(v.Link),
	}
}

// startsSentence says text put after before opens a sentence, so "esteemed client" takes a capital.
func startsSentence(before string) bool {
	before = strings.TrimRight(before, " \n")
	return before == "" || strings.ContainsRune(".!?", rune(before[len(before)-1]))
}

// Render fills the tokens in text. Plain substitution, not a template language: message text is
// written by tenants and must never be able to run anything.
func Render(text string, v Vars) string {
	repl := v.values()
	var b strings.Builder
	at := 0
	for _, m := range tokenRe.FindAllStringSubmatchIndex(text, -1) {
		val, ok := repl[text[m[2]:m[3]]]
		if !ok {
			continue
		}
		b.WriteString(text[at:m[0]])
		if val == personname.Esteemed && startsSentence(text[:m[0]]) {
			val = strings.ToUpper(val[:1]) + val[1:]
		}
		b.WriteString(val)
		at = m[1]
	}
	b.WriteString(text[at:])
	return b.String()
}

// smsOptOut is appended to marketing SMS (Kenya CA consumer protection rules: a free opt-out in
// the message itself).
const smsOptOut = "Reply STOP to opt out"

// WithSMSOptOut adds the opt-out line to a marketing SMS unless the text already has one.
func WithSMSOptOut(body string) string {
	if strings.Contains(strings.ToUpper(body), "STOP") {
		return body
	}
	return strings.TrimRight(body, " \n") + "\n" + smsOptOut
}

// ValidateText rejects unknown tokens in every text field of a broadcast's content.
func ValidateText(fields map[string]string) error {
	var bad []string
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, t := range UnknownTokens(fields[k]) {
			bad = append(bad, fmt.Sprintf("{%s} in %s", t, k))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("unknown placeholders: %s (use {first_name}, {name}, {business_name}, {sender_name}, {year}, {occasion} or {link})", strings.Join(bad, ", "))
	}
	return nil
}

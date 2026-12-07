package main

import (
	"html"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/bengobox/notifications-api/internal/messaging"
)

// previewMax is how much of a message the delivery log keeps (owner, 7 December 2026: the Live
// activity modal shows the first words of what was sent, never the whole message).
const previewMax = 180

var (
	previewDropBlocks = regexp.MustCompile(`(?is)<(head|style|script|title)[^>]*>.*?</(head|style|script|title)>`)
	previewTags       = regexp.MustCompile(`<[^>]*>`)
	previewSpace      = regexp.MustCompile(`\s+`)
	previewEmail      = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	previewPhone      = regexp.MustCompile(`\+?\d[\d \-]{7,}\d`)
	previewCode       = regexp.MustCompile(`\b\d{4,8}\b`)
)

// deliveryPreview is the first words of a rendered message for the delivery log. Emails, phone
// numbers and links with tokens are hidden; sign-in and reset messages keep no text at all, and
// every run of 4 to 8 digits in them would be a code.
func deliveryPreview(msg *messaging.Message, rendered string) string {
	if strings.HasPrefix(msg.TemplateID, "auth/") {
		return "Sign-in or verification message (code hidden)"
	}
	text := rendered
	if strings.Contains(text, "<") {
		text = previewDropBlocks.ReplaceAllString(text, " ")
		text = previewTags.ReplaceAllString(text, " ")
		text = html.UnescapeString(text)
	}
	text = strings.TrimSpace(previewSpace.ReplaceAllString(text, " "))
	if subject, _ := msg.Metadata["subject"].(string); subject != "" && msg.Channel == "email" && !strings.HasPrefix(text, subject) {
		text = subject + ": " + text
	}
	text = previewEmail.ReplaceAllString(text, "[email]")
	text = previewPhone.ReplaceAllString(text, "[phone]")
	if strings.Contains(strings.ToLower(text), "code") {
		text = previewCode.ReplaceAllString(text, "[code]")
	}
	text = hideTokenLinks(text)
	if utf8.RuneCountInString(text) > previewMax {
		r := []rune(text)
		text = strings.TrimSpace(string(r[:previewMax])) + "..."
	}
	return text
}

var previewLink = regexp.MustCompile(`https?://\S+`)

// deliveryReason is a skip or failure reason for the delivery log: at most 300 characters, with
// addresses, numbers and token links hidden (a provider's SMTP error often quotes the recipient).
func deliveryReason(err error) string {
	if err == nil {
		return ""
	}
	s := strings.TrimSpace(previewSpace.ReplaceAllString(err.Error(), " "))
	s = previewEmail.ReplaceAllString(s, "[email]")
	s = previewPhone.ReplaceAllString(s, "[number]")
	s = hideTokenLinks(s)
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "..."
	}
	return s
}

// hideTokenLinks keeps a link's host and drops its path and query, which may carry a manage or
// sign-in token.
func hideTokenLinks(s string) string {
	return previewLink.ReplaceAllStringFunc(s, func(u string) string {
		rest := u[strings.Index(u, "//")+2:]
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			return u[:strings.Index(u, "//")+2] + rest[:i] + "/..."
		}
		return u
	})
}

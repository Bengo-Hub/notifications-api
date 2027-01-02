package events

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/bengobox/notifications-api/internal/providers/email"
)

// erpLetterTemplate is how a letter written in the ERP reaches the inbox (erp.email.requested).
const erpLetterTemplate = "erp/letter"

// erpLetter is the optional structure of a letter. Without it the message alone is the letter.
type erpLetter struct {
	Heading  string    `json:"heading"`
	Greeting string    `json:"greeting"`
	Facts    []erpFact `json:"facts"`
	Files    []string  `json:"files"`
	Closing  string    `json:"closing"`
	SignName string    `json:"sign_name"`
	SignRole string    `json:"sign_role"`
	Note     string    `json:"note"`
	// Action is the one thing the letter asks the reader to do, shown as a button.
	Action *erpAction `json:"action"`
}

type erpAction struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

type erpFact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// erpReference names the record in the ERP that a letter is about, so the ERP hears how it went.
type erpReference struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// htmlTag tells markup from a plain text that happens to hold a "<".
var htmlTag = regexp.MustCompile(`(?i)</?(p|br|div|span|b|strong|i|em|u|ul|ol|li|table|tr|td|h[1-6]|a)\b[^>]*>`)

// letterText is what the sender wrote, without markup: the letter's look belongs to the template, and
// until 31 December 2026 the tags of a payslip email were printed as text.
func letterText(message, html string) string {
	if strings.TrimSpace(html) != "" {
		return email.HTMLToPlainText(html)
	}
	if htmlTag.MatchString(message) {
		return email.HTMLToPlainText(message)
	}
	return strings.TrimSpace(strings.ReplaceAll(message, "\r\n", "\n"))
}

// letterParagraphs splits a text into paragraphs (at empty lines) of lines.
func letterParagraphs(text string) [][]string {
	var out [][]string
	var cur []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			cur = append(cur, line)
			continue
		}
		if len(cur) > 0 {
			out, cur = append(out, cur), nil
		}
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// letterData is the template data of a letter.
func letterData(subject, text string, l erpLetter) map[string]any {
	facts := make([]map[string]any, 0, len(l.Facts))
	for _, f := range l.Facts {
		if label, value := strings.TrimSpace(f.Label), strings.TrimSpace(f.Value); label != "" && value != "" {
			facts = append(facts, map[string]any{"label": label, "value": value})
		}
	}
	heading := strings.TrimSpace(l.Heading)
	if heading == "" {
		heading = subject
	}
	data := map[string]any{
		"heading": heading, "greeting": strings.TrimSpace(l.Greeting), "paragraphs": letterParagraphs(text), "facts": facts,
		"files": l.Files, "closing": strings.TrimSpace(l.Closing), "sign_name": strings.TrimSpace(l.SignName),
		"sign_role": strings.TrimSpace(l.SignRole), "note": strings.TrimSpace(l.Note),
	}
	if l.Action != nil {
		label, link := strings.TrimSpace(l.Action.Label), strings.TrimSpace(l.Action.URL)
		if at, err := url.Parse(link); err == nil && at.Scheme == "https" && at.Host != "" && label != "" {
			data["action_label"], data["action_url"] = label, link
		}
	}
	return data
}

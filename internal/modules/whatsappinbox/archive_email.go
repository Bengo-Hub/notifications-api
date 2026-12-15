package whatsappinbox

import (
	"fmt"
	"html"
	"strings"
)

// archiveEmail is the subject, HTML and plain text of one archive email.
func archiveEmail(business string, period archivePeriod, part, parts, conversations, messages int) (subject, htmlBody, text string) {
	subject = "Your WhatsApp inbox archive for " + period.Label()
	if parts > 1 {
		subject += fmt.Sprintf(" (part %d of %d)", part, parts)
	}
	who := strings.TrimSpace(business)
	if who == "" {
		who = "your business"
	}
	partLine := ""
	if parts > 1 {
		partLine = fmt.Sprintf("The archive was too large for one email, so it comes in %d emails. This is part %d. ", parts, part)
	}
	lines := []string{
		"Hello,",
		fmt.Sprintf("Attached is the WhatsApp inbox archive of %s for %s: %d messages in %d conversations. %sEach customer has a CSV file (opens in Excel or Google Sheets) and a JSON file.",
			who, period.Label(), messages, conversations, partLine),
		"Every month we email the previous month's inbox messages to your admins and then delete them from our servers, as set out in our Terms and Privacy Policy. Your conversations and this month's messages stay in the inbox. Please keep this file: it is now the only copy.",
		"Media files (photos, documents, voice notes) are not included; the archive lists them by type.",
		"Codevertex",
	}
	text = strings.Join(lines, "\n\n") + "\n"
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("<p>")
		b.WriteString(html.EscapeString(l))
		b.WriteString("</p>")
	}
	return subject, b.String(), text
}

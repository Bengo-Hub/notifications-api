package whatsappinbox

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
)

// ErrArchiveTooLarge is returned when a month does not fit in the allowed number of emails. Nothing
// is sent or deleted; the messages stay until the cap is raised or the data is exported by hand.
var ErrArchiveTooLarge = errors.New("the monthly inbox archive is larger than the allowed number of emails")

// archiveConversation is one conversation with its messages of the archived month, oldest first.
type archiveConversation struct {
	Conv     *ent.WhatsAppConversation
	Messages []*ent.WhatsAppMessage
}

// archivePart is one zip file of the archive and the messages it holds (the ones that may be
// deleted once its email is accepted).
type archivePart struct {
	Filename      string
	Zip           []byte
	MessageIDs    []uuid.UUID
	Conversations int
}

// archivePeriod is the archived calendar month in the tenant's time zone.
type archivePeriod struct {
	From, To time.Time // To is exclusive
}

func (p archivePeriod) Label() string { return p.From.Format("January 2006") }
func (p archivePeriod) Slug() string  { return p.From.Format("2006-01") }

// buildArchiveParts packs the month into as few zips as fit under maxBytes each. A zip that is
// still too large is split in two (by conversation, then by message) until every part fits.
func buildArchiveParts(convs []archiveConversation, period archivePeriod, maxBytes, maxParts int) ([]archivePart, error) {
	if len(convs) == 0 {
		return nil, nil
	}
	// Text compresses well, so pack by an uncompressed estimate of four times the cap first and
	// let the real zip size decide the rest.
	budget := maxBytes * 4
	var groups [][]archiveConversation
	var cur []archiveConversation
	used := 0
	for _, c := range convs {
		for _, chunk := range chunkConversation(c, budget) {
			size := estimateSize(chunk)
			if len(cur) > 0 && used+size > budget {
				groups = append(groups, cur)
				cur, used = nil, 0
			}
			cur = append(cur, chunk)
			used += size
		}
	}
	if len(cur) > 0 {
		groups = append(groups, cur)
	}

	// Fit with a little room to spare: the final README names "part i of n", a few bytes longer.
	fitBytes := maxBytes - readmeSlack
	var fitted [][]archiveConversation
	for _, g := range groups {
		f, err := fitZip(g, period, fitBytes)
		if err != nil {
			return nil, err
		}
		fitted = append(fitted, f...)
		if len(fitted) > maxParts {
			return nil, fmt.Errorf("%w (more than %d emails of %d bytes)", ErrArchiveTooLarge, maxParts, maxBytes)
		}
	}
	parts := make([]archivePart, 0, len(fitted))
	for i, g := range fitted {
		z, err := writeArchiveZip(g, period, i+1, len(fitted))
		if err != nil {
			return nil, err
		}
		p := newPart(g, z)
		p.Filename = "whatsapp-inbox-" + period.Slug() + ".zip"
		if len(fitted) > 1 {
			p.Filename = fmt.Sprintf("whatsapp-inbox-%s-part%d-of-%d.zip", period.Slug(), i+1, len(fitted))
		}
		parts = append(parts, p)
	}
	return parts, nil
}

// readmeSlack is the room kept in each zip for the part numbers written into the final README.
const readmeSlack = 1024

// fitZip returns the group as one zip when it fits, else splits it in halves (by conversation,
// then by message) until each piece fits.
func fitZip(group []archiveConversation, period archivePeriod, maxBytes int) ([][]archiveConversation, error) {
	z, err := writeArchiveZip(group, period, 0, 0)
	if err != nil {
		return nil, err
	}
	if len(z) <= maxBytes {
		return [][]archiveConversation{group}, nil
	}
	if len(group) > 1 {
		mid := len(group) / 2
		a, err := fitZip(group[:mid], period, maxBytes)
		if err != nil {
			return nil, err
		}
		b, err := fitZip(group[mid:], period, maxBytes)
		if err != nil {
			return nil, err
		}
		return append(a, b...), nil
	}
	only := group[0]
	if len(only.Messages) < 2 {
		return nil, fmt.Errorf("%w (one message is larger than %d bytes)", ErrArchiveTooLarge, maxBytes)
	}
	mid := len(only.Messages) / 2
	return fitZip([]archiveConversation{
		{Conv: only.Conv, Messages: only.Messages[:mid]},
		{Conv: only.Conv, Messages: only.Messages[mid:]},
	}, period, maxBytes)
}

func newPart(group []archiveConversation, z []byte) archivePart {
	p := archivePart{Zip: z}
	seen := map[uuid.UUID]bool{}
	for _, c := range group {
		if !seen[c.Conv.ID] {
			seen[c.Conv.ID] = true
			p.Conversations++
		}
		for _, m := range c.Messages {
			p.MessageIDs = append(p.MessageIDs, m.ID)
		}
	}
	return p
}

// chunkConversation splits a conversation whose estimate exceeds budget into consecutive chunks.
func chunkConversation(c archiveConversation, budget int) []archiveConversation {
	if estimateSize(c) <= budget {
		return []archiveConversation{c}
	}
	var out []archiveConversation
	start, used := 0, 0
	for i, m := range c.Messages {
		size := estimateMessage(m)
		if i > start && used+size > budget {
			out = append(out, archiveConversation{Conv: c.Conv, Messages: c.Messages[start:i]})
			start, used = i, 0
		}
		used += size
	}
	return append(out, archiveConversation{Conv: c.Conv, Messages: c.Messages[start:]})
}

func estimateSize(c archiveConversation) int {
	n := 512
	for _, m := range c.Messages {
		n += estimateMessage(m)
	}
	return n
}

// estimateMessage is the message's bytes in the CSV plus the JSON, with field overhead.
func estimateMessage(m *ent.WhatsAppMessage) int { return 2*len(m.Body) + 400 }

// writeArchiveZip writes the README and, per conversation, messages.csv and messages.json.
func writeArchiveZip(group []archiveConversation, period archivePeriod, part, parts int) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("README.txt")
	if err != nil {
		return nil, err
	}
	if _, err := f.Write([]byte(archiveReadme(period, part, parts))); err != nil {
		return nil, err
	}
	used := map[string]int{}
	for _, c := range group {
		dir := conversationDir(c.Conv)
		used[dir]++
		if used[dir] > 1 {
			dir = fmt.Sprintf("%s-%d", dir, used[dir])
		}
		if err := writeConversationCSV(zw, dir+"/messages.csv", c, period); err != nil {
			return nil, err
		}
		if err := writeConversationJSON(zw, dir+"/messages.json", c, period); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var archiveCSVHeader = []string{"sent_at", "direction", "from", "type", "status", "message", "whatsapp_message_id", "sent_by_user_id"}

func writeConversationCSV(zw *zip.Writer, name string, c archiveConversation, period archivePeriod) error {
	f, err := zw.Create(name)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	_ = w.Write(archiveCSVHeader)
	for _, m := range c.Messages {
		from := "+" + c.Conv.CustomerWaID
		if m.Direction == "outbound" {
			from = "business"
		}
		staff := ""
		if m.SentByUserID != nil {
			staff = m.SentByUserID.String()
		}
		_ = w.Write([]string{
			m.CreatedAt.In(period.From.Location()).Format(time.RFC3339),
			string(m.Direction),
			csvSafe(from),
			csvSafe(m.MessageType),
			csvSafe(m.Status),
			csvSafe(m.Body),
			csvSafe(m.WaMessageID),
			staff,
		})
	}
	w.Flush()
	return w.Error()
}

type archiveJSONMessage struct {
	ID           string `json:"id"`
	SentAt       string `json:"sent_at"`
	Direction    string `json:"direction"`
	Type         string `json:"type"`
	Status       string `json:"status"`
	Body         string `json:"body"`
	WAMessageID  string `json:"whatsapp_message_id,omitempty"`
	SentByUserID string `json:"sent_by_user_id,omitempty"`
}

func writeConversationJSON(zw *zip.Writer, name string, c archiveConversation, period archivePeriod) error {
	f, err := zw.Create(name)
	if err != nil {
		return err
	}
	msgs := make([]archiveJSONMessage, 0, len(c.Messages))
	for _, m := range c.Messages {
		jm := archiveJSONMessage{
			ID:          m.ID.String(),
			SentAt:      m.CreatedAt.In(period.From.Location()).Format(time.RFC3339),
			Direction:   string(m.Direction),
			Type:        m.MessageType,
			Status:      m.Status,
			Body:        m.Body,
			WAMessageID: m.WaMessageID,
		}
		if m.SentByUserID != nil {
			jm.SentByUserID = m.SentByUserID.String()
		}
		msgs = append(msgs, jm)
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{
		"conversation": map[string]string{
			"id":              c.Conv.ID.String(),
			"customer_name":   c.Conv.CustomerName,
			"customer_phone":  "+" + c.Conv.CustomerWaID,
			"phone_number_id": c.Conv.PhoneNumberID,
		},
		"period":   map[string]string{"from": period.From.Format(time.RFC3339), "to": period.To.Format(time.RFC3339)},
		"messages": msgs,
	})
}

// conversationDir is a readable, file-system safe folder name: phone number and customer name.
func conversationDir(c *ent.WhatsAppConversation) string {
	name := strings.ToLower(strings.TrimSpace(c.CustomerName))
	var b strings.Builder
	dash := false
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	slug := strings.Trim(truncateRunes(b.String(), 40), "-")
	if slug == "" {
		return c.CustomerWaID
	}
	return c.CustomerWaID + "-" + slug
}

// csvSafe stops a spreadsheet from running a cell as a formula (a customer can type "=...").
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func archiveReadme(period archivePeriod, part, parts int) string {
	partLine := ""
	if parts > 1 {
		partLine = fmt.Sprintf("This is part %d of %d of the archive.\n\n", part, parts)
	}
	return fmt.Sprintf(`WhatsApp inbox archive for %s

%sThis archive holds every message of your WhatsApp inbox sent or received from %s to %s
(times in %s). Each folder is one customer, named by their phone number and WhatsApp name:

  messages.csv   opens in Excel or Google Sheets, one message per row
  messages.json  the same messages in a machine-readable format

Columns: sent_at, direction (inbound from the customer, outbound from your business), from, type
(text, image, document and so on; media files themselves stay on WhatsApp and are not included),
status (sent, delivered, read or failed for your replies), message, whatsapp_message_id,
sent_by_user_id (the staff member who replied).

After this email was accepted for delivery these messages were deleted from our servers. Your
conversations and this month's messages stay in the inbox. Keep this file safe: it is your copy.
`, period.Label(), partLine, period.From.Format("2 January 2006"), period.To.Add(-time.Second).Format("2 January 2006"), period.From.Location().String())
}

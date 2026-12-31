package email

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// chunk76 wraps a base64 string at 76 characters per line (RFC 2045).
func chunk76(s string) string {
	const n = 76
	if len(s) <= n {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i += n {
		end := i + n
		if end > len(s) {
			end = len(s)
		}
		b.WriteString(s[i:end])
		b.WriteString("\r\n")
	}
	return strings.TrimRight(b.String(), "\r\n")
}

// loginAuth implements smtp.Auth for the AUTH LOGIN mechanism, required by
// Microsoft 365 / Outlook which does not accept AUTH PLAIN.
type loginAuth struct{ username, password string }

func (a *loginAuth) Start(_ *smtp.ServerInfo) (string, []byte, error) {
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimRight(string(fromServer), ": ")) {
	case "username":
		return []byte(a.username), nil
	case "password":
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("smtp login auth: unexpected challenge %q", fromServer)
	}
}

type SMTPConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	StartTLS bool
	SSL      bool // implicit TLS (port 465) — mutually exclusive with StartTLS
}

type SMTPProvider struct {
	cfg SMTPConfig
}

func NewSMTPProvider(cfg SMTPConfig) *SMTPProvider {
	return &SMTPProvider{cfg: cfg}
}

func (p *SMTPProvider) Name() string { return "smtp" }

// extractEmail returns the bare email from "Name <email>" or just "email".
func extractEmail(s string) string {
	if i := strings.Index(s, "<"); i >= 0 {
		if j := strings.Index(s[i:], ">"); j >= 0 {
			return s[i+1 : i+j]
		}
	}
	return strings.TrimSpace(s)
}

// generateMessageID builds an RFC 5322 §3.6.4 Message-ID using the sending
// domain — a real MTA always sets one; its absence was found (2026-08-19
// deliverability audit) to be a genuine, previously-unaddressed spam signal
// on every outbound message this service ever sent (zero occurrences of
// "Message-ID" found across 9 days of the receiving Stalwart server's own
// logs). domain should be the envelope-from's domain part.
func generateMessageID(domain string) string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	if domain == "" {
		domain = "localhost"
	}
	return fmt.Sprintf("<%d.%s@%s>", time.Now().UnixNano(), hex.EncodeToString(buf[:]), domain)
}

// writeThreadHeaders adds In-Reply-To and References when the context carries a thread (see
// WithThreadHeaders). References is folded one id per line so a long thread stays within the
// line length limit. Every id was checked by cleanMessageID, so neither header can carry a CR or LF.
func writeThreadHeaders(ctx context.Context, b *strings.Builder, messageID, domain string) {
	inReplyTo, refs := threadHeaderValues(ctx, messageID, domain)
	if inReplyTo != "" {
		b.WriteString("In-Reply-To: " + inReplyTo + "\r\n")
	}
	if len(refs) > 0 {
		b.WriteString("References: " + strings.Join(refs, "\r\n ") + "\r\n")
	}
}

func (p *SMTPProvider) SendEmail(ctx context.Context, from string, to []string, cc []string, bcc []string, replyTo string, subject string, htmlBody string, textBody string, attachments []Attachment) error {
	if from == "" {
		from = p.cfg.From
	} else if !strings.Contains(from, "@") && p.cfg.From != "" {
		// "from" is just a display name (e.g. "Urban Loft Cafe") — wrap with configured email
		from = fmt.Sprintf("%s <%s>", from, extractEmail(p.cfg.From))
	}
	if p.cfg.Host == "" || p.cfg.Port == 0 {
		return fmt.Errorf("smtp not configured")
	}
	addr := net.JoinHostPort(p.cfg.Host, strconv.Itoa(p.cfg.Port))

	// SMTP envelope requires bare email; headers can have display name
	envelopeFrom := extractEmail(from)

	// Normalize bare \n to \r\n for RFC 5321 compliance (Gmail rejects bare LF)
	normalizeCRLF := func(s string) string {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		s = strings.ReplaceAll(s, "\n", "\r\n")
		return s
	}
	htmlBody = normalizeCRLF(htmlBody)
	textBody = normalizeCRLF(textBody)

	// Domain part of the envelope sender, used as the Message-ID's right-hand side.
	envelopeFromDomain := ""
	if at := strings.LastIndex(envelopeFrom, "@"); at >= 0 {
		envelopeFromDomain = envelopeFrom[at+1:]
	}

	// Build RFC 5322 message
	var b strings.Builder
	b.WriteString("From: " + encodeAddressHeader(from) + "\r\n")
	b.WriteString("To: " + strings.Join(to, ",") + "\r\n")
	if len(cc) > 0 {
		b.WriteString("Cc: " + strings.Join(cc, ",") + "\r\n")
	}
	if replyTo != "" {
		b.WriteString("Reply-To: " + encodeAddressHeader(replyTo) + "\r\n")
	}
	b.WriteString("Subject: " + encodeHeaderText(subject) + "\r\n")
	// Date + Message-ID: every real MTA sets both; their absence was a
	// confirmed, real spam signal (2026-08-19 deliverability audit) — this
	// service never set either before. Marketing broadcasts carry a real one-click
	// unsubscribe URL (RFC 8058: https List-Unsubscribe plus List-Unsubscribe-Post);
	// other mail keeps a plain mailto List-Unsubscribe for the deliverability signal.
	b.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	messageID := generateMessageID(envelopeFromDomain)
	if token := messageIDToken(ctx); token != "" && envelopeFromDomain != "" {
		// The request id as the local part lets a bounce event be matched to its delivery log row.
		messageID = "<" + token + "@" + envelopeFromDomain + ">"
	}
	b.WriteString("Message-ID: " + messageID + "\r\n")
	writeThreadHeaders(ctx, &b, messageID, envelopeFromDomain)
	unsubTarget := replyTo
	if unsubTarget == "" {
		unsubTarget = envelopeFrom
	}
	mailto := "<mailto:" + extractEmail(unsubTarget) + "?subject=unsubscribe>"
	if oneClick := ListUnsubscribeURL(ctx); oneClick != "" {
		b.WriteString("List-Unsubscribe: <" + oneClick + ">, " + mailto + "\r\n")
		b.WriteString("List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n")
	} else {
		b.WriteString("List-Unsubscribe: " + mailto + "\r\n")
	}
	b.WriteString("MIME-Version: 1.0\r\n")

	// Build the body MIME part (with its own Content-Type) so it can be nested inside a
	// multipart/mixed envelope when attachments are present.
	var body strings.Builder
	if htmlBody != "" && textBody != "" {
		alt := newBoundary()
		body.WriteString("Content-Type: multipart/alternative; boundary=\"" + alt + "\"\r\n\r\n")
		body.WriteString("--" + alt + "\r\n" + textPart("text/plain", textBody) + "\r\n")
		body.WriteString("--" + alt + "\r\n" + textPart("text/html", htmlBody) + "\r\n--" + alt + "--")
	} else if htmlBody != "" {
		body.WriteString(textPart("text/html", htmlBody))
	} else {
		body.WriteString(textPart("text/plain", textBody))
	}

	if len(attachments) == 0 {
		b.WriteString(body.String())
	} else {
		// Wrap body + files in multipart/mixed (attachments are base64, 76-col wrapped).
		mixed := newBoundary()
		b.WriteString("Content-Type: multipart/mixed; boundary=\"" + mixed + "\"\r\n\r\n")
		b.WriteString("--" + mixed + "\r\n" + body.String() + "\r\n")
		for _, att := range attachments {
			if len(att.Content) == 0 {
				continue
			}
			ct := att.ContentType
			if ct == "" {
				ct = "application/octet-stream"
			}
			fn := strings.ReplaceAll(att.Filename, "\"", "")
			b.WriteString("--" + mixed + "\r\n")
			b.WriteString("Content-Type: " + ct + "; name=\"" + fn + "\"\r\n")
			b.WriteString("Content-Disposition: attachment; filename=\"" + fn + "\"\r\n")
			b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
			b.WriteString(chunk76(base64.StdEncoding.EncodeToString(att.Content)) + "\r\n")
		}
		b.WriteString("--" + mixed + "--")
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	domain := p.cfg.Host

	// Implicit TLS (SSL) when port is 465 or SSL flag is set; otherwise plain + STARTTLS.
	useSSL := p.cfg.SSL || p.cfg.Port == 465
	var conn net.Conn
	if useSSL {
		tlsConn, tlsErr := tls.Dial("tcp", addr, &tls.Config{ServerName: domain})
		if tlsErr != nil {
			return fmt.Errorf("smtp dial: %w", tlsErr)
		}
		conn = tlsConn
	} else {
		plainConn, plainErr := net.Dial("tcp", addr)
		if plainErr != nil {
			return fmt.Errorf("smtp dial: %w", plainErr)
		}
		conn = plainConn
	}
	c, err := smtp.NewClient(conn, domain)
	if err != nil {
		return fmt.Errorf("smtp client: %w", err)
	}
	defer c.Quit()

	if err := c.Hello(domain); err != nil {
		return fmt.Errorf("smtp hello: %w", err)
	}

	// STARTTLS only needed for non-SSL connections (ports 587, 25)
	if !useSSL {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err = c.StartTLS(&tls.Config{ServerName: domain}); err != nil {
				return fmt.Errorf("smtp starttls: %w", err)
			}
		}
	}

	if p.cfg.Username != "" {
		// Choose AUTH method based on what the server advertises.
		// Microsoft 365 / Outlook only supports LOGIN; most others support both.
		var auth smtp.Auth
		if _, params := c.Extension("AUTH"); strings.Contains(strings.ToUpper(params), "LOGIN") {
			auth = &loginAuth{p.cfg.Username, p.cfg.Password}
		} else {
			auth = smtp.PlainAuth("", p.cfg.Username, p.cfg.Password, p.cfg.Host)
		}
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}

	if err := c.Mail(envelopeFrom); err != nil {
		return fmt.Errorf("smtp mail from: %w", err)
	}
	// Build a fresh slice: append(to, cc...) can alias and mutate the caller's `to` backing array.
	shown := make([]string, 0, len(to)+len(cc))
	shown = append(shown, to...)
	shown = append(shown, cc...)
	for _, rcpt := range shown {
		if err := c.Rcpt(rcpt); err != nil {
			return fmt.Errorf("smtp rcpt to: %w", err)
		}
	}
	// Bcc goes out through the SMTP envelope only and is never written to visible headers. A copy
	// the server turns down is left out; the mail still reaches the people it is for.
	for _, rcpt := range bcc {
		err := c.Rcpt(rcpt)
		if err == nil {
			continue
		}
		if !copyRefused(err) {
			return fmt.Errorf("smtp rcpt to: %w", err)
		}
		reportRefusedCopy(ctx, rcpt, err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp data: %w", err)
	}
	if _, err := w.Write([]byte(b.String())); err != nil {
		return fmt.Errorf("smtp write: %w", err)
	}
	return w.Close()
}

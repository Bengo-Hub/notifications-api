package email

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
)

// The helpers below keep outgoing SMTP mail standards-clean. The 2026-11-30
// deliverability audit found every message used the fixed boundaries ALTBND
// and MIXEDBND (a fingerprint spam filters score), sent HTML as raw 8-bit
// UTF-8 with lines far over the 998-character limit, and wrote non-ASCII
// subjects and display names unencoded.

// newBoundary returns a random MIME boundary, unique per message.
func newBoundary() string {
	var buf [15]byte
	_, _ = rand.Read(buf[:])
	return "=_cv_" + hex.EncodeToString(buf[:])
}

// encodeHeaderText RFC 2047-encodes a header value only when it holds
// non-ASCII text; plain ASCII is returned unchanged.
func encodeHeaderText(s string) string {
	return mime.QEncoding.Encode("utf-8", s)
}

// encodeAddressHeader renders one address ("Name <a@b>") with its display name
// RFC 2047-encoded when needed. Anything that does not parse is returned as is,
// so a caller's odd value is never silently dropped.
func encodeAddressHeader(s string) string {
	addr, err := mail.ParseAddress(s)
	if err != nil {
		return s
	}
	return addr.String()
}

// quotedPrintable encodes a text body as quoted-printable with CRLF line ends
// and no line longer than 76 characters.
func quotedPrintable(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var buf bytes.Buffer
	w := quotedprintable.NewWriter(&buf)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	out := strings.ReplaceAll(buf.String(), "\r\n", "\n")
	return strings.ReplaceAll(out, "\n", "\r\n")
}

// textPart renders one text/* MIME part, quoted-printable encoded.
func textPart(contentType, body string) string {
	return "Content-Type: " + contentType + "; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n\r\n" +
		quotedPrintable(body)
}

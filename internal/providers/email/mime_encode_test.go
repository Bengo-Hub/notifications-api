package email

import (
	"io"
	"mime/quotedprintable"
	"strings"
	"testing"
)

func TestNewBoundaryIsRandomAndSafe(t *testing.T) {
	a, b := newBoundary(), newBoundary()
	if a == b {
		t.Fatal("boundaries must differ per message")
	}
	if strings.ContainsAny(a, " \r\n\"") || len(a) > 70 {
		t.Fatalf("boundary %q is not a valid RFC 2046 token", a)
	}
}

func TestEncodeHeaderText(t *testing.T) {
	if got := encodeHeaderText("Your invoice is ready"); got != "Your invoice is ready" {
		t.Errorf("ASCII subject changed: %q", got)
	}
	got := encodeHeaderText("Ankara – Mwezi wa Novemba")
	if !strings.HasPrefix(got, "=?utf-8?q?") {
		t.Errorf("non-ASCII subject not RFC 2047 encoded: %q", got)
	}
}

func TestEncodeAddressHeader(t *testing.T) {
	if got := encodeAddressHeader("Codevertex Africa <no-reply@codevertexafrica.com>"); got != `"Codevertex Africa" <no-reply@codevertexafrica.com>` {
		t.Errorf("unexpected ASCII address rendering: %q", got)
	}
	if got := encodeAddressHeader("Café Ünïcode <a@b.co>"); !strings.Contains(got, "=?utf-8?") || !strings.HasSuffix(got, "<a@b.co>") {
		t.Errorf("display name not encoded: %q", got)
	}
	if got := encodeAddressHeader("not an address"); got != "not an address" {
		t.Errorf("unparseable value must pass through: %q", got)
	}
}

func TestQuotedPrintableKeepsLinesShortAndRoundTrips(t *testing.T) {
	long := "<p>" + strings.Repeat("héllo wörld ", 400) + "</p>\r\nsecond line"
	enc := quotedPrintable(long)
	for _, line := range strings.Split(enc, "\r\n") {
		if len(line) > 76 {
			t.Fatalf("encoded line longer than 76 chars: %d", len(line))
		}
	}
	if strings.Contains(strings.ReplaceAll(enc, "\r\n", ""), "\n") {
		t.Fatal("bare LF in encoded output")
	}
	dec, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(enc)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(dec), "\r\n", "\n") != strings.ReplaceAll(long, "\r\n", "\n") {
		t.Fatal("quoted-printable body does not decode back to the original")
	}
}

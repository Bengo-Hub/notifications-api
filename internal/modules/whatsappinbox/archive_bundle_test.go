package whatsappinbox

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
)

func bundleFixture(convs, perConv, bodyLen int) []archiveConversation {
	base := time.Date(2026, 11, 3, 8, 0, 0, 0, nairobi)
	var out []archiveConversation
	for c := range convs {
		conv := &ent.WhatsAppConversation{ID: uuid.New(), CustomerWaID: "2547000000" + string(rune('0'+c%10)), CustomerName: "Customer"}
		ac := archiveConversation{Conv: conv}
		for i := range perConv {
			body := strings.Repeat(uuid.NewString(), bodyLen/36+1)[:bodyLen]
			ac.Messages = append(ac.Messages, &ent.WhatsAppMessage{ID: uuid.New(), ConversationID: conv.ID, Direction: "inbound", MessageType: "text", Body: body, CreatedAt: base.Add(time.Duration(i) * time.Minute)})
		}
		out = append(out, ac)
	}
	return out
}

func TestArchivePartsFitTheCapAndCoverEveryMessage(t *testing.T) {
	period := archivePeriod{From: time.Date(2026, 11, 1, 0, 0, 0, 0, nairobi), To: time.Date(2026, 12, 1, 0, 0, 0, 0, nairobi)}
	convs := bundleFixture(5, 60, 700)
	const capBytes = 32 << 10
	parts, err := buildArchiveParts(convs, period, capBytes, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) < 2 {
		t.Fatalf("expected a split, got %d part", len(parts))
	}
	seen := map[uuid.UUID]int{}
	for i, p := range parts {
		if len(p.Zip) > capBytes {
			t.Fatalf("part %d is %d bytes, over the cap", i+1, len(p.Zip))
		}
		if !strings.Contains(p.Filename, "-of-") {
			t.Fatalf("filename %q", p.Filename)
		}
		for _, id := range p.MessageIDs {
			seen[id]++
		}
	}
	if len(seen) != 300 {
		t.Fatalf("covered %d of 300 messages", len(seen))
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("message %s in %d parts", id, n)
		}
	}

	// More parts than allowed is refused, so nothing is sent or deleted.
	if _, err := buildArchiveParts(convs, period, capBytes, 1); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("want ErrArchiveTooLarge, got %v", err)
	}
}

package whatsappinbox

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/serviceconfig"
	"github.com/bengobox/notifications-api/internal/ent/whatsappmessage"
	"github.com/bengobox/notifications-api/internal/providers/gdrive"
	"github.com/bengobox/notifications-api/internal/testdb"
)

type savedFile struct {
	name string
	zip  []byte
}

// fakeStore is a Drive in memory.
type fakeStore struct {
	disconnected bool
	last         string
	saveErr      func(call int, filename string) error
	calls        int
	files        []savedFile
	failures     []error
}

func (s *fakeStore) Connected(context.Context, uuid.UUID) (bool, string, error) {
	return !s.disconnected, s.last, nil
}

func (s *fakeStore) Save(_ context.Context, _ uuid.UUID, filename string, b []byte) error {
	s.calls++
	if s.saveErr != nil {
		if err := s.saveErr(s.calls, filename); err != nil {
			return err
		}
	}
	s.files = append(s.files, savedFile{filename, b})
	return nil
}

func (s *fakeStore) Record(_ context.Context, _ uuid.UUID, month string, failure error) error {
	if failure != nil {
		s.failures = append(s.failures, failure)
		return nil
	}
	s.last = max(s.last, month)
	return nil
}

func (s *fakeStore) names() []string {
	out := []string{}
	for _, f := range s.files {
		out = append(out, f.name)
	}
	return out
}

var nairobi = time.FixedZone("EAT", 3*60*60)

// firstOfDecember is when the runs below happen.
var firstOfDecember = time.Date(2026, 12, 1, 2, 0, 0, 0, nairobi)

type archiveFixture struct {
	client *ent.Client
	tenant uuid.UUID
	conv   *ent.WhatsAppConversation
}

func newArchiveFixture(t *testing.T, deleting bool) archiveFixture {
	t.Helper()
	client := testdb.Open(t).Client
	tenant := uuid.New()
	conv, err := client.WhatsAppConversation.Create().
		SetTenantID(tenant).SetPhoneNumberID("pn-1").SetCustomerWaID("254712345678").SetCustomerName("Amina Otieno").
		Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f := archiveFixture{client: client, tenant: tenant, conv: conv}
	if deleting {
		if err := client.ServiceConfig.Create().SetTenantID(tenant).SetConfigKey(ArchiveEnabledKey).SetConfigValue("true").Exec(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f archiveFixture) message(t *testing.T, at time.Time, body string) uuid.UUID {
	t.Helper()
	m, err := f.client.WhatsAppMessage.Create().
		SetConversationID(f.conv.ID).SetTenantID(f.tenant).SetDirection(whatsappmessage.DirectionInbound).
		SetBody(body).SetCreatedAt(at).
		Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}

func (f archiveFixture) remaining(t *testing.T) int {
	t.Helper()
	n, err := f.client.WhatsAppMessage.Query().Where(whatsappmessage.TenantID(f.tenant)).Count(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f archiveFixture) archiver(s ArchiveStore) *Archiver {
	return &Archiver{
		Client: f.client, Store: s, Log: zap.NewNop(), Location: nairobi,
		Sleep: func(context.Context, time.Duration) error { return nil },
	}
}

// On 1 December every older month goes to the Drive in its own file, oldest first, and is deleted.
// December stays, and so does the conversation.
func TestArchiveStoresOldMonthsAndDeletesThem(t *testing.T) {
	f := newArchiveFixture(t, true)
	ctx := context.Background()
	f.message(t, time.Date(2026, 8, 20, 9, 0, 0, 0, nairobi), "august")
	f.message(t, time.Date(2026, 11, 1, 0, 0, 0, 0, nairobi), "first minute of november")
	f.message(t, time.Date(2026, 11, 30, 23, 59, 0, 0, nairobi), "=SUM(A1) last of november")
	dec := f.message(t, time.Date(2026, 12, 1, 0, 0, 30, 0, nairobi), "december")

	store := &fakeStore{}
	res := f.archiver(store).RunMonthly(ctx, firstOfDecember)
	if len(res) != 1 || res[0].Err != nil || res[0].Messages != 3 || res[0].Deleted != 3 || !slices.Equal(res[0].Months, []string{"2026-08", "2026-11"}) {
		t.Fatalf("result %+v", res)
	}
	if !slices.Equal(store.names(), []string{"whatsapp-inbox-2026-08.zip", "whatsapp-inbox-2026-11.zip"}) {
		t.Fatalf("files %v", store.names())
	}
	files := unzip(t, store.files[1].zip)
	csv := files["254712345678-amina-otieno/messages.csv"]
	if !strings.Contains(csv, "first minute of november") || !strings.Contains(csv, "'=SUM(A1)") || strings.Contains(csv, "august") {
		t.Fatalf("csv:\n%s", csv)
	}
	if _, ok := files["254712345678-amina-otieno/messages.json"]; !ok {
		t.Fatal("no json file")
	}
	if _, err := f.client.WhatsAppMessage.Get(ctx, dec); err != nil || f.remaining(t) != 1 {
		t.Fatalf("december should stay: %v, %d left", err, f.remaining(t))
	}
	if _, err := f.client.WhatsAppConversation.Get(ctx, f.conv.ID); err != nil {
		t.Fatalf("conversation deleted: %v", err)
	}

	// The next day there is nothing left to do.
	if again := f.archiver(store).RunMonthly(ctx, firstOfDecember.Add(24*time.Hour)); len(store.files) != 2 || len(again) != 0 && again[0].Skipped == "" {
		t.Fatalf("second run: %+v, %d files", again, len(store.files))
	}
}

// With deleting off (the default) months are stored once and nothing is deleted. Switching it on
// later stores what is still here again before deleting, so no message goes without a fresh copy.
func TestArchiveKeepsMessagesUntilDeletingIsOn(t *testing.T) {
	if DefaultArchiveEnabled {
		t.Fatal("deleting must be off by default")
	}
	f := newArchiveFixture(t, false)
	ctx := context.Background()
	f.message(t, time.Date(2026, 10, 5, 9, 0, 0, 0, nairobi), "october")
	f.message(t, time.Date(2026, 11, 5, 9, 0, 0, 0, nairobi), "november")
	store := &fakeStore{}
	a := f.archiver(store)
	if res := a.ArchiveTenant(ctx, f.tenant, firstOfDecember); res.Err != nil || res.Files != 2 || res.Deleted != 0 || f.remaining(t) != 2 {
		t.Fatalf("first run %+v", res)
	}
	if res := a.ArchiveTenant(ctx, f.tenant, firstOfDecember.Add(24*time.Hour)); res.Skipped == "" || len(store.files) != 2 {
		t.Fatalf("second run %+v", res)
	}
	if err := f.client.ServiceConfig.Create().SetConfigKey(ArchiveEnabledKey).SetConfigValue("true").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if res := a.ArchiveTenant(ctx, f.tenant, firstOfDecember.Add(48*time.Hour)); res.Err != nil || res.Deleted != 2 || len(store.files) != 4 || f.remaining(t) != 0 {
		t.Fatalf("deleting on %+v, %d files", res, len(store.files))
	}
}

// A business without a Drive keeps everything, also with deleting on.
func TestArchiveWithoutDriveDeletesNothing(t *testing.T) {
	f := newArchiveFixture(t, true)
	f.message(t, time.Date(2026, 11, 5, 9, 0, 0, 0, nairobi), "keep me")
	store := &fakeStore{disconnected: true}
	res := f.archiver(store).ArchiveTenant(context.Background(), f.tenant, firstOfDecember)
	if res.Skipped == "" || store.calls != 0 || f.remaining(t) != 1 {
		t.Fatalf("result %+v", res)
	}
}

// Every attempt failing means nothing is deleted, after a bounded number of tries, and later
// months wait.
func TestArchiveUploadFailureDeletesNothing(t *testing.T) {
	f := newArchiveFixture(t, true)
	f.message(t, time.Date(2026, 10, 5, 9, 0, 0, 0, nairobi), "keep me")
	f.message(t, time.Date(2026, 11, 5, 9, 0, 0, 0, nairobi), "keep me too")
	store := &fakeStore{saveErr: func(int, string) error { return errors.New("503") }}
	res := f.archiver(store).ArchiveTenant(context.Background(), f.tenant, firstOfDecember)
	if res.Err == nil || res.Deleted != 0 || store.calls != 3 || len(store.failures) != 1 || f.remaining(t) != 2 {
		t.Fatalf("result %+v, %d calls", res, store.calls)
	}
}

// A transient failure is retried; a removed access is not.
func TestArchiveRetries(t *testing.T) {
	f := newArchiveFixture(t, true)
	f.message(t, time.Date(2026, 11, 5, 9, 0, 0, 0, nairobi), "hello")
	gone := &fakeStore{saveErr: func(int, string) error { return gdrive.ErrAccessRevoked }}
	if res := f.archiver(gone).ArchiveTenant(context.Background(), f.tenant, firstOfDecember); !errors.Is(res.Err, gdrive.ErrAccessRevoked) || gone.calls != 1 || f.remaining(t) != 1 {
		t.Fatalf("removed access %+v, %d calls", res, gone.calls)
	}
	store := &fakeStore{saveErr: func(call int, _ string) error {
		if call == 1 {
			return errors.New("timeout")
		}
		return nil
	}}
	if res := f.archiver(store).ArchiveTenant(context.Background(), f.tenant, firstOfDecember); res.Err != nil || res.Deleted != 1 || store.calls != 2 {
		t.Fatalf("result %+v, %d calls", res, store.calls)
	}
}

// One failed file of a split month keeps every message, the ones already stored included.
func TestArchiveSplitPartFailureDeletesNothing(t *testing.T) {
	f := newArchiveFixture(t, true)
	for i := range 40 {
		f.message(t, time.Date(2026, 11, 2, 9, i, 0, 0, nairobi), strings.Repeat(uuid.NewString(), 40))
	}
	store := &fakeStore{saveErr: func(_ int, name string) error {
		if strings.Contains(name, "-part2-of-") {
			return errors.New("rejected")
		}
		return nil
	}}
	a := f.archiver(store)
	a.MaxFileBytes = 16 << 10
	res := a.ArchiveTenant(context.Background(), f.tenant, firstOfDecember)
	if res.Err == nil || len(store.files) != 1 || res.Deleted != 0 || f.remaining(t) != 40 {
		t.Fatalf("result %+v, remaining %d", res, f.remaining(t))
	}
}

// A retention of 2 months keeps November on 1 December. A tenant row overrides the platform's.
func TestArchiveSettings(t *testing.T) {
	f := newArchiveFixture(t, true)
	ctx := context.Background()
	f.message(t, time.Date(2026, 10, 5, 9, 0, 0, 0, nairobi), "october")
	f.message(t, time.Date(2026, 11, 5, 9, 0, 0, 0, nairobi), "november")
	if err := f.client.ServiceConfig.Create().SetConfigKey(ArchiveRetentionKey).SetConfigValue("2").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.client.ServiceConfig.Create().SetConfigKey(ArchiveEnabledKey).SetConfigValue("true").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.client.ServiceConfig.Update().Where(serviceconfig.TenantIDEQ(f.tenant), serviceconfig.ConfigKeyEQ(ArchiveEnabledKey)).SetConfigValue("false").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	res := f.archiver(&fakeStore{}).ArchiveTenant(ctx, f.tenant, firstOfDecember)
	if res.Err != nil || !slices.Equal(res.Months, []string{"2026-10"}) || res.Deleted != 0 {
		t.Fatalf("result %+v", res)
	}
}

func unzip(t *testing.T, b []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[f.Name] = string(data)
	}
	return out
}

package whatsappinbox

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/serviceconfig"
	"github.com/bengobox/notifications-api/internal/ent/whatsappmessage"
	"github.com/bengobox/notifications-api/internal/providers/email"
	"github.com/bengobox/notifications-api/internal/testdb"
)

type sentArchive struct {
	to      []string
	subject string
	att     email.Attachment
}

type fakeMailer struct {
	fail  int // the first fail calls error
	calls int
	sent  []sentArchive
}

func (m *fakeMailer) SendArchive(_ context.Context, _ uuid.UUID, to []string, subject, _, _ string, att email.Attachment) error {
	m.calls++
	if m.calls <= m.fail {
		return errors.New("smtp: 451 try again later")
	}
	m.sent = append(m.sent, sentArchive{to: to, subject: subject, att: att})
	return nil
}

type fakeDirectory struct{ emails []string }

func (d fakeDirectory) ArchiveRecipients(context.Context, uuid.UUID) (ArchiveRecipients, error) {
	return ArchiveRecipients{Emails: d.emails, BusinessName: "Amani Shop"}, nil
}

var nairobi = time.FixedZone("EAT", 3*60*60)

type archiveFixture struct {
	client *ent.Client
	tenant uuid.UUID
	conv   *ent.WhatsAppConversation
}

func newArchiveFixture(t *testing.T) archiveFixture {
	t.Helper()
	client := testdb.Open(t).Client
	tenant := uuid.New()
	conv, err := client.WhatsAppConversation.Create().
		SetTenantID(tenant).SetPhoneNumberID("pn-1").SetCustomerWaID("254712345678").SetCustomerName("Amina Otieno").
		Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The archive is off by default until the legal clause is published; these tests switch it
	// on for their tenant.
	if err := client.ServiceConfig.Create().SetTenantID(tenant).SetConfigKey(ArchiveEnabledKey).SetConfigValue("true").Exec(context.Background()); err != nil {
		t.Fatal(err)
	}
	return archiveFixture{client: client, tenant: tenant, conv: conv}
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

func (f archiveFixture) archiver(m ArchiveMailer) *Archiver {
	return &Archiver{
		Client: f.client, Mailer: m, Directory: fakeDirectory{emails: []string{"owner@amani.test"}},
		Log: zap.NewNop(), Location: nairobi,
		Sleep: func(context.Context, time.Duration) error { return nil },
	}
}

// On 1 December only November is emailed and deleted: October (older) and December (current)
// stay, and the conversation row stays.
func TestArchiveEmailsAndDeletesOnlyLastMonth(t *testing.T) {
	f := newArchiveFixture(t)
	ctx := context.Background()
	oct := f.message(t, time.Date(2026, 10, 20, 9, 0, 0, 0, nairobi), "october")
	f.message(t, time.Date(2026, 11, 1, 0, 0, 0, 0, nairobi), "first minute of november")
	f.message(t, time.Date(2026, 11, 30, 23, 59, 0, 0, nairobi), "=SUM(A1) last of november")
	dec := f.message(t, time.Date(2026, 12, 1, 0, 0, 30, 0, nairobi), "december")

	mailer := &fakeMailer{}
	now := time.Date(2026, 12, 1, 2, 0, 0, 0, nairobi)
	res := f.archiver(mailer).RunMonthly(ctx, now)
	if len(res) != 1 || res[0].Err != nil || res[0].Month != "2026-11" || res[0].Messages != 2 || res[0].Deleted != 2 {
		t.Fatalf("result %+v", res)
	}
	if len(mailer.sent) != 1 || mailer.sent[0].to[0] != "owner@amani.test" || !strings.Contains(mailer.sent[0].subject, "November 2026") {
		t.Fatalf("sent %+v", mailer.sent)
	}
	files := unzip(t, mailer.sent[0].att.Content)
	csv := files["254712345678-amina-otieno/messages.csv"]
	if !strings.Contains(csv, "first minute of november") || !strings.Contains(csv, "'=SUM(A1)") || strings.Contains(csv, "october") {
		t.Fatalf("csv:\n%s", csv)
	}
	if _, ok := files["254712345678-amina-otieno/messages.json"]; !ok {
		t.Fatalf("no json in %v", keys(files))
	}
	for _, id := range []uuid.UUID{oct, dec} {
		if _, err := f.client.WhatsAppMessage.Get(ctx, id); err != nil {
			t.Fatalf("message %s should stay: %v", id, err)
		}
	}
	if _, err := f.client.WhatsAppConversation.Get(ctx, f.conv.ID); err != nil {
		t.Fatalf("conversation deleted: %v", err)
	}

	// A second run the same month finds nothing left and sends nothing.
	again := f.archiver(mailer).RunMonthly(ctx, now.Add(24*time.Hour))
	if len(mailer.sent) != 1 {
		t.Fatalf("re-run sent again: %+v", again)
	}
	if f.remaining(t) != 2 {
		t.Fatalf("remaining %d", f.remaining(t))
	}
}

// Every attempt failing means nothing is deleted, after a bounded number of tries.
func TestArchiveEmailFailureDeletesNothing(t *testing.T) {
	f := newArchiveFixture(t)
	f.message(t, time.Date(2026, 11, 5, 9, 0, 0, 0, nairobi), "keep me")
	mailer := &fakeMailer{fail: 100}
	a := f.archiver(mailer)
	a.SendAttempts = 3
	res := a.ArchiveTenant(context.Background(), f.tenant, time.Date(2026, 12, 1, 2, 0, 0, 0, nairobi))
	if res.Err == nil || res.Deleted != 0 {
		t.Fatalf("result %+v", res)
	}
	if mailer.calls != 3 {
		t.Fatalf("attempts %d, want 3", mailer.calls)
	}
	if f.remaining(t) != 1 {
		t.Fatal("a message was deleted although the email failed")
	}
}

// A transient failure is retried and the archive then goes through.
func TestArchiveRetriesThenDeletes(t *testing.T) {
	f := newArchiveFixture(t)
	f.message(t, time.Date(2026, 11, 5, 9, 0, 0, 0, nairobi), "hello")
	mailer := &fakeMailer{fail: 1}
	res := f.archiver(mailer).ArchiveTenant(context.Background(), f.tenant, time.Date(2026, 12, 1, 2, 0, 0, 0, nairobi))
	if res.Err != nil || res.Deleted != 1 || mailer.calls != 2 {
		t.Fatalf("result %+v calls %d", res, mailer.calls)
	}
}

// One failed part of a split archive keeps every message, the parts already sent included.
func TestArchiveSplitPartFailureDeletesNothing(t *testing.T) {
	f := newArchiveFixture(t)
	for i := range 40 {
		f.message(t, time.Date(2026, 11, 2, 9, i, 0, 0, nairobi), strings.Repeat(uuid.NewString(), 40))
	}
	mailer := &splitFailMailer{failOn: 2}
	a := f.archiver(mailer)
	a.MaxAttachmentBytes = 16 << 10
	a.SendAttempts = 2
	res := a.ArchiveTenant(context.Background(), f.tenant, time.Date(2026, 12, 1, 2, 0, 0, 0, nairobi))
	if res.Err == nil || res.Parts < 2 || res.Deleted != 0 || f.remaining(t) != 40 {
		t.Fatalf("result %+v remaining %d", res, f.remaining(t))
	}
}

type splitFailMailer struct {
	failOn int // part number that always fails
	parts  int
}

func (m *splitFailMailer) SendArchive(_ context.Context, _ uuid.UUID, _ []string, subject, _, _ string, _ email.Attachment) error {
	if strings.Contains(subject, "(part 2 of") {
		return errors.New("rejected")
	}
	m.parts++
	return nil
}

// A tenant switched off keeps everything; a tenant row overrides the platform default.
func TestArchiveSettingSwitchesItOff(t *testing.T) {
	f := newArchiveFixture(t)
	ctx := context.Background()
	f.message(t, time.Date(2026, 11, 5, 9, 0, 0, 0, nairobi), "x")
	if err := f.client.ServiceConfig.Create().SetConfigKey(ArchiveEnabledKey).SetConfigValue("true").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.client.ServiceConfig.Update().Where(serviceconfig.TenantIDEQ(f.tenant), serviceconfig.ConfigKeyEQ(ArchiveEnabledKey)).SetConfigValue("false").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	mailer := &fakeMailer{}
	res := f.archiver(mailer).ArchiveTenant(ctx, f.tenant, time.Date(2026, 12, 1, 2, 0, 0, 0, nairobi))
	if res.Skipped == "" || len(mailer.sent) != 0 || f.remaining(t) != 1 {
		t.Fatalf("result %+v", res)
	}
}

// A retention of 2 months keeps November on 1 December and archives October.
func TestArchiveRetentionMonths(t *testing.T) {
	f := newArchiveFixture(t)
	ctx := context.Background()
	f.message(t, time.Date(2026, 10, 5, 9, 0, 0, 0, nairobi), "october")
	f.message(t, time.Date(2026, 11, 5, 9, 0, 0, 0, nairobi), "november")
	if err := f.client.ServiceConfig.Create().SetConfigKey(ArchiveRetentionKey).SetConfigValue("2").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	res := f.archiver(&fakeMailer{}).ArchiveTenant(ctx, f.tenant, time.Date(2026, 12, 1, 2, 0, 0, 0, nairobi))
	if res.Err != nil || res.Month != "2026-10" || res.Deleted != 1 {
		t.Fatalf("result %+v", res)
	}
}

func TestArchiveWithoutRecipientsDeletesNothing(t *testing.T) {
	f := newArchiveFixture(t)
	f.message(t, time.Date(2026, 11, 5, 9, 0, 0, 0, nairobi), "x")
	a := f.archiver(&fakeMailer{})
	a.Directory = fakeDirectory{}
	res := a.ArchiveTenant(context.Background(), f.tenant, time.Date(2026, 12, 1, 2, 0, 0, 0, nairobi))
	if !errors.Is(res.Err, ErrNoArchiveRecipients) || f.remaining(t) != 1 {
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

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// A run while the archive is off must not use up the month: switching it on later in the catch-up
// window still archives, and a repeat after that does nothing.
func TestArchiveSwitchedOnLaterStillRuns(t *testing.T) {
	f := newArchiveFixture(t)
	ctx := context.Background()
	f.message(t, time.Date(2026, 11, 5, 9, 0, 0, 0, nairobi), "x")
	setEnabled := func(v string) {
		t.Helper()
		if err := f.client.ServiceConfig.Update().
			Where(serviceconfig.TenantIDEQ(f.tenant), serviceconfig.ConfigKeyEQ(ArchiveEnabledKey)).
			SetConfigValue(v).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	mailer := &fakeMailer{}
	a := f.archiver(mailer)
	a.Redis = redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	a.defaults()

	setEnabled("false")
	if res := a.archiveTenantOnce(ctx, f.tenant, time.Date(2026, 12, 1, 2, 0, 0, 0, nairobi)); res.Skipped == "" || f.remaining(t) != 1 {
		t.Fatalf("switched off: %+v", res)
	}
	setEnabled("true")
	if res := a.archiveTenantOnce(ctx, f.tenant, time.Date(2026, 12, 3, 2, 0, 0, 0, nairobi)); res.Err != nil || res.Deleted != 1 {
		t.Fatalf("switched on: %+v", res)
	}
	if res := a.archiveTenantOnce(ctx, f.tenant, time.Date(2026, 12, 4, 2, 0, 0, 0, nairobi)); res.Skipped == "" || len(mailer.sent) != 1 {
		t.Fatalf("repeat: %+v, %d emails", res, len(mailer.sent))
	}
}

// With no setting anywhere the archive stays off until the legal clause is published.
func TestArchiveOffByDefault(t *testing.T) {
	if DefaultArchiveEnabled {
		t.Fatal("the archive must default to off")
	}
}

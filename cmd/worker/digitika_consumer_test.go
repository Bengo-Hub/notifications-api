package main

import (
	"bytes"
	"html/template"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/whatsapp/templatesync"
)

// A learner under 18 with a phone of their own and a parent with a phone and an email.
func minorPayload(extra map[string]any) map[string]any {
	p := map[string]any{
		"studentId": "DGT-ABCD2345", "studentName": "Clara Jessica Otieno", "studentEmail": "dgt-abcd2345@no-email.invalid",
		"studentPhone": "+254720336101", "guardianName": "Sarah Digo", "guardianEmail": "sarah@example.com", "guardianPhone": "+254708244385",
		"courseName": "Tech Explorers", "currency": "KES", "totalAmount": 8000.0, "portalLink": "https://codevertexafrica.com/digitika/success?reference=DGT-4-DGT-ABCD2345",
		"installmentNo": 2.0, "totalInstallments": 2.0, "amount": 4000.0, "amountPaid": 4000.0, "remainingBalance": 4000.0,
		"dueDate": "2026-11-15", "daysUntilDue": 3.0, "paymentPlan": "2-installments",
		"certificateNumber": "DGT-2026-000123", "certificateLink": "https://codevertexafrica.com/certificates/9f4c2a7e",
		"badgeKey": "scratch-l1-explorer", "badgeName": "Scratch Explorer", "badgeKind": "level", "badgeEmoji": "🏆",
		"badgeDescription": "Completed all ten sessions of Level 1.", "badgeIssuedOn": "2026-11-27", "badgeLink": "https://codevertexafrica.com/badges/c1b2a3",
	}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

// A project an instructor marked, as codevertex-website publishes it (digitika.project.marked).
func projectPayload(extra map[string]any) map[string]any {
	p := minorPayload(map[string]any{
		"courseName": "Scratch Programming Level 1", "projectTitle": "My Scratch Game",
		"score": 78.0, "maxScore": 100.0, "passed": true, "remarks": "Good use of loops.\nAdd a score next time.",
		"markedOn": "2026-12-23", "lessonLink": "https://codevertexafrica.com/digitika/course-1/learn?lesson=lesson-9",
		"assessmentId": "asmt-1",
	})
	for k, v := range extra {
		p[k] = v
	}
	return p
}

// A website contact form enquiry, as codevertex-website publishes it.
func enquiryPayload(extra map[string]any) map[string]any {
	p := map[string]any{
		"name": "Jane Achieng", "email": "jane@example.com", "phone": "+254712345678",
		"service": "pos", "serviceLabel": "POS and inventory", "message": "We run two shops in Kisumu.", "source": "contact",
	}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

func TestEnquiryRepliesToTheVisitorAndAlertsTheTeamByEmail(t *testing.T) {
	n, ok := buildContactReceived(enquiryPayload(nil))
	if !ok || len(n.Parties) != 1 {
		t.Fatalf("one visitor party: ok=%v parties=%d", ok, len(n.Parties))
	}
	wa := n.Parties[0].WhatsApp
	if wa == nil || wa.Name != "codevertex_enquiry_received_v2_btn" || wa.Button != "services" {
		t.Fatalf("visitor WhatsApp = %+v", wa)
	}
	if wa.Params[1] != "POS and inventory" {
		t.Errorf("the reply names the readable service, got %q", wa.Params[1])
	}

	old, _ := buildContactReceived(enquiryPayload(map[string]any{"serviceLabel": "", "service": ""}))
	if got := old.Parties[0].WhatsApp.Params[1]; got != "our services" {
		t.Errorf("no service falls back to a readable phrase, got %q", got)
	}

	cfg := &config.Config{}
	cfg.Events.PlatformAlertEmails = " team@example.com , ,bad-address, ops@example.com.invalid,owner@example.com"
	alerts := platformAlertParties(cfg, n)
	if len(alerts) != 2 {
		t.Fatalf("two usable alert addresses, got %d", len(alerts))
	}
	for _, a := range alerts {
		if len(a.Channels) != 1 || a.Channels[0] != "email" || a.WhatsApp != nil || a.TemplateID != "platform/website_enquiry" {
			t.Errorf("the team alert is email only on its own template: %+v", a)
		}
	}
	if alerts[0].Key == alerts[1].Key {
		t.Error("each alert address has its own idempotency key")
	}
	cfg.Events.PlatformAlertEmails = ""
	if len(platformAlertParties(cfg, n)) != 0 {
		t.Error("an empty PLATFORM_ALERT_EMAILS switches the alert off")
	}
	if other, _ := buildCertificateIssued(minorPayload(nil)); len(platformAlertParties(&config.Config{}, other)) != 0 {
		t.Error("notices without an alert template never email the team")
	}

	tpl, err := template.ParseFiles("../../templates/email/platform/website_enquiry.html")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := tpl.ExecuteTemplate(&out, "content", n.Data); err != nil {
		t.Fatal(err)
	}
	// html/template writes "+" as "&#43;", which mail clients show as "+".
	for _, want := range []string{"Jane Achieng", "254712345678", "POS and inventory", "two shops in Kisumu", "/admin/contacts"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("team alert lacks %q", want)
		}
	}
}

func partyByKey(n digitikaNotice, key string) *noticeParty {
	for i := range n.Parties {
		if n.Parties[i].Key == key {
			return &n.Parties[i]
		}
	}
	return nil
}

func TestMinorReminderReachesTheChildAndTheParentOnTheirOwnContacts(t *testing.T) {
	n, ok := buildInstallmentReminder(minorPayload(nil))
	if !ok || len(n.Parties) != 2 {
		t.Fatalf("a minor with both contacts has two parties: ok=%v parties=%d", ok, len(n.Parties))
	}
	child, parent := partyByKey(n, "student"), partyByKey(n, "guardian")
	if child == nil || parent == nil {
		t.Fatal("student and guardian parties expected")
	}
	// The child has no real email (placeholder), so only WhatsApp; the parent has both.
	cc, pc := partyContacts(*child), partyContacts(*parent)
	if _, has := cc["email"]; has || cc["whatsapp"] != "+254720336101" {
		t.Fatalf("child contacts = %v", cc)
	}
	if pc["email"] != "sarah@example.com" || pc["whatsapp"] != "+254708244385" {
		t.Fatalf("parent contacts = %v", pc)
	}
	// Each is greeted by name and worded for themselves.
	if child.Data["name"] != "Clara Jessica Otieno" || child.Data["for_student"] != "" {
		t.Fatalf("child data = %v", child.Data)
	}
	if parent.Data["name"] != "Sarah Digo" || parent.Data["for_student"] != "Clara Jessica Otieno" {
		t.Fatalf("parent data = %v", parent.Data)
	}
	if got := child.WhatsApp.Params[3]; got != "your" {
		t.Fatalf("the child reads your place, got %q", got)
	}
	if got := parent.WhatsApp.Params[3]; got != "Clara's" {
		t.Fatalf("the parent reads Clara's place, got %q", got)
	}
	if child.WhatsApp.Button != "digitika/success?reference=DGT-4-DGT-ABCD2345" {
		t.Fatalf("button suffix = %q", child.WhatsApp.Button)
	}
}

func TestReminderWordingFollowsDueDate(t *testing.T) {
	soon, _ := buildInstallmentReminder(minorPayload(nil))
	if soon.WATemplateID != "" || soon.Parties[0].WhatsApp.Name != "digitika_installment_reminder_v1_btn" || soon.Data["overdue"] != false {
		t.Fatalf("due soon: %+v", soon)
	}
	late, _ := buildInstallmentReminder(minorPayload(map[string]any{"daysUntilDue": -4.0}))
	if late.WATemplateID != "digitika/installment_overdue" || late.Parties[0].WhatsApp.Name != "digitika_installment_overdue_v1_btn" ||
		late.Data["overdue"] != true || late.Data["days_overdue"] != 4 {
		t.Fatalf("overdue: %+v", late)
	}
	if soon.Parties[0].WhatsApp.Params[5] != "15 Nov 2026" {
		t.Fatalf("the date reads for people, got %q", soon.Parties[0].WhatsApp.Params[5])
	}
}

func TestAnAdultWithNoGuardianGetsOneParty(t *testing.T) {
	n, ok := buildInstallmentReminder(minorPayload(map[string]any{
		"studentEmail": "adult@example.com", "guardianName": "", "guardianEmail": "", "guardianPhone": "",
	}))
	if !ok || len(n.Parties) != 1 || n.Parties[0].Key != "student" {
		t.Fatalf("adult parties = %+v", n.Parties)
	}
}

func TestOneSharedPhoneGetsOneMessage(t *testing.T) {
	n, _ := buildInstallmentReminder(minorPayload(map[string]any{"guardianPhone": "+254720336101", "guardianEmail": ""}))
	if len(n.Parties) != 1 {
		t.Fatalf("a guardian with only the child's own phone adds nothing: %+v", n.Parties)
	}
}

func TestNobodyToNotifyIsNotSent(t *testing.T) {
	_, ok := buildEnrollmentConfirmed(map[string]any{"studentName": "X", "studentEmail": "", "courseName": "C"})
	if ok {
		t.Fatal("no contact at all must not be reported as reachable")
	}
}

func TestReceiptHasAPaidInFullVariant(t *testing.T) {
	part, _ := buildInstallmentReceipt(minorPayload(nil))
	if part.WATemplateID != "" || part.Parties[0].WhatsApp.Name != "digitika_installment_receipt_v1_btn" || part.Data["remaining_balance"] != "4000" {
		t.Fatalf("part payment: %+v", part)
	}
	full, _ := buildInstallmentReceipt(minorPayload(map[string]any{"remainingBalance": 0.0}))
	if full.WATemplateID != "digitika/payment_complete" || full.Parties[0].WhatsApp.Name != "digitika_payment_complete_v1_btn" || full.Data["remaining_balance"] != "" {
		t.Fatalf("paid in full: %+v", full)
	}
}

func TestPortalAccountKeepsThePasswordOffWhatsApp(t *testing.T) {
	n, ok := buildPortalAccount(map[string]any{
		"accountRole": "parent", "name": "Sarah Digo", "email": "sarah@example.com", "phone": "+254708244385",
		"studentName": "Clara", "tempPassword": "Tmp-9x2Q", "loginUrl": "https://codevertexafrica.com/digitika/parent", "courseName": "Tech Explorers",
	})
	if !ok || len(n.Parties) != 1 {
		t.Fatalf("one account owner: %+v", n)
	}
	wa := n.Parties[0].WhatsApp
	for _, param := range wa.Params {
		if strings.Contains(param, "Tmp-9x2Q") {
			t.Fatal("a password must never be a WhatsApp parameter")
		}
	}
	if wa.Button != "digitika/parent" || n.Data["temp_password"] != "Tmp-9x2Q" {
		t.Fatalf("button %q, data %v", wa.Button, n.Data)
	}
}

func TestAccessCodeGoesFromThePlatformNumber(t *testing.T) {
	n, ok := buildAccessCode(map[string]any{"name": "Sarah", "phone": "+254708244385", "code": "482913", "ttlMinutes": 10.0})
	if !ok || n.Scope == "" || !n.Ungated || n.Parties[0].WhatsApp.Name != "auth_otp" || n.Parties[0].WhatsApp.Button != "482913" {
		t.Fatalf("access code = %+v", n)
	}
	if _, ok := buildAccessCode(map[string]any{"name": "Sarah", "code": "482913"}); ok {
		t.Fatal("a code with nowhere to go is not reachable")
	}
}

func TestButtonsStayOnTheDigitikaSite(t *testing.T) {
	if got := digitikaButton("https://codevertexafrica.com/student"); got != "student" {
		t.Fatalf("suffix = %q", got)
	}
	if got := digitikaButton("https://evil.example.com/student"); got != "" {
		t.Fatalf("a foreign link must not become a button, got %q", got)
	}
	if got := digitikaButton("https://codevertexafrica.com"); got != "" {
		t.Fatalf("the bare site has no suffix, got %q", got)
	}
}

// Every WhatsApp template a Digitika notice names exists in the manifest with exactly as many
// parameters as its body declares, and every button template carries its suffix, as Meta
// rejects anything else and the customer simply never gets the message.
func TestDigitikaWhatsAppTemplatesMatchTheManifest(t *testing.T) {
	defs, err := templatesync.LoadManifest()
	if err != nil {
		t.Fatal(err)
	}
	placeholder := regexp.MustCompile(`\{\{(\d+)\}\}`)
	declared := map[string]int{}
	for _, d := range defs {
		seen := map[string]bool{}
		for _, m := range placeholder.FindAllStringSubmatch(d.Body, -1) {
			seen[m[1]] = true
		}
		declared[d.Name] = len(seen)
	}
	payloads := map[string]map[string]any{
		"enrollment.confirmed": minorPayload(nil),
		"payment.succeeded":    minorPayload(nil),
		"payment.complete":     minorPayload(map[string]any{"remainingBalance": 0.0}),
		"installment.reminder": minorPayload(nil),
		"installment.overdue":  minorPayload(map[string]any{"daysUntilDue": -2.0}),
		"certificate.issued":   minorPayload(nil),
		"badge.awarded":        minorPayload(nil),
		"project.marked":       projectPayload(nil),
		"contact.received":     enquiryPayload(nil),
	}
	builders := map[string]func(map[string]any) (digitikaNotice, bool){
		"enrollment.confirmed": buildEnrollmentConfirmed, "payment.succeeded": buildInstallmentReceipt, "payment.complete": buildInstallmentReceipt,
		"installment.reminder": buildInstallmentReminder, "installment.overdue": buildInstallmentReminder, "certificate.issued": buildCertificateIssued,
		"contact.received": buildContactReceived, "badge.awarded": buildBadgeAwarded, "project.marked": buildProjectMarked,
	}
	for name, p := range payloads {
		n, _ := builders[name](p)
		for _, party := range n.Parties {
			wa := party.WhatsApp
			want, ok := declared[wa.Name]
			if !ok {
				t.Errorf("%s: template %q is not in templates.json", name, wa.Name)
				continue
			}
			if len(wa.Params) != want {
				t.Errorf("%s/%s: %q expects %d parameters, sends %d", name, party.Key, wa.Name, want, len(wa.Params))
			}
			for i, v := range wa.Params {
				if strings.TrimSpace(v) == "" || strings.ContainsAny(v, "\n\r") {
					t.Errorf("%s/%s: parameter %d of %q is empty or has a newline: %q", name, party.Key, i+1, wa.Name, v)
				}
			}
			if strings.HasSuffix(wa.Name, "_btn") && wa.Button == "" {
				t.Errorf("%s/%s: %q has no button suffix", name, party.Key, wa.Name)
			}
		}
		// The text file the free-form fallback renders exists for this notice.
		file := n.WATemplateID
		if file == "" {
			file = n.TemplateID
		}
		if _, err := os.Stat("../../templates/whatsapp/" + file + ".txt"); err != nil {
			t.Errorf("%s: missing WhatsApp text file for %s", name, file)
		}
		if _, err := os.Stat("../../templates/email/" + n.TemplateID + ".html"); err != nil {
			t.Errorf("%s: missing email template for %s", name, n.TemplateID)
		}
	}
	for _, name := range []string{"digitika_portal_account_v2_btn", "codevertex_enquiry_received_v2_btn"} {
		if _, ok := declared[name]; !ok {
			t.Errorf("%q is not in templates.json", name)
		}
	}
}

func TestDigitikaEmailsRenderForTheLearnerAndTheParent(t *testing.T) {
	render := func(id string, data map[string]any) string {
		tpl, err := template.ParseFiles("../../templates/email/" + id + ".html")
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := tpl.ExecuteTemplate(&out, "content", data); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	n, _ := buildInstallmentReminder(minorPayload(map[string]any{"daysUntilDue": -3.0}))
	data := func(p noticeParty) map[string]any {
		d := map[string]any{}
		for k, v := range n.Data {
			d[k] = v
		}
		for k, v := range p.Data {
			d[k] = v
		}
		return d
	}
	parent := render(n.TemplateID, data(*partyByKey(n, "guardian")))
	for _, want := range []string{"Hello Sarah Digo", "Clara Jessica Otieno's place", "overdue", "Overdue by 3 days", "15 Nov 2026", "KES 4000"} {
		if !strings.Contains(parent, want) {
			t.Errorf("parent reminder lacks %q", want)
		}
	}
	child := render(n.TemplateID, data(*partyByKey(n, "student")))
	if !strings.Contains(child, "your place in") || strings.Contains(child, "'s place") {
		t.Error("the learner's reminder is worded for them")
	}
	if strings.Contains(child, "Due in -") || strings.Contains(child, "-3 day") {
		t.Error("an overdue reminder must never say due in a negative number of days")
	}

	soon, _ := buildInstallmentReminder(minorPayload(map[string]any{"daysUntilDue": 0.0}))
	if out := render(soon.TemplateID, soon.Data); !strings.Contains(out, "Due today") {
		t.Error("a payment due today says so")
	}

	paid, _ := buildInstallmentReceipt(minorPayload(map[string]any{"remainingBalance": 0.0}))
	if out := render(paid.TemplateID, paid.Data); !strings.Contains(out, "Paid in full") {
		t.Error("a receipt that clears the balance says paid in full")
	}
	cert, _ := buildCertificateIssued(minorPayload(nil))
	if out := render(cert.TemplateID, cert.Data); !strings.Contains(out, "DGT-2026-000123") || strings.Contains(out, "Issued by") {
		t.Error("the certificate email shows its number, and no provider line for a Digitika certificate")
	}
	// A certificate held on the provider's LMS: the email names the provider and links there,
	// while WhatsApp (whose button domain is fixed) still goes to the Digitika verify page.
	icdl, ok := buildCertificateIssued(minorPayload(map[string]any{
		"certificateLink":       "https://icdl.example/verify/77",
		"certificateVerifyLink": "https://codevertexafrica.com/certificates/9f4c2a7e",
		"certificateProvider":   "ICDL",
	}))
	if !ok || icdl.Subject != "Your ICDL certificate: Tech Explorers" {
		t.Fatalf("provider subject %q", icdl.Subject)
	}
	if out := render(icdl.TemplateID, icdl.Data); !strings.Contains(out, "your ICDL certificate is ready") ||
		!strings.Contains(out, "https://icdl.example/verify/77") || !strings.Contains(out, "Issued by") {
		t.Error("the provider certificate email names ICDL and links to its page")
	}
	for _, party := range icdl.Parties {
		if party.WhatsApp != nil && party.WhatsApp.Button != "certificates/9f4c2a7e" {
			t.Errorf("%s: WhatsApp button %q, want the verify page", party.Key, party.WhatsApp.Button)
		}
	}
	// An event from before certificateVerifyLink, with a provider link, has no usable button.
	old, _ := buildCertificateIssued(minorPayload(map[string]any{"certificateLink": "https://icdl.example/verify/77"}))
	for _, party := range old.Parties {
		if party.WhatsApp != nil && party.WhatsApp.Button != "" {
			t.Errorf("%s: an off-site link must not become a button, got %q", party.Key, party.WhatsApp.Button)
		}
	}

	badge, _ := buildBadgeAwarded(minorPayload(nil))
	badgeData := func(key string) map[string]any {
		d := map[string]any{}
		for k, v := range badge.Data {
			d[k] = v
		}
		for k, v := range partyByKey(badge, key).Data {
			d[k] = v
		}
		return d
	}
	parentBadge := render(badge.TemplateID, badgeData("guardian"))
	for _, want := range []string{"Hello Sarah Digo", "learner record of Clara Jessica Otieno", "27 Nov 2026", "Scratch Explorer", "Tech Explorers", "badges/c1b2a3"} {
		if !strings.Contains(parentBadge, want) {
			t.Errorf("parent badge email lacks %q", want)
		}
	}
}

// A marked project tells the family the mark and the result. The notes go by email only, the
// WhatsApp button opens the lesson, and a mark with changes asked for says so plainly.
func TestProjectMarkedReachesTheFamily(t *testing.T) {
	n, ok := buildProjectMarked(projectPayload(nil))
	if !ok || n.Subject != "Project marked: My Scratch Game" || partyByKey(n, "guardian") == nil {
		t.Fatalf("ok=%v subject=%q", ok, n.Subject)
	}
	g := partyByKey(n, "guardian").WhatsApp
	if g.Name != "digitika_project_marked_v1_btn" || g.Button != "digitika/course-1/learn?lesson=lesson-9" ||
		g.Params[1] != "Clara Jessica Otieno" || g.Params[4] != "78 out of 100, a pass" {
		t.Errorf("guardian WhatsApp: %+v", g)
	}
	if s := partyByKey(n, "student").WhatsApp; s.Params[1] != "You" {
		t.Errorf("the learner reads \"You sent in\", got %q", s.Params[1])
	}

	render := func(n digitikaNotice, key string) string {
		tpl, err := template.ParseFiles("../../templates/email/" + n.TemplateID + ".html")
		if err != nil {
			t.Fatal(err)
		}
		d := map[string]any{}
		for k, v := range n.Data {
			d[k] = v
		}
		for k, v := range partyByKey(n, key).Data {
			d[k] = v
		}
		var out bytes.Buffer
		if err := tpl.ExecuteTemplate(&out, "content", d); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	parent := render(n, "guardian")
	for _, want := range []string{"Hello Sarah Digo", "The project Clara Jessica Otieno sent in", "23 Dec 2026", "78 out of 100", "Passed", "Good use of loops.", "learn?lesson=lesson-9"} {
		if !strings.Contains(parent, want) {
			t.Errorf("parent email lacks %q", want)
		}
	}
	if strings.Contains(parent, "send the link again") {
		t.Error("a pass does not ask for the work again")
	}

	redo, _ := buildProjectMarked(projectPayload(map[string]any{"score": 40.0, "passed": false, "remarks": "<b>more</b>"}))
	if wa := partyByKey(redo, "guardian").WhatsApp; wa.Params[4] != "40 out of 100, with changes asked for" {
		t.Errorf("changes asked for: %q", wa.Params[4])
	}
	child := render(redo, "student")
	for _, want := range []string{"The project you sent in", "Changes asked for", "send the link again", "&lt;b&gt;more&lt;/b&gt;"} {
		if !strings.Contains(child, want) {
			t.Errorf("learner email lacks %q", want)
		}
	}

	if _, ok := buildProjectMarked(projectPayload(map[string]any{"projectTitle": ""})); ok {
		t.Error("a notice without a project is not sent")
	}
	if _, ok := buildProjectMarked(projectPayload(map[string]any{"maxScore": 0.0})); ok {
		t.Error("a notice without a mark is not sent")
	}
}

// A badge reaches the learner and the guardian with a button on the Digitika site, and a
// notice without a badge name is never sent.
func TestBadgeAwardedReachesTheFamily(t *testing.T) {
	n, ok := buildBadgeAwarded(minorPayload(nil))
	if !ok || partyByKey(n, "guardian") == nil {
		t.Fatal("the guardian hears about the badge")
	}
	g := partyByKey(n, "guardian").WhatsApp
	if g.Button != "badges/c1b2a3" || g.Params[1] != "Clara Jessica Otieno" || g.Params[2] != "Scratch Explorer" || g.Params[4] != "27 Nov 2026" {
		t.Errorf("guardian WhatsApp: %+v", g)
	}
	if _, ok := buildBadgeAwarded(minorPayload(map[string]any{"badgeName": ""})); ok {
		t.Error("a badge notice without a badge is not sent")
	}
}

// A sales lead is acknowledged by MarketFlow too: the website keeps only WhatsApp and drops the team
// alert, so the visitor never gets two thank-you emails (owner, 2026-11-24).
func TestEnquiryChannelsAndTeamAlertFollowTheWebsite(t *testing.T) {
	n, ok := buildContactReceived(enquiryPayload(map[string]any{"channels": []any{"whatsapp"}, "teamAlert": false}))
	if !ok || len(n.Parties) != 1 || n.Parties[0].Email != "" || n.Parties[0].Phone == "" || n.AlertTemplateID != "" {
		t.Fatalf("whatsapp only, no alert: ok=%v %+v alert=%q", ok, n.Parties, n.AlertTemplateID)
	}
	none, ok := buildContactReceived(enquiryPayload(map[string]any{"channels": []any{}, "teamAlert": false}))
	if ok || len(none.Parties) != 0 {
		t.Fatalf("nothing to send must be skipped: ok=%v %+v", ok, none.Parties)
	}
	alertOnly, ok := buildContactReceived(enquiryPayload(map[string]any{"channels": []any{}}))
	if !ok || len(alertOnly.Parties) != 0 || alertOnly.AlertTemplateID == "" {
		t.Fatalf("team alert alone still goes: ok=%v %+v", ok, alertOnly)
	}
	full, _ := buildContactReceived(enquiryPayload(nil))
	if full.Parties[0].Email == "" || full.AlertTemplateID == "" {
		t.Fatalf("an event without the fields keeps email and the alert: %+v", full)
	}
}

package broadcasts

import (
	"context"
	"strings"

	"github.com/Bengo-Hub/httpware/contact"
	"github.com/Bengo-Hub/httpware/pii"

	"github.com/bengobox/notifications-api/internal/ent"
	entbroadcast "github.com/bengobox/notifications-api/internal/ent/broadcast"
	"github.com/bengobox/notifications-api/internal/modules/suppression"
)

// candidate is one person's chosen address on one channel.
type candidate struct {
	person     Person
	channel    string
	address    string
	first      string
	backups    []string
	reason     string // why nothing will be sent ("" = it will be)
	suppressed bool   // the address opted out
	excluded   bool   // the sender left this person out
	verified   bool   // the audience source (auth-api) vouches the email is the holder's own
}

// sendable is true when this candidate will actually be sent to.
func (c candidate) sendable() bool {
	return c.address != "" && !c.suppressed && !c.excluded && c.reason == ""
}

// excludedKeys are the people the sender unticked in the recipient review (metadata.excluded).
func excludedKeys(b *ent.Broadcast) map[string]bool {
	out := map[string]bool{}
	for _, k := range stringList(b.Metadata["excluded"]) {
		out[k] = true
	}
	return out
}

// selectCandidates is the one rule for who gets a broadcast on which address, used by the
// recipient review and the real send alike so what the sender sees is what goes out. Per person
// it takes the first valid email and phone in the resolver's order (owners and verified admins
// first), then picks channels from what is valid (personChannels). Someone with neither a valid
// email nor a valid phone is not in the list at all. Marketing consent and the sender's
// exclusions are applied on top.
//
// taken holds, per channel, the address hashes already given to someone in this broadcast and
// whose (person key) they went to. An address another person already holds is passed over for the
// next one on file, and the choice is recorded in taken as it goes. Without this, one admin who sits
// in many tenants (an FBO upline in each downline's tenant) was every tenant's first address, the
// recipient table kept one row per address, and every other tenant was dropped without a trace
// (Jamhuri broadcast, 12 Dec 2026). A person's own earlier row never counts as taken, so a page
// that is processed again picks the same address. nil means nothing is taken yet.
func selectCandidates(b *ent.Broadcast, people []Person, channels []string, taken map[string]map[string]string) []candidate {
	marketing := b.Class == entbroadcast.ClassMarketing
	greeting := isGreeting(b)
	attested, _ := b.Metadata["consent_attested"].(bool)
	excluded := excludedKeys(b)
	if taken == nil {
		taken = map[string]map[string]string{}
	}
	free := func(ch, addr, key string) bool {
		holder, ok := taken[ch][pii.HashAddress(addr)]
		return !ok || holder == key
	}
	claim := func(ch, addr, key string) {
		if taken[ch] == nil {
			taken[ch] = map[string]string{}
		}
		taken[ch][pii.HashAddress(addr)] = key
	}
	var cands []candidate
	for _, p := range people {
		email, emailFirst, emailVerified := firstValidEmail(p, func(a string) bool { return free("email", a, p.Key) })
		allPhones, phoneFirst := validPhones(p)
		// A business number (the tenant's or the outlet's) has no person behind it. The WhatsApp
		// greeting then said "Dear The Nook Busia BnB team" while the email to the same business
		// said "Dear Taka" (Christmas 2026), so the phone greets whoever the email greets.
		if phoneFirst == "" {
			phoneFirst = emailFirst
		}
		phoneFree := map[string]bool{}
		for _, ch := range []string{"whatsapp", "sms"} {
			if contains(channels, ch) {
				for _, n := range allPhones {
					if free(ch, n, p.Key) {
						phoneFree[n] = true
					}
				}
			}
		}
		var phones []string
		for _, n := range allPhones {
			if phoneFree[n] {
				phones = append(phones, n)
			}
		}
		offered := channels
		if marketing && p.WhatsAppRefused && email == "" && contains(channels, "sms") {
			offered = []string{"sms"} // a phone alone gets one channel, and WhatsApp is refused
		}
		for _, ch := range personChannels(offered, email != "", len(phones) > 0) {
			c := candidate{person: p, channel: ch, excluded: excluded[p.Key]}
			consent, basis, mayGreet := p.SMSConsent, p.SMSBasis, p.GreetPhone
			if ch == "email" {
				consent, basis, mayGreet = p.EmailConsent, p.EmailBasis, p.GreetEmail
				c.address, c.first, c.verified = email, emailFirst, emailVerified
			} else {
				c.address, c.first, c.backups = phones[0], phoneFirst, phones[1:]
			}
			reason := ""
			if !greeting || !mayGreet {
				reason = marketingBlocked(consent, basis, p.ConsentRecorded, attested)
			}
			if reason == "" && ch == "whatsapp" && p.WhatsAppRefused {
				reason = "said no to WhatsApp"
			}
			if marketing && reason != "" {
				c.address, c.backups, c.reason = "", nil, reason
			}
			if c.address != "" {
				claim(ch, c.address, p.Key)
			}
			cands = append(cands, c)
		}
	}
	return cands
}

// personChannels picks which of the broadcast's channels one person gets: every channel when both
// a valid email and a valid phone are on file, email alone when only the email is valid, and one
// phone channel (WhatsApp, else SMS) when only the phone is valid. No valid address: none.
func personChannels(channels []string, hasEmail, hasPhone bool) []string {
	switch {
	case hasEmail && hasPhone:
		return channels
	case hasEmail:
		if contains(channels, "email") {
			return []string{"email"}
		}
	case hasPhone:
		for _, ch := range []string{"whatsapp", "sms"} {
			if contains(channels, ch) {
				return []string{ch}
			}
		}
	}
	return nil
}

// firstValidEmail is the person's first email that normalises and that ok accepts (nil accepts
// all), with the name behind it. Addresses we mint ourselves (a phone sign-up's
// p2547...@placeholder.local) are never mailboxes and are passed over, so the person's next
// address or their phone is used instead.
func firstValidEmail(p Person, ok func(string) bool) (addr, first string, verified bool) {
	for _, a := range p.Emails {
		addr, err := contact.NormalizeEmail(a.Value)
		if err != nil || placeholderEmail(addr) || (ok != nil && !ok(addr)) {
			continue
		}
		return addr, a.FirstName, a.Verified
	}
	return "", "", false
}

// placeholderEmail is true for the synthetic addresses auth-api mints for phone and social
// sign-ups, and for reserved test domains: none of them receive mail.
func placeholderEmail(addr string) bool {
	e := strings.ToLower(addr)
	for _, suffix := range []string{".local", ".invalid", ".test", "@example.com"} {
		if strings.HasSuffix(e, suffix) {
			return true
		}
	}
	return false
}

// validPhones is every distinct valid number of the person in order (the first is used, the rest
// are backups), with the name behind the first.
func validPhones(p Person) ([]string, string) {
	var out []string
	first := ""
	seen := map[string]bool{}
	for _, a := range p.Phones {
		num, err := contact.NormalizePhone(a.Value, p.Region)
		if err != nil || seen[contact.SubscriberDigits(num)] {
			continue
		}
		seen[contact.SubscriberDigits(num)] = true
		if len(out) == 0 {
			first = a.FirstName
		}
		out = append(out, num)
	}
	return out, first
}

// markSuppressed flags candidates whose address opted out of this sender, one lookup per channel
// for the whole page.
func markSuppressed(ctx context.Context, supp *suppression.Service, b *ent.Broadcast, cands []candidate, channels []string) error {
	if supp == nil {
		return nil
	}
	marketing := b.Class == entbroadcast.ClassMarketing
	for _, ch := range channels {
		var hashes []string
		for _, c := range cands {
			if c.channel == ch && c.address != "" {
				hashes = append(hashes, pii.HashAddress(c.address))
			}
		}
		set, err := supp.Suppressed(ctx, b.TenantID, ch, hashes, marketing)
		if err != nil {
			return err
		}
		for i := range cands {
			if cands[i].channel == ch && cands[i].address != "" && set[pii.HashAddress(cands[i].address)] {
				cands[i].suppressed = true
			}
		}
	}
	return nil
}

// ReviewChannel is one channel of a person in the recipient review.
type ReviewChannel struct {
	Address string `json:"address"` // masked
	Sends   bool   `json:"sends"`
	Reason  string `json:"reason,omitempty"`
}

// ReviewRow is one person in the recipient review: who they are, whether the sender left them
// out, and per channel the (masked) address that would be used or why nothing would be sent.
type ReviewRow struct {
	Key          string                   `json:"key"`
	Name         string                   `json:"name"`
	BusinessName string                   `json:"business_name,omitempty"`
	Excluded     bool                     `json:"excluded"`
	Channels     map[string]ReviewChannel `json:"channels"`
}

// Review pages through a broadcast's audience as it would be sent now, for the sender to check
// and untick people before approving.
func Review(ctx context.Context, res Resolver, supp *suppression.Service, b *ent.Broadcast, after string, limit int) ([]ReviewRow, string, error) {
	channels := deliverableChannels(b.Channels)
	people, next, err := res.Page(ctx, b.Audience, b.TenantID, after, limit)
	if err != nil {
		return nil, "", err
	}
	cands := selectCandidates(b, people, channels, nil)
	if err := markSuppressed(ctx, supp, b, cands, channels); err != nil {
		return nil, "", err
	}
	rows := make([]ReviewRow, 0, len(people))
	index := map[string]int{}
	for _, c := range cands {
		i, ok := index[c.person.Key]
		if !ok {
			i = len(rows)
			index[c.person.Key] = i
			rows = append(rows, ReviewRow{Key: c.person.Key, Name: firstNonEmpty(c.first, c.person.Name, c.person.BusinessName),
				BusinessName: c.person.BusinessName, Excluded: c.excluded, Channels: map[string]ReviewChannel{}})
		}
		rc := ReviewChannel{Sends: c.sendable(), Reason: c.reason}
		if c.address != "" {
			rc.Address = pii.Mask(c.address)
		}
		if c.suppressed {
			rc.Reason = "opted out"
		}
		if c.excluded && rc.Reason == "" {
			rc.Reason = "left out"
		}
		if rows[i].Name == "" || (c.first != "" && rows[i].Name == c.person.BusinessName) {
			rows[i].Name = firstNonEmpty(c.first, c.person.Name, c.person.BusinessName)
		}
		rows[i].Channels[c.channel] = rc
	}
	// Everyone in the audience is listed, in the audience's order, even with no address on any
	// of the broadcast's channels: Hadia's hosts sign up with a phone only, so an email greeting
	// listed one person out of nine and the owner thought the others were missing (25 Dec
	// 2026). A channel a person does not get says why, instead of a bare "Not used" (owners
	// with no number on file looked like a bug, 23 Dec 2026).
	excluded := excludedKeys(b)
	out := make([]ReviewRow, 0, len(people))
	listed := map[string]bool{}
	for _, p := range people {
		if listed[p.Key] {
			continue
		}
		listed[p.Key] = true
		row := ReviewRow{Key: p.Key, Name: firstNonEmpty(p.Name, p.BusinessName), BusinessName: p.BusinessName,
			Excluded: excluded[p.Key], Channels: map[string]ReviewChannel{}}
		if i, ok := index[p.Key]; ok {
			row = rows[i]
		}
		for _, ch := range channels {
			if _, ok := row.Channels[ch]; !ok {
				row.Channels[ch] = ReviewChannel{Reason: missingChannelReason(p, ch, row.Channels)}
			}
		}
		out = append(out, row)
	}
	return out, next, nil
}

// missingChannelReason says why a person gets nothing on channel ch, which selectCandidates left
// out for them (personChannels): nothing on file, the other phone channel used instead, or the
// address already given to someone else in this broadcast.
func missingChannelReason(p Person, ch string, got map[string]ReviewChannel) string {
	if ch == "email" {
		if addr, _, _ := firstValidEmail(p, nil); addr == "" {
			return "no email on file"
		}
		return "email already used for another recipient"
	}
	if phones, _ := validPhones(p); len(phones) == 0 {
		return "no number on file"
	}
	if _, ok := got["whatsapp"]; ok && ch == "sms" {
		return "sent on WhatsApp instead"
	}
	return "number already used for another recipient"
}

// MaxExcluded caps how many people one broadcast can leave out by hand (kept in metadata); a
// larger cut is a segment, not a tick list.
const MaxExcluded = 5000

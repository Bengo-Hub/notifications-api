package providers

import (
	"context"
	"strconv"
	"strings"

	pcfg "github.com/bengobox/notifications-api/internal/providers/config"
)

// Provider scoping. Shared accounts (the platform's SMTP server, Africa's Talking account, Brevo
// key, Firebase project) are configured once at platform level and used by every tenant that has
// not brought its own. A tenant that brings its own account uses it as a whole.
//
// Credentials are never mixed across tiers. Provider settings are stored key by key and the
// generic loader merges them key by key, so a tenant that saved only its own SMTP host used to
// inherit the platform's SMTP username and password, which were then sent to the tenant's server
// at login. Resolution below picks one tier for the account (host + credentials) and only lets a
// tenant override presentation values (sender address, sender ID) on the platform account.

// SharedAccount describes an account used from the tier above (an outlet's business, then the
// platform) until a tenant or outlet brings its own. A scope owns the account once it saved a value
// for AccountKey; until then it may only set the Presentation keys (sender address or ID) on top.
type SharedAccount struct {
	AccountKey   string
	Presentation []string
}

// SharedAccounts are the providers ("channel/provider") resolved that way. WhatsApp is not one: a
// tenant without its own number is never sent through the platform tier's.
var SharedAccounts = map[string]SharedAccount{
	"email/smtp":         {AccountKey: "host", Presentation: []string{"from", "reply_to"}},
	"email/brevo":        {AccountKey: "api_key", Presentation: []string{"sender_email", "sender_name", "from", "reply_to"}},
	"sms/africastalking": {AccountKey: "api_key", Presentation: []string{"from"}},
}

// Whose account a send uses.
const (
	OwnerOutlet   = "outlet"
	OwnerBusiness = "business"
	OwnerPlatform = "platform"
)

// SenderAccount is whose account a send goes out from, and the address or sender ID it shows.
type SenderAccount struct {
	Owner string
	From  string
}

// SenderAccount works out the account a send for tenantID, and the outlet ctx carries, uses on a
// shared-account provider. It is empty for any other provider.
func (m *Manager) SenderAccount(ctx context.Context, tenantID, channel, provider string) SenderAccount {
	var (
		own bool
		out SenderAccount
	)
	switch channel + "/" + provider {
	case "email/smtp":
		a := m.smtpAccount(ctx, tenantID)
		own, out.From = a.Own, a.From
	case "email/brevo":
		var s pcfg.Settings
		s, own = m.brevoAccount(ctx, tenantID)
		out.From = firstNonEmpty(s["sender_email"], s["from"], m.cfg.DefaultEmailSender)
	case "sms/africastalking":
		var s pcfg.Settings
		s, own = m.smsAccount(ctx, tenantID)
		out.From = firstNonEmpty(s["from"], m.cfg.DefaultSMSSender)
	default:
		return SenderAccount{}
	}
	switch {
	case own && m.OutletHasAccount(ctx, tenantID, channel, provider):
		out.Owner = OwnerOutlet
	case own && tenantID != m.PlatformID:
		out.Owner = OwnerBusiness
	default:
		out.Owner = OwnerPlatform
	}
	return out
}

// smtpAccount is the SMTP account in force: a tenant's or outlet's own as a whole, else the
// platform's (DB, then env); never the platform's credentials against a tenant's host. A localhost
// tenant host outside development counts as unconfigured.
func (m *Manager) smtpAccount(ctx context.Context, tenantID string) smtpAccount {
	tenantOwn, platform, merged := m.scopedSettings(ctx, tenantID, "email", "smtp")
	return resolveSMTP(tenantOwn, platform, merged, smtpAccount{
		Host:     m.cfg.SMTPHost,
		Port:     strconv.Itoa(m.cfg.SMTPPort),
		Username: m.cfg.SMTPUsername,
		Password: m.cfg.SMTPPassword,
		From:     m.cfg.SMTPFrom,
		StartTLS: boolToStr(m.cfg.SMTPStartTLS),
	}, m.env == "development")
}

// brevoAccount is the Brevo account in force, and whether it is the tenant's or outlet's own.
func (m *Manager) brevoAccount(ctx context.Context, tenantID string) (pcfg.Settings, bool) {
	tenantOwn, platform, merged := m.scopedSettings(ctx, tenantID, "email", "brevo")
	return resolveKeyedAccount(tenantOwn, platform, merged, "api_key", nil,
		[]string{"sender_email", "sender_name", "from"}, map[string]string{"api_key": m.cfg.BrevoAPIKey})
}

// smsAccount is the Africa's Talking account in force, and whether it is the tenant's or outlet's
// own. The username belongs to the API key's account, so they resolve together; the sender ID may
// be the tenant's own on the platform account (registered there).
func (m *Manager) smsAccount(ctx context.Context, tenantID string) (pcfg.Settings, bool) {
	tenantOwn, platform, merged := m.scopedSettings(ctx, tenantID, "sms", "africastalking")
	return resolveKeyedAccount(tenantOwn, platform, merged, "api_key", []string{"username"}, []string{"from"},
		map[string]string{"api_key": m.cfg.AfricasTalkingKey, "username": m.cfg.AfricasTalkingUsername})
}

// scopedSettings returns the settings a tenant saved itself and the platform's, separately.
// merged is the loader's key-by-key merge, used to honour platform-managed (forced) values.
// When ctx carries an outlet (see outlet_scope.go), tenantOwn is that outlet's own account, or
// the tenant's for an outlet without one, and merged is read for the outlet too.
func (m *Manager) scopedSettings(ctx context.Context, tenantID, channel, provider string) (tenantOwn, platform, merged pcfg.Settings) {
	s := scope(ctx, tenantID, channel)
	merged, _ = pcfg.LoadScopedProviderSettings(ctx, m.dbCfg, s, m.env, channel, provider, m.decryptionKey, true)
	platform, _ = pcfg.LoadTenantOnlyProviderSettings(ctx, m.dbCfg, "platform", m.env, channel, provider, m.decryptionKey)
	if tenantID != "" && tenantID != "platform" {
		tenantOwn, _ = m.ownSettings(ctx, s, channel, provider)
	}
	return nonNilSettings(tenantOwn), nonNilSettings(platform), nonNilSettings(merged)
}

// ownsAccount reports whether the tenant's own value for the account's identifying key is the
// one in force (not overridden by a platform-managed value).
func ownsAccount(tenantOwn, merged pcfg.Settings, key string) bool {
	v := strings.TrimSpace(tenantOwn[key])
	return v != "" && strings.TrimSpace(merged[key]) == v
}

// smtpAccount resolves SMTP settings as one unit. envCfg supplies the platform's env fallback.
type smtpAccount struct {
	Host, Port, Username, Password, From, StartTLS, SSL string
	Own                                                 bool
}

func resolveSMTP(tenantOwn, platform, merged pcfg.Settings, env smtpAccount, dev bool) smtpAccount {
	if ownsAccount(tenantOwn, merged, "host") && (dev || !isLocalhost(tenantOwn["host"])) {
		return smtpAccount{
			Host:     tenantOwn["host"],
			Port:     firstNonEmpty(tenantOwn["port"], "587"),
			Username: tenantOwn["username"],
			Password: tenantOwn["password"],
			From:     firstNonEmpty(tenantOwn["from"], tenantOwn["username"]),
			StartTLS: tenantOwn["start_tls"],
			SSL:      tenantOwn["ssl"],
			Own:      true,
		}
	}
	return smtpAccount{
		Host:     firstNonEmpty(platform["host"], env.Host),
		Port:     firstNonEmpty(platform["port"], env.Port),
		Username: firstNonEmpty(platform["username"], env.Username),
		Password: firstNonEmpty(platform["password"], env.Password),
		// A tenant may send as its own address through the platform server (subject to the
		// server's sender policy); that is presentation, not a credential.
		From:     firstNonEmpty(tenantOwn["from"], platform["from"], env.From),
		StartTLS: firstNonEmpty(platform["start_tls"], env.StartTLS),
		SSL:      platform["ssl"],
	}
}

// resolveKeyedAccount resolves an API-key account (Africa's Talking, Brevo) as one unit: the
// tenant's own key with its own identity fields, else the platform's. presentation keys (sender
// ID / sender address / name) may still come from the tenant on the platform account.
func resolveKeyedAccount(tenantOwn, platform, merged pcfg.Settings, keyField string, identity, presentation []string, env map[string]string) (pcfg.Settings, bool) {
	out := pcfg.Settings{}
	if ownsAccount(tenantOwn, merged, keyField) {
		out[keyField] = tenantOwn[keyField]
		for _, k := range append(append([]string{}, identity...), presentation...) {
			out[k] = tenantOwn[k]
		}
		return out, true
	}
	out[keyField] = firstNonEmpty(platform[keyField], env[keyField])
	for _, k := range identity {
		out[k] = firstNonEmpty(platform[k], env[k])
	}
	for _, k := range presentation {
		out[k] = firstNonEmpty(tenantOwn[k], platform[k], env[k])
	}
	return out, false
}

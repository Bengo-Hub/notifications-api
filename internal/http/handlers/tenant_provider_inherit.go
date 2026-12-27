package handlers

import (
	"sort"
	"strings"

	"github.com/bengobox/notifications-api/internal/encryption"
	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/providers"
)

// settingRow is one saved provider setting, reduced to what the inheritance view needs.
type settingRow struct {
	Key     string
	Value   string
	Secret  bool
	Managed bool // platform-managed: forced on every tenant
}

func settingRows(rows []*ent.ProviderSetting) []settingRow {
	out := make([]settingRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, settingRow{
			Key:     r.Key,
			Value:   r.Value,
			Secret:  r.IsSecret || r.IsEncrypted || encryption.IsSecret(r.Key),
			Managed: r.IsPlatformManaged,
		})
	}
	return out
}

// savedValues are the non-empty settings of a scope by key, bookkeeping rows ("_preferred") left out.
func savedValues(rows []settingRow) map[string]string {
	out := map[string]string{}
	for _, r := range rows {
		if v := strings.TrimSpace(r.Value); v != "" && !strings.HasPrefix(r.Key, "_") {
			out[r.Key] = v
		}
	}
	return out
}

// inheritedSettings is what a tenant or outlet without its own account sends with.
type inheritedSettings struct {
	// From is whose account is used: "platform", or "business" for an outlet of a business that has
	// its own. "" when the scope has its own account (or there is nothing to inherit).
	From string
	// Effective holds the non-secret values in force: the account's, with the scope's own
	// presentation values on top. Never a password or API key.
	Effective map[string]string
	// Keys are the keys of Effective whose value is inherited.
	Keys []string
}

// ownsAccount reports whether the values saved for a scope are an account of its own that is in
// force: they hold the account key, and no platform-managed value overrides it.
func ownsAccount(acct providers.SharedAccount, own map[string]string, platformRows []settingRow) bool {
	v := own[acct.AccountKey]
	if v == "" {
		return false
	}
	for _, r := range platformRows {
		if r.Managed && r.Key == acct.AccountKey {
			if forced := strings.TrimSpace(r.Value); forced != "" && forced != v {
				return false
			}
		}
	}
	return true
}

// inheritedProviderSettings works out whether the tenant's provider settings come from the
// platform tier and which values are in force. reveal shows the platform account's identity (SMTP
// host, port, username, SMS username); without it, which is every caller but a platform owner, only
// the presentation values are returned, so a tenant never reads the platform's account details.
func inheritedProviderSettings(providerType, providerName string, tenantRows, platformRows []settingRow, reveal bool) inheritedSettings {
	acct, ok := providers.SharedAccounts[providerType+"/"+providerName]
	own := savedValues(tenantRows)
	if !ok || ownsAccount(acct, own, platformRows) {
		return inheritedSettings{}
	}
	return inheritFrom(providers.OwnerPlatform, acct, own, platformRows, reveal)
}

// inheritedOutletSettings is inheritedProviderSettings for one outlet of a business: without an
// account of its own it uses the business's, and the platform's when the business has none either,
// with the business's sender values (as Manager.ownSettings resolves a send). The business's
// host and username are hidden like the platform's: the reader may manage this outlet only.
func inheritedOutletSettings(providerType, providerName string, outletRows, businessRows, platformRows []settingRow, reveal bool) inheritedSettings {
	acct, ok := providers.SharedAccounts[providerType+"/"+providerName]
	own := savedValues(outletRows)
	if !ok || ownsAccount(acct, own, platformRows) {
		return inheritedSettings{}
	}
	business := savedValues(businessRows)
	if ownsAccount(acct, business, platformRows) {
		return inheritFrom(providers.OwnerBusiness, acct, own, businessRows, reveal)
	}
	out := inheritFrom(providers.OwnerPlatform, acct, own, platformRows, reveal)
	if out.From == "" {
		return out
	}
	for _, k := range acct.Presentation {
		if business[k] == "" || own[k] != "" {
			continue
		}
		if _, listed := out.Effective[k]; !listed {
			out.Keys = append(out.Keys, k)
		}
		out.Effective[k] = business[k]
	}
	sort.Strings(out.Keys)
	return out
}

// inheritFrom lists the values of an inherited account, with own's presentation values on top.
func inheritFrom(from string, acct providers.SharedAccount, own map[string]string, rows []settingRow, reveal bool) inheritedSettings {
	presentation := map[string]bool{}
	for _, k := range acct.Presentation {
		presentation[k] = true
	}
	effective := map[string]string{}
	keys := []string{}
	configured := false
	for _, r := range rows {
		v := strings.TrimSpace(r.Value)
		if v == "" || strings.HasPrefix(r.Key, "_") {
			continue
		}
		configured = true
		if r.Secret {
			continue
		}
		if presentation[r.Key] && own[r.Key] != "" && !r.Managed {
			continue // the scope's own sender value, added below
		}
		if !presentation[r.Key] && !reveal {
			continue
		}
		effective[r.Key] = v
		keys = append(keys, r.Key)
	}
	if !configured {
		return inheritedSettings{} // nothing saved to inherit
	}
	for k := range presentation {
		if _, set := effective[k]; !set && own[k] != "" {
			effective[k] = own[k]
		}
	}
	sort.Strings(keys)
	return inheritedSettings{From: from, Effective: effective, Keys: keys}
}

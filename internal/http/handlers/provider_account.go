package handlers

import (
	"context"
	"fmt"

	"github.com/bengobox/notifications-api/internal/encryption"
	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/predicate"
	"github.com/bengobox/notifications-api/internal/ent/providersetting"
)

// maskedValue stands in for a saved secret on the settings pages. Sent back, it means "unchanged".
const maskedValue = "••••••••"

// providerAccount is one saved email, SMS, WhatsApp or push account: the platform's, a business's
// or an outlet's.
type providerAccount struct {
	tenantID, outletID         string
	environment                string
	providerType, providerName string
	platform                   bool
	// match finds the rows that hold the account's settings today.
	match []predicate.ProviderSetting
	// secret and managed mark keys on top of the known secrets and what is already saved.
	secret, managed map[string]bool
}

type accountValue struct {
	value                      string
	secret, encrypted, managed bool
}

// merge is the account after a save: a key left out, empty or masked keeps its saved value, a new
// secret is encrypted.
func (a providerAccount) merge(ctx context.Context, keys *encryption.KeyProvider, saved []*ent.ProviderSetting, settings map[string]string) (map[string]accountValue, error) {
	next := make(map[string]accountValue, len(saved)+len(settings))
	for _, row := range saved {
		if row.Value != "" {
			next[row.Key] = accountValue{value: row.Value, secret: row.IsSecret, encrypted: row.IsEncrypted, managed: row.IsPlatformManaged}
		}
	}
	for k, v := range settings {
		val := next[k]
		val.secret = val.secret || a.secret[k] || encryption.IsSecret(k)
		val.managed = val.managed || a.managed[k]
		if v != "" && v != maskedValue {
			val.value, val.encrypted = v, false
			if val.secret {
				enc, ok, err := keys.Encrypt(ctx, v)
				if err != nil {
					return nil, fmt.Errorf("encrypt %s: %w", k, err)
				}
				val.value, val.encrypted = enc, ok
			}
		}
		if val.value != "" {
			next[k] = val
		}
	}
	return next, nil
}

// save replaces the account's rows in one transaction, so a save that fails halfway leaves the old
// ones, passwords included. also runs in the same transaction; nil runs nothing.
func (a providerAccount) save(ctx context.Context, client *ent.Client, keys *encryption.KeyProvider, saved []*ent.ProviderSetting, settings map[string]string, also func(*ent.Tx) error) error {
	next, err := a.merge(ctx, keys, saved, settings)
	if err != nil {
		return err
	}
	tx, err := client.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // does nothing after the commit
	if _, err := tx.ProviderSetting.Delete().Where(a.match...).Exec(ctx); err != nil {
		return fmt.Errorf("remove the old rows: %w", err)
	}
	for k, v := range next {
		if err := a.row(tx, k).
			SetValue(v.value).
			SetIsSecret(v.secret).
			SetIsEncrypted(v.encrypted).
			SetIsPlatformManaged(v.managed).
			Exec(ctx); err != nil {
			return fmt.Errorf("write %s: %w", k, err)
		}
	}
	if also != nil {
		if err := also(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// row starts an active row of the account.
func (a providerAccount) row(tx *ent.Tx, key string) *ent.ProviderSettingCreate {
	return tx.ProviderSetting.Create().
		SetTenantID(a.tenantID).
		SetOutletID(a.outletID).
		SetChannel(a.providerType).
		SetProvider(a.providerName).
		SetProviderType(a.providerType).
		SetProviderName(a.providerName).
		SetEnvironment(a.environment).
		SetKey(key).
		SetIsPlatform(a.platform).
		SetIsActive(true).
		SetStatus("active")
}

// markConfigured keeps the "_config" row that lists a platform account, and its ID, switched on.
func (a providerAccount) markConfigured(ctx context.Context, tx *ent.Tx) error {
	n, err := tx.ProviderSetting.Update().
		Where(
			providersetting.TenantID(a.tenantID),
			providersetting.IsPlatform(a.platform),
			providersetting.EnvironmentEQ(a.environment),
			providersetting.ProviderType(a.providerType),
			providersetting.ProviderName(a.providerName),
			providersetting.KeyEQ("_config"),
		).
		SetIsActive(true).
		SetStatus("active").
		Save(ctx)
	if err != nil || n > 0 {
		return err
	}
	return a.row(tx, "_config").SetValue("configured").Exec(ctx)
}

// platformAccounts lists the platform's accounts found in rows, one per "_config" row. Sending
// reads the credential rows, so they say whether an account is on; its "_config" row can be out of
// date.
func platformAccounts(rows []*ent.ProviderSetting) []providerResponse {
	type account struct{ environment, providerType, providerName string }
	of := func(s *ent.ProviderSetting) account {
		return account{s.Environment, s.ProviderType, s.ProviderName}
	}
	on := map[account]bool{}
	for _, s := range rows {
		if s.Key != "_config" {
			on[of(s)] = on[of(s)] || (s.IsActive && s.Value != "")
		}
	}
	result := make([]providerResponse, 0, len(on))
	for _, s := range rows {
		if s.Key != "_config" {
			continue
		}
		p := providerResponse{
			ID: s.ID, ProviderType: s.ProviderType, ProviderName: s.ProviderName,
			Environment: s.Environment, IsActive: s.IsActive, Status: s.Status,
		}
		if active, saved := on[of(s)]; saved {
			p.IsActive, p.Status = active, "inactive"
			if active {
				p.Status = "active"
			}
		}
		result = append(result, p)
	}
	return result
}

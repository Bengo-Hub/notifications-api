package whatsappinbox

import (
	"context"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/serviceconfig"
)

// ServiceConfig keys of the monthly inbox backup. The platform row (tenant_id NULL) is the
// default for every tenant, a tenant row overrides it; with neither, the defaults below apply.
const (
	// ArchiveEnabledKey switches deleting on or off ("true"/"false"): messages stored in the
	// business's Drive are then deleted from our database. The backup itself runs for every
	// business that connected a Drive, whatever this says.
	ArchiveEnabledKey = "whatsapp.inbox_archive.enabled"
	// ArchiveRetentionKey is how many calendar months of messages stay on our servers, the
	// current month included. 1 keeps only the current month: from the 1st the previous month is
	// stored and, with deleting on, removed.
	ArchiveRetentionKey = "whatsapp.inbox_archive.retention_months"

	// Off until the Terms and Privacy clause that announces it is published. The platform admin
	// turns it on in platform settings once the clause is live.
	DefaultArchiveEnabled   = false
	DefaultArchiveRetention = 1
	MaxArchiveRetention     = 24
)

// ArchiveSettings is the effective backup setting for one tenant.
type ArchiveSettings struct {
	DeleteAfterBackup bool
	RetentionMonths   int
}

// LoadArchiveSettings resolves the tenant row, then the platform row, then the defaults. A read
// error is returned so the job skips the tenant this run instead of guessing.
func LoadArchiveSettings(ctx context.Context, client *ent.Client, tenantID uuid.UUID) (ArchiveSettings, error) {
	out := ArchiveSettings{DeleteAfterBackup: DefaultArchiveEnabled, RetentionMonths: DefaultArchiveRetention}
	enabled, err := configValue(ctx, client, tenantID, ArchiveEnabledKey)
	if err != nil {
		return out, err
	}
	if enabled != "" {
		if b, perr := strconv.ParseBool(strings.TrimSpace(enabled)); perr == nil {
			out.DeleteAfterBackup = b
		}
	}
	retention, err := configValue(ctx, client, tenantID, ArchiveRetentionKey)
	if err != nil {
		return out, err
	}
	if retention != "" {
		if n, perr := strconv.Atoi(strings.TrimSpace(retention)); perr == nil {
			out.RetentionMonths = n
		}
	}
	if out.RetentionMonths < 1 {
		out.RetentionMonths = 1
	}
	if out.RetentionMonths > MaxArchiveRetention {
		out.RetentionMonths = MaxArchiveRetention
	}
	return out, nil
}

// configValue returns the tenant's value for key, else the platform's, else "".
func configValue(ctx context.Context, client *ent.Client, tenantID uuid.UUID, key string) (string, error) {
	row, err := client.ServiceConfig.Query().
		Where(serviceconfig.ConfigKeyEQ(key), serviceconfig.TenantIDEQ(tenantID)).
		First(ctx)
	if err == nil {
		return row.ConfigValue, nil
	}
	if !ent.IsNotFound(err) {
		return "", err
	}
	row, err = client.ServiceConfig.Query().
		Where(serviceconfig.ConfigKeyEQ(key), serviceconfig.TenantIDIsNil()).
		First(ctx)
	if err == nil {
		return row.ConfigValue, nil
	}
	if !ent.IsNotFound(err) {
		return "", err
	}
	return "", nil
}

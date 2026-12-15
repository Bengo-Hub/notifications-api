package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/modules/broadcasts"
	"github.com/bengobox/notifications-api/internal/modules/whatsappinbox"
	"github.com/bengobox/notifications-api/internal/providers"
	"github.com/bengobox/notifications-api/internal/providers/email"
)

// archiveAdminsPerTenant caps the addresses one archive goes to.
const archiveAdminsPerTenant = 5

// startInboxArchive runs the monthly WhatsApp inbox archive (see whatsappinbox.Archiver).
func startInboxArchive(ctx context.Context, client *ent.Client, pm *providers.Manager, cfg *config.Config, platformID string, rdb redis.UniversalClient, logg *zap.Logger) {
	if cfg.Services.AuthAPI == "" || cfg.Security.APIKey == "" {
		logg.Warn("whatsapp inbox archive not started: auth-api url or internal key missing (no admin emails)")
		return
	}
	a := &whatsappinbox.Archiver{
		Client:    client,
		Mailer:    &archiveMailer{pm: pm, platformID: platformID},
		Directory: &archiveDirectory{reach: &broadcasts.AuthReach{BaseURL: cfg.Services.AuthAPI, APIKey: cfg.Security.APIKey, HTTP: &http.Client{Timeout: 10 * time.Second}}},
		Redis:     rdb,
		Log:       logg.Named("inbox-archive"),
	}
	a.Start(ctx)
}

// archiveMailer sends from the platform's email account: Codevertex holds the data and sends the
// business its copy.
type archiveMailer struct {
	pm         *providers.Manager
	platformID string
}

func (m *archiveMailer) SendArchive(ctx context.Context, _ uuid.UUID, to []string, subject, html, text string, att email.Attachment) error {
	prov, err := m.pm.GetEmailProvider(ctx, m.platformID, "")
	if err != nil {
		return fmt.Errorf("email provider: %w", err)
	}
	return prov.SendEmail(ctx, "", to, nil, nil, "", subject, html, text, []email.Attachment{att})
}

// archiveDirectory reads a tenant's owner and admin emails from auth-api's reach list.
type archiveDirectory struct {
	reach *broadcasts.AuthReach
}

func (d *archiveDirectory) ArchiveRecipients(ctx context.Context, tenantID uuid.UUID) (whatsappinbox.ArchiveRecipients, error) {
	var out whatsappinbox.ArchiveRecipients
	people, _, err := d.reach.Page(ctx, map[string]any{"filters": map[string]any{"tenant_ids": []any{tenantID.String()}, "include_demo": true}}, nil, "", 5)
	if err != nil {
		return out, err
	}
	out.Emails, out.BusinessName = archiveAddresses(people)
	return out, nil
}

// archiveAddresses keeps the owner, admin and tenant contact emails, deduplicated and capped.
func archiveAddresses(people []broadcasts.Person) ([]string, string) {
	var emails []string
	name := ""
	seen := map[string]bool{}
	for _, p := range people {
		if name == "" {
			name = p.BusinessName
		}
		for _, e := range p.Emails {
			v := strings.ToLower(strings.TrimSpace(e.Value))
			if v == "" || seen[v] || len(emails) >= archiveAdminsPerTenant {
				continue
			}
			if e.Source == "owner" || e.Source == "admin" || e.Source == "tenant" {
				seen[v] = true
				emails = append(emails, v)
			}
		}
	}
	return emails, name
}

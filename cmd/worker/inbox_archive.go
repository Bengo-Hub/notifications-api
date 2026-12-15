package main

import (
	"context"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/config"
	"github.com/bengobox/notifications-api/internal/encryption"
	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/modules/whatsappinbox"
	"github.com/bengobox/notifications-api/internal/providers/gdrive"
)

// startInboxArchive runs the WhatsApp inbox backup to each business's Google Drive (see
// whatsappinbox.Archiver).
func startInboxArchive(ctx context.Context, client *ent.Client, keys *encryption.KeyProvider, cfg *config.Config, rdb redis.UniversalClient, logg *zap.Logger) {
	log := logg.Named("inbox-backup")
	drive := &gdrive.Client{ClientID: cfg.Services.GoogleDriveClientID, ClientSecret: cfg.Services.GoogleDriveClientSecret, RedirectURL: cfg.Services.GoogleDriveRedirectURL}
	if !drive.Configured() {
		log.Info("whatsapp inbox backup not started: no google drive client configured")
		return
	}
	a := &whatsappinbox.Archiver{
		Client: client,
		Store:  &whatsappinbox.DriveBackup{Client: client, Keys: keys, Drive: drive, Redis: rdb, Log: log},
		Redis:  rdb,
		Log:    log,
	}
	a.Start(ctx)
}

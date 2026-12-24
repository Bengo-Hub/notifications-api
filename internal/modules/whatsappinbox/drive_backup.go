package whatsappinbox

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/bengobox/notifications-api/internal/encryption"
	"github.com/bengobox/notifications-api/internal/ent"
	"github.com/bengobox/notifications-api/internal/ent/predicate"
	"github.com/bengobox/notifications-api/internal/ent/providersetting"
	"github.com/bengobox/notifications-api/internal/providers/gdrive"
)

// The Google Drive a business's owner or admin connected for the inbox backup: one per tenant. The
// connection is one encrypted provider setting, the state of the last backup another.

const (
	backupProviderType = "inbox_backup"
	backupProviderName = "google_drive"
	backupConnKey      = "refresh_token" // in encryption.SecretKeys
	backupStatusKey    = "backup_status"
	backupFolder       = "Codevertex WhatsApp inbox backup"

	backupStatePrefix = "notifications:whatsapp:inbox-backup:state:"
	backupStateTTL    = 10 * time.Minute
)

var (
	// ErrBackupUnavailable means this server has no Google client, encryption key or Redis.
	ErrBackupUnavailable = errors.New("google drive backup is not set up on this server")
	// ErrNoBackup means the tenant has no Drive connected.
	ErrNoBackup = errors.New("no google drive connected")
	// ErrBadBackupState means the consent was not started by this person, or too long ago.
	ErrBadBackupState = errors.New("the google sign-in has expired or was not started here")
)

type backupConnection struct {
	RefreshToken string    `json:"refresh_token"`
	Account      string    `json:"account"`
	FolderID     string    `json:"folder_id"`
	ConnectedBy  uuid.UUID `json:"connected_by"`
	ConnectedAt  time.Time `json:"connected_at"`
}

type backupState struct {
	LastMonth string    `json:"last_month,omitempty"` // newest month stored, "2026-11"
	LastAt    time.Time `json:"last_at,omitzero"`
	// Problem is "reconnect" when Google no longer accepts the connection, "failed" for any other
	// failed backup, empty after a good one.
	Problem string `json:"problem,omitempty"`
}

// BackupStatus is what the inbox shows about the tenant's backup.
type BackupStatus struct {
	Available   bool       `json:"available"`
	Connected   bool       `json:"connected"`
	Account     string     `json:"account,omitempty"`
	ConnectedAt *time.Time `json:"connected_at,omitempty"`
	LastMonth   string     `json:"last_month,omitempty"`
	LastAt      *time.Time `json:"last_at,omitempty"`
	Problem     string     `json:"problem,omitempty"`
}

// DriveBackup connects tenants to Google Drive and stores their archives there.
type DriveBackup struct {
	Client *ent.Client
	Keys   *encryption.KeyProvider
	Drive  *gdrive.Client // the environment's client; the saved one comes first, see drive
	Redis  redis.UniversalClient // holds a started consent; nil switches connecting off
	Log    *zap.Logger
}

// Status reports the tenant's connection.
func (b *DriveBackup) Status(ctx context.Context, tenantID uuid.UUID) (BackupStatus, error) {
	out := BackupStatus{Available: b.available(ctx)}
	conn, err := b.connection(ctx, tenantID)
	if errors.Is(err, ErrNoBackup) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Connected, out.Account, out.ConnectedAt = true, conn.Account, &conn.ConnectedAt
	st, err := b.state(ctx, tenantID)
	if err != nil {
		return out, err
	}
	out.LastMonth, out.Problem = st.LastMonth, st.Problem
	if !st.LastAt.IsZero() {
		out.LastAt = &st.LastAt
	}
	return out, nil
}

func (b *DriveBackup) available(ctx context.Context) bool {
	return b.drive(ctx).Configured() && b.Redis != nil && b.Keys != nil && b.Keys.Configured(ctx)
}

// Start returns Google's consent page for this person and tenant.
func (b *DriveBackup) Start(ctx context.Context, tenantID, userID uuid.UUID) (string, error) {
	if !b.available(ctx) {
		return "", ErrBackupUnavailable
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	state := base64.RawURLEncoding.EncodeToString(raw)
	if err := b.Redis.Set(ctx, backupStatePrefix+state, backupStateOwner(tenantID, userID), backupStateTTL).Err(); err != nil {
		return "", fmt.Errorf("store google sign-in: %w", err)
	}
	return b.drive(ctx).AuthURL(state), nil
}

func backupStateOwner(tenantID, userID uuid.UUID) string {
	return tenantID.String() + ":" + userID.String()
}

// Finish stores the connection after the consent. The state works once, and only for the person and
// tenant that started it.
func (b *DriveBackup) Finish(ctx context.Context, tenantID, userID uuid.UUID, state, code string) error {
	if !b.available(ctx) {
		return ErrBackupUnavailable
	}
	owner, err := b.Redis.GetDel(ctx, backupStatePrefix+state).Result()
	if errors.Is(err, redis.Nil) || (err == nil && owner != backupStateOwner(tenantID, userID)) {
		return ErrBadBackupState
	}
	if err != nil {
		return fmt.Errorf("read google sign-in: %w", err)
	}
	refresh, access, err := b.drive(ctx).Exchange(ctx, code)
	if err != nil {
		return err
	}
	account, err := b.Drive.Account(ctx, access)
	if err != nil {
		return err
	}
	folder, err := b.Drive.EnsureFolder(ctx, access, "", backupFolder)
	if err != nil {
		return err
	}
	conn := backupConnection{RefreshToken: refresh, Account: account, FolderID: folder, ConnectedBy: userID, ConnectedAt: time.Now().UTC()}
	if err := b.saveConnection(ctx, tenantID, conn); err != nil {
		return err
	}
	// A new Drive starts empty, so every month still on our servers goes there again.
	return b.saveState(ctx, tenantID, backupState{})
}

// Disconnect forgets the connection and ends the access at Google. The files stay in the Drive.
func (b *DriveBackup) Disconnect(ctx context.Context, tenantID uuid.UUID) error {
	conn, err := b.connection(ctx, tenantID)
	if errors.Is(err, ErrNoBackup) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := b.Client.ProviderSetting.Delete().Where(b.rows(tenantID)...).Exec(ctx); err != nil {
		return fmt.Errorf("delete backup connection: %w", err)
	}
	if err := b.Drive.Revoke(ctx, conn.RefreshToken); err != nil && b.Log != nil {
		b.Log.Warn("inbox backup: google did not confirm the revoke", zap.String("tenant_id", tenantID.String()), zap.Error(err))
	}
	return nil
}

// Save implements ArchiveStore: one file into the tenant's Drive, confirmed by its checksum.
func (b *DriveBackup) Save(ctx context.Context, tenantID uuid.UUID, filename string, zip []byte) error {
	conn, err := b.connection(ctx, tenantID)
	if err != nil {
		return err
	}
	access, err := b.drive(ctx).AccessToken(ctx, conn.RefreshToken)
	if err != nil {
		return err
	}
	folder, err := b.Drive.EnsureFolder(ctx, access, conn.FolderID, backupFolder)
	if err != nil {
		return err
	}
	if folder != conn.FolderID {
		conn.FolderID = folder
		if err := b.saveConnection(ctx, tenantID, conn); err != nil {
			return err
		}
	}
	return b.Drive.Upload(ctx, access, folder, filename, "application/zip", zip)
}

// Connected implements ArchiveStore.
func (b *DriveBackup) Connected(ctx context.Context, tenantID uuid.UUID) (bool, string, error) {
	if !b.drive(ctx).Configured() {
		return false, "", nil
	}
	_, err := b.connection(ctx, tenantID)
	if errors.Is(err, ErrNoBackup) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	st, err := b.state(ctx, tenantID)
	return err == nil, st.LastMonth, err
}

// Record implements ArchiveStore: month is the one just stored, or empty with the error of a failed
// backup.
func (b *DriveBackup) Record(ctx context.Context, tenantID uuid.UUID, month string, failure error) error {
	st, err := b.state(ctx, tenantID)
	if err != nil {
		return err
	}
	switch {
	case failure == nil:
		st.LastAt, st.Problem = time.Now().UTC(), ""
		st.LastMonth = max(st.LastMonth, month)
	case errors.Is(failure, gdrive.ErrAccessRevoked):
		st.Problem = "reconnect"
	default:
		st.Problem = "failed"
	}
	return b.saveState(ctx, tenantID, st)
}

// drive is the Google client with the credentials a platform owner saved on the Platform Providers
// page. They are read on every use, so a change works without a restart. Without a saved pair the
// environment's client is used.
func (b *DriveBackup) drive(ctx context.Context) *gdrive.Client {
	if b.Drive == nil {
		return nil
	}
	rows, err := b.Client.ProviderSetting.Query().Where(
		providersetting.TenantID("platform"), providersetting.IsPlatform(true), providersetting.IsActive(true),
		providersetting.ProviderType(backupProviderType), providersetting.ProviderName(backupProviderName),
		providersetting.KeyIn("client_id", "client_secret", "redirect_url")).All(ctx)
	if err != nil {
		if b.Log != nil {
			b.Log.Warn("inbox backup: saved google client not read, using the environment's", zap.Error(err))
		}
		return b.Drive
	}
	saved := map[string]string{}
	for _, row := range rows {
		v := row.Value
		if row.IsEncrypted && b.Keys != nil {
			v = b.Keys.Decrypt(ctx, v)
		}
		saved[row.Key] = strings.TrimSpace(v)
	}
	if saved["client_id"] == "" || saved["client_secret"] == "" {
		return b.Drive
	}
	c := *b.Drive
	c.ClientID, c.ClientSecret = saved["client_id"], saved["client_secret"]
	if saved["redirect_url"] != "" {
		c.RedirectURL = saved["redirect_url"]
	}
	return &c
}

func (b *DriveBackup) rows(tenantID uuid.UUID) []predicate.ProviderSetting {
	return []predicate.ProviderSetting{
		providersetting.TenantID(tenantID.String()),
		providersetting.OutletIDEQ(""),
		providersetting.ProviderType(backupProviderType),
		providersetting.ProviderName(backupProviderName),
	}
}

func (b *DriveBackup) connection(ctx context.Context, tenantID uuid.UUID) (backupConnection, error) {
	var conn backupConnection
	row, err := b.Client.ProviderSetting.Query().Where(append(b.rows(tenantID), providersetting.KeyEQ(backupConnKey))...).First(ctx)
	if ent.IsNotFound(err) {
		return conn, ErrNoBackup
	}
	if err != nil {
		return conn, fmt.Errorf("read backup connection: %w", err)
	}
	if err := json.Unmarshal([]byte(b.Keys.Decrypt(ctx, row.Value)), &conn); err != nil {
		return conn, fmt.Errorf("read backup connection: %w", err)
	}
	return conn, nil
}

func (b *DriveBackup) saveConnection(ctx context.Context, tenantID uuid.UUID, conn backupConnection) error {
	raw, err := json.Marshal(conn)
	if err != nil {
		return err
	}
	enc, ok, err := b.Keys.Encrypt(ctx, string(raw))
	if err != nil {
		return fmt.Errorf("encrypt backup connection: %w", err)
	}
	if !ok {
		return ErrBackupUnavailable // never store a token in plain text
	}
	return b.put(ctx, tenantID, backupConnKey, enc, true)
}

func (b *DriveBackup) state(ctx context.Context, tenantID uuid.UUID) (backupState, error) {
	var st backupState
	row, err := b.Client.ProviderSetting.Query().Where(append(b.rows(tenantID), providersetting.KeyEQ(backupStatusKey))...).First(ctx)
	if ent.IsNotFound(err) {
		return st, nil
	}
	if err != nil {
		return st, fmt.Errorf("read backup state: %w", err)
	}
	return st, json.Unmarshal([]byte(row.Value), &st)
}

func (b *DriveBackup) saveState(ctx context.Context, tenantID uuid.UUID, st backupState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return b.put(ctx, tenantID, backupStatusKey, string(raw), false)
}

func (b *DriveBackup) put(ctx context.Context, tenantID uuid.UUID, key, value string, secret bool) error {
	n, err := b.Client.ProviderSetting.Update().Where(append(b.rows(tenantID), providersetting.KeyEQ(key))...).SetValue(value).Save(ctx)
	if err == nil && n == 0 {
		err = b.Client.ProviderSetting.Create().SetTenantID(tenantID.String()).
			SetProviderType(backupProviderType).SetProviderName(backupProviderName).
			SetKey(key).SetValue(value).SetIsEncrypted(secret).SetIsSecret(secret).Exec(ctx)
	}
	if err != nil {
		return fmt.Errorf("save backup setting: %w", err)
	}
	return nil
}

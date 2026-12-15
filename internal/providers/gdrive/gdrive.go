// Package gdrive is the small part of Google's OAuth and Drive APIs the WhatsApp inbox backup needs:
// connect an account, keep access, and store files this app created (scope drive.file, so nothing
// else in the Drive is visible to us).
package gdrive

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Scope lets the app see and change only the files it created. Setup: docs/whatsapp-inbox-device-storage.md.
const Scope = "https://www.googleapis.com/auth/drive.file"

const folderType = "application/vnd.google-apps.folder"

var (
	// ErrAccessRevoked means Google no longer accepts the connection: the account holder removed
	// the access or it expired. Only connecting again helps.
	ErrAccessRevoked = errors.New("google drive access was removed")
	// ErrScopeMissing means the person did not tick the Drive permission on Google's page.
	ErrScopeMissing = errors.New("the google drive permission was not granted")
	// ErrUploadMismatch means Drive stored something else than what was sent.
	ErrUploadMismatch = errors.New("google drive did not confirm the uploaded file")
)

// Client talks to Google. The URL fields are for tests; empty means Google's own.
type Client struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	HTTP         *http.Client

	AuthBase  string // https://accounts.google.com
	TokenBase string // https://oauth2.googleapis.com
	APIBase   string // https://www.googleapis.com
}

// Configured reports whether the app has a Google OAuth client.
func (c *Client) Configured() bool {
	return c != nil && c.ClientID != "" && c.ClientSecret != "" && c.RedirectURL != ""
}

func or(v, def string) string {
	if v != "" {
		return v
	}
	return def
}

// AuthURL is Google's consent page. prompt=consent makes Google return a refresh token also to an
// account that has connected before.
func (c *Client) AuthURL(state string) string {
	q := url.Values{
		"client_id": {c.ClientID}, "redirect_uri": {c.RedirectURL}, "response_type": {"code"},
		"scope": {Scope}, "access_type": {"offline"}, "prompt": {"consent"}, "state": {state},
	}
	return or(c.AuthBase, "https://accounts.google.com") + "/o/oauth2/v2/auth?" + q.Encode()
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
}

func (c *Client) token(ctx context.Context, form url.Values) (tokenResponse, error) {
	form.Set("client_id", c.ClientID)
	form.Set("client_secret", c.ClientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, or(c.TokenBase, "https://oauth2.googleapis.com")+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http().Do(req)
	if err != nil {
		return tokenResponse{}, fmt.Errorf("google token: %w", err)
	}
	defer resp.Body.Close()
	var out tokenResponse
	derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	if out.Error == "invalid_grant" {
		return out, ErrAccessRevoked
	}
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("google token: status %d %s", resp.StatusCode, out.Error)
	}
	if derr != nil || out.AccessToken == "" {
		return out, errors.New("google token: no access token in the answer")
	}
	return out, nil
}

// Exchange turns the code of a finished consent into a refresh token and a first access token.
func (c *Client) Exchange(ctx context.Context, code string) (refresh, access string, err error) {
	t, err := c.token(ctx, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {c.RedirectURL}})
	if err != nil {
		return "", "", err
	}
	if !strings.Contains(" "+t.Scope+" ", " "+Scope+" ") {
		return "", "", ErrScopeMissing
	}
	if t.RefreshToken == "" {
		return "", "", errors.New("google token: no refresh token in the answer")
	}
	return t.RefreshToken, t.AccessToken, nil
}

// AccessToken gets a short-lived access token.
func (c *Client) AccessToken(ctx context.Context, refresh string) (string, error) {
	t, err := c.token(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	return t.AccessToken, err
}

// Revoke ends the access at Google.
func (c *Client) Revoke(ctx context.Context, refresh string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, or(c.TokenBase, "https://oauth2.googleapis.com")+"/revoke",
		strings.NewReader(url.Values{"token": {refresh}}.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("google revoke: status %d", resp.StatusCode)
	}
	return nil
}

// Account is the email address of the connected Google account.
func (c *Client) Account(ctx context.Context, access string) (string, error) {
	var out struct {
		User struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"user"`
	}
	_, err := c.call(ctx, http.MethodGet, "/drive/v3/about?fields=user(emailAddress)", access, nil, &out)
	return out.User.EmailAddress, err
}

// EnsureFolder returns id when that folder is still there and not in the bin, else the id of a new
// folder with the given name. A file put in a binned folder would be deleted with it.
func (c *Client) EnsureFolder(ctx context.Context, access, id, name string) (string, error) {
	if id != "" {
		var f struct {
			Trashed bool `json:"trashed"`
		}
		status, err := c.call(ctx, http.MethodGet, "/drive/v3/files/"+url.PathEscape(id)+"?fields=trashed", access, nil, &f)
		if err == nil && !f.Trashed {
			return id, nil
		}
		if err != nil && status != http.StatusNotFound {
			return "", err
		}
	}
	var f struct {
		ID string `json:"id"`
	}
	if _, err := c.call(ctx, http.MethodPost, "/drive/v3/files?fields=id", access, map[string]any{"name": name, "mimeType": folderType}, &f); err != nil {
		return "", err
	}
	if f.ID == "" {
		return "", errors.New("google drive: new folder has no id")
	}
	return f.ID, nil
}

// Upload stores a new file in the folder and returns nil only when Drive reports the same size and
// checksum back. It never replaces a file that is already there.
func (c *Client) Upload(ctx context.Context, access, folder, name, contentType string, data []byte) error {
	meta, err := json.Marshal(map[string]any{"name": name, "parents": []string{folder}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		or(c.APIBase, "https://www.googleapis.com")+"/upload/drive/v3/files?uploadType=resumable&fields=size,md5Checksum", bytes.NewReader(meta))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	req.Header.Set("X-Upload-Content-Type", contentType)
	req.Header.Set("X-Upload-Content-Length", strconv.Itoa(len(data)))
	resp, err := c.http().Do(req)
	if err != nil {
		return fmt.Errorf("google drive upload: %w", err)
	}
	resp.Body.Close()
	session := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusOK || session == "" {
		return fmt.Errorf("google drive upload: status %d", resp.StatusCode)
	}

	put, err := http.NewRequestWithContext(ctx, http.MethodPut, session, bytes.NewReader(data))
	if err != nil {
		return err
	}
	put.Header.Set("Content-Type", contentType)
	resp, err = c.http().Do(put)
	if err != nil {
		return fmt.Errorf("google drive upload: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("google drive upload: status %d", resp.StatusCode)
	}
	var f struct {
		Size string `json:"size"`
		MD5  string `json:"md5Checksum"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&f); err != nil {
		return fmt.Errorf("%w: %v", ErrUploadMismatch, err)
	}
	sum := md5.Sum(data)
	if f.Size != strconv.Itoa(len(data)) || f.MD5 != hex.EncodeToString(sum[:]) {
		return ErrUploadMismatch
	}
	return nil
}

// call is one JSON request to the Drive API. The status is 0 when there was no answer.
func (c *Client) call(ctx context.Context, method, path, access string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, or(c.APIBase, "https://www.googleapis.com")+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	if in != nil {
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return 0, fmt.Errorf("google drive: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("google drive: status %d", resp.StatusCode)
	}
	return resp.StatusCode, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTP
}

var defaultHTTP = &http.Client{Timeout: 2 * time.Minute}

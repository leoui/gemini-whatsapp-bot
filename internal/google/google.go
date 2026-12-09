// Package google provides Google Calendar (port of services/calendar.js) and
// Google Drive backup (port of the Manager's gdrive:uploadBackup).
//
// Hardening vs. the original:
//   - No interactive OAuth flow inside the bot and no token file written to
//     $HOME: the operator mints a refresh token once (see SECURITY_REVIEW.md)
//     and supplies client id/secret/refresh token as *_FILE secrets.
//   - Least-privilege scopes: calendar.events (not full calendar) and
//     drive.file (the bot only sees files it created, not the whole Drive).
//   - Access tokens live only in memory.
//   - Backups are encrypted with AES-256-GCM before upload, and never include
//     the WhatsApp session database (account takeover material).
package google

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/leoui/gemini-whatsapp-bot/internal/config"
)

type Client struct {
	HTTP                      *http.Client
	ClientID, Secret, Refresh config.Secret
	CalendarID                string // default "primary"
	TZ                        *time.Location

	mu      sync.Mutex
	token   string
	expires time.Time
}

func (c *Client) Configured() bool {
	return c != nil && c.ClientID != "" && c.Secret != "" && c.Refresh != ""
}

func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Until(c.expires) > time.Minute {
		return c.token, nil
	}
	form := url.Values{"client_id": {c.ClientID.Reveal()}, "client_secret": {c.Secret.Reveal()},
		"refresh_token": {c.Refresh.Reveal()}, "grant_type": {"refresh_token"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := c.do(req, &out); err != nil {
		return "", fmt.Errorf("oauth refresh: %w", err)
	}
	c.token, c.expires = out.AccessToken, time.Now().Add(time.Duration(out.ExpiresIn)*time.Second)
	return c.token, nil
}

func (c *Client) do(req *http.Request, out any) error {
	resp, err := c.HTTP.Do(req) // #nosec G704 -- fixed Google hosts only
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", resp.StatusCode) // body omitted: may echo tokens
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

func (c *Client) authed(ctx context.Context, method, u string, body io.Reader, ctype string) (*http.Request, error) {
	tok, err := c.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	return req, nil
}

// ---------- Calendar ----------

type Event struct {
	ID, Title, Link string
	Start, End      time.Time
}

func (c *Client) calURL(suffix string) string {
	id := c.CalendarID
	if id == "" {
		id = "primary"
	}
	return "https://www.googleapis.com/calendar/v3/calendars/" + url.PathEscape(id) + "/events" + suffix
}

func (c *Client) CreateEvent(ctx context.Context, title, desc string, start, end time.Time) (*Event, error) {
	if !c.Configured() {
		return nil, errors.New("calendar not configured")
	}
	if !end.After(start) || end.Sub(start) > 14*24*time.Hour || start.Before(time.Now().Add(-24*time.Hour)) {
		return nil, errors.New("invalid event time range")
	}
	tz := c.TZ.String()
	b, _ := json.Marshal(map[string]any{
		"summary": clip(title, 200), "description": clip(desc, 2000),
		"start": map[string]string{"dateTime": start.Format(time.RFC3339), "timeZone": tz},
		"end":   map[string]string{"dateTime": end.Format(time.RFC3339), "timeZone": tz},
	})
	req, err := c.authed(ctx, http.MethodPost, c.calURL(""), bytes.NewReader(b), "application/json")
	if err != nil {
		return nil, err
	}
	var out struct {
		ID       string `json:"id"`
		Summary  string `json:"summary"`
		HTMLLink string `json:"htmlLink"`
	}
	if err := c.do(req, &out); err != nil {
		return nil, fmt.Errorf("calendar insert: %w", err)
	}
	return &Event{ID: out.ID, Title: out.Summary, Link: out.HTMLLink, Start: start, End: end}, nil
}

func (c *Client) ListEvents(ctx context.Context, n int) ([]Event, error) {
	if !c.Configured() {
		return nil, errors.New("calendar not configured")
	}
	q := url.Values{"timeMin": {time.Now().Format(time.RFC3339)}, "maxResults": {fmt.Sprint(min(max(n, 1), 25))},
		"singleEvents": {"true"}, "orderBy": {"startTime"}}
	req, err := c.authed(ctx, http.MethodGet, c.calURL("?"+q.Encode()), nil, "")
	if err != nil {
		return nil, err
	}
	var out struct {
		Items []struct {
			ID, Summary, HTMLLink string
			Start                 struct{ DateTime, Date string }
			End                   struct{ DateTime, Date string }
		} `json:"items"`
	}
	if err := c.do(req, &out); err != nil {
		return nil, fmt.Errorf("calendar list: %w", err)
	}
	var evs []Event
	for _, it := range out.Items {
		s, _ := time.Parse(time.RFC3339, it.Start.DateTime)
		e, _ := time.Parse(time.RFC3339, it.End.DateTime)
		if it.Start.DateTime == "" {
			s, _ = time.ParseInLocation("2006-01-02", it.Start.Date, c.TZ)
		}
		evs = append(evs, Event{ID: it.ID, Title: it.Summary, Link: it.HTMLLink, Start: s, End: e})
	}
	return evs, nil
}

// ---------- Drive backup ----------

// UploadBackup encrypts plaintext with key (32 bytes) and uploads it into the
// folder (optional). Returns the Drive file id.
func (c *Client) UploadBackup(ctx context.Context, name string, plaintext, key []byte, folderID string) (string, error) {
	if !c.Configured() {
		return "", errors.New("drive not configured")
	}
	blob, err := Encrypt(key, plaintext)
	if err != nil {
		return "", err
	}
	meta := map[string]any{"name": name, "mimeType": "application/octet-stream"}
	if folderID != "" {
		meta["parents"] = []string{folderID}
	}
	mb, _ := json.Marshal(meta)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	h := textproto.MIMEHeader{}
	h.Set("Content-Type", "application/json; charset=UTF-8")
	pw, _ := mw.CreatePart(h)
	_, _ = pw.Write(mb)
	h = textproto.MIMEHeader{}
	h.Set("Content-Type", "application/octet-stream")
	pw, _ = mw.CreatePart(h)
	_, _ = pw.Write(blob)
	_ = mw.Close()
	req, err := c.authed(ctx, http.MethodPost, "https://www.googleapis.com/upload/drive/v3/files?uploadType=multipart&fields=id",
		&body, "multipart/related; boundary="+mw.Boundary())
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := c.do(req, &out); err != nil {
		return "", fmt.Errorf("drive upload: %w", err)
	}
	return out.ID, nil
}

// Encrypt = nonce || AES-256-GCM(plaintext). Decrypt with Decrypt.
func Encrypt(key, plaintext []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, errors.New("backup key must be 32 bytes")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return g.Seal(nonce, nonce, plaintext, []byte("wabot-backup-v1")), nil
}

func Decrypt(key, blob []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, errors.New("backup key must be 32 bytes")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	if len(blob) < g.NonceSize() {
		return nil, errors.New("backup too short")
	}
	return g.Open(nil, blob[:g.NonceSize()], blob[g.NonceSize():], []byte("wabot-backup-v1"))
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

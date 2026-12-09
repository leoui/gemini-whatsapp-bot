// Package statusapi is the Admin API consumed by the "wabot" web app
// (Cloudflare Pages). It replaces both the unauthenticated status server in
// server.js AND the Electron/SSH "Manager" app.
//
// Original problems replaced here:
//   - status server bound 0.0.0.0 without auth; /logs leaked user messages.
//   - Manager app SSH'd in as root with a stored password, no host-key
//     verification, and built shell/python commands by string interpolation
//     (command injection; newline injection into systemd Environment= → root RCE).
//
// Design: the bot never exposes a shell. Only a small, typed, read-mostly
// API is offered. Secrets and access lists stay in env (immutable config),
// so a stolen admin token cannot exfiltrate API keys or widen access.
// Expose it through Cloudflare Tunnel + Cloudflare Access, never directly.
package statusapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"rsc.io/qr"

	"github.com/leoui/gemini-whatsapp-bot/internal/config"
	"github.com/leoui/gemini-whatsapp-bot/internal/groups"
	"github.com/leoui/gemini-whatsapp-bot/internal/scheduler"
	"github.com/leoui/gemini-whatsapp-bot/internal/settings"
)

type Deps struct {
	Token     config.Secret
	Origins   map[string]bool // CORS allowlist, e.g. https://wabot.pages.dev
	Stats     func() map[string]any
	Info      func() map[string]any // non-secret config summary
	Sched     *scheduler.Scheduler
	Pairing   *Pairing
	Groups    *groups.Store
	GroupName func(ctx context.Context, jid string) string
	// AllowedNets restricts the admin API to these client networks (e.g. the
	// operator's VPN egress IP). Empty = no IP restriction.
	AllowedNets []netip.Prefix
	Settings    *settings.Store
	Owners      int // count only; owner numbers are env-only
	Audit       func(action string, kv ...any)
	Keys        KeyAdmin // nil = key management disabled
}

// KeyView is what the admin sees about a key: never the key itself.
type KeyView struct {
	ID        string `json:"id"`
	Source    string `json:"source"` // "server" (env/credential) or "dashboard"
	Hint      string `json:"hint"`   // last 4 characters
	Usable    bool   `json:"usable"`
	Removable bool   `json:"removable"`
}

// KeyAdmin manages Gemini API keys added from the dashboard (write-only).
type KeyAdmin interface {
	List() []KeyView
	Add(ctx context.Context, key string) (KeyView, error)
	Remove(id string) (bool, error)
}

// Pairing holds the current QR code (if the device is not linked yet).
type Pairing struct {
	mu     sync.Mutex
	code   string
	linked bool
}

func (p *Pairing) SetCode(c string) { p.mu.Lock(); p.code = c; p.mu.Unlock() }
func (p *Pairing) SetLinked(v bool) {
	p.mu.Lock()
	p.linked = v
	if v {
		p.code = ""
	}
	p.mu.Unlock()
}
func (p *Pairing) get() (string, bool) { p.mu.Lock(); defer p.mu.Unlock(); return p.code, p.linked }

var taskID = regexp.MustCompile(`^[0-9a-f]{16}$`)

func New(addr string, d Deps) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	api := http.NewServeMux()
	api.HandleFunc("GET /api/v1/status", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, d.Stats()) })
	api.HandleFunc("GET /api/v1/info", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, d.Info()) })
	api.HandleFunc("GET /api/v1/tasks", func(w http.ResponseWriter, _ *http.Request) {
		type view struct {
			ID, Target, Message string
			DueAt               time.Time
		}
		out := []view{}
		for _, t := range d.Sched.List() {
			out = append(out, view{t.ID, mask(t.Target), t.Message, t.DueAt})
		}
		writeJSON(w, out)
	})
	api.HandleFunc("DELETE /api/v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !taskID.MatchString(id) {
			http.Error(w, `{"error":"bad id"}`, http.StatusBadRequest)
			return
		}
		ok, err := d.Sched.Delete(id)
		switch {
		case err != nil:
			http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
		case !ok:
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	api.HandleFunc("GET /api/v1/groups", func(w http.ResponseWriter, r *http.Request) {
		type view struct{ ID, Name string }
		ids := d.Groups.List()
		out := make([]view, len(ids))
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		for i, j := range ids {
			out[i] = view{ID: j}
			if d.GroupName == nil {
				continue
			}
			wg.Add(1)
			go func() { defer wg.Done(); out[i].Name = d.GroupName(ctx, j) }()
		}
		wg.Wait()
		writeJSON(w, out)
	})
	api.HandleFunc("DELETE /api/v1/groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !groups.ValidJID(id) {
			http.Error(w, `{"error":"bad id"}`, http.StatusBadRequest)
			return
		}
		if err := d.Groups.Set(id, false); err != nil {
			http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	api.HandleFunc("GET /api/v1/settings", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"settings": d.Settings.Get(), "owners": d.Owners})
	})
	api.HandleFunc("PUT /api/v1/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, `{"error":"content-type must be application/json"}`, http.StatusUnsupportedMediaType)
			return
		}
		var in settings.Settings
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			http.Error(w, `{"error":"invalid JSON"}`, http.StatusBadRequest)
			return
		}
		before := d.Settings.Get()
		out, err := d.Settings.Update(in)
		if err != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			writeJSON(w, map[string]string{"error": err.Error()})
			return
		}
		if d.Audit != nil {
			d.Audit("settings_updated", "ip", clientIP(r), "allowed", len(out.Allowed), "allowed_before", len(before.Allowed),
				"blocked", len(out.Blocked), "human", out.Human.Enabled, "groups", out.AllowGroups)
		}
		writeJSON(w, map[string]any{"settings": out, "owners": d.Owners})
	})
	api.HandleFunc("GET /api/v1/keys", func(w http.ResponseWriter, _ *http.Request) {
		if d.Keys == nil {
			writeJSON(w, []KeyView{})
			return
		}
		writeJSON(w, d.Keys.List())
	})
	api.HandleFunc("POST /api/v1/keys", func(w http.ResponseWriter, r *http.Request) {
		if d.Keys == nil {
			http.Error(w, `{"error":"disabled"}`, http.StatusNotFound)
			return
		}
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, `{"error":"content-type must be application/json"}`, http.StatusUnsupportedMediaType)
			return
		}
		var in struct {
			Key string `json:"key"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			http.Error(w, `{"error":"invalid JSON"}`, http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		v, err := d.Keys.Add(ctx, strings.TrimSpace(in.Key))
		if err != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			writeJSON(w, map[string]string{"error": err.Error()})
			return
		}
		if d.Audit != nil {
			d.Audit("gemini_key_added", "ip", clientIP(r), "id", v.ID, "hint", v.Hint)
		}
		writeJSON(w, v)
	})
	api.HandleFunc("DELETE /api/v1/keys/{id}", func(w http.ResponseWriter, r *http.Request) {
		if d.Keys == nil {
			http.Error(w, `{"error":"disabled"}`, http.StatusNotFound)
			return
		}
		ok, err := d.Keys.Remove(r.PathValue("id"))
		switch {
		case err != nil:
			w.WriteHeader(http.StatusUnprocessableEntity)
			writeJSON(w, map[string]string{"error": err.Error()})
		case !ok:
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		default:
			if d.Audit != nil {
				d.Audit("gemini_key_removed", "ip", clientIP(r), "id", r.PathValue("id"))
			}
			w.WriteHeader(http.StatusNoContent)
		}
	})
	api.HandleFunc("GET /api/v1/pairing", func(w http.ResponseWriter, _ *http.Request) {
		code, linked := d.Pairing.get()
		writeJSON(w, map[string]any{"linked": linked, "has_qr": code != ""})
	})
	api.HandleFunc("GET /api/v1/pairing/qr.png", func(w http.ResponseWriter, _ *http.Request) {
		code, _ := d.Pairing.get()
		if code == "" {
			http.Error(w, `{"error":"no qr"}`, http.StatusNotFound)
			return
		}
		c, err := qr.Encode(code, qr.M)
		if err != nil {
			http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
			return
		}
		var buf bytes.Buffer
		_ = png.Encode(&buf, qrImage(c, 8, 4))
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(buf.Bytes())
	})
	mux.Handle("/api/", ipAllow(d.AllowedNets, auth(d.Token, http.MaxBytesHandler(api, 32<<10))))

	return &http.Server{
		Addr:              addr,
		Handler:           cors(d.Origins, headers(mux)),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
}

func auth(token config.Secret, next http.Handler) http.Handler {
	want := []byte("Bearer " + token.Reveal())
	var mu sync.Mutex
	fails := map[string][]time.Time{} // simple brute-force brake per client IP
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		mu.Lock()
		recent := fails[ip][:0]
		for _, t := range fails[ip] {
			if time.Since(t) < 15*time.Minute {
				recent = append(recent, t)
			}
		}
		fails[ip] = recent
		locked := len(recent) >= 10
		mu.Unlock()
		if locked {
			http.Error(w, `{"error":"too many attempts"}`, http.StatusTooManyRequests)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			mu.Lock()
			fails[ip] = append(fails[ip], time.Now())
			mu.Unlock()
			w.Header().Set("WWW-Authenticate", `Bearer realm="wabot"`)
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ipAllow rejects clients outside the allowlist before any token check, so
// the token cannot even be brute-forced from other networks.
func ipAllow(nets []netip.Prefix, next http.Handler) http.Handler {
	if len(nets) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, err := netip.ParseAddr(clientIP(r))
		if err == nil {
			ip = ip.Unmap()
			for _, n := range nets {
				if n.Contains(ip) {
					next.ServeHTTP(w, r)
					return
				}
			}
		}
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
	})
}

func clientIP(r *http.Request) string {
	if ip := r.Header.Get("CF-Connecting-IP"); ip != "" { // set by Cloudflare Tunnel
		return ip
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func cors(origins map[string]bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o := r.Header.Get("Origin")
		if o != "" && origins[o] {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", o)
			h.Set("Vary", "Origin")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE")
			h.Set("Access-Control-Max-Age", "600")
		}
		if r.Method == http.MethodOptions {
			if !origins[o] {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "application/json")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }

func mask(p string) string {
	if len(p) < 6 {
		return "***"
	}
	return p[:4] + "****" + p[len(p)-2:]
}

func Shutdown(s *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.Shutdown(ctx)
}

// qrImage draws the code explicitly (scale px per module, quiet-zone border).
func qrImage(c *qr.Code, scale, border int) image.Image {
	n := (c.Size + 2*border) * scale
	img := image.NewGray(image.Rect(0, 0, n, n))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	for y := 0; y < c.Size; y++ {
		for x := 0; x < c.Size; x++ {
			if !c.Black(x, y) {
				continue
			}
			for dy := 0; dy < scale; dy++ {
				for dx := 0; dx < scale; dx++ {
					img.SetGray((x+border)*scale+dx, (y+border)*scale+dy, color.Gray{})
				}
			}
		}
	}
	return img
}

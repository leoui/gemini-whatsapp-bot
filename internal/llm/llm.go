// Package llm contains minimal, hardened REST clients for Gemini, Groq and
// Claude. No vendor SDKs: fewer transitive dependencies (supply-chain risk),
// explicit timeouts, bounded response bodies, and API keys sent only in
// headers (never in URLs, so they never appear in proxy/access logs).
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/leoui/gemini-whatsapp-bot/internal/config"
)

const maxBody = 8 << 20

var (
	ErrQuota = errors.New("all API keys exhausted or rate-limited")
	ErrEmpty = errors.New("model returned no text (blocked or empty)")
)

type Turn struct {
	Role string // "user" | "model"
	Text string
}

type Media struct {
	MIME string
	Data []byte
}

type Client interface {
	Generate(ctx context.Context, system string, history []Turn, prompt string, media []*Media) (string, error)
}

func NewHTTPClient(timeout time.Duration) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ForceAttemptHTTP2 = true
	t.MaxIdleConnsPerHost = 4
	t.ResponseHeaderTimeout = timeout
	return &http.Client{
		Timeout:   timeout,
		Transport: t,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // never follow redirects with credentials
		},
	}
}

// ---------- Gemini ----------

type Gemini struct {
	HTTP  *http.Client
	Model string
	keys  []config.Secret
	mu    sync.Mutex
	idx   int
	cool  map[int]time.Time // key index → usable again after
}

func NewGemini(h *http.Client, model string, keys []config.Secret) *Gemini {
	return &Gemini{HTTP: h, Model: model, keys: keys}
}

// SetModel switches the model at runtime (from web settings).
func (g *Gemini) SetModel(m string) { g.mu.Lock(); g.Model = m; g.mu.Unlock() }

// CurrentModel returns the model in use.
func (g *Gemini) CurrentModel() string { g.mu.Lock(); defer g.mu.Unlock(); return g.Model }

type usedKeyCtx struct{}

// WithUsedKey returns a context in which Gemini records the 1-based number of
// the key that produced the answer (same order as the admin key list).
func WithUsedKey(ctx context.Context) (context.Context, *int) {
	n := new(int)
	return context.WithValue(ctx, usedKeyCtx{}, n), n
}

// fallbackModels are tried, in order, when the configured model fails on
// every key (overloaded, timed out, quota, or removed by Google).
var fallbackModels = []string{"gemini-3.8-flash", "gemini-3.6-flash", "gemini-3.5-flash-lite"}

// attemptTimeout bounds one HTTP attempt so a slow/overloaded model cannot
// stall a reply for minutes.
const attemptTimeout = 40 * time.Second

func (g *Gemini) Generate(ctx context.Context, system string, history []Turn, prompt string, media []*Media) (string, error) {
	models := []string{g.CurrentModel()}
	for _, m := range fallbackModels {
		if m != models[0] {
			models = append(models, m)
		}
	}
	var err error
	for _, m := range models {
		var out string
		out, err = g.generateModel(ctx, m, system, history, prompt, media)
		if err == nil {
			return out, nil
		}
		if ctx.Err() != nil || errors.Is(err, ErrEmpty) || errors.Is(err, ErrBadRequest) {
			return "", err // not a model availability problem
		}
	}
	return "", err
}

var ErrBadRequest = errors.New("request rejected by every key")

func (g *Gemini) generateModel(ctx context.Context, model, system string, history []Turn, prompt string, media []*Media) (string, error) {
	type part struct {
		Text       string         `json:"text,omitempty"`
		InlineData map[string]any `json:"inlineData,omitempty"`
	}
	type content struct {
		Role  string `json:"role"`
		Parts []part `json:"parts"`
	}
	var contents []content
	for _, t := range history {
		txt := t.Text
		if strings.TrimSpace(txt) == "" {
			txt = "(lampiran)" // Gemini rejects empty parts (older stored turns)
		}
		contents = append(contents, content{Role: t.Role, Parts: []part{{Text: txt}}})
	}
	user := content{Role: "user", Parts: []part{{Text: prompt}}}
	for _, md := range media { // earlier attachments first, newest last
		if md != nil {
			user.Parts = append(user.Parts, part{InlineData: map[string]any{"mimeType": md.MIME, "data": md.Data}})
		}
	}
	contents = append(contents, user)
	body, _ := json.Marshal(map[string]any{
		"systemInstruction": map[string]any{"parts": []part{{Text: system}}},
		"contents":          contents,
		"safetySettings": []map[string]string{
			{"category": "HARM_CATEGORY_DANGEROUS_CONTENT", "threshold": "BLOCK_MEDIUM_AND_ABOVE"},
			{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "BLOCK_MEDIUM_AND_ABOVE"},
		},
	})
	url := "https://generativelanguage.googleapis.com/v1beta/models/" + model + ":generateContent"

	var rejected []int // keys answering 400/401: bad key OR bad request
	var lastErr error
	for attempt := 0; attempt < len(g.keys); attempt++ {
		i, key, ok := g.pick()
		if !ok {
			break // every key is cooling down
		}
		var out struct {
			Candidates []struct {
				Content struct {
					Parts []struct{ Text string } `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		actx, cancel := context.WithTimeout(ctx, attemptTimeout)
		status, err := doJSON(actx, g.HTTP, url, body, map[string]string{"x-goog-api-key": key.Reveal()}, &out)
		cancel()
		if status == 0 && err != nil && ctx.Err() == nil {
			// Timeout/overload is about the model, not the key: go straight
			// to the next model instead of waiting on every key.
			return "", fmt.Errorf("model %s: %w", model, err)
		}
		if status == 503 {
			return "", fmt.Errorf("model %s overloaded", model)
		}
		if status == 404 {
			return "", fmt.Errorf("model %s: %w", model, err) // model gone: next model
		}
		if status == 429 || status == 403 {
			g.coolDown(i, retryAfter) // quota/limit: park this key, rotate
			continue
		}
		if status >= 500 {
			continue
		}
		if status == 400 || status == 401 {
			// Either this key is invalid/revoked or the request itself is bad.
			// Try the next key; only if another key succeeds do we know the
			// key was the problem.
			rejected, lastErr = append(rejected, i), err
			g.advance(i)
			continue
		}
		if err != nil {
			return "", err
		}
		var buf bytes.Buffer
		for _, c := range out.Candidates {
			for _, p := range c.Content.Parts {
				buf.WriteString(p.Text)
			}
		}
		for _, r := range rejected {
			g.coolDown(r, badKeyPark) // another key worked: these keys are bad
		}
		if p, ok := ctx.Value(usedKeyCtx{}).(*int); ok {
			*p = i + 1
		}
		if strings.TrimSpace(buf.String()) == "" {
			return "", ErrEmpty
		}
		return buf.String(), nil
	}
	if len(rejected) > 0 && lastErr != nil {
		return "", fmt.Errorf("%w: %v", ErrBadRequest, lastErr) // every key rejected the request: request problem
	}
	return "", ErrQuota
}

// retryAfter is how long a key that hit its quota is skipped before it is
// tried again (free-tier per-minute limits reset within a minute; daily
// quotas are retried periodically).
const (
	retryAfter = 2 * time.Minute
	badKeyPark = time.Hour // invalid/revoked key
)

func (g *Gemini) advance(i int) {
	g.mu.Lock()
	g.idx = (i + 1) % len(g.keys)
	g.mu.Unlock()
}

// pick returns the current key if usable, otherwise rotates to the next key
// that is not cooling down.
func (g *Gemini) pick() (int, config.Secret, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for n := 0; n < len(g.keys); n++ {
		i := (g.idx + n) % len(g.keys)
		if until, ok := g.cool[i]; !ok || now.After(until) {
			delete(g.cool, i)
			g.idx = i
			return i, g.keys[i], true
		}
	}
	return 0, "", false
}

func (g *Gemini) coolDown(i int, d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cool == nil {
		g.cool = map[int]time.Time{}
	}
	g.cool[i] = time.Now().Add(d)
	g.idx = (i + 1) % len(g.keys)
}

// SetKeys replaces the key list at runtime (keys added/removed in the web
// admin). Cool-downs are reset.
func (g *Gemini) SetKeys(keys []config.Secret) {
	g.mu.Lock()
	g.keys, g.idx, g.cool = keys, 0, nil
	g.mu.Unlock()
}

// KeyUsable reports, per key index, whether it is usable right now.
func (g *Gemini) KeyUsable() []bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	out := make([]bool, len(g.keys))
	for i := range g.keys {
		until, ok := g.cool[i]
		out[i] = !ok || now.After(until)
	}
	return out
}

// Ping checks that a key works (lists one model). Used before saving a key.
func Ping(ctx context.Context, h *http.Client, key string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://generativelanguage.googleapis.com/v1beta/models?pageSize=1", nil)
	if err != nil {
		return err
	}
	req.Header.Set("x-goog-api-key", key)
	resp, err := h.Do(req)
	if err != nil {
		return errors.New("tidak bisa menghubungi Google")
	}
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode == 200:
		return nil
	case resp.StatusCode == 400 || resp.StatusCode == 401 || resp.StatusCode == 403:
		return errors.New("key ditolak Google (tidak valid atau API belum aktif)")
	default:
		return fmt.Errorf("Google menjawab %d, coba lagi nanti", resp.StatusCode)
	}
}

// KeyStatus reports how many keys are usable right now (for the admin app).
func (g *Gemini) KeyStatus() (usable, total int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for i := range g.keys {
		if until, ok := g.cool[i]; !ok || now.After(until) {
			usable++
		}
	}
	return usable, len(g.keys)
}

// ---------- OpenAI-compatible (Groq) ----------

type Groq struct {
	HTTP  *http.Client
	Model string
	Key   config.Secret
}

func (q *Groq) Generate(ctx context.Context, system string, history []Turn, prompt string, _ []*Media) (string, error) {
	msgs := []map[string]string{{"role": "system", "content": system}}
	for _, t := range history {
		role := t.Role
		if role == "model" {
			role = "assistant"
		}
		msgs = append(msgs, map[string]string{"role": role, "content": t.Text})
	}
	msgs = append(msgs, map[string]string{"role": "user", "content": prompt})
	body, _ := json.Marshal(map[string]any{"model": q.Model, "messages": msgs, "max_tokens": 1024})
	var out struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
	}
	if _, err := doJSON(ctx, q.HTTP, "https://api.groq.com/openai/v1/chat/completions", body,
		map[string]string{"Authorization": "Bearer " + q.Key.Reveal()}, &out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", errors.New("groq: empty response")
	}
	return out.Choices[0].Message.Content, nil
}

// ---------- Claude ----------

type Claude struct {
	HTTP  *http.Client
	Model string
	Key   config.Secret
}

func (c *Claude) Generate(ctx context.Context, system string, history []Turn, prompt string, _ []*Media) (string, error) {
	var msgs []map[string]string
	for _, t := range history {
		role := t.Role
		if role == "model" {
			role = "assistant"
		}
		msgs = append(msgs, map[string]string{"role": role, "content": t.Text})
	}
	msgs = append(msgs, map[string]string{"role": "user", "content": prompt})
	body, _ := json.Marshal(map[string]any{"model": c.Model, "system": system, "messages": msgs, "max_tokens": 4096})
	var out struct {
		Content []struct{ Type, Text string } `json:"content"`
	}
	if _, err := doJSON(ctx, c.HTTP, "https://api.anthropic.com/v1/messages", body, map[string]string{
		"x-api-key": c.Key.Reveal(), "anthropic-version": "2023-06-01",
	}, &out); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	for _, p := range out.Content {
		if p.Type == "text" {
			buf.WriteString(p.Text)
		}
	}
	return buf.String(), nil
}

// doJSON posts JSON and decodes a bounded response. Upstream error bodies are
// NOT propagated to callers (they can echo request data); only status codes.
func doJSON(ctx context.Context, h *http.Client, url string, body []byte, hdr map[string]string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := h.Do(req)
	if err != nil {
		return 0, fmt.Errorf("upstream request failed: %w", redactURLErr(err))
	}
	defer resp.Body.Close()
	lr := io.LimitReader(resp.Body, maxBody)
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		b, _ := io.ReadAll(io.LimitReader(lr, 4096))
		_ = json.Unmarshal(b, &e)
		msg := e.Error.Message
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return resp.StatusCode, fmt.Errorf("upstream status %d: %s", resp.StatusCode, msg)
	}
	return resp.StatusCode, json.NewDecoder(lr).Decode(out)
}

func redactURLErr(err error) error {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) {
		if inner := ue.Unwrap(); inner != nil {
			return inner
		}
	}
	return err
}

// Package imagegen generates images: Cloudflare Workers AI (FLUX.2) first,
// then Google Imagen with the Gemini keys (paid tier only).
//
// Hardening:
//   - API tokens go in headers, never in the URL.
//   - Responses are size-bounded and must actually be an image (magic bytes).
//   - Prompts are length-limited; redirects are never followed.
package imagegen

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/leoui/gemini-whatsapp-bot/internal/config"
)

const maxImage = 10 << 20

type Generator struct {
	HTTP        *http.Client
	CFAccount   string        // Cloudflare account ID (not secret)
	CFToken     config.Secret // API token with Workers AI permission only
	GeminiKeys  []config.Secret
	ImagenModel string // default imagen-4.0-generate-001

	mu        sync.Mutex
	exhausted time.Time // quota used up until this time (next 00:00 UTC)
	now       func() time.Time
}

// ErrQuota: the free daily image allowance is used up. Nothing else is
// tried (no paid fallback) until it resets at 00:00 UTC.
var ErrQuota = errors.New("daily free image quota used up")

type Image struct {
	MIME string
	Data []byte
}

func (g *Generator) Generate(ctx context.Context, prompt string) (*Image, error) {
	if r := []rune(prompt); len(r) > 1000 {
		prompt = string(r[:1000])
	}
	var errs []error
	if g.CFAccount != "" && g.CFToken != "" {
		return g.cloudflare(ctx, prompt)
	}
	// Workers AI free plan: 10k neurons/day; when used up the call fails
	// (no charge) and the next, cheaper model is tried.
	if g.CFAccount != "" && g.CFToken != "" {
		for _, model := range cfModels {
			img, err := g.workersAI(ctx, prompt, model)
			if err == nil {
				return img, nil
			}
			errs = append(errs, err)
		}
	}
	for _, k := range g.GeminiKeys {
		img, err := g.imagen(ctx, prompt, k)
		if err == nil {
			return img, nil
		}
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return nil, errors.New("no image provider configured")
	}
	return nil, errors.Join(errs...)
}

func (g *Generator) clock() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

// cloudflare tries the Workers AI models, best first. When the free daily
// allocation is used up it stops (ErrQuota) and remembers that until the
// reset, so later requests do no work and nothing paid is tried.
func (g *Generator) cloudflare(ctx context.Context, prompt string) (*Image, error) {
	g.mu.Lock()
	until := g.exhausted
	g.mu.Unlock()
	if g.clock().Before(until) {
		return nil, ErrQuota
	}
	var errs []error
	quota := 0
	for _, model := range cfModels {
		img, err := g.workersAI(ctx, prompt, model)
		if err == nil {
			return img, nil
		}
		if errors.Is(err, ErrQuota) {
			quota++
		}
		errs = append(errs, err)
	}
	if quota == len(cfModels) {
		reset := g.clock().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
		g.mu.Lock()
		g.exhausted = reset
		g.mu.Unlock()
		return nil, ErrQuota
	}
	return nil, errors.Join(errs...)
}

// Best first. FLUX.2 klein 9B ~1.4k neurons/image (~7/day free),
// klein 4B ~0.1k (~90/day), FLUX.1 schnell ~0.06k.
var cfModels = []string{
	"@cf/black-forest-labs/flux-2-klein-9b",
	"@cf/black-forest-labs/flux-2-klein-4b",
	"@cf/black-forest-labs/flux-1-schnell",
}

var quotaMsg = regexp.MustCompile(`(?i)neuron|allocation|quota|daily limit`)

var cfAccountRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (g *Generator) workersAI(ctx context.Context, prompt, model string) (*Image, error) {
	if !cfAccountRe.MatchString(g.CFAccount) {
		return nil, errors.New("workers ai: invalid account id")
	}
	var body bytes.Buffer
	ctype := "application/json"
	if strings.Contains(model, "flux-2") { // FLUX.2 takes multipart form input
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("prompt", prompt)
		_ = mw.WriteField("width", "1024")
		_ = mw.WriteField("height", "1024")
		_ = mw.Close()
		ctype = mw.FormDataContentType()
	} else {
		_ = json.NewEncoder(&body).Encode(map[string]any{"prompt": prompt, "steps": 8})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://api.cloudflare.com/client/v4/accounts/"+g.CFAccount+"/ai/run/"+model, &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("Authorization", "Bearer "+g.CFToken.Reveal())
	resp, err := g.HTTP.Do(req) // #nosec G704 -- fixed Cloudflare host, validated account id
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*maxImage))
	if err != nil {
		return nil, err
	}
	name := model[strings.LastIndex(model, "/")+1:]
	var out struct {
		Result struct {
			Image string `json:"image"`
		} `json:"result"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK {
		msg := ""
		if len(out.Errors) > 0 {
			msg = ": " + out.Errors[0].Message
		}
		if resp.StatusCode == http.StatusTooManyRequests || quotaMsg.MatchString(msg) {
			return nil, fmt.Errorf("workers ai %s: HTTP %d%s: %w", name, resp.StatusCode, msg, ErrQuota)
		}
		return nil, fmt.Errorf("workers ai %s: HTTP %d%s", name, resp.StatusCode, msg)
	}
	data, err := base64.StdEncoding.DecodeString(out.Result.Image)
	if err != nil || len(data) == 0 {
		return nil, fmt.Errorf("workers ai %s: empty image", name)
	}
	return check(data)
}

func (g *Generator) imagen(ctx context.Context, prompt string, key config.Secret) (*Image, error) {
	model := g.ImagenModel
	if model == "" {
		model = "imagen-4.0-generate-001"
	}
	body, _ := json.Marshal(map[string]any{
		"instances":  []map[string]string{{"prompt": prompt}},
		"parameters": map[string]any{"sampleCount": 1},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://generativelanguage.googleapis.com/v1beta/models/"+url.PathEscape(model)+":predict", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", key.Reveal())
	resp, err := g.HTTP.Do(req) // #nosec G704 -- fixed Google host
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*maxImage))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("imagen: HTTP %d", resp.StatusCode)
	}
	var out struct {
		Predictions []struct {
			B64 string `json:"bytesBase64Encoded"`
		} `json:"predictions"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Predictions) == 0 {
		return nil, errors.New("imagen: empty response")
	}
	data, err := base64.StdEncoding.DecodeString(out.Predictions[0].B64)
	if err != nil {
		return nil, err
	}
	return check(data)
}

func check(data []byte) (*Image, error) {
	if len(data) > maxImage {
		return nil, errors.New("image too large")
	}
	switch ct := http.DetectContentType(data); ct {
	case "image/jpeg", "image/png", "image/webp":
		return &Image{MIME: ct, Data: data}, nil
	default:
		return nil, fmt.Errorf("provider returned %s, not an image", ct)
	}
}

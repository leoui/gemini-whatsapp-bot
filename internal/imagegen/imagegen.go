// Package imagegen generates images (port of gemini.generateImage):
// Pollinations first (if a key is set), then Google Imagen with the Gemini
// keys.
//
// Hardening vs. the original:
//   - API keys go in headers, never in the URL query (the original put the
//     Pollinations key in the URL, so it leaked to logs and proxies).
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
	"net/http"
	"net/url"

	"github.com/leoui/gemini-whatsapp-bot/internal/config"
)

const maxImage = 10 << 20

type Generator struct {
	HTTP         *http.Client
	Pollinations config.Secret
	GeminiKeys   []config.Secret
	ImagenModel  string // default imagen-4.0-generate-001
}

type Image struct {
	MIME string
	Data []byte
}

func (g *Generator) Generate(ctx context.Context, prompt string) (*Image, error) {
	if r := []rune(prompt); len(r) > 1000 {
		prompt = string(r[:1000])
	}
	var errs []error
	// Pollinations works without a key (free, anonymous tier); a key only
	// raises its limits. Imagen is a paid-only fallback.
	{
		for _, model := range []string{"flux", "turbo"} {
			img, err := g.pollinations(ctx, prompt, model)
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

func (g *Generator) pollinations(ctx context.Context, prompt, model string) (*Image, error) {
	u := "https://gen.pollinations.ai/image/" + url.PathEscape(prompt) + "?" + url.Values{
		"model": {model}, "width": {"1024"}, "height": {"1024"}, "nologo": {"true"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if g.Pollinations != "" {
		req.Header.Set("Authorization", "Bearer "+g.Pollinations.Reveal())
	}
	resp, err := g.HTTP.Do(req) // #nosec G704 -- fixed host; prompt is path-escaped
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("pollinations %s: HTTP %d", model, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImage+1))
	if err != nil {
		return nil, err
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

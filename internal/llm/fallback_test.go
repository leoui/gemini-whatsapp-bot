package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leoui/gemini-whatsapp-bot/internal/config"
)

type rewrite struct{ base string }

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	req.URL.Scheme, req.URL.Host = "http", strings.TrimPrefix(r.base, "http://")
	return http.DefaultTransport.RoundTrip(req)
}

func TestFallbackOnOverload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if strings.Contains(r.URL.Path, "gemini-4-hydrogen") {
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":{"message":"high demand"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok dari ` + r.URL.Path + `"}]}}]}`))
	}))
	defer srv.Close()
	g := NewGemini(&http.Client{Transport: rewrite{srv.URL}, Timeout: 5 * time.Second}, "gemini-4-hydrogen",
		[]config.Secret{config.Secret("k1"), config.Secret("k2")})
	out, err := g.Generate(context.Background(), "", nil, "hi", nil)
	if err != nil || !strings.Contains(out, "gemini-3.8-flash") {
		t.Fatalf("want fallback to 3.8-flash, got %q %v", out, err)
	}
}

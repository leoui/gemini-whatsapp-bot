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

func TestReturnsToPrimaryAfterFallback(t *testing.T) {
	busy := true
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits = append(hits, r.URL.Path)
		if busy && strings.Contains(r.URL.Path, "gemini-4-hydrogen") {
			w.WriteHeader(503)
			return
		}
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"` + r.URL.Path + `"}]}}]}`))
	}))
	defer srv.Close()
	g := NewGemini(&http.Client{Transport: rewrite{srv.URL}, Timeout: 5 * time.Second}, "gemini-4-hydrogen",
		[]config.Secret{config.Secret("k1")})
	out, _ := g.Generate(context.Background(), "", nil, "a", nil)
	if !strings.Contains(out, "gemini-3.8-flash") {
		t.Fatalf("expected fallback, got %q", out)
	}
	busy = false // Hydrogen recovers
	out, _ = g.Generate(context.Background(), "", nil, "b", nil)
	if !strings.Contains(out, "gemini-4-hydrogen") {
		t.Fatalf("next message must use Hydrogen again, got %q", out)
	}
	if g.CurrentModel() != "gemini-4-hydrogen" {
		t.Fatal("configured model changed by fallback")
	}
}

func TestEmptyHistoryTurnNotSentEmpty(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
	}))
	defer srv.Close()
	g := NewGemini(&http.Client{Transport: rewrite{srv.URL}}, "gemini-4-hydrogen", []config.Secret{"k"})
	_, err := g.Generate(context.Background(), "sys", []Turn{{Role: "user", Text: ""}, {Role: "model", Text: "x"}}, "hitung", nil)
	if err != nil || strings.Contains(body, `"parts":[{}]`) {
		t.Fatalf("empty part sent: %v %s", err, body)
	}
}

func TestUsedKeyReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Header.Get("x-goog-api-key") == "k1" {
			w.WriteHeader(429)
			return
		}
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
	}))
	defer srv.Close()
	g := NewGemini(&http.Client{Transport: rewrite{srv.URL}}, "gemini-4-hydrogen", []config.Secret{"k1", "k2"})
	ctx, n := WithUsedKey(context.Background())
	if _, err := g.Generate(ctx, "s", nil, "hi", nil); err != nil || *n != 2 {
		t.Fatalf("want key 2, got %d %v", *n, err)
	}
}

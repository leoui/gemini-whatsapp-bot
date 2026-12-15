package imagegen

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type rt func(*http.Request) (*http.Response, error)

func (f rt) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestQuotaStopsAndRemembers(t *testing.T) {
	calls := 0
	g := &Generator{CFAccount: strings.Repeat("a", 32), CFToken: "t",
		HTTP: &http.Client{Transport: rt(func(r *http.Request) (*http.Response, error) {
			calls++
			if !strings.HasPrefix(r.URL.String(), "https://api.cloudflare.com/") {
				t.Fatalf("unexpected host %s", r.URL)
			}
			return &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(
				`{"errors":[{"message":"you have used up your daily free allocation of 10,000 neurons"}]}`))}, nil
		})},
	}
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return now }
	if _, err := g.Generate(context.Background(), "x"); !errors.Is(err, ErrQuota) {
		t.Fatalf("want ErrQuota, got %v", err)
	}
	first := calls
	if _, err := g.Generate(context.Background(), "x"); !errors.Is(err, ErrQuota) || calls != first {
		t.Fatalf("second call must not hit the network: %v calls=%d", err, calls)
	}
	now = now.Add(15 * time.Hour) // past 00:00 UTC
	_, _ = g.Generate(context.Background(), "x")
	if calls == first {
		t.Fatal("must retry after the daily reset")
	}
}

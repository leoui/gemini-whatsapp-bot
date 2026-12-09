package internal_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/leoui/gemini-whatsapp-bot/internal/actions"
	"github.com/leoui/gemini-whatsapp-bot/internal/authz"
	"github.com/leoui/gemini-whatsapp-bot/internal/config"
	"github.com/leoui/gemini-whatsapp-bot/internal/files"
	"github.com/leoui/gemini-whatsapp-bot/internal/investor"
	"github.com/leoui/gemini-whatsapp-bot/internal/scheduler"
	"github.com/leoui/gemini-whatsapp-bot/internal/statusapi"
)

func policy() *authz.Policy {
	return authz.NewPolicy(&config.Config{
		Owners:  map[string]bool{"628111222333": true},
		Allowed: map[string]bool{"628111222333": true, "628444555666": true},
		Blocked: map[string]bool{},
	})
}

func TestWhitelistSubstringBypassFixed(t *testing.T) {
	p := policy()
	if p.RoleOf("99628111222333") != authz.RoleNone {
		t.Fatal("superstring of owner number must not be authorized")
	}
	if p.RoleOf("+62 811-1222-333") != authz.RoleOwner {
		t.Fatal("formatted owner number should normalize")
	}
}

func TestSendToPolicy(t *testing.T) {
	p := policy()
	out := "ok [SEND_TO:628444555666:hi] [SEND_TO:15550001111:spam]"
	r := actions.Parse(out, authz.RoleUser, p)
	if len(r.Sends) != 0 || r.Rejected != 2 {
		t.Fatalf("non-owner must not send: %+v", r)
	}
	r = actions.Parse(out, authz.RoleOwner, p)
	if len(r.Sends) != 1 || r.Sends[0].Phone != "628444555666" || r.Rejected != 1 {
		t.Fatalf("owner may only send to allowlisted: %+v", r)
	}
	if strings.Contains(r.Reply, "SEND_TO") {
		t.Fatal("directive leaked into reply")
	}
}

func TestPathTraversalBlocked(t *testing.T) {
	dir := t.TempDir()
	s, err := files.Open(filepath.Join(dir, "files"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, evil := range []string{"../../evil.txt", "..\\..\\evil.txt", "/etc/passwd.txt", "a/../../../x.pdf"} {
		rel, err := s.Save("received", evil, []byte("x"))
		if err != nil {
			t.Fatalf("%q: %v", evil, err)
		}
		if strings.Contains(rel, "..") || strings.Count(rel, "/") != 1 {
			t.Fatalf("unsafe rel path %q", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.txt")); err == nil {
		t.Fatal("file escaped root")
	}
	if _, err := s.Save("received", "run.sh", []byte("x")); err != files.ErrBadType {
		t.Fatal("executable extension must be rejected")
	}
	if _, err := s.Save("../x", "a.txt", nil); err == nil {
		t.Fatal("bad kind accepted")
	}
	if _, err := s.Save("received", "big.txt", make([]byte, 2<<20)); err != files.ErrTooLarge {
		t.Fatal("size limit not enforced")
	}
}

func TestStatusAPIAuth(t *testing.T) {
	sc, _ := scheduler.Open(t.TempDir(), 5)
	srv := statusapi.New("127.0.0.1:0", statusapi.Deps{Token: config.Secret(strings.Repeat("a", 32)),
		Origins: map[string]bool{"https://wabot.pages.dev": true}, Stats: func() map[string]any { return map[string]any{"ok": 1} },
		Sched: sc, Pairing: &statusapi.Pairing{}})
	ts := httptest.NewServer(srv.Handler)
	defer ts.Close()
	r, _ := http.Get(ts.URL + "/api/v1/status")
	if r.StatusCode != 401 {
		t.Fatalf("want 401, got %d", r.StatusCode)
	}
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/status", nil)
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 32))
	r, _ = http.DefaultClient.Do(req)
	if r.StatusCode != 200 || r.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("auth/header failure %d", r.StatusCode)
	}
	pre, _ := http.NewRequest("OPTIONS", ts.URL+"/api/v1/status", nil)
	pre.Header.Set("Origin", "https://evil.example")
	if r, _ := http.DefaultClient.Do(pre); r.StatusCode != 403 || r.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("foreign origin must be refused")
	}
	pre.Header.Set("Origin", "https://wabot.pages.dev")
	if r, _ := http.DefaultClient.Do(pre); r.Header.Get("Access-Control-Allow-Origin") != "https://wabot.pages.dev" {
		t.Fatal("pages origin must be allowed")
	}
	del, _ := http.NewRequest("DELETE", ts.URL+"/api/v1/tasks/..%2fx", nil)
	del.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 32))
	if r, _ := http.DefaultClient.Do(del); r.StatusCode != 400 && r.StatusCode != 404 {
		t.Fatalf("bad task id accepted: %d", r.StatusCode)
	}
	for i := 0; i < 12; i++ {
		r, _ = http.Get(ts.URL + "/api/v1/status")
	}
	if r.StatusCode != 429 {
		t.Fatalf("brute-force lockout missing: %d", r.StatusCode)
	}
}

func TestSecretRedaction(t *testing.T) {
	if s := config.Secret("sk-live"); strings.Contains(s.String()+s.GoString(), "sk-live") {
		t.Fatal("secret leaked")
	}
}

func TestConfigFailsClosed(t *testing.T) {
	os.Clearenv()
	t.Setenv("GEMINI_API_KEY", "k")
	t.Setenv("WABOT_DATA_DIR", "/tmp/x")
	t.Setenv("STATUS_ADDR", "")
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "deny-all") {
		t.Fatalf("empty allowlist must fail: %v", err)
	}
	t.Setenv("OWNER_NUMBERS", "628111222333")
	t.Setenv("STATUS_ADDR", "0.0.0.0:3001")
	t.Setenv("STATUS_TOKEN", strings.Repeat("a", 32))
	if _, err := config.Load(); err == nil {
		t.Fatal("public status bind must fail")
	}
}

func TestTicker(t *testing.T) {
	if investor.ExtractTicker("analisa BBCA.JK dong") != "BBCA.JK" || investor.ExtractTicker("../../x") != "" {
		t.Fatal("ticker extraction")
	}
}

func TestRateLimiter(t *testing.T) {
	l := authz.NewLimiter(3)
	n := 0
	for i := 0; i < 10; i++ {
		if l.Allow("a") {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("got %d", n)
	}
}

func FuzzSafeName(f *testing.F) {
	f.Add("../../a.txt")
	f.Fuzz(func(t *testing.T, s string) {
		n, err := files.SafeName(s)
		if err == nil && (strings.ContainsAny(n, `/\`) || strings.HasPrefix(n, ".")) {
			t.Fatalf("unsafe %q -> %q", s, n)
		}
	})
}

package internal_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/leoui/gemini-whatsapp-bot/internal/authz"
	"github.com/leoui/gemini-whatsapp-bot/internal/bot"
	"github.com/leoui/gemini-whatsapp-bot/internal/config"
	"github.com/leoui/gemini-whatsapp-bot/internal/files"
	"github.com/leoui/gemini-whatsapp-bot/internal/gen"
	"github.com/leoui/gemini-whatsapp-bot/internal/google"
	"github.com/leoui/gemini-whatsapp-bot/internal/groups"
	"github.com/leoui/gemini-whatsapp-bot/internal/human"
	"github.com/leoui/gemini-whatsapp-bot/internal/llm"
	"github.com/leoui/gemini-whatsapp-bot/internal/memory"
	"github.com/leoui/gemini-whatsapp-bot/internal/scheduler"
	"github.com/leoui/gemini-whatsapp-bot/internal/settings"
	"github.com/leoui/gemini-whatsapp-bot/internal/statusapi"
)

type fakeLLM struct{ out string }

func (f fakeLLM) Generate(context.Context, string, []llm.Turn, string, []*llm.Media) (string, error) {
	return f.out, nil
}

type sent struct{ kind, chat, text, mention string }

type fakeOut struct {
	mu  sync.Mutex
	log []sent
}

func (f *fakeOut) add(s sent) { f.mu.Lock(); f.log = append(f.log, s); f.mu.Unlock() }
func (f *fakeOut) SendText(_ context.Context, chat, text string) error {
	f.add(sent{"text", chat, text, ""})
	return nil
}
func (f *fakeOut) SendToPhone(_ context.Context, p, text string) error {
	f.add(sent{"phone", p, text, ""})
	return nil
}
func (f *fakeOut) SendFile(_ context.Context, chat, name, _ string, _ []byte, _ string) error {
	f.add(sent{"file", chat, name, ""})
	return nil
}
func (f *fakeOut) ReplyMention(_ context.Context, chat, _, sender, _, text string) error {
	f.add(sent{"mention", chat, text, sender})
	return nil
}
func (f *fakeOut) MarkRead(context.Context, string, string, string)  {}
func (f *fakeOut) Typing(context.Context, string, bool)              {}
func (f *fakeOut) JoinGroup(context.Context, string) (string, error) { return "", nil }

const grp = "120363000000000001@g.us"

func newBot(t *testing.T, llmOut string) (*bot.Bot, *fakeOut) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{Owners: map[string]bool{"628111222333": true}, Allowed: map[string]bool{"628111222333": true},
		Blocked: map[string]bool{"628999": true}, AllowGroups: true, MaxPromptChars: 4000, MaxMediaBytes: 1 << 20,
		HTTPTimeout: time.Second, Timezone: time.UTC}
	st, err := files.Open(dir+"/files", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sc, _ := scheduler.Open(dir, 5)
	g, _ := groups.Open(dir, nil)
	out := &fakeOut{}
	mem, _ := memory.Open(dir, nil, 40, 0)
	t.Cleanup(func() { _ = mem.Close() })
	return &bot.Bot{Memory: mem, Cfg: cfg, Policy: authz.NewPolicy(cfg), Limiter: authz.NewLimiter(100), Gemini: fakeLLM{llmOut},
		Files: st, Sched: sc, Groups: g, Out: out, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Started: time.Now()}, out
}

func TestGroupFlow(t *testing.T) {
	b, out := newBot(t, "Halo semua! [SEND_TO:628111222333:spam]")
	ctx := context.Background()
	member := bot.Message{ID: "1", ChatID: grp, SenderID: "123456789@lid", IsGroup: true, Mentioned: true, Text: "@999 halo bot"}

	// 1. Group not enabled yet → silence.
	b.Handle(ctx, member)
	if len(out.log) != 0 {
		t.Fatal("bot answered in a group that the owner has not enabled")
	}
	// 2. A non-owner cannot enable it.
	b.Handle(ctx, bot.Message{ID: "2", ChatID: grp, SenderID: "1@lid", IsGroup: true, Mentioned: true, Text: "/bot on"})
	if b.Groups.Enabled(grp) {
		t.Fatal("non-owner enabled the group")
	}
	// 3. Owner enables it.
	b.Handle(ctx, bot.Message{ID: "3", ChatID: grp, SenderPhone: "628111222333", SenderID: "628111222333@s.whatsapp.net",
		IsGroup: true, Mentioned: true, Text: "@1234567 /bot on"})
	if !b.Groups.Enabled(grp) {
		t.Fatal("owner could not enable group")
	}
	out.log = nil
	// 4. Un-mentioned chatter is ignored.
	b.Handle(ctx, bot.Message{ID: "4", ChatID: grp, SenderID: "123456789@lid", IsGroup: true, Text: "ngobrol biasa"})
	if len(out.log) != 0 {
		t.Fatal("bot answered without being mentioned")
	}
	// 5. Mentioned member gets a quoted @reply, and cannot trigger SEND_TO.
	b.Handle(ctx, member)
	if len(out.log) != 1 || out.log[0].kind != "mention" || out.log[0].mention != "123456789@lid" {
		t.Fatalf("expected one @mention reply, got %+v", out.log)
	}
	if strings.Contains(out.log[0].text, "SEND_TO") {
		t.Fatal("directive leaked to group")
	}
	// 6. Blocked number stays blocked even inside an enabled group.
	out.log = nil
	b.Handle(ctx, bot.Message{ID: "6", ChatID: grp, SenderPhone: "628999", SenderID: "628999@s.whatsapp.net", IsGroup: true, Mentioned: true, Text: "hi"})
	if len(out.log) != 0 {
		t.Fatal("blocked number answered in group")
	}
}

func TestGroupJIDValidation(t *testing.T) {
	for _, bad := range []string{"../../etc@g.us", "628111@s.whatsapp.net", "", "12345@g.us\n"} {
		if groups.ValidJID(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestFileGeneration(t *testing.T) {
	d := &gen.Doc{Title: "Q/1:[x]", Caption: "c", Headers: []string{"A", "B"}, Rows: [][]string{{"=cmd|' /C calc'!A0", "2"}},
		Sections: []gen.Section{{Heading: "H", Body: "body"}}, Slides: []gen.Section{{Title: "S1", Content: "a\nb <x>"}}}
	for _, ext := range []string{".xlsx", ".pdf", ".pptx", ".csv"} {
		b, err := gen.Build(ext, d)
		if err != nil || len(b) < 20 {
			t.Fatalf("%s: %v", ext, err)
		}
		if ext == ".csv" && !strings.Contains(string(b), "'=cmd") {
			t.Fatal("CSV formula injection not neutralized")
		}
		if ext == ".pptx" {
			z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
			if err != nil || len(z.File) < 10 {
				t.Fatal("pptx not a valid package")
			}
		}
	}
	if _, err := gen.Build(".exe", d); err == nil {
		t.Fatal("generated disallowed format")
	}
}

func TestBackupEncryption(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	blob, err := google.Encrypt(key, []byte("secret tasks"))
	if err != nil || bytes.Contains(blob, []byte("secret")) {
		t.Fatal("backup not encrypted")
	}
	if pt, err := google.Decrypt(key, blob); err != nil || string(pt) != "secret tasks" {
		t.Fatal("round trip failed")
	}
	blob[len(blob)-1] ^= 1
	if _, err := google.Decrypt(key, blob); err == nil {
		t.Fatal("tampering not detected")
	}
}

func TestAdminIPAllowlist(t *testing.T) {
	nets := []netip.Prefix{netip.MustParsePrefix("108.61.75.9/32")}
	srv := statusapi.New("127.0.0.1:0", statusapi.Deps{Token: config.Secret(strings.Repeat("a", 40)), AllowedNets: nets,
		Origins: map[string]bool{}, Stats: func() map[string]any { return nil }})
	for ip, want := range map[string]int{"108.61.75.9": 200, "1.2.3.4": 403} {
		r := httptest.NewRequest("GET", "/api/v1/status", nil)
		r.Header.Set("CF-Connecting-IP", ip)
		r.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 40))
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: got %d want %d", ip, w.Code, want)
		}
	}
}

func TestHumanBehavior(t *testing.T) {
	h := human.New(human.Config{Enabled: true, MinRead: time.Second, MaxRead: 5 * time.Second, TypingWPM: 40,
		Variance: 0.3, MaxPerMinute: 2, MaxPerHour: 60})
	for range 50 {
		if d := h.ReadDelay("halo"); d < 700*time.Millisecond || d > 1300*time.Millisecond {
			t.Fatalf("read delay %v outside 1s±30%%", d)
		}
		if d := h.TypingDelay(strings.Repeat("kata ", 400)); d > 15*time.Second*13/10 || d < 10*time.Second {
			t.Fatalf("typing delay %v not capped at ~15s", d)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if h.WaitSlot(ctx) != nil || h.WaitSlot(ctx) != nil {
		t.Fatal("first two sends should pass")
	}
	if h.WaitSlot(ctx) == nil {
		t.Fatal("3rd send within a minute must wait (cap 2/min)")
	}
	if human.New(human.Config{}).Enabled() || human.New(human.Config{}).ReadDelay("x") != 0 {
		t.Fatal("disabled behavior must add no delay")
	}
}

func TestGeminiKeyRotation(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k := r.Header.Get("x-goog-api-key")
		mu.Lock()
		hits[k]++
		mu.Unlock()
		if k == "k1" {
			w.WriteHeader(429)
			return
		}
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
	}))
	defer srv.Close()
	hc := srv.Client()
	hc.Transport = rewrite{srv.URL}
	g := llm.NewGemini(hc, "gemini-2.5-flash", []config.Secret{"k1", "k2"})
	for range 3 {
		if out, err := g.Generate(context.Background(), "", nil, "hi", nil); err != nil || out != "ok" {
			t.Fatalf("rotation failed: %v", err)
		}
	}
	if hits["k1"] != 1 || hits["k2"] != 3 {
		t.Fatalf("exhausted key should be parked after one 429, got %v", hits)
	}
	if u, n := g.KeyStatus(); u != 1 || n != 2 {
		t.Fatalf("key status %d/%d", u, n)
	}
}

type rewrite struct{ base string }

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	u, _ := url.Parse(r.base)
	req.URL.Scheme, req.URL.Host = u.Scheme, u.Host
	return http.DefaultTransport.RoundTrip(req)
}

func TestSettingsAPI(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Owners: map[string]bool{"628111222333": true}, Allowed: map[string]bool{"628111222333": true},
		Blocked: map[string]bool{}, RatePerMinute: 10, GeminiModel: "gemini-2.5-flash", Human: config.HumanConfig{Enabled: true, MinReadMS: 1000, MaxReadMS: 5000,
			TypingWPM: 40, VariancePct: 30, MaxPerMinute: 5, MaxPerHour: 60, StartHour: 8, EndHour: 23}}
	pol := authz.NewPolicy(cfg)
	st, err := settings.Open(dir, settings.FromConfig(cfg), func(s settings.Settings) { pol.SetLists(s.Allowed, s.Blocked) })
	if err != nil {
		t.Fatal(err)
	}
	tok := strings.Repeat("a", 40)
	srv := statusapi.New("127.0.0.1:0", statusapi.Deps{Token: config.Secret(tok), Origins: map[string]bool{}, Settings: st, Owners: 1})
	put := func(body string) int {
		r := httptest.NewRequest("PUT", "/api/v1/settings", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, r)
		return w.Code
	}
	good := `{"allowed_numbers":["+62 811-555-0001"],"blocked_numbers":[],"allow_groups":true,"group_trigger":"","rate_per_minute":10,
	"human":{"enabled":true,"min_read_ms":500,"max_read_ms":3000,"typing_wpm":50,"variance_pct":20,"max_per_minute":4,"max_per_hour":50,"active_hours":false,"active_start":8,"active_end":23}}`
	if c := put(good); c != 200 {
		t.Fatalf("valid settings rejected: %d", c)
	}
	if pol.RoleOf("628115550001") != authz.RoleUser || pol.RoleOf("628111222333") != authz.RoleOwner {
		t.Fatal("settings not applied live (or owner lost)")
	}
	for name, bad := range map[string]string{
		"owner escalation": strings.Replace(good, `"allow_groups"`, `"owners":["628999"],"allow_groups"`, 1),
		"api key":          strings.Replace(good, `"allow_groups"`, `"gemini_api_key":"x","allow_groups"`, 1),
		"bad number":       strings.Replace(good, `+62 811-555-0001`, `12`, 1),
		"zero cap":         strings.Replace(good, `"max_per_minute":4`, `"max_per_minute":0`, 1),
	} {
		if c := put(bad); c == 200 {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "settings.json")); err != nil {
		t.Fatal("settings not persisted")
	}
}

// Memory is global: a rotated key continues the same conversation, a failed
// attempt does not record anything, and memory survives restart encrypted.
func TestGlobalMemoryAcrossKeys(t *testing.T) {
	dir := t.TempDir()
	key := bytes.Repeat([]byte{9}, 32)
	mem, err := memory.Open(dir, key, 40, 0)
	if err != nil {
		t.Fatal(err)
	}
	var seen [][]llm.Turn
	srvHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Contents []struct {
				Parts []struct{ Text string } `json:"parts"`
			} `json:"contents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		srvHits++
		var h []llm.Turn
		for _, c := range req.Contents {
			h = append(h, llm.Turn{Text: c.Parts[0].Text})
		}
		seen = append(seen, h)
		if r.Header.Get("x-goog-api-key") == "old" && srvHits > 1 {
			w.WriteHeader(429) // old key runs out mid-conversation
			return
		}
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
	}))
	defer srv.Close()
	hc := srv.Client()
	hc.Transport = rewrite{srv.URL}
	b, out := newBot(t, "")
	b.Gemini = llm.NewGemini(hc, "gemini-2.5-flash", []config.Secret{"old", "new"})
	b.Memory = mem
	ctx := context.Background()
	b.Handle(ctx, bot.Message{ID: "1", ChatID: "628111222333@s.whatsapp.net", SenderPhone: "628111222333", Text: "nama saya Budi"})
	b.Handle(ctx, bot.Message{ID: "2", ChatID: "628111222333@s.whatsapp.net", SenderPhone: "628111222333", Text: "siapa nama saya?"})
	last := seen[len(seen)-1]
	if len(last) != 3 || !strings.Contains(last[0].Text, "Budi") {
		t.Fatalf("new key did not receive old context: %+v", last)
	}
	if len(out.log) != 2 {
		t.Fatalf("expected 2 replies, got %d", len(out.log))
	}
	if len(mem.History("628111222333@s.whatsapp.net")) != 4 {
		t.Fatal("failed attempt on exhausted key must not add turns")
	}
	_ = mem.Close()
	raw, _ := os.ReadFile(filepath.Join(dir, "memory.bin"))
	if bytes.Contains(raw, []byte("Budi")) {
		t.Fatal("memory stored in plaintext")
	}
	mem2, err := memory.Open(dir, key, 40, 0)
	if err != nil || len(mem2.History("628111222333@s.whatsapp.net")) != 4 {
		t.Fatal("memory lost after restart")
	}
	_ = mem2.Close()
}

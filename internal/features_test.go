package internal_test

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/netip"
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
	"github.com/leoui/gemini-whatsapp-bot/internal/llm"
	"github.com/leoui/gemini-whatsapp-bot/internal/scheduler"
	"github.com/leoui/gemini-whatsapp-bot/internal/statusapi"
)

type fakeLLM struct{ out string }

func (f fakeLLM) Generate(context.Context, string, []llm.Turn, string, *llm.Media) (string, error) {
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
	return &bot.Bot{Cfg: cfg, Policy: authz.NewPolicy(cfg), Limiter: authz.NewLimiter(100), Gemini: fakeLLM{llmOut},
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

package bot

import (
	"testing"

	"github.com/leoui/gemini-whatsapp-bot/internal/llm"
)

func TestRecentMedia(t *testing.T) {
	var r RecentMedia
	r.Put("g", "alice", &llm.Media{MIME: "audio/ogg"})
	if len(r.Get("g", "alice")) != 0 {
		t.Fatal("voice notes must not be kept")
	}
	for i := 0; i < 6; i++ {
		r.Put("g", "alice", &llm.Media{MIME: "image/jpeg", Data: []byte("x")})
	}
	if n := len(r.Get("g", "alice")); n != recentPerUser {
		t.Fatalf("kept %d, want %d", n, recentPerUser)
	}
	if len(r.Get("g", "bob")) != 0 || len(r.Get("other", "alice")) != 0 {
		t.Fatal("attachments leaked to another person or chat")
	}
	r.Forget("g")
	if len(r.Get("g", "alice")) != 0 || r.bytes != 0 {
		t.Fatal("forget failed")
	}
}

func TestRecentMediaSurvivesRestart(t *testing.T) {
	p := t.TempDir() + "/recent.bin"
	key := make([]byte, 32)
	var a RecentMedia
	if err := a.Persist(p, key); err != nil {
		t.Fatal(err)
	}
	a.Put("chat", "alice", &llm.Media{MIME: "image/jpeg", Data: []byte("struk")})
	var b RecentMedia // "restart"
	if err := b.Persist(p, key); err != nil {
		t.Fatal(err)
	}
	got := b.Get("chat", "alice")
	if len(got) != 1 || string(got[0].Data) != "struk" {
		t.Fatalf("not restored: %v", got)
	}
}

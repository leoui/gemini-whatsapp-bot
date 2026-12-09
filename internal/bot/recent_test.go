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

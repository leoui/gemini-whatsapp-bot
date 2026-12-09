package bot

import (
	"testing"

	"github.com/leoui/gemini-whatsapp-bot/internal/llm"
)

func TestRecentMedia(t *testing.T) {
	var r RecentMedia
	r.Put("a", &llm.Media{MIME: "audio/ogg"})
	if r.Get("a") != nil {
		t.Fatal("voice notes must not be recalled")
	}
	img := &llm.Media{MIME: "image/jpeg"}
	r.Put("a", img)
	if r.Get("a") != img || r.Get("b") != nil {
		t.Fatal("recall per chat failed")
	}
	r.Forget("a")
	if r.Get("a") != nil {
		t.Fatal("forget failed")
	}
}

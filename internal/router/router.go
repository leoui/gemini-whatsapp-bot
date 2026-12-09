// Package router decides which LLM handles a message (port of router.js).
package router

import (
	"regexp"
	"strings"
)

type Target int

const (
	Gemini Target = iota
	Groq
)

var complexKeywords = []string{
	"excel", "spreadsheet", "xlsx", ".pdf", "pptx", "powerpoint", "buat file", "bikin file",
	"generate image", "create image", "draw ", "buat gambar", "bikin gambar", "buatkan gambar", "gambarin", "foto",
	"joke", "lelucon", "lucu", "humor", "cerita",
	"reminder", "remind me", "ingatkan", "ingetin", "schedule", "jadwal", "task",
	"jam berapa", "tanggal", "hari apa", "hari ini", "what time", "what day", "what date", "today",
	"send +", "kirim +", "bilang ke +", "chat +", "tell +",
	"maps", "where is", "lokasi", "calendar", "kalender",
	"calculate", "hitung", "analy", "analisa", "summarize", "ringkas", "extract",
	"search", "cari", "berita", "news",
}

var simplePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(hi|hello|hey|halo|hai|hei|yo|sup)[^a-z]?$`),
	regexp.MustCompile(`(?i)^(how are you|apa kabar|kabar (gimana|bagaimana|baik))[?!]?$`),
	regexp.MustCompile(`(?i)^(good (morning|afternoon|evening|night)|selamat (pagi|siang|sore|malam))[.!]?$`),
	regexp.MustCompile(`(?i)^(thanks|thank you|thx|makasih|terima kasih|ok|oke|okay|siap|noted)[.!]?$`),
}

func Classify(text string, hasMedia bool) Target {
	t := strings.TrimSpace(text)
	if hasMedia || t == "" || len(t) > 300 {
		return Gemini
	}
	lower := strings.ToLower(t)
	for _, kw := range complexKeywords {
		if strings.Contains(lower, kw) {
			return Gemini
		}
	}
	for _, p := range simplePatterns {
		if p.MatchString(t) {
			return Groq
		}
	}
	if len([]rune(t)) <= 30 {
		return Groq
	}
	return Gemini
}

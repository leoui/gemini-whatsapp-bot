// Package memory is the bot's global conversation memory.
//
// It is owned by the bot, NOT by any API key or provider: every Gemini key,
// Groq and Claude receive the same per-chat history, so rotating to a fresh
// key after quota exhaustion continues the conversation seamlessly. A turn is
// only recorded after a successful reply, so a failed attempt on an exhausted
// key never loses or duplicates context.
//
// The memory survives restarts: it is persisted to <data>/memory.bin
// (mode 0600), encrypted with AES-256-GCM when a key is configured.
package memory

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/leoui/gemini-whatsapp-bot/internal/google"
	"github.com/leoui/gemini-whatsapp-bot/internal/llm"
)

const maxChats = 5000

type entry struct {
	Turns []llm.Turn `json:"t"`
	Last  time.Time  `json:"l"`
}

type Store struct {
	mu      sync.Mutex
	path    string
	key     []byte // nil = plaintext (still 0600)
	limit   int
	ttl     time.Duration
	chats   map[string]*entry
	dirty   chan struct{}
	closed  chan struct{}
	loadErr error
}

// Open loads memory and starts a background flusher.
func Open(dir string, key []byte, limit int, ttl time.Duration) (*Store, error) {
	s := &Store{path: filepath.Join(dir, "memory.bin"), key: key, limit: limit, ttl: ttl,
		chats: map[string]*entry{}, dirty: make(chan struct{}, 1), closed: make(chan struct{})}
	b, err := os.ReadFile(s.path) // #nosec G304 -- fixed name inside 0700 data dir
	switch {
	case err == nil:
		if err := s.load(b); err != nil {
			// Never block startup on old/foreign memory: keep the file aside
			// for inspection and start empty.
			_ = os.Rename(s.path, s.path+".unreadable")
			s.chats = map[string]*entry{}
			s.loadErr = err
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	go s.flusher()
	return s, nil
}

// load accepts encrypted or plain JSON (key added/removed later).
func (s *Store) load(b []byte) error {
	if s.key != nil {
		if p, err := google.Decrypt(s.key, b); err == nil {
			return json.Unmarshal(p, &s.chats)
		}
	}
	if err := json.Unmarshal(b, &s.chats); err != nil {
		return errors.New("memory.bin unreadable (MEMORY_KEY changed?); moved aside, starting fresh")
	}
	return nil
}

// LoadErr reports a memory file that was moved aside at startup.
func (s *Store) LoadErr() error { return s.loadErr }

// History returns a copy of a chat's turns.
func (s *Store) History(chat string) []llm.Turn {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.chats[chat]
	if e == nil || (s.ttl > 0 && time.Since(e.Last) > s.ttl) {
		return nil
	}
	return append([]llm.Turn(nil), e.Turns...)
}

// Append records turns after a successful reply.
func (s *Store) Append(chat string, turns ...llm.Turn) {
	s.mu.Lock()
	e := s.chats[chat]
	if e == nil {
		if len(s.chats) >= maxChats {
			s.evictOldest()
		}
		e = &entry{}
		s.chats[chat] = e
	}
	e.Turns = append(e.Turns, turns...)
	if len(e.Turns) > s.limit {
		e.Turns = e.Turns[len(e.Turns)-s.limit:]
	}
	for len(e.Turns) > 0 && e.Turns[0].Role != "user" {
		e.Turns = e.Turns[1:] // history must start with a user turn
	}
	e.Last = time.Now()
	s.mu.Unlock()
	select {
	case s.dirty <- struct{}{}:
	default:
	}
}

// Forget clears one chat (e.g. "/reset").
func (s *Store) Forget(chat string) {
	s.mu.Lock()
	delete(s.chats, chat)
	s.mu.Unlock()
	select {
	case s.dirty <- struct{}{}:
	default:
	}
}

func (s *Store) Chats() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.chats) }

func (s *Store) evictOldest() {
	var oldK string
	var oldT time.Time
	for k, e := range s.chats {
		if oldK == "" || e.Last.Before(oldT) {
			oldK, oldT = k, e.Last
		}
	}
	delete(s.chats, oldK)
}

func (s *Store) flusher() {
	for {
		select {
		case <-s.dirty:
			time.Sleep(2 * time.Second) // coalesce bursts
			_ = s.Flush()
		case <-s.closed:
			return
		}
	}
}

// Flush writes memory atomically.
func (s *Store) Flush() error {
	s.mu.Lock()
	b, err := json.Marshal(s.chats)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if s.key != nil {
		if b, err = google.Encrypt(s.key, b); err != nil {
			return err
		}
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) Close() error { close(s.closed); return s.Flush() }

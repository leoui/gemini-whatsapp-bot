// Package keystore holds API keys added from the web admin. Keys are
// write-only from the web: the API never returns them, only a short hint.
// They are stored AES-GCM encrypted (MEMORY_KEY) in <data>/keys.bin, 0600.
package keystore

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/leoui/gemini-whatsapp-bot/internal/google"
)

const maxKeys = 20

// Google has more than one key format (classic "AIza…" and newer ones), so
// only the character set and length are checked here; Ping verifies the key.
var geminiKeyRe = regexp.MustCompile(`^[0-9A-Za-z._\-]{20,200}$`)

var (
	ErrFormat    = errors.New("format key tidak valid (hanya huruf, angka, titik, - dan _; tanpa spasi)")
	ErrDuplicate = errors.New("key ini sudah terdaftar")
	ErrFull      = errors.New("maksimal 20 key")
	ErrNoEnc     = errors.New("MEMORY_KEY belum diset di server; key tidak bisa disimpan terenkripsi")
)

type Entry struct {
	ID    string    `json:"id"`
	Key   string    `json:"key"`
	Added time.Time `json:"added"`
}

type Store struct {
	mu   sync.Mutex
	path string
	enc  []byte
	list []Entry
}

func Open(dir string, enc []byte) (*Store, error) {
	s := &Store{path: filepath.Join(dir, "keys.bin"), enc: enc}
	b, err := os.ReadFile(s.path) // #nosec G304 -- fixed name inside 0700 data dir
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if enc == nil {
		return nil, ErrNoEnc
	}
	p, err := google.Decrypt(enc, b)
	if err != nil {
		return nil, errors.New("keys.bin: cannot decrypt (MEMORY_KEY changed?)")
	}
	return s, json.Unmarshal(p, &s.list)
}

// ValidFormat reports whether k looks like a Gemini API key.
func ValidFormat(k string) bool { return geminiKeyRe.MatchString(k) }

func (s *Store) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.list))
	for i, e := range s.list {
		out[i] = e.Key
	}
	return out
}

func (s *Store) Entries() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Entry(nil), s.list...)
}

// Add stores a key; existing lists keys already configured on the server.
func (s *Store) Add(k string, existing []string) (Entry, error) {
	if s.enc == nil {
		return Entry{}, ErrNoEnc
	}
	if !ValidFormat(k) {
		return Entry{}, ErrFormat
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.list) >= maxKeys {
		return Entry{}, ErrFull
	}
	for _, e := range existing {
		if e == k {
			return Entry{}, ErrDuplicate
		}
	}
	for _, e := range s.list {
		if e.Key == k {
			return Entry{}, ErrDuplicate
		}
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	e := Entry{ID: hex.EncodeToString(b[:]), Key: k, Added: time.Now().UTC()}
	s.list = append(s.list, e)
	if err := s.persist(); err != nil {
		s.list = s.list[:len(s.list)-1]
		return Entry{}, err
	}
	return e, nil
}

func (s *Store) Remove(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, e := range s.list {
		if e.ID == id {
			old := s.list
			s.list = append(append([]Entry(nil), s.list[:i]...), s.list[i+1:]...)
			if err := s.persist(); err != nil {
				s.list = old
				return false, err
			}
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) persist() error {
	p, err := json.Marshal(s.list)
	if err != nil {
		return err
	}
	c, err := google.Encrypt(s.enc, p)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, c, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

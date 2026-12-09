// Package files stores received and generated files safely.
//
// Original bugs fixed:
//   - fileManager.saveReceivedMedia used the sender-controlled document
//     filename directly in path.join → "../../.ssh/authorized_keys" wrote
//     anywhere the process could write (path traversal / RCE).
//   - gemini.generateFile used an LLM-chosen filename the same way (prompt
//     injection → arbitrary file write).
//
// Here every path is opened through os.Root (Go ≥1.24), which makes escape
// from the data directory impossible even via symlinks, and names are
// rebuilt from a strict allowlist.
package files

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"
)

var (
	ErrTooLarge       = errors.New("file too large")
	ErrBadType        = errors.New("file type not allowed")
	unsafeChars       = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)
	allowedExt        = map[string]bool{".txt": true, ".csv": true, ".md": true, ".json": true, ".html": true, ".pdf": true, ".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".mp4": true, ".ogg": true, ".mp3": true, ".xlsx": true, ".docx": true, ".pptx": true}
	allowedMIMEPrefix = []string{"image/", "video/", "audio/", "text/plain", "text/csv", "application/pdf",
		"application/vnd.openxmlformats-officedocument."}
)

type Store struct {
	root    *os.Root
	maxSize int64
}

func Open(dir string, maxSize int64) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	for _, d := range []string{"received", "generated"} {
		if err := r.Mkdir(d, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return &Store{root: r, maxSize: maxSize}, nil
}

func (s *Store) Close() error { return s.root.Close() }

// SafeName produces a collision-resistant, traversal-free file name.
func SafeName(userName string) (string, error) {
	base := path.Base(strings.ReplaceAll(userName, `\`, "/"))
	ext := strings.ToLower(path.Ext(base))
	if !allowedExt[ext] {
		return "", ErrBadType
	}
	stem := unsafeChars.ReplaceAllString(strings.TrimSuffix(base, path.Ext(base)), "_")
	stem = strings.Trim(stem, "._-")
	if len(stem) > 48 {
		stem = stem[:48]
	}
	if stem == "" {
		stem = "file"
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	return fmt.Sprintf("%s_%s%s", stem, hex.EncodeToString(rnd[:]), ext), nil
}

func AllowedMIME(m string) bool {
	m = strings.ToLower(m)
	for _, p := range allowedMIMEPrefix {
		if strings.HasPrefix(m, p) {
			return true
		}
	}
	return false
}

// Save writes data to <kind>/<safe name> with mode 0600 and returns the name.
func (s *Store) Save(kind, userName string, data []byte) (string, error) {
	if kind != "received" && kind != "generated" {
		return "", errors.New("invalid kind")
	}
	if int64(len(data)) > s.maxSize {
		return "", ErrTooLarge
	}
	name, err := SafeName(userName)
	if err != nil {
		return "", err
	}
	rel := kind + "/" + name
	f, err := s.root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = s.root.Remove(rel)
		return "", err
	}
	return rel, f.Close()
}

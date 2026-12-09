package keystore

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestKeystore(t *testing.T) {
	dir := t.TempDir()
	enc := bytes.Repeat([]byte{7}, 32)
	s, err := Open(dir, enc)
	if err != nil {
		t.Fatal(err)
	}
	good := "AIzaSyA1234567890abcdefghijklmnopqrstuv"
	if _, err := s.Add("not-a-key", nil); err != ErrFormat {
		t.Fatalf("format: %v", err)
	}
	if _, err := s.Add(good, []string{good}); err != ErrDuplicate {
		t.Fatalf("dup with server key: %v", err)
	}
	e, err := s.Add(good, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "keys.bin"))
	if bytes.Contains(raw, []byte(good)) {
		t.Fatal("key stored in plaintext")
	}
	if st, _ := os.Stat(filepath.Join(dir, "keys.bin")); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}
	s2, err := Open(dir, enc)
	if err != nil || len(s2.Keys()) != 1 || s2.Keys()[0] != good {
		t.Fatalf("reload: %v %v", s2.Keys(), err)
	}
	if ok, _ := s2.Remove(e.ID); !ok || len(s2.Keys()) != 0 {
		t.Fatal("remove failed")
	}
	if _, err := Open(dir, bytes.Repeat([]byte{8}, 32)); err == nil {
		t.Fatal("wrong key must fail")
	}
	if _, err := (&Store{path: filepath.Join(dir, "x")}).Add(good, nil); err != ErrNoEnc {
		t.Fatal("must refuse without encryption key")
	}
}

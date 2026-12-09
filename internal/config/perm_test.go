package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSecretPerm(t *testing.T) {
	cd := t.TempDir()
	t.Setenv("CREDENTIALS_DIRECTORY", cd)
	in := filepath.Join(cd, "gemini")
	for _, c := range []struct {
		p    string
		m    os.FileMode
		want bool
	}{
		{in, 0o440, true}, {in, 0o400, true}, {in, 0o444, false},
		{"/etc/x", 0o440, false}, {"/etc/x", 0o600, true},
		{filepath.Join(cd, "../evil"), 0o440, false},
	} {
		if got := secretPermOK(c.p, c.m); got != c.want {
			t.Errorf("%s %o: got %v", c.p, c.m, got)
		}
	}
}

// Package groups keeps the allowlist of WhatsApp groups the bot may talk in.
//
// Security model:
//   - Being added to a group does NOT enable the bot there. Only an owner can
//     enable a group, by sending "/bot on" inside it (or via GROUPS env).
//   - In an enabled group, ANY member may talk to the bot, but only when they
//     summon it with an @mention (or the configured trigger word). Group
//     members get the lowest privilege: no SEND_TO, no calendar, no /cl.
//   - State is persisted atomically with mode 0600.
package groups

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
)

var groupJID = regexp.MustCompile(`^[0-9]{5,40}(-[0-9]{5,20})?@g\.us$`)

type Store struct {
	mu   sync.Mutex
	path string
	set  map[string]bool
}

func ValidJID(j string) bool { return groupJID.MatchString(j) }

func Open(dir string, seed []string) (*Store, error) {
	s := &Store{path: filepath.Join(dir, "groups.json"), set: map[string]bool{}}
	b, err := os.ReadFile(s.path) // #nosec G304 -- fixed name inside 0700 data dir
	if err == nil {
		var list []string
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, err
		}
		for _, j := range list {
			if ValidJID(j) {
				s.set[j] = true
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, j := range seed {
		if ValidJID(j) {
			s.set[j] = true
		}
	}
	return s, nil
}

func (s *Store) Enabled(j string) bool { s.mu.Lock(); defer s.mu.Unlock(); return s.set[j] }

func (s *Store) Set(j string, on bool) error {
	if !ValidJID(j) {
		return errors.New("invalid group id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if on {
		s.set[j] = true
	} else {
		delete(s.set, j)
	}
	return s.persist()
}

func (s *Store) List() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.set))
	for j := range s.set {
		out = append(out, j)
	}
	sort.Strings(out)
	return out
}

func (s *Store) persist() error {
	list := make([]string, 0, len(s.set))
	for j := range s.set {
		list = append(list, j)
	}
	sort.Strings(list)
	b, _ := json.Marshal(list)
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Package settings holds the NON-SECRET settings the owner may change from
// the web admin at runtime. They are stored in <data>/settings.json (0600)
// and override the corresponding env values.
//
// Deliberately NOT editable from the web (env/secret files only):
//   - API keys, tokens, Google credentials, backup key — a leaked admin token
//     must never let anyone read or swap credentials;
//   - OWNER_NUMBERS — owners can trigger SEND_TO, /cl and the calendar, so a
//     leaked token must not be able to promote a number to owner;
//   - network settings (bind address, CORS origins, admin IP allowlist).
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/leoui/gemini-whatsapp-bot/internal/config"
)

const maxNumbers = 500

var e164 = regexp.MustCompile(`^[1-9][0-9]{6,14}$`)

type Human struct {
	Enabled      bool `json:"enabled"`
	MinReadMS    int  `json:"min_read_ms"`
	MaxReadMS    int  `json:"max_read_ms"`
	TypingWPM    int  `json:"typing_wpm"`
	VariancePct  int  `json:"variance_pct"`
	MaxPerMinute int  `json:"max_per_minute"`
	MaxPerHour   int  `json:"max_per_hour"`
	ActiveHours  bool `json:"active_hours"`
	StartHour    int  `json:"active_start"`
	EndHour      int  `json:"active_end"`
}

type Settings struct {
	Allowed       []string  `json:"allowed_numbers"`
	Blocked       []string  `json:"blocked_numbers"`
	AllowGroups   bool      `json:"allow_groups"`
	GroupTrigger  string    `json:"group_trigger"`
	RatePerMinute int       `json:"rate_per_minute"` // per sender
	Human         Human     `json:"human"`
	GeminiModel   string    `json:"gemini_model"`
	Contacts      []Contact `json:"contacts"`
}

// Contact lets the bot recognise a person by number and call them by name.
type Contact struct {
	Number string `json:"number"`
	Name   string `json:"name"`
}

var nameRe = regexp.MustCompile(`^[\p{L}\p{N} .'\-]{1,40}$`)

// FromConfig builds the initial settings from env configuration.
func FromConfig(c *config.Config) Settings {
	s := Settings{AllowGroups: c.AllowGroups, GroupTrigger: c.GroupTrigger, RatePerMinute: c.RatePerMinute,
		Human: Human(c.Human), GeminiModel: c.GeminiModel}
	for n := range c.Allowed {
		if !c.Owners[n] { // owners are implicit; listed separately
			s.Allowed = append(s.Allowed, n)
		}
	}
	for n := range c.Blocked {
		s.Blocked = append(s.Blocked, n)
	}
	sort.Strings(s.Allowed)
	sort.Strings(s.Blocked)
	return s
}

// Validate normalizes and checks every field; it never trusts the client.
func (s *Settings) Validate() error {
	var errs []error
	norm := func(name string, in []string) []string {
		if len(in) > maxNumbers {
			errs = append(errs, fmt.Errorf("%s: at most %d numbers", name, maxNumbers))
			in = in[:maxNumbers]
		}
		seen := map[string]bool{}
		out := []string{}
		for _, raw := range in {
			p := config.NormalizePhone(raw)
			if p == "" {
				continue
			}
			if !e164.MatchString(p) {
				errs = append(errs, fmt.Errorf("%s: %q is not a valid number", name, raw))
				continue
			}
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
		sort.Strings(out)
		return out
	}
	s.Allowed, s.Blocked = norm("allowed_numbers", s.Allowed), norm("blocked_numbers", s.Blocked)
	if len(s.GroupTrigger) > 0 && (len(s.GroupTrigger) < 3 || len(s.GroupTrigger) > 32) {
		errs = append(errs, errors.New("group_trigger must be empty or 3-32 characters"))
	}
	if len(s.Contacts) > maxNumbers {
		errs = append(errs, fmt.Errorf("contacts: at most %d", maxNumbers))
		s.Contacts = s.Contacts[:maxNumbers]
	}
	seenC := map[string]bool{}
	contacts := []Contact{}
	for _, c := range s.Contacts {
		n := config.NormalizePhone(c.Number)
		name := strings.Join(strings.Fields(c.Name), " ")
		switch {
		case n == "" && name == "":
			continue
		case !e164.MatchString(n):
			errs = append(errs, fmt.Errorf("contacts: %q is not a valid number", c.Number))
		case !nameRe.MatchString(name):
			errs = append(errs, fmt.Errorf("contacts: name for %s must be 1-40 letters/numbers", n))
		case seenC[n]:
			errs = append(errs, fmt.Errorf("contacts: %s listed twice", n))
		default:
			seenC[n] = true
			contacts = append(contacts, Contact{n, name})
		}
	}
	sort.Slice(contacts, func(i, j int) bool { return contacts[i].Name < contacts[j].Name })
	s.Contacts = contacts
	if !config.GeminiModelRe.MatchString(s.GeminiModel) {
		errs = append(errs, errors.New("gemini_model must look like gemini-2.5-flash"))
	}
	if s.RatePerMinute < 1 || s.RatePerMinute > 120 {
		errs = append(errs, errors.New("rate_per_minute must be 1-120"))
	}
	h := s.Human
	switch {
	case h.MinReadMS < 0 || h.MaxReadMS > 60000 || h.MaxReadMS < h.MinReadMS:
		errs = append(errs, errors.New("read delay must satisfy 0 <= min <= max <= 60000 ms"))
	case h.TypingWPM < 5 || h.TypingWPM > 300:
		errs = append(errs, errors.New("typing_wpm must be 5-300"))
	case h.VariancePct < 0 || h.VariancePct > 90:
		errs = append(errs, errors.New("variance_pct must be 0-90"))
	case h.MaxPerMinute < 1 || h.MaxPerMinute > 60 || h.MaxPerHour < h.MaxPerMinute || h.MaxPerHour > 1000:
		errs = append(errs, errors.New("limits must satisfy 1 <= per_minute <= 60 and per_minute <= per_hour <= 1000"))
	case h.StartHour < 0 || h.StartHour > 23 || h.EndHour < 0 || h.EndHour > 24 || (h.ActiveHours && h.StartHour == h.EndHour):
		errs = append(errs, errors.New("active hours must be 0-23 / 0-24 and not equal"))
	}
	return errors.Join(errs...)
}

// Store persists settings and notifies subscribers on change.
type Store struct {
	mu    sync.Mutex
	path  string
	cur   Settings
	apply func(Settings)
}

// Open loads saved settings (if any) on top of the env defaults and applies
// them once via apply.
func Open(dir string, defaults Settings, apply func(Settings)) (*Store, error) {
	st := &Store{path: filepath.Join(dir, "settings.json"), cur: defaults, apply: apply}
	b, err := os.ReadFile(st.path) // #nosec G304 -- fixed name inside 0700 data dir
	switch {
	case err == nil:
		s := Settings{GeminiModel: defaults.GeminiModel} // older files lack the field
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("settings.json: %w", err)
		}
		if err := s.Validate(); err != nil {
			return nil, fmt.Errorf("settings.json: %w", err)
		}
		st.cur = s
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	apply(st.cur)
	return st, nil
}

func (st *Store) Get() Settings { st.mu.Lock(); defer st.mu.Unlock(); return st.cur }

// Update validates, persists atomically, then applies.
func (st *Store) Update(s Settings) (Settings, error) {
	if s.GeminiModel == "" { // client that does not know the field: keep current
		s.GeminiModel = st.Get().GeminiModel
	}
	if err := s.Validate(); err != nil {
		return Settings{}, err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return Settings{}, err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return Settings{}, err
	}
	if err := os.Rename(tmp, st.path); err != nil {
		return Settings{}, err
	}
	st.cur = s
	st.apply(s)
	return s, nil
}

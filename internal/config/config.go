// Package config loads and validates runtime configuration.
//
// Hardening vs. the original Node.js app:
//   - Secrets come ONLY from the environment or from files referenced by
//     *_FILE variables (Docker/K8s/systemd-creds secrets). They are never
//     written to a JSON config file in $HOME and never exported.
//   - Every value is validated at startup; the process refuses to start
//     with an insecure configuration (fail closed).
//   - Default access policy is deny-all: with no allowlist, nobody can talk
//     to the bot.
package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Secret is a string that never prints its value.
type Secret string

func (Secret) String() string                 { return "[REDACTED]" }
func (Secret) GoString() string               { return "[REDACTED]" }
func (s Secret) Reveal() string               { return string(s) }
func (s Secret) MarshalText() ([]byte, error) { return []byte("[REDACTED]"), nil }

type Config struct {
	DataDir string // session DB, scheduler state, files (0700)

	GeminiKeys  []Secret
	GeminiModel string
	GroqKey     Secret
	GroqModel   string
	ClaudeKey   Secret
	ClaudeModel string

	// Access control (E.164 digits, exact match).
	Owners  map[string]bool // may use privileged features: SEND_TO, /health, /cl
	Allowed map[string]bool // may chat with the bot
	Blocked map[string]bool

	GroupTrigger string   // optional literal keyword (not a regex); @mention always works
	AllowGroups  bool     // master switch; groups must ALSO be enabled by an owner
	GroupSeed    []string // group JIDs enabled at startup (GROUPS env)

	CFAccountID string // Cloudflare account for Workers AI images
	CFAIToken   Secret
	ImagenModel string

	GoogleClientID, GoogleSecret, GoogleRefresh Secret
	CalendarID                                  string
	DriveFolderID                               string
	BackupKey                                   []byte // 32 bytes; required for Drive backup
	BackupEvery                                 time.Duration
	MemoryKey                                   []byte // encrypts memory.bin; falls back to BackupKey
	MemoryTurns                                 int
	MemoryTTL                                   time.Duration

	StatusAddr   string          // default 127.0.0.1:3001
	StatusToken  Secret          // required if StatusAddr is set
	AdminOrigins map[string]bool // CORS allowlist for the web app
	AdminNets    []netip.Prefix  // ADMIN_ALLOWED_IPS: client IPs/CIDRs allowed to use the admin API

	Human HumanConfig

	RatePerMinute   int
	MaxMediaBytes   int64
	MaxPromptChars  int
	MaxTasksPerUser int
	HTTPTimeout     time.Duration
	Timezone        *time.Location
	LogLevel        string
}

var (
	e164          = regexp.MustCompile(`^[1-9][0-9]{6,14}$`)
	driveID       = regexp.MustCompile(`^[A-Za-z0-9_-]{10,100}$`)
	modelName     = regexp.MustCompile(`^[a-zA-Z0-9.\-_]{1,64}$`)
	GeminiModelRe = regexp.MustCompile(`^gemini-[0-9a-z.\-]{1,60}$`)
	allowedGemini = map[string]bool{"gemini-2.5-flash": true, "gemini-2.5-pro": true, "gemini-2.0-flash": true}
)

// Load reads configuration from the environment.
func Load() (*Config, error) {
	var errs []error
	c := &Config{
		DataDir:         env("WABOT_DATA_DIR", "/var/lib/wabot"),
		GeminiModel:     env("GEMINI_MODEL", "gemini-2.5-flash"),
		GroqModel:       env("GROQ_MODEL", "llama-3.3-70b-versatile"),
		ClaudeModel:     env("CLAUDE_MODEL", "claude-sonnet-5-5"),
		GroupTrigger:    strings.ToLower(strings.TrimSpace(env("GROUP_TRIGGER", ""))),
		AllowGroups:     env("ALLOW_GROUPS", "true") == "true",
		GroupSeed:       splitList(env("GROUPS", "")),
		ImagenModel:     env("IMAGEN_MODEL", "imagen-4.0-generate-001"),
		CalendarID:      env("GOOGLE_CALENDAR_ID", "primary"),
		DriveFolderID:   env("GOOGLE_DRIVE_FOLDER_ID", ""),
		BackupEvery:     time.Duration(envInt("BACKUP_INTERVAL_HOURS", 24, &errs)) * time.Hour,
		StatusAddr:      env("STATUS_ADDR", "127.0.0.1:3001"),
		LogLevel:        env("LOG_LEVEL", "info"),
		RatePerMinute:   envInt("RATE_PER_MINUTE", 10, &errs),
		MaxMediaBytes:   int64(envInt("MAX_MEDIA_MB", 15, &errs)) << 20,
		MaxPromptChars:  envInt("MAX_PROMPT_CHARS", 4000, &errs),
		MaxTasksPerUser: envInt("MAX_TASKS_PER_USER", 20, &errs),
		HTTPTimeout:     time.Duration(envInt("HTTP_TIMEOUT_SEC", 60, &errs)) * time.Second,
	}

	tz, err := time.LoadLocation(env("TZ", "Asia/Jakarta"))
	if err != nil {
		errs = append(errs, fmt.Errorf("TZ: %w", err))
		tz = time.UTC
	}
	c.Timezone = tz

	if !filepath.IsAbs(c.DataDir) {
		errs = append(errs, errors.New("WABOT_DATA_DIR must be an absolute path"))
	}

	for _, k := range splitList(secret("GEMINI_API_KEY", &errs)) {
		c.GeminiKeys = append(c.GeminiKeys, Secret(k))
	}
	if len(c.GeminiKeys) == 0 {
		errs = append(errs, errors.New("GEMINI_API_KEY (or GEMINI_API_KEY_FILE) is required"))
	}
	c.GroqKey = Secret(secret("GROQ_API_KEY", &errs))
	c.ClaudeKey = Secret(secret("CLAUDE_API_KEY", &errs))
	c.StatusToken = Secret(secret("STATUS_TOKEN", &errs))
	c.CFAIToken = Secret(secret("CF_AI_TOKEN", &errs))
	c.CFAccountID = env("CF_ACCOUNT_ID", "")
	c.GoogleClientID = Secret(secret("GOOGLE_CLIENT_ID", &errs))
	c.GoogleSecret = Secret(secret("GOOGLE_CLIENT_SECRET", &errs))
	c.GoogleRefresh = Secret(secret("GOOGLE_REFRESH_TOKEN", &errs))
	if bk := secret("BACKUP_KEY", &errs); bk != "" {
		k, err := hex.DecodeString(bk)
		if err != nil || len(k) != 32 {
			errs = append(errs, errors.New("BACKUP_KEY must be 64 hex chars (openssl rand -hex 32)"))
		}
		c.BackupKey = k
	}
	if mk := secret("MEMORY_KEY", &errs); mk != "" {
		k, err := hex.DecodeString(mk)
		if err != nil || len(k) != 32 {
			errs = append(errs, errors.New("MEMORY_KEY must be 64 hex chars (openssl rand -hex 32)"))
		}
		c.MemoryKey = k
	} else {
		c.MemoryKey = c.BackupKey
	}
	c.MemoryTurns = envInt("MEMORY_TURNS", 40, &errs)
	c.MemoryTTL = time.Duration(envInt("MEMORY_TTL_DAYS", 30, &errs)) * 24 * time.Hour
	if c.MemoryTurns < 2 || c.MemoryTurns > 400 {
		errs = append(errs, errors.New("MEMORY_TURNS must be 2-400"))
	}
	if c.DriveFolderID != "" && !driveID.MatchString(c.DriveFolderID) {
		errs = append(errs, errors.New("GOOGLE_DRIVE_FOLDER_ID has invalid characters"))
	}
	if len(c.CalendarID) > 200 || strings.ContainsAny(c.CalendarID, "/?#") {
		errs = append(errs, errors.New("GOOGLE_CALENDAR_ID invalid"))
	}
	if !modelName.MatchString(c.ImagenModel) {
		errs = append(errs, errors.New("IMAGEN_MODEL has invalid characters"))
	}

	if !allowedGemini[c.GeminiModel] && !GeminiModelRe.MatchString(c.GeminiModel) {
		errs = append(errs, fmt.Errorf("GEMINI_MODEL %q not in allowlist", c.GeminiModel))
	}
	for name, v := range map[string]string{"GROQ_MODEL": c.GroqModel, "CLAUDE_MODEL": c.ClaudeModel} {
		if !modelName.MatchString(v) {
			errs = append(errs, fmt.Errorf("%s has invalid characters", name))
		}
	}

	c.AdminOrigins = map[string]bool{}
	for _, o := range splitList(env("ADMIN_ORIGINS", "https://botkita.pages.dev")) {
		if !strings.HasPrefix(o, "https://") || strings.ContainsAny(o[8:], "/*") {
			errs = append(errs, fmt.Errorf("ADMIN_ORIGINS: %q must be an https origin without path or wildcard", o))
			continue
		}
		c.AdminOrigins[o] = true
	}
	for _, raw := range splitList(env("ADMIN_ALLOWED_IPS", "")) {
		if !strings.Contains(raw, "/") {
			if a, err := netip.ParseAddr(raw); err == nil {
				raw = netip.PrefixFrom(a, a.BitLen()).String()
			}
		}
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("ADMIN_ALLOWED_IPS: %q invalid", raw))
			continue
		}
		c.AdminNets = append(c.AdminNets, p.Masked())
	}
	c.Human = HumanConfig{
		Enabled:   env("HUMAN_BEHAVIOR", "true") == "true",
		MinReadMS: envInt("HUMAN_MIN_READ_MS", 1000, &errs), MaxReadMS: envInt("HUMAN_MAX_READ_MS", 5000, &errs),
		TypingWPM: envInt("HUMAN_TYPING_WPM", 40, &errs), VariancePct: envInt("HUMAN_VARIANCE_PCT", 30, &errs),
		MaxPerMinute: envInt("HUMAN_MAX_PER_MINUTE", 5, &errs), MaxPerHour: envInt("HUMAN_MAX_PER_HOUR", 60, &errs),
		ActiveHours: env("HUMAN_ACTIVE_HOURS", "false") == "true",
		StartHour:   envInt("HUMAN_ACTIVE_START", 8, &errs), EndHour: envInt("HUMAN_ACTIVE_END", 23, &errs),
	}
	if h := c.Human; h.MinReadMS < 0 || h.MaxReadMS < h.MinReadMS || h.TypingWPM < 5 || h.VariancePct < 0 || h.VariancePct > 90 ||
		h.MaxPerMinute < 1 || h.MaxPerHour < h.MaxPerMinute || h.StartHour < 0 || h.StartHour > 23 || h.EndHour < 0 || h.EndHour > 24 {
		errs = append(errs, errors.New("HUMAN_* settings out of range"))
	}
	c.Owners = phoneSet("OWNER_NUMBERS", &errs)
	c.Allowed = phoneSet("ALLOWED_NUMBERS", &errs)
	c.Blocked = phoneSet("BLOCKED_NUMBERS", &errs)
	for o := range c.Owners { // owners are implicitly allowed
		c.Allowed[o] = true
	}
	if len(c.Allowed) == 0 {
		errs = append(errs, errors.New("ALLOWED_NUMBERS or OWNER_NUMBERS must list at least one number (deny-all default)"))
	}
	if c.GroupTrigger != "" && len(c.GroupTrigger) < 3 {
		errs = append(errs, errors.New("GROUP_TRIGGER must be empty or >= 3 chars"))
	}

	if c.StatusAddr != "" {
		if len(c.StatusToken) < 32 {
			errs = append(errs, errors.New("STATUS_TOKEN must be >= 32 chars when STATUS_ADDR is set (set STATUS_ADDR= to disable)"))
		}
		if !strings.HasPrefix(c.StatusAddr, "127.0.0.1:") && !strings.HasPrefix(c.StatusAddr, "[::1]:") &&
			env("STATUS_ALLOW_PUBLIC", "false") != "true" {
			errs = append(errs, errors.New("STATUS_ADDR must bind loopback unless STATUS_ALLOW_PUBLIC=true (put a TLS reverse proxy in front)"))
		}
	}
	if c.RatePerMinute < 1 || c.MaxMediaBytes < 1 || c.MaxPromptChars < 100 || c.MaxTasksPerUser < 1 || c.HTTPTimeout < time.Second {
		errs = append(errs, errors.New("numeric limits out of range"))
	}
	return c, errors.Join(errs...)
}

// HumanConfig controls anti-ban human pacing (HUMAN_* env).
type HumanConfig struct {
	Enabled                  bool
	MinReadMS, MaxReadMS     int
	TypingWPM                int
	VariancePct              int
	MaxPerMinute, MaxPerHour int
	ActiveHours              bool
	StartHour, EndHour       int
}

// NormalizePhone strips everything but digits (accepts "+62 812-..." forms).
func NormalizePhone(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func phoneSet(name string, errs *[]error) map[string]bool {
	m := map[string]bool{}
	for _, raw := range splitList(os.Getenv(name)) {
		p := NormalizePhone(raw)
		if !e164.MatchString(p) {
			*errs = append(*errs, fmt.Errorf("%s: %q is not a valid E.164 number", name, raw))
			continue
		}
		m[p] = true
	}
	return m
}

// secret reads NAME or the file at NAME_FILE (preferred). Files must not be
// group/world readable.
func secret(name string, errs *[]error) string {
	if path := os.Getenv(name + "_FILE"); path != "" {
		st, err := os.Stat(path) // #nosec G703 -- path supplied by operator env, not user input
		if err != nil {
			*errs = append(*errs, fmt.Errorf("%s_FILE: %w", name, err))
			return ""
		}
		if !secretPermOK(path, st.Mode().Perm()) {
			*errs = append(*errs, fmt.Errorf("%s_FILE %s must have mode 0600 or stricter", name, path))
			return ""
		}
		b, err := os.ReadFile(path) // #nosec G304 G703 -- operator-supplied secret file
		if err != nil {
			*errs = append(*errs, fmt.Errorf("%s_FILE: %w", name, err))
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	return strings.TrimSpace(os.Getenv(name))
}

// secretPermOK: secret files must not be readable by other users. Files
// inside systemd's per-unit $CREDENTIALS_DIRECTORY (ramfs, accessible only to
// this service) are created 0440 by systemd, so group-read is accepted there;
// everywhere else 0600 or stricter is required.
func secretPermOK(path string, perm os.FileMode) bool {
	if cd := os.Getenv("CREDENTIALS_DIRECTORY"); cd != "" {
		if rel, err := filepath.Rel(cd, path); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel) {
			return perm&0o007 == 0
		}
	}
	return perm&0o077 == 0
}

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return strings.TrimSpace(v)
	}
	return def
}

func envInt(k string, def int, errs *[]error) int {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s: %w", k, err))
		return def
	}
	return n
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

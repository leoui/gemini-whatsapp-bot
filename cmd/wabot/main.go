// Command wabot is the hardened Go rewrite of gemini-whatsapp-bot (server mode).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/leoui/gemini-whatsapp-bot/internal/authz"
	"github.com/leoui/gemini-whatsapp-bot/internal/bot"
	"github.com/leoui/gemini-whatsapp-bot/internal/config"
	"github.com/leoui/gemini-whatsapp-bot/internal/files"
	"github.com/leoui/gemini-whatsapp-bot/internal/google"
	"github.com/leoui/gemini-whatsapp-bot/internal/groups"
	"github.com/leoui/gemini-whatsapp-bot/internal/human"
	"github.com/leoui/gemini-whatsapp-bot/internal/imagegen"
	"github.com/leoui/gemini-whatsapp-bot/internal/investor"
	"github.com/leoui/gemini-whatsapp-bot/internal/llm"
	"github.com/leoui/gemini-whatsapp-bot/internal/memory"
	"github.com/leoui/gemini-whatsapp-bot/internal/scheduler"
	"github.com/leoui/gemini-whatsapp-bot/internal/settings"
	"github.com/leoui/gemini-whatsapp-bot/internal/statusapi"
	"github.com/leoui/gemini-whatsapp-bot/internal/wa"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	if os.Geteuid() == 0 && os.Getenv("WABOT_ALLOW_ROOT") != "true" {
		return errors.New("refusing to run as root; use a dedicated service user")
	}
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	var lvl slog.Level
	_ = lvl.UnmarshalText([]byte(cfg.LogLevel))
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl}))
	log.Info("starting", "version", version, "owners", len(cfg.Owners), "allowed", len(cfg.Allowed))

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	if st, err := os.Stat(cfg.DataDir); err != nil || st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("data dir %s must be mode 0700", cfg.DataDir)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store, err := files.Open(filepath.Join(cfg.DataDir, "files"), cfg.MaxMediaBytes)
	if err != nil {
		return err
	}
	defer store.Close()
	sched, err := scheduler.Open(cfg.DataDir, cfg.MaxTasksPerUser)
	if err != nil {
		return err
	}

	grp, err := groups.Open(cfg.DataDir, cfg.GroupSeed)
	if err != nil {
		return err
	}
	mem, err := memory.Open(cfg.DataDir, cfg.MemoryKey, cfg.MemoryTurns, cfg.MemoryTTL)
	if err != nil {
		return err
	}
	defer func() { _ = mem.Close() }()
	if err := mem.LoadErr(); err != nil {
		log.Warn("memory", "err", err)
	}
	if cfg.MemoryKey == nil {
		log.Warn("MEMORY_KEY not set: conversation memory stored unencrypted (file mode 0600)")
	}
	hc := llm.NewHTTPClient(cfg.HTTPTimeout)
	gem := llm.NewGemini(hc, cfg.GeminiModel, cfg.GeminiKeys)
	b := &bot.Bot{
		Cfg: cfg, Policy: authz.NewPolicy(cfg), Limiter: authz.NewLimiter(cfg.RatePerMinute),
		Gemini: gem,
		Files:  store, Sched: sched, Log: log, Started: time.Now(), Groups: grp, Memory: mem,
		Images:   &imagegen.Generator{HTTP: hc, Pollinations: cfg.PollinationsKey, GeminiKeys: cfg.GeminiKeys, ImagenModel: cfg.ImagenModel},
		Investor: func(ctx context.Context, t string) (*investor.Quote, error) { return investor.FetchQuote(ctx, hc, t) },
	}
	if cfg.GroqKey != "" {
		b.Groq = &llm.Groq{HTTP: hc, Model: cfg.GroqModel, Key: cfg.GroqKey}
	}
	if cfg.ClaudeKey != "" {
		b.Claude = &llm.Claude{HTTP: hc, Model: cfg.ClaudeModel, Key: cfg.ClaudeKey}
	}

	h := cfg.Human
	b.Human = human.New(human.Config{Enabled: h.Enabled, MinRead: time.Duration(h.MinReadMS) * time.Millisecond,
		MaxRead: time.Duration(h.MaxReadMS) * time.Millisecond, TypingWPM: h.TypingWPM, Variance: float64(h.VariancePct) / 100,
		MaxPerMinute: h.MaxPerMinute, MaxPerHour: h.MaxPerHour, ActiveHours: h.ActiveHours,
		StartHour: h.StartHour, EndHour: h.EndHour, TZ: cfg.Timezone})

	setStore, err := settings.Open(cfg.DataDir, settings.FromConfig(cfg), func(s settings.Settings) {
		b.Policy.SetLists(s.Allowed, s.Blocked)
		b.Limiter.SetRate(s.RatePerMinute)
		gem.SetModel(s.GeminiModel)
		b.SetGroupSettings(bot.GroupSettings{Allow: s.AllowGroups, Trigger: s.GroupTrigger})
		hs := s.Human
		b.Human.SetConfig(human.Config{Enabled: hs.Enabled, MinRead: time.Duration(hs.MinReadMS) * time.Millisecond,
			MaxRead: time.Duration(hs.MaxReadMS) * time.Millisecond, TypingWPM: hs.TypingWPM, Variance: float64(hs.VariancePct) / 100,
			MaxPerMinute: hs.MaxPerMinute, MaxPerHour: hs.MaxPerHour, ActiveHours: hs.ActiveHours,
			StartHour: hs.StartHour, EndHour: hs.EndHour, TZ: cfg.Timezone})
	})
	if err != nil {
		return err
	}

	gc := &google.Client{HTTP: hc, ClientID: cfg.GoogleClientID, Secret: cfg.GoogleSecret, Refresh: cfg.GoogleRefresh,
		CalendarID: cfg.CalendarID, TZ: cfg.Timezone}
	if gc.Configured() {
		b.Google = gc
	}

	client, err := wa.New(ctx, cfg.DataDir, cfg.MaxMediaBytes, log)
	if err != nil {
		return err
	}
	b.Out = client

	pair := &statusapi.Pairing{}
	if cfg.StatusAddr != "" {
		srv := statusapi.New(cfg.StatusAddr, statusapi.Deps{
			Token: cfg.StatusToken, Origins: cfg.AdminOrigins, Stats: b.Stats, Sched: sched, Pairing: pair, Groups: grp, GroupName: client.GroupName, AllowedNets: cfg.AdminNets,
			Settings: setStore, Owners: len(cfg.Owners),
			Audit: func(a string, kv ...any) { log.Info("audit: "+a, kv...) },
			Info: func() map[string]any {
				st := setStore.Get()
				return map[string]any{"version": version, "gemini_model": cfg.GeminiModel, "gemini_keys": len(cfg.GeminiKeys), "gemini_keys_usable": func() int { u, _ := gem.KeyStatus(); return u }(),
					"groq": cfg.GroqKey != "", "claude": cfg.ClaudeKey != "", "owners": len(cfg.Owners), "allowed": len(st.Allowed),
					"groups": st.AllowGroups, "groups_enabled": len(grp.List()), "calendar": b.Google != nil,
					"drive_backup": b.Google != nil && cfg.BackupKey != nil, "memory_chats": mem.Chats(), "memory_encrypted": cfg.MemoryKey != nil, "human_behavior": st.Human.Enabled, "max_per_hour": st.Human.MaxPerHour, "image_gen": cfg.PollinationsKey != "" || len(cfg.GeminiKeys) > 0, "rate_per_minute": st.RatePerMinute, "timezone": cfg.Timezone.String()}
			},
		})
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("status api", "err", err)
			}
		}()
		defer statusapi.Shutdown(srv)
	}

	go sched.Run(ctx, 30*time.Second, func(t scheduler.Task) bool {
		if err := b.Human.WaitSlotMax(ctx, 20*time.Second); err != nil {
			return false // capped: retried next tick
		}
		if err := client.SendToPhone(ctx, t.Target, "⏰ "+t.Message); err != nil {
			log.Error("reminder send failed; will retry", "task", t.ID, "err", err)
			return false
		}
		return true
	})

	if b.Google != nil && cfg.BackupKey != nil {
		go backupLoop(ctx, log, gc, cfg, sched, grp)
	}

	return client.Run(ctx, b, pair)
}

// backupLoop uploads an encrypted snapshot of reminders and enabled groups to
// Google Drive. The WhatsApp session DB and API keys are never included.
func backupLoop(ctx context.Context, log *slog.Logger, gc *google.Client, cfg *config.Config, s *scheduler.Scheduler, g *groups.Store) {
	t := time.NewTicker(cfg.BackupEvery)
	defer t.Stop()
	for {
		snap, _ := json.Marshal(map[string]any{"version": version, "at": time.Now().UTC(), "tasks": s.List(), "groups": g.List()})
		name := "wabot-backup-" + time.Now().UTC().Format("20060102-150405") + ".bin"
		uctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if id, err := gc.UploadBackup(uctx, name, snap, cfg.BackupKey, cfg.DriveFolderID); err != nil {
			log.Error("drive backup failed", "err", err)
		} else {
			log.Info("drive backup uploaded", "file_id", id)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Package human mimics human messaging patterns (port of
// services/humanBehavior.js) to lower the risk of the WhatsApp number being
// flagged as automated and banned by Meta:
//
//   - mark the message as read, then wait a "reading" delay based on length
//   - a short random "thinking" pause
//   - show "typing…" for a time based on reply length and typing speed (WPM)
//   - random variance on every delay (no fixed, machine-like timing)
//   - global outbound caps per minute and per hour (waits, does not burst)
//   - optional active hours (the bot stays silent at night)
package human

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Enabled          bool
	MinRead, MaxRead time.Duration
	TypingWPM        int
	Variance         float64 // 0.3 = ±30%
	MaxPerMinute     int
	MaxPerHour       int
	ActiveHours      bool
	StartHour        int // inclusive
	EndHour          int // exclusive; may wrap past midnight
	TZ               *time.Location
}

// Defaults are the original app's defaults.
func Defaults() Config {
	return Config{Enabled: true, MinRead: time.Second, MaxRead: 5 * time.Second, TypingWPM: 40, Variance: 0.3,
		MaxPerMinute: 5, MaxPerHour: 60, StartHour: 8, EndHour: 23, TZ: time.UTC}
}

type Behavior struct {
	cmu   sync.RWMutex
	cfg   Config
	mu    sync.Mutex
	sent  []time.Time
	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

func New(c Config) *Behavior {
	if c.TZ == nil {
		c.TZ = time.UTC
	}
	if c.TypingWPM <= 0 {
		c.TypingWPM = 40
	}
	return &Behavior{cfg: c, now: time.Now, sleep: sleepCtx}
}

func (b *Behavior) Enabled() bool { return b != nil && b.c().Enabled }

func (b *Behavior) c() Config { b.cmu.RLock(); defer b.cmu.RUnlock(); return b.cfg }

// SetConfig replaces the pacing parameters at runtime (web admin).
func (b *Behavior) SetConfig(c Config) {
	if c.TZ == nil {
		c.TZ = b.c().TZ
	}
	if c.TypingWPM <= 0 {
		c.TypingWPM = 40
	}
	b.cmu.Lock()
	b.cfg = c
	b.cmu.Unlock()
}

func words(s string) int { return max(1, len(strings.Fields(s))) }

func (b *Behavior) vary(d time.Duration) time.Duration {
	f := 1 + (rand.Float64()*2-1)*b.c().Variance // #nosec G404 -- timing jitter, not security
	return time.Duration(float64(d) * f)
}

// ReadDelay: ~250 words per minute, clamped to [MinRead, MaxRead], ±variance.
func (b *Behavior) ReadDelay(in string) time.Duration {
	if !b.Enabled() {
		return 0
	}
	d := time.Duration(float64(words(in)) / 250 * float64(time.Minute))
	d = min(max(d, b.c().MinRead), b.c().MaxRead)
	return b.vary(d)
}

// ThinkingPause: 0.5–2 s.
func (b *Behavior) ThinkingPause() time.Duration {
	if !b.Enabled() {
		return 0
	}
	return 500*time.Millisecond + time.Duration(rand.Int64N(int64(1500*time.Millisecond))) // #nosec G404
}

// TypingDelay: words / WPM, capped at 15 s, at least 0.5 s, ±variance.
func (b *Behavior) TypingDelay(out string) time.Duration {
	if !b.Enabled() {
		return 0
	}
	d := time.Duration(float64(words(out)) / float64(b.c().TypingWPM) * float64(time.Minute))
	d = b.vary(min(d, 15*time.Second))
	return max(d, 500*time.Millisecond)
}

// Active reports whether the bot should reply now (active hours).
func (b *Behavior) Active() bool {
	if !b.Enabled() || !b.c().ActiveHours {
		return true
	}
	h := b.now().In(b.c().TZ).Hour()
	if b.c().StartHour <= b.c().EndHour {
		return h >= b.c().StartHour && h < b.c().EndHour
	}
	return h >= b.c().StartHour || h < b.c().EndHour
}

// WaitSlot blocks until sending one more message stays within the
// per-minute and per-hour caps, then records it. Returns ctx error if the
// wait is cancelled.
func (b *Behavior) WaitSlot(ctx context.Context) error {
	if !b.Enabled() {
		return nil
	}
	for {
		wait := b.reserve()
		if wait <= 0 {
			return nil
		}
		if err := b.sleep(ctx, wait+b.vary(time.Second)); err != nil {
			return err
		}
	}
}

// ErrCapped: the next free slot is further away than the caller will wait.
var ErrCapped = errors.New("outbound rate cap reached")

// WaitSlotMax is WaitSlot but gives up (ErrCapped) instead of waiting longer
// than max, so a busy hour never pins workers for up to an hour.
func (b *Behavior) WaitSlotMax(ctx context.Context, max time.Duration) error {
	if !b.Enabled() {
		return nil
	}
	deadline := b.now().Add(max)
	for {
		wait := b.reserve()
		if wait <= 0 {
			return nil
		}
		if b.now().Add(wait).After(deadline) {
			return ErrCapped
		}
		if err := b.sleep(ctx, wait+b.vary(time.Second)); err != nil {
			return err
		}
	}
}

func (b *Behavior) reserve() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	keep := b.sent[:0]
	for _, t := range b.sent {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	b.sent = keep
	var lastMin []time.Time
	for _, t := range b.sent {
		if now.Sub(t) < time.Minute {
			lastMin = append(lastMin, t)
		}
	}
	if b.c().MaxPerMinute > 0 && len(lastMin) >= b.c().MaxPerMinute {
		return time.Minute - now.Sub(lastMin[0])
	}
	if b.c().MaxPerHour > 0 && len(b.sent) >= b.c().MaxPerHour {
		return time.Hour - now.Sub(b.sent[0])
	}
	b.sent = append(b.sent, now)
	return 0
}

// Sleep waits d (cancellable). Exposed for the pipeline.
func (b *Behavior) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	return b.sleep(ctx, d)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

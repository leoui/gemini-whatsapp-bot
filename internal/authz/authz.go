// Package authz implements exact-match identity checks and per-sender rate
// limiting.
//
// The original code compared numbers with strings.includes(), so an attacker
// whose number merely CONTAINED a whitelisted number (e.g. 99628111222333
// vs 628111222333) passed the health-check whitelist. Here numbers are
// normalized to digits and compared for equality only.
package authz

import (
	"sync"
	"time"

	"github.com/leoui/gemini-whatsapp-bot/internal/config"
)

type Role int

const (
	RoleNone        Role = iota
	RoleGroupMember      // non-allowlisted member of an owner-enabled group
	RoleUser
	RoleOwner
)

type Policy struct {
	mu                       sync.RWMutex
	owners, allowed, blocked map[string]bool
}

// SetLists replaces the allowed and blocked numbers at runtime (web admin).
// Owners are env-only and always stay allowed.
func (p *Policy) SetLists(allowed, blocked []string) {
	a, b := map[string]bool{}, map[string]bool{}
	for o := range p.owners {
		a[o] = true
	}
	for _, n := range allowed {
		a[config.NormalizePhone(n)] = true
	}
	for _, n := range blocked {
		b[config.NormalizePhone(n)] = true
	}
	p.mu.Lock()
	p.allowed, p.blocked = a, b
	p.mu.Unlock()
}

func NewPolicy(c *config.Config) *Policy {
	return &Policy{owners: c.Owners, allowed: c.Allowed, blocked: c.Blocked}
}

// RoleOf returns the role of a sender phone number (digits only).
func (p *Policy) RoleOf(phone string) Role {
	phone = config.NormalizePhone(phone)
	p.mu.RLock()
	defer p.mu.RUnlock()
	switch {
	case phone == "" || p.blocked[phone]:
		return RoleNone
	case p.owners[phone]:
		return RoleOwner
	case p.allowed[phone]:
		return RoleUser
	}
	return RoleNone
}

func (p *Policy) IsBlocked(phone string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.blocked[config.NormalizePhone(phone)]
}

// IsAllowedTarget reports whether the bot may send outbound messages to phone.
// Outbound messaging is restricted to known contacts to prevent the bot from
// being used as a spam / impersonation relay.
func (p *Policy) IsAllowedTarget(phone string) bool {
	phone = config.NormalizePhone(phone)
	p.mu.RLock()
	defer p.mu.RUnlock()
	return phone != "" && !p.blocked[phone] && p.allowed[phone]
}

// Limiter is a fixed-window-free token bucket per key.
type Limiter struct {
	mu    sync.Mutex
	rate  float64 // tokens per second
	burst float64
	b     map[string]*bucket
	now   func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

func NewLimiter(perMinute int) *Limiter {
	l := &Limiter{rate: float64(perMinute) / 60, burst: float64(perMinute), b: map[string]*bucket{}, now: time.Now}
	return l
}

// SetRate changes the per-key rate at runtime.
func (l *Limiter) SetRate(perMinute int) {
	l.mu.Lock()
	l.rate, l.burst = float64(perMinute)/60, float64(perMinute)
	l.mu.Unlock()
}

func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	bk, ok := l.b[key]
	if !ok {
		bk = &bucket{tokens: l.burst, last: now}
		l.b[key] = bk
	}
	bk.tokens = min(l.burst, bk.tokens+now.Sub(bk.last).Seconds()*l.rate)
	bk.last = now
	if len(l.b) > 10000 { // bound memory
		for k, v := range l.b {
			if now.Sub(v.last) > 10*time.Minute {
				delete(l.b, k)
			}
		}
	}
	if bk.tokens < 1 {
		return false
	}
	bk.tokens--
	return true
}

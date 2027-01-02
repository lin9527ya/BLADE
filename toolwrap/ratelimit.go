package toolwrap

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

const (
	defaultDomainRPS        = 10.0
	defaultDomainBurst      = 20.0
	defaultLoopbackRPS      = 50.0
	defaultLoopbackBurst    = 100.0
	defaultDegradedCooldown = 2 * time.Second
)

// RootDomainKey collapses subdomains of the same registrable root domain (eTLD+1)
// into one bucket key so concurrent read-only Workers targeting a.foo.com and
// b.foo.com share a single rate limiter and cannot trip a shared WAF/IP ban.
func RootDomainKey(raw string) string {
	ch := CanonicalHost(raw)
	if ch == "" {
		return ""
	}
	host := ch
	if h, _, err := net.SplitHostPort(ch); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" || net.ParseIP(host) != nil {
		return host
	}
	if root, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil && root != "" {
		return root
	}
	return host
}

func isLoopbackKey(key string) bool {
	if key == "localhost" {
		return true
	}
	if ip := net.ParseIP(key); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

type tokenBucket struct {
	mu       sync.Mutex
	rps      float64
	burst    float64
	tokens   float64
	last     time.Time
	cooldown time.Time
}

func newTokenBucket(rps, burst float64) *tokenBucket {
	if rps <= 0 {
		rps = defaultDomainRPS
	}
	if burst < 1 {
		burst = 1
	}
	return &tokenBucket{rps: rps, burst: burst, tokens: burst, last: time.Now()}
}

func (b *tokenBucket) penalize(d time.Duration) {
	if d <= 0 {
		return
	}
	b.mu.Lock()
	until := time.Now().Add(d)
	if until.After(b.cooldown) {
		b.cooldown = until
	}
	if b.tokens > 1 {
		b.tokens = 1
	}
	b.mu.Unlock()
}

func (b *tokenBucket) wait(ctx context.Context) error {
	for {
		b.mu.Lock()
		now := time.Now()
		if now.Before(b.cooldown) {
			wait := b.cooldown.Sub(now)
			b.mu.Unlock()
			if err := sleepCtx(ctx, wait); err != nil {
				return err
			}
			continue
		}
		elapsed := now.Sub(b.last).Seconds()
		if elapsed > 0 {
			b.tokens += elapsed * b.rps
			if b.tokens > b.burst {
				b.tokens = b.burst
			}
			b.last = now
		}
		if b.tokens >= 1.0 {
			b.tokens -= 1.0
			b.mu.Unlock()
			return nil
		}
		need := (1.0 - b.tokens) / b.rps
		wait := time.Duration(need * float64(time.Second))
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		b.mu.Unlock()
		if err := sleepCtx(ctx, wait); err != nil {
			return err
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DomainRateLimiter provides in-process per-(taskID, root_domain) token buckets
// with zero DB overhead, guarding target domains against concurrent read storms.
type DomainRateLimiter struct {
	mu      sync.Mutex
	rps     float64
	burst   float64
	buckets map[string]*tokenBucket
}

// NewDomainRateLimiter constructs a limiter using BLADE_DOMAIN_RPS / BLADE_DOMAIN_BURST
// overrides when present, falling back to safe defaults (10 rps / burst 20).
func NewDomainRateLimiter(rps, burst float64) *DomainRateLimiter {
	if rps <= 0 {
		rps = envFloat("BLADE_DOMAIN_RPS", defaultDomainRPS)
	}
	if burst <= 0 {
		burst = envFloat("BLADE_DOMAIN_BURST", defaultDomainBurst)
	}
	return &DomainRateLimiter{
		rps:     rps,
		burst:   burst,
		buckets: map[string]*tokenBucket{},
	}
}

func envFloat(name string, def float64) float64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	if v, err := strconv.ParseFloat(raw, 64); err == nil && v > 0 {
		return v
	}
	return def
}

func (l *DomainRateLimiter) bucketFor(taskID int64, rawHost string) *tokenBucket {
	root := RootDomainKey(rawHost)
	if root == "" {
		return nil
	}
	key := fmt.Sprintf("%d|%s", taskID, root)
	l.mu.Lock()
	b := l.buckets[key]
	if b == nil {
		rps, burst := l.rps, l.burst
		if isLoopbackKey(root) && rps < defaultLoopbackRPS {
			rps, burst = defaultLoopbackRPS, defaultLoopbackBurst
		}
		b = newTokenBucket(rps, burst)
		l.buckets[key] = b
	}
	l.mu.Unlock()
	return b
}

// Wait blocks until one token is available for (taskID, root_domain) or ctx cancels.
func (l *DomainRateLimiter) Wait(ctx context.Context, taskID int64, rawHost string) error {
	if l == nil {
		return nil
	}
	b := l.bucketFor(taskID, rawHost)
	if b == nil {
		return nil
	}
	return b.wait(ctx)
}

// Penalize puts the root domain's bucket into a brief shared cooldown when a
// 429/503/WAF degradation signal is observed, shielding sibling workers.
func (l *DomainRateLimiter) Penalize(taskID int64, rawHost string, d time.Duration) {
	if l == nil {
		return
	}
	if d <= 0 {
		d = defaultDegradedCooldown
	}
	if b := l.bucketFor(taskID, rawHost); b != nil {
		b.penalize(d)
	}
}

// ClearTask drops rate-limit buckets belonging to a deleted/stopped task.
func (l *DomainRateLimiter) ClearTask(taskID int64) {
	if l == nil || taskID <= 0 {
		return
	}
	prefix := fmt.Sprintf("%d|", taskID)
	l.mu.Lock()
	for k := range l.buckets {
		if strings.HasPrefix(k, prefix) {
			delete(l.buckets, k)
		}
	}
	l.mu.Unlock()
}

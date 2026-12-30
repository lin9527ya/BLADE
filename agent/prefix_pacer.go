package agent

import (
	"context"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// PrefixPacer 默认参数：放宽至 5 并发以匹配多 Worker 发散探索，首路预热窗口保留
	// 1500ms 保护 DeepSeek 首波 KV 缓存落盘，遇真实漂移时由 AIMD 自动退避。
	defaultPrefixPacerMaxInFlight = 5
	defaultPrefixPacerStagger     = 200 * time.Millisecond
	defaultPrefixPacerWarmDelay   = 1500 * time.Millisecond
	defaultPrefixPacerWarmTTL     = 5 * time.Minute
	defaultPrefixPacerMaxStagger  = 600 * time.Millisecond
	defaultPrefixPacerStaggerStep = 150 * time.Millisecond
	defaultPrefixPacerRecoverWait = 60 * time.Second
	prefixPacerMaxBuckets         = 128
	prefixPacerEvictIdleAfter     = 30 * time.Minute
)

// PrefixPacerConfig configures per-prefix request pacing and AIMD drift backoff.
type PrefixPacerConfig struct {
	Disabled       bool
	MaxInFlight    int
	Stagger        time.Duration
	WarmFlushDelay time.Duration
	WarmTTL        time.Duration
	MaxStagger     time.Duration
	StaggerStep    time.Duration
	RecoverAfter   time.Duration
	Now            func() time.Time
}

func defaultPrefixPacerConfigFromEnv() PrefixPacerConfig {
	cfg := PrefixPacerConfig{
		Disabled:       envBool("BLADE_PREFIX_PACER_DISABLED"),
		MaxInFlight:    envPositiveInt("BLADE_PREFIX_PACER_MAX_INFLIGHT", defaultPrefixPacerMaxInFlight),
		Stagger:        time.Duration(envNonNegInt("BLADE_PREFIX_PACER_STAGGER_MS", int(defaultPrefixPacerStagger/time.Millisecond))) * time.Millisecond,
		WarmFlushDelay: time.Duration(envNonNegInt("BLADE_PREFIX_PACER_WARM_DELAY_MS", int(defaultPrefixPacerWarmDelay/time.Millisecond))) * time.Millisecond,
		WarmTTL:        time.Duration(envPositiveInt("BLADE_PREFIX_PACER_WARM_TTL_S", int(defaultPrefixPacerWarmTTL/time.Second))) * time.Second,
		MaxStagger:     defaultPrefixPacerMaxStagger,
		StaggerStep:    defaultPrefixPacerStaggerStep,
		RecoverAfter:   defaultPrefixPacerRecoverWait,
		Now:            time.Now,
	}
	if cfg.MaxStagger < cfg.Stagger {
		cfg.MaxStagger = cfg.Stagger
	}
	return cfg
}

func envBool(key string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func envPositiveInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func envNonNegInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}

type prefixBucket struct {
	key             string
	warmed          bool
	warming         bool
	inFlight        int
	maxInFlight     int
	baseMaxInFlight int
	stagger         time.Duration
	baseStagger     time.Duration
	lastDispatch    time.Time
	lastActiveAt    time.Time
	lastDriftAt     time.Time
	lastRecoverAt   time.Time
	driftCount      uint64
	notify          chan struct{}
}

func (b *prefixBucket) broadcastLocked() {
	if b.notify != nil {
		close(b.notify)
	}
	b.notify = make(chan struct{})
}

func (b *prefixBucket) throttled() bool {
	return b.maxInFlight < b.baseMaxInFlight || b.stagger > b.baseStagger
}

// PrefixLease tracks a single paced in-flight request against a prefix bucket.
type PrefixLease struct {
	pacer      *PrefixPacer
	bucketKey  string
	isLeader   bool
	prefillEnd sync.Once
	releaseEnd sync.Once
}

// IsLeader reports whether this lease acquired the cold-start Leader-First slot.
func (l *PrefixLease) IsLeader() bool {
	return l != nil && l.isLeader
}

// MarkPrefillDone notifies the pacer that the HTTP response headers have arrived
// (prefill completed). For a cold Leader-First request, if ok is true the pacer
// marks the bucket warmed after WarmFlushDelay so upstream KV blocks finish
// asynchronous flush before followers burst; if ok is false, waiters wake
// immediately so another request can take over warming without stalling.
func (l *PrefixLease) MarkPrefillDone(ok bool) {
	if l == nil || l.pacer == nil || !l.isLeader {
		return
	}
	l.prefillEnd.Do(func() {
		l.pacer.finishLeaderWarm(l.bucketKey, ok)
	})
}

// Release frees the in-flight concurrency slot for this request. Safe to call
// multiple times.
func (l *PrefixLease) Release() {
	if l == nil || l.pacer == nil {
		return
	}
	l.releaseEnd.Do(func() {
		if l.isLeader {
			l.MarkPrefillDone(false)
		}
		l.pacer.releaseSlot(l.bucketKey)
	})
}

// PrefixPacerBucketSnapshot is a read-only view of one active prefix bucket.
type PrefixPacerBucketSnapshot struct {
	BucketKey       string     `json:"bucket_key"`
	Warmed          bool       `json:"warmed"`
	Warming         bool       `json:"warming"`
	InFlight        int        `json:"in_flight"`
	MaxInFlight     int        `json:"max_in_flight"`
	BaseMaxInFlight int        `json:"base_max_in_flight"`
	StaggerMS       int64      `json:"stagger_ms"`
	BaseStaggerMS   int64      `json:"base_stagger_ms"`
	Throttled       bool       `json:"throttled"`
	DriftCount      uint64     `json:"drift_count"`
	LastDriftAt     *time.Time `json:"last_drift_at,omitempty"`
	LastActiveAt    time.Time  `json:"last_active_at"`
}

// PrefixPacerSnapshot exposes live pacing state and counters for diagnostics and Prometheus.
type PrefixPacerSnapshot struct {
	Enabled             bool                        `json:"enabled"`
	DefaultMaxInFlight  int                         `json:"default_max_in_flight"`
	DefaultStaggerMS    int64                       `json:"default_stagger_ms"`
	WarmFlushDelayMS    int64                       `json:"warm_flush_delay_ms"`
	ActiveBuckets       int                         `json:"active_buckets"`
	ThrottledBuckets    int                         `json:"throttled_buckets"`
	WaitsTotal          uint64                      `json:"waits_total"`
	DriftThrottlesTotal uint64                      `json:"drift_throttles_total"`
	Buckets             []PrefixPacerBucketSnapshot `json:"buckets"`
}

// PrefixPacer serializes cold prefix warming (Leader-First + flush window) and
// bounds steady-state per-prefix concurrency + dispatch stagger with AIMD drift
// backoff so multi-worker bursts do not scatter across upstream KV replicas.
type PrefixPacer struct {
	cfg PrefixPacerConfig

	mu      sync.Mutex
	buckets map[string]*prefixBucket

	waitsTotal          atomic.Uint64
	driftThrottlesTotal atomic.Uint64
}

// NewPrefixPacer creates a PrefixPacer with validated defaults.
func NewPrefixPacer(cfg PrefixPacerConfig) *PrefixPacer {
	if cfg.MaxInFlight <= 0 {
		cfg.MaxInFlight = defaultPrefixPacerMaxInFlight
	}
	if cfg.Stagger < 0 {
		cfg.Stagger = 0
	}
	if cfg.WarmFlushDelay < 0 {
		cfg.WarmFlushDelay = 0
	}
	if cfg.WarmTTL <= 0 {
		cfg.WarmTTL = defaultPrefixPacerWarmTTL
	}
	if cfg.MaxStagger <= 0 {
		cfg.MaxStagger = defaultPrefixPacerMaxStagger
	}
	if cfg.MaxStagger < cfg.Stagger {
		cfg.MaxStagger = cfg.Stagger
	}
	if cfg.StaggerStep <= 0 {
		cfg.StaggerStep = defaultPrefixPacerStaggerStep
	}
	if cfg.RecoverAfter <= 0 {
		cfg.RecoverAfter = defaultPrefixPacerRecoverWait
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &PrefixPacer{
		cfg:     cfg,
		buckets: make(map[string]*prefixBucket),
	}
}

var (
	defaultPrefixPacerOnce sync.Once
	defaultPrefixPacerInst *PrefixPacer
)

// DefaultPrefixPacer returns the process-wide PrefixPacer singleton.
func DefaultPrefixPacer() *PrefixPacer {
	defaultPrefixPacerOnce.Do(func() {
		defaultPrefixPacerInst = NewPrefixPacer(defaultPrefixPacerConfigFromEnv())
	})
	return defaultPrefixPacerInst
}

func (p *PrefixPacer) now() time.Time {
	return p.cfg.Now()
}

func (p *PrefixPacer) bucketLocked(key string, now time.Time) *prefixBucket {
	if b, ok := p.buckets[key]; ok {
		return b
	}
	if len(p.buckets) >= prefixPacerMaxBuckets {
		p.evictIdleLocked(now)
	}
	b := &prefixBucket{
		key:             key,
		maxInFlight:     p.cfg.MaxInFlight,
		baseMaxInFlight: p.cfg.MaxInFlight,
		stagger:         p.cfg.Stagger,
		baseStagger:     p.cfg.Stagger,
		lastActiveAt:    now,
		notify:          make(chan struct{}),
	}
	p.buckets[key] = b
	return b
}

func (p *PrefixPacer) evictIdleLocked(now time.Time) {
	var oldestKey string
	var oldestAt time.Time
	for k, b := range p.buckets {
		if b.inFlight > 0 || b.warming {
			continue
		}
		if now.Sub(b.lastActiveAt) >= prefixPacerEvictIdleAfter {
			delete(p.buckets, k)
			continue
		}
		if oldestKey == "" || b.lastActiveAt.Before(oldestAt) {
			oldestKey = k
			oldestAt = b.lastActiveAt
		}
	}
	if len(p.buckets) >= prefixPacerMaxBuckets && oldestKey != "" {
		delete(p.buckets, oldestKey)
	}
}

// Acquire blocks until the caller may dispatch a request for bucketKey, or
// until ctx is cancelled. Empty bucketKey or disabled pacer returns a nil
// no-op lease immediately.
func (p *PrefixPacer) Acquire(ctx context.Context, bucketKey string) (*PrefixLease, error) {
	if p == nil || p.cfg.Disabled || strings.TrimSpace(bucketKey) == "" {
		return nil, nil
	}
	waited := false
	recordWait := func() {
		if !waited {
			waited = true
			p.waitsTotal.Add(1)
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		now := p.now()
		p.mu.Lock()
		b := p.bucketLocked(bucketKey, now)

		// Re-arm cold Leader-First warming after WarmTTL of complete idle so
		// expired upstream KV caches get re-warmed cleanly without burst stampede.
		if b.warmed && !b.warming && b.inFlight == 0 && !b.lastActiveAt.IsZero() && now.Sub(b.lastActiveAt) >= p.cfg.WarmTTL {
			b.warmed = false
		}

		// Phase 1: Cold-start Leader-First gate.
		if !b.warmed {
			if !b.warming {
				b.warming = true
				b.inFlight++
				b.lastDispatch = now
				b.lastActiveAt = now
				p.mu.Unlock()
				return &PrefixLease{pacer: p, bucketKey: bucketKey, isLeader: true}, nil
			}
			ch := b.notify
			p.mu.Unlock()
			recordWait()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		// Phase 2: Steady-state per-prefix concurrency bound.
		if b.inFlight >= b.maxInFlight {
			ch := b.notify
			p.mu.Unlock()
			recordWait()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		// Phase 3: Dispatch stagger between sibling requests on the same prefix.
		if b.stagger > 0 && !b.lastDispatch.IsZero() {
			if waitFor := b.stagger - now.Sub(b.lastDispatch); waitFor > 0 {
				p.mu.Unlock()
				recordWait()
				timer := time.NewTimer(waitFor)
				select {
				case <-timer.C:
					continue
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
			}
		}

		b.inFlight++
		b.lastDispatch = now
		b.lastActiveAt = now
		p.mu.Unlock()
		return &PrefixLease{pacer: p, bucketKey: bucketKey, isLeader: false}, nil
	}
}

func (p *PrefixPacer) finishLeaderWarm(bucketKey string, ok bool) {
	if !ok || p.cfg.WarmFlushDelay <= 0 {
		p.mu.Lock()
		if b, exists := p.buckets[bucketKey]; exists && b.warming {
			b.warming = false
			b.warmed = ok
			b.lastActiveAt = p.now()
			b.broadcastLocked()
		}
		p.mu.Unlock()
		return
	}
	time.AfterFunc(p.cfg.WarmFlushDelay, func() {
		p.mu.Lock()
		if b, exists := p.buckets[bucketKey]; exists && b.warming {
			b.warming = false
			b.warmed = true
			b.lastActiveAt = p.now()
			b.broadcastLocked()
		}
		p.mu.Unlock()
	})
}

func (p *PrefixPacer) releaseSlot(bucketKey string) {
	p.mu.Lock()
	if b, exists := p.buckets[bucketKey]; exists {
		if b.inFlight > 0 {
			b.inFlight--
		}
		b.lastActiveAt = p.now()
		b.broadcastLocked()
	}
	p.mu.Unlock()
}

// OnReplicaDrift applies AIMD multiplicative decrease on concurrency and
// additive increase on stagger for the affected prefix bucket.
func (p *PrefixPacer) OnReplicaDrift(bucketKey string) {
	if p == nil || p.cfg.Disabled || strings.TrimSpace(bucketKey) == "" {
		return
	}
	now := p.now()
	p.mu.Lock()
	b := p.bucketLocked(bucketKey, now)
	if b.maxInFlight > 1 {
		next := b.maxInFlight / 2
		if next < 1 {
			next = 1
		}
		b.maxInFlight = next
	}
	if b.stagger < p.cfg.MaxStagger {
		next := b.stagger + p.cfg.StaggerStep
		if next > p.cfg.MaxStagger {
			next = p.cfg.MaxStagger
		}
		b.stagger = next
	}
	b.lastDriftAt = now
	b.lastActiveAt = now
	b.driftCount++
	p.mu.Unlock()
	p.driftThrottlesTotal.Add(1)
}

// OnHealthyHit gradually recovers a previously drift-throttled bucket after
// RecoverAfter has elapsed without further replica drift.
func (p *PrefixPacer) OnHealthyHit(bucketKey string) {
	if p == nil || p.cfg.Disabled || strings.TrimSpace(bucketKey) == "" {
		return
	}
	now := p.now()
	p.mu.Lock()
	b, ok := p.buckets[bucketKey]
	if !ok || !b.throttled() {
		p.mu.Unlock()
		return
	}
	ref := b.lastDriftAt
	if b.lastRecoverAt.After(ref) {
		ref = b.lastRecoverAt
	}
	if !ref.IsZero() && now.Sub(ref) < p.cfg.RecoverAfter {
		p.mu.Unlock()
		return
	}
	changed := false
	if b.maxInFlight < b.baseMaxInFlight {
		b.maxInFlight++
		changed = true
	}
	if b.stagger > b.baseStagger {
		next := b.stagger - p.cfg.StaggerStep
		if next < b.baseStagger {
			next = b.baseStagger
		}
		b.stagger = next
		changed = true
	}
	if changed {
		b.lastRecoverAt = now
		b.broadcastLocked()
	}
	p.mu.Unlock()
}

// Snapshot returns a point-in-time diagnostic view of all tracked buckets.
func (p *PrefixPacer) Snapshot() PrefixPacerSnapshot {
	if p == nil {
		return PrefixPacerSnapshot{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := PrefixPacerSnapshot{
		Enabled:             !p.cfg.Disabled,
		DefaultMaxInFlight:  p.cfg.MaxInFlight,
		DefaultStaggerMS:    p.cfg.Stagger.Milliseconds(),
		WarmFlushDelayMS:    p.cfg.WarmFlushDelay.Milliseconds(),
		ActiveBuckets:       len(p.buckets),
		WaitsTotal:          p.waitsTotal.Load(),
		DriftThrottlesTotal: p.driftThrottlesTotal.Load(),
		Buckets:             make([]PrefixPacerBucketSnapshot, 0, len(p.buckets)),
	}
	for _, b := range p.buckets {
		throttled := b.throttled()
		if throttled {
			out.ThrottledBuckets++
		}
		var driftAt *time.Time
		if !b.lastDriftAt.IsZero() {
			t := b.lastDriftAt.UTC()
			driftAt = &t
		}
		out.Buckets = append(out.Buckets, PrefixPacerBucketSnapshot{
			BucketKey:       b.key,
			Warmed:          b.warmed,
			Warming:         b.warming,
			InFlight:        b.inFlight,
			MaxInFlight:     b.maxInFlight,
			BaseMaxInFlight: b.baseMaxInFlight,
			StaggerMS:       b.stagger.Milliseconds(),
			BaseStaggerMS:   b.baseStagger.Milliseconds(),
			Throttled:       throttled,
			DriftCount:      b.driftCount,
			LastDriftAt:     driftAt,
			LastActiveAt:    b.lastActiveAt.UTC(),
		})
	}
	sort.Slice(out.Buckets, func(i, j int) bool {
		return out.Buckets[i].LastActiveAt.After(out.Buckets[j].LastActiveAt)
	})
	if len(out.Buckets) > 24 {
		out.Buckets = out.Buckets[:24]
	}
	return out
}

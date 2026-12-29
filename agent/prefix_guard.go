package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lin9527ya/Norma/transcript"
)

const (
	prefixGuardMaxSessions    = 256
	prefixGuardMaxEvents      = 20
	prefixGuardMinPromptDrift = 4096
	prefixGuardMinHitBaseline = 1024
	prefixGuardDriftDropRatio = 0.75
	prefixGuardMinHealthyRate = 0.50
)

// CacheUsageTokens normalizes provider-specific prompt/cache/output usage counts.
type CacheUsageTokens struct {
	PromptTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	OutputTokens     int64
}

// ExtractCacheUsageTokens extracts normalized prompt/cache/output token counts
// from a parsed usage field map produced by traceUsageFields.
//
// Accounting conventions:
//   - DeepSeek / OpenAI: prompt_tokens INCLUDES cached tokens (prompt_cache_hit_tokens
//     or prompt_tokens_details.cached_tokens).
//   - Anthropic: input_tokens EXCLUDES cache_read_input_tokens and
//     cache_creation_input_tokens, so total prompt = input + cache_read + cache_write.
//   - OpenCode gateway extension: opencode.tokens.* mirrors normalized values.
func ExtractCacheUsageTokens(fields map[string]any) (CacheUsageTokens, bool) {
	if len(fields) == 0 {
		return CacheUsageTokens{}, false
	}
	num := func(key string) (int64, bool) {
		v, ok := fields[key]
		if !ok || v == nil {
			return 0, false
		}
		switch x := v.(type) {
		case int64:
			return x, true
		case int:
			return int64(x), true
		case float64:
			return int64(x), true
		case json.Number:
			if i, err := x.Int64(); err == nil {
				return i, true
			}
			if f, err := x.Float64(); err == nil {
				return int64(f), true
			}
		case string:
			if i, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
				return i, true
			}
		}
		return 0, false
	}

	var out CacheUsageTokens
	var sawAny bool

	// Cache read tokens (priority: DeepSeek -> OpenAI details -> Anthropic -> OpenCode).
	for _, key := range []string{
		"prompt_cache_hit_tokens",
		"prompt_tokens_details.cached_tokens",
		"input_tokens_details.cached_tokens",
		"cache_read_input_tokens",
		"opencode.tokens.cache_read",
	} {
		if n, ok := num(key); ok {
			out.CacheReadTokens = n
			sawAny = true
			break
		}
	}

	// Cache write tokens.
	if n, ok := num("cache_creation_input_tokens"); ok {
		out.CacheWriteTokens = n
		sawAny = true
	} else {
		w5, ok5 := num("opencode.tokens.cache_write_5m")
		w1, ok1 := num("opencode.tokens.cache_write_1h")
		if ok5 || ok1 {
			out.CacheWriteTokens = w5 + w1
			sawAny = true
		}
	}

	// Prompt total tokens.
	if n, ok := num("prompt_tokens"); ok && n > 0 {
		out.PromptTokens = n
		sawAny = true
	} else if hit, okH := num("prompt_cache_hit_tokens"); okH {
		miss, _ := num("prompt_cache_miss_tokens")
		if hit+miss > 0 {
			out.PromptTokens = hit + miss
			sawAny = true
		}
	}
	if out.PromptTokens == 0 {
		if in, ok := num("input_tokens"); ok {
			// Anthropic API reports uncached input_tokens separately from cache_read/cache_creation.
			_, hasAnthropicCache := fields["cache_read_input_tokens"]
			_, hasAnthropicWrite := fields["cache_creation_input_tokens"]
			if hasAnthropicCache || hasAnthropicWrite {
				out.PromptTokens = in + out.CacheReadTokens + out.CacheWriteTokens
			} else {
				out.PromptTokens = in
			}
			sawAny = true
		} else if in, ok := num("opencode.tokens.input"); ok {
			out.PromptTokens = in + out.CacheReadTokens + out.CacheWriteTokens
			sawAny = true
		}
	}
	if out.CacheReadTokens > out.PromptTokens && out.CacheReadTokens > 0 {
		out.PromptTokens = out.CacheReadTokens
	}

	// Output tokens.
	for _, key := range []string{"completion_tokens", "output_tokens", "opencode.tokens.output"} {
		if n, ok := num(key); ok {
			out.OutputTokens = n
			sawAny = true
			break
		}
	}

	return out, sawAny && (out.PromptTokens > 0 || out.CacheReadTokens > 0 || out.OutputTokens > 0)
}

type prefixGuardSession struct {
	sig              cacheSignature
	lastPromptTokens int64
	lastHitTokens    int64
	lastSeen         time.Time
}

// PrefixGuardCall captures request-time prefix metadata for pairing with
// response-time usage metrics.
type PrefixGuardCall struct {
	SessionKey        string
	SessionID         string
	Role              string
	Model             string
	BucketKey         string
	SkipPacer         bool
	LocalPrefixIntact bool
	PrevPromptTokens  int64
	PrevHitTokens     int64
	BreakCause        string
	SharedMessages    int
	PrevMessages      int
	CurMessages       int
}

// PrefixGuardAnomaly is a zero-body summary of a detected CACHE_BREAK or
// UPSTREAM_REPLICA_DRIFT event.
type PrefixGuardAnomaly struct {
	At               time.Time `json:"at"`
	Kind             string    `json:"kind"` // "local_cache_break" | "upstream_replica_drift"
	Cause            string    `json:"cause"`
	Session          string    `json:"session"`
	Role             string    `json:"role,omitempty"`
	Model            string    `json:"model"`
	BucketKey        string    `json:"bucket_key,omitempty"`
	SharedMessages   int       `json:"shared_messages,omitempty"`
	PrevMessages     int       `json:"prev_messages,omitempty"`
	CurMessages      int       `json:"cur_messages,omitempty"`
	PrevPromptTokens int64     `json:"prev_prompt_tokens,omitempty"`
	PrevHitTokens    int64     `json:"prev_hit_tokens,omitempty"`
	PromptTokens     int64     `json:"prompt_tokens,omitempty"`
	HitTokens        int64     `json:"hit_tokens,omitempty"`
	HitRate          float64   `json:"hit_rate,omitempty"`
}

// PrefixGuardSnapshot exposes live PrefixGuard counters and recent anomalies.
type PrefixGuardSnapshot struct {
	TrackedSessions    int                  `json:"tracked_sessions"`
	InspectedTotal     uint64               `json:"inspected_total"`
	LocalBreaksTotal   uint64               `json:"local_breaks_total"`
	BreaksByCause      map[string]uint64    `json:"breaks_by_cause"`
	ReplicaDriftsTotal uint64               `json:"replica_drifts_total"`
	HealthyHitsTotal   uint64               `json:"healthy_hits_total"`
	CompactionsTotal   uint64               `json:"compactions_total"`
	RecentAnomalies    []PrefixGuardAnomaly `json:"recent_anomalies"`
}

// PrefixGuard is an always-on, zero-body structural prefix continuity checker
// and upstream KV replica drift detector wired directly to PrefixPacer.
type PrefixGuard struct {
	pacer *PrefixPacer
	nowFn func() time.Time

	mu            sync.Mutex
	sessions      map[string]*prefixGuardSession
	bucketEverHit map[string]bool
	breaksByCause map[string]uint64
	anomalies     []PrefixGuardAnomaly

	inspectedTotal     atomic.Uint64
	localBreaksTotal   atomic.Uint64
	replicaDriftsTotal atomic.Uint64
	healthyHitsTotal   atomic.Uint64
	compactionsTotal   atomic.Uint64
}

// NewPrefixGuard constructs a PrefixGuard paired with an optional PrefixPacer.
func NewPrefixGuard(pacer *PrefixPacer) *PrefixGuard {
	return &PrefixGuard{
		pacer:         pacer,
		nowFn:         time.Now,
		sessions:      make(map[string]*prefixGuardSession),
		bucketEverHit: make(map[string]bool),
		breaksByCause: make(map[string]uint64),
	}
}

var (
	defaultPrefixGuardOnce sync.Once
	defaultPrefixGuardInst *PrefixGuard
)

// DefaultPrefixGuard returns the process-wide always-on PrefixGuard singleton.
func DefaultPrefixGuard() *PrefixGuard {
	defaultPrefixGuardOnce.Do(func() {
		defaultPrefixGuardInst = NewPrefixGuard(DefaultPrefixPacer())
	})
	return defaultPrefixGuardInst
}

func prefixBucketKey(host, model string, sig cacheSignature) string {
	h := sha256.Sum256([]byte(sig.Tools.SHA256 + "|" + sig.SystemStatic.SHA256))
	return host + "|" + model + "|" + hex.EncodeToString(h[:8])
}

func shouldSkipPacerSession(sid string) bool {
	return strings.HasPrefix(sid, "conntest-") || strings.HasPrefix(sid, "cacheprobe-")
}

// InspectRequest hashes the outgoing request's structural prefix (never storing
// raw text) and checks turn-over-turn continuity for the session.
func (g *PrefixGuard) InspectRequest(req *http.Request, body string) *PrefixGuardCall {
	if g == nil || req == nil || strings.TrimSpace(body) == "" {
		return nil
	}
	sig, err := requestCacheSignature(body)
	if err != nil {
		return nil
	}
	return g.inspectRequestWithSignature(req, sig)
}

// inspectRequestWithSignature reuses an already-parsed cacheSignature so the
// hot transport path unmarshals the outgoing LLM request body at most once.
func (g *PrefixGuard) inspectRequestWithSignature(req *http.Request, sig cacheSignature) *PrefixGuardCall {
	if g == nil || req == nil {
		return nil
	}
	g.inspectedTotal.Add(1)

	sid := transcript.SessionIDFrom(req.Context())
	role := sessionRole(sid)
	host := ""
	if req.URL != nil {
		host = req.URL.Host
	}
	bucketKey := prefixBucketKey(host, sig.Model, sig)
	epDigest := sha256.Sum256([]byte(req.URL.String() + "|" + sid + "|" + sig.Model))
	sessKey := hex.EncodeToString(epDigest[:16])

	skipPacer := shouldSkipPacerSession(sid) || (sig.Model == "" && sig.System.Bytes == 0 && sig.Tools.Bytes == 0)
	call := &PrefixGuardCall{
		SessionKey:  sessKey,
		SessionID:   sid,
		Role:        role,
		Model:       sig.Model,
		BucketKey:   bucketKey,
		SkipPacer:   skipPacer,
		CurMessages: len(sig.Messages),
	}

	now := g.nowFn()
	g.mu.Lock()
	prev, seen := g.sessions[sessKey]
	if !seen && len(g.sessions) >= prefixGuardMaxSessions {
		g.evictOldestSessionLocked()
	}

	var breakAnomaly *PrefixGuardAnomaly
	if seen && prev != nil {
		call.PrevMessages = len(prev.sig.Messages)
		call.PrevPromptTokens = prev.lastPromptTokens
		call.PrevHitTokens = prev.lastHitTokens

		shared := 0
		for shared < len(sig.Messages) && shared < len(prev.sig.Messages) && sig.Messages[shared] == prev.sig.Messages[shared] {
			shared++
		}
		call.SharedMessages = shared

		switch {
		case prev.sig.Tools != sig.Tools:
			call.BreakCause = "tools_changed"
		case prev.sig.SystemStatic != sig.SystemStatic:
			call.BreakCause = "system_static_changed"
		case shared < len(prev.sig.Messages):
			if len(sig.Messages) < len(prev.sig.Messages) {
				// Expected sawtooth compaction or history trim: reset baseline without false alarm.
				g.compactionsTotal.Add(1)
				prev.lastPromptTokens = 0
				prev.lastHitTokens = 0
				call.PrevPromptTokens = 0
				call.PrevHitTokens = 0
			} else {
				call.BreakCause = "history_rewritten"
			}
		default:
			call.LocalPrefixIntact = true
		}

		if call.BreakCause != "" {
			g.localBreaksTotal.Add(1)
			g.breaksByCause[call.BreakCause]++
			ev := PrefixGuardAnomaly{
				At:             now.UTC(),
				Kind:           "local_cache_break",
				Cause:          call.BreakCause,
				Session:        sid,
				Role:           role,
				Model:          sig.Model,
				BucketKey:      bucketKey,
				SharedMessages: shared,
				PrevMessages:   len(prev.sig.Messages),
				CurMessages:    len(sig.Messages),
			}
			g.appendAnomalyLocked(ev)
			breakAnomaly = &ev
			// Reset usage baseline after a local break so the next turn isn't misclassified as drift.
			prev.lastPromptTokens = 0
			prev.lastHitTokens = 0
			call.PrevPromptTokens = 0
			call.PrevHitTokens = 0
		}
		prev.sig = sig
		prev.lastSeen = now
	} else {
		g.sessions[sessKey] = &prefixGuardSession{
			sig:      sig,
			lastSeen: now,
		}
	}
	g.mu.Unlock()

	if breakAnomaly != nil {
		log.Printf("[prefix-guard] CACHE_BREAK cause=%s session=%q role=%q model=%q shared=%d/%d cur_msgs=%d",
			breakAnomaly.Cause, breakAnomaly.Session, breakAnomaly.Role, breakAnomaly.Model,
			breakAnomaly.SharedMessages, breakAnomaly.PrevMessages, breakAnomaly.CurMessages)
	}
	return call
}

// RecordUsage pairs the final normalized usage of an observed response with the
// request-time PrefixGuardCall, detecting UPSTREAM_REPLICA_DRIFT and driving
// PrefixPacer's AIMD feedback loop.
func (g *PrefixGuard) RecordUsage(call *PrefixGuardCall, usage CacheUsageTokens) {
	if g == nil || call == nil || usage.PromptTokens <= 0 {
		return
	}
	hitRate := float64(usage.CacheReadTokens) / float64(usage.PromptTokens)
	now := g.nowFn()

	var driftAnomaly *PrefixGuardAnomaly
	healthyHit := false

	g.mu.Lock()
	sess := g.sessions[call.SessionKey]
	if sess != nil {
		sess.lastPromptTokens = usage.PromptTokens
		sess.lastHitTokens = usage.CacheReadTokens
		sess.lastSeen = now
	}

	if usage.CacheReadTokens >= prefixGuardMinHitBaseline && hitRate >= prefixGuardMinHealthyRate {
		g.bucketEverHit[call.BucketKey] = true
		if len(g.bucketEverHit) > prefixGuardMaxSessions*2 {
			g.bucketEverHit = map[string]bool{call.BucketKey: true}
		}
	}

	bucketSupportsCache := g.bucketEverHit[call.BucketKey] || call.PrevHitTokens >= prefixGuardMinHitBaseline
	if call.LocalPrefixIntact &&
		call.PrevPromptTokens >= prefixGuardMinPromptDrift &&
		usage.PromptTokens >= prefixGuardMinPromptDrift &&
		bucketSupportsCache {
		droppedHard := call.PrevHitTokens >= prefixGuardMinHitBaseline &&
			float64(usage.CacheReadTokens) < float64(call.PrevHitTokens)*prefixGuardDriftDropRatio
		lowRate := hitRate < prefixGuardMinHealthyRate
		if droppedHard || lowRate {
			g.replicaDriftsTotal.Add(1)
			ev := PrefixGuardAnomaly{
				At:               now.UTC(),
				Kind:             "upstream_replica_drift",
				Cause:            "upstream_replica_drift",
				Session:          call.SessionID,
				Role:             call.Role,
				Model:            call.Model,
				BucketKey:        call.BucketKey,
				PrevPromptTokens: call.PrevPromptTokens,
				PrevHitTokens:    call.PrevHitTokens,
				PromptTokens:     usage.PromptTokens,
				HitTokens:        usage.CacheReadTokens,
				HitRate:          hitRate,
			}
			g.appendAnomalyLocked(ev)
			driftAnomaly = &ev
		} else {
			g.healthyHitsTotal.Add(1)
			healthyHit = true
		}
	} else if call.LocalPrefixIntact && usage.PromptTokens >= 2048 && hitRate >= prefixGuardMinHealthyRate {
		g.healthyHitsTotal.Add(1)
		healthyHit = true
	}
	g.mu.Unlock()

	if driftAnomaly != nil {
		log.Printf("[prefix-guard] UPSTREAM_REPLICA_DRIFT session=%q role=%q model=%q prev_hit=%d cur_hit=%d prompt=%d hit_rate=%.2f",
			driftAnomaly.Session, driftAnomaly.Role, driftAnomaly.Model,
			driftAnomaly.PrevHitTokens, driftAnomaly.HitTokens, driftAnomaly.PromptTokens, driftAnomaly.HitRate)
		if g.pacer != nil && !call.SkipPacer {
			g.pacer.OnReplicaDrift(call.BucketKey)
		}
	} else if healthyHit && g.pacer != nil && !call.SkipPacer {
		g.pacer.OnHealthyHit(call.BucketKey)
	}
}

func (g *PrefixGuard) evictOldestSessionLocked() {
	var oldestKey string
	var oldestAt time.Time
	for k, s := range g.sessions {
		if oldestKey == "" || s.lastSeen.Before(oldestAt) {
			oldestKey = k
			oldestAt = s.lastSeen
		}
	}
	if oldestKey != "" {
		delete(g.sessions, oldestKey)
	}
}

func (g *PrefixGuard) appendAnomalyLocked(ev PrefixGuardAnomaly) {
	if len(g.anomalies) >= prefixGuardMaxEvents {
		copy(g.anomalies, g.anomalies[1:])
		g.anomalies = g.anomalies[:prefixGuardMaxEvents-1]
	}
	g.anomalies = append(g.anomalies, ev)
}

// Snapshot returns a thread-safe copy of PrefixGuard counters and recent anomalies.
func (g *PrefixGuard) Snapshot() PrefixGuardSnapshot {
	if g == nil {
		return PrefixGuardSnapshot{
			BreaksByCause:   map[string]uint64{},
			RecentAnomalies: []PrefixGuardAnomaly{},
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	causes := make(map[string]uint64, len(g.breaksByCause))
	for k, v := range g.breaksByCause {
		causes[k] = v
	}
	recent := make([]PrefixGuardAnomaly, len(g.anomalies))
	for i := range g.anomalies {
		// Newest first for UI display.
		recent[i] = g.anomalies[len(g.anomalies)-1-i]
	}
	sort.SliceStable(recent, func(i, j int) bool {
		return recent[i].At.After(recent[j].At)
	})
	return PrefixGuardSnapshot{
		TrackedSessions:    len(g.sessions),
		InspectedTotal:     g.inspectedTotal.Load(),
		LocalBreaksTotal:   g.localBreaksTotal.Load(),
		BreaksByCause:      causes,
		ReplicaDriftsTotal: g.replicaDriftsTotal.Load(),
		HealthyHitsTotal:   g.healthyHitsTotal.Load(),
		CompactionsTotal:   g.compactionsTotal.Load(),
		RecentAnomalies:    recent,
	}
}

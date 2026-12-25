package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/Norma/transcript"
)

const (
	CacheProbeVerdictStickyOK       = "sticky_ok"
	CacheProbeVerdictNoCacheSupport = "no_cache_support"
	CacheProbeVerdictUpstreamRandLB = "upstream_random_lb"
	CacheProbeVerdictError          = "probe_error"
	cacheProbeDefaultWarmGap        = 1200 * time.Millisecond
	cacheProbeDefaultFollowupGap    = 300 * time.Millisecond
	cacheProbeStableKey             = "blade-cache-stickiness-probe"
)

// CacheProbeRound holds one serial probe turn's timing and normalized cache hit stats.
type CacheProbeRound struct {
	Round            int     `json:"round"`
	InputTokens      int64   `json:"input_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	HitRate          float64 `json:"hit_rate"`
	LatencyMS        int64   `json:"latency_ms"`
	Error            string  `json:"error,omitempty"`
}

// CacheStickinessProbeResult summarizes a 3-round serial prefix stickiness test
// against one LLM profile/gateway.
type CacheStickinessProbeResult struct {
	ProfileID   string            `json:"profile_id,omitempty"`
	ProfileName string            `json:"profile_name,omitempty"`
	Model       string            `json:"model"`
	Verdict     string            `json:"verdict"`
	Summary     string            `json:"summary"`
	Rounds      []CacheProbeRound `json:"rounds"`
	ProbedAt    time.Time         `json:"probed_at"`
}

// buildCacheProbeStaticPrefix generates a deterministic ~1300-token static
// system prompt so that DeepSeek (64-token block), OpenAI (1024-token min),
// and Anthropic (1024-token min) all cross their minimum prompt-cache threshold.
func buildCacheProbeStaticPrefix() string {
	var b strings.Builder
	b.WriteString("You are a minimal cache stickiness probe responder. Reply with the exact token requested by the user and nothing else.\n")
	b.WriteString("Static deterministic reference specification for prompt-prefix cache alignment:\n")
	for i := 1; i <= 48; i++ {
		fmt.Fprintf(&b, "Section %02d: Authorization boundary, deterministic header ordering, immutable system instructions, tool schema stability, append-only message transcript discipline, and monotonic prefix hash verification for upstream KV cache affinity.\n", i)
	}
	return b.String()
}

var cacheProbeStaticSystem = buildCacheProbeStaticPrefix()

// ClassifyCacheStickinessVerdict interprets 3 serial same-prefix probe rounds
// into sticky_ok, no_cache_support, upstream_random_lb, or probe_error.
func ClassifyCacheStickinessVerdict(rounds []CacheProbeRound) (verdict, summary string) {
	if len(rounds) < 3 {
		return CacheProbeVerdictError, "探针未完成 3 轮串行检测"
	}
	okCount := 0
	for _, r := range rounds {
		if r.Error == "" && r.InputTokens > 0 {
			okCount++
		}
	}
	if okCount < 2 {
		return CacheProbeVerdictError, "探针请求失败次数过多，无法判定该通道缓存粘性"
	}
	r1, r2 := rounds[1], rounds[2]
	r1Healthy := r1.Error == "" && r1.CacheReadTokens > 0 && r1.HitRate >= 0.50
	r2Healthy := r2.Error == "" && r2.CacheReadTokens > 0 && r2.HitRate >= 0.50
	if r1Healthy && r2Healthy {
		return CacheProbeVerdictStickyOK, fmt.Sprintf("串行 3 轮缓存稳定命中（第 2 轮 %.0f%%，第 3 轮 %.0f%%），该通道支持 KV 前缀缓存且粘性正常。", r1.HitRate*100, r2.HitRate*100)
	}
	anyHit := false
	for _, r := range rounds {
		if r.CacheReadTokens > 0 {
			anyHit = true
			break
		}
	}
	if !anyHit {
		return CacheProbeVerdictNoCacheSupport, "连续 3 轮同前缀均未观测到缓存命中（cache_read=0），该通道可能未开启前缀缓存、未透传缓存用量字段，或每次被分发到无缓存节点。"
	}
	return CacheProbeVerdictUpstreamRandLB, fmt.Sprintf("相同前缀串行连发出现命中抖动/骤降（第 1 轮 %.0f%% → 第 2 轮 %.0f%% → 第 3 轮 %.0f%%），指向该上游/中转通道后端存在跨节点随机轮询或 KV 副本漂移。", rounds[0].HitRate*100, r1.HitRate*100, r2.HitRate*100)
}

// ProbeCacheStickiness executes 3 lightweight serial completions with an
// identical ~1300-token static prefix against cfg to determine whether the
// target upstream/relay preserves prompt-prefix KV cache stickiness.
func ProbeCacheStickiness(ctx context.Context, cfg Config) (CacheStickinessProbeResult, error) {
	prov, err := cfg.NewProvider()
	if err != nil {
		return CacheStickinessProbeResult{}, err
	}
	return probeCacheStickinessWithProvider(ctx, prov, cfg, cacheProbeDefaultWarmGap, cacheProbeDefaultFollowupGap), nil
}

func probeCacheStickinessWithProvider(ctx context.Context, prov llm.Provider, cfg Config, warmGap, followupGap time.Duration) CacheStickinessProbeResult {
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	ctx = transcript.WithSessionID(ctx, "cacheprobe-"+transcript.NewSessionID())

	rounds := make([]CacheProbeRound, 0, 3)
	prompts := []string{"Reply strictly: OK-1", "Reply strictly: OK-2", "Reply strictly: OK-3"}
	temp := 0.0
	for i, userMsg := range prompts {
		if i == 1 && warmGap > 0 {
			if err := sleepCtx(ctx, warmGap); err != nil {
				rounds = append(rounds, CacheProbeRound{Round: i + 1, Error: err.Error()})
				break
			}
		} else if i > 1 && followupGap > 0 {
			if err := sleepCtx(ctx, followupGap); err != nil {
				rounds = append(rounds, CacheProbeRound{Round: i + 1, Error: err.Error()})
				break
			}
		}
		start := time.Now()
		req := llm.CompletionRequest{
			System:               []string{cacheProbeStaticSystem},
			DynamicBoundary:      1,
			Messages:             []llm.Message{llm.UserText(userMsg)},
			MaxTokens:            16,
			Temperature:          &temp,
			Thinking:             "disabled",
			CacheTTL:             cfg.CacheTTL,
			PromptCacheKey:       cacheProbeStableKey,
			PromptCacheRetention: cfg.PromptCacheRetention,
		}
		_, _, usage, err := prov.Complete(ctx, req)
		lat := time.Since(start).Milliseconds()
		rd := CacheProbeRound{
			Round:     i + 1,
			LatencyMS: lat,
		}
		if err != nil {
			rd.Error = err.Error()
			rounds = append(rounds, rd)
			continue
		}
		inputTok := int64(usage.InputTokens)
		cacheRead := int64(usage.CacheReadTokens)
		cacheWrite := int64(usage.CacheWriteTokens)
		outputTok := int64(usage.OutputTokens)
		if cfg.Format == llm.FormatAnthropic && !cfg.InputTokensIncludesCache {
			inputTok = inputTok + cacheRead + cacheWrite
		}
		if cacheRead > inputTok {
			inputTok = cacheRead
		}
		rd.InputTokens = inputTok
		rd.CacheReadTokens = cacheRead
		rd.CacheWriteTokens = cacheWrite
		rd.OutputTokens = outputTok
		if inputTok > 0 {
			rd.HitRate = float64(cacheRead) / float64(inputTok)
		}
		rounds = append(rounds, rd)
	}
	verdict, summary := ClassifyCacheStickinessVerdict(rounds)
	return CacheStickinessProbeResult{
		Model:    cfg.Model,
		Verdict:  verdict,
		Summary:  summary,
		Rounds:   rounds,
		ProbedAt: time.Now().UTC(),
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

package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// DefaultSessionHeaderKey fills the session-id header name a gateway requires when
// the caller left it empty. opencode zen (opencode.ai) rejects requests without
// `x-opencode-session` (400 MissingSessionID) on both real runs and the connection
// test, so profiles pointing there get the header by default; every other endpoint
// keeps 留空=不发送. Applied on read (scanProfile) and on write (SaveProfile), so a
// legacy row behaves like a fresh one without a migration.
func DefaultSessionHeaderKey(baseURL, key string) string {
	if strings.TrimSpace(key) != "" {
		return key
	}
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return key
	}
	host := strings.ToLower(u.Hostname())
	if host == "opencode.ai" || strings.HasSuffix(host, ".opencode.ai") {
		return "x-opencode-session"
	}
	return key
}

// customHeaderNameRe matches RFC 7230 token characters (the set net/http accepts
// as a field-name). Header values must not contain CR/LF/NUL (header injection).
var customHeaderNameRe = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")

// forbiddenCustomHeaders are framing/negotiation headers the HTTP client owns.
// Letting a profile override them would corrupt every request (or let a value
// smuggle a body boundary); everything else — including User-Agent and
// Authorization-style vendor headers — is allowed.
var forbiddenCustomHeaders = map[string]bool{
	"host": true, "content-length": true, "transfer-encoding": true,
	"connection": true, "content-type": true, "trailer": true, "upgrade": true,
}

// NormalizeCustomHeaders trims names/values and rejects unsafe or protected
// headers. It returns a non-nil map (possibly empty) so callers can store JSON.
func NormalizeCustomHeaders(in map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(in))
	for rawName, rawValue := range in {
		name := strings.TrimSpace(rawName)
		if name == "" {
			continue
		}
		if !customHeaderNameRe.MatchString(name) {
			return nil, fmt.Errorf("自定义请求头名称不合法: %q", name)
		}
		if forbiddenCustomHeaders[strings.ToLower(name)] {
			return nil, fmt.Errorf("自定义请求头 %q 由 HTTP 客户端管理，不能覆盖", name)
		}
		value := strings.TrimSpace(rawValue)
		for _, r := range value {
			if r == 0 || r == '\r' || r == '\n' {
				return nil, fmt.Errorf("自定义请求头 %q 的值含换行/控制字符", name)
			}
		}
		out[name] = value
	}
	return out, nil
}

// ---------- LLM profiles ----------

// Model tier constants for failover tier protection (Route A).
const (
	ModelTierFlagship = "flagship"
	ModelTierFast     = "fast"
	ModelTierVerify   = "verify"
)

// NormalizeModelTier returns a canonical model tier, defaulting empty or
// unrecognized values to flagship so existing profiles keep full capability.
func NormalizeModelTier(tier string) string {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case ModelTierFast:
		return ModelTierFast
	case ModelTierVerify:
		return ModelTierVerify
	default:
		return ModelTierFlagship
	}
}

type LLMProfile struct {
	ID            int64   `json:"id"`
	Name          string  `json:"name"`
	Format        string  `json:"format"`
	BaseURL       string  `json:"base_url,omitempty"`
	Proxy         string  `json:"proxy,omitempty"` // LLM 出站代理(http/https/socks5);空=用环境变量
	Model         string  `json:"model"`
	APIKey        string  `json:"-"` // never serialized to UI
	APIKeyHint    string  `json:"api_key_hint,omitempty"`
	RatePerSecond float64 `json:"rate_per_second"`
	RatePerMinute float64 `json:"rate_per_minute"`
	// ContextWindowK is the model's context window in K tokens, used to size
	// compaction thresholds. 0 = use a 200K default; capped at 1000 (1M).
	ContextWindowK int `json:"context_window_k"`
	// ThinkingType 独立控制思考「开关」(thinking.type):"" = 不发送(默认);
	// "disabled" = 显式关闭; "enabled" = 开启; "adaptive" = 自适应(anthropic).
	ThinkingType string `json:"thinking_type"`
	// ThinkingBudgetTokens optionally sets Anthropic's "thinking.budget_tokens"
	// when ThinkingType == "enabled" (0 = omit).
	ThinkingBudgetTokens int `json:"thinking_budget_tokens"`
	// ReasoningEffort 独立控制思考「强度」:"" = 不发送(默认);
	// "none"/"minimal"/"low"/"medium"/"high"/"xhigh"/"max" = 对应强度.
	ReasoningEffort string `json:"reasoning_effort"`
	IsDefault       bool   `json:"is_default"`
	// Priority orders the failover chain: higher goes first. The ACTIVE profile
	// (IsDefault) always heads the chain regardless of this value.
	Priority int `json:"priority"`
	// PoolExclude=true keeps this profile out of the failover chain — it stays
	// usable when an agent/task binds it explicitly, it just never gets picked up
	// as a fallback target.
	PoolExclude bool `json:"pool_exclude"`
	// Streaming selects the wire protocol: true (default) = streaming (SSE);
	// false = real non-streaming (stream:false, single JSON response via
	// Provider.Complete). Non-streaming sidesteps flaky gateway SSE at the cost of
	// live in-run progress. Maps to agent.Config.Stream.
	Streaming bool `json:"streaming"`
	// MaxTokens caps a single reply's output in tokens. 0 = send no cap and let
	// the endpoint's own default apply (the historical behaviour). Unlike
	// ContextWindowK — the model's total capacity, used locally to size compaction
	// — this value travels with every request.
	MaxTokens int `json:"max_tokens"`
	// MaxTokensField picks the request key carrying MaxTokens, for format
	// "openai" only: "" = max_tokens (default); "max_completion_tokens" = the
	// newer key, which OpenAI's reasoning models require and whose budget covers
	// reasoning tokens plus visible output. Ignored by anthropic and
	// openai-responses, which name the field themselves.
	MaxTokensField string `json:"max_tokens_field"`
	// SessionHeaderKey, when non-empty, names a custom HTTP header sent on every
	// request built from this profile; its value is the current run's session id
	// (chat conversation / worker intent). For gateways that key prompt caching
	// or sticky routing off a session-id header. "" = not sent. Maps to
	// agent.Config.SessionHeaderKey.
	SessionHeaderKey string `json:"session_header_key"`
	// CustomHeaders are attached verbatim to every LLM request built from this
	// profile (e.g. User-Agent for gateways that whitelist official clients, or a
	// vendor-specific routing header). Protected framing headers are rejected; an
	// empty/nil map sends nothing. Maps to agent.Config.CustomHeaders.
	CustomHeaders map[string]string `json:"custom_headers,omitempty"`
	// Anthropic compatibility & rolling cache breakpoint knobs (format=anthropic):
	InputTokensIncludesCache bool   `json:"input_tokens_includes_cache"`
	PreserveThinkingBlocks   bool   `json:"preserve_thinking_blocks"`
	CacheBreakpoints         string `json:"cache_breakpoints"`
	CacheTTL                 string `json:"cache_ttl"`
	// OpenAI prompt cache retention policy (format=openai / openai-responses):
	PromptCacheRetention string `json:"prompt_cache_retention"`
	// Retry overrides this profile's share of the retry ladder. Zero value =
	// inherit the global policy (LLMRetryPolicy), so an untouched profile behaves
	// exactly as before. See RetryOverride.
	Retry RetryOverride `json:"retry"`
	// ModelTier classifies the model's reasoning tier ("flagship" | "fast" | "verify")
	// so failover never silently downgrades a Planner call onto a fast/small model.
	ModelTier string `json:"model_tier"`
}

// RetryOverride is one profile's optional override of the three retry layers
// that are per-endpoint: 建连(connect) / 空响应(empty) / 同 provider 安全窗口
// (stream). Each rule's zero value means "inherit the global policy"; see
// RetryRule for the -1 / 0 / >0 semantics.
type RetryOverride struct {
	Connect RetryRule `json:"connect"`
	Empty   RetryRule `json:"empty"`
	Stream  RetryRule `json:"stream"`
}

// profileCols is the read column list (hint variant, no api key) shared by the
// list query; profileColsKey is the same with api_key for the single-row loads.
const profileRetryCols = `COALESCE(retry_connect_attempts,0),COALESCE(retry_connect_interval_ms,0),COALESCE(retry_empty_attempts,0),COALESCE(retry_empty_interval_ms,0),COALESCE(retry_stream_attempts,0),COALESCE(retry_stream_interval_ms,0)`
const profileCols = `id,name,format,COALESCE(base_url,''),COALESCE(proxy,''),model,COALESCE(api_key_hint,''),rate_per_second,rate_per_minute,context_window_k,COALESCE(reasoning_effort,''),is_default,priority,pool_exclude,COALESCE(thinking_type,''),COALESCE(thinking_budget_tokens,0),COALESCE(streaming,true),COALESCE(max_tokens,0),COALESCE(max_tokens_field,''),COALESCE(session_header_key,''),COALESCE(custom_headers,'{}'::jsonb)::text,COALESCE(input_tokens_includes_cache,false),COALESCE(preserve_thinking_blocks,false),COALESCE(cache_breakpoints,''),COALESCE(cache_ttl,''),COALESCE(prompt_cache_retention,''),` + profileRetryCols + `,COALESCE(model_tier,'flagship')`
const profileColsKey = `id,name,format,COALESCE(base_url,''),COALESCE(proxy,''),model,COALESCE(api_key,''),rate_per_second,rate_per_minute,context_window_k,COALESCE(reasoning_effort,''),is_default,priority,pool_exclude,COALESCE(thinking_type,''),COALESCE(thinking_budget_tokens,0),COALESCE(streaming,true),COALESCE(max_tokens,0),COALESCE(max_tokens_field,''),COALESCE(session_header_key,''),COALESCE(custom_headers,'{}'::jsonb)::text,COALESCE(input_tokens_includes_cache,false),COALESCE(preserve_thinking_blocks,false),COALESCE(cache_breakpoints,''),COALESCE(cache_ttl,''),COALESCE(prompt_cache_retention,''),` + profileRetryCols + `,COALESCE(model_tier,'flagship')`

// scanProfile reads one row in the profileCols / profileColsKey column order. The
// 7th column lands in APIKeyHint or APIKey depending on which list the caller used.
func scanProfile(sc interface{ Scan(...any) error }, into *string, p *LLMProfile) error {
	var customJSON string
	if err := sc.Scan(&p.ID, &p.Name, &p.Format, &p.BaseURL, &p.Proxy, &p.Model, into,
		&p.RatePerSecond, &p.RatePerMinute, &p.ContextWindowK, &p.ReasoningEffort, &p.IsDefault, &p.Priority, &p.PoolExclude, &p.ThinkingType, &p.ThinkingBudgetTokens, &p.Streaming,
		&p.MaxTokens, &p.MaxTokensField, &p.SessionHeaderKey, &customJSON,
		&p.InputTokensIncludesCache, &p.PreserveThinkingBlocks, &p.CacheBreakpoints, &p.CacheTTL, &p.PromptCacheRetention,
		&p.Retry.Connect.Attempts, &p.Retry.Connect.IntervalMS,
		&p.Retry.Empty.Attempts, &p.Retry.Empty.IntervalMS,
		&p.Retry.Stream.Attempts, &p.Retry.Stream.IntervalMS,
		&p.ModelTier); err != nil {
		return err
	}
	p.ModelTier = NormalizeModelTier(p.ModelTier)
	if strings.TrimSpace(customJSON) != "" {
		if err := json.Unmarshal([]byte(customJSON), &p.CustomHeaders); err != nil {
			return fmt.Errorf("llm profile %d custom_headers: %w", p.ID, err)
		}
	}
	// 旧行（或 API 直建的行）没填会话头时，按端点补齐网关强制要求的头名。
	p.SessionHeaderKey = DefaultSessionHeaderKey(p.BaseURL, p.SessionHeaderKey)
	return nil
}

func (d *DB) ListProfiles() ([]*LLMProfile, error) {
	rows, err := d.Query(`SELECT ` + profileCols + ` FROM llm_profiles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*LLMProfile
	for rows.Next() {
		var p LLMProfile
		if err := scanProfile(rows, &p.APIKeyHint, &p); err != nil {
			return nil, err
		}
		out = append(out, &p)
	}
	return out, rows.Err()
}

// ActiveProfile returns the default (active) profile with its api key, or nil.
func (d *DB) ActiveProfile() (*LLMProfile, error) {
	var p LLMProfile
	err := scanProfile(d.QueryRow(`SELECT `+profileColsKey+` FROM llm_profiles WHERE is_default LIMIT 1`), &p.APIKey, &p)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &p, err
}

// ProfileByName returns one profile (api key included) by its name, or nil if not found.
// 用在"联网搜索借用某个具名配置"这类场景：按名字比按 id 稳（配置重建后 id 会变）。
func (d *DB) ProfileByName(name string) (*LLMProfile, error) {
	var p LLMProfile
	err := scanProfile(d.QueryRow(`SELECT `+profileColsKey+` FROM llm_profiles WHERE name=$1 LIMIT 1`, name), &p.APIKey, &p)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &p, err
}

// ProfileByID returns one profile with its api key by id, or nil if not found.
// Used to run a task on a specific (non-default) LLM profile.
func (d *DB) ProfileByID(id int64) (*LLMProfile, error) {
	var p LLMProfile
	err := scanProfile(d.QueryRow(`SELECT `+profileColsKey+` FROM llm_profiles WHERE id=$1`, id), &p.APIKey, &p)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &p, err
}

// PoolProfiles returns the failover chain in run order, api keys included: the
// active profile first, then every other keyed profile that isn't excluded, by
// priority DESC (id ASC to stay stable). Profiles without an api key can't serve
// a request, so they never enter the chain. The ordering IS the policy — callers
// walk the slice front to back.
func (d *DB) PoolProfiles() ([]*LLMProfile, error) {
	rows, err := d.Query(`SELECT ` + profileColsKey + ` FROM llm_profiles
WHERE COALESCE(api_key,'') <> '' AND (is_default OR NOT pool_exclude)
ORDER BY is_default DESC, priority DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*LLMProfile
	for rows.Next() {
		var p LLMProfile
		if err := scanProfile(rows, &p.APIKey, &p); err != nil {
			return nil, err
		}
		out = append(out, &p)
	}
	return out, rows.Err()
}

// PoolMemberUpdate updates priority and pool exclusion for an existing LLM profile.
type PoolMemberUpdate struct {
	ID          int64
	Priority    int
	PoolExclude bool
}

// UpdatePoolMembers atomically updates priority and pool_exclude for multiple profiles.
func (d *DB) UpdatePoolMembers(items []PoolMemberUpdate) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, it := range items {
		if it.ID <= 0 {
			continue
		}
		if _, err := tx.Exec(`UPDATE llm_profiles SET priority=$1, pool_exclude=$2 WHERE id=$3`,
			it.Priority, it.PoolExclude, it.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SaveProfile inserts (id==0) or updates a profile. Empty apiKey on update keeps existing.
func (d *DB) SaveProfile(p *LLMProfile) (int64, error) {
	p.SessionHeaderKey = DefaultSessionHeaderKey(p.BaseURL, p.SessionHeaderKey)
	headers, err := NormalizeCustomHeaders(p.CustomHeaders)
	if err != nil {
		return 0, err
	}
	customJSON, err := json.Marshal(headers)
	if err != nil {
		return 0, err
	}
	hint := p.APIKeyHint
	if len(p.APIKey) >= 4 {
		hint = "…" + p.APIKey[len(p.APIKey)-4:]
	}
	r := p.Retry.Clamped()
	modelTier := NormalizeModelTier(p.ModelTier)
	if p.ID == 0 {
		var id int64
		err := d.QueryRow(`INSERT INTO llm_profiles(name,format,base_url,proxy,model,api_key,api_key_hint,rate_per_second,rate_per_minute,context_window_k,reasoning_effort,priority,pool_exclude,thinking_type,thinking_budget_tokens,streaming,max_tokens,max_tokens_field,session_header_key,custom_headers,input_tokens_includes_cache,preserve_thinking_blocks,cache_breakpoints,cache_ttl,prompt_cache_retention,retry_connect_attempts,retry_connect_interval_ms,retry_empty_attempts,retry_empty_interval_ms,retry_stream_attempts,retry_stream_interval_ms,model_tier)
VALUES ($1,$2,NULLIF($3,''),NULLIF($4,''),$5,NULLIF($6,''),NULLIF($7,''),$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20::jsonb,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31,$32) RETURNING id`,
			p.Name, p.Format, p.BaseURL, p.Proxy, p.Model, p.APIKey, hint, p.RatePerSecond, p.RatePerMinute, p.ContextWindowK, p.ReasoningEffort, p.Priority, p.PoolExclude, p.ThinkingType, p.ThinkingBudgetTokens, p.Streaming, p.MaxTokens, p.MaxTokensField, p.SessionHeaderKey, string(customJSON), p.InputTokensIncludesCache, p.PreserveThinkingBlocks, p.CacheBreakpoints, p.CacheTTL, p.PromptCacheRetention,
			r.Connect.Attempts, r.Connect.IntervalMS, r.Empty.Attempts, r.Empty.IntervalMS, r.Stream.Attempts, r.Stream.IntervalMS, modelTier).Scan(&id)
		return id, err
	}
	if p.APIKey == "" {
		_, err := d.Exec(`UPDATE llm_profiles SET name=$1,format=$2,base_url=NULLIF($3,''),proxy=NULLIF($4,''),model=$5,rate_per_second=$6,rate_per_minute=$7,context_window_k=$8,reasoning_effort=$9,priority=$10,pool_exclude=$11,thinking_type=$12,thinking_budget_tokens=$13,streaming=$14,max_tokens=$15,max_tokens_field=$16,session_header_key=$17,custom_headers=$18::jsonb,input_tokens_includes_cache=$19,preserve_thinking_blocks=$20,cache_breakpoints=$21,cache_ttl=$22,prompt_cache_retention=$23,retry_connect_attempts=$24,retry_connect_interval_ms=$25,retry_empty_attempts=$26,retry_empty_interval_ms=$27,retry_stream_attempts=$28,retry_stream_interval_ms=$29,model_tier=$30 WHERE id=$31`,
			p.Name, p.Format, p.BaseURL, p.Proxy, p.Model, p.RatePerSecond, p.RatePerMinute, p.ContextWindowK, p.ReasoningEffort, p.Priority, p.PoolExclude, p.ThinkingType, p.ThinkingBudgetTokens, p.Streaming, p.MaxTokens, p.MaxTokensField, p.SessionHeaderKey, string(customJSON), p.InputTokensIncludesCache, p.PreserveThinkingBlocks, p.CacheBreakpoints, p.CacheTTL, p.PromptCacheRetention,
			r.Connect.Attempts, r.Connect.IntervalMS, r.Empty.Attempts, r.Empty.IntervalMS, r.Stream.Attempts, r.Stream.IntervalMS, modelTier, p.ID)
		return p.ID, err
	}
	_, err = d.Exec(`UPDATE llm_profiles SET name=$1,format=$2,base_url=NULLIF($3,''),proxy=NULLIF($4,''),model=$5,api_key=$6,api_key_hint=$7,rate_per_second=$8,rate_per_minute=$9,context_window_k=$10,reasoning_effort=$11,priority=$12,pool_exclude=$13,thinking_type=$14,thinking_budget_tokens=$15,streaming=$16,max_tokens=$17,max_tokens_field=$18,session_header_key=$19,custom_headers=$20::jsonb,input_tokens_includes_cache=$21,preserve_thinking_blocks=$22,cache_breakpoints=$23,cache_ttl=$24,prompt_cache_retention=$25,retry_connect_attempts=$26,retry_connect_interval_ms=$27,retry_empty_attempts=$28,retry_empty_interval_ms=$29,retry_stream_attempts=$30,retry_stream_interval_ms=$31,model_tier=$32 WHERE id=$33`,
		p.Name, p.Format, p.BaseURL, p.Proxy, p.Model, p.APIKey, hint, p.RatePerSecond, p.RatePerMinute, p.ContextWindowK, p.ReasoningEffort, p.Priority, p.PoolExclude, p.ThinkingType, p.ThinkingBudgetTokens, p.Streaming, p.MaxTokens, p.MaxTokensField, p.SessionHeaderKey, string(customJSON), p.InputTokensIncludesCache, p.PreserveThinkingBlocks, p.CacheBreakpoints, p.CacheTTL, p.PromptCacheRetention,
		r.Connect.Attempts, r.Connect.IntervalMS, r.Empty.Attempts, r.Empty.IntervalMS, r.Stream.Attempts, r.Stream.IntervalMS, modelTier, p.ID)
	return p.ID, err
}

var (
	ErrActiveLLMProfileDelete      = errors.New("cannot delete the active LLM profile; activate another profile first")
	ErrLLMProfileReferencesChanged = errors.New("LLM profile references changed while deleting; retry the request")
	ErrLLMProfileNotFound          = errors.New("LLM profile not found")
)

func (d *DB) DeleteProfile(id int64) error {
	return d.DeleteProfileContext(context.Background(), id)
}

// DeleteProfileContext removes a non-default profile while preserving the task
// failover cursor. Reference changes are retried because a task, agent, or
// conversation may start pointing at the profile between the initial scan and
// the profile row lock. A bound prevents a continuously changing workload from
// keeping an HTTP request alive forever.
func (d *DB) DeleteProfileContext(ctx context.Context, id int64) error {
	const (
		maxAttempts = 8
		maxDuration = 15 * time.Second
	)
	ctx, cancel := context.WithTimeout(ctx, maxDuration)
	defer cancel()
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		retry, err := d.deleteProfile(ctx, id)
		if err != nil || !retry {
			return err
		}
	}
	return fmt.Errorf("%w: profile %d", ErrLLMProfileReferencesChanged, id)
}

func (d *DB) deleteProfile(ctx context.Context, id int64) (bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	// Reference setters lock their task/agent/conversation row before an
	// llm_profiles row can be locked by a foreign-key check. Keep deletion in the
	// same order: the old profile -> child order deadlocked with a setter's child
	// -> profile order. Sorting also gives concurrent profile deletions a stable
	// order when their chains overlap multiple tasks.
	lockedTasks, err := lockProfileReferenceRows(ctx, tx, `SELECT t.id
FROM tasks t
WHERE t.llm_profile_id=$1
   OR t.active_llm_profile_id=$1
   OR EXISTS (
       SELECT 1 FROM task_llm_profiles x
       WHERE x.task_id=t.id AND x.profile_id=$1
   )
ORDER BY t.id
FOR UPDATE OF t`, id)
	if err != nil {
		return false, err
	}
	lockedAgents, err := lockProfileReferenceRows(ctx, tx, `SELECT id FROM agents
WHERE llm_profile_id=$1
ORDER BY id
FOR UPDATE`, id)
	if err != nil {
		return false, err
	}
	lockedConversations, err := lockProfileReferenceRows(ctx, tx, `SELECT id FROM conversations
WHERE llm_profile_id=$1
ORDER BY id
FOR UPDATE`, id)
	if err != nil {
		return false, err
	}

	var isDefault bool
	if err := tx.QueryRowContext(ctx, `SELECT is_default FROM llm_profiles WHERE id=$1 FOR UPDATE`, id).Scan(&isDefault); err != nil {
		if err == sql.ErrNoRows {
			return false, ErrLLMProfileNotFound
		}
		return false, err
	}
	if isDefault {
		return false, ErrActiveLLMProfileDelete
	}

	type affectedTask struct {
		id        int64
		position  int
		wasActive bool
	}
	// A task may have committed a new reference after the first statement took
	// its snapshot but before this transaction acquired the profile lock. The
	// profile lock now prevents further references; retry if that committed task
	// was not part of the task-first lock set. Never acquire a new task lock while
	// holding the profile lock, because that would recreate the inversion.
	rows, err := tx.QueryContext(ctx, `SELECT ref_kind, ref_id FROM (
	SELECT 'task'::text AS ref_kind, t.id AS ref_id
FROM tasks t
WHERE t.llm_profile_id=$1
   OR t.active_llm_profile_id=$1
   OR EXISTS (
       SELECT 1 FROM task_llm_profiles x
       WHERE x.task_id=t.id AND x.profile_id=$1
   )
	UNION ALL
	SELECT 'agent', a.id FROM agents a WHERE a.llm_profile_id=$1
	UNION ALL
	SELECT 'conversation', c.id FROM conversations c WHERE c.llm_profile_id=$1
) refs
ORDER BY ref_kind, ref_id`, id)
	if err != nil {
		return false, err
	}
	for rows.Next() {
		var (
			kind  string
			rowID int64
		)
		if err := rows.Scan(&kind, &rowID); err != nil {
			rows.Close()
			return false, err
		}
		locked := false
		switch kind {
		case "task":
			_, locked = lockedTasks[rowID]
		case "agent":
			_, locked = lockedAgents[rowID]
		case "conversation":
			_, locked = lockedConversations[rowID]
		}
		if !locked {
			rows.Close()
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}

	rows, err = tx.QueryContext(ctx, `SELECT x.task_id, x.position, COALESCE(t.active_llm_profile_id=$1, false)
FROM task_llm_profiles x
JOIN tasks t ON t.id=x.task_id
WHERE x.profile_id=$1
ORDER BY x.task_id`, id)
	if err != nil {
		return false, err
	}
	var affected []affectedTask
	for rows.Next() {
		var task affectedTask
		if err := rows.Scan(&task.id, &task.position, &task.wasActive); err != nil {
			rows.Close()
			return false, err
		}
		affected = append(affected, task)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM llm_profiles WHERE id=$1`, id); err != nil {
		return false, err
	}
	// Clear optional compactor setting if it pointed at the deleted profile so
	// settings never retain an orphaned id.
	if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key='compactor_llm_profile_id' AND BTRIM(value)=$1`, fmt.Sprintf("%d", id)); err != nil {
		return false, err
	}
	// Only a successor after the deleted cursor is eligible. If there is none,
	// clear the explicit chain so the task falls back to its Agent/global provider;
	// profiles before a manually selected cursor must never be revived.
	for _, task := range affected {
		if !task.wasActive {
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET llm_chain_revision=llm_chain_revision+1 WHERE id=$1`, task.id); err != nil {
				return false, err
			}
			continue
		}
		var next int64
		err := tx.QueryRowContext(ctx, `SELECT profile_id FROM task_llm_profiles
WHERE task_id=$1 AND position>$2 AND status='ready'
ORDER BY position
LIMIT 1`, task.id, task.position).Scan(&next)
		if err != nil && err != sql.ErrNoRows {
			return false, err
		}
		if err == sql.ErrNoRows {
			if _, err := tx.ExecContext(ctx, `DELETE FROM task_llm_profiles WHERE task_id=$1`, task.id); err != nil {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE tasks
SET active_llm_profile_id=NULL, llm_profile_id=NULL, llm_chain_revision=llm_chain_revision+1
WHERE id=$1`, task.id); err != nil {
				return false, err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks
SET active_llm_profile_id=$2, llm_profile_id=$2, llm_chain_revision=llm_chain_revision+1
WHERE id=$1`, task.id, next); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return false, nil
}

func lockProfileReferenceRows(ctx context.Context, tx *sql.Tx, query string, profileID int64) (map[int64]struct{}, error) {
	rows, err := tx.QueryContext(ctx, query, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	locked := make(map[int64]struct{})
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		locked[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return locked, nil
}

// SetActiveProfile makes one profile the global default (single-default invariant).
func (d *DB) SetActiveProfile(id int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE llm_profiles SET is_default=false WHERE is_default`); err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE llm_profiles SET is_default=true WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrLLMProfileNotFound
	}
	return tx.Commit()
}

// ---------- Agents / prompts ----------

type Agent struct {
	ID               int64  `json:"id"`
	Key              string `json:"key"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	Role             string `json:"role"`
	Builtin          bool   `json:"builtin"`
	Enabled          bool   `json:"enabled"`
	LLMProfileID     *int64 `json:"llm_profile_id"`    // 绑定的 LLM 配置;nil=跟随任务/会话 pin,再回退全局激活
	MaxTurns         int    `json:"max_turns"`         // 单次运行最大轮次;0=不限制
	RunSecs          int    `json:"run_seconds"`       // worker 单次运行墙钟上限(秒);0=不限制
	WebSearch        bool   `json:"web_search"`        // 是否启用网络搜索(受系统全局开关门控)
	InteractiveShell bool   `json:"interactive_shell"` // 是否启用交互式 shell(持久 PTY 会话工具族)
	WrapupPrompt     string `json:"wrapup_prompt"`     // 收尾提示词(超时/步数耗尽时的 settlement 提示);空=用代码内置默认
	WrapupMaxTurns   int    `json:"wrapup_max_turns"`  // 收尾阶段自身的轮数预算;0=用代码内置默认(按 agent)
	// 任务级超时收尾词(与 per-run 两套;仅 worker/planner 用);空/0=用代码内置默认。
	TaskTimeoutWrapupPrompt   string `json:"task_timeout_wrapup_prompt"`
	TaskTimeoutWrapupMaxTurns int    `json:"task_timeout_wrapup_max_turns"`
	// P3 触发后处理策略(仅自定义 agent 有意义):
	// TriggerRunMode  serial|parallel — 串行排队 / 每次触发各自并发一个会话
	// TriggerMergeMode by_task|all|none — 仅 serial 用:同任务合并 / 全部合并 / 不合并
	// TriggerMaxParallel — 仅 parallel 用的每 agent 并发上限;0=不限
	TriggerRunMode     string `json:"trigger_run_mode"`
	TriggerMergeMode   string `json:"trigger_merge_mode"`
	TriggerMaxParallel int    `json:"trigger_max_parallel"`
}

const agentCols = `id,key,name,COALESCE(description,''),role,builtin,enabled,COALESCE(max_turns,0),COALESCE(run_seconds,600),COALESCE(web_search,false),COALESCE(interactive_shell,false),COALESCE(wrapup_prompt,''),COALESCE(wrapup_max_turns,0),COALESCE(task_timeout_wrapup_prompt,''),COALESCE(task_timeout_wrapup_max_turns,0),COALESCE(trigger_run_mode,'serial'),COALESCE(trigger_merge_mode,'all'),COALESCE(trigger_max_parallel,5),llm_profile_id`

func scanAgent(sc interface{ Scan(...any) error }) (*Agent, error) {
	var a Agent
	var prof sql.NullInt64 // llm_profile_id 可空:未绑定时为 NULL
	err := sc.Scan(&a.ID, &a.Key, &a.Name, &a.Description, &a.Role, &a.Builtin, &a.Enabled, &a.MaxTurns, &a.RunSecs, &a.WebSearch, &a.InteractiveShell, &a.WrapupPrompt, &a.WrapupMaxTurns, &a.TaskTimeoutWrapupPrompt, &a.TaskTimeoutWrapupMaxTurns, &a.TriggerRunMode, &a.TriggerMergeMode, &a.TriggerMaxParallel, &prof)
	if err == nil && prof.Valid {
		v := prof.Int64
		a.LLMProfileID = &v
	}
	return &a, err
}

func (d *DB) ListAgents() ([]*Agent, error) {
	rows, err := d.Query(`SELECT ` + agentCols + ` FROM agents ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (d *DB) GetAgentByKey(key string) (*Agent, error) {
	a, err := scanAgent(d.QueryRow(`SELECT `+agentCols+` FROM agents WHERE key=$1`, key))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

// AgentBindingCounts returns per-agent binding counts in a few grouped queries
// (NO N+1): visible MCP servers and skills keyed by agent id, and bound tools
// keyed by agent key (tools.agents is a JSONB array of agent keys). Missing keys
// mean zero. Used to show "MCP N · Skill N · 工具 N" on the agent cards.
func (d *DB) AgentBindingCounts() (mcp map[int64]int, skill map[int64]int, tools map[string]int, err error) {
	mcp, skill, tools = map[int64]int{}, map[int64]int{}, map[string]int{}
	byID := func(q string, into map[int64]int) error {
		rows, e := d.Query(q)
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var n int
			if e := rows.Scan(&id, &n); e != nil {
				return e
			}
			into[id] = n
		}
		return rows.Err()
	}
	if err = byID(`SELECT agent_id, count(DISTINCT resource_id) FROM agent_visibility WHERE resource_kind='mcp' AND enabled GROUP BY agent_id`, mcp); err != nil {
		return
	}
	if err = byID(`SELECT agent_id, count(*) FROM agent_skill_visibility WHERE enabled GROUP BY agent_id`, skill); err != nil {
		return
	}
	rows, e := d.Query(`SELECT elem, count(*) FROM tools, jsonb_array_elements_text(agents) AS elem GROUP BY elem`)
	if e != nil {
		err = e
		return
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if e := rows.Scan(&k, &n); e != nil {
			err = e
			return
		}
		tools[k] = n
	}
	err = rows.Err()
	return
}

// CreateAgent inserts a custom (builtin=false) conversational agent with role
// 'assistant'. Returns the new row. Callers validate key/name upstream; the DB
// enforces key charset + uniqueness and the role check constraint.
func (d *DB) CreateAgent(key, name, description string) (*Agent, error) {
	a, err := scanAgent(d.QueryRow(`
INSERT INTO agents(key, name, description, role, builtin, enabled)
VALUES ($1, $2, NULLIF($3,''), 'assistant', false, true)
RETURNING `+agentCols, key, name, description))
	if err != nil {
		return nil, err
	}
	return a, nil
}

// UpdateAgentMeta updates a custom agent's display name + description. Built-in
// agents are left untouched (guarded by the caller / the builtin flag).
func (d *DB) UpdateAgentMeta(key, name, description string) error {
	_, err := d.Exec(`UPDATE agents SET name=$2, description=NULLIF($3,'') WHERE key=$1 AND builtin=false`, key, name, description)
	return err
}

// DeleteAgent removes a custom agent. Built-in agents are protected by the
// builtin=false guard. agent_prompts / agent_prompt_vars / visibility rows cascade
// via FK; tools.agents bindings for the key are cleaned by the caller.
func (d *DB) DeleteAgent(key string) error {
	_, err := d.Exec(`DELETE FROM agents WHERE key=$1 AND builtin=false`, key)
	return err
}

// SetAgentMaxTurns updates an agent's max_turns (0 = unlimited).
func (d *DB) SetAgentMaxTurns(key string, maxTurns int) error {
	if maxTurns < 0 {
		maxTurns = 0
	}
	_, err := d.Exec(`UPDATE agents SET max_turns=$1 WHERE key=$2`, maxTurns, key)
	return err
}

// SetAgentLLMProfile binds an agent to a specific LLM profile (id != nil), or clears
// the binding (id == nil) so the agent follows the task/conversation pin, else the
// global active profile. Precedence at runtime: agent binding → task/conv pin → active.
func (d *DB) SetAgentLLMProfile(key string, id *int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// DeleteProfile locks reference rows before the profile row. Keep the same
	// order here so a concurrent rebind cannot form a child/profile deadlock.
	var agentID int64
	if err := tx.QueryRow(`SELECT id FROM agents WHERE key=$1 FOR UPDATE`, key).Scan(&agentID); err != nil {
		if err == sql.ErrNoRows {
			// Preserve the previous UPDATE semantics: an unknown key is a no-op.
			return tx.Commit()
		}
		return err
	}
	if err := lockLLMProfileForReference(tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE agents SET llm_profile_id=$1 WHERE id=$2`, id, agentID); err != nil {
		return err
	}
	return tx.Commit()
}

// lockLLMProfileForReference makes the profile side of the shared lock-order
// protocol explicit. Callers must already own the referencing child row.
func lockLLMProfileForReference(tx *sql.Tx, profileID *int64) error {
	if profileID == nil {
		return nil
	}
	var lockedID int64
	if err := tx.QueryRow(`SELECT id FROM llm_profiles WHERE id=$1 FOR KEY SHARE`, *profileID).Scan(&lockedID); err != nil {
		if err == sql.ErrNoRows {
			return ErrLLMProfileNotFound
		}
		return err
	}
	return nil
}

// SetAgentWebSearch toggles whether an agent uses network search (still gated by
// the global web-search master switch + backend/key config).
func (d *DB) SetAgentWebSearch(key string, on bool) error {
	_, err := d.Exec(`UPDATE agents SET web_search=$1 WHERE key=$2`, on, key)
	return err
}

// SetAgentInteractiveShell toggles whether an agent gets the interactive shell
// (持久 PTY 会话) tool family + Bash 提示词联动(见 docs/README.md「交互式 shell」).
func (d *DB) SetAgentInteractiveShell(key string, on bool) error {
	_, err := d.Exec(`UPDATE agents SET interactive_shell=$1 WHERE key=$2`, on, key)
	return err
}

// SetAgentWrapupPrompt stores an agent's wrap-up (settlement) prompt. Empty string
// means "use the code built-in default" — resolved at runtime by resolveWrapup.
func (d *DB) SetAgentWrapupPrompt(key, prompt string) error {
	_, err := d.Exec(`UPDATE agents SET wrapup_prompt=$1 WHERE key=$2`, prompt, key)
	return err
}

// SetAgentWrapupMaxTurns stores the wrap-up phase's own turn budget. 0 means "use
// the code built-in default" — resolved at runtime by resolveWrapupTurns.
func (d *DB) SetAgentWrapupMaxTurns(key string, n int) error {
	_, err := d.Exec(`UPDATE agents SET wrapup_max_turns=$1 WHERE key=$2`, n, key)
	return err
}

// SetAgentTaskTimeoutWrapup stores an agent's task-timeout wrap-up prompt (empty =
// use code built-in default; only worker/planner have one) and its turn budget
// (0 = default). Resolved at runtime by resolveTaskTimeoutWrapup / …Turns.
func (d *DB) SetAgentTaskTimeoutWrapup(key, prompt string, maxTurns int) error {
	_, err := d.Exec(`UPDATE agents SET task_timeout_wrapup_prompt=$1, task_timeout_wrapup_max_turns=$2 WHERE key=$3`, prompt, maxTurns, key)
	return err
}

// SetAgentRunSeconds updates an agent's run_seconds wall-clock budget (0 = unlimited).
func (d *DB) SetAgentRunSeconds(key string, runSecs int) error {
	if runSecs < 0 {
		runSecs = 0
	}
	_, err := d.Exec(`UPDATE agents SET run_seconds=$1 WHERE key=$2`, runSecs, key)
	return err
}

// SetAgentTriggerBehavior stores an agent's P3 trigger post-processing策略:
// runMode(serial|parallel) / mergeMode(by_task|all|none) / maxParallel(parallel 用,0=不限)。
// 枚举做白名单校验,非法值回落默认,避免脏数据把调度 pump 带偏。
func (d *DB) SetAgentTriggerBehavior(key, runMode, mergeMode string, maxParallel int) error {
	switch runMode {
	case "serial", "parallel":
	default:
		runMode = "serial"
	}
	switch mergeMode {
	case "by_task", "all", "none":
	default:
		mergeMode = "by_task"
	}
	if maxParallel < 0 {
		maxParallel = 0
	}
	_, err := d.Exec(`UPDATE agents SET trigger_run_mode=$1, trigger_merge_mode=$2, trigger_max_parallel=$3 WHERE key=$4`,
		runMode, mergeMode, maxParallel, key)
	return err
}

type PromptVar struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Example     string `json:"example"`
	Source      string `json:"source"`
}

func (d *DB) PromptVars(agentID int64) ([]PromptVar, error) {
	rows, err := d.Query(`SELECT var_name,COALESCE(description,''),COALESCE(example,''),source FROM agent_prompt_vars WHERE agent_id=$1 ORDER BY var_name`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PromptVar{}
	for rows.Next() {
		var v PromptVar
		if err := rows.Scan(&v.Name, &v.Description, &v.Example, &v.Source); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// CurrentPrompt returns the agent's active template text ("" if none set yet).
func (d *DB) CurrentPrompt(agentID int64) (string, error) {
	var tmpl sql.NullString
	err := d.QueryRow(`SELECT p.template_text FROM agents a JOIN agent_prompts p ON p.id=a.current_prompt_id WHERE a.id=$1`, agentID).Scan(&tmpl)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return tmpl.String, err
}

// SeedPromptIfEmpty writes the code-default template as the agent's first prompt
// version ONLY when it has none yet (current_prompt_id IS NULL). Mirrors
// SeedTool's first-insert-only philosophy: a user's edited prompt is never
// clobbered on restart. Idempotent — a no-op once any version exists.
func (d *DB) SeedPromptIfEmpty(agentID int64, tmpl string) error {
	var cur sql.NullInt64
	if err := d.QueryRow(`SELECT current_prompt_id FROM agents WHERE id=$1`, agentID).Scan(&cur); err != nil {
		return err
	}
	if cur.Valid {
		return nil // already seeded or user-edited → leave it
	}
	_, err := d.SavePrompt(agentID, tmpl, "内置默认", "system")
	return err
}

// ResetPromptToDefault appends the code-default template as a new version and
// points current at it — the explicit "恢复为内置默认" action.
// ResetPromptToDefault rewrites the current prompt body to the given template.
// It refuses to touch a user-owned body: the legacy reseed migrations call it
// unconditionally, and a user who edited e.g. the goals prompt must not have
// their text replaced on the next startup. Returns (0, nil) when the body is
// user-owned (no version written).
func (d *DB) ResetPromptToDefault(agentID int64, tmpl string) (int, error) {
	if origin, err := d.CurrentPromptOrigin(agentID); err == nil && origin != "system" {
		return 0, nil
	}
	return d.SavePrompt(agentID, tmpl, "恢复为内置默认", "system")
}

// SavePrompt appends a new version and points current_prompt_id at it.
// CurrentPromptAppend 返回当前版本的追加段（没有则空串）。
func (d *DB) CurrentPromptAppend(agentID int64) (string, error) {
	var txt sql.NullString
	err := d.QueryRow(`SELECT p.append_text FROM agents a JOIN agent_prompts p ON p.id=a.current_prompt_id WHERE a.id=$1`, agentID).Scan(&txt)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return txt.String, err
}

// CurrentPromptOrigin returns the current prompt version's ownership:
// "system" (follows the code default; startup reconciliation may upgrade it)
// or "user" (custom text; never overwritten by startup reconciliation).
func (d *DB) CurrentPromptOrigin(agentID int64) (string, error) {
	var origin sql.NullString
	err := d.QueryRow(`SELECT p.origin FROM agents a JOIN agent_prompts p ON p.id=a.current_prompt_id WHERE a.id=$1`, agentID).Scan(&origin)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if !origin.Valid || origin.String == "" {
		return "user", err
	}
	return origin.String, err
}

// SavePrompt 保存一版提示词（无追加段），等价于 SavePromptWithAppend(..., "", ...)。
func (d *DB) SavePrompt(agentID int64, template, note, by string) (int, error) {
	return d.SavePromptWithAppend(agentID, template, "", note, by)
}

func (d *DB) SavePromptWithAppend(agentID int64, template, appendText, note, by string) (int, error) {
	origin := "user"
	if by == "system" {
		origin = "system"
	}
	return d.SavePromptWithAppendOrigin(agentID, template, appendText, note, by, origin)
}

// SavePromptWithAppendOrigin writes a prompt version with an explicit ownership
// marker. origin="system" means the body follows the code default and may be
// reconciled on startup; origin="user" means it is custom and must be preserved.
// An empty template with origin="system" is the append-only form (use the
// built-in body, add only append_text) and is deliberately kept empty.
func (d *DB) SavePromptWithAppendOrigin(agentID int64, template, appendText, note, by, origin string) (int, error) {
	if origin != "system" {
		origin = "user"
	}
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var ver int
	if err := tx.QueryRow(`SELECT COALESCE(max(version),0)+1 FROM agent_prompts WHERE agent_id=$1`, agentID).Scan(&ver); err != nil {
		return 0, err
	}
	var pid int64
	if err := tx.QueryRow(`INSERT INTO agent_prompts(agent_id,version,template_text,append_text,note,updated_by,origin) VALUES ($1,$2,$3,NULLIF($4,''),NULLIF($5,''),NULLIF($6,''),$7) RETURNING id`,
		agentID, ver, template, appendText, note, by, origin).Scan(&pid); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`UPDATE agents SET current_prompt_id=$1 WHERE id=$2`, pid, agentID); err != nil {
		return 0, err
	}
	return ver, tx.Commit()
}

type PromptVersion struct {
	Version   int       `json:"version"`
	Template  string    `json:"template_text"`
	Append    string    `json:"append_text,omitempty"`
	Origin    string    `json:"origin"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"ts"`
}

func (d *DB) ListPromptVersions(agentID int64) ([]PromptVersion, error) {
	rows, err := d.Query(`SELECT version,template_text,COALESCE(append_text,''),COALESCE(origin,'user'),COALESCE(note,''),created_at FROM agent_prompts WHERE agent_id=$1 ORDER BY version DESC`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PromptVersion{}
	for rows.Next() {
		var v PromptVersion
		if err := rows.Scan(&v.Version, &v.Template, &v.Append, &v.Origin, &v.Note, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ---------- MCP servers ----------

type MCPServer struct {
	ID        int64           `json:"id"`
	Name      string          `json:"name"`
	Transport string          `json:"transport"`
	Command   string          `json:"command,omitempty"`
	Args      json.RawMessage `json:"args"`
	Env       json.RawMessage `json:"env"`
	URL       string          `json:"url,omitempty"`
	Enabled   bool            `json:"enabled"`
	Insecure  bool            `json:"insecure"`        // http: skip TLS cert verification (self-signed servers, issue #108)
	Tools     []string        `json:"tools,omitempty"` // cached tool names (mcp_tools_cache)
	// ToolsDisabled: 缓存里被工具级开关关掉的数量（工具仍然照常缓存，只是不注入任何 Agent）。
	ToolsDisabled int `json:"tools_disabled"`
}

func (d *DB) ListMCP() ([]*MCPServer, error) {
	rows, err := d.Query(`SELECT id,name,transport,COALESCE(command,''),args,env,COALESCE(url,''),enabled,insecure FROM mcp_servers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var out []*MCPServer
	for rows.Next() {
		var m MCPServer
		var args, env []byte
		if err := rows.Scan(&m.ID, &m.Name, &m.Transport, &m.Command, &args, &env, &m.URL, &m.Enabled, &m.Insecure); err != nil {
			rows.Close()
			return nil, err
		}
		m.Args, m.Env = json.RawMessage(args), json.RawMessage(env)
		out = append(out, &m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close() // free the connection before the per-server tool-cache queries below
	// Attach each server's cached tool names (best-effort; empty until discovered).
	for _, m := range out {
		m.Tools, m.ToolsDisabled, _ = d.MCPToolSummary(m.ID)
	}
	return out, nil
}

// MCPByID returns one MCP server row (nil when absent). Used by the save path to
// restore masked secrets: the UI echoes a mask, and the mask must resolve back to
// the stored value rather than overwrite it.
func (d *DB) MCPByID(id int64) (*MCPServer, error) {
	var m MCPServer
	var args, env []byte
	err := d.QueryRow(`SELECT id,name,transport,COALESCE(command,''),args,env,COALESCE(url,''),enabled,insecure
FROM mcp_servers WHERE id=$1`, id).
		Scan(&m.ID, &m.Name, &m.Transport, &m.Command, &args, &env, &m.URL, &m.Enabled, &m.Insecure)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m.Args, m.Env = json.RawMessage(args), json.RawMessage(env)
	return &m, nil
}

// MCPToolSummary returns the cached tool names for a server (empty until discovered)
// plus how many of them are switched off (工具级开关；关掉的仍留在缓存里，只是不注入)。
func (d *DB) MCPToolSummary(serverID int64) (names []string, disabled int, err error) {
	rows, err := d.Query(`SELECT tool_name, enabled FROM mcp_tools_cache WHERE server_id=$1 ORDER BY tool_name`, serverID)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		var on bool
		if err := rows.Scan(&n, &on); err != nil {
			return nil, 0, err
		}
		names = append(names, n)
		if !on {
			disabled++
		}
	}
	return names, disabled, rows.Err()
}

// MCPDisabledTools returns the set of tool names switched off for a server. The agent
// tool wiring (server/assembly.go) uses it to keep those tools out of every Agent's
// tool surface — the switch is global, so one filter covers both the directly-visible
// (global block) and the skill-gated (unlock-on-load) paths.
func (d *DB) MCPDisabledTools(serverID int64) (map[string]bool, error) {
	rows, err := d.Query(`SELECT tool_name FROM mcp_tools_cache WHERE server_id=$1 AND NOT enabled`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, rows.Err()
}

// ErrMCPToolNotFound：要开关的工具不在该 server 的缓存里（名字拼错 / 缓存过期）。
var ErrMCPToolNotFound = errors.New("工具不在缓存里（先刷新工具列表再改）")

// SetMCPToolEnabled flips the per-tool switch of one cached tool. The row must exist
// (the cache is the source of truth for which tools a server has) — an unknown name is
// an error, not a silent no-op, so the API can answer 404 instead of pretending.
func (d *DB) SetMCPToolEnabled(serverID int64, name string, enabled bool) error {
	res, err := d.Exec(`UPDATE mcp_tools_cache SET enabled=$3 WHERE server_id=$1 AND tool_name=$2`, serverID, name, enabled)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", ErrMCPToolNotFound, name)
	}
	return nil
}

// MCPTool is one cached tool of an MCP server (name + description + switch + input schema).
type MCPTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Enabled     bool            `json:"enabled"`          // 工具级开关：false = 不注入任何 Agent
	Schema      json.RawMessage `json:"schema,omitempty"` // 发现时抓到的 inputSchema（给 UI 展开参数表）
}

// MCPToolsDetailed returns the cached tools (name + description + switch + schema).
func (d *DB) MCPToolsDetailed(serverID int64) ([]MCPTool, error) {
	rows, err := d.Query(`SELECT tool_name, COALESCE(description,''), enabled, COALESCE(schema,'null'::jsonb) FROM mcp_tools_cache WHERE server_id=$1 ORDER BY tool_name`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPTool
	for rows.Next() {
		var t MCPTool
		var schema []byte
		if err := rows.Scan(&t.Name, &t.Description, &t.Enabled, &schema); err != nil {
			return nil, err
		}
		if string(schema) != "null" {
			t.Schema = json.RawMessage(schema)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SaveMCPTools replaces the cached tool list for a server (called after discovery).
// 人的工具级开关必须活过重发现：这里先记下关掉的名字，重建缓存时按名字写回 false
// （否则每次刷新 / 启动自动发现都会把开关悄悄翻回默认——那才是这个开关最危险的失效）。
// 名字不在新列表里 = 工具已从 server 上消失，开关随之作废；新出现的工具默认启用。
func (d *DB) SaveMCPTools(serverID int64, tools []MCPTool) error {
	return d.saveMCPTools(serverID, nil, tools)
}

// SaveDiscoveredMCPTools rejects responses from a connection superseded by an
// endpoint edit while discovery was in progress.
func (d *DB) SaveDiscoveredMCPTools(m *MCPServer, tools []MCPTool) error {
	return d.saveMCPTools(m.ID, m, tools)
}
func (d *DB) saveMCPTools(serverID int64, expected *MCPServer, tools []MCPTool) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var locked int64
	if expected != nil {
		args, env := string(expected.Args), string(expected.Env)
		if args == "" {
			args = "[]"
		}
		if env == "" {
			env = "{}"
		}
		err = tx.QueryRow(`SELECT id FROM mcp_servers WHERE id=$1 AND name=$2 AND transport=$3 AND coalesce(command,'')=$4
 AND args=$5::jsonb AND env=$6::jsonb AND coalesce(url,'')=$7 AND insecure=$8 AND enabled=$9 FOR UPDATE`,
			serverID, expected.Name, expected.Transport, expected.Command, args, env, expected.URL, expected.Insecure, expected.Enabled).Scan(&locked)
		if err == sql.ErrNoRows {
			return errors.New("MCP 配置已变化，请重新刷新")
		}
	} else {
		err = tx.QueryRow(`SELECT id FROM mcp_servers WHERE id=$1 FOR UPDATE`, serverID).Scan(&locked)
	}
	if err != nil {
		return err
	}
	if tools == nil {
		tools = []MCPTool{}
	}
	data, err := json.Marshal(tools)
	if err != nil {
		return err
	}
	// Diff the catalogs in the same transaction as their replacement. JSONB
	// comparison ignores object key order and keeps schema changes distinct.
	_, err = tx.Exec(`WITH previous AS (
 SELECT tool_name AS name,description,schema FROM mcp_tools_cache WHERE server_id=$1
), incoming AS (
 SELECT name,description,schema FROM jsonb_to_recordset($2::jsonb) AS t(name text,description text,schema jsonb)
), delta AS (
 SELECT coalesce(p.name,i.name) AS name,p.name IS NULL AS added,i.name IS NULL AS removed,
 p.name IS NOT NULL AND i.name IS NOT NULL AND p.description IS DISTINCT FROM i.description AS description,
 p.name IS NOT NULL AND i.name IS NOT NULL AND coalesce(p.schema,'null'::jsonb) IS DISTINCT FROM coalesce(i.schema,'null'::jsonb) AS schema
 FROM previous p FULL JOIN incoming i USING(name)
), changes AS (
 SELECT jsonb_agg(to_jsonb(delta) ORDER BY name) AS items FROM delta WHERE added OR removed OR description OR schema
)
UPDATE mcp_discovery_baselines SET last_change=jsonb_build_object('at',now(),'items',changes.items)
FROM changes WHERE server_id=$1 AND changes.items IS NOT NULL`, serverID, string(data))
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO mcp_discovery_baselines(server_id) VALUES($1) ON CONFLICT DO NOTHING`, serverID); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM mcp_tools_cache WHERE server_id=$1 AND tool_name NOT IN
(SELECT value->>'name' FROM jsonb_array_elements($2::jsonb))`, serverID, string(data)); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO mcp_tools_cache(server_id,tool_name,description,enabled,schema)
SELECT $1,name,description,true,coalesce(schema,'null'::jsonb) FROM jsonb_to_recordset($2::jsonb) t(name text,description text,schema jsonb)
ON CONFLICT (server_id,tool_name) DO UPDATE SET description=EXCLUDED.description,schema=EXCLUDED.schema`, serverID, string(data))
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ClearMCPTools removes all cached tools for a server (e.g. after endpoint or command edits).
func (d *DB) ClearMCPTools(serverID int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`SELECT id FROM mcp_servers WHERE id=$1 FOR UPDATE`, serverID); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM mcp_discovery_baselines WHERE server_id=$1`, serverID); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM mcp_tools_cache WHERE server_id=$1`, serverID); err != nil {
		return err
	}
	return tx.Commit()
}

// RenameMCPToolsPrefix rewrites cached mcp__<old>__<tool> rows after a server rename
// while preserving per-tool enabled toggles.
func (d *DB) RenameMCPToolsPrefix(serverID int64, oldName, newName string) error {
	if oldName == "" || newName == "" || oldName == newName {
		return nil
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT tool_name, COALESCE(description,''), enabled, COALESCE(schema,'null'::jsonb) FROM mcp_tools_cache WHERE server_id=$1 ORDER BY tool_name`, serverID)
	if err != nil {
		return err
	}
	var current []MCPTool
	for rows.Next() {
		var t MCPTool
		var schema []byte
		if err := rows.Scan(&t.Name, &t.Description, &t.Enabled, &schema); err != nil {
			rows.Close()
			return err
		}
		if string(schema) != "null" {
			t.Schema = json.RawMessage(schema)
		}
		current = append(current, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(current) == 0 {
		return tx.Commit()
	}
	oldPrefix := "mcp__" + oldName + "__"
	newPrefix := "mcp__" + newName + "__"
	if _, err := tx.Exec(`DELETE FROM mcp_tools_cache WHERE server_id=$1`, serverID); err != nil {
		return err
	}
	for _, t := range current {
		name := t.Name
		if strings.HasPrefix(name, oldPrefix) {
			name = newPrefix + strings.TrimPrefix(name, oldPrefix)
		}
		schema := string(t.Schema)
		if schema == "" {
			schema = "null"
		}
		if _, err := tx.Exec(`INSERT INTO mcp_tools_cache(server_id, tool_name, description, enabled, schema) VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (server_id, tool_name) DO UPDATE SET description=EXCLUDED.description, enabled=EXCLUDED.enabled, schema=EXCLUDED.schema`,
			serverID, name, t.Description, t.Enabled, schema); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) SaveMCP(m *MCPServer) (int64, error) {
	args, env := string(m.Args), string(m.Env)
	if args == "" {
		args = "[]"
	}
	if env == "" {
		env = "{}"
	}
	if m.ID == 0 {
		var id int64
		err := d.QueryRow(`INSERT INTO mcp_servers(name,transport,command,args,env,url,enabled,insecure) VALUES ($1,$2,NULLIF($3,''),$4,$5,NULLIF($6,''),$7,$8) RETURNING id`,
			m.Name, m.Transport, m.Command, args, env, m.URL, m.Enabled, m.Insecure).Scan(&id)
		return id, err
	}
	_, err := d.Exec(`UPDATE mcp_servers SET name=$1,transport=$2,command=NULLIF($3,''),args=$4,env=$5,url=NULLIF($6,''),enabled=$7,insecure=$8 WHERE id=$9`,
		m.Name, m.Transport, m.Command, args, env, m.URL, m.Enabled, m.Insecure, m.ID)
	return m.ID, err
}

func (d *DB) DeleteMCP(id int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM agent_visibility WHERE resource_kind='mcp' AND resource_id=$1`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM mcp_servers WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ---------- Skill visibility (agent × skill_name) ----------

// AgentSkillNames returns the skill directory names visible to an agent.
func (d *DB) AgentSkillNames(agentID int64) ([]string, error) {
	rows, err := d.Query(`SELECT skill_name FROM agent_skill_visibility WHERE agent_id=$1 AND enabled ORDER BY skill_name`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// SkillAgents returns the agent IDs that can see a skill.
func (d *DB) SkillAgents(skillName string) ([]int64, error) {
	rows, err := d.Query(`SELECT agent_id FROM agent_skill_visibility WHERE skill_name=$1 AND enabled`, skillName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// MaxAlwaysSkills caps the 常驻 (always-injected) skills per agent. Constant skills
// are inlined into every request's stable system prefix (分层注入的常量层), so the set
// must stay small enough to keep attention and cost in check — strix 同款 ≤5 预算。
const MaxAlwaysSkills = 5

// SkillBinding is one (agent, skill) row: visible, and optionally 常驻 (its full
// instructions ride in the agent's stable system prefix on every request).
type SkillBinding struct {
	Name   string `json:"name"`
	Always bool   `json:"always"`
}

// AgentAlwaysSkillNames returns the 常驻 skill directory names of an agent
// (visible AND always), in stable name order.
func (d *DB) AgentAlwaysSkillNames(agentID int64) ([]string, error) {
	rows, err := d.Query(`SELECT skill_name FROM agent_skill_visibility WHERE agent_id=$1 AND enabled AND always ORDER BY skill_name`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// SetAgentSkillBindings replaces all skill visibility for an agent in one
// transaction, carrying the 常驻 flags. At most MaxAlwaysSkills bindings may be
// 常驻 — the cap is enforced here so every entry point (web/api) shares it.
func (d *DB) SetAgentSkillBindings(agentID int64, bindings []SkillBinding) error {
	always := 0
	for _, b := range bindings {
		if b.Always {
			always++
		}
	}
	if always > MaxAlwaysSkills {
		return fmt.Errorf("常驻技能最多 %d 条（当前 %d 条）：常驻技能会整段注入每次请求的 system 前缀，超量会稀释注意力并推高成本", MaxAlwaysSkills, always)
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM agent_skill_visibility WHERE agent_id=$1`, agentID); err != nil {
		return err
	}
	for _, b := range bindings {
		if _, err := tx.Exec(`INSERT INTO agent_skill_visibility(agent_id,skill_name,enabled,always) VALUES ($1,$2,true,$3)
ON CONFLICT (agent_id,skill_name) DO UPDATE SET enabled=true, always=EXCLUDED.always`, agentID, b.Name, b.Always); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetAgentSkillVisibility replaces all skill visibility for an agent (no 常驻 flags).
func (d *DB) SetAgentSkillVisibility(agentID int64, names []string) error {
	bindings := make([]SkillBinding, 0, len(names))
	for _, name := range names {
		bindings = append(bindings, SkillBinding{Name: name})
	}
	return d.SetAgentSkillBindings(agentID, bindings)
}

// ToggleSkillVisibility sets one (agent, skill_name) visibility on/off.
func (d *DB) ToggleSkillVisibility(agentID int64, skillName string, on bool) error {
	if on {
		_, err := d.Exec(`INSERT INTO agent_skill_visibility(agent_id,skill_name,enabled) VALUES ($1,$2,true)
ON CONFLICT (agent_id,skill_name) DO UPDATE SET enabled=true`, agentID, skillName)
		return err
	}
	_, err := d.Exec(`DELETE FROM agent_skill_visibility WHERE agent_id=$1 AND skill_name=$2`, agentID, skillName)
	return err
}

// DeleteSkillVisibility removes all visibility rows for a skill (called on skill delete).
func (d *DB) DeleteSkillVisibility(skillName string) error {
	_, err := d.Exec(`DELETE FROM agent_skill_visibility WHERE skill_name=$1`, skillName)
	return err
}

// ---------- Visibility (agent × mcp) ----------

// AgentVisible returns the resource ids of a kind visible to an agent.
func (d *DB) AgentVisible(agentID int64, kind string) ([]int64, error) {
	rows, err := d.Query(`SELECT resource_id FROM agent_visibility WHERE agent_id=$1 AND resource_kind=$2 AND enabled`, agentID, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ResourceAgents returns the agent ids that can see a resource.
func (d *DB) ResourceAgents(kind string, resourceID int64) ([]int64, error) {
	rows, err := d.Query(`SELECT agent_id FROM agent_visibility WHERE resource_kind=$1 AND resource_id=$2 AND enabled`, kind, resourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SetAgentVisibilityKind replaces the full set of visible resources of a kind for
// an agent (agent-side bulk write). Bidirectional with the resource-side view —
// both read/write the same agent_visibility rows.
func (d *DB) SetAgentVisibilityKind(agentID int64, kind string, resourceIDs []int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM agent_visibility WHERE agent_id=$1 AND resource_kind=$2`, agentID, kind); err != nil {
		return err
	}
	for _, rid := range resourceIDs {
		if _, err := tx.Exec(`INSERT INTO agent_visibility(agent_id,resource_kind,resource_id,enabled) VALUES ($1,$2,$3,true)
ON CONFLICT (agent_id,resource_kind,resource_id,mcp_tool_name) DO UPDATE SET enabled=true`, agentID, kind, rid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ToggleVisibility sets one (agent, kind, resource) visibility on/off (idempotent).
func (d *DB) ToggleVisibility(agentID int64, kind string, resourceID int64, on bool) error {
	if on {
		_, err := d.Exec(`INSERT INTO agent_visibility(agent_id,resource_kind,resource_id,enabled) VALUES ($1,$2,$3,true)
ON CONFLICT (agent_id,resource_kind,resource_id,mcp_tool_name) DO UPDATE SET enabled=true`, agentID, kind, resourceID)
		return err
	}
	_, err := d.Exec(`DELETE FROM agent_visibility WHERE agent_id=$1 AND resource_kind=$2 AND resource_id=$3`, agentID, kind, resourceID)
	return err
}

func (d *DB) MCPDiscoveryChange(id int64) (json.RawMessage, error) {
	var raw []byte
	err := d.QueryRow(`SELECT last_change FROM mcp_discovery_baselines WHERE server_id=$1`, id).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return raw, err
}

package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// 指纹打法库（attack_playbooks）：跨任务、跨客户复用的「目标指纹 → 攻击手法」卡片。
//
// 与 company_knowledge 的分工：
//   - company_knowledge 是**某家客户**的长期结论（人工 promote，只读背景）；
//   - 本表是**全局**打法库，靠指纹匹配（技术栈 / favicon / 服务端口 / 页面标题），
//     由「打穿后自动沉淀」写入，带使用/成功/失败计数，越用越准。
//
// 指纹不是"身份"而是"相似性"：匹配是启发式打分，宁可少命中，也不要把无关目标
// 的打法硬套上去——误导一个正在动手的 worker 比不提示更危险。

// PlaybookFingerprint 是匹配用的目标指纹。所有字段都来自资产库的真实记录，
// 不由模型拍脑袋填写（record_playbook 会用 asset_ids 从库里补齐/覆盖）。
type PlaybookFingerprint struct {
	// Technologies 是 Wappalyzer 风格的识别结果，归一为小写、去重、排序。
	Technologies []string `json:"technologies,omitempty"`
	// FaviconMMH3 是 favicon 的 MMH3 哈希（最强信号：同一套应用/主题通常一致）。
	FaviconMMH3 string `json:"favicon_mmh3,omitempty"`
	// ServiceName / Port 描述服务（http/https/ssh/… 与端口）。
	ServiceName string `json:"service_name,omitempty"`
	Port        int    `json:"port,omitempty"`
	// PageTitle 是页面标题（弱信号，只做加分）。
	PageTitle string `json:"page_title,omitempty"`
}

// Normalize 归一指纹：技术小写去重排序、服务名小写、字段去空白。归一后才可哈希，
// 否则 "WordPress, PHP" 与 "php,wordpress " 会被当成两张卡。
func (fp PlaybookFingerprint) Normalize() PlaybookFingerprint {
	seen := map[string]bool{}
	techs := make([]string, 0, len(fp.Technologies))
	for _, t := range fp.Technologies {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		techs = append(techs, t)
	}
	sort.Strings(techs)
	return PlaybookFingerprint{
		Technologies: techs,
		FaviconMMH3:  strings.TrimSpace(fp.FaviconMMH3),
		ServiceName:  strings.ToLower(strings.TrimSpace(fp.ServiceName)),
		Port:         fp.Port,
		PageTitle:    strings.TrimSpace(fp.PageTitle),
	}
}

// Key 返回归一化指纹的 sha256（固定字段顺序由结构体保证）。
func (fp PlaybookFingerprint) Key() string {
	n := fp.Normalize()
	raw, _ := json.Marshal(n)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Playbook 是一张打法卡片。
type Playbook struct {
	ID             int64               `json:"id"`
	Fingerprint    PlaybookFingerprint `json:"fingerprint"`
	FingerprintKey string              `json:"fingerprint_key"`
	TechniqueKey   string              `json:"technique_key"`
	Title          string              `json:"title"`
	Summary        string              `json:"summary"`
	Steps          string              `json:"steps"`    // Markdown：完整打法
	Evidence       string              `json:"evidence"` // 原始命令/请求/回显
	Confidence     string              `json:"confidence"`
	// CardKind: exploit=完整利用链；technique=过程技巧（绕过/验证片段，不要求打穿目标）
	CardKind string `json:"card_kind,omitempty"`
	// Barriers 是 technique 卡的障碍标签（waf/cdn/captcha/rate_limit/auth/tls/other 等）
	Barriers         []string   `json:"barriers,omitempty"`
	SourceTaskID     string     `json:"source_task_id,omitempty"`
	SourceNodeID     int64      `json:"source_node_id,omitempty"`
	SourceCompany    string     `json:"source_company,omitempty"`
	Status           string     `json:"status"`
	DeprecatedReason string     `json:"deprecated_reason,omitempty"`
	Revision         int        `json:"revision"`
	Uses             int        `json:"uses"`
	Successes        int        `json:"successes"`
	Failures         int        `json:"failures"`
	LastOutcome      string     `json:"last_outcome,omitempty"`
	LastNote         string     `json:"last_note,omitempty"`
	LastUsedAt       *time.Time `json:"last_used_at,omitempty"`
	LastVerifiedAt   *time.Time `json:"last_verified_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// PlaybookMatch 是一条带匹配分的卡片。
type PlaybookMatch struct {
	Playbook
	Score int `json:"score"`
}

// PlaybookCandidate 是任务级匹配结果：除卡片本身外，还带本任务范围内命中的
// 资产 id（按单资产匹配分排序，最多保留最强的若干个）和主资产标签，用于自动
// 创建「按命中打法快速验证」意图时锚定具体资产。
type PlaybookCandidate struct {
	PlaybookMatch
	AssetIDs     []int64 `json:"asset_ids,omitempty"`
	PrimaryAsset string  `json:"primary_asset,omitempty"`
}

const (
	PlaybookStatusActive     = "active"
	PlaybookStatusDeprecated = "deprecated"
)

// PlaybookOutcomes 是 feedback 的封闭词表。
var PlaybookOutcomes = []string{"worked", "failed", "inconclusive", "not_applicable"}

const (
	PlaybookCardExploit   = "exploit"   // 完整利用链 / 已验证打法
	PlaybookCardTechnique = "technique" // 过程技巧（绕过 CDN/WAF/人机验证/限速等，不要求打穿）
)

var playbookCardKinds = map[string]bool{PlaybookCardExploit: true, PlaybookCardTechnique: true}

// ParsePlaybookCardKind 解析并校验卡片类型；空值默认 exploit，非法值报错。
func ParsePlaybookCardKind(s string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(s))
	if v == "" {
		return PlaybookCardExploit, nil
	}
	switch v {
	case PlaybookCardExploit, "exploit_chain", "full":
		return PlaybookCardExploit, nil
	case PlaybookCardTechnique, "trick", "bypass":
		return PlaybookCardTechnique, nil
	}
	return "", fmt.Errorf("card_kind 必须是 exploit 或 technique（收到 %q）", s)
}

// NormalizePlaybookCardKind 归一卡片类型：空/非法按 exploit（DB 兼容默认）。
func NormalizePlaybookCardKind(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case PlaybookCardTechnique, "trick", "bypass":
		return PlaybookCardTechnique
	default:
		return PlaybookCardExploit
	}
}

var playbookBarrierAliases = map[string]string{
	"waf": "waf", "防火墙": "waf", "web应用防火墙": "waf",
	"cdn":     "cdn",
	"captcha": "captcha", "人机验证": "captcha", "验证码": "captcha", "人机校验": "captcha",
	"challenge": "captcha", "turnstile": "captcha", "hcaptcha": "captcha", "recaptcha": "captcha",
	"rate_limit": "rate_limit", "rate-limit": "rate_limit", "ratelimit": "rate_limit",
	"限速": "rate_limit", "限流": "rate_limit", "429": "rate_limit",
	"auth": "auth", "login": "auth", "登录墙": "auth", "鉴权": "auth", "认证": "auth", "login_wall": "auth",
	"tls": "tls", "ssl": "tls", "ja3": "tls", "tls_fingerprint": "tls",
	"dns": "dns", "geo": "geo", "other": "other", "其他": "other", "其它": "other",
}

// NormalizePlaybookBarrier 归一单个障碍标签：小写、常见同义词归一、非法字符转 '-'。
func NormalizePlaybookBarrier(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if v, ok := playbookBarrierAliases[s]; ok {
		return v
	}
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r >= 0x4e00 && r <= 0x9fff:
			b.WriteRune(r)
			lastDash = false
		case r == '_' || r == '-' || r == '.' || r == ' ':
			if !lastDash && b.Len() > 0 {
				b.WriteByte('_')
				lastDash = true
			}
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('_')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "_-.")
	if out == "" {
		return "other"
	}
	if _, ok := playbookBarrierAliases[out]; ok {
		return playbookBarrierAliases[out]
	}
	if len([]rune(out)) > 40 {
		out = string([]rune(out)[:40])
	}
	return out
}

// NormalizePlaybookBarriers 去空/去重/排序并限制数量（最多 12 个）；空输入返回空切片。
func NormalizePlaybookBarriers(list []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, raw := range list {
		v := NormalizePlaybookBarrier(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
		if len(out) >= 12 {
			break
		}
	}
	sort.Strings(out)
	return out
}

func preparePlaybookKindBarriers(p *Playbook) (string, []string, error) {
	kind, err := ParsePlaybookCardKind(p.CardKind)
	if err != nil {
		return "", nil, err
	}
	barriers := NormalizePlaybookBarriers(p.Barriers)
	if kind == PlaybookCardTechnique && len(barriers) == 0 {
		return "", nil, fmt.Errorf("card_kind=technique 至少给一个 barrier（如 waf/cdn/captcha/rate_limit/auth/tls/other）")
	}
	return kind, barriers, nil
}

func marshalPlaybookBarriers(barriers []string) string {
	if barriers == nil {
		barriers = []string{}
	}
	raw, _ := json.Marshal(barriers)
	return string(raw)
}

func unmarshalPlaybookBarriers(raw []byte) []string {
	out := []string{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func normalizePlaybookStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case PlaybookStatusActive:
		return PlaybookStatusActive
	case PlaybookStatusDeprecated:
		return PlaybookStatusDeprecated
	}
	return ""
}

// NormalizeTechniqueKey 把手法名归一成稳定 slug：小写、非字母数字/中文→'-'、压缩连字符。
// 留空时调用方用 title 兜底。
func NormalizeTechniqueKey(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r >= 0x4e00 && r <= 0x9fff:
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_' || r == '.':
			if !lastDash {
				b.WriteRune(r)
				lastDash = true
			}
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-_.")
	if len([]rune(out)) > 80 {
		out = string([]rune(out)[:80])
	}
	return out
}

const playbookCols = `id, fingerprint, fingerprint_key, technique_key, title, summary,
COALESCE(steps,''), COALESCE(evidence,''), confidence, COALESCE(card_kind,'exploit'), COALESCE(barriers,'[]'::jsonb),
COALESCE(source_task_id,''), source_node_id,
COALESCE(source_company,''), status, COALESCE(deprecated_reason,''), revision, uses, successes,
failures, COALESCE(last_outcome,''), COALESCE(last_note,''), last_used_at, last_verified_at,
created_at, updated_at`

func scanPlaybook(sc interface{ Scan(...any) error }) (*Playbook, error) {
	var p Playbook
	var raw, rawBarriers []byte
	var lastUsed, lastVerified sql.NullTime
	if err := sc.Scan(&p.ID, &raw, &p.FingerprintKey, &p.TechniqueKey, &p.Title, &p.Summary,
		&p.Steps, &p.Evidence, &p.Confidence, &p.CardKind, &rawBarriers, &p.SourceTaskID, &p.SourceNodeID, &p.SourceCompany,
		&p.Status, &p.DeprecatedReason, &p.Revision, &p.Uses, &p.Successes, &p.Failures,
		&p.LastOutcome, &p.LastNote, &lastUsed, &lastVerified, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return nil, err
	}
	p.CardKind = NormalizePlaybookCardKind(p.CardKind)
	p.Barriers = unmarshalPlaybookBarriers(rawBarriers)
	_ = json.Unmarshal(raw, &p.Fingerprint)
	if lastUsed.Valid {
		p.LastUsedAt = &lastUsed.Time
	}
	if lastVerified.Valid {
		p.LastVerifiedAt = &lastVerified.Time
	}
	return &p, nil
}

// playbookSlugTokens splits a normalized technique_key into meaningful lowercase tokens.
func playbookSlugTokens(slug string) map[string]struct{} {
	norm := NormalizeTechniqueKey(slug)
	if norm == "" {
		return nil
	}
	parts := strings.FieldsFunc(norm, func(r rune) bool {
		return r == '-' || r == '_' || r == '.'
	})
	out := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		if len(part) >= 2 {
			out[part] = struct{}{}
		}
	}
	return out
}

// playbookSlugSimilarity computes Jaccard token overlap between two technique_key slugs.
// Requires at least 2 shared meaningful tokens so generic single-word overlaps (e.g. "flask")
// never falsely collide distinct vulnerability classes.
func playbookSlugSimilarity(a, b string) float64 {
	ta := playbookSlugTokens(a)
	tb := playbookSlugTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	inter := 0
	for k := range ta {
		if _, ok := tb[k]; ok {
			inter++
		}
	}
	if inter < 2 {
		return 0
	}
	union := len(ta) + len(tb) - inter
	if union <= 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// resolveDuplicateTaskPlaybookKeyTx checks whether the same task already distilled
// an active playbook card for the same fingerprint & source node (or a near-identical
// technique_key slug for the same card_kind). Returning the existing technique_key
// routes the upsert into an in-place revision bump instead of creating duplicate cards.
func resolveDuplicateTaskPlaybookKeyTx(tx *sql.Tx, fpKey, sourceTask string, sourceNodeID int64, cardKind, tech string) (string, error) {
	if tx == nil || fpKey == "" || sourceTask == "" {
		return "", nil
	}
	rows, err := tx.Query(`SELECT technique_key, COALESCE(card_kind,'exploit'), source_node_id
FROM attack_playbooks
WHERE fingerprint_key=$1 AND source_task_id=$2 AND status='active'
ORDER BY id ASC`, fpKey, sourceTask)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	var bestSlug string
	bestSim := 0.0
	for rows.Next() {
		var existingTech, existingKind string
		var existingNodeID int64
		if err := rows.Scan(&existingTech, &existingKind, &existingNodeID); err != nil {
			return "", err
		}
		existingKind = NormalizePlaybookCardKind(existingKind)
		if existingTech == tech {
			return tech, nil
		}
		// Rule A: exact same source node & card_kind -> always update the existing card.
		if sourceNodeID > 0 && existingNodeID == sourceNodeID && existingKind == cardKind {
			return existingTech, nil
		}
		// Rule B: same task + same fingerprint + same card_kind + high slug overlap (>= 0.5).
		if existingKind == cardKind {
			if sim := playbookSlugSimilarity(tech, existingTech); sim >= 0.5 && sim > bestSim {
				bestSim = sim
				bestSlug = existingTech
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return bestSlug, nil
}

// UpsertPlaybook 写入一张卡片：按 (fingerprint_key, technique_key) 去重。
// 命中时更新内容并 revision+1，**保留** uses/successes/failures（统计不能因更新丢失）。
// 返回 inserted=true 表示新建。
func (s *AssetStore) UpsertPlaybook(p Playbook) (*Playbook, bool, error) {
	return s.UpsertPlaybookWithTerms(p, nil)
}

// UpsertPlaybookWithTerms is UpsertPlaybook plus source-task sensitive terms
// (hosts/root domains) for deterministic redaction. The generic scrub always
// runs; terms only add source-specific values to remove.
func (s *AssetStore) UpsertPlaybookWithTerms(p Playbook, terms []string) (*Playbook, bool, error) {
	SanitizePlaybookFields(&p, terms)
	fp := p.Fingerprint.Normalize()
	key := fp.Key()
	tech := NormalizeTechniqueKey(p.TechniqueKey)
	if tech == "" {
		tech = NormalizeTechniqueKey(p.Title)
	}
	if tech == "" {
		return nil, false, fmt.Errorf("technique_key 或 title 至少给一个（用于去重）")
	}
	title := strings.TrimSpace(p.Title)
	summary := strings.TrimSpace(p.Summary)
	steps := strings.TrimSpace(p.Steps)
	if title == "" || steps == "" {
		return nil, false, fmt.Errorf("title 与 steps 必填：卡片要能被人照着打")
	}
	confidence := NormalizeConfidence(p.Confidence)
	if confidence == "" {
		confidence = "high"
	}
	cardKind, barriers, err := preparePlaybookKindBarriers(&p)
	if err != nil {
		return nil, false, err
	}
	raw, _ := json.Marshal(fp)
	rawBarriers := marshalPlaybookBarriers(barriers)
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	// 同任务同指纹并发沉淀先串行化并查重，防止同一源节点或同主题因模型起了略微
	// 不同的 technique_key slug 在 1 秒内建出多张重复卡片。
	sourceTask := strings.TrimSpace(p.SourceTaskID)
	if sourceTask != "" {
		if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "pb-src:"+key+"|"+sourceTask); err != nil {
			return nil, false, err
		}
		if canonical, cerr := resolveDuplicateTaskPlaybookKeyTx(tx, key, sourceTask, p.SourceNodeID, cardKind, tech); cerr != nil {
			return nil, false, cerr
		} else if canonical != "" {
			tech = canonical
		}
	}
	// 同一 (指纹, 手法) 的并发写入必须串行：否则两个新插入会有一个走
	// ON CONFLICT 更新，却来不及在更新前冻结旧版本。
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, key+"|"+tech); err != nil {
		return nil, false, err
	}
	if _, err := archivePlaybookByKeyTx(tx, key, tech, "upsert"); err != nil {
		return nil, false, err
	}
	row := tx.QueryRow(`
INSERT INTO attack_playbooks
  (fingerprint, fingerprint_key, technique_key, title, summary, steps, evidence, confidence,
   card_kind, barriers, source_task_id, source_node_id, source_company)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11,$12,$13)
ON CONFLICT (fingerprint_key, technique_key) DO UPDATE SET
  fingerprint      = EXCLUDED.fingerprint,
  title            = EXCLUDED.title,
  summary          = EXCLUDED.summary,
  steps            = EXCLUDED.steps,
  evidence         = CASE WHEN EXCLUDED.evidence <> '' THEN EXCLUDED.evidence ELSE attack_playbooks.evidence END,
  confidence       = EXCLUDED.confidence,
  card_kind        = CASE WHEN attack_playbooks.card_kind = 'exploit' OR EXCLUDED.card_kind = 'exploit'
                          THEN 'exploit' ELSE 'technique' END,
  barriers         = CASE WHEN EXCLUDED.barriers <> '[]'::jsonb THEN EXCLUDED.barriers ELSE attack_playbooks.barriers END,
  source_task_id   = CASE WHEN EXCLUDED.source_task_id <> '' THEN EXCLUDED.source_task_id ELSE attack_playbooks.source_task_id END,
  source_node_id   = CASE WHEN EXCLUDED.source_node_id <> 0 THEN EXCLUDED.source_node_id ELSE attack_playbooks.source_node_id END,
  source_company   = CASE WHEN EXCLUDED.source_company <> '' THEN EXCLUDED.source_company ELSE attack_playbooks.source_company END,
  revision         = attack_playbooks.revision + 1,
  last_verified_at = now(),
  updated_at       = now()
RETURNING `+playbookCols+`, (xmax = 0) AS inserted`,
		string(raw), key, tech, title, summary, steps, strings.TrimSpace(p.Evidence), confidence,
		cardKind, rawBarriers, strings.TrimSpace(p.SourceTaskID), p.SourceNodeID, strings.TrimSpace(p.SourceCompany))

	var p2 Playbook
	var rawFP, rawBarriersOut []byte
	var lastUsed, lastVerified sql.NullTime
	var inserted bool
	if err := row.Scan(&p2.ID, &rawFP, &p2.FingerprintKey, &p2.TechniqueKey, &p2.Title, &p2.Summary,
		&p2.Steps, &p2.Evidence, &p2.Confidence, &p2.CardKind, &rawBarriersOut, &p2.SourceTaskID, &p2.SourceNodeID, &p2.SourceCompany,
		&p2.Status, &p2.DeprecatedReason, &p2.Revision, &p2.Uses, &p2.Successes, &p2.Failures,
		&p2.LastOutcome, &p2.LastNote, &lastUsed, &lastVerified, &p2.CreatedAt, &p2.UpdatedAt, &inserted); err != nil {
		return nil, false, err
	}
	p2.CardKind = NormalizePlaybookCardKind(p2.CardKind)
	p2.Barriers = unmarshalPlaybookBarriers(rawBarriersOut)
	_ = json.Unmarshal(rawFP, &p2.Fingerprint)
	if lastUsed.Valid {
		p2.LastUsedAt = &lastUsed.Time
	}
	if lastVerified.Valid {
		p2.LastVerifiedAt = &lastVerified.Time
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return &p2, inserted, nil
}

// CreateImportedPlaybook inserts a card extracted from an external document.
// It never updates an existing (fingerprint_key, technique_key) row: an imported
// document must not overwrite a verified card or reset its verification state.
// Imported cards are always low-confidence and start with last_verified_at NULL.
// Returns inserted=false when the same fingerprint+technique already exists.
func (s *AssetStore) CreateImportedPlaybook(p Playbook) (*Playbook, bool, error) {
	SanitizePlaybookFields(&p, nil)
	fp := p.Fingerprint.Normalize()
	key := fp.Key()
	tech := NormalizeTechniqueKey(p.TechniqueKey)
	if tech == "" {
		tech = NormalizeTechniqueKey(p.Title)
	}
	if tech == "" {
		return nil, false, fmt.Errorf("technique_key 或 title 至少给一个（用于去重）")
	}
	title := strings.TrimSpace(p.Title)
	steps := strings.TrimSpace(p.Steps)
	if title == "" || steps == "" {
		return nil, false, fmt.Errorf("title 与 steps 必填")
	}
	cardKind, barriers, err := preparePlaybookKindBarriers(&p)
	if err != nil {
		return nil, false, err
	}
	raw, _ := json.Marshal(fp)
	rawBarriers := marshalPlaybookBarriers(barriers)
	row := s.db.QueryRow(`
INSERT INTO attack_playbooks
  (fingerprint, fingerprint_key, technique_key, title, summary, steps, evidence, confidence,
   card_kind, barriers, source_task_id, source_node_id, source_company)
VALUES ($1,$2,$3,$4,$5,$6,$7,'low',$8,$9::jsonb,'',0,'')
ON CONFLICT (fingerprint_key, technique_key) DO NOTHING
RETURNING `+playbookCols,
		string(raw), key, tech, title, strings.TrimSpace(p.Summary), steps, strings.TrimSpace(p.Evidence), cardKind, rawBarriers)
	out, err := scanPlaybook(row)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// ErrPlaybookConflict 表示编辑后的 (fingerprint_key, technique_key) 已被另一张卡占用。
var ErrPlaybookConflict = errors.New("同指纹+手法的打法卡已存在")

// UpdatePlaybook 人工编辑一张卡的内容（标题/摘要/步骤/证据/置信度/指纹/手法键）。
//
// 与 UpsertPlaybook 的区别：按 id 精确更新，**不改** status/uses/successes/failures/
// last_verified_at——人工改文字不等于重新验证过；统计也不能因编辑丢失。revision+1
// 留下"被改过"的痕迹。改指纹或手法键撞上另一张卡时返回 ErrPlaybookConflict。
func (s *AssetStore) UpdatePlaybook(id int64, p Playbook) (*Playbook, error) {
	return s.UpdatePlaybookWithTerms(id, p, nil)
}

// UpdatePlaybookWithTerms is UpdatePlaybook plus source-task sensitive terms.
func (s *AssetStore) UpdatePlaybookWithTerms(id int64, p Playbook, terms []string) (*Playbook, error) {
	SanitizePlaybookFields(&p, terms)
	fp := p.Fingerprint.Normalize()
	key := fp.Key()
	tech := NormalizeTechniqueKey(p.TechniqueKey)
	if tech == "" {
		tech = NormalizeTechniqueKey(p.Title)
	}
	if tech == "" {
		return nil, fmt.Errorf("technique_key 或 title 至少给一个（用于去重）")
	}
	title := strings.TrimSpace(p.Title)
	summary := strings.TrimSpace(p.Summary)
	steps := strings.TrimSpace(p.Steps)
	if title == "" || steps == "" {
		return nil, fmt.Errorf("title 与 steps 必填：卡片要能被人照着打")
	}
	confidence := NormalizeConfidence(p.Confidence)
	if confidence == "" {
		confidence = "high"
	}
	cardKind, barriers, err := preparePlaybookKindBarriers(&p)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(fp)
	rawBarriers := marshalPlaybookBarriers(barriers)
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var currentID int64
	if err := tx.QueryRow(`SELECT id FROM attack_playbooks WHERE id=$1 FOR UPDATE`, id).Scan(&currentID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if err := archivePlaybookTx(tx, id, "manual"); err != nil {
		return nil, err
	}
	out, err := scanPlaybook(tx.QueryRow(`
UPDATE attack_playbooks SET
  fingerprint=$2, fingerprint_key=$3, technique_key=$4, title=$5, summary=$6,
  steps=$7, evidence=$8, confidence=$9, card_kind=$10, barriers=$11::jsonb,
  revision=revision+1, updated_at=now()
WHERE id=$1
RETURNING `+playbookCols,
		id, string(raw), key, tech, title, summary, steps, strings.TrimSpace(p.Evidence), confidence, cardKind, rawBarriers))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrPlaybookConflict
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// GetPlaybook 按 id 取一条。
func (s *AssetStore) GetPlaybook(id int64) (*Playbook, error) {
	row := s.db.QueryRow(`SELECT `+playbookCols+` FROM attack_playbooks WHERE id=$1`, id)
	p, err := scanPlaybook(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return p, err
}

// PlaybookFilter 是列表查询条件（打法库页面）。
type PlaybookFilter struct {
	Q       string
	Status  string
	Kind    string // "" 全部 | exploit | technique
	Barrier string // technique 障碍标签（如 waf / captcha）
	Limit   int
	Offset  int
}

// ListPlaybooks 返回卡片列表与总数。
func (s *AssetStore) ListPlaybooks(f PlaybookFilter) ([]*Playbook, int, error) {
	where := []string{"1=1"}
	args := []any{}
	if st := normalizePlaybookStatus(f.Status); st != "" {
		args = append(args, st)
		where = append(where, fmt.Sprintf("status=$%d", len(args)))
	}
	if k := strings.ToLower(strings.TrimSpace(f.Kind)); playbookCardKinds[k] {
		args = append(args, k)
		where = append(where, fmt.Sprintf("card_kind=$%d", len(args)))
	}
	if b := NormalizePlaybookBarrier(f.Barrier); b != "" {
		args = append(args, b)
		where = append(where, fmt.Sprintf("barriers ? $%d", len(args)))
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		args = append(args, "%"+q+"%")
		where = append(where, fmt.Sprintf("(title ILIKE $%d OR summary ILIKE $%d OR steps ILIKE $%d OR technique_key ILIKE $%d OR barriers::text ILIKE $%d OR fingerprint::text ILIKE $%d)",
			len(args), len(args), len(args), len(args), len(args), len(args)))
	}
	var total int
	if err := s.db.QueryRow(`SELECT count(*) FROM attack_playbooks WHERE `+strings.Join(where, " AND "), args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	args = append(args, f.Limit, f.Offset)
	rows, err := s.db.Query(`SELECT `+playbookCols+` FROM attack_playbooks WHERE `+
		strings.Join(where, " AND ")+
		fmt.Sprintf(" ORDER BY (status='active') DESC, successes DESC, updated_at DESC, id DESC LIMIT $%d OFFSET $%d",
			len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]*Playbook, 0, f.Limit)
	for rows.Next() {
		p, err := scanPlaybook(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, p)
	}
	return out, total, rows.Err()
}

// SetPlaybookStatus 启用/废弃一张卡片；废弃必须给理由（与公司知识同款纪律）。
func (s *AssetStore) SetPlaybookStatus(id int64, status, reason string) (int64, error) {
	st := normalizePlaybookStatus(status)
	if st == "" {
		return 0, fmt.Errorf("status 必须是 active | deprecated")
	}
	reason = strings.TrimSpace(reason)
	if st == PlaybookStatusDeprecated && reason == "" {
		return 0, fmt.Errorf("废弃必须给理由：后来人才知道为什么不能用")
	}
	res, err := s.db.Exec(`UPDATE attack_playbooks SET status=$1, deprecated_reason=$2, updated_at=now() WHERE id=$3`,
		st, reason, id)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ExperienceRevocation summarizes the cross-task side effects when a source
// finding node is retracted, marked false_positive, or ruled_out.
type ExperienceRevocation struct {
	DeprecatedPlaybooks        []int64
	DeprecatedKnowledge        []int64
	DroppedValidationIntents   []int64
	ImpactedRunningValidations []int64
}

// DeprecateDerivedExperienceBySourceNodeTx revokes active attack_playbooks and
// company_knowledge entries derived from sourceNodeID inside tx, drops any
// queued (open/waiting) playbook_validation intents for the revoked playbooks,
// and returns running validation intent IDs so the server can SteerWork them.
func DeprecateDerivedExperienceBySourceNodeTx(tx *sql.Tx, sourceNodeID int64, reason string) (ExperienceRevocation, error) {
	var out ExperienceRevocation
	if tx == nil || sourceNodeID <= 0 {
		return out, nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "source_finding_invalidated"
	}

	// 1. Deprecate active playbooks sourced from this node.
	pbRows, err := tx.Query(`UPDATE attack_playbooks
SET status='deprecated', deprecated_reason=$2, updated_at=now()
WHERE source_node_id=$1 AND status='active'
RETURNING id`, sourceNodeID, reason)
	if err != nil {
		return out, err
	}
	for pbRows.Next() {
		var id int64
		if err := pbRows.Scan(&id); err != nil {
			pbRows.Close()
			return out, err
		}
		out.DeprecatedPlaybooks = append(out.DeprecatedPlaybooks, id)
	}
	if err := pbRows.Err(); err != nil {
		pbRows.Close()
		return out, err
	}
	pbRows.Close()

	// 2. Deprecate active company_knowledge sourced from this node.
	ckRows, err := tx.Query(`UPDATE company_knowledge
SET status='deprecated', deprecated_at=now(), deprecated_reason=$2
WHERE source_node_id=$1 AND status='active'
RETURNING id`, sourceNodeID, reason)
	if err != nil {
		return out, err
	}
	for ckRows.Next() {
		var id int64
		if err := ckRows.Scan(&id); err != nil {
			ckRows.Close()
			return out, err
		}
		out.DeprecatedKnowledge = append(out.DeprecatedKnowledge, id)
	}
	if err := ckRows.Err(); err != nil {
		ckRows.Close()
		return out, err
	}
	ckRows.Close()

	if len(out.DeprecatedPlaybooks) == 0 {
		return out, nil
	}

	// 3. Drop queued (open/waiting) playbook_validation intents for revoked playbooks.
	dropRows, err := tx.Query(`UPDATE exploration_nodes
SET state='deleted', delete_reason=$2, content_version=content_version+1
WHERE kind='intent' AND state IN ('open','waiting')
  AND payload->>'intent_kind'=$3
  AND COALESCE(payload->>'playbook_id','') ~ '^[0-9]+$'
  AND (payload->>'playbook_id')::bigint = ANY($1::bigint[])
RETURNING id`, out.DeprecatedPlaybooks, "playbook_deprecated:"+reason, IntentKindPlaybookValidation)
	if err != nil {
		return out, err
	}
	for dropRows.Next() {
		var id int64
		if err := dropRows.Scan(&id); err != nil {
			dropRows.Close()
			return out, err
		}
		out.DroppedValidationIntents = append(out.DroppedValidationIntents, id)
	}
	if err := dropRows.Err(); err != nil {
		dropRows.Close()
		return out, err
	}
	dropRows.Close()

	// 4. Identify currently running validation intents executing those playbooks.
	runRows, err := tx.Query(`SELECT id FROM exploration_nodes
WHERE kind='intent' AND state='running'
  AND payload->>'intent_kind'=$2
  AND COALESCE(payload->>'playbook_id','') ~ '^[0-9]+$'
  AND (payload->>'playbook_id')::bigint = ANY($1::bigint[])
ORDER BY id`, out.DeprecatedPlaybooks, IntentKindPlaybookValidation)
	if err != nil {
		return out, err
	}
	defer runRows.Close()
	for runRows.Next() {
		var id int64
		if err := runRows.Scan(&id); err != nil {
			return out, err
		}
		out.ImpactedRunningValidations = append(out.ImpactedRunningValidations, id)
	}
	return out, runRows.Err()
}

// RunningPlaybookValidationIntentsBySourceNode lists running playbook_validation
// intents whose playbook originated from sourceNodeID (for post-commit SteerWork).
func (d *DB) RunningPlaybookValidationIntentsBySourceNode(sourceNodeID int64) ([]int64, error) {
	if d == nil || sourceNodeID <= 0 {
		return nil, nil
	}
	rows, err := d.Query(`SELECT n.id FROM exploration_nodes n
JOIN attack_playbooks p ON p.source_node_id=$1
WHERE n.kind='intent' AND n.state='running'
  AND n.payload->>'intent_kind'=$2
  AND COALESCE(n.payload->>'playbook_id','') ~ '^[0-9]+$'
  AND (n.payload->>'playbook_id')::bigint = p.id
ORDER BY n.id`, sourceNodeID, IntentKindPlaybookValidation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// TouchPlaybookUses 给被 lookup 命中的卡片累加使用次数。
func (s *AssetStore) TouchPlaybookUses(ids []int64) {
	if len(ids) == 0 {
		return
	}
	_, _ = s.db.Exec(`UPDATE attack_playbooks SET uses=uses+1, last_used_at=now() WHERE id = ANY($1)`, ids)
}

// RecordPlaybookFeedback 记录一次实战反馈。outcome 只认 worked/failed/inconclusive/not_applicable：
//   - worked：成功次数 +1，并刷新 last_verified_at（"最近验证"排序靠它）；
//   - failed：失败次数 +1（同族目标上验证失败/被拦，说明打法可能过期或需修正）；
//   - inconclusive：只留痕，不计入成功率（没试成/环境阻塞，无法判断打法对错）；
//   - not_applicable：只留痕，不计入成功率（目标产品/版本/入口等前置与卡片不同族，
//     避免把"这题不是这道打法"误记成打法失败，污染后续排序）。
func (s *AssetStore) RecordPlaybookFeedback(id int64, outcome, note string) (*Playbook, error) {
	outcome = strings.ToLower(strings.TrimSpace(outcome))
	valid := false
	for _, o := range PlaybookOutcomes {
		if outcome == o {
			valid = true
			break
		}
	}
	if !valid {
		return nil, fmt.Errorf("outcome 必须是 worked | failed | inconclusive | not_applicable")
	}
	note = strings.TrimSpace(note)
	var err error
	switch outcome {
	case "worked":
		_, err = s.db.Exec(`UPDATE attack_playbooks SET successes=successes+1, last_outcome=$2,
			last_note=$3, last_used_at=now(), last_verified_at=now() WHERE id=$1`, id, outcome, note)
	case "failed":
		_, err = s.db.Exec(`UPDATE attack_playbooks SET failures=failures+1, last_outcome=$2,
			last_note=$3, last_used_at=now() WHERE id=$1`, id, outcome, note)
	default:
		_, err = s.db.Exec(`UPDATE attack_playbooks SET last_outcome=$2, last_note=$3,
			last_used_at=now() WHERE id=$1`, id, outcome, note)
	}
	if err != nil {
		return nil, err
	}
	return s.GetPlaybook(id)
}

// PlaybookAutoValidationEligible 判断一张卡片是否允许被自动验证意图抢占槽位：
//   - 仅活跃、非 low 置信、且有可执行步骤的卡片；
//   - 已反复失败的卡片不再自动派发，避免把明显过期/错误的卡每任务重试；
//     但保留人工 lookup_playbooks 与 record_playbook_feedback 的手动路径；
//   - low 置信导入卡仍可被人工查询与手动验证。
func PlaybookAutoValidationEligible(p *Playbook) bool {
	if p == nil || p.Status != PlaybookStatusActive {
		return false
	}
	if NormalizeConfidence(p.Confidence) == ConfidenceLow {
		return false
	}
	if strings.TrimSpace(p.Steps) == "" {
		return false
	}
	// 两次同族失败且从未成功 / 多次失败且失败率长期高于成功两倍以上：停止自动
	// 追投，避免持续污染反馈；人工修订卡片后 Upsert 会刷新 last_verified_at，此时
	// 允许重新进入自动验证验证修订是否生效。
	badRecord := (p.Failures >= 2 && p.Successes == 0) ||
		(p.Failures >= 4 && p.Failures > p.Successes*2)
	if badRecord {
		editedSinceFeedback := p.LastVerifiedAt != nil &&
			(p.LastUsedAt == nil || p.LastVerifiedAt.After(*p.LastUsedAt))
		if !editedSinceFeedback {
			return false
		}
	}
	return true
}

// TaskFingerprint 聚合本任务范围内 service 资产的指纹信号。
// taskID<=0（无任务上下文）返回空——它只用于"这个任务可能撞上哪类打法"的提示。
func (s *AssetStore) TaskFingerprint(taskID int64) TaskFingerprint {
	if taskID <= 0 {
		return TaskFingerprint{}
	}
	rows, err := s.db.Query(`WITH `+scopeTargetCTE+`
SELECT COALESCE(array_to_json(technologies)::text,'[]'), COALESCE(favicon_mmh3,''), COALESCE(service_name,''),
       COALESCE(port,0), COALESCE(page_title,'')
FROM assets WHERE type='service' AND id IN (SELECT id FROM target) LIMIT 2000`, taskID)
	if err != nil {
		return TaskFingerprint{}
	}
	defer rows.Close()
	techCount := map[string]int{}
	favicons := map[string]bool{}
	services := map[string]bool{}
	servicePorts := map[string]bool{}
	titles := map[string]bool{}
	for rows.Next() {
		var techRaw, favicon, service, title string
		var port int
		if err := rows.Scan(&techRaw, &favicon, &service, &port, &title); err != nil {
			continue
		}
		var techs []string
		_ = json.Unmarshal([]byte(techRaw), &techs)
		for _, t := range techs {
			t = strings.ToLower(strings.TrimSpace(t))
			if t != "" {
				techCount[t]++
			}
		}
		if favicon = strings.TrimSpace(favicon); favicon != "" {
			favicons[favicon] = true
		}
		service = strings.ToLower(strings.TrimSpace(service))
		if service != "" {
			services[service] = true
			if port > 0 {
				servicePorts[fmt.Sprintf("%s:%d", service, port)] = true
			}
		}
		if title = strings.TrimSpace(title); title != "" && len(titles) < 10 {
			titles[title] = true
		}
	}
	type tc struct {
		t string
		n int
	}
	ordered := make([]tc, 0, len(techCount))
	for t, n := range techCount {
		ordered = append(ordered, tc{t, n})
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].n != ordered[j].n {
			return ordered[i].n > ordered[j].n
		}
		return ordered[i].t < ordered[j].t
	})
	tf := TaskFingerprint{}
	for _, x := range ordered {
		if len(tf.Technologies) >= 30 {
			break
		}
		tf.Technologies = append(tf.Technologies, x.t)
	}
	tf.Favicons = capSorted(favicons, 20)
	tf.Services = capSorted(services, 10)
	tf.ServicePorts = capSorted(servicePorts, 20)
	tf.Titles = capSorted(titles, 10)
	return tf
}

// TaskFingerprint 是一个任务范围内观察到的指纹信号集合（用于 task 级匹配）。
type TaskFingerprint struct {
	Technologies []string `json:"technologies,omitempty"`
	Favicons     []string `json:"favicons,omitempty"`
	Services     []string `json:"services,omitempty"`
	ServicePorts []string `json:"service_ports,omitempty"`
	Titles       []string `json:"titles,omitempty"`
}

func capSorted(set map[string]bool, max int) []string {
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Strings(out)
	if len(out) > max {
		out = out[:max]
	}
	return out
}

// genericTechnologies 是"到处都是"的通用平台/运行时标签（canonical 匹配键）。
// 它们只做弱加分，不能单独构成指纹身份，也不会被拿去填补卡片的关键产品缺口。
// 否则每个 IIS+ASP.NET 或 nginx+php 的站点都会命中所有同栈打法——那等于没有匹配。
var genericTechnologies = map[string]bool{
	"nginx": true, "apache": true, "httpd": true, "iis": true, "tomcat": true,
	"openresty": true, "tengine": true, "envoy": true, "caddy": true,
	"php": true, "mysql": true, "mariadb": true, "postgresql": true, "redis": true,
	"http": true, "https": true, "tls": true, "ssl": true,
	"openssl": true, "openssh": true, "cloudflare": true,
	"jquery": true, "bootstrap": true, "react": true, "vue": true, "angular": true,
	"webpack": true, "vite": true, "html5": true, "javascript": true, "css": true,
	"node.js": true, "express": true, "hsts": true, "google analytics": true,
	// 平台 / 运行时 / 泛 Web 基础设施：不能当作某个产品的身份标签。
	"asp.net": true, "asp.net core": true, "windows": true, "httpapi": true,
	"akamai": true, "google tag manager": true,
}

var techKeySeparators = strings.NewReplacer("/", " ", "\\", " ", "_", " ", "-", " ", "\t", " ")

// matchTechKey 是匹配专用的技术标签归一（不改已存指纹和 Fingerprint.Key() 去重键）：
// 小写、统一分隔符、去掉尾部版本号并归并常见别名，使 "IIS 10"/"Microsoft-IIS/10.0"
// 与 "iis"、"nopcommerce 4.70" 与 "nopcommerce" 可比较。
func matchTechKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	s = techKeySeparators.Replace(s)
	fields := strings.Fields(s)
	for len(fields) > 0 && isTechVersionToken(fields[len(fields)-1]) {
		fields = fields[:len(fields)-1]
	}
	key := strings.Join(fields, " ")
	switch key {
	case "microsoft iis":
		return "iis"
	case "microsoft httpapi":
		return "httpapi"
	case "microsoft sql server":
		return "sql server"
	}
	return key
}

func isTechVersionToken(tok string) bool {
	if tok == "" {
		return false
	}
	if tok[0] == 'v' && len(tok) > 1 {
		tok = tok[1:]
	}
	if tok == "" {
		return false
	}
	for _, r := range tok {
		if (r >= '0' && r <= '9') || r == '.' {
			continue
		}
		return false
	}
	return true
}

func isGenericTechKey(key string) bool {
	return genericTechnologies[key]
}

// IsGenericTechnology reports whether raw refers to a ubiquitous runtime,
// proxy, frontend library, or web primitive that should not trigger standalone
// CVE chasing without a specific product/version signal.
func IsGenericTechnology(raw string) bool {
	key := matchTechKey(raw)
	if key == "" {
		return false
	}
	return genericTechnologies[key]
}

type playbookSignals struct {
	techKeys     map[string]bool
	favicons     map[string]bool
	services     map[string]bool
	servicePorts map[string]bool
	titles       map[string]bool
}

func signalsFromFingerprint(fp PlaybookFingerprint) playbookSignals {
	fp = fp.Normalize()
	s := playbookSignals{
		techKeys: map[string]bool{}, favicons: map[string]bool{}, services: map[string]bool{},
		servicePorts: map[string]bool{}, titles: map[string]bool{},
	}
	for _, t := range fp.Technologies {
		if key := matchTechKey(t); key != "" {
			s.techKeys[key] = true
		}
	}
	if fp.FaviconMMH3 != "" {
		s.favicons[fp.FaviconMMH3] = true
	}
	if fp.ServiceName != "" {
		s.services[fp.ServiceName] = true
		if fp.Port > 0 {
			s.servicePorts[fmt.Sprintf("%s:%d", fp.ServiceName, fp.Port)] = true
		}
	}
	if fp.PageTitle != "" {
		s.titles[fp.PageTitle] = true
	}
	return s
}

// scorePlaybook 返回匹配分；0 = 不匹配。
//
// 严格指纹规则（修复自动验证把同栈平台误当同产品的问题）：
//   - 卡片声明了 favicon：目标必须命中同一 favicon，否则 0（favicon 是强身份）；
//   - 未命中 favicon：卡片的所有非通用（鉴别性）技术必须全部被目标覆盖，缺任何
//     一项即为 0；只含通用平台标签（IIS/ASP.NET/nginx/php…）的卡片不能自动命中；
//   - service/port/标题最多做加分与排序，不能把缺失关键技术的卡片抬过门槛。
//
// 打分仅决定排序：favicon 100；命中的鉴别性技术 30/项（上限 90）；通用标签
// 10/项（上限 20）；service+port 15 / 仅 service 5；标题完全相同 10。
func scorePlaybook(p *Playbook, s playbookSignals) int {
	if p == nil {
		return 0
	}
	return scorePlaybookFingerprint(p.Fingerprint.Normalize(), s)
}

func scorePlaybookFingerprint(fp PlaybookFingerprint, s playbookSignals) int {
	fp = fp.Normalize()
	score := 0
	faviconMatched := false
	if fp.FaviconMMH3 != "" {
		if !s.favicons[fp.FaviconMMH3] {
			return 0
		}
		faviconMatched = true
		score += 100
	}
	cardSpecific, matchedSpecific, genericMatched := 0, 0, 0
	seen := map[string]bool{}
	for _, raw := range fp.Technologies {
		key := matchTechKey(raw)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		if isGenericTechKey(key) {
			if s.techKeys[key] {
				genericMatched++
			}
			continue
		}
		cardSpecific++
		if s.techKeys[key] {
			matchedSpecific++
		}
	}
	targetHasSpecific := false
	for key := range s.techKeys {
		if !isGenericTechKey(key) {
			targetHasSpecific = true
			break
		}
	}
	if !faviconMatched {
		if cardSpecific == 0 || matchedSpecific != cardSpecific {
			return 0
		}
	} else if cardSpecific > 0 && targetHasSpecific && matchedSpecific != cardSpecific {
		// favicon 命中时：目标若已经识别出具体产品/组件，卡片的鉴别性技术也必须全部
		// 被覆盖（防止共享默认 favicon 的不同产品互相误配）；目标只有通用平台标签
		// 时允许按 favicon 这一强身份命中。
		return 0
	}
	if matchedSpecific > 3 {
		matchedSpecific = 3
	}
	if genericMatched > 2 {
		genericMatched = 2
	}
	score += matchedSpecific*30 + genericMatched*10
	if fp.ServiceName != "" {
		if fp.Port > 0 && s.servicePorts[fmt.Sprintf("%s:%d", fp.ServiceName, fp.Port)] {
			score += 15
		} else if s.services[fp.ServiceName] {
			score += 5
		}
	}
	if fp.PageTitle != "" && s.titles[fp.PageTitle] {
		score += 10
	}
	return score
}

// AssetPlaybookFingerprint 把一条资产记录投影成匹配指纹（与扫描入库共用字段）。
func AssetPlaybookFingerprint(a *Asset) PlaybookFingerprint {
	if a == nil {
		return PlaybookFingerprint{}
	}
	port := 0
	if a.Port != nil {
		port = *a.Port
	}
	return PlaybookFingerprint{
		Technologies: a.Technologies, FaviconMMH3: a.FaviconMMH3, ServiceName: a.ServiceName,
		Port: port, PageTitle: a.PageTitle,
	}.Normalize()
}

// StrictPlaybookMatch 是严格指纹兼容性判定（自动验证、清理校验共用）：
// 卡片 favicon 若存在必须一致；否则必须覆盖卡片全部鉴别性技术；纯通用标签不匹配。
func StrictPlaybookMatch(card, target PlaybookFingerprint) bool {
	return scorePlaybookFingerprint(card.Normalize(), signalsFromFingerprint(target)) > 0
}

// playbookSmoothedSuccessRate 是带先验的平滑成功率：0 次反馈落在 0.5（未知但不算坏），
// 1 次成功/失败也不会极端跳到 1/0；多张卡比较时比裸成功率更稳，避免"只成功过一次"
// 压过"稳定成功 10 次"的卡。
func playbookSmoothedSuccessRate(p *Playbook) float64 {
	return (float64(p.Successes) + 1) / (float64(p.Successes+p.Failures) + 2)
}

func playbookConfidenceWeight(c string) int {
	switch NormalizeConfidence(c) {
	case ConfidenceHigh:
		return 3
	case ConfidenceMedium:
		return 2
	case ConfidenceLow:
		return 1
	}
	return 2
}

func playbookMatchBefore(a, b PlaybookMatch) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	// 同分优先完整打法（exploit）；技巧卡不抢占完整链路的先验位置。
	ea, eb := a.CardKind != PlaybookCardTechnique, b.CardKind != PlaybookCardTechnique
	if ea != eb {
		return ea
	}
	if ca, cb := playbookConfidenceWeight(a.Confidence), playbookConfidenceWeight(b.Confidence); ca != cb {
		return ca > cb
	}
	ra, rb := playbookSmoothedSuccessRate(&a.Playbook), playbookSmoothedSuccessRate(&b.Playbook)
	if ra != rb {
		return ra > rb
	}
	va, vb := a.LastVerifiedAt, b.LastVerifiedAt
	switch {
	case va != nil && vb != nil && !va.Equal(*vb):
		return va.After(*vb)
	case va != nil && vb == nil:
		return true
	case va == nil && vb != nil:
		return false
	}
	if a.Revision != b.Revision {
		return a.Revision > b.Revision
	}
	return a.UpdatedAt.After(b.UpdatedAt)
}

func rankMatches(out []PlaybookMatch) {
	sort.SliceStable(out, func(i, j int) bool { return playbookMatchBefore(out[i], out[j]) })
}

// maxPlaybookMatchScan 是一次匹配最多扫描的活跃卡片数。打法库会随任务数增长，
// 500 张的上限会让后来沉淀的卡片永远匹配不到；放到 5000 仍保留内存保护，但不再
// 让增长中的库被一个小窗口悄悄截断。匹配本身的读取窗口（上下文索引等）另由
// agent 侧按字符预算裁剪，不在此处按卡片数硬砍。
const maxPlaybookMatchScan = 5000

// loadActivePlaybooks 取活跃卡片用于内存打分。表是人工/任务累积规模（千级以内），
// 打分放在 Go 里是为了让"为什么命中"可读、可测，而不是一条难调的 SQL。
func (s *AssetStore) loadActivePlaybooks(limit int) ([]*Playbook, error) {
	if limit <= 0 || limit > maxPlaybookMatchScan {
		limit = maxPlaybookMatchScan
	}
	rows, err := s.db.Query(`SELECT `+playbookCols+` FROM attack_playbooks
WHERE status='active' ORDER BY successes DESC, updated_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*Playbook, 0, limit)
	for rows.Next() {
		p, err := scanPlaybook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// MatchPlaybooks 按给定指纹匹配活跃卡片（lookup_playbooks / 自动验证用）。
// limit<=0 表示返回全部命中，不再用固定小上限截断；调用方需要上下文预算时自行裁剪。
func (s *AssetStore) MatchPlaybooks(fp PlaybookFingerprint, limit int) ([]PlaybookMatch, error) {
	cards, err := s.loadActivePlaybooks(0)
	if err != nil {
		return nil, err
	}
	sig := signalsFromFingerprint(fp)
	out := make([]PlaybookMatch, 0, 8)
	for _, p := range cards {
		if score := scorePlaybook(p, sig); score > 0 {
			out = append(out, PlaybookMatch{Playbook: *p, Score: score})
		}
	}
	rankMatches(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// MatchTechniquePlaybooks 按障碍标签/关键词/技术栈检索活跃的「技巧卡」。
// 与指纹匹配不同：过程技巧（WAF/CDN/人机验证绕过等）可能没有强 favicon/技术指纹，
// 只要有 barrier 或关键词命中即可作为先验；结果按 barrier 命中数、技术栈重合度、
// 成功率、最近验证时间排序。
func (s *AssetStore) MatchTechniquePlaybooks(barriers []string, q string, technologies []string, limit int) ([]PlaybookMatch, error) {
	if limit <= 0 || limit > 20 {
		limit = 5
	}
	wantBarriers := NormalizePlaybookBarriers(barriers)
	q = strings.ToLower(strings.TrimSpace(q))
	wantTechs := map[string]bool{}
	for _, t := range technologies {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" {
			wantTechs[t] = true
		}
	}
	if len(wantBarriers) == 0 && q == "" && len(wantTechs) == 0 {
		return nil, nil
	}
	wantBarrierSet := map[string]bool{}
	for _, b := range wantBarriers {
		wantBarrierSet[b] = true
	}
	cards, err := s.loadActivePlaybooks(0)
	if err != nil {
		return nil, err
	}
	out := make([]PlaybookMatch, 0, limit)
	for _, p := range cards {
		if p.CardKind != PlaybookCardTechnique {
			continue
		}
		score := 0
		for _, b := range p.Barriers {
			if wantBarrierSet[b] {
				score += 30
			}
		}
		if len(wantTechs) > 0 {
			fpTechs := p.Fingerprint.Normalize().Technologies
			for _, t := range fpTechs {
				if !wantTechs[t] {
					continue
				}
				if isGenericTechKey(matchTechKey(t)) {
					score += 5
				} else {
					score += 15
				}
			}
		}
		if q != "" {
			hay := strings.ToLower(p.Title + "\n" + p.Summary + "\n" + p.Steps + "\n" + p.TechniqueKey + "\n" + strings.Join(p.Barriers, " "))
			if !strings.Contains(hay, q) {
				continue
			}
			score += 10
		}
		if len(wantBarriers) > 0 && score < 30 && q == "" {
			// 指定了 barrier 时，没有 barrier 命中的技巧卡不要混入。
			continue
		}
		if score <= 0 {
			continue
		}
		out = append(out, PlaybookMatch{Playbook: *p, Score: score})
	}
	rankMatches(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// PlaybookFamilyStats 按 technique_key 聚合活跃卡片：同一"族"里其他目标上的成败，
// 是"这道打法真能用"的更强证据（单卡可能只是运气）。调用方只在族内 >1 张时展示。
func (s *AssetStore) PlaybookFamilyStats(techniqueKey string) (cards, successes, failures int, err error) {
	techniqueKey = strings.TrimSpace(techniqueKey)
	if techniqueKey == "" {
		return 0, 0, 0, nil
	}
	err = s.db.QueryRow(`SELECT count(*), COALESCE(sum(successes),0), COALESCE(sum(failures),0)
FROM attack_playbooks WHERE technique_key=$1 AND status=$2`, techniqueKey, PlaybookStatusActive).
		Scan(&cards, &successes, &failures)
	return
}

// maxTaskPlaybookCandidateAssets 是自动验证意图锚定的单卡资产数量上限。卡片按
// 单资产匹配分排序，只带走最强的一批资产，避免同一指纹出现在大量子域时把意图
// payload 撑爆；其余同指纹资产仍会出现在任务范围内，worker 可通过 list_assets 查看。
const maxTaskPlaybookCandidateAssets = 8

type taskPlaybookAssetSignal struct {
	id    int64
	label string
	sig   playbookSignals
}

// MatchPlaybooksForTaskCandidates 用本任务范围内**每台 service 资产的真实指纹**
// 逐卡打分，返回卡片级候选和命中的资产 id 列表。与旧的 TaskFingerprint 聚合匹配
// 相比，它要求卡片的强信号确实落在某一台资产上（不会因为 A 资产有技术栈、B 资产
// 有端口就拼出跨资产假命中），同时给自动验证意图提供具体锚点。
// limit<=0 返回全部命中卡片。
func (s *AssetStore) MatchPlaybooksForTaskCandidates(taskID int64, limit int) ([]PlaybookCandidate, error) {
	if taskID <= 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`WITH `+scopeTargetCTE+`
SELECT a.id, COALESCE(a.url,''), COALESCE(a.domain,''), COALESCE(a.ip,''),
       COALESCE(array_to_json(a.technologies)::text,'[]'), COALESCE(a.favicon_mmh3,''),
       COALESCE(a.service_name,''), COALESCE(a.port,0), COALESCE(a.page_title,'')
FROM assets a
WHERE a.type='service' AND a.id IN (SELECT id FROM target)
ORDER BY a.last_seen DESC, a.id DESC
LIMIT 2000`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	assets := make([]taskPlaybookAssetSignal, 0, 16)
	for rows.Next() {
		var (
			id                          int64
			rawURL, domain, ip, techRaw string
			favicon, service, title     string
			port                        int
		)
		if err := rows.Scan(&id, &rawURL, &domain, &ip, &techRaw, &favicon, &service, &port, &title); err != nil {
			continue
		}
		var techs []string
		_ = json.Unmarshal([]byte(techRaw), &techs)
		fp := PlaybookFingerprint{
			Technologies: techs, FaviconMMH3: favicon, ServiceName: service, Port: port, PageTitle: title,
		}.Normalize()
		label := strings.TrimSpace(rawURL)
		if label == "" {
			label = strings.TrimSpace(domain)
		}
		if label == "" {
			label = strings.TrimSpace(ip)
		}
		if label == "" {
			label = fmt.Sprintf("资产 #%d", id)
		}
		assets = append(assets, taskPlaybookAssetSignal{id: id, label: label, sig: signalsFromFingerprint(fp)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(assets) == 0 {
		return nil, nil
	}
	cards, err := s.loadActivePlaybooks(0)
	if err != nil {
		return nil, err
	}
	out := make([]PlaybookCandidate, 0, 8)
	for _, p := range cards {
		if p == nil {
			continue
		}
		cardFp := p.Fingerprint.Normalize()
		type scoredAsset struct {
			id    int64
			score int
			label string
		}
		var hits []scoredAsset
		for _, a := range assets {
			if sc := scorePlaybookFingerprint(cardFp, a.sig); sc > 0 {
				hits = append(hits, scoredAsset{id: a.id, score: sc, label: a.label})
			}
		}
		if len(hits) == 0 {
			continue
		}
		sort.SliceStable(hits, func(i, j int) bool {
			if hits[i].score != hits[j].score {
				return hits[i].score > hits[j].score
			}
			return hits[i].id < hits[j].id
		})
		maxIDs := len(hits)
		if maxIDs > maxTaskPlaybookCandidateAssets {
			maxIDs = maxTaskPlaybookCandidateAssets
		}
		ids := make([]int64, 0, maxIDs)
		for _, h := range hits[:maxIDs] {
			ids = append(ids, h.id)
		}
		out = append(out, PlaybookCandidate{
			PlaybookMatch: PlaybookMatch{Playbook: *p, Score: hits[0].score},
			AssetIDs:      ids,
			PrimaryAsset:  hits[0].label,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return playbookMatchBefore(out[i].PlaybookMatch, out[j].PlaybookMatch)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// MatchPlaybooksForTask 用本任务范围内资产的真实指纹匹配（态势注入用）。
// limit<=0 返回全部命中，避免"只读 2 张卡"把增长中的打法库截断。
func (s *AssetStore) MatchPlaybooksForTask(taskID int64, limit int) ([]PlaybookMatch, error) {
	candidates, err := s.MatchPlaybooksForTaskCandidates(taskID, 0)
	if err != nil {
		return nil, err
	}
	if limit > 0 && len(candidates) > limit {
		candidates = candidates[:limit]
	}
	out := make([]PlaybookMatch, 0, len(candidates))
	for _, c := range candidates {
		out = append(out, c.PlaybookMatch)
	}
	return out, nil
}

// TaskCompanyName 取任务关联的第一个企业名（打法卡片的来源客户，审计用）。
func (s *AssetStore) TaskCompanyName(taskID int64) string {
	if taskID <= 0 {
		return ""
	}
	var name string
	_ = s.db.QueryRow(`SELECT COALESCE(c.name,'') FROM task_scope ts
JOIN companies c ON c.id = ts.company_id
WHERE ts.task_id=$1 AND ts.kind='company' ORDER BY ts.id LIMIT 1`, taskID).Scan(&name)
	return name
}

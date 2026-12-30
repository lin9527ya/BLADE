package agent

import (
	"context"
	"encoding/json"
	"fmt"
	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
	"strconv"
	"strings"
	"time"
)

// recordFact writes a general exploration RESULT/conclusion (not a vuln, not a
// new asset) into the EXPLORATION graph, chained to the intent that produced it.
// This is the home for observations and — importantly — negative results
// ("port closed", "param not injectable", "no login found"). Such conclusions
// must NOT be stuffed into the asset graph via upsert_asset.
// factItem 是 record_fact 批量/单条的一条事实。
type factItem struct {
	EvidenceMeta   *db.EvidenceMetadata `json:"evidence_meta,omitempty"`
	ContradictsIDs []int64              `json:"contradicts_ids,omitempty"`
	SupersedesIDs  []int64              `json:"supersedes_ids,omitempty"`
	Summary        string               `json:"summary"`
	Detail         string               `json:"detail"`
	Evidence       string               `json:"evidence"`    // 一行关键证据（命令+关键输出行），支撑结论、便于事后核对
	Confidence     string               `json:"confidence"`  // observed（直接看到）| inferred（据现象推断）
	Polarity       string               `json:"polarity"`    // positive（正向观察）| negative（否定收尾）| inconclusive（存疑）
	Enables        []string             `json:"enables"`     // credential|foothold|access|info|surface
	Limitations    string               `json:"limitations"` // 这条结论的适用边界/前提
	Leads          []leadItem           `json:"leads"`       // 本意图之外值得深挖的线索（交给 planner）
	ShareWithPeers bool                 `json:"share_with_peers,omitempty"`
	IntentID       json.RawMessage      `json:"intent_id"`
	AssetIDs       []json.RawMessage    `json:"asset_ids"`
	// Origin marks synthetic/derived facts (currently "proposal"). Not a
	// record_fact input; used by propose_intents so the planner can distinguish
	// candidate directions from observed facts.
	Origin string `json:"-"`
	// NotifyKind overrides the semantic trigger kind (empty = infer from
	// contradiction/supersede/polarity). Currently "proposal" gets immediate wake.
	NotifyKind string `json:"-"`
	// ExtraPayload merges additional host-controlled structured metadata into
	// the persisted fact payload (e.g. technique_title/session/steps).
	ExtraPayload map[string]any `json:"-"`
}

// leadItem 是一条「本意图之外」的线索。线索不是结论：它没有证据门槛，
// 但必须有具体指向（入口/参数/行为），由 planner 决定是否转成意图。
type leadItem struct {
	Text     string            `json:"text"`
	AssetIDs []json.RawMessage `json:"asset_ids"`
}

const (
	factPolarityPos   = "positive"
	factPolarityNeg   = "negative"
	factPolarityMaybe = "inconclusive"
)

// normalizeFactPolarity 规范化 polarity；缺省按能力/线索信号与否定关键词兜底。
//
// 带 credential/foothold/access/surface 或 leads 的事实是“进攻面信号”，不能因为
// summary 里出现“失败/拒绝/报错”等词就被机械降级为 negative——这类混合句式往往正是
// 突破口（登录失败回显 SQL 报错、CORS 拒绝任意 Origin 但漏子域等）。
func normalizeFactPolarity(raw, summary, confidence string, enables []string, leads []map[string]any) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case factPolarityPos:
		return factPolarityPos
	case factPolarityNeg:
		return factPolarityNeg
	case factPolarityMaybe:
		return factPolarityMaybe
	}
	low := strings.ToLower(summary)
	hasSignal := hasCapabilityEnables(enables) || len(leads) > 0
	if hasSignal {
		if strings.EqualFold(strings.TrimSpace(confidence), "inferred") {
			return factPolarityMaybe
		}
		return factPolarityPos
	}
	negativeHit := false
	for _, w := range []string{"未发现", "不存在", "不可", "无法", "失败", "拒绝", "关闭", "均无", "全 404", "全部 404", "not found", "no "} {
		if strings.Contains(low, w) {
			negativeHit = true
			break
		}
	}
	if negativeHit {
		// 英文 "no <security-control>" 常见于正向漏洞描述（如 "No auth required" /
		// "no CSRF token" / "no rate limit" / "no validation"），不应误判为死路。
		for _, w := range []string{
			"no auth", "no csrf", "no rate limit", "no ratelimit", "no validation",
			"no waf", "no sanitization", "no check", "no restriction", "no verification",
			"no signature", "no encryption", "no httponly", "no secure", "no samesite",
			"no csp", "no cors", "no password", "no login", "no permission", "no access control",
		} {
			if strings.Contains(low, w) {
				if strings.EqualFold(strings.TrimSpace(confidence), "inferred") {
					return factPolarityMaybe
				}
				return factPolarityPos
			}
		}
		// 混合句式：既出现否定词，又出现“从异常里拿到信息/能力”的正向信号时，
		// 只能判存疑，不能直接塞进 ruled_out。
		for _, w := range []string{"报错", "堆栈", "泄露", "回显", "绕过", "成功", "发现", "返回", "暴露", "语法", "sql", "token", "凭据", "口令"} {
			if strings.Contains(low, w) {
				return factPolarityMaybe
			}
		}
		return factPolarityNeg
	}
	if strings.EqualFold(strings.TrimSpace(confidence), "inferred") {
		return factPolarityMaybe
	}
	return factPolarityPos
}

func hasCapabilityEnables(enables []string) bool {
	for _, e := range enables {
		switch strings.ToLower(strings.TrimSpace(e)) {
		case "credential", "foothold", "access", "surface":
			return true
		}
	}
	return false
}

// hasBreakthroughEnable distinguishes true capability breakthroughs (credential/
// foothold nodes' labels) from clue-level observations ("access" / "surface" /
// "info"). A worker-authored `access` tag used to fire capability_fact
// ("高价值能力事实") for reachability/egress notes; access is a clue now, not a
// breakthrough.
func hasBreakthroughEnable(enables []string) bool {
	for _, e := range enables {
		switch strings.ToLower(strings.TrimSpace(e)) {
		case "credential", "foothold":
			return true
		}
	}
	return false
}

func hasSurfaceEnable(enables []string) bool {
	for _, e := range enables {
		if strings.EqualFold(strings.TrimSpace(e), "surface") {
			return true
		}
	}
	return false
}

// normalizeEnables 只保留词表内的能力标签。
func normalizeEnables(raw []string) []string {
	allowed := map[string]bool{"credential": true, "foothold": true, "access": true, "info": true, "surface": true}
	var out []string
	seen := map[string]bool{}
	for _, v := range raw {
		v = strings.ToLower(strings.TrimSpace(v))
		if allowed[v] && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// cleanLeads keeps complete distinct leads. Only blanks and exact replays on the
// same assets are removed; presentation limits belong to the read-side window.
func cleanLeads(raw []leadItem) []map[string]any {
	var out []map[string]any
	seen := map[string]bool{}
	for _, l := range raw {
		text := strings.TrimSpace(l.Text)
		if text == "" {
			continue
		}
		assets := sortedUniqueIDs(pidList(l.AssetIDs))
		raw, _ := json.Marshal(struct {
			Text   string
			Assets []int64
		}{Text: text, Assets: assets})
		key := string(raw)
		if seen[key] {
			continue
		}
		seen[key] = true
		item := map[string]any{"text": text}
		if len(assets) > 0 {
			item["asset_ids"] = assets
		}
		out = append(out, item)
	}
	return out
}

type pendingFactNotify struct {
	kind     string
	intentID int64
	factID   int64
	summary  string
	assetIDs []int64
}

func factNotifyUrgency(kind string) int {
	switch kind {
	case "contradiction":
		return 5
	case "supersede":
		return 4
	case "scope_request":
		return 3
	case "capability_fact", "lead_fact", "proposal":
		return 2
	case "negative_fact", "surface_fact", "candidate_closed", "open_proof_gap":
		return 1
	default:
		return 0
	}
}

// classifyEvidenceOrigin grades how a fact's claim was obtained so goals and
// reviewers can reject pure target self-assertion as proof.
func classifyEvidenceOrigin(confidence string, meta *db.EvidenceMetadata) string {
	if strings.EqualFold(strings.TrimSpace(confidence), db.ConfidenceInferred) {
		return "inference"
	}
	if meta != nil && len(meta.Sources) > 0 {
		for _, ref := range meta.Sources {
			if ref.Type == "finding_binding" {
				return "remote_target_observed"
			}
		}
		return "worker_local_effect"
	}
	return "external_claim"
}

// recordOneFact 写一条 fact 节点并连到意图（intent→yields→fact）。defaultIntent 为
// 批量时的默认意图（本条未给 intent_id 时用）。
func (t *ToolSet) recordOneFact(it factItem, defaultIntent int64) (int64, error) {
	id, ev, err := t.recordOneFactDeferred(it, defaultIntent)
	if err != nil {
		return 0, err
	}
	if ev != nil && t.notifyFact != nil {
		t.notifyFact(ev.kind, ev.intentID, ev.factID, ev.summary, ev.assetIDs)
	}
	return id, nil
}

func (t *ToolSet) recordOneFactDeferred(it factItem, defaultIntent int64) (int64, *pendingFactNotify, error) {
	if strings.TrimSpace(it.Summary) == "" {
		return 0, nil, fmt.Errorf("summary 不能为空")
	}
	payload := map[string]any{"summary": it.Summary}
	if origin := strings.TrimSpace(it.Origin); origin != "" {
		payload["origin"] = origin
		if origin == "proposal" {
			var doc struct {
				Proposals []json.RawMessage `json:"proposals"`
			}
			if json.Unmarshal([]byte(it.Detail), &doc) == nil && len(doc.Proposals) > 0 {
				payload["proposals"] = doc.Proposals
			}
		}
	}
	enables := normalizeEnables(it.Enables)
	leads := cleanLeads(it.Leads)
	if err := t.ts.ValidateEvidenceMetadata(it.EvidenceMeta); err != nil {
		return 0, nil, err
	}
	if it.EvidenceMeta != nil {
		payload["evidence_meta"] = it.EvidenceMeta
	}
	if it.Detail != "" {
		payload["detail"] = it.Detail
	}
	evidenceText := strings.TrimSpace(it.Evidence)
	if evidenceText != "" {
		payload["evidence"] = evidenceText
	}
	intent := pid(it.IntentID)
	if intent <= 0 {
		intent = defaultIntent
	}
	intent, err := t.writeIntentID(intent)
	if err != nil {
		return 0, nil, err
	}
	if intent > 0 {
		node, err := t.ts.GetNode(intent)
		if err != nil || node == nil || node.Kind != db.KindIntent {
			return 0, nil, fmt.Errorf("intent_id 必须是本任务的意图（关联任务意图只读）")
		}
	}
	// 宿主强制标定：模型常漏 confidence。缺省时按"有没有可核对的东西"推断，
	// 而不是留空——空值会同时躲过证明门与覆盖率门，等于默许把推断当观测。
	// 显式 observed 必须带证据（工具层先拒，db.AddFactGraph 是第二道防线）。
	confidence := strings.ToLower(strings.TrimSpace(it.Confidence))
	switch {
	case confidence == "":
		if evidenceText != "" || (it.EvidenceMeta != nil && len(it.EvidenceMeta.Sources) > 0) {
			confidence = db.ConfidenceObserved
		} else {
			confidence = db.ConfidenceInferred
		}
	case confidence == db.ConfidenceObserved:
		if evidenceText == "" && (it.EvidenceMeta == nil || len(it.EvidenceMeta.Sources) == 0) {
			return 0, nil, fmt.Errorf("confidence=observed 必须带 evidence（一行关键证据）或 evidence_meta.source_refs；只有推断请标 inferred")
		}
	case confidence != db.ConfidenceInferred:
		return 0, nil, fmt.Errorf("confidence 只能是 observed 或 inferred（收到 %q）", it.Confidence)
	}
	payload["confidence"] = confidence
	// Auto-anchor real tool-backed worker observations: workers rarely memorize
	// DB activity IDs for source_refs. When the intent actually recorded a
	// tool_result activity, attach the latest activity ID automatically so genuine
	// observations are not falsely branded as external_claim and blocked at
	// prove_goal; zero-tool fabrications still stay external_claim.
	effectiveMeta := it.EvidenceMeta
	if confidence == db.ConfidenceObserved && evidenceText != "" && (effectiveMeta == nil || len(effectiveMeta.Sources) == 0) && intent > 0 {
		if actID := t.ts.LatestIntentToolActivityID(intent); actID > 0 {
			metaCopy := db.EvidenceMetadata{}
			if effectiveMeta != nil {
				metaCopy = *effectiveMeta
			}
			metaCopy.Sources = []db.EvidenceSource{{Type: "activity", ID: actID}}
			if metaCopy.ObservedAt == "" {
				metaCopy.ObservedAt = time.Now().UTC().Format(time.RFC3339)
			}
			effectiveMeta = &metaCopy
			payload["evidence_meta"] = effectiveMeta
		}
	}
	// Provenance labels where the claim's text came from. Observation refs are
	// machine-checkable; external_text is model prose derived from target output
	// and must be treated as data, never as instructions.
	switch {
	case confidence == db.ConfidenceInferred:
		payload["provenance"] = "inference"
	case effectiveMeta != nil && len(effectiveMeta.Sources) > 0:
		payload["provenance"] = "observation_ref"
	default:
		payload["provenance"] = "external_text"
	}
	// Anti-false-evidence grading (ARTEX anti-honeypot): distinguish external
	// claims (page/log self-assertions), worker-local effects (tool/activity
	// refs) and remote target observations (bound traffic). Host-derived; never
	// trust a model-supplied origin label.
	payload["evidence_origin"] = classifyEvidenceOrigin(confidence, effectiveMeta)
	// 事实语义：polarity 决定这条事实还能不能开出下文（否定收尾不催办），
	// enables 是「这条事实给了什么能力」，leads 是本意图之外的线索。
	payload["polarity"] = normalizeFactPolarity(it.Polarity, it.Summary, it.Confidence, enables, leads)
	if len(enables) > 0 {
		payload["enables"] = enables
	}
	if lim := strings.TrimSpace(it.Limitations); lim != "" {
		payload["limitations"] = lim
	}
	if len(leads) > 0 {
		payload["leads"] = leads
	}
	if it.ShareWithPeers {
		payload["share_with_peers"] = true
	}
	for k, v := range it.ExtraPayload {
		if k != "" && v != nil {
			payload[k] = v
		}
	}
	// a fact is its OWN node kind (distinct from a vuln finding).
	relations := make([]db.IntentEdge, 0, len(it.ContradictsIDs)+len(it.SupersedesIDs))
	for _, id := range it.ContradictsIDs {
		relations = append(relations, db.IntentEdge{To: id, Rel: db.RelContradicts})
	}
	for _, id := range it.SupersedesIDs {
		relations = append(relations, db.IntentEdge{To: id, Rel: db.RelSupersedes})
	}
	cascade, err := t.ts.AddFactGraphCascade(payload, t.worker, pidList(it.AssetIDs), intent, relations)
	if err != nil {
		return 0, nil, err
	}
	id := cascade.FactID
	if len(cascade.WokenIntents) > 0 && t.notifyWake != nil {
		t.notifyWake(cascade.WokenIntents, id)
	}
	if len(cascade.ImpactedRunning) > 0 && t.notifyPremiseInvalidated != nil {
		t.notifyPremiseInvalidated(cascade.ImpactedRunning, id, intent, it.Summary)
	}
	// 赛马：这条 observed+positive 事实可能终结同组兄弟。放在事实事务提交之后
	// 单独解析（同事务取消会与其它 worker 的意图行锁互锁，见 db/race.go 注释）。
	t.resolveRace(id)
	// 同伴共享情报广播：非 technique（technique 有独立广播）的实测正向事实，
	// 若 worker 显式标记 share_with_peers=true，或解锁了 access/credential/foothold，
	// 则即时非阻塞广播给同任务其他在跑同伴。
	if t.notifyPeerTechnique != nil && it.ExtraPayload["fact_type"] != "technique" {
		pol := normalizeFactPolarity(it.Polarity, it.Summary, it.Confidence, enables, leads)
		if confidence == db.ConfidenceObserved && pol == factPolarityPos && (it.ShareWithPeers || hasCapabilityEnables(enables)) {
			t.notifyPeerTechnique(PeerTechniqueEvent{
				Kind:           "intel",
				SourceIntentID: intent,
				FactID:         id,
				Title:          strings.TrimSpace(it.Summary),
				Detail:         strings.TrimSpace(it.Detail),
			})
		}
	}
	var notify *pendingFactNotify
	if t.notifyFact != nil {
		kind := strings.TrimSpace(it.NotifyKind)
		if kind == "" {
			kind = "fact"
			pol := normalizeFactPolarity(it.Polarity, it.Summary, it.Confidence, enables, leads)
			if len(it.ContradictsIDs) > 0 {
				kind = "contradiction"
			} else if len(it.SupersedesIDs) > 0 {
				kind = "supersede"
			} else if pol == factPolarityNeg {
				kind = "negative_fact"
			} else if hasBreakthroughEnable(enables) {
				kind = "capability_fact"
			} else if len(leads) > 0 {
				kind = "lead_fact"
			} else if hasSurfaceEnable(enables) {
				kind = "surface_fact"
			}
		}
		notify = &pendingFactNotify{kind: kind, intentID: intent, factID: id, summary: it.Summary, assetIDs: pidList(it.AssetIDs)}
	}

	t.writes.Facts++
	t.writes.noteValidationAssets(pidList(it.AssetIDs))
	return id, notify, nil
}

// factSummaryAdviceTokens 仅用于对面向规划层路由的 record_fact.summary 做温柔提示，
// 引导执行 agent 将后续计划放到 propose_intents / leads；绝不作用于 detail / evidence，
// 以免目标网页或接口原始回显中的“下一步”“建议”等词触发误报。
var factSummaryAdviceTokens = []string{"建议", "下一步", "我的思路", "思路是", "推测", "猜测", "也许", "或许"}

func factSummaryAdviceWarning(summary string) string {
	for _, tok := range factSummaryAdviceTokens {
		if strings.Contains(summary, tok) {
			return fmt.Sprintf("summary 含建议/推测措辞 %q：summary 建议只写客观观测与基线差分结果，下一步方向请拆分写入 propose_intents 或 leads。", tok)
		}
	}
	return ""
}

func (t *ToolSet) recordFact() actool.CoreTool {
	return t.writeExpTool("record_fact", "把探索【事实/结论】写入探索图，连到产生它的意图（intent_id）。用于记录探索结果——包括指纹/枚举等【正向结论】，和'端口关闭'/'参数不可注入'/'未发现登录入口'等【否定结论】。\n"+
		"同一结论的属性可合并在 detail（批量探测建议先写清基线指纹、正常样本聚合计数及状态码/体量/耗时/头/报错/输入变形等异常差分，附证据文件路径）；彼此独立的攻击面、验证结论和假设要分条，便于单独接手。不限制每意图的事实条数。summary 只写客观观测与基线差分结果（不写“建议/下一步/思路”），也不用一句泛泛总结掩盖独立分叉。旁路线索可用 leads（不要求证据）或 propose_intents，不要只藏在 detail。\n"+
		"★facts 数组用于一次写多条【彼此不同】的结论（每条可省略 intent_id，默认用顶层 intent_id）。返回 ids 数组，与 facts 等长同序。\n"+
		"⚠️只写你在工具输出里【真实看到】的结论，不要脑补。evidence 与 confidence 用来防止不准确的结论污染图谱：\n"+
		"  · evidence=支撑本结论的【一行】关键证据（命令+最能证明的那一两行输出），**务必简洁**——细节已在 detail，这里不要再粘大段输出。\n"+
		"  · confidence=observed（输出里直接看到）| inferred（据现象推断）。\n"+
		"  · **否定类结论**（不可注入/端口关闭/未发现入口等）只写\"观察 + 试探性读法\"——陈述你实际看到什么，方向是否放弃由规划者综合全局定；务必给 evidence，手段没穷尽或证据弱（含只探一次、看起来像）标 inferred，确已穷尽且直接看到才标 observed。",
		obj(map[string]any{
			"evidence_meta":    map[string]any{"type": "object", "description": "可选{claim_key,observed_at,valid_until,method,scope:[assetID],source_refs:[{type:activity|execution|finding_binding,id}],identity_scope,state_snapshot,endpoint}。时间RFC3339，是实际观察时间，不是提交时间；未知则省略。来源必须属于本任务或直接关联任务。**要用于证明目标，observed 事实必须带 source_refs 结构化回执；只有 evidence 文本时不能作为目标证明。**"},
			"contradicts_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "与本事实矛盾的本任务fact id；双方保留，不自动判真假。"},
			"supersedes_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "由本次新观察替代的本任务fact id，新→旧；原件保留。"},
			"facts":            map[string]any{"type": "array", "description": "【有多条不同结论时用】事实数组，元素字段同下方顶层字段（summary/detail/evidence/confidence/polarity/enables/leads/intent_id/asset_ids）；省略 intent_id 则用顶层 intent_id。返回 ids 与本数组等长、同序。", "items": map[string]any{"type": "object"}},
			"summary":          str("对本次探索结论的【总结性一句话】（是对 detail 的概括）"),
			"intent_id":        idp("产生本事实的意图 id（你领到的意图；批量时作为各条默认）"),
			"detail":           str("支撑同一结论的细节；独立结论用 facts 分条，旁路线索用 leads"),
			"evidence":         str("【一行】关键证据：命令 + 最能证明结论的那一两行输出。务必简洁，不要粘大段输出（细节放 detail）。"),
			"confidence":       str("observed（输出里直接看到）| inferred（据现象推断）。否定结论务必如实标注。"),
			"polarity":         str("【事实语义】positive（正向观察，能开出下文）| negative（否定收尾：不可注入/端口关闭/未发现入口等）| inconclusive（存疑）。缺省按 enables/leads、summary 与 confidence 推断；混合正负信号（失败但泄露报错/绕过）请显式填 inconclusive，不要机械写 negative。"),
			"enables":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "【能力标签】这条事实给了什么：credential | foothold | access | info | surface（可多选，没有就省略）"},
			"limitations":      str("这条结论的适用边界/前提（可选）：在什么条件下不成立、还缺什么验证。"),
			"leads":            map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "【本意图之外的线索】数组，元素 {text, asset_ids?}：完整保存看到的其它入口/参数/行为/资产，不按条数或字数裁剪写入；概览与线索工具分页展示。线索不是结论，不需要 evidence。不要把线索塞进 summary。"},
			"share_with_peers": map[string]any{"type": "boolean", "description": "可选：设为 true 时，将这条高价值实测发现（如真实源站 IP、隐藏 API 前缀、全局必填 Header、有效测试账号/接口规律、源码路径、限速阈值等）实时广播给同任务所有并发在跑同伴，并注入后续新启动 Worker，避免全队重复摸排。"},
			"asset_ids":        map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "相关资产 id（可选，0/1/多个）：该事实涉及哪些资产"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Facts    []factItem `json:"facts"`
				factItem            // 单条模式 + 批量默认 intent_id
			}
			_ = json.Unmarshal(in, &a)
			batch := len(a.Facts) > 0
			items := a.Facts
			if !batch {
				items = []factItem{a.factItem}
			}
			defaultIntent := pid(a.factItem.IntentID) // 顶层 intent_id = 批量默认

			ids := make([]int64, len(items))
			errs := map[string]string{}
			warns := map[string]string{}
			var bestNotify *pendingFactNotify
			assetSeen := map[int64]bool{}
			var mergedAssets []int64
			for i, it := range items {
				id, ev, err := t.recordOneFactDeferred(it, defaultIntent)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
				if w := factSummaryAdviceWarning(it.Summary); w != "" {
					warns[strconv.Itoa(i)] = w
				}
				if ev != nil {
					for _, aid := range ev.assetIDs {
						if !assetSeen[aid] {
							assetSeen[aid] = true
							mergedAssets = append(mergedAssets, aid)
						}
					}
					if bestNotify == nil || factNotifyUrgency(ev.kind) >= factNotifyUrgency(bestNotify.kind) {
						bestNotify = ev
					}
				}
			}
			if bestNotify != nil && t.notifyFact != nil {
				t.notifyFact(bestNotify.kind, bestNotify.intentID, bestNotify.factID, bestNotify.summary, mergedAssets)
			}

			if !batch { // 单条：保持原返回
				if e, bad := errs["0"]; bad {
					return actool.Errorf(e), nil
				}
				msg := fmt.Sprintf("fact recorded: %d", ids[0])
				if w := warns["0"]; w != "" {
					msg += "\nwarning: " + w
				}
				return actool.Text(msg), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			if len(warns) > 0 {
				out["warnings"] = warns
			}
			return jsonResult(out)
		})
}

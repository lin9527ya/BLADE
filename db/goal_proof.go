package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// GoalProofOutcome describes what ProveGoal committed. The goal counts are read
// in the same transaction as the state change, so callers can decide whether the
// task is settled without racing a concurrent abandon/edit.
type GoalProofOutcome struct {
	GoalID         int64
	EvidenceID     int64
	EvidenceKind   string
	AlreadyMet     bool
	TotalGoals     int
	OpenGoals      int
	MetGoals       int
	AbandonedGoals int
}

// ProveGoal atomically records an evidence --proves--> goal edge and, when the
// goal is still open, flips it to met. The proof reason is persisted with both
// writes: per-edge attrs (why this evidence supports the goal) and the goal
// payload (why it first became met).
//
// Why one transaction instead of Link + SetNodeState: the two writes are one
// claim. An edge committed against an open goal leaves the graph saying
// "proved" while the task still looks unfinished; a met goal with no edge
// leaves the report unable to show what proved it. Both halves must commit
// together, and every failure must be returned to the caller instead of being
// logged and swallowed.
//
// This is not a universal semantic predicate — quantified acceptance (coverage,
// privileges, counts) remains the planner's judgement. But an unexplained "met"
// is not auditable, so reason is mandatory.
// GoalProofOptions carries the explicit escape hatch for evidence that cannot
// be traced to a goal-linked intent (cross-branch/cross-task material). It is
// recorded on the proof refs and edge attrs for audit.
type GoalProofOptions struct {
	External    bool
	CrossBranch bool
}

// ProveGoal is the legacy proof path (no external evidence flag).
func (s *ExplorationStore) ProveGoal(goalID, evidenceID int64, reason string) (*GoalProofOutcome, error) {
	return s.ProveGoalWithOptions(goalID, evidenceID, reason, GoalProofOptions{})
}

// ProveGoalWithOptions records an evidence --proves--> goal edge and flips the
// goal to met. Unlike the legacy path it validates that the evidence is actually
// usable for this goal: confirmed/active material, no superseding edge, and (when
// the goal has spawns intents) reachability from one of those intents unless the
// caller explicitly marks it external. Locks are taken evidence→goal so a
// concurrent retraction cannot leave a met goal backed by withdrawn evidence.
func (s *ExplorationStore) ProveGoalWithOptions(goalID, evidenceID int64, reason string, opts GoalProofOptions) (*GoalProofOutcome, error) {
	if goalID <= 0 || evidenceID <= 0 {
		return nil, fmt.Errorf("goal_id 和 evidence_id 必填")
	}
	reason = strings.TrimSpace(utf8Clean(reason))
	if reason == "" {
		return nil, fmt.Errorf("reason 必填：写清这个证据为什么满足该目标")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Evidence first, then goal: invalidation hooks use the same order.
	var evidenceKind, evidenceState string
	var sourceID, materialVersion int64
	var findingID, findingVersion sql.NullInt64
	var findingStatus, findingSeverity, findingVulnClass, findingName, findingSummary sql.NullString
	var evidenceConfidence string
	var evidencePayload []byte
	var showReason bool
	err = tx.QueryRow(`SELECT n.kind,n.exploration_id,n.state,n.proof_material_version,f.id,f.evidence_version,f.status,
    COALESCE(n.payload->>'confidence',''), n.payload, COALESCE(f.severity,''),
    COALESCE(f.vulnclass,''), COALESCE(f.name,''), COALESCE(f.summary,''),
    goal_review_reason_visible(n.kind,$3,n.payload,f.evidence)
FROM exploration_nodes n LEFT JOIN LATERAL (
  SELECT id,evidence_version,status,severity,vulnclass,name,summary,evidence FROM findings WHERE n.kind='finding' AND node_id=n.id
      AND exploration_id=n.exploration_id ORDER BY id DESC LIMIT 1
) f ON true
WHERE n.id=$1 AND (
  n.exploration_id=$2 OR n.exploration_id IN (
    SELECT source.exploration_id FROM tasks owner
    JOIN task_relations relation ON relation.task_id=owner.id
    JOIN tasks source ON source.id=relation.source_task_id AND source.deleted_at IS NULL
    WHERE owner.exploration_id=$2 AND owner.deleted_at IS NULL
  )
) FOR SHARE OF n`, evidenceID, s.expID, reason).Scan(&evidenceKind, &sourceID, &evidenceState, &materialVersion, &findingID, &findingVersion, &findingStatus, &evidenceConfidence, &evidencePayload, &findingSeverity, &findingVulnClass, &findingName, &findingSummary, &showReason)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("evidence_id 必须是本任务或直接关联任务的事实/漏洞/据点/凭据节点")
	}
	if err != nil {
		return nil, err
	}
	switch evidenceKind {
	case KindFact, KindFinding, KindFoothold, KindCredential:
	default:
		return nil, fmt.Errorf("evidence_id 必须是事实/漏洞/据点/凭据节点（收到 %q）", evidenceKind)
	}
	if evidenceKind == KindFinding {
		var locked sql.NullString
		err := tx.QueryRow(`SELECT status FROM findings
WHERE node_id=$1 AND exploration_id=$2 ORDER BY id DESC LIMIT 1 FOR SHARE`, evidenceID, s.expID).Scan(&locked)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if locked.Valid {
			findingStatus = locked
		}
	}

	var goalKind, goalState string
	var goalVersion int64
	var goalPayload []byte
	if err := tx.QueryRow(`SELECT kind,state,content_version,payload FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 FOR UPDATE`, goalID, s.expID).Scan(&goalKind, &goalState, &goalVersion, &goalPayload); err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("目标 %d 必须是本任务的目标节点（关联任务目标只读）", goalID)
		}
		return nil, err
	}
	if goalKind != KindGoal {
		return nil, fmt.Errorf("%d 是 %q 节点：goal_id 必须是本任务的目标节点", goalID, goalKind)
	}
	switch goalState {
	case "open", "met":
	case "abandoned":
		return nil, fmt.Errorf("目标 %d 已放弃(abandoned)：放弃不可撤销，不能再用 prove_goal 标为 met", goalID)
	default:
		return nil, fmt.Errorf("目标 %d 当前状态是 %q：只有未达成(open)或已达成(met)的目标可以证明", goalID, goalState)
	}

	hasIntents, err := goalHasLinkedIntentsTx(tx, s.expID, goalID)
	if err != nil {
		return nil, err
	}
	effectiveExternal := opts.External || !hasIntents
	skipBranchCheck := effectiveExternal || opts.CrossBranch
	var goalMeta struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(goalPayload, &goalMeta)
	if err := validateProofEvidenceTx(tx, s.expID, goalID, evidenceID, evidenceKind, evidenceState, findingStatus.String, findingSeverity.String, findingVulnClass.String, findingName.String, findingSummary.String, evidenceConfidence, evidencePayload, goalMeta.Text, skipBranchCheck, hasIntents); err != nil {
		return nil, err
	}

	// One operation id groups the edge and the state change in the blackboard
	// outbox, and keeps the proof reason in the operation audit trail.
	if _, err := GraphOperationTx(tx, s.expID, "prove_goal",
		fmt.Sprintf("%d --proves--> %d: %s", evidenceID, goalID, reason)); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id,attrs)
VALUES($1,$2,$3,$4,jsonb_build_object('reason',$5::text,'proved_at',to_jsonb(now()),'external',$6::boolean,'cross_branch',$7::boolean))
ON CONFLICT (exploration_id,src_id,rel,dst_id) DO UPDATE SET attrs=EXCLUDED.attrs`,
		s.expID, evidenceID, RelProves, goalID, reason, effectiveExternal, opts.CrossBranch); err != nil {
		return nil, err
	}
	out := &GoalProofOutcome{
		GoalID: goalID, EvidenceID: evidenceID, EvidenceKind: evidenceKind,
		AlreadyMet: goalState == "met",
	}
	if goalState == "open" {
		err := tx.QueryRow(`UPDATE exploration_nodes SET
  state='met', blocked_reason=NULL, content_version=content_version+1, updated_at=now(),
  payload = payload || jsonb_build_object(
    'proof_reason',$2::text,'proved_at',to_jsonb(now()),'proved_by_evidence_id',$3::bigint)
WHERE id=$1 AND exploration_id=$4 AND kind='goal' AND state='open' RETURNING content_version`,
			goalID, reason, evidenceID, s.expID).Scan(&goalVersion)
		if err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`INSERT INTO goal_proof_refs
  (goal_id,goal_version,evidence_id,source_exploration_id,evidence_kind,proved_at,material_version,finding_id,finding_version,finding_status,hide_reason,external)
VALUES ($1,$2,$3,$4,$5,now(),$6,$7,$8,$9,$10,$11)
ON CONFLICT (goal_id,goal_version,evidence_id) DO UPDATE SET
  source_exploration_id=EXCLUDED.source_exploration_id,evidence_kind=EXCLUDED.evidence_kind,proved_at=EXCLUDED.proved_at,
  material_version=EXCLUDED.material_version,finding_id=EXCLUDED.finding_id,finding_version=EXCLUDED.finding_version,
  finding_status=EXCLUDED.finding_status,hide_reason=EXCLUDED.hide_reason,external=EXCLUDED.external`, goalID, goalVersion, evidenceID, sourceID, evidenceKind,
		materialVersion, findingID, findingVersion, findingStatus, !showReason, effectiveExternal); err != nil {
		return nil, err
	}
	if err := tx.QueryRow(`SELECT COUNT(*),
  COUNT(*) FILTER (WHERE state='met'),
  COUNT(*) FILTER (WHERE state='abandoned'),
  COUNT(*) FILTER (WHERE state='open')
FROM exploration_nodes WHERE exploration_id=$1 AND kind='goal'`, s.expID).
		Scan(&out.TotalGoals, &out.MetGoals, &out.AbandonedGoals, &out.OpenGoals); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func goalHasLinkedIntentsTx(tx *sql.Tx, explorationID, goalID int64) (bool, error) {
	var exists bool
	err := tx.QueryRow(`SELECT EXISTS(
  SELECT 1 FROM exploration_edges e
  JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
  WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel='spawns'
    AND i.kind='intent' AND i.state<>'deleted')`, explorationID, goalID).Scan(&exists)
	return exists, err
}

// validateProofEvidenceTx enforces the structural proof predicate. When a goal
// has linked intents, evidence must reach one of them through yields/derived_from
// (up to 16 hops) unless the caller explicitly marks it external. A goal with no
// linked intents has no branch to compare, so its proof is recorded as external
// for review rather than rejected (legacy tasks remain provable).
//
// confidence 是 fact 节点的 payload.confidence（observed/inferred/空=历史未标定）。
// inferred 事实只允许当线索，不允许当目标证明——"我推断拿到了凭据"不等于拿到了。
// 空值保持放行：升级前写入的历史事实没有这个字段，批量拒绝会把存量 met 目标
// 全部误重开（发布说明另行点名）。
func goalIsCheckOrCleanup(lowerText string) bool {
	for _, neg := range []string{"是否存在", "是否可", "确认是否", "排查", "探测", "评估是否存在", "有无", "whether", "check if", "test if", "probe for",
		"清理", "痕迹", "收尾"} {
		if strings.Contains(lowerText, neg) {
			return true
		}
	}
	return false
}

// GoalRequiresHighImpact reports whether a goal explicitly demands
// RCE / shell / privilege / takeover / foothold-level impact (excluding
// existence-check and post-step cleanup goals).
func GoalRequiresHighImpact(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" || goalIsCheckOrCleanup(t) {
		return false
	}
	return goalRequiresHighImpactOnly(t)
}

// GoalRequiresCapabilityEvidence reports whether a goal text demands a concrete
// capability/impact outcome (RCE、控制权、敏感数据泄露、越权等) rather than a
// yes/no existence check or routine cookie/session inspection.
func GoalRequiresCapabilityEvidence(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" || goalIsCheckOrCleanup(t) {
		return false
	}
	if goalRequiresHighImpactOnly(t) {
		return true
	}
	for _, term := range []string{
		"敏感数据", "数据泄露", "高危数据", "越权访问", "越权泄露", "敏感信息泄露",
		"凭据", "窃取 cookie", "劫持 cookie", "cookie 窃取", "session 劫持", "会话劫持", "账号接管", "接管账号",
	} {
		if strings.Contains(t, term) {
			return true
		}
	}
	return false
}

// goalRequiresHighImpactOnly reports whether a goal explicitly demands
// RCE / shell / privilege / takeover / foothold-level impact, where only
// high/critical confirmed findings (or active footholds/credentials) suffice.
func goalRequiresHighImpactOnly(lowerText string) bool {
	for _, term := range []string{
		"rce", "远程代码执行", "命令执行", "代码执行", "getshell", "webshell", "反弹shell", "反弹 shell", "reverse shell",
		"控制权", "管理员权限", "管理员控制权", "域控", "domain admin", "root权限", "root 权限", "提权", "privilege escalation",
		"立足点", "foothold", "获取权限", "获取服务器权限", "服务器权限", "id/whoami", "whoami", "shell",
	} {
		if strings.Contains(lowerText, term) {
			return true
		}
	}
	return false
}

func validateProofEvidenceTx(tx *sql.Tx, explorationID, goalID, evidenceID int64, kind, state, findingStatus, findingSeverity, findingVulnClass, findingName, findingSummary, confidence string, evidencePayload []byte, goalText string, external, hasIntents bool) error {
	capabilityGoal := GoalRequiresCapabilityEvidence(goalText)
	var payload struct {
		Polarity       string  `json:"polarity"`
		Severity       string  `json:"severity"`
		VulnClass      string  `json:"vulnclass"`
		Name           string  `json:"name"`
		Summary        string  `json:"summary"`
		EvidenceOrigin string  `json:"evidence_origin"`
		TaintSource    []int64 `json:"taint_source"`
		EvidenceMeta   struct {
			ValidUntil string `json:"valid_until"`
		} `json:"evidence_meta"`
	}
	_ = json.Unmarshal(evidencePayload, &payload)
	if len(payload.TaintSource) > 0 {
		return fmt.Errorf("证据 %d 依赖的上游前提已被推翻或污染（taint_source=%v）：不能继续证明目标", evidenceID, payload.TaintSource)
	}
	if payload.EvidenceMeta.ValidUntil != "" {
		if until, err := time.Parse(time.RFC3339, payload.EvidenceMeta.ValidUntil); err == nil && !until.After(time.Now()) {
			return fmt.Errorf("证据 %d 的 evidence_meta.valid_until=%s 已过期：过期证据不能证明目标", evidenceID, payload.EvidenceMeta.ValidUntil)
		}
	}
	var contradicted bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_edges
WHERE exploration_id=$1 AND rel='contradicts' AND (src_id=$2 OR dst_id=$2))`, explorationID, evidenceID).Scan(&contradicted); err != nil {
		return err
	}
	if contradicted {
		return fmt.Errorf("证据 %d 已被 contradicts 边标记为矛盾：不能证明目标", evidenceID)
	}
	switch kind {
	case KindFact:
		if state != "confirmed" {
			return fmt.Errorf("证据事实 %d 状态是 %q：只有 confirmed 事实可以证明目标", evidenceID, state)
		}
		if strings.EqualFold(strings.TrimSpace(confidence), ConfidenceInferred) {
			return fmt.Errorf("证据事实 %d 的 confidence 是 inferred（据现象推断，非直接观测）：推断不能证明目标——请补一条 observed 事实（带 evidence 或执行回执）再 prove_goal", evidenceID)
		}
		if strings.EqualFold(strings.TrimSpace(confidence), ConfidenceObserved) && !factPayloadHasStructuredAnchor(evidencePayload) {
			return fmt.Errorf("证据事实 %d 是 observed 但没有可回查锚点（evidence_meta.source_refs：执行/活动/流量绑定回执）：只有模型写的 evidence 文本不足以证明目标，请补结构化来源或改用已验证的 finding/战果", evidenceID)
		}
		if strings.EqualFold(strings.TrimSpace(payload.EvidenceOrigin), "external_claim") {
			return fmt.Errorf("证据事实 %d 仅来自外部自述/文本（external_claim，无结构化来源回执）：不能证明目标，请补充带 source_refs 的远端观测证据", evidenceID)
		}
		if strings.EqualFold(strings.TrimSpace(payload.Polarity), "negative") {
			return fmt.Errorf("证据事实 %d 的 polarity 是 negative：否定结论不能证明目标达成", evidenceID)
		}
		if capabilityGoal {
			return fmt.Errorf("目标要求实际能力/高危结果，但证据 %d 是普通事实：请改用 high/critical confirmed finding 或 active 据点/凭据证明", evidenceID)
		}
	case KindFoothold, KindCredential:
		if state != "active" {
			return fmt.Errorf("证据 %d 状态是 %q：只有 active 的据点/凭据可以证明目标", evidenceID, state)
		}
	case KindFinding:
		if findingStatus == "" {
			if state != "confirmed" {
				return fmt.Errorf("证据漏洞 %d 没有 findings 记录且节点状态是 %q：不能证明目标", evidenceID, state)
			}
		} else if !FindingConfirmedForDisplay(findingStatus) {
			return fmt.Errorf("证据漏洞 %d 当前状态是 %q：候选/已排除/撤回/忽略的漏洞不能证明目标，请先补齐验证或改用已确认证据", evidenceID, findingStatus)
		}
		if strings.EqualFold(strings.TrimSpace(payload.EvidenceOrigin), "external_claim") {
			return fmt.Errorf("证据漏洞 %d 仅含外部自述/空证据（external_claim），缺少远端流量或独立复核证据：不能证明目标", evidenceID)
		}
		if capabilityGoal {
			sev := strings.ToLower(strings.TrimSpace(findingSeverity))
			if sev == "" {
				sev = strings.ToLower(strings.TrimSpace(payload.Severity))
			}
			if goalRequiresHighImpactOnly(strings.ToLower(strings.TrimSpace(goalText))) {
				if sev != SeverityHigh && sev != SeverityCritical {
					return fmt.Errorf("目标明确要求高危能力/拿权结果，证据漏洞 %d 的严重度是 %q：必须用 high/critical confirmed finding 证明", evidenceID, sev)
				}
				vc := firstNonEmptyStr(findingVulnClass, payload.VulnClass)
				nm := firstNonEmptyStr(findingName, payload.Name)
				sm := firstNonEmptyStr(findingSummary, payload.Summary)
				if !FindingAdvancesHighImpactGoal(vc, nm, sm) {
					return fmt.Errorf("目标要求获取权限/控制权/RCE，但证据漏洞 %d 属于非权限升级类发现（%s）：普通横向越权或低影响数据泄露不能直接证明权限目标，请提供权限/执行/后台接管/管理员凭据证据", evidenceID, firstNonEmptyStr(vc, nm, "peripheral"))
				}
			} else if sev != SeverityMedium && sev != SeverityHigh && sev != SeverityCritical {
				return fmt.Errorf("目标要求实际影响证据，证据漏洞 %d 的严重度是 %q：必须用 medium/high/critical confirmed finding 证明", evidenceID, sev)
			}
		}
	}
	var superseded bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_edges
WHERE exploration_id=$1 AND rel='supersedes' AND dst_id=$2)`, explorationID, evidenceID).Scan(&superseded); err != nil {
		return err
	}
	if superseded {
		return fmt.Errorf("证据 %d 已被 supersedes 边替代：不能再用它证明目标", evidenceID)
	}
	if !hasIntents || external {
		return nil
	}
	// Both yields (intent -> evidence) and derived_from (parent -> child intent)
	// point forward src_id -> dst_id, so backward branch reachability walks dst_id -> src_id.
	var reachable bool
	err := tx.QueryRow(`WITH RECURSIVE reach(node_id, depth) AS (
  SELECT $1::bigint, 0
  UNION
  SELECT e.src_id, reach.depth+1
  FROM exploration_edges e
  JOIN reach ON reach.node_id = e.dst_id
  WHERE e.exploration_id=$2 AND e.rel IN ('yields','derived_from') AND reach.depth < 16
)
SELECT EXISTS(
  SELECT 1 FROM reach
  JOIN exploration_edges s ON s.dst_id=reach.node_id AND s.exploration_id=$2
    AND s.rel='spawns' AND s.src_id=$3
)`, evidenceID, explorationID, goalID).Scan(&reachable)
	if err != nil {
		return err
	}
	if !reachable {
		return fmt.Errorf("证据 %d 无法追溯到目标 %d 的任何意图分支：请先用 add_intent(goal_id=%d) 建立目标关联；若为本任务其他分支产出的合法证据请显式传 cross_branch=true，跨任务证据传 external=true", evidenceID, goalID, goalID)
	}
	return nil
}

// TaskGoalText returns the task's original natural-language goal for legacy
// goal_met checks (tasks without explicit goal nodes).
func (s *ExplorationStore) TaskGoalText() (string, error) {
	var text string
	err := s.db.QueryRow(`SELECT COALESCE(goal,'') FROM tasks WHERE exploration_id=$1 AND deleted_at IS NULL`, s.expID).Scan(&text)
	return text, err
}

// EvidenceContradicted reports whether an evidence node is on either side of a
// contradicts edge in this exploration.
func (s *ExplorationStore) EvidenceContradicted(evidenceID int64) (bool, error) {
	var out bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_edges
WHERE exploration_id=$1 AND rel='contradicts' AND (src_id=$2 OR dst_id=$2))`, s.expID, evidenceID).Scan(&out)
	return out, err
}

func factPayloadHasStructuredAnchor(raw []byte) bool {
	var p struct {
		EvidenceMeta struct {
			Sources []EvidenceSource `json:"source_refs"`
		} `json:"evidence_meta"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return false
	}
	return len(p.EvidenceMeta.Sources) > 0
}

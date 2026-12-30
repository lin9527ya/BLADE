package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// GoalBranchReachability reports whether any of the given candidate nodes can
// reach the goal through the evidence graph (node --yields/derived_from--> ...
// --spawns--> goal), or shares an asset with the goal's existing branches. It is
// the host-side check that keeps goal_id from being a free-text label: the
// planner could otherwise tag an off-goal direction with a goal id and collect
// the goal-relevance tier bonus, the hardCap exemption and the prove_goal branch
// reachability without doing any work on the goal.
//
// Returns (reachable, goalHasBranches, error). When the goal has no branches
// yet, callers should allow the first intent (there is nothing to compare to).
func (s *ExplorationStore) GoalBranchReachability(goalID int64, nodeIDs, assetIDs []int64) (bool, bool, error) {
	if s == nil || s.db == nil || goalID <= 0 {
		return false, false, nil
	}
	var branches int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_edges e
JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel='spawns' AND i.kind='intent' AND i.state <> 'deleted'`,
		s.expID, goalID).Scan(&branches); err != nil {
		return false, false, err
	}
	if branches == 0 {
		return false, false, nil
	}
	// 1) Parent lineage: walk yields/derived_from backwards from each candidate
	// node up to 16 hops and check if the walk reaches a node that spawns this goal.
	if len(nodeIDs) > 0 {
		var reachable bool
		err := s.db.QueryRow(`WITH RECURSIVE reach(node_id, depth) AS (
  SELECT unnest($2::bigint[]), 0
  UNION
  SELECT e.src_id, reach.depth+1
  FROM exploration_edges e JOIN reach ON reach.node_id=e.dst_id
  WHERE e.exploration_id=$1 AND e.rel IN ('yields','derived_from') AND reach.depth < 16
)
SELECT EXISTS(
  SELECT 1 FROM reach
  JOIN exploration_edges s ON s.dst_id=reach.node_id AND s.exploration_id=$1
    AND s.rel='spawns' AND s.src_id=$3
)`, s.expID, nodeIDs, goalID).Scan(&reachable)
		if err != nil {
			return false, true, err
		}
		if reachable {
			return true, true, nil
		}
	}
	// 2) Asset overlap: the candidate's asset must already be anchored by a node
	// on this goal's branch (an intent it spawned, or evidence that intent yielded)
	// AND must be a leaf asset. Task-root / apex assets (e.g. the single service
	// row every intent in a single-site task anchors) are task-general, so sharing
	// one says nothing about goal relevance — accepting them made every intent
	// with asset_ids=[root] verify, which is exactly the loophole this check is
	// supposed to close.
	if len(assetIDs) > 0 {
		var overlap bool
		err := s.db.QueryRow(`WITH branch_nodes AS (
  SELECT i.id FROM exploration_edges e
  JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
  WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel='spawns' AND i.kind='intent' AND i.state <> 'deleted'
  UNION
  SELECT y.dst_id FROM exploration_edges e
  JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
  JOIN exploration_edges y ON y.exploration_id=e.exploration_id AND y.src_id=i.id AND y.rel='yields'
  WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel='spawns' AND i.kind='intent' AND i.state <> 'deleted'
)
SELECT EXISTS(
  SELECT 1 FROM exploration_anchors a
  JOIN branch_nodes b ON b.id=a.node_id
  JOIN assets ast ON ast.id=a.asset_id
  WHERE a.exploration_id=$1 AND a.asset_id=ANY($3::bigint[])
    AND (
      (ast.type <> 'root_domain' AND NOT (COALESCE(ast.root_domain,'') <> '' AND COALESCE(ast.domain,'') = ast.root_domain))
      OR NOT EXISTS(
        SELECT 1 FROM assets other
        WHERE other.type <> 'root_domain'
          AND NOT (COALESCE(other.root_domain,'') <> '' AND COALESCE(other.domain,'') = other.root_domain)
          AND (
            EXISTS(SELECT 1 FROM tasks t WHERE t.exploration_id = $1 AND t.deleted_at IS NULL AND t.id = ANY(other.task_ids))
            OR EXISTS(SELECT 1 FROM exploration_anchors ea WHERE ea.exploration_id = $1 AND ea.asset_id = other.id)
          )
      )
    )
)`, s.expID, goalID, assetIDs).Scan(&overlap)
		if err != nil {
			return false, true, err
		}
		if overlap {
			return true, true, nil
		}
	}
	return false, true, nil
}

// GoalProgress is the structural coverage of one goal: how many intents are
// linked to it, their lifecycle split, and how many evidence edges already prove
// it. It is deliberately descriptive, not an acceptance predicate; the planner
// still has to judge whether the evidence actually satisfies the goal.
type GoalProgress struct {
	IntentTotal int
	Open        int
	Running     int
	Waiting     int
	Done        int
	Evidence    int
}

// GoalProgressFor batches goal progress in two queries. Intents are linked with
// goal --spawns--> intent; evidence with evidence --proves--> goal. Goal ids not
// present in either relation are returned with zero counts.
func (s *ExplorationStore) GoalProgressFor(goalIDs []int64) (map[int64]GoalProgress, error) {
	out := map[int64]GoalProgress{}
	if len(goalIDs) == 0 {
		return out, nil
	}
	for _, id := range goalIDs {
		if id > 0 {
			out[id] = GoalProgress{}
		}
	}
	rows, err := s.db.Query(`SELECT e.src_id,
  COUNT(*),
  COUNT(*) FILTER (WHERE i.state='open'),
  COUNT(*) FILTER (WHERE i.state='running'),
  COUNT(*) FILTER (WHERE i.state='waiting'),
  COUNT(*) FILTER (WHERE i.state NOT IN ('open','running','paused','waiting','deleted'))
FROM exploration_edges e
JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id AND i.kind='intent'
WHERE e.exploration_id=$1 AND e.rel='spawns' AND e.src_id=ANY($2::bigint[]) AND i.state <> 'deleted'
GROUP BY e.src_id`, s.expID, goalIDs)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var p GoalProgress
		if err := rows.Scan(&id, &p.IntentTotal, &p.Open, &p.Running, &p.Waiting, &p.Done); err != nil {
			rows.Close()
			return nil, err
		}
		out[id] = p
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = s.db.Query(`SELECT dst_id, COUNT(*) FROM exploration_edges
WHERE exploration_id=$1 AND rel='proves' AND dst_id=ANY($2::bigint[])
GROUP BY dst_id`, s.expID, goalIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		p := out[id]
		p.Evidence = n
		out[id] = p
	}
	return out, rows.Err()
}

// CountIntentsWithoutGoal counts live (open/running/paused) intents that have no
// goal link AND no explicit goal_unlinked_reason. These are the silent drift
// directions; intentional exploration/seed/human direct writes are counted by
// CountDeclaredGoalUnlinked so they don't inflate the warning. Terminal intents
// are excluded so the number describes current drift, not history.
func (s *ExplorationStore) CountIntentsWithoutGoal() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes i
WHERE i.exploration_id=$1 AND i.kind='intent' AND i.state IN ('open','running','paused','waiting')
  AND COALESCE(i.payload->>'goal_unlinked_reason','')=''
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes g ON g.id=e.src_id AND g.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.dst_id=i.id AND e.rel='spawns' AND g.kind='goal'
  )`, s.expID).Scan(&n)
	return n, err
}

// CountDeclaredGoalUnlinked counts live intents that explicitly declared why
// they do not serve a goal. This is deliberate exploration, not silent drift.
func (s *ExplorationStore) CountDeclaredGoalUnlinked() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes i
WHERE i.exploration_id=$1 AND i.kind='intent' AND i.state IN ('open','running','paused','waiting')
  AND COALESCE(i.payload->>'goal_unlinked_reason','')<>''
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes g ON g.id=e.src_id AND g.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.dst_id=i.id AND e.rel='spawns' AND g.kind='goal'
  )`, s.expID).Scan(&n)
	return n, err
}

// CountOpenGoalsWithoutLiveIntent counts open goals that have no open/running
// intent linked through goal --spawns--> intent. Paused branches do not count
// as live: a goal covered only by parked work is exactly the drift this
// diagnostic is meant to surface.
func (s *ExplorationStore) CountOpenGoalsWithoutLiveIntent() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes g
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.state='open'
  AND NOT `+goalBlockedSQL+`
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
      AND i.kind='intent' AND i.state IN ('open','running')
  )`, s.expID).Scan(&n)
	return n, err
}

// CountOpenGoalsWaitingOnly counts open goals whose only linked live branch is
// waiting (no open/running work). Waiting is a real branch, not abandonment:
// the planner should see "waiting-only" separately from "no branch at all".
func (s *ExplorationStore) CountOpenGoalsWaitingOnly() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes g
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.state='open'
  AND NOT `+goalBlockedSQL+`
  AND EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
      AND i.kind='intent' AND i.state='waiting'
  )
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
      AND i.kind='intent' AND i.state IN ('open','running')
  )`, s.expID).Scan(&n)
	return n, err
}

// CountClaimableUnlinkedExploration counts claimable open intents explicitly marked
// as unlinked exploration so open-goal runs can cap unlinked exploration saturation
// without restricting goal-linked intents.
func (s *ExplorationStore) CountClaimableUnlinkedExploration() (int, error) {
	var cnt int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open'
  AND COALESCE(n.payload->>'goal_unlinked_reason','')='exploration'
  AND `+intentClaimableSQL, s.expID).Scan(&cnt)
	return cnt, err
}

// GoalCapabilityProgress is the capability-specific slice of a goal's evidence.
// A capability goal is not making progress because it produced facts; it is
// making progress only when it has access/credential/foothold or a high/critical
// confirmed finding reachable from the goal's branches.
type GoalCapabilityProgress struct {
	RequiresCapability bool `json:"requires_capability"`
	// Progress is only evidence the host can verify by node kind/state: active
	// foothold/credential nodes and confirmed high/critical findings. Fact
	// `enables` (including access/credential/foothold) are worker-authored
	// labels and count only as clues (ClueFacts), never as capability progress:
	// an "access" tag on a Cloudflare/egress observation used to clear the gap
	// for an RCE goal.
	HighFindings           int  `json:"high_findings"`
	PeripheralHighFindings int  `json:"peripheral_high_findings,omitempty"`
	MediumFindings         int  `json:"medium_findings"`
	Footholds              int  `json:"footholds"`
	Credentials            int  `json:"credentials"`
	InfoFacts              int  `json:"info_facts"`
	ClueFacts              int  `json:"clue_facts"`
	Gap                    bool `json:"capability_gap"`
}

func CapabilityProgressEnable(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "access", "credential", "foothold":
		return true
	default:
		return false
	}
}

// GoalCapabilityProgress walks the same forward yields/derived_from reachability
// used by proof validation (goal -> spawned intent -> evidence), so the read
// model does not report a capability gap when proof can actually see evidence.
func (s *ExplorationStore) GoalCapabilityProgress(goalIDs []int64) (map[int64]GoalCapabilityProgress, error) {
	out := make(map[int64]GoalCapabilityProgress, len(goalIDs))
	if s == nil || s.db == nil || len(goalIDs) == 0 {
		return out, nil
	}
	for _, id := range goalIDs {
		if id > 0 {
			out[id] = GoalCapabilityProgress{}
		}
	}
	// Goal text determines whether this is a capability goal. Use the goal node,
	// not the task-level goal (multiple goals can share a task).
	grows, err := s.db.Query(`SELECT id,payload FROM exploration_nodes
WHERE exploration_id=$1 AND kind='goal' AND id=ANY($2::bigint[])`, s.expID, goalIDs)
	if err != nil {
		return nil, err
	}
	highImpact := make(map[int64]bool, len(goalIDs))
	for grows.Next() {
		var id int64
		var raw []byte
		if err := grows.Scan(&id, &raw); err != nil {
			grows.Close()
			return nil, err
		}
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &p)
		cp := out[id]
		cp.RequiresCapability = GoalRequiresCapabilityEvidence(p.Text)
		highImpact[id] = GoalRequiresHighImpact(p.Text)
		out[id] = cp
	}
	_ = grows.Close()

	sevExpr := confirmedFindingSeverityExpr("f", "n")
	rows, err := s.db.Query(`WITH RECURSIVE branch(goal_id,node_id,depth) AS (
  SELECT g.id,e.dst_id,1
  FROM exploration_nodes g
  JOIN exploration_edges e ON e.exploration_id=g.exploration_id AND e.src_id=g.id AND e.rel='spawns'
  WHERE g.exploration_id=$1 AND g.kind='goal' AND g.id=ANY($2::bigint[])
  UNION
  SELECT b.goal_id,e.dst_id,b.depth+1
  FROM branch b
  JOIN exploration_edges e ON e.exploration_id=$1 AND e.src_id=b.node_id
    AND e.rel IN ('yields','derived_from')
  WHERE b.depth < 16
),
distinct_nodes AS (
  SELECT DISTINCT goal_id, node_id FROM branch
)
SELECT d.goal_id,n.kind,n.state,n.payload,COALESCE(f.status,''),`+sevExpr+`,COALESCE(f.vulnclass,''),COALESCE(f.name,'')
FROM distinct_nodes d
JOIN exploration_nodes n ON n.id=d.node_id AND n.exploration_id=$1
LEFT JOIN LATERAL (
  SELECT status,severity,vulnclass,name FROM findings WHERE node_id=n.id ORDER BY id DESC LIMIT 1
) f ON n.kind='finding'
WHERE n.state <> 'deleted'`, s.expID, goalIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var goalID int64
		var kind, state, findingStatus, severity, findingVulnClass, findingName string
		var raw []byte
		if err := rows.Scan(&goalID, &kind, &state, &raw, &findingStatus, &severity, &findingVulnClass, &findingName); err != nil {
			return nil, err
		}
		cp := out[goalID]
		switch kind {
		case KindFact:
			if state != "confirmed" {
				continue
			}
			var p struct {
				Enables []string `json:"enables"`
			}
			_ = json.Unmarshal(raw, &p)
			clue, info := false, false
			for _, e := range p.Enables {
				v := strings.ToLower(strings.TrimSpace(e))
				switch {
				case CapabilityProgressEnable(v):
					clue = true
				case v == "info" || v == "surface":
					info = true
				}
			}
			if clue {
				cp.ClueFacts++
			}
			if info {
				cp.InfoFacts++
			}
		case KindFinding:
			if FindingConfirmedForDisplay(findingStatus) || (findingStatus == "" && state == "confirmed") {
				switch NormalizeFindingSeverityTier(severity) {
				case "high", "critical":
					var fp struct {
						VulnClass string `json:"vulnclass"`
						Name      string `json:"name"`
						Summary   string `json:"summary"`
					}
					_ = json.Unmarshal(raw, &fp)
					vc := firstNonEmptyStr(findingVulnClass, fp.VulnClass)
					nm := firstNonEmptyStr(findingName, fp.Name)
					if highImpact[goalID] && !FindingAdvancesHighImpactGoal(vc, nm, fp.Summary) {
						cp.PeripheralHighFindings++
					} else {
						cp.HighFindings++
					}
				case "medium":
					cp.MediumFindings++
				}
			}
		case KindFoothold:
			if state == StateLootActive {
				cp.Footholds++
			}
		case KindCredential:
			if state == StateLootActive {
				cp.Credentials++
			}
		}
		out[goalID] = cp
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for id, cp := range out {
		cp.Gap = cp.RequiresCapability && cp.HighFindings == 0 && cp.Footholds == 0 && cp.Credentials == 0
		out[id] = cp
	}
	return out, nil
}

// highImpactProducesTokens marks contract.produces values that directly target
// execution, privilege, foothold, or credential acquisition.
var highImpactProducesTokens = map[string]bool{
	"capability": true, "rce": true, "foothold": true, "credential": true,
	"shell": true, "webshell": true, "privesc": true, "privilege": true,
	"privilege_escalation": true, "command_execution": true, "code_execution": true,
	"admin": true, "takeover": true, "auth_bypass": true,
}

var peripheralProducesTokens = map[string]bool{
	"authz": true, "idor": true, "disclosure": true, "sensitive_data": true,
}

// highImpactIntentEscalationTerms are explicit execution, privilege-escalation,
// auth-bypass, or admin-takeover/credential-theft phrases. Deliberately excludes
// loose background words ("admin", "管理员", "后台", "获取权限", "jwt", "上传",
// "密码") that routinely appear inside generic horizontal IDOR descriptions when
// Planner paraphrases the goal or mentions the auth mechanism.
var highImpactIntentEscalationTerms = []string{
	"rce", "cmdi", "command_exec", "command exec", "code_exec", "code exec",
	"命令执行", "代码执行", "getshell", "webshell", "reverse shell", "反弹shell", "反弹 shell",
	"文件上传绕过", "上传木马", "上传脚本", "上传webshell", "上传 webshell", "arbitrary file upload", "unrestricted upload",
	"deserial", "反序列化", "ssti", "模板注入", "xxe", "ssrf",
	"sqli", "sql注入", "sql 注入", "privesc", "privilege escalation", "privilege_escalation", "提权",
	"root权限", "root 权限", "domain admin", "域控", "foothold", "立足点",
	"auth_bypass", "auth bypass", "认证绕过", "登录绕过", "鉴权绕过",
	"admin takeover", "account takeover", "takeover", "后台接管", "接管后台", "管理员接管", "账号接管", "接管账号",
	"垂直越权", "越权到管理员", "越权访问管理后台", "修改管理员",
	"管理员凭据", "管理员密码", "管理员token", "管理员 token", "管理员密钥", "管理员api", "管理员 api",
	"admin password", "admin credential", "admin token", "admin api key", "admin secret",
	"reset token", "reset_token", "重置密码", "密码重置", "凭据窃取", "窃取凭据",
	"api key", "apikey", "api_key", "secret key", "secret_key", "private key", "私钥",
	"jwt伪造", "jwt 伪造", "jwt_forge", "jwt 签名", "jwt none", "oauth绕过", "oauth 绕过", "sso绕过", "sso 绕过",
	"session hijack", "会话劫持", "lfi", "arbitrary file read", "任意文件读", "文件包含",
	"ssh", "kube", "docker", "metadata", "元数据", "imds", "提权跳板", "权限提升",
}

var peripheralNonEscalatingTerms = []string{
	"idor", "bola", "bfla", "横向越权", "水平越权", "越权查看", "越权读取", "越权访问",
	"越权修改", "越权删除", "越权操作", "订单越权", "用户资料越权", "跨用户", "遍历他人", "水平权限",
	"xss", "csrf", "cors", "clickjack", "点击劫持", "安全头", "security header",
	"info_disclosure", "普通信息泄露", "敏感信息泄露",
}

var peripheralFindingClasses = map[string]bool{
	"idor": true, "bola": true, "bfla": true, "horizontal_authz": true,
	"broken_access_control": true, "api_idor": true,
	"xss": true, "csrf": true, "cors": true, "clickjacking": true,
	"info_disclosure": true, "sensitive_data_exposure": true, "open_redirect": true,
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// FindingAdvancesHighImpactGoal reports whether a confirmed finding genuinely
// represents privilege / execution / takeover / credential-escalation impact
// for a high-impact goal (RCE / shell / admin control / foothold).
//
// Ordinary horizontal IDOR / BOLA / XSS / CORS / info-disclosure findings keep
// their severity in reports, but do NOT clear a high-impact privilege goal's
// capability gap unless they explicitly demonstrate admin takeover, credential/
// key theft, or code execution. Unknown/novel vulnclasses fail-open (true).
func FindingAdvancesHighImpactGoal(vulnclass, name, summary string) bool {
	combined := strings.ToLower(strings.TrimSpace(name + " " + summary))
	for _, term := range highImpactIntentEscalationTerms {
		if strings.Contains(combined, term) {
			return true
		}
	}
	vc := strings.ToLower(strings.TrimSpace(vulnclass))
	if peripheralFindingClasses[vc] {
		return false
	}
	for _, term := range peripheralNonEscalatingTerms {
		if strings.Contains(combined, term) {
			return false
		}
	}
	return true
}

// IntentIsPeripheralForHighImpactGoal is the SSOT classifier deciding whether
// an intent targets a non-escalating peripheral/lateral probe (e.g., generic
// horizontal IDOR / user-data exposure / XSS / CORS / header audit) while the
// parent goal demands privilege / RCE / control / foothold impact.
//
// Escalation stepping-stones (e.g., an IDOR aimed at leaking an admin token,
// password reset token, API key, or taking over an admin panel) ALWAYS return
// false so legitimate chained paths are never downgraded or flagged as drift.
func IntentIsPeripheralForHighImpactGoal(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	var p struct {
		Summary    string   `json:"summary"`
		Hypothesis string   `json:"hypothesis"`
		Route      string   `json:"route"`
		RiskArea   string   `json:"risk_area"`
		Mechanism  string   `json:"mechanism"`
		Acceptance string   `json:"acceptance"`
		Produces   []string `json:"produces"`
		Contract   struct {
			Route      string   `json:"route"`
			Mechanism  string   `json:"mechanism"`
			Acceptance string   `json:"acceptance"`
			Produces   []string `json:"produces"`
		} `json:"contract"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return false
	}
	produces := append([]string(nil), p.Produces...)
	produces = append(produces, p.Contract.Produces...)
	for _, tok := range produces {
		if highImpactProducesTokens[strings.ToLower(strings.TrimSpace(tok))] {
			return false
		}
	}
	combined := strings.ToLower(strings.Join([]string{
		p.Summary, p.Hypothesis, p.Route, p.RiskArea, p.Mechanism, p.Acceptance,
		p.Contract.Route, p.Contract.Mechanism, p.Contract.Acceptance,
	}, " "))
	for _, term := range highImpactIntentEscalationTerms {
		if strings.Contains(combined, term) {
			return false
		}
	}
	for _, term := range peripheralNonEscalatingTerms {
		if strings.Contains(combined, term) {
			return true
		}
	}
	if len(produces) > 0 {
		allPeripheral := true
		for _, tok := range produces {
			v := strings.ToLower(strings.TrimSpace(tok))
			if v == "" {
				continue
			}
			if !peripheralProducesTokens[v] {
				allPeripheral = false
				break
			}
		}
		if allPeripheral {
			return true
		}
	}
	return false
}

// GoalIntentAlignment summarizes how a high-impact goal's live (open/running)
// intents split between privilege/escalation-aligned work and non-escalating
// peripheral probes (e.g., generic horizontal IDOR).
type GoalIntentAlignment struct {
	GoalID              int64    `json:"goal_id"`
	LiveTotal           int      `json:"live_total"`
	AlignedLive         int      `json:"aligned_live"`
	PeripheralLive      int      `json:"peripheral_live"`
	PeripheralIntentIDs []int64  `json:"peripheral_intent_ids,omitempty"`
	PeripheralRoutes    []string `json:"peripheral_routes,omitempty"`
}

// GoalIntentAlignmentStats computes live-queue alignment breakdown for open
// goals. Pure read-only telemetry; never modifies or rejects intents.
func (s *ExplorationStore) GoalIntentAlignmentStats(goalIDs []int64) (map[int64]GoalIntentAlignment, error) {
	out := make(map[int64]GoalIntentAlignment, len(goalIDs))
	if s == nil || s.db == nil || len(goalIDs) == 0 {
		return out, nil
	}
	for _, gid := range goalIDs {
		if gid > 0 {
			out[gid] = GoalIntentAlignment{GoalID: gid}
		}
	}
	rows, err := s.db.Query(`SELECT e.src_id, i.id, i.payload
FROM exploration_edges e
JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel='spawns' AND e.src_id=ANY($2::bigint[])
  AND i.kind='intent' AND i.state IN ('open','running')
ORDER BY i.id ASC`, s.expID, goalIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	routeSeen := map[int64]map[string]bool{}
	for rows.Next() {
		var gid, iid int64
		var raw []byte
		if err := rows.Scan(&gid, &iid, &raw); err != nil {
			return nil, err
		}
		st := out[gid]
		st.GoalID = gid
		st.LiveTotal++
		if IntentIsPeripheralForHighImpactGoal(raw) {
			st.PeripheralLive++
			if len(st.PeripheralIntentIDs) < 6 {
				st.PeripheralIntentIDs = append(st.PeripheralIntentIDs, iid)
			}
			var rp struct {
				Route    string `json:"route"`
				RiskArea string `json:"risk_area"`
				Contract struct {
					Route string `json:"route"`
				} `json:"contract"`
			}
			_ = json.Unmarshal(raw, &rp)
			r := NormalizeRouteKey(rp.Contract.Route)
			if r == "" {
				r = NormalizeRouteKey(rp.Route)
			}
			if r == "" {
				r = NormalizeRouteKey(rp.RiskArea)
			}
			if r != "" {
				if routeSeen[gid] == nil {
					routeSeen[gid] = map[string]bool{}
				}
				if !routeSeen[gid][r] && len(st.PeripheralRoutes) < 4 {
					routeSeen[gid][r] = true
					st.PeripheralRoutes = append(st.PeripheralRoutes, r)
				}
			}
		} else {
			st.AlignedLive++
		}
		out[gid] = st
	}
	return out, rows.Err()
}

// DriftCorrectionGoal is one capability goal that keeps producing the wrong kind
// of evidence: info/surface facts or medium findings instead of access,
// credentials, a foothold or a high/critical confirmed finding, or whose live
// queue is heavily skewed toward non-escalating peripheral probes.
type DriftCorrectionGoal struct {
	GoalID              int64
	Text                string
	HighImpact          bool
	InfoFacts           int
	ClueFacts           int
	HighFindings        int
	MediumFindings      int
	Footholds           int
	Credentials         int
	LastEvidenceAge     int // minutes, -1 = no proves edge yet
	DirectNoYield       int
	LiveTotal           int
	PeripheralLive      int
	PeripheralIntentIDs []int64
	Reasons             []string
}

// DriftCorrectionAssessment is the read-only input for the active goal-drift
// corrector. It is deliberately separate from starvation (goal_gap): a goal can
// have plenty of live output and still drift when that output cannot become
// capability evidence.
type DriftCorrectionAssessment struct {
	Active             bool
	Goals              []DriftCorrectionGoal
	Reasons            []string
	OffGoalLiveIntents int
	UnlinkedYieldShare float64
	YieldedFacts       int
}

// DriftCorrectionFor identifies capability goals whose live branches keep
// producing info/surface facts or medium findings, high-impact goals whose live
// queues are skewed toward non-escalating peripheral probes (e.g., generic IDOR),
// plus task-wide off-goal yield skew. It never mutates the graph and never
// changes proof/scheduling semantics.
func (s *ExplorationStore) DriftCorrectionFor(limit int) (DriftCorrectionAssessment, error) {
	var out DriftCorrectionAssessment
	if s == nil || s.db == nil {
		return out, nil
	}
	if limit <= 0 {
		limit = 8
	}
	nodes, err := s.ListByKind(KindGoal, 100)
	if err != nil {
		return out, err
	}
	ids := make([]int64, 0, len(nodes))
	highImpactIDs := make([]int64, 0, len(nodes))
	highImpactSet := make(map[int64]bool, len(nodes))
	text := make(map[int64]string, len(nodes))
	created := make(map[int64]time.Time, len(nodes))
	for _, n := range nodes {
		if n == nil || n.State != "open" {
			continue
		}
		var payload struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(n.Payload, &payload)
		ids = append(ids, n.ID)
		t := strings.TrimSpace(payload.Text)
		text[n.ID] = t
		created[n.ID] = n.CreatedAt
		if GoalRequiresHighImpact(t) {
			highImpactIDs = append(highImpactIDs, n.ID)
			highImpactSet[n.ID] = true
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	caps, err := s.GoalCapabilityProgress(ids)
	if err != nil {
		return out, err
	}
	drifts, err := s.GoalDriftFor(ids)
	if err != nil {
		return out, err
	}
	alignments := map[int64]GoalIntentAlignment{}
	if len(highImpactIDs) > 0 {
		if al, aerr := s.GoalIntentAlignmentStats(highImpactIDs); aerr == nil {
			alignments = al
		}
	}
	const (
		minGoalAge      = 5 * time.Minute
		staleGoalAge    = 10 * time.Minute
		staleEvidence   = 15 * time.Minute
		offGoalShareMin = 0.5
		minYieldedFacts = 4
	)
	now := time.Now()
	for _, id := range ids {
		cp := caps[id]
		d := drifts[id]
		if !cp.RequiresCapability || !cp.Gap || d.Blocked {
			continue
		}
		age := now.Sub(created[id])
		isHighImpact := highImpactSet[id]
		align := alignments[id]
		queueSkew := isHighImpact && align.PeripheralLive >= 3 && align.PeripheralLive*2 > align.LiveTotal
		if age < minGoalAge && !queueSkew {
			continue
		}
		// A goal with no live branch and no wrong-type evidence is starvation's
		// job (goal_gap), not this corrector's.
		if d.NoLive && cp.InfoFacts == 0 && cp.MediumFindings == 0 && !queueSkew {
			continue
		}
		reasons := make([]string, 0, 5)
		if queueSkew {
			reasons = append(reasons, "queue_alignment_skew")
		}
		if age >= minGoalAge {
			if cp.InfoFacts > 0 || cp.ClueFacts > 0 {
				reasons = append(reasons, "info_only")
			}
			if cp.MediumFindings > 0 && cp.HighFindings == 0 {
				reasons = append(reasons, "medium_only")
			}
			if d.NoLive || d.DirectNoYield > 0 {
				reasons = append(reasons, "no_live_progress")
			}
		}
		evidenceAge := d.LastEvidenceAgeMinutes
		if evidenceAge < 0 {
			evidenceAge = int(age / time.Minute)
		}
		if age >= staleGoalAge && time.Duration(evidenceAge)*time.Minute >= staleEvidence {
			reasons = append(reasons, "evidence_stale")
		}
		if len(reasons) == 0 {
			continue
		}
		sort.Strings(reasons)
		out.Goals = append(out.Goals, DriftCorrectionGoal{
			GoalID:              id,
			Text:                text[id],
			HighImpact:          isHighImpact,
			InfoFacts:           cp.InfoFacts,
			ClueFacts:           cp.ClueFacts,
			HighFindings:        cp.HighFindings,
			MediumFindings:      cp.MediumFindings,
			Footholds:           cp.Footholds,
			Credentials:         cp.Credentials,
			LastEvidenceAge:     evidenceAge,
			DirectNoYield:       d.DirectNoYield,
			LiveTotal:           align.LiveTotal,
			PeripheralLive:      align.PeripheralLive,
			PeripheralIntentIDs: align.PeripheralIntentIDs,
			Reasons:             reasons,
		})
		if len(out.Goals) >= limit {
			break
		}
	}
	share, yielded, serr := s.UnlinkedYieldShare()
	if serr == nil {
		out.UnlinkedYieldShare = share
		out.YieldedFacts = yielded
	}
	if n, nerr := s.CountIntentsWithoutGoal(); nerr == nil {
		out.OffGoalLiveIntents = n
	}
	if len(out.Goals) > 0 && out.YieldedFacts >= minYieldedFacts && out.UnlinkedYieldShare >= offGoalShareMin {
		out.Reasons = append(out.Reasons, "off_goal_yield_share")
	}
	sort.Slice(out.Goals, func(i, j int) bool { return out.Goals[i].GoalID < out.Goals[j].GoalID })
	out.Active = len(out.Goals) > 0
	return out, nil
}

// goalBlockedSQL is the single "this goal is waiting on another open goal"
// predicate. Alias g must point at exploration_nodes (kind=goal). Kept separate
// so gap, board, status and scheduler cannot drift.
const goalBlockedSQL = `EXISTS (
  SELECT 1 FROM goal_prerequisites gp
  JOIN exploration_nodes pg ON pg.id=gp.prerequisite_goal_id AND pg.exploration_id=gp.exploration_id
  WHERE gp.exploration_id=g.exploration_id AND gp.goal_id=g.id
    AND pg.kind='goal' AND pg.state='open'
)`

// goalStarveState is one open goal's dispatch-starvation inputs.
type goalStarveState struct {
	ID                 int64
	Text               string
	CreatedAt          time.Time
	Blocked            bool
	RequiresCapability bool
	Active             int
	Running            int
	IdleOpen           int
	IdleAnyYield       int
	IdleCapYield       int
	Starving           bool
}

// starvingOpenGoalStates evaluates the single definition of "this goal starves"
// shared by scheduler signals (db/focus.go) and the planner-visible gap helpers.
// A goal starves when it has no live open/running branch at all, or when it is
// older than goalNoYieldAfter, nothing is running, and every queued open/paused
// branch has produced nothing **of the goal's kind**:
//   - capability goals require a productive capability yield (active foothold /
//     credential node, or confirmed high/critical finding). Letting any info
//     fact count as productive is how offline source audits kept RCE goals from
//     ever being reported as gap-starved.
//   - ordinary goals (coverage/report/cleanup) still accept any yield.
//
// goalBlockedSQL goals are never starving: they are waiting on a prerequisite.
func (s *ExplorationStore) starvingOpenGoalStates() ([]goalStarveState, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT g.id, COALESCE(g.payload->>'text',''), g.created_at,
  `+goalBlockedSQL+`
FROM exploration_nodes g
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.state='open'
ORDER BY g.id`, s.expID)
	if err != nil {
		return nil, err
	}
	states := []goalStarveState{}
	byID := map[int64]int{}
	for rows.Next() {
		var st goalStarveState
		if err := rows.Scan(&st.ID, &st.Text, &st.CreatedAt, &st.Blocked); err != nil {
			rows.Close()
			return nil, err
		}
		st.RequiresCapability = GoalRequiresCapabilityEvidence(st.Text)
		byID[st.ID] = len(states)
		states = append(states, st)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(states) == 0 {
		return states, nil
	}
	gids := make([]int64, 0, len(states))
	for _, st := range states {
		if !st.Blocked {
			gids = append(gids, st.ID)
		}
	}
	if len(gids) > 0 {
		srows, serr := s.db.Query(`SELECT e.src_id AS goal_id,
  COUNT(*) FILTER (WHERE i.state IN ('open','running')),
  COUNT(*) FILTER (WHERE i.state='running'),
  COUNT(*) FILTER (WHERE i.state IN ('open','paused')),
  COUNT(*) FILTER (WHERE i.state IN ('open','paused') AND EXISTS (
    SELECT 1 FROM exploration_edges y
    WHERE y.exploration_id=$1 AND y.src_id=i.id AND y.rel='yields'
  )),
  COUNT(*) FILTER (WHERE i.state IN ('open','paused') AND EXISTS (
    SELECT 1 FROM exploration_edges y
    JOIN exploration_nodes d ON d.id=y.dst_id AND d.exploration_id=y.exploration_id
    LEFT JOIN LATERAL (
      SELECT status, severity FROM findings WHERE node_id=d.id ORDER BY id DESC LIMIT 1
    ) f ON d.kind='finding'
    WHERE y.exploration_id=$1 AND y.src_id=i.id AND y.rel='yields' AND d.state <> 'deleted'
      AND (
        (d.kind IN ('foothold','credential') AND d.state='active')
        OR (d.kind='finding' AND COALESCE(f.status,'') IN (`+FindingConfirmedForDisplaySQL+`)
            AND LOWER(BTRIM(COALESCE(f.severity,''))) IN ('high','critical'))
      )
  ))
FROM exploration_edges e
JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel='spawns' AND e.src_id=ANY($2::bigint[])
  AND i.kind='intent' AND i.state <> 'deleted'
GROUP BY e.src_id`, s.expID, gids)
		if serr != nil {
			return nil, serr
		}
		for srows.Next() {
			var gid int64
			var active, running, idleOpen, anyYield, capYield int
			if err := srows.Scan(&gid, &active, &running, &idleOpen, &anyYield, &capYield); err != nil {
				srows.Close()
				return nil, err
			}
			idx, ok := byID[gid]
			if !ok {
				continue
			}
			st := &states[idx]
			st.Active, st.Running, st.IdleOpen = active, running, idleOpen
			st.IdleAnyYield, st.IdleCapYield = anyYield, capYield
		}
		if err := srows.Err(); err != nil {
			srows.Close()
			return nil, err
		}
		srows.Close()
	}
	now := time.Now()
	for i := range states {
		st := &states[i]
		if st.Blocked {
			continue
		}
		productive := st.IdleAnyYield
		if st.RequiresCapability {
			productive = st.IdleCapYield
		}
		starving := st.Active == 0
		if !starving && st.Running == 0 && st.IdleOpen > 0 && productive == 0 &&
			now.Sub(st.CreatedAt) >= goalNoYieldAfter {
			starving = true
		}
		st.Starving = starving
	}
	return states, nil
}

// OpenGoalGapIDs lists starving open goals (see starvingOpenGoalStates) in id
// order. Used by the planner budget and dispatch candidate widening so the round
// can name the actual gap instead of only seeing an aggregate count.
func (s *ExplorationStore) OpenGoalGapIDs(limit int) ([]int64, error) {
	if limit <= 0 {
		limit = 8
	}
	states, err := s.starvingOpenGoalStates()
	if err != nil {
		return nil, err
	}
	out := []int64{}
	for _, st := range states {
		if st.Starving {
			out = append(out, st.ID)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// CountLiveUnlinkedDeclared counts active (open/running) unlinked intents with
// no goal --spawns--> edge, except declared cleanup work. Paused/waiting
// branches are dormant and must not consume the live exploration quota; all
// unlinked intents still share one quota regardless of reason.
func (s *ExplorationStore) CountLiveUnlinkedDeclared() (int, error) {
	var cnt int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state IN ('open','running')
  AND COALESCE(n.payload->>'goal_unlinked_reason','') <> 'cleanup'
  -- 平台按已确认指纹自动生成的打法验证意图是独立自动队列，不占 Planner 的无目标探索配额。
  AND COALESCE(n.payload->>'intent_kind','') <> 'playbook_validation'
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes g ON g.id=e.src_id AND g.exploration_id=e.exploration_id AND g.kind='goal'
    WHERE e.exploration_id=$1 AND e.dst_id=n.id AND e.rel='spawns'
  )`, s.expID).Scan(&cnt)
	return cnt, err
}

// GoalDrift is one open goal's actionable drift metrics: whether any active
// branch exists, how many branches are dormant, how long since the last proof,
// and how many live direct branches have produced nothing yet.
type GoalDrift struct {
	GoalID                 int64
	NoLive                 bool
	Blocked                bool
	Waiting                int
	LastEvidenceAgeMinutes int // -1 = no proves evidence
	DirectNoYield          int
}

// GoalDriftFor batches drift metrics for the given goals. It is a read model for
// the planner, not a scheduling or acceptance predicate.
func (s *ExplorationStore) GoalDriftFor(goalIDs []int64) (map[int64]GoalDrift, error) {
	out := map[int64]GoalDrift{}
	if len(goalIDs) == 0 {
		return out, nil
	}
	for _, id := range goalIDs {
		if id > 0 {
			out[id] = GoalDrift{GoalID: id, LastEvidenceAgeMinutes: -1}
		}
	}
	rows, err := s.db.Query(`
SELECT g.id,
  (SELECT COUNT(*) FROM exploration_edges e JOIN exploration_nodes i
     ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
   WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
     AND i.kind='intent' AND i.state IN ('open','running')),
  (SELECT COUNT(*) FROM exploration_edges e JOIN exploration_nodes i
     ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
   WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
     AND i.kind='intent' AND i.state='waiting'),
  (SELECT EXTRACT(EPOCH FROM (now()-MAX(e.created_at)))::bigint/60
     FROM exploration_edges e WHERE e.exploration_id=$1 AND e.rel='proves' AND e.dst_id=g.id),
  (SELECT COUNT(*) FROM exploration_edges e JOIN exploration_nodes i
     ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
   WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
     AND i.kind='intent' AND i.state IN ('open','running','paused','waiting')
     AND NOT EXISTS (SELECT 1 FROM exploration_edges y
       WHERE y.exploration_id=$1 AND y.src_id=i.id AND y.rel='yields')),
  `+goalBlockedSQL+`
FROM exploration_nodes g
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.id=ANY($2::bigint[])`, s.expID, goalIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var active, waiting, noYield int
		var evidenceAge sql.NullInt64
		var blocked bool
		if err := rows.Scan(&id, &active, &waiting, &evidenceAge, &noYield, &blocked); err != nil {
			return nil, err
		}
		d := GoalDrift{GoalID: id, NoLive: active == 0 && !blocked, Blocked: blocked, Waiting: waiting, DirectNoYield: noYield, LastEvidenceAgeMinutes: -1}
		if evidenceAge.Valid {
			d.LastEvidenceAgeMinutes = int(evidenceAge.Int64)
		}
		out[id] = d
	}
	return out, rows.Err()
}

// LiveIntentIDsWithoutGoal lists up to limit live intents that have neither a
// goal edge nor an explicit unlinked reason. The planner can use the ids to
// reclassify or retire silent drift instead of only seeing a count.
func (s *ExplorationStore) LiveIntentIDsWithoutGoal(limit int) ([]int64, error) {
	if limit <= 0 {
		limit = 5
	}
	rows, err := s.db.Query(`SELECT i.id FROM exploration_nodes i
WHERE i.exploration_id=$1 AND i.kind='intent' AND i.state IN ('open','running','paused','waiting')
  AND COALESCE(i.payload->>'goal_unlinked_reason','')=''
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes g ON g.id=e.src_id AND g.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.dst_id=i.id AND e.rel='spawns' AND g.kind='goal'
  )
ORDER BY i.id ASC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// GoalTagsForIntents returns, for each intent id, a compact "goal-N「text」" tag
// of the open goal it serves (via goal --spawns--> intent), plus whether the
// task currently has any open goal at all. The trigger renderer uses it to make
// every event line say which goal it belongs to — trigger text used to be
// purely event-centric ("a lead appeared, consider expanding") with no way to
// tell an off-goal side discovery from goal work.
func (s *ExplorationStore) GoalTagsForIntents(ids []int64) (map[int64]string, bool, error) {
	out := map[int64]string{}
	// renderTriggers is also called from tests with a zero-value store; a nil DB
	// must degrade to "no tags", never panic mid-render.
	if s == nil || s.db == nil {
		return out, false, nil
	}
	var openGoals int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='goal' AND state='open'`, s.expID).Scan(&openGoals); err != nil {
		return nil, false, err
	}
	if len(ids) == 0 || openGoals == 0 {
		return out, openGoals > 0, nil
	}
	rows, err := s.db.Query(`SELECT e.dst_id, g.id, COALESCE(g.payload->>'text','')
FROM exploration_edges e
JOIN exploration_nodes g ON g.id=e.src_id AND g.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel='spawns' AND e.dst_id=ANY($2::bigint[])
  AND g.kind='goal' AND g.state='open'
ORDER BY g.id`, s.expID, ids)
	if err != nil {
		return nil, true, err
	}
	defer rows.Close()
	for rows.Next() {
		var dst, gid int64
		var text string
		if rows.Scan(&dst, &gid, &text) != nil {
			continue
		}
		if _, seen := out[dst]; seen {
			continue // newest (lowest id) open goal wins; one tag per intent
		}
		r := []rune(strings.TrimSpace(text))
		if len(r) > 60 {
			text = string(r[:60]) + "…"
		}
		out[dst] = fmt.Sprintf("goal-%d「%s」", gid, text)
	}
	return out, true, rows.Err()
}

// UnlinkedYieldShare returns the share of yielded facts produced by intents
// with no open-goal link, plus the total yielded count. It is a read-only drift
// metric: if off-goal branches keep producing most of the graph's facts, the
// incentive structure — not the prompt wording — is what needs fixing.
func (s *ExplorationStore) UnlinkedYieldShare() (float64, int, error) {
	var unlinked, total int
	err := s.db.QueryRow(`
WITH y AS (
  SELECT e.src_id AS intent_id
  FROM exploration_edges e
  WHERE e.exploration_id=$1 AND e.rel='yields'
)
SELECT
  COUNT(*) FILTER (WHERE NOT EXISTS (
    SELECT 1 FROM exploration_edges s
    JOIN exploration_nodes g ON g.id=s.src_id AND g.exploration_id=s.exploration_id AND g.kind='goal' AND g.state='open'
    WHERE s.exploration_id=$1 AND s.dst_id=y.intent_id AND s.rel='spawns'
  )),
  COUNT(*)
FROM y`, s.expID).Scan(&unlinked, &total)
	if err != nil || total == 0 {
		return 0, total, err
	}
	return float64(unlinked) / float64(total), total, nil
}

// CountStarvingGoals counts open goals treated as starving by dispatch (see
// starvingOpenGoalStates). Use this for planner-facing "goal gap" counters so
// the prompt note and the scheduler agree on what a gap is.
func (s *ExplorationStore) CountStarvingGoals() (int, error) {
	states, err := s.starvingOpenGoalStates()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, st := range states {
		if st.Starving {
			n++
		}
	}
	return n, nil
}

// StarvingGoalAgeMinutes returns the age (minutes) of the oldest starving open
// goal, or -1 when none is starving. Observability only: how long a goal has
// been without productive work is the metric this change exists to move.
func (s *ExplorationStore) StarvingGoalAgeMinutes() (int, error) {
	states, err := s.starvingOpenGoalStates()
	if err != nil {
		return -1, err
	}
	var oldest time.Time
	for _, st := range states {
		if !st.Starving {
			continue
		}
		if oldest.IsZero() || st.CreatedAt.Before(oldest) {
			oldest = st.CreatedAt
		}
	}
	if oldest.IsZero() {
		return -1, nil
	}
	return int(time.Since(oldest).Minutes()), nil
}

// HighPrioritySelfAssignedShare returns the share of live intents whose
// self-assigned priority is >= 8. The hardCap exemption used to be available on
// self-assigned priority alone; this metric shows how often the planner grants
// itself "breakthrough" status.
func (s *ExplorationStore) HighPrioritySelfAssignedShare() (float64, int, error) {
	var high, total int
	err := s.db.QueryRow(`SELECT
  COUNT(*) FILTER (WHERE priority >= 8 AND kind='intent' AND state IN ('open','running','paused','waiting')),
  COUNT(*) FILTER (WHERE kind='intent' AND state IN ('open','running','paused','waiting'))
FROM exploration_nodes WHERE exploration_id=$1`, s.expID).Scan(&high, &total)
	if err != nil || total == 0 {
		return 0, total, err
	}
	return float64(high) / float64(total), total, nil
}

// capabilityProducesTokens are contract.produces claims that mean the intent is
// aimed at security-capability evidence rather than information. Used to decide
// who may receive the starving-goal bonus: an offline audit that declares only
// info/surface (or declares nothing) must not harvest +100 just by carrying a
// goal_id.
var capabilityProducesTokens = map[string]bool{
	"capability": true, "rce": true, "foothold": true, "credential": true,
	"access": true, "shell": true, "webshell": true, "privesc": true,
	"privilege": true, "privilege_escalation": true, "command_execution": true,
	"code_execution": true, "authz": true, "disclosure": true, "sensitive_data": true,
}

// IntentPayloadProducesCapability reports whether an intent's contract (or legacy
// top-level payload) declares a capability-class output.
func IntentPayloadProducesCapability(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	var p struct {
		Contract struct {
			Produces []string `json:"produces"`
		} `json:"contract"`
		Produces []string `json:"produces"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return false
	}
	return ProducesCapability(p.Contract.Produces) || ProducesCapability(p.Produces)
}

// ProducesCapability reports whether a contract.produces claim lists a
// capability-class output (rce/foothold/credential/access/...).
func ProducesCapability(produces []string) bool {
	for _, v := range produces {
		if capabilityProducesTokens[strings.ToLower(strings.TrimSpace(v))] {
			return true
		}
	}
	return false
}

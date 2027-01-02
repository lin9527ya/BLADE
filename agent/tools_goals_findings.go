package agent

import (
	"context"
	"encoding/json"
	"fmt"
	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
	"strings"
	"time"
	"unicode"
)

func (t *ToolSet) listGoals() actool.CoreTool {
	return t.readExpTool("list_goals", "列出本任务的目标节点及其状态（open/met），用于判断是否达成。",
		obj(map[string]any{}),
		func(context.Context, json.RawMessage) (actool.Result, error) {
			g, _ := t.ts.ListByKind(db.KindGoal, 100)
			return jsonResult(g)
		})
}

// goalStatus is the structured "what does this goal still lack" query the
// planner never had: list_goals only returns node state, and drift.goal_gaps is
// only a window inside the overview. Without it, judging completion and judging
// where to steer both degrade to prose.
func (t *ToolSet) goalStatus() actool.CoreTool {
	return t.readExpTool("goal_status", "按目标返回结构化的进度与缺口：linked/open/running/waiting/done 意图数、证据数、直接无产出分支数、最近证据年龄、验收判据(acceptance)，以及该目标当前是否 starving（无有产出的活分支）。判断「还差什么/该往哪补」用它，而不是只看 list_goals 的状态。",
		obj(map[string]any{"goal_id": idp("可选：只看这一个目标；省略则返回全部未达成目标")}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("goal_status 需要任务上下文"), nil
			}
			var a struct {
				GoalID int64 `json:"goal_id"`
			}
			_ = json.Unmarshal(in, &a)
			var goals []*db.Node
			if a.GoalID > 0 {
				n, err := t.ts.GetNode(a.GoalID)
				if err != nil || n == nil || n.Kind != db.KindGoal {
					return actool.Errorf("goal_id 必须是本任务的目标节点"), nil
				}
				goals = []*db.Node{n}
			} else {
				all, err := t.ts.ListByKind(db.KindGoal, 100)
				if err != nil {
					return actool.Errorf("读取目标失败: " + err.Error()), nil
				}
				for _, g := range all {
					if g != nil && g.State == "open" {
						goals = append(goals, g)
					}
				}
			}
			ids := make([]int64, 0, len(goals))
			for _, g := range goals {
				ids = append(ids, g.ID)
			}
			progress, _ := t.ts.GoalProgressFor(ids)
			drift, _ := t.ts.GoalDriftFor(ids)
			capProgress, _ := t.ts.GoalCapabilityProgress(ids)
			blockedMap, _ := t.ts.GoalOpenPrerequisites(ids)
			gapSet := map[int64]bool{}
			if gaps, gerr := t.ts.OpenGoalGapIDs(64); gerr == nil {
				for _, id := range gaps {
					gapSet[id] = true
				}
			}
			rows := make([]map[string]any, 0, len(goals))
			for _, g := range goals {
				var p struct {
					Text       string   `json:"text"`
					Acceptance string   `json:"acceptance"`
					TargetPct  *float64 `json:"target_pct"`
				}
				_ = json.Unmarshal(g.Payload, &p)
				row := map[string]any{"id": g.ID, "state": g.State, "text": clipLine(p.Text, 200)}
				if pr, ok := progress[g.ID]; ok {
					row["intents"] = map[string]any{
						"total": pr.IntentTotal, "open": pr.Open, "running": pr.Running,
						"waiting": pr.Waiting, "done": pr.Done, "evidence": pr.Evidence,
					}
					row["done_without_evidence"] = pr.Done > 0 && pr.Evidence == 0
				}
				if d, ok := drift[g.ID]; ok {
					row["direct_no_yield"] = d.DirectNoYield
					row["no_live_branch"] = d.NoLive
					if d.LastEvidenceAgeMinutes >= 0 {
						row["last_evidence_age_min"] = d.LastEvidenceAgeMinutes
					}
				}
				if prereqs := blockedMap[g.ID]; len(prereqs) > 0 {
					row["blocked_by"] = prereqs
					row["ready"] = false
				} else {
					row["ready"] = true
				}
				row["starving"] = gapSet[g.ID]
				if cp, ok := capProgress[g.ID]; ok {
					row["requires_capability"] = cp.RequiresCapability
					if caps := capabilityEvidenceMap(cp); len(caps) > 0 {
						row["capabilities"] = caps
					}
					row["capability_gap"] = cp.Gap
					if cp.InfoFacts+cp.ClueFacts > 0 {
						row["capability_info_facts"] = cp.InfoFacts + cp.ClueFacts
					}
					if cp.ClueFacts > 0 {
						row["capability_clue_facts"] = cp.ClueFacts
					}
				}
				if p.Acceptance != "" {
					row["acceptance"] = clipLine(p.Acceptance, 300)
				}
				if p.TargetPct != nil {
					row["target_pct"] = *p.TargetPct
					// Coverage goals are machine-checked; surface the live value so the
					// planner can see the distance without a separate ledger tool
					// (coverage_matrix is deliberately planner-banned by ARTEX parity).
					if t.as != nil && t.taskID > 0 {
						if cov, cerr := t.as.TaskCoverageWithSources(t.taskID); cerr == nil && cov != nil && cov.Pct != nil {
							row["coverage_pct"] = *cov.Pct
							row["coverage_tested"] = cov.Tested
							row["coverage_denominator"] = cov.Denominator
						}
					}
				}
				rows = append(rows, row)
			}
			return jsonResult(map[string]any{"goals": rows})
		})
}

// setGoalPrerequisite marks a goal as a post-step that depends on another goal
// (cleanup-after-access, report-after-proof, etc.). A blocked goal is excluded
// from the goal-gap alarm and add_intent refuses placeholder work for it.
func (t *ToolSet) setGoalPrerequisite() actool.CoreTool {
	return t.writeExpTool("set_goal_prerequisite", "标记目标的前置关系：goal 依赖 prerequisite_goal。用于「拿到权限后再清理痕迹/写报告/收尾」这类后置目标。前置目标仍未达成时，该目标被阻塞：不计入目标缺口，add_intent 会被拒绝，不要用文档/汇总/占位意图去填缺口。action=add（默认）或 remove。",
		obj(map[string]any{
			"goal_id":              idp("后置目标 id"),
			"prerequisite_goal_id": idp("前置目标 id"),
			"action":               str("add（默认）或 remove"),
		}, "goal_id", "prerequisite_goal_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("set_goal_prerequisite 需要任务上下文"), nil
			}
			var a struct {
				GoalID       int64  `json:"goal_id"`
				Prerequisite int64  `json:"prerequisite_goal_id"`
				Action       string `json:"action"`
			}
			_ = json.Unmarshal(in, &a)
			switch strings.ToLower(strings.TrimSpace(a.Action)) {
			case "", "add":
				if err := t.ts.SetGoalPrerequisite(a.GoalID, a.Prerequisite); err != nil {
					return actool.Errorf("设置目标前置失败: " + err.Error()), nil
				}
				return actool.Text(fmt.Sprintf("goal prerequisite set: %d depends on %d", a.GoalID, a.Prerequisite)), nil
			case "remove":
				if err := t.ts.DropGoalPrerequisite(a.GoalID, a.Prerequisite); err != nil {
					return actool.Errorf("移除目标前置失败: " + err.Error()), nil
				}
				return actool.Text(fmt.Sprintf("goal prerequisite removed: %d -> %d", a.GoalID, a.Prerequisite)), nil
			default:
				return actool.Errorf("action 必须是 add 或 remove"), nil
			}
		})
}

// goalBoard is the planner's goal-scoped blackboard workspace: the active goal,
// its testable hypotheses (intents), evidence, proof gaps and digest in one
// read. goal_status remains the compact all-goal triage view.
func (t *ToolSet) goalBoard() actool.CoreTool {
	return t.readExpTool("goal_board", "目标工作区：返回 active goal（省略 goal_id 时自动选择 starving/最老 open 目标）、关联意图（假设/停止条件/状态/产出）、证据、proof gap 与 progress/drift/proof 摘要。开局或需要假设明细时用；需要全部目标的紧凑 triage 时用 goal_status。",
		obj(map[string]any{"goal_id": idp("可选：目标节点 id；省略则返回 active goal")}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("goal_board 需要任务上下文"), nil
			}
			var a struct {
				GoalID int64 `json:"goal_id"`
			}
			_ = json.Unmarshal(in, &a)
			goalID := a.GoalID
			reason := "explicit"
			if goalID <= 0 {
				goalID = t.ts.ActiveGoalID()
				reason = "active"
			}
			if goalID <= 0 {
				return jsonResult(map[string]any{"active_goal_id": 0, "active_reason": "no_open_goal", "board": nil})
			}
			b, err := t.ts.GoalBoardFor(context.Background(), goalID, 20)
			if err != nil {
				return actool.Errorf("读取目标工作区失败: " + err.Error()), nil
			}
			if b == nil {
				return actool.Errorf("goal_id 必须是本任务的目标节点"), nil
			}
			if reason == "active" && b.Digest.Starving {
				reason = "starving"
			}
			return jsonResult(map[string]any{"active_goal_id": goalID, "active_reason": reason, "board": b})
		})
}

func (t *ToolSet) proveGoal() actool.CoreTool {
	return t.writeExpTool("prove_goal", "把证据节点连到目标节点并标记 met。证据必须是 confirmed/observed 事实（带结构化来源）、confirmed 漏洞或 active 据点/凭据。能力型目标中，权限/控制权/RCE/提权类高影响目标只能用权限/执行/接管类 high/critical confirmed 漏洞或 active 据点/凭据证明（普通横向越权/IDOR 无法直接证明权限目标）；一般越权/敏感数据类能力目标可接受 medium+ confirmed 漏洞；否定/过期/被矛盾的事实不能证明。若证据来自本任务其他分支（如纯探索或兄弟目标）且已直接满足本目标，显式传 cross_branch=true 即可审计落库，无需建空意图重跑；跨任务证据传 external=true。reason 必填。证据边、理由与目标状态在同一事务里提交：写入失败会明确报错，不会假装成功。",
		obj(map[string]any{
			"goal_id":      idp("目标节点 id"),
			"evidence_id":  idp("证明它的发现/事实/据点/凭据节点 id"),
			"reason":       str("【必填】为什么这个证据满足该目标（随证据边与目标一起落库）"),
			"cross_branch": boolp("可选：证据来自本任务其他分支（如纯探索/兄弟目标）且已直接满足本目标时传 true，免去建空意图重跑；仍执行全部证据真实性与能力门槛校验"),
			"external":     boolp("可选：仅用于直接关联任务的外部证据；本任务证据请留空或使用 cross_branch=true"),
		}, "goal_id", "evidence_id", "reason"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				GoalID      json.RawMessage `json:"goal_id"`
				EvidenceID  json.RawMessage `json:"evidence_id"`
				Reason      string          `json:"reason"`
				CrossBranch bool            `json:"cross_branch"`
				External    bool            `json:"external"`
			}
			_ = json.Unmarshal(in, &a)
			goal, ev := pid(a.GoalID), pid(a.EvidenceID)
			if goal == 0 || ev == 0 {
				return actool.Errorf("goal_id 和 evidence_id 必填"), nil
			}
			goalNode, err := t.ts.GetNode(goal)
			if err != nil || goalNode == nil || goalNode.Kind != db.KindGoal {
				return actool.Errorf("goal_id 必须是本任务的目标节点"), nil
			}
			if a.External {
				// Planner may only mark evidence from a directly related task as
				// external. Local cross-branch evidence must use cross_branch=true.
				if local, _ := t.ts.GetNode(ev); local != nil {
					return actool.Errorf("本任务证据不能声明 external=true：若证据来自本任务其他分支请显式传 cross_branch=true；跨任务证据才使用 external"), nil
				}
			}
			if a.CrossBranch {
				if local, _ := t.ts.GetNode(ev); local == nil {
					return actool.Errorf("cross_branch=true 仅用于本任务节点：跨任务证据请传 external=true"), nil
				}
			} else {
				// A goal with no linked intent has no branch to audit unless
				// Planner explicitly invokes cross_branch=true for a local finding.
				progress, _ := t.ts.GoalProgressFor([]int64{goal})
				if progress[goal].IntentTotal == 0 {
					return actool.Errorf(fmt.Sprintf("目标 %d 还没有关联意图：请先 add_intent(goal_id=%d) 让证据能沿目标分支追溯，或对本任务其他分支已获得的合法证据显式传 cross_branch=true", goal, goal)), nil
				}
			}
			if msg := t.coverageGoalProofError(goalNode); msg != "" {
				return actool.Errorf(msg), nil
			}
			out, err := t.ts.ProveGoalWithOptions(goal, ev, a.Reason, db.GoalProofOptions{External: a.External, CrossBranch: a.CrossBranch})
			if err != nil {
				return actool.Errorf("prove_goal: " + err.Error()), nil
			}
			prefix := fmt.Sprintf("goal %d marked met", goal)
			if out.AlreadyMet {
				prefix = fmt.Sprintf("goal %d 原本已是 met（新证据已登记）", goal)
			}
			// 目标全部了结（达成或放弃）时收官；放弃不是达成，文案必须分开。
			if out.OpenGoals == 0 {
				t.GoalMet = true
				if out.AbandonedGoals > 0 {
					t.Reason = fmt.Sprintf("所有目标均已了结（达成 %d / 放弃 %d，最后由 goal %d 触发）", out.MetGoals, out.AbandonedGoals, goal)
					return actool.Text(fmt.Sprintf("%s；本任务已无未达成目标（达成 %d / 放弃 %d），按「已了结」收官", prefix, out.MetGoals, out.AbandonedGoals)), nil
				}
				t.Reason = fmt.Sprintf("所有 %d 个目标均已 met（最后由 goal %d 触发）", out.MetGoals, goal)
				return actool.Text(fmt.Sprintf("%s；本任务所有 %d 个目标均已达成，自动收官", prefix, out.MetGoals)), nil
			}
			return actool.Text(fmt.Sprintf("%s；仍有 %d 个未达成目标", prefix, out.OpenGoals)), nil
		})
}

// coverageGoalProofError makes the auto-added coverage goal machine-checkable:
// a coverage target is met only when the task's actual coverage percentage
// reaches target_pct. Ordinary evidence cannot prove a numeric acceptance goal.
func (t *ToolSet) coverageGoalProofError(goal *db.Node) string {
	if goal == nil {
		return ""
	}
	var p struct {
		Kind      string   `json:"kind"`
		TargetPct *float64 `json:"target_pct"`
	}
	_ = json.Unmarshal(goal.Payload, &p)
	if p.Kind != "coverage_acceptance" {
		return ""
	}
	if t.as == nil || t.taskID <= 0 {
		return "覆盖验收目标需要资产覆盖数据；当前任务没有可用的资产存储，不能证明该目标"
	}
	cov, err := t.as.TaskCoverageWithSources(t.taskID)
	if err != nil || cov == nil {
		return "覆盖验收目标读取覆盖度失败，不能标记达成"
	}
	if cov.Pct == nil {
		return "覆盖验收目标的分母为 0（范围未锚定）：先登记任务资产范围并完成覆盖，再 prove_goal"
	}
	target := 100.0
	if p.TargetPct != nil {
		target = *p.TargetPct
	}
	if *cov.Pct+0.0001 < target {
		return fmt.Sprintf("覆盖验收目标要求覆盖度 %.0f%%，当前仅 %.1f%%（已测 %d / 范围 %d）：先补测缺口，不能 prove_goal", target, *cov.Pct, cov.Tested, cov.Denominator)
	}
	return ""
}

func (t *ToolSet) goalMet() actool.CoreTool {
	return writeTool("goal_met", "【立即结束整个任务】——**仅用于没有显式目标(goals)的任务**：有目标时请用 prove_goal 逐个证明（系统会在最后一个目标达成时自动收官）。它必须带上证明任务已达成的【证据节点】(evidence_id)，空口无凭的「完成了」会被拒收。⚠️它不是用来“结束本轮规划”的：本轮没有新意图要派、或在等 worker 产出，都【直接结束本轮即可，不要调本工具】（0 个意图是完全正常的）。",
		obj(map[string]any{
			"reason":      str("达成理由：这个证据为什么说明任务已经完成"),
			"evidence_id": idp("证明任务已达成的事实/漏洞节点 id（必填；必须是前面 work 或主 Agent 已写下的结论，planner 不直接写事实，需先让 worker 写下结论）"),
		}, "reason", "evidence_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("goal_met 需要任务上下文"), nil
			}
			var a struct {
				Reason     string          `json:"reason"`
				EvidenceID json.RawMessage `json:"evidence_id"`
			}
			_ = json.Unmarshal(in, &a)
			if strings.TrimSpace(a.Reason) == "" {
				return actool.Errorf("goal_met: reason 必填——写清这个证据为什么说明任务已达成"), nil
			}
			// 有目标的任务只能用 prove_goal：那里有「证据→目标」的边，goal_met 没有。
			if goals, err := t.ts.ListByKind(db.KindGoal, 1000); err == nil && len(goals) > 0 {
				return actool.Errorf(fmt.Sprintf("本任务有 %d 个目标：请用 prove_goal 逐个证明（最后一个达成时系统会自动收官）。"+
					"goal_met 只用于没有显式目标的任务——它会跳过「证据→目标」的关联", len(goals))), nil
			}
			ev := pid(a.EvidenceID)
			if ev <= 0 {
				return actool.Errorf("goal_met: evidence_id 必填——没有证据的「任务完成」是一句口号。" +
					"请指向证明任务已达成的【事实/漏洞】节点（planner 不直接写事实：先让 worker 把结论写成事实，再来证明）"), nil
			}
			node, err := t.ts.GetNodeWithSources(ev)
			if err != nil || node == nil || (node.Kind != db.KindFact && node.Kind != db.KindFinding) {
				return actool.Errorf("goal_met: evidence_id 必须是本任务（或直接关联任务）的事实/漏洞节点"), nil
			}
			if node.Kind == db.KindFact && node.State != "confirmed" {
				return actool.Errorf(fmt.Sprintf("goal_met: 证据事实 #%d 状态是 %q：只有 confirmed 事实可以证明任务达成", ev, node.State)), nil
			}
			if node.Kind == db.KindFact {
				// 与 prove_goal 同一条纪律：推断不能冒充观测。goal_met 是 legacy 路径
				// （只给无目标任务用），但证据门槛不能比 prove_goal 松。
				var fp struct {
					Confidence     string `json:"confidence"`
					Polarity       string `json:"polarity"`
					EvidenceOrigin string `json:"evidence_origin"`
					EvidenceMeta   struct {
						ValidUntil string `json:"valid_until"`
					} `json:"evidence_meta"`
				}
				_ = json.Unmarshal(node.Payload, &fp)
				if strings.EqualFold(strings.TrimSpace(fp.Confidence), db.ConfidenceInferred) {
					return actool.Errorf(fmt.Sprintf("goal_met: 证据事实 #%d 的 confidence 是 inferred（据现象推断）：推断不能证明任务达成，请补充 observed 事实", ev)), nil
				}
				if strings.EqualFold(strings.TrimSpace(fp.EvidenceOrigin), "external_claim") {
					return actool.Errorf(fmt.Sprintf("goal_met: 证据事实 #%d 仅来自外部自述/文本（external_claim，无结构化来源回执），不能作为目标达成证明；请补充带 source_refs（执行/活动/流量绑定）的远端观测证据", ev)), nil
				}
				if strings.EqualFold(strings.TrimSpace(fp.Polarity), "negative") {
					return actool.Errorf(fmt.Sprintf("goal_met: 证据事实 #%d 是否定结论，不能证明任务达成", ev)), nil
				}
				if fp.EvidenceMeta.ValidUntil != "" {
					if until, perr := time.Parse(time.RFC3339, fp.EvidenceMeta.ValidUntil); perr == nil && !until.After(time.Now()) {
						return actool.Errorf(fmt.Sprintf("goal_met: 证据事实 #%d 已过期（valid_until=%s），不能证明任务达成", ev, fp.EvidenceMeta.ValidUntil)), nil
					}
				}
			}
			if node.Kind == db.KindFinding {
				status, _, ferr := t.ts.FindingTriageByNodeID(node.ID)
				if ferr != nil {
					return actool.Errorf("goal_met: 读取漏洞状态失败: " + ferr.Error()), nil
				}
				var fpay struct {
					EvidenceOrigin string `json:"evidence_origin"`
				}
				_ = json.Unmarshal(node.Payload, &fpay)
				if strings.EqualFold(strings.TrimSpace(fpay.EvidenceOrigin), "external_claim") {
					return actool.Errorf(fmt.Sprintf("goal_met: 证据漏洞 #%d 仅含外部自述/空证据（external_claim），缺少独立远端证据，不能证明任务达成", ev)), nil
				}
				if !db.FindingConfirmedForDisplay(status) {
					return actool.Errorf(fmt.Sprintf("goal_met: 证据漏洞 #%d 当前状态是 %q：候选/已排除/撤回的漏洞不能证明任务达成", ev, status)), nil
				}
			}
			if contradicted, cerr := t.ts.EvidenceContradicted(ev); cerr != nil {
				return actool.Errorf("goal_met: 读取证据矛盾关系失败: " + cerr.Error()), nil
			} else if contradicted {
				return actool.Errorf(fmt.Sprintf("goal_met: 证据 #%d 已被 contradicts 标记为矛盾，不能证明任务达成", ev)), nil
			}
			t.GoalMet = true
			t.Reason = a.Reason
			return actool.Text(fmt.Sprintf("acknowledged: goal marked met (evidence #%d)", ev)), nil
		})
}

// --- worker write tools ---

// severityNeedsEvidence 判断这一档严重度是否必须随发现提交证据。
// 只有 critical/high 要求：这两档会进报告头条、也最容易被误报，而 medium/low
// 强行要证据只会把模型推向编造。大小写与空格不敏感——模型常写 "High"。
func severityNeedsEvidence(sev string) bool {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical", "high":
		return true
	}
	return false
}

func (t *ToolSet) addFinding() actool.CoreTool {
	return writeTool("report_finding", "记录确认的漏洞，用 evidence 提供命令输出、日志等可验证证据。任务上下文传当前 intent_id。返回的 finding_id 是独立漏洞记录 ID，finding_node_id 是探索节点 ID（第一行保留该节点编号）。", obj(map[string]any{
		"vulnclass": str("漏洞类别"), "name": str("漏洞名称"), "severity": str("critical|high|medium|low"), "summary": str("发现摘要"),
		"intent_id": idp("当前任务的意图 id"), "asset_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "受影响资产 id"},
		"evidence":          str("证据/PoC 文本。**severity 为 critical/high 时必填**（触发命令/请求 + 关键输出，最好带正常对照）；medium/low 可省略或在其中写清推断依据"),
		"confidence":        map[string]any{"type": "string", "enum": []string{"high", "medium", "low"}, "description": "置信度诚实标定（必填）：high=可复现的触发链（有对照请求、可重放）；medium=直接观察到强异常但未构造完整对照/未确证可利用；low=据指纹/版本/现象推断、未直接触发。不要虚标——标不高就用 close_candidate 记存疑。"},
		"is_non_replayable": boolp("可选：true 表示该突破属于一次性/不可重放类（如单次竞态消费、不可逆状态变更）；独立核验器将走确定性证据完整性审计并转交人工确认，不强行重放。"),
		"evidence_hint_id":  idp("可选：本任务中对应此漏洞的提示节点 ID，自动携带其结构化 traffic_refs；不能引用继承提示或其他漏洞的提示"),
		"traffic_refs": map[string]any{"type": "array", "description": "可选；HTTP/HTTPS 漏洞先检索并逐条核实请求/响应确实支持漏洞结论，再按复现顺序填写真实 ID。TCP 等非 HTTP 漏洞、未采集或找不到确切记录时省略或传 []，不阻止上报；可在 evidence 说明原因并提供其他可验证证据。不要猜测 ID、按域名/时间推定关联或仅为补包重复探测。用途 baseline 正常对照 / proof 漏洞证明 / verification 补充验证 / supporting 辅助证据。高危/严重漏洞尽量给出【成对证据】：proof（触发漏洞的请求）+ baseline（同接口的正常对照请求）——没有对照时在 note 里说明原因；证据不足的漏洞会在报告里单独列为「待核对」。",
			"items": obj(map[string]any{"traffic_id": str("traffic_search 返回的真实流量 ID"), "role": map[string]any{"type": "string", "enum": []string{"baseline", "proof", "verification", "supporting"}}, "note": str("该流量如何支持漏洞结论")}, "traffic_id")},
	}, "vulnclass", "severity", "summary", "confidence"), func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
		var a struct {
			VulnClass, Name, Severity, Summary, Evidence, Confidence string
			IntentID                                                 json.RawMessage   `json:"intent_id"`
			AssetIDs                                                 []json.RawMessage `json:"asset_ids"`
			TrafficRefs                                              []db.TrafficRef   `json:"traffic_refs"`
			EvidenceHintID                                           json.RawMessage   `json:"evidence_hint_id"`
			IsNonReplayable                                          bool              `json:"is_non_replayable"`
		}
		if err := json.Unmarshal(in, &a); err != nil {
			return actool.Errorf(err.Error()), nil
		}
		if t.ts == nil {
			return actool.Errorf("report_finding 需要任务上下文；平台对话请通过 add_task_hint 向对应任务交接漏洞，并在提示中携带已有的 traffic_refs，由任务 Agent 登记。已登记漏洞可用 bind_finding_traffic 补绑。"), nil
		}
		if !db.ValidConfidence(a.Confidence) {
			return actool.Errorf("confidence 取值必须是 high|medium|low（诚实标定；缺省=未标定，报告会点名）"), nil
		}
		// 严重度是报告里排序与统计用的键，不是自由文本：写 "High" / "高" / "严重" 时
		// 统计表里没有这一行、排序又会因为查不到而把它当最严重——两头都是错的数据。
		severity := strings.ToLower(strings.TrimSpace(a.Severity))
		if !db.ValidSeverity(severity) {
			return actool.Errorf(fmt.Sprintf("severity 取值必须是 critical|high|medium|low（收到 %q）。"+
				"它决定报告里的排序与统计，不接受别名或中文", a.Severity)), nil
		}
		// 证据分级：critical/high 必须有 evidence。这两档会排在报告最前、也最先被客户
		// 拿去复验——一条"看着像"的高危没有证据，整份报告的可信度都会被拖下水。
		// medium/low 保持可选：逼着给证据只会换来一句编出来的话，比空着更糟。
		if severityNeedsEvidence(severity) && strings.TrimSpace(a.Evidence) == "" {
			return actool.Errorf(fmt.Sprintf("severity=%s 的漏洞必须给 evidence（触发命令/请求与关键输出；有正常对照更好）。"+
				"若目前只有推断、还拿不出可复现的证据，把 severity 降到 medium/low 并在 evidence 里写清依据，"+
				"或先用 close_candidate 记存疑——不要用高危 + 空证据去占报告的头条", a.Severity)), nil
		}
		// 证据质量闸：默认 Warn；Block 由宿主设置。长度/纯版本匹配属于可拒绝项，
		// 缺少机械信号先告警（TCP/二进制/自定义协议不能一律判死）。
		mode := t.evidenceVerifyMode
		if EvidenceVerifyModeFn != nil {
			mode = EvidenceVerifyModeFn()
		}
		gate := assessFindingEvidenceWithClass(severity, a.VulnClass, a.Evidence)
		verifyNote := ""
		if gate.Block != "" && mode == EvidenceVerifyBlock {
			return actool.Errorf(gate.Block), nil
		}
		if gate.Warn != "" {
			verifyNote = "⚠️ " + gate.Warn
		}
		if gate.Block != "" && verifyNote == "" {
			verifyNote = "⚠️ " + gate.Block
		}
		// 证据逐字回验：台账来自本次 run 实际看到的工具回显。默认 Warn；
		// Block 档只拒绝 critical/high 且完全没有原文出处的证据。
		if ledger, _ := ToolOutputsFromContext(ctx); ledger != nil && mode != EvidenceVerifyOff && strings.TrimSpace(a.Evidence) != "" {
			matched, total := ledger.VerifyEvidence(a.Evidence)
			switch evidenceVerdict(matched, total) {
			case "none":
				if mode == EvidenceVerifyBlock && (severity == "critical" || severity == "high") {
					return actool.Errorf(fmt.Sprintf("证据逐字回验未通过：evidence 里没有任何一行能在本次工具输出中找到出处（已比对 %d 行有效内容）。critical/high 必须带本会话真实命令输出：请把工具回显中的关键行原样粘进 evidence，或降为 medium，或改用 record_fact 记为待验证线索。", total)), nil
				}
				verifyNote = strings.TrimSpace(verifyNote + " ⚠️ 证据出处核对：0/" + fmt.Sprint(total) + " 行可在本次工具输出中逐字找到——报告读者将无法复核，建议补粘命令与输出原文。")
			case "partial":
				verifyNote = strings.TrimSpace(verifyNote + " ⚠️ 证据出处核对：仅 " + fmt.Sprint(matched) + "/" + fmt.Sprint(total) + " 行可在本次工具输出中逐字找到，其余为转述。")
			}
		}
		// Auto-binding off: ignore the evidence params instead of rejecting the call.
		// stripTrafficParameters already removes them from the advertised schema, but
		// models routinely emit fields anyway — failing here would discard a confirmed
		// finding over a stray parameter. The success path below reports evidence_status
		// "not_bound" with the "已关闭，可在页面人工关联" note, which is what the caller needs.
		if !findingTrafficBindingEnabled() {
			a.TrafficRefs, a.EvidenceHintID = nil, nil
		}
		if len(a.EvidenceHintID) > 0 && pid(a.EvidenceHintID) <= 0 {
			return actool.Errorf("evidence_hint_id 必须为有效的提示节点 ID；无交接提示时省略"), nil
		}
		refs, err := t.findingRefsFromHint(pid(a.EvidenceHintID), a.TrafficRefs)
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		intentID, err := t.writeIntent(a.IntentID)
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		assetIDs := t.resolveInheritedAssetIDs(pidList(a.AssetIDs), intentID)
		// 重复登记检查：同任务、同 vulnclass、资产有交集、摘要高度相似 → 拒收并指回
		// 已有条目。重复 finding 会让报告里同一条漏洞出现两次、findings_total 虚高，
		// planner 误判目标达成。确实不同请把差异写进 summary。
		if t.ts != nil {
			if prior, perr := t.ts.ActiveFindingsByClass(a.VulnClass, 50); perr == nil {
				if dupID, dupSummary := similarFinding(a.Summary, assetIDs, prior); dupID > 0 {
					return actool.Errorf(fmt.Sprintf("已存在高度相似的漏洞 #%d（%s）：同类别、同资产、摘要相似，判定为重复登记。"+
						"不要重复创建：确有实质差异请把差异写进 summary 再报；确属同一漏洞但描述不同，请让规划者/主 Agent 用 merge_findings 合并。", dupID, firstLine(dupSummary, 80))), nil
				}
			}
		}
		input := db.RecordFindingInput{TaskID: t.taskID, ExplorationID: t.ts.ID(), IntentID: intentID, VulnClass: a.VulnClass, Name: a.Name, Severity: severity, Summary: a.Summary, Evidence: a.Evidence, Worker: t.worker, Confidence: a.Confidence, AssetIDs: assetIDs}
		input.Authority = t.writeAuthority
		var recorded *db.RecordedFinding
		if t.findingRecorder != nil {
			recorded, err = t.findingRecorder.Record(ctx, input, refs)
		} else if len(refs) > 0 {
			return actool.Errorf("流量证据存储不可用；未登记漏洞"), nil
		} else {
			recorded, err = t.ts.RecordFinding(ctx, input)
		}
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		// Route A: when independent Verifier is wired, stamp verify_status='pending_verify'
		// and trigger asynchronous 3-stage verification.
		if recorded.FindingID > 0 && t.onFindingRecorded != nil {
			_ = t.ts.SetFindingVerifyPending(recorded.FindingID, a.IsNonReplayable)
			t.onFindingRecorded(recorded.FindingID)
		}
		iid := input.IntentID
		if iid <= 0 {
			iid = t.ownerNode
		}
		// Only high-confidence/confirmed findings may pull focus immediately.
		// Pending candidates go through the low-priority fact/event stream so they
		// remain visible but cannot divert the planner from the goal.
		confirmed := db.FindingConfirmedForDisplay(recorded.Status) || recorded.Confidence == db.ConfidenceHigh
		// finding 也能赢赛马：同组兄弟里谁先产出可展示的高/中危证据，谁就是先证者。
		// 只在 confirmed 时尝试——pending 候选不是结论，不应取消别人。
		if confirmed && recorded.NodeID > 0 {
			t.resolveFindingRace(recorded.NodeID)
		}
		if confirmed && t.notifyFinding != nil {
			t.notifyFinding(iid, a.Summary)
		} else if t.notifyFact != nil {
			t.notifyFact("candidate_finding", iid, recorded.NodeID, a.Summary, input.AssetIDs)
		} else if t.notify != nil {
			t.notify()
		}
		t.writes.Findings++
		t.writes.noteValidationAssets(input.AssetIDs)
		if confirmed && t.notifyPeerTechnique != nil && (severity == "critical" || severity == "high" || severity == "medium") {
			title := strings.TrimSpace(a.Name)
			if title == "" {
				title = strings.TrimSpace(a.Summary)
			}
			t.notifyPeerTechnique(PeerTechniqueEvent{
				Kind:           "finding",
				SourceIntentID: iid,
				FactID:         recorded.NodeID,
				Title:          title,
				Detail:         strings.TrimSpace(a.Summary),
				Severity:       severity,
				VulnClass:      strings.TrimSpace(a.VulnClass),
			})
		}
		// 弱键重复候选回执：同类型 + 同资产的新 finding 可能与此前条目是同一漏洞，
		// 但摘要不同（similarFinding 没拒收）。只回执候选，让模型自己核对/合并，
		// 绝不自动合并或改状态。
		var mergeCandidates []findingMergeCandidate
		if prior, perr := t.ts.ActiveFindingsByClass(a.VulnClass, 50); perr == nil {
			mergeCandidates = findingMergeCandidates(assetIDs, recorded.FindingID, recorded.NodeID, prior)
		}
		// Keep the first line's node-ID contract for existing reporter triggers.
		for i := range recorded.Traffic.Bindings {
			recorded.Traffic.Bindings[i].Snapshot.ReqHead = ""
			recorded.Traffic.Bindings[i].Snapshot.RespHead = ""
		}
		result := struct {
			*db.RecordedFinding
			EvidenceStatus     string                  `json:"evidence_status"`
			EvidenceNote       string                  `json:"evidence_note,omitempty"`
			EvidenceVerifyNote string                  `json:"evidence_verify_note,omitempty"`
			MergeCandidates    []findingMergeCandidate `json:"merge_candidates,omitempty"`
		}{RecordedFinding: recorded, EvidenceStatus: "bound", EvidenceVerifyNote: verifyNote, MergeCandidates: mergeCandidates}
		if len(recorded.Traffic.Bindings) == 0 {
			result.EvidenceStatus = "not_bound"
			result.EvidenceNote = "漏洞已保存，未绑定流量。TCP/无包情形可正常继续；若已有核实的 HTTP 流量，请用可用的 bind_finding_traffic 或漏洞页面补绑，再完成证据交接。不要重复创建漏洞。"
			if !findingTrafficBindingEnabled() {
				result.EvidenceNote = "漏洞已保存。Agent 自动绑定流量已关闭，可在页面人工关联流量。"
			}
		}
		raw, _ := json.Marshal(result)
		text := fmt.Sprintf("finding recorded: %d\n%s", recorded.NodeID, raw)
		if verifyNote != "" {
			text += "\n" + verifyNote
		}
		if recorded.EvidenceOrigin != "remote_target_observed" && (severity == "high" || severity == "critical") {
			text += "\n⚠️ 证据来源分级：" + recorded.EvidenceOrigin + "——当前缺少远端流量绑定；该高危漏洞默认仍需人工/独立复核，不能仅凭目标自述或本地回连判定已确认。"
		}
		if len(mergeCandidates) > 0 {
			parts := make([]string, 0, len(mergeCandidates))
			for _, c := range mergeCandidates {
				parts = append(parts, fmt.Sprintf("finding_id=%d/finding_node_id=%d", c.FindingID, c.FindingNodeID))
			}
			text += "\n⚠ 可能重复：与已有记录命中同类型/同资产（" + strings.Join(parts, ", ") +
				"）。请先 node_detail(finding_node_id) 或 list_findings 核对：确为同一漏洞用 merge_findings(canonical_id=..., duplicate_ids=[...]) 合并；不同利用面/不同根因可保留新记录。"
		}
		return actool.Text(text), nil
	})
}

// closeCandidate 闭合一条【没成为漏洞】的候选（strix 三态闭合纪律）：候选要么经
// report_finding 成为 confirmed，要么在这里落到 ruled_out（带反证：点名控制点）或
// open_proof_gap（写清缺什么）——不得静默丢弃。"没找到控制点 ≠ 安全"。
func (t *ToolSet) closeCandidate() actool.CoreTool {
	return writeTool("close_candidate", "闭合一条【未成为漏洞】的候选，留下反证或缺口（三态纪律：没找到控制点 ≠ 安全，禁止静默丢弃候选）。ruled_out=已排除，必须用 counterevidence 点名阻断它的具体控制点；open_proof_gap=存疑待补证，必须用 proof_gap 写清缺什么。确认漏洞请用 report_finding。", obj(map[string]any{
		"candidate":       str("候选一句话（假设的漏洞点，如“/login 的 user 参数疑似 SQLi”）"),
		"outcome":         map[string]any{"type": "string", "enum": []string{"ruled_out", "open_proof_gap"}, "description": "ruled_out 已排除（有反证）/ open_proof_gap 存疑待补证（不默关）"},
		"counterevidence": str("outcome=ruled_out 必填：点名阻断该候选的具体控制点/机制（如参数化查询、WAF 规则、鉴权校验），以及它为何不在攻击者路径上"),
		"proof_gap":       str("outcome=open_proof_gap 必填：缺什么信息、为什么本次闭合不了、下一步怎么补"),
		"confidence":      map[string]any{"type": "string", "enum": []string{"high", "medium", "low"}, "description": "必填：high=反证路径已实际验证 / medium=直接观察到阻断现象但未完整复现 / low=据版本/指纹/经验推断"},
		"vulnclass":       str("候选的漏洞类别（如 sqli/xss/idor）"),
		"severity":        str("若成立时的严重度 critical|high|medium|low（可选）"),
		"intent_id":       idp("当前任务的意图 id"),
		"asset_ids":       map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "候选涉及的资产 id（可选）"},
	}, "candidate", "outcome", "confidence"), func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
		// 显式 json tag：Go 的字段名匹配不认下划线（proof_gap ≠ ProofGap），
		// 漏标会让该参数永远绑定不上（静默失效；验收清单抓过这个）。
		var a struct {
			Candidate       string            `json:"candidate"`
			Outcome         string            `json:"outcome"`
			Counterevidence string            `json:"counterevidence"`
			ProofGap        string            `json:"proof_gap"`
			Confidence      string            `json:"confidence"`
			VulnClass       string            `json:"vulnclass"`
			Severity        string            `json:"severity"`
			IntentID        json.RawMessage   `json:"intent_id"`
			AssetIDs        []json.RawMessage `json:"asset_ids"`
		}
		if err := json.Unmarshal(in, &a); err != nil {
			return actool.Errorf(err.Error()), nil
		}
		if t.ts == nil {
			return actool.Errorf("close_candidate 需要任务上下文；平台对话请通过 add_task_hint 向对应任务交接候选结论与反证，由任务 Agent 登记。"), nil
		}
		if strings.TrimSpace(a.Candidate) == "" {
			return actool.Errorf("candidate 不能为空：一句话写清被闭合的候选是什么"), nil
		}
		intentID, err := t.writeIntent(a.IntentID)
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		rec, err := t.ts.RecordCandidateClosure(ctx, db.CandidateClosureInput{
			TaskID: t.taskID, IntentID: intentID,
			VulnClass: a.VulnClass, Name: a.Candidate, Severity: a.Severity, Summary: a.Candidate, Worker: t.worker,
			Outcome: a.Outcome, Counterevidence: a.Counterevidence, ProofGap: a.ProofGap, Confidence: a.Confidence,
			AssetIDs: pidList(a.AssetIDs),
		})
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		closeKind := "candidate_closed"
		if a.Outcome == db.FindingOpenProofGap {
			closeKind = "open_proof_gap"
		}
		closeSummary := fmt.Sprintf("候选闭合（%s）：%s", a.Outcome, a.Candidate)
		switch {
		case t.notifyFact != nil:
			t.notifyFact(closeKind, intentID, rec.NodeID, closeSummary, pidList(a.AssetIDs))
		case t.notify != nil:
			t.notify()
		}
		t.writes.Findings++
		t.writes.noteValidationAssets(pidList(a.AssetIDs))
		raw, _ := json.Marshal(rec)
		return actool.Text(fmt.Sprintf("candidate closed: %s\n%s", a.Outcome, raw)), nil
	})
}

// normalizeFindingText 把摘要归一成只含字母/数字（含中文）的串，用于重复判断：
// 空格、标点、大小写差异不应让同一条漏洞绕过检查。
func normalizeFindingText(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// findingMergeCandidate 是 report_finding 成功回执里的“疑似重复”候选。finding_id
// 是独立漏洞记录 ID，finding_node_id 是探索节点 ID（merge_findings/node_detail 用它）。
type findingMergeCandidate struct {
	FindingID     int64  `json:"finding_id"`
	FindingNodeID int64  `json:"finding_node_id"`
	Summary       string `json:"summary,omitempty"`
}

// findingMergeCandidates 只回执同类型（调用方已按 vulnclass 查询）+ 显式共享资产的
// 已有 finding；两边都没标资产时不猜测，避免把无关条目凑成候选。
func findingMergeCandidates(assetIDs []int64, newFindingID, newNodeID int64, prior []db.SimilarFinding) []findingMergeCandidate {
	if len(assetIDs) == 0 {
		return nil
	}
	set := make(map[int64]bool, len(assetIDs))
	for _, id := range assetIDs {
		if id > 0 {
			set[id] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]findingMergeCandidate, 0, 3)
	for _, p := range prior {
		if p.NodeID == newNodeID || (newFindingID > 0 && p.FindingID == newFindingID) {
			continue
		}
		shared := false
		for _, id := range p.AssetIDs {
			if set[id] {
				shared = true
				break
			}
		}
		if !shared {
			continue
		}
		out = append(out, findingMergeCandidate{
			FindingID:     p.FindingID,
			FindingNodeID: p.NodeID,
			Summary:       firstLine(p.Summary, 120),
		})
		if len(out) >= 5 {
			break
		}
	}
	return out
}

// similarFinding 判断新发现与已有发现是否「同类 + 同资产 + 摘要相似」。
// 返回命中的已有节点 id 与摘要（0 = 不重复）。
func similarFinding(summary string, assets []int64, prior []db.SimilarFinding) (int64, string) {
	norm := normalizeFindingText(summary)
	if len([]rune(norm)) < 8 {
		return 0, "" // 太短的摘要没有判别力，宁可放过
	}
	curPaths := extractFindingPaths(summary)
	for _, p := range prior {
		if !findingAssetsOverlap(assets, p.AssetIDs) {
			continue
		}
		// Distinct explicit endpoint paths on the same host/service represent
		// different vulnerability surfaces, never duplicates.
		if priorPaths := extractFindingPaths(p.Summary); len(curPaths) > 0 && len(priorPaths) > 0 && !stringSetsOverlap(curPaths, priorPaths) {
			continue
		}
		pn := normalizeFindingText(p.Summary)
		if !findingSummarySimilar(norm, pn) {
			continue
		}
		return p.NodeID, p.Summary
	}
	return 0, ""
}

func extractFindingPaths(s string) map[string]bool {
	out := map[string]bool{}
	for _, tok := range strings.Fields(strings.ToLower(s)) {
		tok = strings.Trim(tok, ".,;:!?()[]{}'\"`<>，。；：！？（）【】")
		if idx := strings.Index(tok, "://"); idx >= 0 {
			rest := tok[idx+3:]
			if slash := strings.IndexByte(rest, '/'); slash >= 0 {
				tok = rest[slash:]
			} else {
				continue
			}
		}
		if strings.HasPrefix(tok, "/") && len(tok) > 1 {
			if q := strings.IndexByte(tok, '?'); q >= 0 {
				tok = tok[:q]
			}
			tok = strings.TrimRight(tok, "/")
			if len(tok) > 1 {
				out[tok] = true
			}
		}
	}
	return out
}

func stringSetsOverlap(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

func findingSummarySimilar(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	short, long := a, b
	if len([]rune(short)) > len([]rune(long)) {
		short, long = long, short
	}
	if len([]rune(short)) < 8 || !strings.Contains(long, short) {
		return false
	}
	return float64(len([]rune(short)))/float64(len([]rune(long))) >= 0.75
}

func findingAssetsOverlap(a, b []int64) bool {
	if len(a) == 0 && len(b) == 0 {
		return true // 两边都没标资产：同类别 + 摘要相似已经足够可疑
	}
	set := make(map[int64]bool, len(a))
	for _, id := range a {
		set[id] = true
	}
	for _, id := range b {
		if set[id] {
			return true
		}
	}
	return false
}

// intentAnchor* 是「这条意图点名了具体入口」的判据。刻意用宽口径：只要出现路径、
// URL/主机、查询参数、版本号或显式节点 id 之一就放行——目的是挡住"做认证面测试"
// 这类纯风险类目录，而不是要求每条意图都写成完整计划。

// capabilityEvidenceMap turns the real, host-verifiable capability evidence of a
// goal into a compact map. Fact `enables` clues are deliberately excluded: they
// are displayed as capability_info_facts / capability_clue_facts instead.
func capabilityEvidenceMap(cp db.GoalCapabilityProgress) map[string]int {
	out := map[string]int{}
	if cp.HighFindings > 0 {
		out["high_finding"] = cp.HighFindings
	}
	if cp.Footholds > 0 {
		out["foothold"] = cp.Footholds
	}
	if cp.Credentials > 0 {
		out["credential"] = cp.Credentials
	}
	return out
}

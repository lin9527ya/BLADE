package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
)

// queryEntities lets Planner perform zero-token read-only keyword/tag queries
// across historical/folded exploration nodes AND visible task assets to
// synthesize cross-branch clues on demand.
func (t *ToolSet) queryEntities() actool.CoreTool {
	return t.readExpTool("query_entities",
		"零消耗跨分支实体/凭据/线索检索（只读）：按 keyword 或 tag 穿透已折叠分支与可见资产，把不同分支的孤立线索（如分支 A 泄露的密钥/内网地址 与 分支 B 的上传点/管理接口）串联成复合攻击链。",
		obj(map[string]any{
			"keyword": str("可选：模糊匹配关键字（如 admin / jwt / 10.0 / upload / cookie / secret）"),
			"tag":     str("可选：过滤标签 — 节点类: fact|finding|intent|hint|refuted|stale；资产类: root_domain|ip|subdomain|app|service|endpoint|credential"),
			"limit":   intp("每类最多返回条数，默认 20，上限 50"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Keyword string `json:"keyword"`
				Tag     string `json:"tag"`
				Limit   int    `json:"limit"`
			}
			_ = json.Unmarshal(in, &a)
			limit := a.Limit
			if limit <= 0 {
				limit = 20
			}
			if limit > 50 {
				limit = 50
			}
			nodes, err := t.ts.QueryEntityNodes(a.Keyword, a.Tag, limit)
			if err != nil {
				return actool.Errorf("query_entities nodes: " + err.Error()), nil
			}
			nodeRows := make([]map[string]any, 0, len(nodes))
			for _, n := range nodes {
				var p map[string]any
				_ = json.Unmarshal(n.Payload, &p)
				row := map[string]any{
					"id":      n.ID,
					"kind":    n.Kind,
					"state":   n.State,
					"summary": clipLine(asText(p["summary"]), 160),
				}
				if n.BranchRootID > 0 {
					row["branch_root_id"] = n.BranchRootID
				}
				if n.IsRefuted {
					row["is_refuted"] = true
					if n.FoldedSummary != "" {
						row["folded_summary"] = n.FoldedSummary
					}
					if n.UnlockHint != "" {
						row["unlock_hint"] = n.UnlockHint
					}
				}
				if n.IsStale {
					row["is_stale"] = true
					if n.StaleReason != "" {
						row["stale_reason"] = n.StaleReason
					}
				}
				if n.Inherited {
					row["inherited"] = true
					row["source_task_id"] = n.SourceTaskID
				}
				nodeRows = append(nodeRows, row)
			}
			var assetRows []map[string]any
			if t.as != nil && t.taskID > 0 {
				assets, aerr := t.as.QueryEntityAssets(t.taskID, a.Keyword, a.Tag, limit)
				if aerr == nil && len(assets) > 0 {
					assetRows = make([]map[string]any, 0, len(assets))
					for _, asset := range assets {
						row := map[string]any{
							"id":   asset.ID,
							"type": asset.Type,
						}
						if asset.URL != "" {
							row["url"] = asset.URL
						}
						if asset.Domain != "" {
							row["domain"] = asset.Domain
						}
						if asset.IP != "" {
							row["ip"] = asset.IP
						}
						if asset.Port != nil && *asset.Port > 0 {
							row["port"] = *asset.Port
						}
						if asset.StatusCode != nil && *asset.StatusCode > 0 {
							row["status_code"] = *asset.StatusCode
						}
						if asset.PageTitle != "" {
							row["page_title"] = clipLine(asset.PageTitle, 80)
						}
						if len(asset.Technologies) > 0 {
							row["technologies"] = asset.Technologies
						}
						if len(asset.Auth) > 0 {
							row["has_auth"] = true
						}
						assetRows = append(assetRows, row)
					}
				}
			}
			return jsonResult(map[string]any{
				"nodes":  nodeRows,
				"assets": assetRows,
			})
		})
}

// markFactStale marks a historical fact node as stale without mutating its
// original payload, emitting an append-only tail notice in future projections
// while preserving chronological KV-cache prefix stability.
func (t *ToolSet) markFactStale() actool.CoreTool {
	return t.writeExpTool("mark_fact_stale",
		"将历史事实节点标记为已过时/失效（如凭证轮换、环境重置、误判前提）。不篡改原节点内容以保持前缀 KV 缓存稳定，系统会在后续态势与 Worker 上下文末尾自动追加失效通告。",
		obj(map[string]any{
			"fact_id": idp("要标记失效的 fact 节点 id"),
			"reason":  str("简短失效原因（如「admin Cookie 已 401 失效」「该端口服务已重启关闭」）"),
		}, "fact_id", "reason"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				FactID json.RawMessage `json:"fact_id"`
				Reason string          `json:"reason"`
			}
			_ = json.Unmarshal(in, &a)
			factID := pid(a.FactID)
			reason := strings.TrimSpace(a.Reason)
			if factID <= 0 {
				return actool.Errorf("fact_id 必须为正整数"), nil
			}
			if reason == "" {
				return actool.Errorf("reason 不能为空"), nil
			}
			if err := t.ts.MarkNodeStale(factID, reason); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(fmt.Sprintf("已将 fact #%d 标记为 stale（%s）；后续态势与 Worker 末尾将收到状态变更通告。", factID, reason)), nil
		})
}

// populateRouteAProjection enriches Planner's blackboard overview with Route A's
// deterministic economic, surface-clustering, negative-knowledge, and stale-notice
// signals while stripping noisy overlapping diagnostic sections.
func (t *ToolSet) populateRouteAProjection(out map[string]any) {
	if t == nil || t.ts == nil || out == nil {
		return
	}
	// Strip noisy/overlapping heuristic diagnostic sections from default Planner view
	// while preserving long-horizon salience recall ("focus" branch_review/lead lanes).
	for _, k := range []string{
		"frontier_budget", "drift", "exploration_focus", "route_scorecard",
		"exploration_hint", "system_advisories", "delta_system_advisories",
	} {
		delete(out, k)
	}

	taskMode := db.TaskModeCoverage
	if t.taskID > 0 {
		taskMode = t.ts.TaskMode(t.taskID)
		out["task_mode"] = taskMode
		if pending := t.ts.PendingVerifyCount(t.taskID); pending > 0 {
			out["pending_verify_count"] = pending
		}
	}
	// In reachability (single-point breakthrough) mode, retain scope/host_count
	// awareness while removing untested/coverage-flattening pressure metrics so
	// Planner concentrates on the shortest high-impact path to top goals.
	if taskMode == db.TaskModeReachability {
		if cov, ok := out["coverage"].(map[string]any); ok {
			slim := map[string]any{}
			if sc, ok := cov["scope"]; ok {
				slim["scope"] = sc
			}
			if hc, ok := cov["host_count"]; ok {
				slim["host_count"] = hc
			}
			out["coverage"] = slim
		}
	}

	// Deterministic asset clustering (<=40 buckets across distinct hosts).
	if t.as != nil && t.taskID > 0 {
		if clusters, total, err := t.as.ClusteredTaskAssets(t.taskID, 40); err == nil && len(clusters) > 0 {
			out["asset_clusters"] = clusters
			if total > len(clusters) {
				out["asset_clusters_total"] = total
			}
		}
	}

	// Per-branch economic ROI visibility (tokens spent vs facts/proven/refuted).
	if t.taskID > 0 {
		spend, serr := t.ts.BranchTokenSpend(t.taskIDStr())
		yields, yerr := t.ts.BranchYieldStats()
		if serr == nil && (len(spend) > 0 || (yerr == nil && len(yields) > 0)) {
			seen := map[int64]bool{}
			var brIDs []int64
			for id := range spend {
				if id > 0 && !seen[id] {
					seen[id] = true
					brIDs = append(brIDs, id)
				}
			}
			for id := range yields {
				if id > 0 && !seen[id] {
					seen[id] = true
					brIDs = append(brIDs, id)
				}
			}
			if len(brIDs) > 0 {
				// Sort ascending by branch_root_id for KV-cache prefix stability.
				for i := 0; i < len(brIDs); i++ {
					for j := i + 1; j < len(brIDs); j++ {
						if brIDs[j] < brIDs[i] {
							brIDs[i], brIDs[j] = brIDs[j], brIDs[i]
						}
					}
				}
				if len(brIDs) > 20 {
					brIDs = brIDs[len(brIDs)-20:]
				}
				rows := make([]map[string]any, 0, len(brIDs))
				for _, id := range brIDs {
					y := yields[id]
					rows = append(rows, map[string]any{
						"branch_root_id": id,
						"tokens":         spend[id],
						"facts":          y.Facts,
						"proven":         y.Proven,
						"refuted":        y.Refuted,
					})
				}
				out["branch_token_costs"] = rows
			}
		}
	}

	// Refuted negative knowledge (deterministic 1-line folded_summary + unlock_hint, chronological ASC).
	if refuted, err := t.ts.ListRefutedForAssets(nil, 20); err == nil && len(refuted) > 0 {
		rows := make([]map[string]any, 0, len(refuted))
		for _, n := range refuted {
			row := map[string]any{"id": n.ID}
			if n.FoldedSummary != "" {
				row["folded_summary"] = n.FoldedSummary
			} else {
				var p map[string]any
				_ = json.Unmarshal(n.Payload, &p)
				row["folded_summary"] = fmt.Sprintf("[REFUTED | %s]", clipLine(asText(p["summary"]), 120))
			}
			if n.UnlockHint != "" {
				row["unlock_hint"] = n.UnlockHint
			}
			rows = append(rows, row)
		}
		out["refuted_paths"] = rows
	}

	// Append-only stale notices tail (chronological ASC).
	if stale, err := t.ts.ListStaleNodes(20); err == nil && len(stale) > 0 {
		rows := make([]map[string]any, 0, len(stale))
		for _, n := range stale {
			rows = append(rows, map[string]any{
				"fact_id": n.ID,
				"reason":  n.StaleReason,
			})
		}
		out["stale_notices"] = rows
	}
}

// renderWorkerTaskModeBlock appends a concise exploration-mode mandate to the
// Worker's launch turn so both Planner and Workers stay aligned on single-point
// breakthrough (reachability) vs systematic coverage.
func renderWorkerTaskModeBlock(mode string) string {
	switch db.NormalizeTaskMode(mode) {
	case db.TaskModeReachability:
		return "\n\n【当前任务探索模式：reachability（单点打穿）】请聚焦最短高危路径直奔顶层目标（RCE/提权/核心后台接管/密钥或敏感凭据）；命中高价值线索时优先就地纵深打穿，切勿在无法升级到顶层目标的低危/普通横向问题上耗费轮次。"
	default:
		return ""
	}
}

// renderWorkerRefutedAndStale builds the per-asset negative-knowledge + stale-notice
// tail block injected into a Worker's launch user message so it never repeats
// already-disproven paths on the same target assets.
func renderWorkerRefutedAndStale(ts *db.ExplorationStore, assetIDs []int64) string {
	if ts == nil {
		return ""
	}
	var b strings.Builder
	if refuted, err := ts.ListRefutedForAssets(assetIDs, 12); err == nil && len(refuted) > 0 {
		b.WriteString("\n\n【本目标已证伪路径（严禁无条件重复；仅当 unlock_hint 条件出现变化时才可重探）】\n")
		for _, n := range refuted {
			line := n.FoldedSummary
			if strings.TrimSpace(line) == "" {
				var p map[string]any
				_ = json.Unmarshal(n.Payload, &p)
				line = fmt.Sprintf("[REFUTED | %s]", clipLine(asText(p["summary"]), 140))
			}
			fmt.Fprintf(&b, "- #%d %s", n.ID, line)
			if n.UnlockHint != "" && !strings.Contains(line, n.UnlockHint) {
				fmt.Fprintf(&b, " | unlock: %s", n.UnlockHint)
			}
			b.WriteByte('\n')
		}
	}
	if stale, err := ts.ListStaleNodes(10); err == nil && len(stale) > 0 {
		b.WriteString("\n\n【历史事实失效通告（请勿继续依赖以下过期前提）】\n")
		for _, n := range stale {
			fmt.Fprintf(&b, "- fact #%d 已失效：%s\n", n.ID, n.StaleReason)
		}
	}
	return b.String()
}

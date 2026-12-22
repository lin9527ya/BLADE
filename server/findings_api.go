// 发现列表、详情、导出、血缘与增删改。
// 从 server.go 拆出：纯搬运，零行为变化。
package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/report"
)

// notifyFindingConfirmed wakes the owning task when a finding enters a
// confirmed-display state outside the worker report path (operator triage or a
// fixed retest). Candidate findings deliberately do not use this path.
func (s *Server) notifyFindingConfirmed(findingID int64) {
	if s == nil || s.m == nil || s.m.pg == nil || findingID <= 0 {
		return
	}
	f, err := s.m.pg.GetFinding(findingID)
	if err != nil || f == nil || f.TaskID == nil {
		return
	}
	task := s.m.ResolveTask(fmt.Sprint(*f.TaskID))
	if task == nil {
		return
	}
	var nodeID int64
	if f.NodeID != nil {
		nodeID = *f.NodeID
	}
	task.NotifyFindingConfirmed(nodeID, f.Summary)
}

func (s *Server) findings(w http.ResponseWriter, r *http.Request) {
	// 无 task 参数 → 全局「发现」页：从独立 findings 表读取（任务删除后 finding 依然保留）。
	// 带 task 参数 → 仅该任务（任务概览/发现 Tab 用），从 exploration_nodes 读（任务在则节点在）。
	q := r.URL.Query()
	taskParam := q.Get("task")
	if taskParam == "" {
		// 带 page/limit → 服务端分页 {items,total,...}；不带 → 裸数组（dashboard 汇总用，
		// 与 intents 端点的兼容策略一致）。筛选/排序统一下推到 SQL。
		if q.Get("page") == "" && q.Get("limit") == "" {
			fs, _ := s.m.pg.ListFindings(500)
			assets := s.resolveFindingAssets(fs)
			out := make([]FindingDTO, 0, len(fs))
			for _, f := range fs {
				out = append(out, findingFromDB(f, assets))
			}
			writeJSON(w, 200, out)
			return
		}
		page := findingPaginationParam(q.Get("page"), 1, 0)
		limit := findingPaginationParam(q.Get("limit"), 20, 200)
		fs, total, err := s.m.pg.ListFindingsPage(findingFilterFromQuery(q), page, limit)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		assets := s.resolveFindingAssets(fs)
		out := make([]FindingDTO, 0, len(fs))
		for _, f := range fs {
			out = append(out, findingFromDB(f, assets))
		}
		writeJSON(w, 200, map[string]any{"items": out, "total": total, "page": page, "page_size": limit})
		return
	}
	t := s.m.ResolveTask(taskParam)
	if t == nil {
		writeJSON(w, 200, []any{})
		return
	}
	f, err := t.Store.ListByKind(db.KindFinding, 200)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	tid, _ := strconv.ParseInt(t.ID, 10, 64)
	meta, err := s.m.pg.FindingMetaByNodeID(tid)
	if err != nil {
		log.Printf("[findings] task=%s meta: %v", t.ID, err)
	}
	var aidSet []int64
	for _, m := range meta {
		aidSet = append(aidSet, m.AssetIDs...)
	}
	assets := s.resolveAssetIDs(aidSet)
	out := findingDTOsForTask(t, f, meta, assets)

	// Related-task findings are a live, read-only view. Provenance metadata lets
	// the task UI suppress mutation affordances while retaining stable ids.
	sources, err := t.Store.DirectSourceStores()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	for _, source := range sources {
		nodes, listErr := source.Store.ListByKind(db.KindFinding, 200)
		if listErr != nil {
			writeErr(w, 500, listErr.Error())
			return
		}
		for _, node := range nodes {
			node.SourceTaskID = source.Task.TaskID
			node.Inherited = true
		}
		sourceMeta, metaErr := s.m.pg.FindingMetaByNodeID(source.Task.TaskID)
		if metaErr != nil {
			log.Printf("[findings] source_task=%d meta: %v", source.Task.TaskID, metaErr)
		}
		var sourceAssetIDs []int64
		for _, item := range sourceMeta {
			sourceAssetIDs = append(sourceAssetIDs, item.AssetIDs...)
		}
		out = append(out, findingDTOsForOwner(
			i64s(source.Task.TaskID),
			source.Task.Description,
			nodes,
			sourceMeta,
			s.resolveAssetIDs(sourceAssetIDs),
		)...)
	}
	writeJSON(w, 200, out)
}

// normFilter maps the frontend's "all" sentinel (and empty) to "" so the DB layer
// treats it as no filter.
func normFilter(v string) string {
	if v == "all" {
		return ""
	}
	return v
}

// resolveFindingAssets loads every asset anchored by the given findings, keyed by
// id, so each finding DTO can render its assets' labels.
func (s *Server) resolveFindingAssets(fs []*db.DBFinding) map[int64]*db.Asset {
	var ids []int64
	for _, f := range fs {
		ids = append(ids, f.AssetIDs...)
	}
	return s.resolveAssetIDs(ids)
}

// resolveAssetIDs de-dupes ids and loads their asset rows into an id→asset map.
func (s *Server) resolveAssetIDs(ids []int64) map[int64]*db.Asset {
	assets := map[int64]*db.Asset{}
	seen := map[int64]bool{}
	var uniq []int64
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return assets
	}
	list, err := s.m.pg.Assets().GetByIDs(uniq)
	if err != nil {
		log.Printf("[findings] resolve assets: %v", err)
	}
	for _, a := range list {
		assets[a.ID] = a
	}
	return assets
}

// findingStats serves the whole-table aggregates (stat cards + vuln-class filter)
// for the paginated 发现 page.
// findingStatsCache 是发现统计的进程内缓存。仪表盘每 5 秒轮询一次，而 FindingStats
// 会全表扫 + 解析所有归档；20 秒缓存足以服务多个页面/标签页，又不会让新发现长时间不可见。
var findingStatsCache struct {
	mu sync.Mutex
	at time.Time
	st *db.FindingStats
}

func (s *Server) findingStats(w http.ResponseWriter, r *http.Request) {
	findingStatsCache.mu.Lock()
	if findingStatsCache.st != nil && time.Since(findingStatsCache.at) < 20*time.Second {
		st := findingStatsCache.st
		findingStatsCache.mu.Unlock()
		writeJSON(w, 200, st)
		return
	}
	findingStatsCache.mu.Unlock()
	st, err := s.m.pg.FindingStats()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	findingStatsCache.mu.Lock()
	findingStatsCache.st = st
	findingStatsCache.at = time.Now()
	findingStatsCache.mu.Unlock()
	writeJSON(w, 200, st)
}

// getFinding returns one finding by its standalone-table id (DTO finding_id),
// with anchored assets resolved for display.
func (s *Server) getFinding(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	f, err := s.m.pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if f == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	assets := s.resolveAssetIDs(f.AssetIDs)
	dto := findingFromDB(f, assets)
	s.enrichFindingCollab(&dto, id)
	if contextTaskID := strings.TrimSpace(r.URL.Query().Get("context_task")); contextTaskID != "" {
		contextTask := s.m.ResolveTask(contextTaskID)
		if contextTask == nil {
			writeErr(w, 404, "context task not found")
			return
		}
		sourceTaskID, inherited, allowed := findingProvenanceInTask(contextTask, f.TaskID)
		if !allowed {
			writeErr(w, 404, "finding not available in task context")
			return
		}
		dto.SourceTaskID = sourceTaskID
		dto.Inherited = inherited
	}
	writeJSON(w, 200, dto)
}

// findingsExport 导出发现页的漏洞。
//
//	scope   = filtered（沿用页面筛选）| all（全部）| selected（勾选的 ids）
//	format  = md-single（整合一份 .md）| md-zip（一漏洞一 .md,打包 zip）
//	          | csv | json
//	ids     = 逗号分隔的 finding id（scope=selected 时必填）
//	mode    = consolidated（把案例合并为一条统一报告）| 空（逐条，legacy）
//	include_originals = mode=consolidated 时是否同时附原始子报告（默认否）
//	筛选参数 severity/status/vulnclass/task_id/q/sort 与列表接口一致（scope=filtered 用）。
func (s *Server) findingsExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	scope := q.Get("scope")
	format := q.Get("format")

	var ids []int64
	var filter db.FindingFilter
	switch scope {
	case "selected":
		for _, part := range strings.Split(q.Get("ids"), ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, err := strconv.ParseInt(part, 10, 64)
			if err != nil || id <= 0 {
				writeErr(w, 400, "bad finding id: "+part)
				return
			}
			ids = append(ids, id)
		}
		if len(ids) == 0 {
			writeErr(w, 400, "no findings selected")
			return
		}
	case "all":
		// 空 filter = 不加任何条件。
	case "filtered", "":
		filter = findingFilterFromQuery(q)
	default:
		writeErr(w, 400, "bad scope: "+scope)
		return
	}

	fs, err := s.m.pg.ListFindingsForExport(filter, ids)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}

	var casePlan *findingCaseExportPlan
	if q.Get("mode") == "consolidated" {
		fs, casePlan, err = s.prepareFindingCaseExport(fs)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	stage, err := os.MkdirTemp("", "blade-finding-export-")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer os.RemoveAll(stage)
	if err = s.evidenceStore().StageFindingsExport(r.Context(), fs, stage, format == "md-zip"); err != nil {
		evidenceError(w, err)
		return
	}
	if casePlan != nil {
		fs, err = s.consolidateFindingCaseExport(fs, casePlan, q.Get("include_originals") == "true")
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	now := time.Now()
	stamp := now.Format("20060102-150405")
	setDownload := func(contentType, filename string) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	}

	switch format {
	case "md-single":
		setDownload("text/markdown; charset=utf-8", "findings-"+stamp+".md")
		_, _ = w.Write([]byte(report.FindingsMarkdown(fs, now)))
	case "md-zip":
		path := filepath.Join(stage, "findings.zip")
		if err := buildFindingsEvidenceZip(path, fs, stage, now); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		file, err := os.Open(path)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		defer file.Close()
		setDownload("application/zip", "findings-"+stamp+".zip")
		http.ServeContent(w, r, "findings.zip", now, file)
	case "csv":
		setDownload("text/csv; charset=utf-8", "findings-"+stamp+".csv")
		_, _ = w.Write(report.FindingsCSV(fs))
	case "json":
		assets := s.resolveFindingAssets(fs)
		out := make([]FindingDTO, 0, len(fs))
		for _, f := range fs {
			for i := range f.TrafficBindings {
				f.TrafficBindings[i].Snapshot.ReqHead = ""
				f.TrafficBindings[i].Snapshot.RespHead = ""
			}
			out = append(out, findingFromDB(f, assets))
		}
		setDownload("application/json; charset=utf-8", "findings-"+stamp+".json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
	default:
		writeErr(w, 400, "bad format: "+format)
	}
}

func findingProvenanceInTask(contextTask *Task, findingTaskID *int64) (sourceTaskID string, inherited, allowed bool) {
	if contextTask == nil || findingTaskID == nil {
		return "", false, false
	}
	contextID, err := strconv.ParseInt(contextTask.ID, 10, 64)
	if err != nil {
		return "", false, false
	}
	if *findingTaskID == contextID {
		return "", false, true
	}
	for _, sourceID := range contextTask.lifecycleSnapshot().SourceTaskIDs {
		if sourceID == *findingTaskID {
			return i64s(sourceID), true, true
		}
	}
	return "", false, false
}

// findingLineage returns the exploration sub-DAG from the task root to this
// finding's node — the finding node + all its ancestors + edges among them — so
// the detail page can show "how this finding was reached". Empty {nodes,edges}
// when the finding has no node/task (e.g. the originating task was deleted).
func (s *Server) findingLineage(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	f, err := s.m.pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if f == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	empty := map[string]any{"nodes": []any{}, "edges": []any{}}
	if f.NodeID == nil || f.TaskID == nil {
		writeJSON(w, 200, empty)
		return
	}
	t := s.m.ResolveTask(i64s(*f.TaskID))
	if t == nil {
		writeJSON(w, 200, empty)
		return
	}
	nodes, edges, err := t.Store.FindingLineage(*f.NodeID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := t.Store.PopulateEvidenceReadState(nodes); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := t.Store.PopulateFindingStatuses(nodes); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"nodes": taskNodeDTOs(nodes, s.credentialPlaintextEnabled()), "edges": edgeDTOs(edges)})
}

// patchFinding partially updates a finding: any subset of {status, severity}.
// The id is the standalone findings-table id (DTO finding_id). Severity edits are
// mirrored onto the originating exploration node so the per-task view stays in
// sync. Returns the updated finding DTO.
func (s *Server) patchFinding(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	var body struct {
		Status          *string `json:"status"`
		Severity        *string `json:"severity"`
		Name            *string `json:"name"`
		VulnClass       *string `json:"vulnclass"`
		RetractReason   *string `json:"retract_reason"`
		Confidence      *string `json:"confidence"`
		Counterevidence *string `json:"counterevidence"`
		ProofGap        *string `json:"proof_gap"`
		// 发现协作字段
		Assignee    *string   `json:"assignee"`
		DueAt       *string   `json:"due_at"`
		CVSSScore   *float64  `json:"cvss_score"`
		CVEIDs      *[]string `json:"cve_ids"`
		Remediation *string   `json:"remediation"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	if body.Status == nil && body.Severity == nil && body.Name == nil && body.VulnClass == nil &&
		body.Confidence == nil && body.Counterevidence == nil && body.ProofGap == nil &&
		body.Assignee == nil && body.DueAt == nil && body.CVSSScore == nil && body.CVEIDs == nil && body.Remediation == nil {
		writeErr(w, 400, "nothing to update: provide status/severity/name/vulnclass/confidence/counterevidence/proof_gap/assignee/due_at/cvss_score/cve_ids/remediation")
		return
	}
	if body.Status != nil {
		if !db.ValidFindingStatus(*body.Status) {
			writeErr(w, 400, "bad status: "+*body.Status)
			return
		}
		// 候选闭合（ruled_out / open_proof_gap）同样要求带注记：反证点名控制点、
		// 存疑写清缺口——候选不得静默关闭。校验先行，避免状态翻过去了注记却缺失。
		if *body.Status == db.FindingRuledOut || *body.Status == db.FindingOpenProofGap {
			note := ""
			if *body.Status == db.FindingRuledOut && body.Counterevidence != nil {
				note = strings.TrimSpace(*body.Counterevidence)
			}
			if *body.Status == db.FindingOpenProofGap && body.ProofGap != nil {
				note = strings.TrimSpace(*body.ProofGap)
			}
			if note == "" {
				if *body.Status == db.FindingRuledOut {
					writeErr(w, 400, "ruled_out 需要 counterevidence（点名阻断该候选的控制点）")
				} else {
					writeErr(w, 400, "open_proof_gap 需要 proof_gap（写清缺什么信息）")
				}
				return
			}
		}
		// 撤回是终局语义：必须带原因（先落原因再翻状态，推送事件里原因已就位）。
		if *body.Status == db.FindingRetracted {
			reason := ""
			if body.RetractReason != nil {
				reason = strings.TrimSpace(*body.RetractReason)
			}
			if reason == "" {
				writeErr(w, 400, "retracted 需要 retract_reason（撤回原因）")
				return
			}
			if _, err := s.m.pg.SetFindingRetractReason(id, reason); err != nil {
				writeErr(w, 500, err.Error())
				return
			}
		}
		// 走带通知的版本：状态更新与「状态变更推送事件」在同一事务里落库，
		// 避免出现状态已改而推送事件丢失的窗口。事件登记失败不影响状态更新，
		// 所以只记日志、不向调用方报错。
		from, found, notified, err := s.m.pg.SetFindingStatusWithNotify(r.Context(), id, *body.Status)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if !found {
			writeErr(w, 404, "finding not found")
			return
		}
		if !notified && from != *body.Status {
			log.Printf("[notify] 状态变更事件未登记 finding=%d %s→%s（状态已更新）", id, from, *body.Status)
		}
		if from != *body.Status && db.FindingConfirmedForDisplay(*body.Status) && !db.FindingConfirmedForDisplay(from) {
			s.notifyFindingConfirmed(id)
		}
		if from != *body.Status && (*body.Status == db.FindingRetracted || *body.Status == db.FindingFalsePositive || *body.Status == db.FindingRuledOut) {
			if f, ferr := s.m.pg.GetFinding(id); ferr == nil && f != nil && f.NodeID != nil && *f.NodeID > 0 {
				if runningIDs, rerr := s.m.pg.RunningPlaybookValidationIntentsBySourceNode(*f.NodeID); rerr == nil && len(runningIDs) > 0 {
					steerText := fmt.Sprintf("你正在执行的打法卡片来源漏洞 #%d 已被标为 %s，对应 Playbook 已自动废弃。请立即调用 conclude_intent(outcome=\"negative\") 止损收尾，不要继续基于已作废打法试错。", id, *body.Status)
					for _, intentID := range runningIDs {
						_ = s.engine.SteerWork(intentID, steerText)
					}
				}
			}
		}
	}
	if body.Severity != nil {
		if !db.ValidSeverity(*body.Severity) {
			writeErr(w, 400, "bad severity: "+*body.Severity)
			return
		}
		n, err := s.m.pg.SetFindingSeverity(id, *body.Severity)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n == 0 {
			writeErr(w, 404, "finding not found")
			return
		}
	}
	if body.Name != nil {
		n, err := s.m.pg.SetFindingName(id, strings.TrimSpace(*body.Name))
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n == 0 {
			writeErr(w, 404, "finding not found")
			return
		}
	}
	if body.VulnClass != nil {
		n, err := s.m.pg.SetFindingVulnClass(id, strings.TrimSpace(*body.VulnClass))
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n == 0 {
			writeErr(w, 404, "finding not found")
			return
		}
	}
	if body.Status != nil && (*body.Status == db.FindingRuledOut || *body.Status == db.FindingOpenProofGap) {
		var counter, gap string
		if body.Counterevidence != nil {
			counter = *body.Counterevidence
		}
		if body.ProofGap != nil {
			gap = *body.ProofGap
		}
		if _, err := s.m.pg.SetFindingClosure(id, *body.Status, counter, gap); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if body.Confidence != nil {
		if !db.ValidConfidence(*body.Confidence) {
			writeErr(w, 400, "bad confidence: "+*body.Confidence)
			return
		}
		if _, err := s.m.pg.SetFindingConfidence(id, *body.Confidence); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	var collab db.FindingCollabPatch
	if body.Assignee != nil {
		assignee := strings.TrimSpace(*body.Assignee)
		if utf8.RuneCountInString(assignee) > maxFindingAssigneeRunes {
			writeErr(w, 400, "负责人最多 120 个字符")
			return
		}
		collab.Assignee = &assignee
	}
	if body.DueAt != nil {
		due, err := parseFindingDueAt(*body.DueAt)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		collab.SetDueAt = true
		collab.DueAt = due
	}
	if body.CVSSScore != nil {
		if *body.CVSSScore < 0 || *body.CVSSScore > 10 {
			writeErr(w, 400, "CVSS 分数必须在 0–10 之间")
			return
		}
		collab.CVSSScore = body.CVSSScore
	}
	if body.CVEIDs != nil {
		ids, err := normalizeFindingCVEIDs(*body.CVEIDs)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		collab.CVEIDs = &ids
	}
	if body.Remediation != nil {
		remediation := strings.TrimSpace(*body.Remediation)
		if utf8.RuneCountInString(remediation) > maxFindingRemediationRune {
			writeErr(w, 400, "修复建议最多 8000 个字符")
			return
		}
		collab.Remediation = &remediation
	}
	if collab.Assignee != nil || collab.SetDueAt || collab.CVSSScore != nil || collab.CVEIDs != nil || collab.Remediation != nil {
		if _, err := s.m.pg.UpdateFindingCollab(id, collab); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	f, err := s.m.pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if f == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	dto := findingFromDB(f, s.resolveAssetIDs(f.AssetIDs))
	s.enrichFindingCollab(&dto, id)
	writeJSON(w, 200, dto)
}

// deleteFinding removes a finding (findings row + originating exploration node).
// id is the standalone findings-table id (DTO finding_id).
func (s *Server) deleteFinding(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	n, err := s.m.pg.DeleteFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if n == 0 {
		writeErr(w, 404, "finding not found")
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": true, "id": id})
}

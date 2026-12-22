package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/intercept"
)

func (s *Server) listActiveFindingRetests(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	items, err := pg.ListActiveFindingRetests(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"retests": items})
}

func (s *Server) listFindingRetests(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	f, err := pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if f == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	items, err := pg.ListFindingRetests(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"retests": items})
}

func (s *Server) startFindingRetest(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	var req struct {
		Notes string `json:"notes"`
	}
	if !decodeConversationRequest(w, r, &req) {
		return
	}
	req.Notes = strings.TrimSpace(req.Notes)
	if utf8.RuneCountInString(req.Notes) > 4000 {
		writeErr(w, 400, "复测补充说明最多 4000 个字符")
		return
	}
	retest, created, err := s.startRetestForFinding(r.Context(), id, req.Notes)
	if err != nil {
		var se *retestStartError
		if errors.As(err, &se) {
			writeErr(w, se.code, se.err.Error())
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusAccepted
	}
	writeJSON(w, code, map[string]any{"retest": retest, "created": created})
}

// retestStartError 把“复测无法启动”的 HTTP 语义带到批量接口之外的调用点。
type retestStartError struct {
	code int
	err  error
}

func (e *retestStartError) Error() string { return e.err.Error() }
func (e *retestStartError) Unwrap() error { return e.err }

// startRetestForFinding 校验复测 Agent/工具并创建（或复用）复测会话。
// 单条与批量接口共用同一入口，避免两套校验漂移。
func (s *Server) startRetestForFinding(ctx context.Context, id int64, notes string) (*db.FindingRetest, bool, error) {
	pg := s.m.pg
	f, err := pg.GetFinding(id)
	if err != nil {
		return nil, false, err
	}
	if f == nil {
		return nil, false, &retestStartError{code: 404, err: errors.New("finding not found")}
	}
	a, err := pg.GetAgentByKey(db.FindingRetestAgentKey)
	if err != nil {
		return nil, false, err
	}
	if a == nil || !a.Enabled {
		return nil, false, &retestStartError{code: 409, err: errors.New("漏洞复测 Agent 不存在或未启用，请在 Agent 管理中配置 retester")}
	}
	for _, key := range []string{"get_finding_retest_context", "record_finding_retest_result"} {
		t, err := pg.GetTool(key)
		if err != nil {
			return nil, false, err
		}
		if t == nil || !t.Enabled || !slices.Contains(t.Agents, a.Key) {
			return nil, false, &retestStartError{code: 409, err: errors.New("请为复测 Agent 启用并绑定工具：" + key)}
		}
	}
	if s.resolveChatAgent(&db.Conversation{AgentKey: a.Key}) == nil {
		return nil, false, &retestStartError{code: 503, err: errors.New(s.chatUnavailableReason())}
	}
	if s.ctx.Err() != nil {
		return nil, false, &retestStartError{code: 503, err: errors.New("服务正在停止")}
	}
	retest, conv, created, err := pg.CreateFindingRetest(ctx, id, notes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, &retestStartError{code: 404, err: errors.New("finding not found")}
	}
	if err != nil {
		return nil, false, err
	}
	if created {
		busyKey := s.convBusyKey(conv.ID)
		s.chatRuns.mu.Lock()
		s.chatRuns.busy[busyKey] = true
		s.chatRuns.mu.Unlock()
		s.runConversationAs(ctx, conv, retest.InitialMessage(), busyKey)
	}
	return retest, created, nil
}

// startFindingRetestsBatch 逐条启动复测；每条独立返回，部分失败不影响其余。
func (s *Server) startFindingRetestsBatch(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		FindingIDs []int64 `json:"finding_ids"`
		Notes      string  `json:"notes"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return
	}
	req.Notes = strings.TrimSpace(req.Notes)
	if utf8.RuneCountInString(req.Notes) > 4000 {
		writeErr(w, 400, "复测补充说明最多 4000 个字符")
		return
	}
	if len(req.FindingIDs) == 0 {
		writeErr(w, 400, "finding_ids 不能为空")
		return
	}
	if len(req.FindingIDs) > 20 {
		writeErr(w, 400, "单次最多批量复测 20 条")
		return
	}
	out := make([]map[string]any, 0, len(req.FindingIDs))
	for _, id := range req.FindingIDs {
		row := map[string]any{"finding_id": id}
		if id <= 0 {
			row["error"] = "bad finding id"
			out = append(out, row)
			continue
		}
		retest, created, err := s.startRetestForFinding(r.Context(), id, req.Notes)
		if err != nil {
			row["error"] = err.Error()
			out = append(out, row)
			continue
		}
		row["retest_id"] = retest.ID
		row["created"] = created
		row["state"] = retest.Status
		if retest.ConversationID != nil {
			row["conversation_id"] = *retest.ConversationID
		}
		out = append(out, row)
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

// Both tools derive the finding from server-owned conversation context. Tool
// arguments cannot redirect a result into a different finding or conversation.
func (s *Server) findingRetestTools() []actool.CoreTool {
	return []actool.CoreTool{
		roTool("get_finding_retest_context", "读取当前复测会话关联的漏洞证据快照、复测状态、补充说明与当前任务约束。无参数，只能读取本会话。",
			objSchema(map[string]any{}), func(ctx context.Context, _ json.RawMessage) (actool.Result, error) {
				r, err := s.m.pg.FindingRetestForConversation(ctx, intercept.ConvIDFromContext(ctx))
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if r == nil {
					return actool.Errorf("当前会话未关联复测记录，请从漏洞详情发起复测"), nil
				}
				var constraints []db.Constraint
				f, err := s.m.pg.GetFinding(r.FindingID)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if f != nil && f.TaskID != nil {
					if task, ok := s.m.Task(strconv.FormatInt(*f.TaskID, 10)); ok {
						constraints, err = task.Store.ListConstraints()
						if err != nil {
							return actool.Errorf(err.Error()), nil
						}
					}
				}
				return jsonResult(map[string]any{"retest": r, "current_constraints": constraints})
			}),
		wrTool("record_finding_retest_result", "为当前复测会话保存唯一结论；原漏洞证据与报告保持不变。会话成功结束且结论为 fixed 时，系统自动将漏洞状态改为已修复；其他结论保留原状态。reproduced/fixed 必须提供本次独立复测观察，推荐同时填齐 baseline_evidence、proof_evidence、control_evidence 三要素。",
			objSchema(map[string]any{
				"verdict":           map[string]any{"type": "string", "enum": []string{"reproduced", "fixed", "inconclusive"}},
				"summary":           strParam("本次复测结论摘要"),
				"evidence":          strParam("Markdown：本次实际步骤、观察、对照、结论依据；无法确认则列出已检查内容和阻塞原因"),
				"baseline_evidence": strParam("可选（强烈推荐）：正常对照基线响应（未触发或合法身份下接口的正常行为）"),
				"proof_evidence":    strParam("可选（强烈推荐）：本次独立复现的最小触发请求与关键回显（或原触发已失效的证据）"),
				"control_evidence":  strParam("可选（强烈推荐）：负对照证伪（排除 WAF 统一拦截、缓存伪造、空壳 200 或普通报错的反证）"),
			}, "verdict", "summary", "evidence"), func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
				var a struct {
					Verdict          string `json:"verdict"`
					Summary          string `json:"summary"`
					Evidence         string `json:"evidence"`
					BaselineEvidence string `json:"baseline_evidence"`
					ProofEvidence    string `json:"proof_evidence"`
					ControlEvidence  string `json:"control_evidence"`
				}
				if err := json.Unmarshal(in, &a); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				triad := db.RetestTriad{
					BaselineEvidence: a.BaselineEvidence,
					ProofEvidence:    a.ProofEvidence,
					ControlEvidence:  a.ControlEvidence,
				}
				triadStatus, warnings, err := s.m.pg.RecordFindingRetestResultWithTriad(
					ctx, intercept.ConvIDFromContext(ctx), a.Verdict, a.Summary, a.Evidence, triad, s.retestTriadBlockEnabled())
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				out := map[string]any{"saved": true, "verdict": a.Verdict, "triad_status": triadStatus}
				if len(warnings) > 0 {
					out["warnings"] = warnings
				}
				return jsonResult(out)
			}),
	}
}

// Seed the editable agent atomically, without an automatic discovery trigger.
// Once seeded, user edits/deletion survive restarts; a pre-existing key is kept.
func (s *Server) seedFindingRetester() error {
	for _, t := range s.findingRetestTools() {
		schema, _ := json.Marshal(t.InputSchema())
		bindings, _ := json.Marshal([]string{db.FindingRetestAgentKey})
		if err := s.m.pg.SeedTool(t.Name(), t.Description(), schema, bindings); err != nil {
			return err
		}
	}
	const flag = "finding_retester_seed_v1"
	tx, err := s.m.pg.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Lock this migration, including concurrent server initialization.
	if _, err = tx.Exec(`SELECT pg_advisory_xact_lock(7337741010)`); err != nil {
		return err
	}
	var done string
	err = tx.QueryRow(`SELECT value FROM settings WHERE key=$1`, flag).Scan(&done)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if done == "true" {
		return nil
	}
	var id int64
	err = tx.QueryRow(`INSERT INTO agents(key,name,description,role,builtin,enabled)
	VALUES ($1,'漏洞复测','从漏洞详情手动启动，读取原证据并保存独立复测结论。','assistant',false,true)
	ON CONFLICT (key) DO NOTHING RETURNING id`, db.FindingRetestAgentKey).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if id > 0 {
		var pid int64
		if err = tx.QueryRow(`INSERT INTO agent_prompts(agent_id,version,template_text,note,updated_by,origin)
		VALUES ($1,1,$2,'内置默认','system','system') RETURNING id`, id, agent.RetesterDefaultPrompt).Scan(&pid); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE agents SET current_prompt_id=$1 WHERE id=$2`, pid, id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`INSERT INTO settings(key,value) VALUES ($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, flag); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) finishRetest(id int64, status, reason string) {
	var findingID int64
	var before string
	_ = s.m.pg.QueryRow(`SELECT r.finding_id, COALESCE(f.status,'')
FROM finding_retests r LEFT JOIN findings f ON f.id=r.finding_id WHERE r.id=$1`, id).Scan(&findingID, &before)
	if err := s.m.pg.FinishFindingRetest(id, status, reason); err != nil {
		// Surface failure to the conversation runner rather than inventing a result.
		log.Printf("[retest %d] finish: %v", id, err)
		return
	}
	// A completed "fixed" verdict can move a candidate into confirmed-display.
	// Wake the owning task so the planner sees the status change; a replay that
	// was already confirmed stays quiet.
	if status == "completed" && findingID > 0 && !db.FindingConfirmedForDisplay(before) {
		if f, err := s.m.pg.GetFinding(findingID); err == nil && f != nil && db.FindingConfirmedForDisplay(f.Status) {
			s.notifyFindingConfirmed(findingID)
		}
	}
}

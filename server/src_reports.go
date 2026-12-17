package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	_ "image/jpeg"
	"image/png"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/intercept"
	"github.com/lin9527ya/blade/mcphttp"
	"github.com/lin9527ya/blade/report"
	"github.com/lin9527ya/blade/safefs"
)

const (
	srcMCPProbeTimeout      = 10 * time.Second
	srcScreenshotMaxBytes   = 15 << 20
	srcRenderBrowserTimeout = 45 * time.Second
)

// SrcMCPServerStatus summarizes one configured Burp/Yakit MCP server for preflight & UI display.
type SrcMCPServerStatus struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Provider  string   `json:"provider"` // burp | yakit
	Transport string   `json:"transport"`
	URL       string   `json:"url,omitempty"`
	Enabled   bool     `json:"enabled"`
	Reachable *bool    `json:"reachable,omitempty"`
	Error     string   `json:"error,omitempty"`
	Hint      string   `json:"hint,omitempty"`
	Tools     []string `json:"tools,omitempty"`
}

// SrcMCPStatus represents overall Burp/Yakit MCP readiness for SRC report generation.
type SrcMCPStatus struct {
	Ready           bool                 `json:"ready"`
	Checked         bool                 `json:"checked"`
	MissingMCP      bool                 `json:"missing_mcp"`
	ConfiguredCount int                  `json:"configured_count"`
	EnabledCount    int                  `json:"enabled_count"`
	ActiveServer    string               `json:"active_server,omitempty"`
	ActiveProvider  string               `json:"active_provider,omitempty"`
	Message         string               `json:"message"`
	Hint            string               `json:"hint,omitempty"`
	Servers         []SrcMCPServerStatus `json:"servers"`
}

type srcEligibleFindingItem struct {
	FindingID    int64                `json:"finding_id"`
	NodeID       *int64               `json:"node_id,omitempty"`
	Title        string               `json:"title"`
	Severity     string               `json:"severity"`
	SeverityCN   string               `json:"severity_cn"`
	VulnClass    string               `json:"vulnclass"`
	Status       string               `json:"status"`
	Confidence   string               `json:"confidence,omitempty"`
	Target       string               `json:"target,omitempty"`
	TrafficCount int                  `json:"traffic_count"`
	LatestReport *db.FindingSrcReport `json:"latest_report,omitempty"`
}

type srcReportStartError struct {
	code      int
	errCode   string
	err       error
	mcpStatus *SrcMCPStatus
}

func (e *srcReportStartError) Error() string { return e.err.Error() }
func (e *srcReportStartError) Unwrap() error { return e.err }

type mcpDetailedCaller interface {
	CallDetailed(ctx context.Context, tool string, args any) (string, []mcphttp.ImageBlock, error)
}

// classifySrcTrafficMCP returns "burp", "yakit", or "" when m is not a recognized
// Burp Suite / Yakit traffic MCP server. Checks server name, endpoint/command/args,
// and discovered tool names so custom server aliases still match accurately.
func classifySrcTrafficMCP(m *db.MCPServer) string {
	if m == nil {
		return ""
	}
	meta := strings.ToLower(strings.Join([]string{
		m.Name,
		m.URL,
		m.Command,
		strings.Join(jsonStrSlice(m.Args), " "),
	}, " "))
	if strings.Contains(meta, "burp") {
		return "burp"
	}
	if strings.Contains(meta, "yakit") || containsToken(meta, "yak-mcp", "yak_mcp", "/yak") {
		return "yakit"
	}
	for _, toolName := range m.Tools {
		low := strings.ToLower(toolName)
		switch {
		case strings.Contains(low, "burp") ||
			strings.Contains(low, "get_proxy_http_history") ||
			strings.Contains(low, "send_http1_request") ||
			strings.Contains(low, "send_http2_request") ||
			strings.Contains(low, "create_repeater_tab"):
			return "burp"
		case strings.Contains(low, "yakit") ||
			strings.HasPrefix(low, "yak_") ||
			strings.Contains(low, "query_http_flow"):
			return "yakit"
		}
	}
	return ""
}

func containsToken(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

// checkSrcTrafficMCP inspects configured Burp / Yakit MCP servers. When probe=true,
// it actively dials enabled candidates to verify live connectivity and tool availability.
func (s *Server) checkSrcTrafficMCP(ctx context.Context, preferred string, probe bool) (SrcMCPStatus, error) {
	st := SrcMCPStatus{Checked: probe, Servers: []SrcMCPServerStatus{}}
	if s.m == nil || s.m.pg == nil {
		return st, errors.New("database unavailable")
	}
	all, err := s.m.pg.ListMCP()
	if err != nil {
		return st, err
	}

	preferred = strings.TrimSpace(preferred)
	var candidates []*db.MCPServer
	for _, m := range all {
		provider := classifySrcTrafficMCP(m)
		if provider == "" {
			continue
		}
		st.ConfiguredCount++
		if m.Enabled {
			st.EnabledCount++
		}
		candidates = append(candidates, m)
		st.Servers = append(st.Servers, SrcMCPServerStatus{
			ID:        m.ID,
			Name:      m.Name,
			Provider:  provider,
			Transport: m.Transport,
			URL:       m.URL,
			Enabled:   m.Enabled,
			Tools:     slices.Clone(m.Tools),
		})
	}

	if st.ConfiguredCount == 0 {
		st.MissingMCP = true
		st.Message = "缺少 Burp Suite MCP 或 Yakit MCP：系统尚未添加二者之一，无法获取请求流量与截图，不生成 SRC 报告。"
		st.Hint = "请前往「系统设置 → MCP 服务器」，通过推荐目录预填并启用 Burp Suite MCP 或 Yakit MCP。"
		return st, nil
	}
	if st.EnabledCount == 0 {
		st.MissingMCP = true
		st.Message = "Burp Suite MCP 或 Yakit MCP 均处于未启用状态，无法获取流量与截图，不生成 SRC 报告。"
		st.Hint = "请在「系统设置 → MCP 服务器」中启用已配置的 Burp 或 Yakit MCP 并测试连接。"
		return st, nil
	}

	if preferred != "" {
		matchedPreferred := false
		for _, c := range candidates {
			if c.Name == preferred && c.Enabled {
				matchedPreferred = true
				break
			}
		}
		if !matchedPreferred {
			st.Message = fmt.Sprintf("指定的 MCP 服务器 %q 不存在、未启用或不是 Burp/Yakit MCP", preferred)
			return st, nil
		}
	}

	if !probe {
		for _, srv := range st.Servers {
			if srv.Enabled && (preferred == "" || srv.Name == preferred) {
				st.ActiveServer = srv.Name
				st.ActiveProvider = srv.Provider
				break
			}
		}
		st.Ready = st.ActiveServer != ""
		if st.Ready {
			st.Message = fmt.Sprintf("已配置可用的 %s MCP（%s）", strings.ToUpper(st.ActiveProvider), st.ActiveServer)
		}
		return st, nil
	}

	// Probe order: preferred server first if specified, otherwise enabled order.
	order := make([]int, 0, len(candidates))
	for i, c := range candidates {
		if !c.Enabled {
			continue
		}
		if preferred != "" && c.Name == preferred {
			order = append([]int{i}, order...)
		} else if preferred == "" {
			order = append(order, i)
		}
	}

	for _, idx := range order {
		srv := candidates[idx]
		pctx, cancel := context.WithTimeout(ctx, srcMCPProbeTimeout)
		cl, cerr := connectMCP(pctx, srv)
		if cerr != nil {
			cancel()
			rFalse := false
			st.Servers[idx].Reachable = &rFalse
			st.Servers[idx].Error = cerr.Error()
			st.Servers[idx].Hint = mcpDiagnosticHint(cerr)
			continue
		}
		tools, terr := cl.Tools(pctx)
		_ = cl.Close()
		cancel()
		if terr != nil {
			rFalse := false
			st.Servers[idx].Reachable = &rFalse
			st.Servers[idx].Error = terr.Error()
			st.Servers[idx].Hint = mcpDiagnosticHint(terr)
			continue
		}
		toolNames := make([]string, 0, len(tools))
		for _, t := range tools {
			toolNames = append(toolNames, t.Name())
		}
		rTrue := true
		st.Servers[idx].Reachable = &rTrue
		if len(toolNames) > 0 {
			st.Servers[idx].Tools = toolNames
		}
		if st.ActiveServer == "" {
			st.Ready = true
			st.ActiveServer = srv.Name
			st.ActiveProvider = st.Servers[idx].Provider
		}
	}

	if st.Ready {
		st.Message = fmt.Sprintf("%s MCP（%s）连接正常，可用于获取请求流量并截图。", strings.ToUpper(st.ActiveProvider), st.ActiveServer)
		return st, nil
	}

	var firstErr, firstHint string
	for _, srv := range st.Servers {
		if srv.Error != "" && firstErr == "" {
			firstErr = srv.Name + ": " + srv.Error
			firstHint = srv.Hint
		}
	}
	st.Message = "已配置的 Burp / Yakit MCP 当前不可连通，无法生成 SRC 报告：" + firstNonEmpty(firstErr, "连接失败")
	st.Hint = firstHint
	return st, nil
}

// registerSrcTaskReportRoutes wires task-scoped SRC report APIs.
func (s *Server) registerSrcTaskReportRoutes(mux routeRegistrar) {
	mux.HandleFunc("GET /api/tasks/{id}/src-reports", s.getTaskSrcReports)
	mux.HandleFunc("GET /api/tasks/{id}/src-reports/mcp-check", s.getTaskSrcReportsMCPCheck)
	mux.HandleFunc("POST /api/tasks/{id}/findings/{finding_id}/src-report/generate", s.generateTaskFindingSrcReport)
	mux.HandleFunc("GET /api/tasks/{id}/findings/{finding_id}/src-report/export", s.exportTaskFindingSrcReport)
	mux.HandleFunc("GET /api/tasks/{id}/src-report/screenshots/{name}", s.getTaskSrcReportScreenshot)
}

func parseTaskFindingPair(s *Server, w http.ResponseWriter, r *http.Request) (*Task, int64, *db.DBFinding, bool) {
	t := s.m.ResolveTask(r.PathValue("id"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return nil, 0, nil, false
	}
	tid, err := strconv.ParseInt(t.ID, 10, 64)
	if err != nil || tid <= 0 {
		writeErr(w, 400, "bad task id")
		return nil, 0, nil, false
	}
	fid, ok := pathInt(r, "finding_id")
	if !ok || fid <= 0 {
		writeErr(w, 400, "bad finding id")
		return nil, 0, nil, false
	}
	f, err := s.m.pg.GetFinding(fid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return nil, 0, nil, false
	}
	if f == nil {
		writeErr(w, 404, "finding not found")
		return nil, 0, nil, false
	}
	_, _, allowed := findingProvenanceInTask(t, f.TaskID)
	if !allowed {
		writeErr(w, 404, "finding does not belong to task")
		return nil, 0, nil, false
	}
	return t, tid, f, true
}

func (s *Server) listTaskEligibleSrcFindings(ctx context.Context, t *Task, tid int64) ([]srcEligibleFindingItem, error) {
	rows, err := s.m.pg.ListFindingsForExport(db.FindingFilter{TaskID: t.ID}, nil)
	if err != nil {
		return nil, err
	}
	verdicts, err := s.m.pg.LatestRetestVerdicts(tid)
	if err != nil {
		verdicts = map[int64]string{}
	}
	assets := s.resolveAssetIDsForFindings(rows)
	latestList, err := s.m.pg.ListTaskLatestSrcReports(ctx, tid)
	if err != nil {
		return nil, err
	}
	latestByFinding := make(map[int64]*db.FindingSrcReport, len(latestList))
	for _, rep := range latestList {
		latestByFinding[rep.FindingID] = rep
	}

	var ids []int64
	for _, f := range rows {
		ids = append(ids, f.ID)
	}
	endpoints, _ := s.m.pg.FindingEndpoints(ids)

	items := make([]srcEligibleFindingItem, 0, len(rows))
	for _, f := range rows {
		if findingClosedStatus(f.Status) {
			continue
		}
		var nodeVerdict string
		if f.NodeID != nil {
			nodeVerdict = verdicts[*f.NodeID]
		}
		if !findingConfirmed(f.Confidence, f.Status, nodeVerdict) {
			continue
		}
		eps := endpoints[f.ID]
		target := srcTargetLabel(f, assets[f.ID], eps)
		items = append(items, srcEligibleFindingItem{
			FindingID:    f.ID,
			NodeID:       f.NodeID,
			Title:        report.FindingTitle(f),
			Severity:     f.Severity,
			SeverityCN:   report.SrcSeverityLabel(f.Severity),
			VulnClass:    f.VulnClass,
			Status:       f.Status,
			Confidence:   f.Confidence,
			Target:       target,
			TrafficCount: len(eps),
			LatestReport: latestByFinding[f.ID],
		})
	}
	return items, nil
}

func (s *Server) getTaskSrcReports(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.PathValue("id"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	tid, err := strconv.ParseInt(t.ID, 10, 64)
	if err != nil || tid <= 0 {
		writeErr(w, 400, "bad task id")
		return
	}
	items, err := s.listTaskEligibleSrcFindings(r.Context(), t, tid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	mcpStatus, err := s.checkSrcTrafficMCP(r.Context(), "", false)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"task_id":    tid,
		"mcp_status": mcpStatus,
		"findings":   items,
	})
}

func (s *Server) getTaskSrcReportsMCPCheck(w http.ResponseWriter, r *http.Request) {
	if s.m.ResolveTask(r.PathValue("id")) == nil {
		writeErr(w, 404, "task not found")
		return
	}
	preferred := strings.TrimSpace(r.URL.Query().Get("mcp_server"))
	status, err := s.checkSrcTrafficMCP(r.Context(), preferred, true)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, status)
}

func (s *Server) generateTaskFindingSrcReport(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	t, tid, f, ok := parseTaskFindingPair(s, w, r)
	if !ok {
		return
	}
	var req struct {
		MCPServer string `json:"mcp_server"`
		Notes     string `json:"notes"`
	}
	if !decodeConversationRequest(w, r, &req) {
		return
	}
	req.MCPServer = strings.TrimSpace(req.MCPServer)
	req.Notes = strings.TrimSpace(req.Notes)
	if utf8.RuneCountInString(req.Notes) > 4000 {
		writeErr(w, 400, "补充说明最多 4000 个字符")
		return
	}

	rep, created, err := s.startSrcReportGeneration(r.Context(), t, tid, f, req.MCPServer, req.Notes)
	if err != nil {
		var se *srcReportStartError
		if errors.As(err, &se) {
			payload := map[string]any{"error": se.err.Error()}
			if se.errCode != "" {
				payload["code"] = se.errCode
			}
			if se.mcpStatus != nil {
				payload["mcp_status"] = se.mcpStatus
			}
			writeJSON(w, se.code, payload)
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusAccepted
	}
	writeJSON(w, code, map[string]any{"report": rep, "created": created})
}

func (s *Server) startSrcReportGeneration(ctx context.Context, t *Task, tid int64, f *db.DBFinding, preferredMCP, notes string) (*db.FindingSrcReport, bool, error) {
	pg := s.m.pg
	if f.Status == db.FindingRetracted || findingClosedStatus(f.Status) {
		return nil, false, &srcReportStartError{code: 409, err: errors.New("已关闭或已撤回的漏洞不能生成 SRC 报告")}
	}
	// Hard MCP precondition gate: never create or dispatch SRC report without an enabled,
	// reachable Burp Suite or Yakit MCP.
	mcpStatus, err := s.checkSrcTrafficMCP(ctx, preferredMCP, true)
	if err != nil {
		return nil, false, err
	}
	if !mcpStatus.Ready {
		errCode := "unreachable_src_mcp"
		if mcpStatus.MissingMCP {
			errCode = "missing_src_mcp"
		}
		return nil, false, &srcReportStartError{
			code:      http.StatusConflict,
			errCode:   errCode,
			err:       errors.New(mcpStatus.Message),
			mcpStatus: &mcpStatus,
		}
	}

	a, err := pg.GetAgentByKey(db.SrcReportAgentKey)
	if err != nil {
		return nil, false, err
	}
	if a == nil || !a.Enabled {
		return nil, false, &srcReportStartError{code: 409, err: errors.New("SRC 报告 Agent 不存在或未启用，请在 Agent 管理中启用 src_reporter")}
	}
	for _, key := range []string{"get_src_report_context", "capture_mcp_packet_screenshot", "save_finding_src_report"} {
		toolRow, err := pg.GetTool(key)
		if err != nil {
			return nil, false, err
		}
		if toolRow == nil || !toolRow.Enabled || !slices.Contains(toolRow.Agents, a.Key) {
			return nil, false, &srcReportStartError{code: 409, err: errors.New("请为 src_reporter 启用并绑定工具：" + key)}
		}
	}
	if s.resolveChatAgent(&db.Conversation{AgentKey: a.Key}) == nil {
		return nil, false, &srcReportStartError{code: 503, err: errors.New(s.chatUnavailableReason())}
	}
	if s.ctx.Err() != nil {
		return nil, false, &srcReportStartError{code: 503, err: errors.New("服务正在停止")}
	}

	rep, conv, created, err := pg.CreateFindingSrcReport(ctx, tid, f.ID, mcpStatus.ActiveServer, notes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, &srcReportStartError{code: 404, err: errors.New("finding not found")}
	}
	if err != nil {
		return nil, false, err
	}
	if created {
		busyKey := s.convBusyKey(conv.ID)
		s.chatRuns.mu.Lock()
		s.chatRuns.busy[busyKey] = true
		s.chatRuns.mu.Unlock()
		s.runConversationWithTask(ctx, conv, rep.InitialMessage(), busyKey, tid)
	}
	return rep, created, nil
}

func (s *Server) exportTaskFindingSrcReport(w http.ResponseWriter, r *http.Request) {
	_, tid, f, ok := parseTaskFindingPair(s, w, r)
	if !ok {
		return
	}
	rep, err := s.m.pg.LatestCompletedFindingSrcReport(r.Context(), tid, f.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if rep == nil || strings.TrimSpace(rep.ReportMD) == "" {
		writeErr(w, 404, "该漏洞尚未生成可用的 SRC 报告，请先在报告页点击生成")
		return
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "md"
	}
	title := report.FindingTitle(f)
	loadShot := func(name string) ([]byte, error) {
		return s.readTaskSrcScreenshot(tid, name)
	}

	switch format {
	case "md":
		name := report.SrcFilename(title, ".md")
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
		w.WriteHeader(200)
		_, _ = w.Write([]byte(rep.ReportMD))
	case "docx":
		blob, err := report.FullDOCXWithImages(rep.ReportMD, func(imgURL string) ([]byte, error) {
			shotName, ok := report.ParseSrcScreenshotFilename(tid, imgURL)
			if !ok {
				return nil, fmt.Errorf("skip unsupported image url %q", imgURL)
			}
			return loadShot(shotName)
		})
		if err != nil {
			writeErr(w, 500, "生成 DOCX 失败："+err.Error())
			return
		}
		name := report.SrcFilename(title, ".docx")
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.wordprocessingml.document")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
		w.WriteHeader(200)
		_, _ = w.Write(blob)
	case "zip":
		blob, err := report.BuildSrcTaskReportZip(title, tid, rep.ReportMD, loadShot)
		if err != nil {
			writeErr(w, 500, "打包 ZIP 失败："+err.Error())
			return
		}
		name := report.SrcFilename(title, "-SRC报告.zip")
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
		w.WriteHeader(200)
		_, _ = w.Write(blob)
	default:
		writeErr(w, 400, "bad format: "+format+"（支持 md / docx / zip）")
	}
}

func (s *Server) taskSrcShotDir(taskID int64) string {
	return filepath.Join(s.m.dir, "tasks", strconv.FormatInt(taskID, 10), "screenshots", "src")
}

func sanitizeSrcScreenshotFilename(raw string) string {
	base := strings.TrimSpace(raw)
	if base != "" {
		base = filepath.Base(base)
	}
	var b strings.Builder
	for _, r := range base {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('_')
		}
	}
	clean := strings.Trim(b.String(), "._")
	if strings.Contains(clean, "..") {
		clean = strings.ReplaceAll(clean, "..", "_")
	}
	ext := strings.ToLower(filepath.Ext(clean))
	if ext != "" {
		clean = strings.TrimSuffix(clean, filepath.Ext(clean))
	}
	clean = strings.Trim(clean, "._-")
	if clean == "" {
		clean = fmt.Sprintf("packet_%d", time.Now().UnixNano())
	}
	if runes := []rune(clean); len(runes) > 64 {
		clean = string(runes[:64])
	}
	return clean + ".png"
}

func (s *Server) readTaskSrcScreenshot(taskID int64, rawName string) ([]byte, error) {
	name := strings.TrimSpace(rawName)
	if name == "" || strings.Contains(name, "/") || strings.Contains(name, `\`) || strings.Contains(name, "..") || !strings.HasSuffix(strings.ToLower(name), ".png") {
		return nil, errors.New("非法截图文件名")
	}
	return safefs.ReadFile(filepath.Join(s.taskSrcShotDir(taskID), filepath.Base(name)))
}

func (s *Server) getTaskSrcReportScreenshot(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseTaskIDOr404(s, w, r)
	if !ok {
		return
	}
	raw, err := s.readTaskSrcScreenshot(taskID, r.PathValue("name"))
	if err != nil {
		if strings.Contains(err.Error(), "非法") {
			writeErr(w, 400, err.Error())
			return
		}
		writeErr(w, 404, "截图不存在")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	_, _ = w.Write(raw)
}

func (s *Server) finishSrcReport(id int64, status, reason string) {
	if err := s.m.pg.FinishFindingSrcReport(id, status, reason); err != nil {
		log.Printf("[src-report %d] finish: %v", id, err)
	}
}

// ---------- Dedicated tools for src_reporter ----------

func (s *Server) srcReportTools() []actool.CoreTool {
	return []actool.CoreTool{
		roTool("get_src_report_context",
			"读取当前 SRC 报告生成会话绑定的漏洞快照、任务信息、已绑定流量线索、已落盘截图列表，以及可用 Burp/Yakit MCP 服务器与可调用工具名（mcp__server__tool）。",
			objSchema(map[string]any{}),
			func(ctx context.Context, _ json.RawMessage) (actool.Result, error) {
				r, err := s.m.pg.FindingSrcReportForConversation(ctx, intercept.ConvIDFromContext(ctx))
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if r == nil {
					return actool.Errorf("当前会话未关联 SRC 报告生成任务"), nil
				}
				allMCP, _ := s.m.pg.ListMCP()
				var mcpList []map[string]any
				for _, m := range allMCP {
					if !m.Enabled {
						continue
					}
					provider := classifySrcTrafficMCP(m)
					if provider == "" {
						continue
					}
					disabled, _ := s.m.pg.MCPDisabledTools(m.ID)
					var callableTools []string
					for _, tn := range m.Tools {
						if disabled[tn] {
							continue
						}
						callableTools = append(callableTools, mcphttp.ToolName(m.Name, tn))
					}
					mcpList = append(mcpList, map[string]any{
						"server":         m.Name,
						"provider":       provider,
						"transport":      m.Transport,
						"callable_tools": callableTools,
					})
				}
				return jsonResult(map[string]any{
					"src_report":          r,
					"task_id":             r.TaskID,
					"finding_id":          r.FindingID,
					"preferred_mcp":       r.MCPServer,
					"traffic_mcp_servers": mcpList,
					"screenshot_url_fmt":  report.SrcScreenshotURL(r.TaskID, "<filename>.png"),
					"template_guide":      report.SrcReportTemplateGuide,
				})
			}),

		wrTool("capture_mcp_packet_screenshot",
			"混合模式截取 Burp/Yakit HTTP 数据包或执行结果截图并保存至任务目录。支持两种方式：1) 若 Burp/Yakit MCP 暴露原生截图工具，传 mcp_server + mcp_screenshot_tool (+ mcp_args)；2) 传从 MCP 检索到的真实 raw_request（可选 raw_response / status_code / method / url）直接渲染高仿真 Burp/Yakit 界面截图。返回可直接插入 Markdown 的图片引用。",
			objSchema(map[string]any{
				"source_mcp":          strParam("流量来源 MCP（burp 或 yakit，也可填具体服务器名）"),
				"caption":             strParam("截图说明，如 POST StartVoiceChat 触发 SSRF 请求包"),
				"filename":            strParam("可选输出文件名（自动规范化为 .png）"),
				"method":              strParam("HTTP 方法（如 POST、GET）"),
				"url":                 strParam("完整请求 URL"),
				"status_code":         strParam("响应状态（如 200 OK）"),
				"raw_request":         strParam("完整原始 HTTP 请求包（请求行 + Host + Headers + 空行 + Body）；使用流量渲染截图时必填"),
				"raw_response":        strParam("可选：对应 HTTP 响应或 OOB/DNSLog 回显内容"),
				"mcp_server":          strParam("可选（原生 MCP 截图）：Burp/Yakit MCP 服务器名"),
				"mcp_screenshot_tool": strParam("可选（原生 MCP 截图）：原生截图工具名（不含或含 mcp__server__ 前缀均可）"),
				"mcp_args":            map[string]any{"type": "object", "description": "可选（原生 MCP 截图）：传递给原生截图工具的 JSON 参数"},
			}, "caption"),
			func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
				r, err := s.m.pg.FindingSrcReportForConversation(ctx, intercept.ConvIDFromContext(ctx))
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if r == nil || (r.Status != "pending" && r.Status != "running") {
					return actool.Errorf(db.ErrSrcReportNotRunning.Error()), nil
				}
				var a struct {
					SourceMCP         string         `json:"source_mcp"`
					Caption           string         `json:"caption"`
					Filename          string         `json:"filename"`
					Method            string         `json:"method"`
					URL               string         `json:"url"`
					StatusCode        string         `json:"status_code"`
					RawRequest        string         `json:"raw_request"`
					RawResponse       string         `json:"raw_response"`
					MCPServer         string         `json:"mcp_server"`
					MCPScreenshotTool string         `json:"mcp_screenshot_tool"`
					MCPArgs           map[string]any `json:"mcp_args"`
				}
				if err := json.Unmarshal(in, &a); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				shotDir := s.taskSrcShotDir(r.TaskID)
				if err := safefs.MkdirAll(shotDir, 0o755); err != nil {
					return actool.Errorf("创建截图目录失败: " + err.Error()), nil
				}
				fileName := sanitizeSrcScreenshotFilename(firstNonEmpty(a.Filename, fmt.Sprintf("f%d_%d", r.FindingID, time.Now().UnixMilli())))

				var pngBytes []byte
				captureMode := ""

				// Branch A: try native MCP screenshot tool if requested.
				if strings.TrimSpace(a.MCPScreenshotTool) != "" {
					srvName := firstNonEmpty(a.MCPServer, a.SourceMCP, r.MCPServer)
					imgBytes, nativeErr := s.tryNativeMCPScreenshot(ctx, srvName, a.MCPScreenshotTool, a.MCPArgs)
					if nativeErr == nil && len(imgBytes) > 0 {
						pngBytes = imgBytes
						captureMode = "mcp_native"
					} else if strings.TrimSpace(a.RawRequest) == "" && strings.TrimSpace(a.RawResponse) == "" {
						return actool.Errorf(fmt.Sprintf("调用原生 MCP 截图工具失败且未提供 raw_request 回退：%v", nativeErr)), nil
					}
				}

				// Branch B: render high-fidelity Burp/Yakit HTTP packet HTML view & headless Chromium PNG.
				if len(pngBytes) == 0 {
					if strings.TrimSpace(a.RawRequest) == "" && strings.TrimSpace(a.RawResponse) == "" {
						return actool.Errorf("必须提供 raw_request/raw_response 或有效的原生 mcp_screenshot_tool"), nil
					}
					rendered, rerr := renderHTTPPacketScreenshotPNG(ctx, packetScreenshotInput{
						Provider:    normalizeShotProvider(firstNonEmpty(a.SourceMCP, r.MCPServer)),
						Method:      a.Method,
						URL:         a.URL,
						StatusCode:  a.StatusCode,
						RawRequest:  a.RawRequest,
						RawResponse: a.RawResponse,
						Caption:     a.Caption,
						CapturedAt:  time.Now().Format("2006-01-02 15:04:05"),
					})
					if rerr != nil {
						return actool.Errorf("生成数据包截图失败：" + rerr.Error()), nil
					}
					pngBytes = rendered
					captureMode = "chromium_packet_render"
				}

				dst := filepath.Join(shotDir, fileName)
				tmp := dst + ".tmp"
				if err := safefs.WriteFile(tmp, pngBytes, 0o644); err != nil {
					return actool.Errorf("保存截图文件失败: " + err.Error()), nil
				}
				if err := safefs.Rename(tmp, dst); err != nil {
					_ = safefs.Remove(tmp)
					return actool.Errorf("保存截图文件失败: " + err.Error()), nil
				}

				mdURL := report.SrcScreenshotURL(r.TaskID, fileName)
				return jsonResult(map[string]any{
					"saved":          true,
					"mode":           captureMode,
					"filename":       fileName,
					"bytes":          len(pngBytes),
					"markdown_url":   mdURL,
					"markdown_image": fmt.Sprintf("![%s](%s)", strings.TrimSpace(a.Caption), mdURL),
				})
			}),

		wrTool("save_finding_src_report",
			"校验并保存最终生成的 SRC Markdown 报告。必须符合《漏洞描述(漏洞位置/触发前提/漏洞成因/漏洞危害) -> 漏洞复现(原包+本地截图引用) -> 修复方案》结构，且引用的全部截图必须已真实落盘。",
			objSchema(map[string]any{
				"mcp_server": strParam("实际用于检索流量的 Burp 或 Yakit MCP 服务器名"),
				"report_md":  strParam("严格按规范编写的完整 Markdown SRC 报告"),
				"screenshots_meta": map[string]any{
					"type":        "array",
					"description": "可选：附加每张截图的 source_mcp / method / url 元信息",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"filename":   strParam("截图文件名"),
							"caption":    strParam("说明"),
							"source_mcp": strParam("burp / yakit"),
							"method":     strParam("HTTP 方法"),
							"url":        strParam("请求 URL"),
						},
					},
				},
			}, "report_md"),
			func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
				convID := intercept.ConvIDFromContext(ctx)
				r, err := s.m.pg.FindingSrcReportForConversation(ctx, convID)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if r == nil || r.Status != "running" {
					return actool.Errorf(db.ErrSrcReportNotRunning.Error()), nil
				}
				var a struct {
					MCPServer       string                 `json:"mcp_server"`
					ReportMD        string                 `json:"report_md"`
					ScreenshotsMeta []db.SrcScreenshotMeta `json:"screenshots_meta"`
				}
				if err := json.Unmarshal(in, &a); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				shots, errs := report.ValidateSrcTaskReportMarkdown(r.TaskID, a.ReportMD)
				if len(errs) > 0 {
					return actool.Errorf("SRC 报告格式或截图引用校验未通过：\n- " + strings.Join(errs, "\n- ")), nil
				}
				metaByFile := map[string]db.SrcScreenshotMeta{}
				for _, m := range a.ScreenshotsMeta {
					if m.Filename != "" {
						metaByFile[m.Filename] = m
					}
				}
				finalShots := make([]db.SrcScreenshotMeta, 0, len(shots))
				for _, name := range shots {
					if _, err := s.readTaskSrcScreenshot(r.TaskID, name); err != nil {
						return actool.Errorf(fmt.Sprintf("引用的截图 %q 在磁盘不存在，请先调用 capture_mcp_packet_screenshot 生成", name)), nil
					}
					meta := metaByFile[name]
					meta.Filename = name
					if meta.SourceMCP == "" {
						meta.SourceMCP = firstNonEmpty(a.MCPServer, r.MCPServer)
					}
					finalShots = append(finalShots, meta)
				}
				if err := s.m.pg.SaveFindingSrcReportResult(ctx, convID, a.MCPServer, a.ReportMD, finalShots); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return jsonResult(map[string]any{
					"saved":            true,
					"finding_id":       r.FindingID,
					"task_id":          r.TaskID,
					"screenshot_count": len(finalShots),
					"chars":            len(a.ReportMD),
				})
			}),
	}
}

func (s *Server) tryNativeMCPScreenshot(ctx context.Context, serverName, rawToolName string, args map[string]any) ([]byte, error) {
	srvName := strings.TrimSpace(serverName)
	toolName := strings.TrimSpace(rawToolName)
	if prefix := "mcp__" + srvName + "__"; srvName != "" && strings.HasPrefix(toolName, prefix) {
		toolName = strings.TrimPrefix(toolName, prefix)
	}
	if srvName == "" {
		return nil, errors.New("未指定 MCP 服务器")
	}
	srv, err := s.findMCPByName(srvName)
	if err != nil {
		return nil, err
	}
	if srv == nil || !srv.Enabled {
		return nil, fmt.Errorf("MCP 服务器 %q 不存在或未启用", srvName)
	}
	cl, err := connectMCP(ctx, srv)
	if err != nil {
		return nil, err
	}
	defer cl.Close()
	dc, ok := cl.(mcpDetailedCaller)
	if !ok {
		return nil, errors.New("当前 MCP 传输客户端不支持图像块读取")
	}
	if args == nil {
		args = map[string]any{}
	}
	_, images, err := dc.CallDetailed(ctx, toolName, args)
	if err != nil {
		return nil, err
	}
	if len(images) == 0 {
		return nil, fmt.Errorf("工具 %q 未返回 image 图像内容", toolName)
	}
	return normalizeMCPImageToPNG(images[0].Data)
}

func normalizeMCPImageToPNG(rawB64 string) ([]byte, error) {
	s := strings.TrimSpace(rawB64)
	if idx := strings.Index(s, ";base64,"); idx >= 0 {
		s = s[idx+8:]
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("MCP 返回图像 base64 解析失败: %w", err)
	}
	if len(raw) == 0 || len(raw) > srcScreenshotMaxBytes {
		return nil, fmt.Errorf("MCP 返回图像体积异常: %d bytes", len(raw))
	}
	img, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("MCP 返回数据不是有效的 PNG/JPEG 图像: %w", err)
	}
	if format == "png" {
		return raw, nil
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

type packetScreenshotInput struct {
	Provider    string
	Method      string
	URL         string
	StatusCode  string
	RawRequest  string
	RawResponse string
	Caption     string
	CapturedAt  string
}

func normalizeShotProvider(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	if strings.Contains(low, "yak") {
		return "Yakit MCP"
	}
	if strings.Contains(low, "burp") {
		return "Burp Suite MCP"
	}
	if raw == "" {
		return "Proxy MCP"
	}
	return raw
}

func buildPacketScreenshotHTML(in packetScreenshotInput) (string, int) {
	reqText := strings.ReplaceAll(strings.TrimRight(in.RawRequest, "\r\n"), "\r\n", "\n")
	respText := strings.ReplaceAll(strings.TrimRight(in.RawResponse, "\r\n"), "\r\n", "\n")
	if runes := []rune(respText); len(runes) > 9000 {
		respText = string(runes[:9000]) + "\n... [truncated]"
	}
	if in.Method == "" {
		if sp := strings.SplitN(strings.SplitN(reqText, "\n", 2)[0], " ", 3); len(sp) >= 1 && len(sp[0]) <= 12 {
			in.Method = strings.TrimSpace(sp[0])
		}
	}
	reqLines := len(strings.Split(reqText, "\n"))
	respLines := 0
	if strings.TrimSpace(respText) != "" {
		respLines = len(strings.Split(respText, "\n"))
	}
	maxLines := reqLines
	if respLines > maxLines {
		maxLines = respLines
	}
	height := 220 + maxLines*19
	if height < 520 {
		height = 520
	}
	if height > 1400 {
		height = 1400
	}

	badgeBg := "#ea580c"
	if strings.Contains(strings.ToLower(in.Provider), "yak") {
		badgeBg = "#0284c7"
	}
	hasResp := strings.TrimSpace(respText) != ""

	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8">`)
	b.WriteString(`<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline';">`)
	b.WriteString(`<style>
*{box-sizing:border-box;margin:0;padding:0}
body{background:#0b1120;color:#e2e8f0;font-family:"JetBrains Mono","Fira Code","Consolas","Noto Sans Mono CJK SC",monospace;padding:18px;}
.win{border:1px solid #1e293b;border-radius:10px;overflow:hidden;background:#0f172a;box-shadow:0 16px 40px rgba(0,0,0,.45);}
.bar{display:flex;align-items:center;gap:10px;padding:10px 14px;background:#1e293b;border-bottom:1px solid #334155;font-size:12px;}
.pill{color:#fff;font-weight:700;padding:3px 8px;border-radius:5px;letter-spacing:.3px;font-size:11px;white-space:nowrap;}
.method{background:#334155;color:#38bdf8;font-weight:700;padding:3px 8px;border-radius:4px;}
.url{flex:1;color:#f8fafc;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;}
.status{background:#14532d;color:#86efac;padding:3px 8px;border-radius:4px;font-weight:600;}
.grid{display:grid;grid-template-columns:` + func() string {
		if hasResp {
			return "1fr 1fr"
		}
		return "1fr"
	}() + `;gap:0;}
.pane{padding:12px 14px;min-width:0;}
.pane+.pane{border-left:1px solid #1e293b;}
.pane-title{font-size:11px;font-weight:700;color:#94a3b8;text-transform:uppercase;letter-spacing:.6px;margin-bottom:8px;padding-bottom:6px;border-bottom:1px solid #1e293b;}
pre{white-space:pre-wrap;word-break:break-all;font-size:12px;line-height:1.52;color:#e2e8f0;}
.hl-head{color:#7dd3fc;}
.hl-line{color:#fbbf24;font-weight:700;}
.foot{display:flex;justify-content:space-between;align-items:center;padding:8px 14px;background:#090d16;border-top:1px solid #1e293b;font-size:11px;color:#94a3b8;}
</style></head><body><div class="win"><div class="bar">`)
	fmt.Fprintf(&b, `<span class="pill" style="background:%s">%s</span>`, badgeBg, html.EscapeString(in.Provider))
	if in.Method != "" {
		fmt.Fprintf(&b, `<span class="method">%s</span>`, html.EscapeString(in.Method))
	}
	if in.URL != "" {
		fmt.Fprintf(&b, `<span class="url">%s</span>`, html.EscapeString(in.URL))
	}
	if in.StatusCode != "" {
		fmt.Fprintf(&b, `<span class="status">%s</span>`, html.EscapeString(in.StatusCode))
	}
	b.WriteString(`</div><div class="grid"><div class="pane"><div class="pane-title">Request</div><pre>`)
	b.WriteString(formatHTTPPacketHTML(reqText))
	b.WriteString(`</pre></div>`)
	if hasResp {
		b.WriteString(`<div class="pane"><div class="pane-title">Response</div><pre>`)
		b.WriteString(formatHTTPPacketHTML(respText))
		b.WriteString(`</pre></div>`)
	}
	b.WriteString(`</div><div class="foot">`)
	fmt.Fprintf(&b, `<span>%s</span><span>Captured %s</span>`, html.EscapeString(in.Caption), html.EscapeString(in.CapturedAt))
	b.WriteString(`</div></div></body></html>`)
	return b.String(), height
}

func formatHTTPPacketHTML(raw string) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var b strings.Builder
	inBody := false
	for i, ln := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		if strings.TrimSpace(ln) == "" {
			inBody = true
			continue
		}
		if i == 0 {
			fmt.Fprintf(&b, `<span class="hl-line">%s</span>`, html.EscapeString(ln))
			continue
		}
		if !inBody {
			if idx := strings.IndexByte(ln, ':'); idx > 0 {
				fmt.Fprintf(&b, `<span class="hl-head">%s</span>:%s`, html.EscapeString(ln[:idx]), html.EscapeString(ln[idx+1:]))
				continue
			}
		}
		b.WriteString(html.EscapeString(ln))
	}
	return b.String()
}

// renderHTTPPacketScreenshotPNG renders a Burp/Yakit packet view HTML document via headless Chromium/Chrome.
func renderHTTPPacketScreenshotPNG(ctx context.Context, in packetScreenshotInput) ([]byte, error) {
	browser := findHeadlessBrowserBinary()
	if browser == "" {
		return nil, errors.New("未找到无头浏览器二进制（google-chrome / chromium / chromium-browser），无法执行数据包截图")
	}
	docHTML, height := buildPacketScreenshotHTML(in)
	tmpDir, err := os.MkdirTemp("", "blade-src-shot-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	htmlPath := filepath.Join(tmpDir, "packet.html")
	pngPath := filepath.Join(tmpDir, "packet.png")
	if err := safefs.WriteFile(htmlPath, []byte(docHTML), 0o600); err != nil {
		return nil, err
	}

	profileDir := filepath.Join(tmpDir, "chrome-profile")
	rctx, cancel := context.WithTimeout(ctx, srcRenderBrowserTimeout)
	defer cancel()
	args := []string{
		"--headless=new",
		"--no-sandbox",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--disable-extensions",
		"--disable-background-networking",
		"--disable-sync",
		"--disable-default-apps",
		"--user-data-dir=" + profileDir,
		"--hide-scrollbars",
		"--mute-audio",
		"--no-first-run",
		"--virtual-time-budget=1200",
		fmt.Sprintf("--window-size=1280,%d", height),
		"--screenshot=" + pngPath,
		"file://" + htmlPath,
	}
	cmd := exec.CommandContext(rctx, browser, args...)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		return nil, fmt.Errorf("%s 截图执行失败: %v (%s)", filepath.Base(browser), runErr, clipRunes(string(out), 300))
	}
	raw, err := safefs.ReadFile(pngPath)
	if err != nil {
		return nil, fmt.Errorf("未生成截图文件: %w", err)
	}
	if _, _, err := image.DecodeConfig(bytes.NewReader(raw)); err != nil {
		return nil, fmt.Errorf("生成的截图不是有效图像: %w", err)
	}
	return raw, nil
}

func findHeadlessBrowserBinary() string {
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil && path != "" {
			return path
		}
	}
	return ""
}

// seedSrcReporter seeds the editable "SRC 报告撰写" (`src_reporter`) agent once
// WITHOUT any automatic trigger — generation only happens upon explicit user confirmation.
func (s *Server) seedSrcReporter() error {
	for _, t := range s.srcReportTools() {
		schema, _ := json.Marshal(t.InputSchema())
		bindings, _ := json.Marshal([]string{db.SrcReportAgentKey})
		if err := s.m.pg.SeedTool(t.Name(), t.Description(), schema, bindings); err != nil {
			return err
		}
	}
	const flag = "src_reporter_seed_v1"
	tx, err := s.m.pg.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`SELECT pg_advisory_xact_lock(7337742026)`); err != nil {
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
	VALUES ($1,'SRC 报告撰写','在任务-报告页点击生成后，调用 Burp/Yakit MCP 拉取流量并截图，输出标准 SRC 报告。','assistant',false,true)
	ON CONFLICT (key) DO NOTHING RETURNING id`, db.SrcReportAgentKey).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if id > 0 {
		var pid int64
		if err = tx.QueryRow(`INSERT INTO agent_prompts(agent_id,version,template_text,note,updated_by,origin)
		VALUES ($1,1,$2,'内置默认','system','system') RETURNING id`, id, agent.SrcReporterDefaultPrompt).Scan(&pid); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE agents SET current_prompt_id=$1 WHERE id=$2`, pid, id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`INSERT INTO settings(key,value) VALUES ($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, flag); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Grant read-only investigation helpers once at initial seed so custom user
	// visibility edits later survive restarts.
	if err := s.m.pg.AddAgentToToolBinding(db.SrcReportAgentKey, []string{
		"get_task_node_detail",
		"list_task_findings",
		"get_finding_traffic",
		"list_task_worker_traces",
		"get_task_worker_trace",
		"search_task_worker_traces",
	}); err != nil {
		log.Printf("[src-reporter] bind investigation tools: %v", err)
	}
	return nil
}

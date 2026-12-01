package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/llm"
	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/mcphttp"
)

type srcTestProvider struct {
	complete func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error)
}

func (p srcTestProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return p.complete(ctx, req)
}
func (p srcTestProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		yield(llm.StreamEvent{}, errors.New("test expects non-streaming"))
	}
}

func srcTestPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 320, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 320; x++ {
			img.Set(x, y, color.RGBA{R: 15, G: 23, B: 42, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newSrcTestServer(t *testing.T) (*Server, *Task, int64, func(string, string, string) *httptest.ResponseRecorder) {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })

	// Clean any stray Burp/Yakit MCP servers in test DB so preflight tests start from a clean slate.
	if all, err := m.pg.ListMCP(); err == nil {
		for _, srv := range all {
			if classifySrcTrafficMCP(srv) != "" {
				_ = m.pg.DeleteMCP(srv.ID)
				mcphttp.DeleteGuard(srv.Name)
			}
		}
	}

	task, err := m.CreateTask("火山引擎语音Demo测试", "发现匿名 SSRF 漏洞", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := strconv.ParseInt(task.ID, 10, 64)

	ctx, cancel := context.WithCancel(context.Background())
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())
	oldAugment, oldResolve, oldPrompt := agent.ToolAugment, agent.ToolResolve, agent.PromptOverride
	t.Cleanup(func() {
		cancel()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			s.chatRuns.mu.Lock()
			n := len(s.chatRuns.busy)
			s.chatRuns.mu.Unlock()
			if n == 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		agent.ToolAugment, agent.ToolResolve, agent.PromptOverride = oldAugment, oldResolve, oldPrompt
		_, _ = m.pg.Exec(`DELETE FROM conversations WHERE agent_key=$1 AND id IN (SELECT conversation_id FROM finding_src_reports WHERE task_id=$2)`, db.SrcReportAgentKey, tid)
		_, _ = m.pg.Exec(`DELETE FROM task_archives WHERE task_id=$1`, tid)
		_ = m.pg.DeleteTask(tid)
	})

	input := db.RecordFindingInput{
		TaskID:        tid,
		ExplorationID: task.ExpID,
		Worker:        "work#1",
		VulnClass:     "ssrf",
		Name:          "火山引擎语音Demo CozeBot地址SSRF",
		Severity:      db.SeverityHigh,
		Confidence:    db.ConfidenceHigh,
		Summary:       "POST /proxy/demo/aigc/proxyVoiceprint 中的 CozeBotConfig.Url 可通过 303 重定向绕过。",
		Evidence:      "POST /proxy/demo/aigc/proxyVoiceprint HTTP/1.1\nHost: demo.volcvideo.com",
	}
	rec, err := s.evidenceStore().Record(context.Background(), input, nil)
	if err != nil {
		t.Fatal(err)
	}

	token, err := signJWT(s.auth.signKey.get())
	if err != nil {
		t.Fatal(err)
	}
	reqFn := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	return s, task, rec.FindingID, reqFn
}

func startFakeTrafficMCPServer(t *testing.T, nativePNG []byte) *httptest.Server {
	t.Helper()
	b64 := base64.StdEncoding.EncodeToString(nativePNG)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		if rpc.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "fake-mcp-sess")
		var result any
		switch rpc.Method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2025-06-18",
				"serverInfo":      map[string]any{"name": "fake-yakit-mcp", "version": "1.0"},
				"capabilities":    map[string]any{"tools": map[string]any{}},
			}
		case "tools/list":
			result = map[string]any{
				"tools": []map[string]any{
					{
						"name":        "query_http_flow",
						"description": "查询 Yakit 历史 HTTP POST 请求/响应原包",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"keyword": map[string]any{"type": "string"}}},
					},
					{
						"name":        "capture_flow_screenshot",
						"description": "对指定流量包原生截图",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"flow_id": map[string]any{"type": "string"}}},
					},
				},
			}
		case "tools/call":
			switch rpc.Params.Name {
			case "query_http_flow":
				result = map[string]any{
					"content": []map[string]any{
						{"type": "text", "text": "POST /proxy/demo/aigc/proxyVoiceprint?Action=StartVoiceChat HTTP/1.1\r\nHost: demo.volcvideo.com\r\nContent-Type: application/json\r\n\r\n{\"Config\":{\"LLMConfig\":{\"CozeBotConfig\":{\"Url\":\"https://httpbin.dev/redirect-to?url=http://dnslog\"}}}}"},
					},
				}
			case "capture_flow_screenshot":
				result = map[string]any{
					"content": []map[string]any{
						{"type": "text", "text": "screenshot captured"},
						{"type": "image", "mimeType": "image/png", "data": b64},
					},
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
	}))
}

func TestClassifySrcTrafficMCP(t *testing.T) {
	if got := classifySrcTrafficMCP(&db.MCPServer{Name: "burp", Transport: "sse", URL: "http://127.0.0.1:9876/sse"}); got != "burp" {
		t.Fatalf("expected burp, got %q", got)
	}
	if got := classifySrcTrafficMCP(&db.MCPServer{Name: "yakit", Transport: "sse", URL: "http://127.0.0.1:11432/sse"}); got != "yakit" {
		t.Fatalf("expected yakit, got %q", got)
	}
	if got := classifySrcTrafficMCP(&db.MCPServer{Name: "my-proxy", Transport: "http", Tools: []string{"get_proxy_http_history"}}); got != "burp" {
		t.Fatalf("expected tool-signature match burp, got %q", got)
	}
	if got := classifySrcTrafficMCP(&db.MCPServer{Name: "sec-helper", Transport: "http", Tools: []string{"query_http_flow"}}); got != "yakit" {
		t.Fatalf("expected tool-signature match yakit, got %q", got)
	}
	if got := classifySrcTrafficMCP(&db.MCPServer{Name: "playwright", Transport: "stdio", Command: "npx"}); got != "" {
		t.Fatalf("unrelated MCP misclassified as %q", got)
	}
}

func TestSrcReportMissingMCPBlocksGenerationByDefault(t *testing.T) {
	s, task, fid, request := newSrcTestServer(t)

	// Default list must NOT generate any SRC report and should report missing MCP.
	w := request(http.MethodGet, "/api/tasks/"+task.ID+"/src-reports", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET src-reports = %d %s", w.Code, w.Body.String())
	}
	var state struct {
		MCPStatus SrcMCPStatus             `json:"mcp_status"`
		Findings  []srcEligibleFindingItem `json:"findings"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	if state.MCPStatus.Ready || !state.MCPStatus.MissingMCP {
		t.Fatalf("expected missing_mcp=true ready=false, got %+v", state.MCPStatus)
	}
	if len(state.Findings) != 1 || state.Findings[0].FindingID != fid || state.Findings[0].LatestReport != nil {
		t.Fatalf("expected 1 finding with nil LatestReport by default, got %+v", state.Findings)
	}

	// Preflight check must report missing_mcp=true.
	cw := request(http.MethodGet, "/api/tasks/"+task.ID+"/src-reports/mcp-check", "")
	if cw.Code != http.StatusOK {
		t.Fatalf("mcp-check = %d %s", cw.Code, cw.Body.String())
	}
	var chk SrcMCPStatus
	_ = json.Unmarshal(cw.Body.Bytes(), &chk)
	if chk.Ready || !chk.MissingMCP {
		t.Fatalf("expected missing_mcp=true on mcp-check, got %+v", chk)
	}

	// Attempting to generate without Burp/Yakit MCP MUST fail with 409 and create 0 rows.
	gw := request(http.MethodPost, "/api/tasks/"+task.ID+"/findings/"+strconv.FormatInt(fid, 10)+"/src-report/generate", `{}`)
	if gw.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when Burp/Yakit MCP missing, got %d %s", gw.Code, gw.Body.String())
	}
	if !strings.Contains(gw.Body.String(), "missing_src_mcp") {
		t.Fatalf("expected missing_src_mcp code in body: %s", gw.Body.String())
	}
	tid, _ := strconv.ParseInt(task.ID, 10, 64)
	rows, err := s.m.pg.ListFindingSrcReports(t.Context(), tid, fid)
	if err != nil || len(rows) != 0 {
		t.Fatalf("must not create finding_src_reports row when MCP missing: len=%d err=%v", len(rows), err)
	}
}

func TestSrcReportEndToEndHybridScreenshotAndExports(t *testing.T) {
	t.Setenv(mcphttp.AllowLocalEnv, "1")
	s, task, fid, request := newSrcTestServer(t)
	tid, _ := strconv.ParseInt(task.ID, 10, 64)

	nativePNG := srcTestPNGBytes(t)
	mcpSrv := startFakeTrafficMCPServer(t, nativePNG)
	defer mcpSrv.Close()

	// Save enabled Yakit MCP in DB (server discovers tools).
	id, toolCount, derr, code, err := s.saveMCPAndRefresh(t.Context(), &db.MCPServer{
		Name:      "yakit",
		Transport: "http",
		URL:       mcpSrv.URL,
		Enabled:   true,
	})
	if err != nil || code != 200 || toolCount < 2 || derr != "" {
		t.Fatalf("saveMCPAndRefresh id=%d tools=%d code=%d derr=%q err=%v", id, toolCount, code, derr, err)
	}
	t.Cleanup(func() {
		_ = s.m.pg.DeleteMCP(id)
		mcphttp.DeleteGuard("yakit")
	})

	// Preflight should now report yakit MCP ready.
	cw := request(http.MethodGet, "/api/tasks/"+task.ID+"/src-reports/mcp-check", "")
	if cw.Code != http.StatusOK {
		t.Fatalf("mcp-check = %d %s", cw.Code, cw.Body.String())
	}
	var chk SrcMCPStatus
	_ = json.Unmarshal(cw.Body.Bytes(), &chk)
	if !chk.Ready || chk.ActiveServer != "yakit" || chk.ActiveProvider != "yakit" {
		t.Fatalf("expected yakit ready, got %+v", chk)
	}

	// Wire src_reporter LLM turn simulation covering BOTH:
	// step 1 -> get_src_report_context
	// step 2 -> capture_mcp_packet_screenshot (native MCP image block!)
	// step 3 -> capture_mcp_packet_screenshot (raw_request + raw_response headless Chromium render if chrome present, or native reuse)
	// step 4 -> save_finding_src_report
	shotDir := s.taskSrcShotDir(tid)
	hasChrome := findHeadlessBrowserBinary() != ""
	var turn atomic.Int32
	agent.ToolAugment = func(context.Context, string) ([]actool.CoreTool, agent.DeferredInfo, func()) {
		return s.srcReportTools(), agent.DeferredInfo{}, func() {}
	}
	agent.ToolResolve = nil
	agent.PromptOverride = func(string) (string, bool) { return agent.SrcReporterDefaultPrompt, true }
	s.llm.chatAgent = agent.NewChatAgent(srcTestProvider{
		complete: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			n := turn.Add(1)
			var toolName, toolArgs string
			switch n {
			case 1:
				toolName, toolArgs = "get_src_report_context", `{}`
			case 2:
				// Native MCP screenshot branch.
				toolName = "capture_mcp_packet_screenshot"
				toolArgs = `{"source_mcp":"yakit","mcp_server":"yakit","mcp_screenshot_tool":"capture_flow_screenshot","mcp_args":{"flow_id":"1"},"caption":"Yakit 原生流量截图","filename":"native_step1.png"}`
			case 3:
				if hasChrome {
					// Headless Chromium HTML-to-PNG rendering branch.
					toolName = "capture_mcp_packet_screenshot"
					rawReq := "POST /proxy/demo/aigc/proxyVoiceprint?Action=StartVoiceChat HTTP/1.1\r\nHost: demo.volcvideo.com\r\nContent-Type: application/json\r\n\r\n{\"Config\":{\"LLMConfig\":{\"CozeBotConfig\":{\"Url\":\"https://httpbin.dev/redirect-to?url=http://dnslog\"}}}}"
					rawResp := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n{\"ResponseMetadata\":{\"Action\":\"StartVoiceChat\"}}"
					b, _ := json.Marshal(map[string]any{
						"source_mcp":   "yakit",
						"caption":      "POST StartVoiceChat 触发请求包",
						"filename":     "post_step2.png",
						"method":       "POST",
						"url":          "https://demo.volcvideo.com/proxy/demo/aigc/proxyVoiceprint?Action=StartVoiceChat",
						"status_code":  "200 OK",
						"raw_request":  rawReq,
						"raw_response": rawResp,
					})
					toolArgs = string(b)
				} else {
					toolName, toolArgs = "save_finding_src_report", buildTestSrcSaveArgs(tid, false)
				}
			case 4:
				if hasChrome {
					toolName, toolArgs = "save_finding_src_report", buildTestSrcSaveArgs(tid, true)
				} else {
					return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("已生成并保存 SRC 报告")}}, "stop", llm.Usage{}, nil
				}
			default:
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("已生成并保存 SRC 报告")}}, "end_turn", llm.Usage{}, nil
			}
			return llm.Message{
				Role:    llm.RoleAssistant,
				Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "call-" + strconv.Itoa(int(n)), Name: toolName, Input: json.RawMessage(toolArgs)}},
			}, "tool_use", llm.Usage{}, nil
		},
	}, "test", s.m.dir, nil, 10000)
	s.llm.chatAgent.SetNonStreaming(func() bool { return true })

	gw := request(http.MethodPost, "/api/tasks/"+task.ID+"/findings/"+strconv.FormatInt(fid, 10)+"/src-report/generate", `{"mcp_server":"yakit","notes":"重点附 StartVoiceChat 包"}`)
	if gw.Code != http.StatusAccepted {
		t.Fatalf("POST generate = %d %s", gw.Code, gw.Body.String())
	}

	// Poll until completed (give headless Chrome ample headroom on busy CI runners).
	deadline := time.Now().Add(50 * time.Second)
	var completed *db.FindingSrcReport
	for time.Now().Before(deadline) {
		lw := request(http.MethodGet, "/api/tasks/"+task.ID+"/src-reports", "")
		if lw.Code == http.StatusOK {
			var state struct {
				Findings []srcEligibleFindingItem `json:"findings"`
			}
			_ = json.Unmarshal(lw.Body.Bytes(), &state)
			if len(state.Findings) == 1 && state.Findings[0].LatestReport != nil {
				rep := state.Findings[0].LatestReport
				if rep.Status == "completed" {
					completed = rep
					break
				}
				if rep.Status == "failed" || rep.Status == "stopped" {
					t.Fatalf("src report job ended unexpectedly: status=%s err=%q", rep.Status, rep.Error)
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if completed == nil {
		t.Fatal("timed out waiting for SRC report completion")
	}
	if !strings.Contains(completed.ReportMD, "### 漏洞描述") || !strings.Contains(completed.ReportMD, "### 漏洞复现") || !strings.Contains(completed.ReportMD, "### 修复方案") {
		t.Fatalf("unexpected generated report markdown:\n%s", completed.ReportMD)
	}

	// Verify native screenshot PNG is readable via screenshot endpoint.
	sw := request(http.MethodGet, "/api/tasks/"+task.ID+"/src-report/screenshots/native_step1.png", "")
	if sw.Code != http.StatusOK || sw.Header().Get("Content-Type") != "image/png" || !bytes.HasPrefix(sw.Body.Bytes(), []byte("\x89PNG")) {
		t.Fatalf("screenshot GET failed: code=%d ct=%q len=%d", sw.Code, sw.Header().Get("Content-Type"), sw.Body.Len())
	}
	if hasChrome {
		if st, err := os.Stat(filepath.Join(shotDir, "post_step2.png")); err != nil || st.Size() < 1000 {
			t.Fatalf("chromium packet screenshot missing or too small: err=%v size=%v", err, st)
		}
	}

	// Verify DOCX & ZIP exports contain embedded PNGs and rewritten image paths.
	dw := request(http.MethodGet, "/api/tasks/"+task.ID+"/findings/"+strconv.FormatInt(fid, 10)+"/src-report/export?format=docx", "")
	if dw.Code != http.StatusOK || !strings.Contains(dw.Header().Get("Content-Type"), "wordprocessingml") {
		t.Fatalf("docx export failed: code=%d ct=%q body=%s", dw.Code, dw.Header().Get("Content-Type"), dw.Body.String())
	}
	dzr, err := zip.NewReader(bytes.NewReader(dw.Body.Bytes()), int64(dw.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	hasDocxImg := false
	for _, f := range dzr.File {
		if strings.HasPrefix(f.Name, "word/media/image") {
			hasDocxImg = true
			break
		}
	}
	if !hasDocxImg {
		t.Fatal("exported SRC DOCX missing embedded screenshot under word/media/")
	}

	zw := request(http.MethodGet, "/api/tasks/"+task.ID+"/findings/"+strconv.FormatInt(fid, 10)+"/src-report/export?format=zip", "")
	if zw.Code != http.StatusOK || zw.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("zip export failed: code=%d body=%s", zw.Code, zw.Body.String())
	}
	zzr, err := zip.NewReader(bytes.NewReader(zw.Body.Bytes()), int64(zw.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var mdInZip string
	hasZipShot := false
	for _, f := range zzr.File {
		if f.Name == "images/native_step1.png" {
			hasZipShot = true
		}
		if strings.HasSuffix(f.Name, ".md") {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			mdInZip = string(b)
		}
	}
	if !hasZipShot || !strings.Contains(mdInZip, "](images/native_step1.png)") {
		t.Fatalf("zip missing image file or rewritten link: hasShot=%v md=\n%s", hasZipShot, mdInZip)
	}
}

func buildTestSrcSaveArgs(tid int64, includeSecond bool) string {
	var b strings.Builder
	b.WriteString("## 火山引擎语音Demo CozeBot地址SSRF\n\n")
	b.WriteString("### 漏洞描述\n\n")
	b.WriteString("**漏洞位置**：`demo.volcvideo.com` 的 `POST /proxy/demo/aigc/proxyVoiceprint` 接口。\n\n")
	b.WriteString("**触发前提**：无需登录，匿名即可调用。\n\n")
	b.WriteString("**漏洞成因**：跟随 303 重定向时未重新校验跳转目标。\n\n")
	b.WriteString("**漏洞危害**：\n\n- 匿名驱使平台服务器向内网发起请求\n\n")
	b.WriteString("### 漏洞复现\n\n发送恶意 StartVoiceChat 请求：\n\n```http\nPOST /proxy/demo/aigc/proxyVoiceprint?Action=StartVoiceChat HTTP/1.1\nHost: demo.volcvideo.com\n\n{\"test\":1}\n```\n\n")
	b.WriteString("![Yakit原生截图](/api/tasks/" + strconv.FormatInt(tid, 10) + "/src-report/screenshots/native_step1.png)\n\n")
	if includeSecond {
		b.WriteString("![HTTP数据包截图](/api/tasks/" + strconv.FormatInt(tid, 10) + "/src-report/screenshots/post_step2.png)\n\n")
	}
	b.WriteString("### 修复方案\n\n1. 禁用跨主机重定向或对每一跳做内网 IP 校验。\n")

	raw, _ := json.Marshal(map[string]any{
		"mcp_server": "yakit",
		"report_md":  b.String(),
	})
	return string(raw)
}

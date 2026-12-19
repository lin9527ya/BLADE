package agent

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/agentcore"
	"github.com/lin9527ya/Norma/compaction"
	"github.com/lin9527ya/Norma/harness"
	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/llmpool"
)

// dumpPathRe finds the absolute dump path inside the summary-request prompt.
var dumpPathRe = regexp.MustCompile(`/[^\s。，、）()]+?\.txt`)

// recordingProvider captures the summarizer's request and replays canned text.
type recordingProvider struct {
	mu   sync.Mutex
	reqs []llm.CompletionRequest
	text string
	err  error
}

func (p *recordingProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	if p.err != nil {
		return llm.Message{}, "", llm.Usage{}, p.err
	}
	return assistantMsg(p.text), "end_turn", llm.Usage{}, nil
}

// assistantMsg builds a minimal assistant text message (there is no SDK constructor).
func assistantMsg(s string) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(s)}}
}

// toolUseMsg builds an assistant message carrying one tool_use block.
func toolUseMsg(id, name, input string) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{
		Type: llm.BlockToolUse, ID: id, Name: name, Input: []byte(input),
	}}}
}

func (p *recordingProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		yield(llm.StreamEvent{}, errors.New("test provider is non-streaming only"))
	}
}

func (p *recordingProvider) last() llm.CompletionRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.reqs) == 0 {
		return llm.CompletionRequest{}
	}
	return p.reqs[len(p.reqs)-1]
}

// TestDomainCompactorDelegatesThresholds pins the delegation contract: threshold
// behavior (micro/auto compaction) stays the SDK's, and IsOverflow keeps the SDK's
// classification — this type only changes WHAT a summary says and how a request is
// projected.
func TestDomainCompactorDelegatesThresholds(t *testing.T) {
	prov := &recordingProvider{text: "## 1. 授权范围与约束\n（无）"}
	d := NewDomainCompactor(compaction.Config{ContextWindow: 200000}, prov, 0, true, t.TempDir(), nil)

	small := []llm.Message{llm.UserText("hi"), assistantMsg("hello")}
	if out := d.Pre(context.Background(), small, 0); len(out) != len(small) {
		t.Fatalf("under threshold: Pre must not rewrite history (%d → %d)", len(small), len(out))
	}
	if len(prov.reqs) != 0 {
		t.Fatalf("under threshold: no summary request expected, got %d", len(prov.reqs))
	}
	// 明显超过阈值 → 触发一次摘要（委托给 SDK 的引擎，用我们注入的摘要器）。
	// 历史必须长到 SDK 能保留"最近 N 条尾巴"（KeepRecent），否则无可摘要段。
	big := make([]llm.Message, 0, 12)
	for i := 0; i < 6; i++ {
		big = append(big, llm.UserText(strings.Repeat("A", 30000)), assistantMsg(strings.Repeat("B", 30000)))
	}
	out := d.Pre(context.Background(), big, 900000)
	if len(out) <= len(big) {
		t.Fatalf("over threshold: a boundary + summary must be inserted (%d → %d)", len(big), len(out))
	}
	if len(prov.reqs) != 1 {
		t.Fatalf("over threshold: exactly one summary request expected, got %d", len(prov.reqs))
	}
	if !d.IsOverflow(errors.New("prompt is too long: 300000 tokens > 200000 maximum context")) {
		t.Fatal("IsOverflow must delegate to the SDK classifier")
	}
	if d.IsOverflow(errors.New("boom")) {
		t.Fatal("IsOverflow must not classify an ordinary error as overflow")
	}
}

// TestDomainCompactorViewAppendsIndexAndIsPure pins the ContextView contract: the
// projection is base + one injected platform block, and the INPUT history is never
// mutated (View must be pure — the host keeps l.messages untouched).
func TestDomainCompactorViewAppendsIndexAndIsPure(t *testing.T) {
	d := NewDomainCompactor(compaction.Config{}, nil, 0, true, t.TempDir(), func() string { return "【常驻上下文】index-body" })
	d.index.ttl = 0 // 测试里不节流
	msgs := []llm.Message{llm.UserText("human turn"), assistantMsg("assistant answer")}
	before := len(msgs)

	out := d.View(context.Background(), msgs)
	if len(out) != before+1 {
		t.Fatalf("index must be appended once: %d → %d", before, len(out))
	}
	last := out[len(out)-1]
	if last.Role != llm.RoleUser || !strings.Contains(last.Text(), "index-body") {
		t.Fatalf("injected block wrong: %+v", last)
	}
	if len(msgs) != before {
		t.Fatalf("View mutated the input history: %d → %d", before, len(msgs))
	}
	// 空索引 → 投影与默认完全一致（不加噪声）。
	d2 := NewDomainCompactor(compaction.Config{}, nil, 0, true, t.TempDir(), func() string { return "  " })
	plain := d2.View(context.Background(), msgs)
	if len(plain) != before {
		t.Fatalf("empty index must not inject anything: %d", len(plain))
	}
	// 投影沿用 SDK 的默认规则：边界标记被剔除。
	withBoundary := append([]llm.Message{llm.BoundaryMessage(llm.BoundaryMeta{Trigger: "auto"})}, msgs...)
	got := d.View(context.Background(), withBoundary)
	for _, m := range got {
		if llm.IsBoundaryMarker(m) {
			t.Fatal("boundary markers must be dropped by the projection")
		}
	}
}

// TestBladeSummarizerDumpsOriginalAndHintsPath pins the "原文可回读" half: the
// summary request carries the 7 domain sections AND the ABSOLUTE path of a file
// holding the very messages being summarized (tool output included verbatim).
func TestBladeSummarizerDumpsOriginalAndHintsPath(t *testing.T) {
	prov := &recordingProvider{text: "ok"}
	dumpDir := t.TempDir()
	sum := bladeSummarizer(prov, 0, true, dumpDir)

	msgs := []llm.Message{
		llm.UserText("扫一下 example.com"),
		toolUseMsg("t1", "Bash", `{"command":"nmap -sV example.com"}`),
		{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText("t1", "PORT   STATE SERVICE\n80/tcp open  http", false)}},
	}
	got, err := sum(context.Background(), msgs)
	if err != nil || got != "ok" {
		t.Fatalf("summary: %q err=%v", got, err)
	}
	req := prov.last()
	if len(req.System) != 1 || !strings.Contains(req.System[0], "summariz") {
		t.Fatalf("summary request must carry the summarizer system prompt: %+v", req.System)
	}
	prompt := req.Messages[len(req.Messages)-1].Text()
	for _, section := range []string{
		"## 1. 授权范围与约束", "## 2. 资产与服务枚举", "## 3. 架构与薄弱点",
		"## 4. 已确认漏洞与攻击路径", "## 5. 工具核心发现", "## 6. 所有用户消息", "## 7. 进度·死路·下一步",
	} {
		if !strings.Contains(prompt, section) {
			t.Fatalf("领域模板缺少小节 %q", section)
		}
	}
	// 提示词里的路径必须是绝对路径，且文件真实存在、含被压掉的原文。
	m := dumpPathRe.FindString(prompt)
	if m == "" {
		t.Fatalf("摘要提示词里没有给出原文绝对路径:\n%s", prompt)
	}
	path := m
	if !filepath.IsAbs(path) {
		t.Fatalf("原文路径必须是绝对路径: %q", path)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("原文落盘文件不可读: %v", err)
	}
	if !strings.Contains(string(body), "80/tcp open  http") || !strings.Contains(string(body), "nmap -sV example.com") {
		t.Fatalf("落盘文件必须含原始工具输出:\n%s", body)
	}
	if !strings.Contains(string(body), "扫一下 example.com") {
		t.Fatal("落盘文件必须含用户原话")
	}
}

// TestBladeSummarizerStripsAnalysis pins output hygiene: a model that still emits an
// <analysis> block (or wraps the digest in <summary>) yields clean section text.
func TestBladeSummarizerStripsAnalysis(t *testing.T) {
	prov := &recordingProvider{text: "<analysis>let me think</analysis>\n<summary>## 1. 授权范围与约束\n仅 example.com</summary>"}
	sum := bladeSummarizer(prov, 0, true, t.TempDir())
	got, err := sum(context.Background(), []llm.Message{llm.UserText("x")})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "let me think") || strings.Contains(got, "<summary>") {
		t.Fatalf("analysis/summary 包裹必须被剥掉: %q", got)
	}
	if !strings.Contains(got, "仅 example.com") {
		t.Fatalf("正文必须保留: %q", got)
	}
	// 落盘失败也不阻断压缩：dumpDir 为空 → 提示词里是"(未落盘)"。
	sum2 := bladeSummarizer(prov, 0, true, "")
	if _, err := sum2(context.Background(), []llm.Message{llm.UserText("x")}); err != nil {
		t.Fatalf("落盘不可用时压缩仍须继续: %v", err)
	}
	if p := prov.last().Messages[len(prov.last().Messages)-1].Text(); !strings.Contains(p, "(未落盘)") {
		t.Fatalf("未落盘时提示词须如实说明: %s", p)
	}
}

// TestInstallContextManagerWrapsNoa pins the split introduced for G: noa owns
// compaction (the inner compactor is never replaced), while the request projection
// is wrapped around it so the current-intent index still goes out after compaction.
func TestInstallContextManagerWrapsNoa(t *testing.T) {
	noa := &DomainCompactor{}
	opts := &agentcore.Options{Compactor: noa}
	InstallContextManager(opts, 200000, 0, t.TempDir(), nil)
	iv, ok := opts.Compactor.(*indexView)
	if !ok || iv.inner != harness.Compactor(noa) {
		t.Fatalf("noa 必须作为 inner 保留，只在其外包装投影（got %T）", opts.Compactor)
	}
	opts2 := &agentcore.Options{}
	InstallContextManager(opts2, 200000, 0, t.TempDir(), func() string { return "x" })
	if opts2.Compactor == nil || opts2.Compaction != nil {
		t.Fatalf("未装 noa 时应装上 DomainCompactor 且清空 Compaction: %+v", opts2)
	}
}

// profile 的输出上限要进压缩配置：SDK 用它算摘要预留，0 会按 20K 预留，
// 对 64K 窗口意味着提前压缩。
func TestCompactionConfigCarriesOutputReserve(t *testing.T) {
	cfg := compactionConfig(64000, 8000)
	if cfg.ContextWindow != 64000 || cfg.MaxOutputTokens != 8000 {
		t.Fatalf("compaction config = %+v，want window=64000 max_out=8000", cfg)
	}
	if cfg := compactionConfig(0, 0); cfg.ContextWindow != defaultWindowK*1000 || cfg.MaxOutputTokens != 0 {
		t.Fatalf("empty config should keep defaults: %+v", cfg)
	}
}

// TestBuildContextIndexCarriesGoalScopeAndGraph pins the index contents against a
// real graph: goal text, constraint text, live directions, findings and counts.
func TestBuildContextIndexCarriesGoalScopeAndGraph(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTask("p14 index", "常驻索引", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	st := d.Exploration(task.ExplorationID)
	if _, err := st.AddGoal(map[string]any{"text": "打穿 example.com 的登录口"}, "planner"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddConstraint("deny", "禁止对生产库做写操作", "user"); err != nil {
		t.Fatal(err)
	}
	it, err := st.AddIntent(map[string]any{"summary": "枚举登录口端点"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.ClaimIntent(it, "work#1", db.IntentLeaseTTL); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	idx := BuildContextIndex(ContextIndexVars{Store: st, Intent: &db.Node{ID: it, Payload: []byte(`{"summary":"枚举登录口端点"}`)}})
	for _, want := range []string{
		"打穿 example.com 的登录口", "禁止对生产库做写操作", fmt.Sprintf("intent-%d", it), "在跑方向", "计数：意图",
		"平台锚点备忘", "不是新的唤醒事件",
	} {
		if !strings.Contains(idx, want) {
			t.Fatalf("常驻索引缺少 %q:\n%s", want, idx)
		}
	}
	if strings.Contains(idx, "非用户发言（每次请求附带") {
		t.Fatalf("index still carries confusing no-event wording:\n%s", idx)
	}
	if got := BuildContextIndex(ContextIndexVars{}); got != "" {
		t.Fatalf("没有探索图时应返回空索引: %q", got)
	}
	// 索引有 TTL 节流：短时间内重复请求复用同一份，避免密集工具循环反复查库。
	idxCalls := 0
	dc := NewDomainCompactor(compaction.Config{}, nil, 0, true, t.TempDir(), func() string { idxCalls++; return "x" })
	dc.View(context.Background(), nil)
	dc.View(context.Background(), nil)
	if idxCalls != 1 {
		t.Fatalf("TTL 内应复用索引（查库次数=%d）", idxCalls)
	}
	dc.index.ttl = 0
	dc.index.at = time.Now()
	dc.View(context.Background(), nil)
	if idxCalls != 2 {
		t.Fatalf("TTL=0 时应每次重算（查库次数=%d）", idxCalls)
	}
}

// TestSessionIDRulesAreSharedBetweenStores pins the invariant behind "两套状态不许漂移":
// the transcript (history) and the noa archive (compaction state) are keyed by the
// SAME session id — one rule per agent role, so a resumed conversation and its
// archive can never describe different conversations. Segment 0 keeps the legacy
// name so pre-existing transcripts still resume.
func TestSessionIDRulesAreSharedBetweenStores(t *testing.T) {
	if got := MainSessionID(7, 0); got != "exp7-main" {
		t.Fatalf("seg 0 必须沿用旧名（老 transcript 才能恢复）: %q", got)
	}
	if got := MainSessionID(7, 2); got != "exp7-main-s2" {
		t.Fatalf("分段会话 id 不对: %q", got)
	}
	if got := PlannerSessionID(7); got != "exp7-planner" {
		t.Fatalf("planner 会话 id 不对: %q", got)
	}
	if got := WorkerSessionID(7, 9); got != "exp7-worker-i9" {
		t.Fatalf("worker 会话 id 不对: %q", got)
	}
}

// plainCompactor is a host Compactor without ContextView (noa's shape).
type plainCompactor struct{}

func (plainCompactor) Pre(_ context.Context, msgs []llm.Message, _ int) []llm.Message {
	return msgs
}
func (plainCompactor) Reactive(_ context.Context, msgs []llm.Message) ([]llm.Message, bool) {
	return msgs, false
}
func (plainCompactor) IsOverflow(error) bool { return false }

// noa 接管压缩时，当前意图/目标/约束的请求投影不能跟着一起消失：压缩策略与
// 投影是两件事，否则压缩吃掉启动轮后槽位会话就失去职责锚点。
func TestInstallContextManagerKeepsIndexOverExistingCompactor(t *testing.T) {
	inner := plainCompactor{}
	opts := &agentcore.Options{Compactor: inner}
	InstallContextManager(opts, 200000, 0, t.TempDir(), func() string { return "【常驻索引】当前意图 #7" })

	iv, ok := opts.Compactor.(*indexView)
	if !ok {
		t.Fatalf("compactor = %T, want wrapped indexView", opts.Compactor)
	}
	if iv.inner != inner {
		t.Fatal("host compactor must be delegated to, not replaced")
	}
	msgs := []llm.Message{llm.UserText("hi")}
	out := iv.View(context.Background(), msgs)
	if len(out) != len(msgs)+1 || !strings.Contains(out[len(out)-1].Text(), "当前意图 #7") {
		t.Fatalf("index not appended over host compactor: %+v", out)
	}
	if len(msgs) != 1 {
		t.Fatal("View must not mutate the real history")
	}
	if got := iv.Pre(context.Background(), msgs, 0); len(got) != len(msgs) {
		t.Fatalf("Pre must delegate to the host compactor: %+v", got)
	}
}

func TestDomainCompactorCalibratedTokensPreventPrematureAutoCompact(t *testing.T) {
	prov := &recordingProvider{text: "## 1. 授权范围与约束\n（无）"}
	// 800K 窗口、MaxOutputTokens=120K: reserved=20K, eff=780K, micro(75%)=585K, predictive=745K, auto=750K.
	d := NewDomainCompactor(compaction.Config{
		ContextWindow:        800000,
		MaxOutputTokens:      120000,
		MicroCompactMinClear: 8,
	}, prov, 0, true, t.TempDir(), nil)

	// 构造 ~2.2MB CJK+JSON 历史（Norma 原生 bytes/3 ≈ 733K+，但校准后约 ~550K）并带 10 个可清工具输出。
	var msgs []llm.Message
	cjk := strings.Repeat("这是真实测试上下文与响应摘要记录", 3200) // 16*3200 = 51,200 CJK chars (153.6KB UTF-8)
	for i := 0; i < 14; i++ {
		id := fmt.Sprintf("call_%d", i)
		msgs = append(msgs, toolUseMsg(id, "Bash", `{"command":"curl -s https://example.com"}`))
		msgs = append(msgs, llm.Message{
			Role: llm.RoleUser,
			Content: []llm.ContentBlock{
				llm.ToolResultText(id, cjk, false),
			},
		})
	}
	// 场景 1: lastInputTokens=560K（低于 75% microThreshold=585K）时不得提前微压缩或 AutoCompact。
	out1 := d.Pre(context.Background(), msgs, 560000)
	if len(prov.reqs) != 0 {
		t.Fatalf("expected 0 auto-compaction calls at 560K/800K, got %d", len(prov.reqs))
	}
	if len(out1) != len(msgs) || strings.Contains(out1[1].Text(), domainMicroClearedText) {
		t.Fatal("below 75% microThreshold must not clear tool results prematurely")
	}

	// 场景 2: 620K 仍低于 autoThreshold(750K) 且不会预测溢出：不得清理旧工具结果，
	// 以免在窗口中段每批改写历史前缀、整段打掉 provider prompt cache。
	out2 := d.Pre(context.Background(), msgs, 620000)
	if len(prov.reqs) != 0 {
		t.Fatalf("mid-window 620K/800K must not AutoCompact, got %d summary calls", len(prov.reqs))
	}
	if len(out2) != len(msgs) || strings.Contains(out2[1].Text(), domainMicroClearedText) {
		t.Fatal("mid-window 620K/800K must keep history byte-stable for prefix cache")
	}

	// 场景 3: 达到 autoThreshold(750K) 后才做一次批量 MicroCompact，且清理省够空间时不触发摘要。
	out3 := d.Pre(context.Background(), msgs, 760000)
	if len(prov.reqs) != 0 {
		t.Fatalf("batch MicroCompact should avoid unnecessary summary at 760K/800K, got %d calls", len(prov.reqs))
	}
	clearedCount := 0
	for _, m := range out3 {
		for _, b := range m.Content {
			if b.Type == llm.BlockToolResult && isMicroCleared(b.Content) {
				clearedCount++
			}
		}
	}
	if clearedCount != 14-domainMicroKeepRecent {
		t.Fatalf("expected %d old compactable results cleared, got %d", 14-domainMicroKeepRecent, clearedCount)
	}

	// 场景 4: 清理后仍接近上限（下一次请求 lastInput 仍为 760K）时正常触发一次 AutoCompact。
	out4 := d.Pre(context.Background(), out3, 760000)
	if len(prov.reqs) != 1 {
		t.Fatalf("expected 1 auto-compaction call when still over threshold, got %d", len(prov.reqs))
	}
	if llm.LastBoundaryIndex(out4) < 0 {
		t.Fatal("expected compact boundary after AutoCompact")
	}
}

func TestChatAgentDynamicCompactionWindow(t *testing.T) {
	ca := NewChatAgent(nil, "m", t.TempDir(), nil, 200_000)
	if got := ca.compactionWindow(); got != 200_000 {
		t.Fatalf("static window=%d, want 200000", got)
	}
	win := 800_000
	ca.SetCompactionWindowResolver(func() int { return win })
	if got := ca.compactionWindow(); got != 800_000 {
		t.Fatalf("resolved window=%d, want 800000", got)
	}
	win = 0
	if got := ca.compactionWindow(); got != 200_000 {
		t.Fatalf("zero resolver should fall back to static window 200000, got %d", got)
	}
}

func TestDomainCompactorClearsWebSearchToolResults(t *testing.T) {
	if !domainCompactableTools["web_search"] {
		t.Fatal("domainCompactableTools must include lowercase web_search")
	}
	msgs := make([]llm.Message, 0, 16)
	big := strings.Repeat("search result snippet\n", 120)
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("ws_%d", i)
		msgs = append(msgs, toolUseMsg(id, "web_search", `{"query":"nginx cve"}`))
		msgs = append(msgs, llm.Message{
			Role:    llm.RoleUser,
			Content: []llm.ContentBlock{llm.ToolResultText(id, big, false)},
		})
	}
	out, changed, saved := microCompactMessages(msgs, 1)
	if !changed || saved <= 0 {
		t.Fatalf("expected web_search tool results to be micro-compacted, changed=%v saved=%d", changed, saved)
	}
	cleared := 0
	for _, m := range out {
		for _, b := range m.Content {
			if b.Type == llm.BlockToolResult && isMicroCleared(b.Content) {
				cleared++
			}
		}
	}
	if cleared != 8-5 {
		t.Fatalf("expected %d cleared web_search results, got %d", 8-5, cleared)
	}
}

func TestDomainCompactorClearsOldLargeMCPResults(t *testing.T) {
	msgs := make([]llm.Message, 0, 18)
	bigSnapshot := strings.Repeat("<div>DOM snapshot line</div>\n", 80)
	// First 2 large MCP snapshots + 1 small MCP confirmation, followed by 5 recent Bash calls.
	for i := 0; i < 2; i++ {
		id := fmt.Sprintf("mcp_big_%d", i)
		msgs = append(msgs, toolUseMsg(id, "ExecuteExtraTool", `{"tool_name":"mcp__browser__snapshot","params":{}}`))
		msgs = append(msgs, llm.Message{
			Role:    llm.RoleUser,
			Content: []llm.ContentBlock{llm.ToolResultText(id, bigSnapshot, false)},
		})
	}
	msgs = append(msgs, toolUseMsg("mcp_small", "ExecuteExtraTool", `{"tool_name":"mcp__browser__click","params":{"ref":"btn"}}`))
	msgs = append(msgs, llm.Message{
		Role:    llm.RoleUser,
		Content: []llm.ContentBlock{llm.ToolResultText("mcp_small", "ok", false)},
	})
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("bash_%d", i)
		msgs = append(msgs, toolUseMsg(id, "Bash", `{"command":"echo ok"}`))
		msgs = append(msgs, llm.Message{
			Role:    llm.RoleUser,
			Content: []llm.ContentBlock{llm.ToolResultText(id, "ok\n", false)},
		})
	}
	out, changed, saved := microCompactMessages(msgs, 1)
	if !changed || saved <= 0 {
		t.Fatalf("expected old large MCP results to be micro-compacted, changed=%v saved=%d", changed, saved)
	}
	clearedByID := map[string]bool{}
	for _, m := range out {
		for _, b := range m.Content {
			if b.Type == llm.BlockToolResult {
				clearedByID[b.ToolUseID] = isMicroCleared(b.Content)
			}
		}
	}
	if !clearedByID["mcp_big_0"] || !clearedByID["mcp_big_1"] {
		t.Fatalf("expected old large MCP results cleared, got %+v", clearedByID)
	}
	if clearedByID["mcp_small"] {
		t.Fatalf("small MCP confirmation must stay intact, got %+v", clearedByID)
	}
}

func TestDomainCompactorIsOverflowAndSmallTailReactiveRecovery(t *testing.T) {
	prov := &recordingProvider{text: "## 1. 授权范围与约束\n（无）\n## 7. 进度·死路·下一步\n已摘要"}
	d := NewDomainCompactor(compaction.Config{ContextWindow: 200_000}, prov, 0, true, t.TempDir(), nil)

	poolErr := &llmpool.ContextOverflowError{Estimated: 902_195, MaxWindow: 900_000}
	if !d.IsOverflow(poolErr) {
		t.Fatal("DomainCompactor.IsOverflow must recognize llmpool.ContextOverflowError")
	}

	// Fewer than KeepRecent=8 messages (6 total) with bulky planner snapshots would
	// previously stall Reactive(); emergency keep=1 micro + KeepRecent=2 must shrink it.
	var msgs []llm.Message
	big := strings.Repeat("blackboard snapshot data ", 200)
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("ov_%d", i)
		msgs = append(msgs, toolUseMsg(id, "graph_overview", `{}`))
		msgs = append(msgs, llm.Message{
			Role:    llm.RoleUser,
			Content: []llm.ContentBlock{llm.ToolResultText(id, big, false)},
		})
	}
	out, ok := d.Reactive(context.Background(), msgs)
	if !ok {
		t.Fatal("expected Reactive to recover on <=8 bulky messages")
	}
	if llm.LastBoundaryIndex(out) < 0 {
		t.Fatalf("expected compaction boundary on fallback Reactive, len=%d", len(out))
	}
}

type overflowOnceSummarizerProv struct {
	reqs []llm.CompletionRequest
}

func (p *overflowOnceSummarizerProv) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.reqs = append(p.reqs, req)
	if len(p.reqs) == 1 {
		return llm.Message{}, "", llm.Usage{}, &llmpool.ContextOverflowError{Estimated: 910_000, MaxWindow: 900_000}
	}
	return assistantMsg("## 1. 授权范围与约束\nok"), "end_turn", llm.Usage{}, nil
}

func (p *overflowOnceSummarizerProv) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {}
}

func TestBladeSummarizerRetriesOnPoolContextOverflow(t *testing.T) {
	prov := &overflowOnceSummarizerProv{}
	sum := bladeSummarizer(prov, 0, true, t.TempDir())
	msgs := []llm.Message{
		llm.UserText("m1"), assistantMsg("a1"),
		llm.UserText("m2"), assistantMsg("a2"),
		llm.UserText("m3"), assistantMsg("a3"),
		llm.UserText("m4"), assistantMsg("a4"),
	}
	got, err := sum(context.Background(), msgs)
	if err != nil {
		t.Fatalf("summarizer should drop oldest 1/4 and recover from pool overflow: %v", err)
	}
	if !strings.Contains(got, "授权范围与约束") || len(prov.reqs) != 2 {
		t.Fatalf("unexpected summarizer recovery: reqs=%d got=%q", len(prov.reqs), got)
	}
	if len(prov.reqs[1].Messages) >= len(prov.reqs[0].Messages) {
		t.Fatalf("retry summarizer did not shrink messages: %d -> %d", len(prov.reqs[0].Messages), len(prov.reqs[1].Messages))
	}
}

func TestDomainCompactorAccountsStaticOverheadAndPlannerReadTools(t *testing.T) {
	prov := &recordingProvider{text: "## 1. 授权范围与约束\n（无）"}
	opts := &agentcore.Options{
		Provider:     prov,
		NonStreaming: true,
		SystemPrompt: []string{strings.Repeat("静态系统约束", 3_500)}, // 21,000 CJK runes -> ~22K calibrated overhead
	}
	InstallContextManagerDynamic(opts, 120_000, 8000, t.TempDir(), func(bool) string {
		return strings.Repeat("索引", 1_000)
	})
	dc, ok := opts.Compactor.(*DomainCompactor)
	if !ok || dc.staticOverhead < 20_000 {
		t.Fatalf("expected DomainCompactor staticOverhead >= 20000, got %+v", opts.Compactor)
	}

	// 6 graph_overview calls * 11K tokens = 66K messages. With ~22K staticOverhead
	// + ~2K index = ~90K; once the request crosses autoThreshold (~99K) Pre clears
	// old tool results in one batch, reclaims enough to stay below auto, and must
	// not call the summarizer.
	var msgs []llm.Message
	body := strings.Repeat("node ", 9_000) // 45,000 ASCII bytes
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("go_%d", i)
		msgs = append(msgs, toolUseMsg(id, "graph_overview", `{}`))
		msgs = append(msgs, llm.Message{
			Role:    llm.RoleUser,
			Content: []llm.ContentBlock{llm.ToolResultText(id, body[:44000], false)}, // 11K tokens each
		})
	}
	out := dc.Pre(context.Background(), msgs, 99500)
	if len(prov.reqs) != 0 {
		t.Fatalf("expected MicroCompact only without AutoCompact, got %d summary calls", len(prov.reqs))
	}
	if !isMicroCleared(out[1].Content[0].Content) {
		t.Fatalf("expected oldest graph_overview tool result cleared via staticOverhead alignment")
	}
	if isMicroCleared(out[3].Content[0].Content) {
		t.Fatalf("expected newest 5 graph_overview results to remain intact")
	}
}

func TestHarnessRecoversFromLLMPoolContextOverflowViaReactive(t *testing.T) {
	// End-to-end: llmpool rejects oversized uncompacted messages with ContextOverflowError;
	// DomainCompactor.IsOverflow triggers Reactive compaction and harness retries cleanly
	// to ReasonCompleted instead of dying as ReasonModelError.
	var modelCalls int
	backing := &harnessReplayProv{
		onComplete: func(req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			modelCalls++
			last := req.Messages[len(req.Messages)-1].Text()
			if strings.Contains(last, "渗透测试会话压缩成一份") {
				return assistantMsg("## 1. 授权范围与约束\n已总结历史"), "end_turn", llm.Usage{InputTokens: 800, OutputTokens: 30}, nil
			}
			return assistantMsg("recovered after compact"), "end_turn", llm.Usage{InputTokens: 2000, OutputTokens: 20}, nil
		},
	}
	pool := llmpool.New([]*llmpool.Member{{
		ID: 1, Name: "p900k", Model: "m", Rank: llmpool.RankActive, WindowTokens: 900_000,
		ProfileConfigured: true, NonStreaming: true, Prov: backing,
	}}, llmpool.NewRegistry(nil, nil))

	opts := &agentcore.Options{
		Provider:     pool,
		NonStreaming: true,
	}
	InstallContextManager(opts, 900_000, 8000, t.TempDir(), nil)

	// 14 user turns * 50K CJK runes = 700K calibrated (< 842K autoThreshold so Pre skips),
	// yet cold llmpool estimates ~910K (> 900K WindowTokens). IsOverflow + Reactive must
	// summarize the older head, shrink below 900K, and recover to ReasonCompleted.
	var history []llm.Message
	chunk := strings.Repeat("中", 50_000)
	for i := 0; i < 14; i++ {
		history = append(history, llm.UserText(fmt.Sprintf("u%d %s", i, chunk)))
		history = append(history, assistantMsg(fmt.Sprintf("a%d", i)))
	}

	var terminal *harness.Terminal
	for ev, err := range harness.Query(context.Background(), harness.QueryInput{
		Provider:     pool,
		NonStreaming: true,
		Messages:     append(history, llm.UserText("final question")),
		Compactor:    opts.Compactor,
	}, harness.QueryDeps{}) {
		if err != nil {
			t.Fatalf("unexpected stream error: %v", err)
		}
		if ev.Kind == harness.KindResult {
			terminal = ev.Terminal
		}
	}
	if terminal == nil || terminal.Reason != harness.ReasonCompleted || terminal.Text != "recovered after compact" {
		t.Fatalf("expected Reactive recovery to ReasonCompleted, got terminal=%+v", terminal)
	}
	if modelCalls < 2 {
		t.Fatalf("expected summarizer + retried model call (>=2), got %d", modelCalls)
	}
}

type harnessReplayProv struct {
	onComplete func(llm.CompletionRequest) (llm.Message, string, llm.Usage, error)
}

func (p *harnessReplayProv) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return p.onComplete(req)
}

func (p *harnessReplayProv) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {}
}

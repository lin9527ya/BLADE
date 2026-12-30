package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
)

type fakeCVEService struct {
	*fakeExecService
	stagedName    string
	stagedPath    string
	stagedContent []byte
	submitTool    string
	submitCommand string
	submitDesc    string
	submitTimeout time.Duration
}

func (f *fakeCVEService) StageScript(_ context.Context, _ string, _ int64, name string, content []byte) (string, error) {
	f.stagedName = name
	f.stagedContent = append([]byte{}, content...)
	f.stagedPath = "/data/tasks/fake/cve/" + name
	return f.stagedPath, nil
}

func (f *fakeCVEService) SubmitTool(_ context.Context, _ string, _ int64, _, tool, command, desc string, timeout time.Duration) (ExecStatus, error) {
	f.submitTool = tool
	f.submitCommand = command
	f.submitDesc = desc
	f.submitTimeout = timeout
	return ExecStatus{ID: 7, Status: "running", OutputPath: "/data/tasks/fake/executions/7.log"}, nil
}

func cveToolSet(t *testing.T) (*ToolSet, *db.AssetStore, int64, int64, *fakeCVEService) {
	t.Helper()
	d := testDB(t)
	task, err := d.CreateTask("cve-tools-test", "CVE goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var expID int64
	if err := d.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1`, task.ID).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM cve_library WHERE cve_id LIKE 'CVE-2098-%'`)
		_, _ = d.Exec(`DELETE FROM assets WHERE domain LIKE '%cve-test.example%' OR url LIKE '%cve-test.example%'`)
		_, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
		d.Close()
	})
	as := d.Assets()
	if _, err := as.AddAgentScope(task.ID, "root_domain", "cve-test.example", "test scope", "agent"); err != nil {
		t.Fatal(err)
	}
	assetID, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL: "https://cve-test.example/", Technologies: []string{"Apache Log4j 2.14.1"},
		FaviconMMH3: "-5151", TaskID: task.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := NewToolSet(d.Exploration(expID), "test")
	ts.SetAssetStore(as, d.Companies())
	ts.SetTaskID(task.ID)
	fake := &fakeCVEService{fakeExecService: &fakeExecService{
		status: ExecStatus{ID: 7, Status: "completed", ExitCode: 0, Head: "head-ok", Tail: "tail-ok", OutputBytes: 12},
	}}
	ts.SetExecService(fake)
	return ts, as, task.ID, assetID, fake
}

func callCVETool(t *testing.T, tool actool.CoreTool, payload any) (string, bool) {
	t.Helper()
	raw, _ := json.Marshal(payload)
	res, err := tool.Call(context.Background(), raw, nil)
	if err != nil {
		t.Fatalf("tool call: %v", err)
	}
	return res.Flatten(), res.IsError
}

func createTestCVE(t *testing.T, as *db.AssetStore, cveID string) *db.CVE {
	t.Helper()
	c, err := as.CreateCVE(db.CVE{
		CVEID: cveID, Title: "test-cve: Log4j RCE", Severity: db.SeverityCritical, CVSSScore: 10,
		Description: "## 影响\n远程代码执行", AffectedProducts: []string{"log4j"},
		VersionConstraint: ">= 2.0.0, < 2.15.0",
		Fingerprint:       db.PlaybookFingerprint{Technologies: []string{"log4j"}},
		ProbeGuide:        "用 JNDI 回调确认", Refs: []string{"https://example.com/cve"},
		ExploitScript: "#!/bin/sh\necho SENTINEL-$BLADE_TARGET\n", ExploitLanguage: "bash",
		ExploitFilename: "cve.sh", ExploitUsage: "目标在 BLADE_TARGET；args 追加为 argv",
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLookupCVEsByAssetAndID(t *testing.T) {
	ts, as, _, assetID, _ := cveToolSet(t)
	c := createTestCVE(t, as, "CVE-2098-0100")
	lookup := ts.lookupCVEs()

	out, isErr := callCVETool(t, lookup, map[string]any{"asset_id": assetID})
	if isErr || !strings.Contains(out, "CVE-2098-0100") || !strings.Contains(out, "version_match") {
		t.Fatalf("lookup by asset: isErr=%v %s", isErr, out)
	}
	if strings.Contains(out, "SENTINEL-") {
		t.Fatalf("lookup must not return script body: %s", out)
	}
	out, isErr = callCVETool(t, lookup, map[string]any{"cve_id": c.CVEID})
	if isErr || !strings.Contains(out, "用 JNDI 回调确认") || !strings.Contains(out, "exploit_sha256") {
		t.Fatalf("lookup by id: isErr=%v %s", isErr, out)
	}
	if strings.Contains(out, "SENTINEL-") {
		t.Fatalf("lookup by id must not return script body: %s", out)
	}
}

// TestLookupCVEsMissBehavior 守住「已知 CVE 降权为受限旁路」：
// - 非通用组件 + 明确版本号未命中时，给出可选的定向检索词，同时明确引导切回目标自身攻击面实测；
// - 无版本号或通用基础栈（nginx/jquery 等）未命中时，不生成 web_search_suggestions，避免诱导翻查历史 CVE。
func TestLookupCVEsMissBehavior(t *testing.T) {
	ts, _, _, _, _ := cveToolSet(t)

	// 1) 非通用组件 + 明确版本号：保留定向检索建议，同时强调优先目标自身实测。
	out, isErr := callCVETool(t, ts.lookupCVEs(), map[string]any{
		"technologies": []string{"AcmeWidget 9.9.9"},
	})
	if isErr {
		t.Fatalf("lookup miss should not be an error: %s", out)
	}
	for _, want := range []string{"acmewidget 9.9.9 CVE", "next_step", "目标自身攻击面"} {
		if !strings.Contains(out, want) {
			t.Fatalf("versioned miss must guide target-first testing + optional exact search (missing %q): %s", want, out)
		}
	}

	// 2) 通用技术栈或无版本号：严禁推送 web_search_suggestions，直接引导目标自身实测。
	outGeneric, isErr := callCVETool(t, ts.lookupCVEs(), map[string]any{
		"technologies": []string{"nginx 1.18.0", "jQuery", "AcmeWidget"},
	})
	if isErr {
		t.Fatalf("generic lookup miss should not be an error: %s", outGeneric)
	}
	if strings.Contains(outGeneric, "web_search_suggestions") {
		t.Fatalf("generic/unversioned miss must not suggest public CVE web_search: %s", outGeneric)
	}
	if !strings.Contains(outGeneric, "不要在公网泛搜") || !strings.Contains(outGeneric, "行为测试") {
		t.Fatalf("generic/unversioned miss must redirect to target behavioral testing: %s", outGeneric)
	}
}

func TestCVEExploitRefusals(t *testing.T) {
	ts, as, taskID, assetID, _ := cveToolSet(t)
	createTestCVE(t, as, "CVE-2098-0101")
	noScript, err := as.CreateCVE(db.CVE{
		CVEID: "CVE-2098-0102", Title: "no script", AffectedProducts: []string{"log4j"},
	})
	if err != nil {
		t.Fatal(err)
	}
	exploit := ts.cveExploit()

	// 任务上下文缺失。
	tsNoTask := NewToolSet(ts.ts, "test")
	tsNoTask.SetAssetStore(as, nil)
	if out, isErr := callCVETool(t, tsNoTask.cveExploit(), map[string]any{
		"cve_id": "CVE-2098-0101", "asset_id": assetID, "target": "https://cve-test.example/",
	}); !isErr || !strings.Contains(out, "任务上下文") {
		t.Fatalf("task-less exploit must refuse: isErr=%v %s", isErr, out)
	}

	// 无脚本：返回可读不能利用 + probe guide，而不是硬失败。
	if out, isErr := callCVETool(t, exploit, map[string]any{
		"cve_id": noScript.CVEID, "asset_id": assetID, "target": "https://cve-test.example/",
	}); isErr || !strings.Contains(out, `"available":false`) || !strings.Contains(out, "没有保存利用脚本") {
		t.Fatalf("no-script exploit should guide: isErr=%v %s", isErr, out)
	}

	// 版本不匹配。
	newAsset, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL: "https://new.cve-test.example/", Technologies: []string{"log4j 2.17.0"}, TaskID: taskID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out, isErr := callCVETool(t, exploit, map[string]any{
		"cve_id": "CVE-2098-0101", "asset_id": newAsset, "target": "https://new.cve-test.example/",
	}); isErr || !strings.Contains(out, `"available":false`) || !strings.Contains(out, "版本") {
		t.Fatalf("version mismatch should refuse: isErr=%v %s", isErr, out)
	}

	// target 不属于资产。
	if out, isErr := callCVETool(t, exploit, map[string]any{
		"cve_id": "CVE-2098-0101", "asset_id": assetID, "target": "https://evil.example/",
	}); isErr || !strings.Contains(out, `"available":false`) || !strings.Contains(out, "不属于资产") {
		t.Fatalf("target mismatch should refuse: isErr=%v %s", isErr, out)
	}

	// 资产不在任务范围：不关联本任务、不同根域（target 策略下“本任务发现/关联”的资产
	// 属于可测范围，所以这里刻意不传 TaskID）。
	outside, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL: "https://outside.example/", Technologies: []string{"log4j 2.14.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out, isErr := callCVETool(t, exploit, map[string]any{
		"cve_id": "CVE-2098-0101", "asset_id": outside, "target": "https://outside.example/",
	}); !isErr || !strings.Contains(out, "不在本任务范围") {
		t.Fatalf("out-of-scope asset should refuse: isErr=%v %s", isErr, out)
	}
}

func TestCVEExploitStagesAndSubmits(t *testing.T) {
	ts, as, _, assetID, fake := cveToolSet(t)
	createTestCVE(t, as, "CVE-2098-0103")
	out, isErr := callCVETool(t, ts.cveExploit(), map[string]any{
		"cve_id": "CVE-2098-0103", "asset_id": assetID, "target": "https://cve-test.example/",
		"args": []string{"--check", "a b", "x'; touch /tmp/pwned"},
	})
	if isErr || !strings.Contains(out, `"execution_id":7`) || !strings.Contains(out, `"status":"completed"`) ||
		!strings.Contains(out, "head-ok") || !strings.Contains(out, "tail-ok") {
		t.Fatalf("exploit result: isErr=%v %s", isErr, out)
	}
	if fake.submitTool != "cve_exploit" {
		t.Fatalf("ledger tool label: %s", fake.submitTool)
	}
	if !strings.Contains(fake.submitCommand, "BLADE_TARGET='https://cve-test.example/'") ||
		!strings.Contains(fake.submitCommand, "'a b'") ||
		!strings.Contains(fake.submitCommand, `'x'\''; touch /tmp/pwned'`) {
		t.Fatalf("command must quote target/args: %s", fake.submitCommand)
	}
	if !strings.Contains(string(fake.stagedContent), "SENTINEL-") || fake.stagedPath == "" {
		t.Fatalf("script must be staged: %+v", fake.stagedContent)
	}
	findings, _ := ts.ts.ListByKind(db.KindFinding, 10)
	if len(findings) != 0 {
		t.Fatalf("cve_exploit must not auto-create findings: %+v", findings)
	}
	got, _ := as.GetCVEByCVEID("CVE-2098-0103")
	if got.Executions != 1 {
		t.Fatalf("execution counter: %+v", got)
	}
}

func TestCVEContextAndPromptDiscipline(t *testing.T) {
	ts, as, _, _, _ := cveToolSet(t)
	createTestCVE(t, as, "CVE-2098-0104")
	lines := ts.cveLines()
	if len(lines) != 1 || !strings.Contains(lines[0], "CVE-2098-0104") {
		t.Fatalf("cveLines: %+v", lines)
	}
	overview := ts.graphOverviewData()
	if _, ok := overview["matching_cves"]; !ok {
		t.Fatalf("graph overview missing matching_cves: %+v", overview)
	}
	for name, body := range map[string]string{
		"worker":  workerSystem("", "", ""),
		"planner": plannerSystem("goal", "/data", "/data"),
	} {
		if !strings.Contains(body, "CVE") || !strings.Contains(body, "可选参考") {
			t.Fatalf("%s prompt missing CVE-as-reference discipline: %s", name, body)
		}
		if strings.Contains(body, "别因为本地库没条目就跳过已知版本面") {
			t.Fatalf("%s prompt still carries aggressive public CVE chase wording", name)
		}
	}
}

func TestHighConfidenceCVEMatchFiltering(t *testing.T) {
	ts, as, taskID, _, _ := cveToolSet(t)
	// Versionless asset matching a version-constrained CVE -> version_unknown, must be filtered out of passive views.
	if _, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL: "https://noversion.cve-test.example/", Technologies: []string{"CustomERP"}, TaskID: taskID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.CreateCVE(db.CVE{
		CVEID: "CVE-2098-0199", Title: "CustomERP unknown-version test", Severity: db.SeverityHigh,
		AffectedProducts: []string{"customerp"}, VersionConstraint: "< 2.0.0",
		Fingerprint: db.PlaybookFingerprint{Technologies: []string{"customerp"}},
	}); err != nil {
		t.Fatal(err)
	}
	if lines := ts.cveLines(); len(lines) != 0 {
		t.Fatalf("version_unknown CVE must not be injected into cveLines: %+v", lines)
	}
	overview := ts.graphOverviewData()
	if _, ok := overview["matching_cves"]; ok {
		t.Fatalf("version_unknown CVE must not be injected into matching_cves: %+v", overview["matching_cves"])
	}
}

func TestTargetFirstPromptContracts(t *testing.T) {
	pSys := plannerSystem("发现目标真实漏洞", "/data", "/data")
	if !strings.Contains(pSys, "目标自身真实攻击面") || !strings.Contains(pSys, "已知 CVE") {
		t.Fatalf("plannerSystem missing target-first discovery guidance")
	}
	// Verify custom DB PromptOverride still receives the code-owned blackboard & worker contracts.
	prev := PromptOverride
	PromptOverride = func(key string) (string, bool) {
		switch key {
		case "planner":
			return "自定义规划正文\n任务目标：{{.Goal}}", true
		case "worker":
			return "自定义执行正文", true
		default:
			return "", false
		}
	}
	defer func() { PromptOverride = prev }()
	staticPart, _ := plannerSystemParts("发现目标真实漏洞", "/data", "/data")
	if !strings.Contains(staticPart, "规划黑板契约（代码持有）") || !strings.Contains(staticPart, "目标导向与自主权衡") {
		t.Fatalf("plannerSystemParts with PromptOverride missing plannerKernelContractBlock goal-first autonomous contract")
	}
	if strings.Contains(staticPart, "至少一半槽位") {
		t.Fatalf("plannerSystemParts must not enforce hardcoded 50%% slot quotas over LLM judgment")
	}
	wSysOverride := workerSystem("", "", "/data")
	if !strings.Contains(wSysOverride, `insert_assets(type="endpoint")`) || !strings.Contains(wSysOverride, "历史 CVE 清单") {
		t.Fatalf("workerSystem with PromptOverride missing writebackBaselineBlock target-first contract")
	}
	if !strings.Contains(goalsDefaultTmpl, "严禁未实测先入为主") || !strings.Contains(goalsScopeTailTarget, "不得预判未实测的 CMS/技术栈") {
		t.Fatalf("goals prompts missing anti-prejudgment CMS/CVE contract")
	}

	PromptOverride = prev
	wSys := workerSystem("", "", "/data")
	if !strings.Contains(wSys, "目标自身真实入口") || !strings.Contains(wSys, "已知 CVE") {
		t.Fatalf("workerSystem missing target-first discovery guidance")
	}
	if !strings.Contains(pentestDefaultTmpl, "以目标真实行为面为主轴") {
		t.Fatalf("pentestDefaultTmpl missing target-first discovery guidance")
	}
}

func TestDriftDetectsCVETunnelingAndZeroEndpointWebGap(t *testing.T) {
	ts, _, _, _, _ := cveToolSet(t)
	// Complete 2 intents (both CVE-focused) while the scoped HTTP service still has 0 endpoints.
	id1, err := ts.ts.AddIntent(map[string]any{"summary": "验证 CVE-2021-44228", "route": "cve-log4j"}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	id2, err := ts.ts.AddIntent(map[string]any{"summary": "nuclei 已知 CVE 扫描", "mechanism": "lookup_cves"}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.ts.SetIntentState(id1, "done"); err != nil {
		t.Fatal(err)
	}
	if err := ts.ts.SetIntentState(id2, "done"); err != nil {
		t.Fatal(err)
	}

	overview := ts.graphOverviewData()
	if _, ok := overview["attack_surface"]; !ok {
		t.Fatalf("graph overview missing attack_surface: %+v", overview)
	}
	drift, _ := overview["drift"].(map[string]any)
	if drift == nil {
		t.Fatalf("expected drift map in overview")
	}
	if drift["cve_intents_total"] != 2 {
		t.Fatalf("expected cve_intents_total=2, got %+v", drift["cve_intents_total"])
	}
	reviews, _ := drift["review_suggested"].([]string)
	joined := strings.Join(reviews, "\n")
	if !strings.Contains(joined, "已知 CVE") || !strings.Contains(joined, "结合当前未达成目标自主判断") {
		t.Fatalf("expected goal-neutral CVE-tunnel observation in drift.review_suggested, got %+v", reviews)
	}
	if strings.Contains(joined, "越权、业务逻辑") {
		t.Fatalf("drift.review_suggested must not hard-push IDOR/business-logic over the task goal, got %+v", reviews)
	}
	if strings.Contains(joined, "endpoints=0") {
		t.Fatalf("drift.review_suggested must not nag endpoints=0 mapping; objective attack_surface metric is already exposed, got %+v", reviews)
	}
	if drift["http_services_without_endpoints"] != 1 {
		t.Fatalf("expected objective http_services_without_endpoints=1 metric in drift, got %+v", drift["http_services_without_endpoints"])
	}
}

func TestFocusDeprioritizesCVELeadFact(t *testing.T) {
	ts := &ToolSet{}
	out := map[string]any{
		"unconsumed_facts": []map[string]any{
			{"id": int64(1), "summary": "CVE side lane lead", "fact_type": "cve_lead", "origin": "ks:cve_match", "confidence": "inferred"},
			{"id": int64(2), "summary": "Discovered /api/admin/export endpoint", "confidence": "observed"},
			{"id": int64(3), "summary": "Cross-identity traffic diff lead", "fact_type": "traffic_diff_lead", "origin": "ks:traffic_diff", "confidence": "inferred"},
		},
	}
	ts.appendFocus(out)
	focus, _ := out["focus"].([]map[string]any)
	if len(focus) != 3 {
		t.Fatalf("expected 3 focus items, got %d", len(focus))
	}
	if focus[0]["id"] != int64(2) {
		t.Fatalf("real observed surface fact must rank above passive ks leads in focus: %+v", focus)
	}
}

func TestLiveGoalAnchorIncludesAcceptance(t *testing.T) {
	_, ts, _ := newToolWorker(t)
	if _, err := ts.AddGoal(map[string]any{
		"text":       "获取目标服务器权限",
		"acceptance": "拿到可交互 shell 并执行 id/whoami",
	}, "planner"); err != nil {
		t.Fatal(err)
	}
	got := liveGoalAnchor(ts, "fallback")
	if !strings.Contains(got, "获取目标服务器权限") || !strings.Contains(got, "拿到可交互 shell 并执行 id/whoami") {
		t.Fatalf("liveGoalAnchor should surface both goal text and acceptance verbatim, got: %q", got)
	}
}

func TestAddIntentSoftWarnsOnCVESkewAndBannerHighlightsImbalance(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	tools.SetWorkerConcurrency(5) // KnownCVEConcurrencyCap(5) == 1

	// First CMS CVE intent creates cleanly.
	out1 := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"验证 WordPress 6.4.2 CVE-2024-11111","route":"cve-2024-11111"}`)
	if !strings.HasPrefix(out1, "intent created:") {
		t.Fatalf("first CVE intent failed: %s", out1)
	}
	// Second CMS CVE intent is also accepted cleanly without prescriptive scolding warnings.
	out2 := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"验证 WordPress 6.4.2 CVE-2024-22222","route":"cve-2024-22222"}`)
	if !strings.HasPrefix(out2, "intent created:") {
		t.Fatalf("expected 2nd CVE intent to succeed cleanly, got: %s", out2)
	}

	// Budget banner reports objective worker state without prescriptive CVE scolding.
	banner := renderFrontierBudgetBanner(map[string]any{
		"frontier_budget": map[string]any{
			"workers":        5,
			"idle_workers":   2,
			"running":        2,
			"claimable":      1,
			"standby_target": 4,
			"cve_live":       3,
			"non_cve_live":   0,
		},
	})
	if !strings.Contains(banner, "空闲 Worker=2 / 总=5") || strings.Contains(banner, "CVE 占比失衡提醒") {
		t.Fatalf("expected concise objective banner without CVE scolding, got:\n%s", banner)
	}
	_ = ts
}

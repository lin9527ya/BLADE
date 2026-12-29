package db

import (
	"fmt"
	"testing"
	"time"
)

func TestIsGenericTechnology(t *testing.T) {
	for _, generic := range []string{"nginx", "Nginx/1.18.0", "PHP 8.1", "jQuery 3.6.0", "Vue", "React", "Webpack", "Microsoft-IIS/10.0"} {
		if !IsGenericTechnology(generic) {
			t.Fatalf("expected %q to be classified as generic technology", generic)
		}
	}
	for _, specific := range []string{"Apache Log4j 2.14.1", "Grafana 8.3.0", "Nacos 2.1.0", "Struts2", "AcmeWidget 9.9.9"} {
		if IsGenericTechnology(specific) {
			t.Fatalf("expected %q NOT to be classified as generic technology", specific)
		}
	}
}

func TestBuiltinSkillVisibilityIncludesVulnDiscovery(t *testing.T) {
	want := map[string][]string{
		"vuln-hunting":         {"pentest", "planner", "worker"},
		"web-attack-methods":   {"pentest", "worker"},
		"api-security-testing": {"pentest", "planner", "worker"},
		"attack-surface-recon": {"pentest", "planner", "worker"},
		"pentest-verification": {"pentest", "planner", "worker"},
		"source-code-hunting":  {"pentest", "worker"},
	}
	for skill, wantAgents := range want {
		got := builtinSkillVisibility[skill]
		gotSet := map[string]bool{}
		for _, a := range got {
			gotSet[a] = true
		}
		for _, wa := range wantAgents {
			if !gotSet[wa] {
				t.Fatalf("builtinSkillVisibility[%q] = %v, missing %q", skill, got, wa)
			}
		}
	}

	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })

	// Verify idempotent one-time seeding respects operator disabling afterwards.
	worker, err := d.GetAgentByKey("worker")
	if err != nil || worker == nil {
		t.Fatalf("worker agent missing: %v", err)
	}
	origSkills, err := d.AgentSkillNames(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.SetAgentSkillVisibility(worker.ID, origSkills)
	})

	_, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, settingSeedVulnDiscoverySkillsV1)
	if err := d.seedBuiltinSkillVisibility(); err != nil {
		t.Fatalf("seedBuiltinSkillVisibility: %v", err)
	}
	names, err := d.AgentSkillNames(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, n := range names {
		has[n] = true
	}
	for _, required := range []string{"vuln-hunting", "web-attack-methods", "api-security-testing", "attack-surface-recon", "pentest-verification"} {
		if !has[required] {
			t.Fatalf("worker missing default discovery skill %q after seed: %v", required, names)
		}
	}

	// Simulate operator removing vuln-hunting; re-running seed must NOT resurrect it.
	filtered := make([]string, 0, len(names))
	for _, n := range names {
		if n != "vuln-hunting" {
			filtered = append(filtered, n)
		}
	}
	if err := d.SetAgentSkillVisibility(worker.ID, filtered); err != nil {
		t.Fatal(err)
	}
	if err := d.seedBuiltinSkillVisibility(); err != nil {
		t.Fatalf("second seedBuiltinSkillVisibility: %v", err)
	}
	after, err := d.AgentSkillNames(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range after {
		if n == "vuln-hunting" {
			t.Fatalf("vuln-hunting should stay disabled once operator turned it off")
		}
	}
}

func TestTaskAttackSurfaceSummaryAndCVEIntentStats(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })

	host := fmt.Sprintf("surface-%d.test", time.Now().UnixNano())
	task, err := d.CreateTaskWithOptions("surface-test", "discover real vulns", TaskCreateOptions{
		AssetScopePolicy: AssetScopePolicyTarget,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM assets WHERE domain LIKE $1 OR url LIKE $2`, "%"+host+"%", "%"+host+"%")
		_ = d.DeleteTask(task.ID)
	})

	as := d.Assets()
	if _, err := as.AddAgentScope(task.ID, "root_domain", host, "test scope", "agent"); err != nil {
		t.Fatal(err)
	}
	svc1, err := as.UpsertHTTPService(UpsertHTTPServiceReq{
		URL: "https://app." + host + "/", Technologies: []string{"nginx"}, TaskID: task.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc2, err := as.UpsertHTTPService(UpsertHTTPServiceReq{
		URL: "https://admin." + host + "/", Technologies: []string{"nginx"}, TaskID: task.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := d.Exploration(task.ExplorationID)
	sum, err := as.TaskAttackSurfaceSummary(task.ID, ts.ID())
	if err != nil {
		t.Fatal(err)
	}
	if sum.HTTPServicesTotal != 2 || sum.EndpointsTotal != 0 || len(sum.ServicesWithoutEndpoints) != 2 {
		t.Fatalf("initial surface summary unexpected: %+v", sum)
	}

	// Add one endpoint with params under app.<host> and anchor a fact to it.
	epID, err := as.UpsertEndpoint(UpsertEndpointReq{
		URL:    "https://app." + host + "/api/orders",
		Method: "POST",
		Params: []map[string]any{{"location": "body", "name": "order_id", "type": "integer"}},
		TaskID: task.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ts.AddFactGraph(map[string]any{"summary": "tested order_id IDOR"}, "work#1", []int64{epID}, 0, nil); err != nil {
		t.Fatal(err)
	}
	sum, err = as.TaskAttackSurfaceSummary(task.ID, ts.ID())
	if err != nil {
		t.Fatal(err)
	}
	if sum.ServicesWithEndpoints != 1 || sum.EndpointsTotal != 1 || sum.EndpointsWithParams != 1 || sum.EndpointsTested != 1 {
		t.Fatalf("updated surface summary unexpected: %+v", sum)
	}
	if len(sum.ServicesWithoutEndpoints) != 1 || sum.ServicesWithoutEndpoints[0].AssetID != svc2 {
		t.Fatalf("expected only svc2 (%d) without endpoints, got %+v (svc1=%d)", svc2, sum.ServicesWithoutEndpoints, svc1)
	}

	// Add 2 CVE intents and 1 target-native behavioral intent.
	if _, err := ts.AddIntent(map[string]any{"summary": "验证 CVE-2021-44228", "route": "cve-log4j"}, 6, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.AddIntent(map[string]any{"summary": "核对组件已知漏洞", "mechanism": "lookup_cves"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.AddIntent(map[string]any{"summary": "测试 /api/orders 水平越权 IDOR", "route": "orders-idor"}, 8, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	stats, err := ts.CVEIntentStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 3 || stats.CVETotal != 2 || stats.CVELive != 2 || stats.NonCVELive != 1 || stats.CVEClaimable != 2 || stats.NonCVEClaimable != 1 {
		t.Fatalf("unexpected CVEIntentStats: %+v", stats)
	}
}

func TestIsKnownCVETextAndBreadthBucketing(t *testing.T) {
	// Historical CMS/component advisory descriptions (with or without explicit CVE ID)
	// must be classified as known-CVE intents.
	for _, tc := range []struct {
		route, mech, summary string
		want                 bool
	}{
		{"cve-2024-34102", "", "验证 Magento 2.4.3 XXE", true},
		{"wp-advisory", "", "测试 WordPress 6.4.2 历史漏洞与公开 PoC", true},
		{"scan", "", "运行 nuclei 模板批量扫描 Drupal 10.1", true},
		{"cnvd", "", "核验 CNVD-2023-12345 组件漏洞", true},
		// Target-native custom behavior on a CMS site must NOT be flagged as known-CVE!
		{"wp-custom-upload", "upload", "测试 WordPress 自定义插件 /api/upload 文件上传绕过", false},
		{"orders-idor", "idor", "测试 /api/v2/orders 水平越权 IDOR", false},
		{"nginx-misconfig", "misconfig", "检测反代路径穿越与配置泄露", false},
	} {
		if got := IsKnownCVEText(tc.route, tc.mech, tc.summary); got != tc.want {
			t.Fatalf("IsKnownCVEText(%q, %q, %q) = %v, want %v", tc.route, tc.mech, tc.summary, got, tc.want)
		}
	}

	// Distinct CVE routes must collapse into one __known_cve__ breadth bucket so
	// 5 CMS CVEs cannot impersonate 5 diverse routes and starve non-CVE testing.
	cveA := &Node{ID: 1, Priority: 9, State: "open", Payload: []byte(`{"summary":"验证 CVE-2022-24086","route":"cve-2022-24086"}`), Schedule: &IntentScheduleExplanation{}}
	cveB := &Node{ID: 2, Priority: 9, State: "open", Payload: []byte(`{"summary":"验证 CVE-2024-34102","route":"cve-2024-34102"}`), Schedule: &IntentScheduleExplanation{}}
	native := &Node{ID: 3, Priority: 6, State: "open", Payload: []byte(`{"summary":"测试自定义支付接口越权","route":"checkout-idor"}`), Schedule: &IntentScheduleExplanation{}}
	routes := map[int64]string{1: "cve-2022-24086", 2: "cve-2024-34102", 3: "checkout-idor"}
	sig := IntentDispatchSignals{
		RunningByRoute:  map[string]int{"cve-2021-99999": 1},
		KnownCVERunning: 1,
		RouteMomentum:   map[string]float64{},
	}
	out := applyBreadthSlotReservation([]*Node{cveA, cveB, native}, routes, sig, 5)
	if out[0].ID != native.ID {
		t.Fatalf("expected non-CVE target-native intent #%d to be promoted over clustered CVEs, got #%d", native.ID, out[0].ID)
	}
}

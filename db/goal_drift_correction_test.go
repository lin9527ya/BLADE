package db

import (
	"encoding/json"
	"testing"
	"time"
)

// DriftCorrectionFor must catch a capability goal that keeps producing
// info/surface facts or medium findings, and stop as soon as real capability
// evidence appears.
func TestDriftCorrectionForInfoAndMediumOnly(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "拿到 RCE 并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.AddIntent(map[string]any{"summary": "可达性矩阵审计", "goal_id": goal}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddFactGraph(map[string]any{
		"summary": "WAF 覆盖不全", "confidence": "observed", "evidence": "GET /admin 403",
		"enables": []string{"info"},
	}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	// A medium finding is a clue, not capability progress. It must be visible to
	// the corrector, otherwise the exact "shape audit" loop stays invisible.
	finding, err := s.AddNode(KindFinding, map[string]any{"summary": "medium access-control bypass"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(intent, RelYields, finding); err != nil {
		t.Fatal(err)
	}
	var taskID int64
	if err := d.QueryRow(`SELECT id FROM tasks WHERE exploration_id=$1`, s.expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO findings(task_id,node_id,evidence,status,severity) VALUES($1,$2,'evidence','confirmed','medium')`, taskID, finding); err != nil {
		t.Fatal(err)
	}
	// Age the goal past the grace/stale windows.
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '20 minutes' WHERE id=$1`, goal); err != nil {
		t.Fatal(err)
	}

	got, err := s.DriftCorrectionFor(8)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Active || len(got.Goals) != 1 || got.Goals[0].GoalID != goal {
		t.Fatalf("capability drift should be active: %+v", got)
	}
	reasons := map[string]bool{}
	for _, r := range got.Goals[0].Reasons {
		reasons[r] = true
	}
	if !reasons["info_only"] || !reasons["medium_only"] {
		t.Fatalf("missing info_only/medium_only: %+v", got.Goals[0])
	}
	if got.Goals[0].MediumFindings != 1 || got.Goals[0].InfoFacts != 1 {
		t.Fatalf("drift counts=%+v", got.Goals[0])
	}

	// An `access`-tagged fact is a clue, not progress: the corrector stays active
	// and counts it separately from info/surface facts.
	if _, err := s.AddFactGraph(map[string]any{
		"summary": "浏览器可访问站点", "confidence": "observed", "evidence": "playwright title=Home",
		"enables": []string{"access"},
	}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	got, err = s.DriftCorrectionFor(8)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Active || len(got.Goals) != 1 || got.Goals[0].ClueFacts != 1 {
		t.Fatalf("access-tagged fact must not clear drift: %+v", got)
	}

	// A real active foothold node clears the gap, so the corrector goes quiet.
	fh, err := s.AddNode(KindFoothold, map[string]any{"summary": "拿到低权限 shell"}, 0, StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(intent, RelYields, fh); err != nil {
		t.Fatal(err)
	}
	got, err = s.DriftCorrectionFor(8)
	if err != nil {
		t.Fatal(err)
	}
	if got.Active || len(got.Goals) != 0 {
		t.Fatalf("active foothold must clear drift: %+v", got)
	}
}

// Non-capability goals (report/coverage) must never be swept into capability
// drift just because they produced info facts.
func TestDriftCorrectionIgnoresNonCapabilityGoals(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "整理渗透测试报告并汇总覆盖"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.AddIntent(map[string]any{"summary": "整理证据", "goal_id": goal}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddFactGraph(map[string]any{
		"summary": "报告素材", "confidence": "observed", "evidence": "notes", "enables": []string{"info"},
	}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '20 minutes' WHERE id=$1`, goal); err != nil {
		t.Fatal(err)
	}
	got, err := s.DriftCorrectionFor(8)
	if err != nil {
		t.Fatal(err)
	}
	if got.Active || len(got.Goals) != 0 {
		t.Fatalf("non-capability goal must not drift: %+v", got)
	}
}

func TestGoalRequiresHighImpactAndPeripheralClassifier(t *testing.T) {
	for _, text := range []string{"获取目标服务器权限", "拿到 RCE 并执行 id/whoami", "获取后台管理员权限", "提权到 root"} {
		if !GoalRequiresHighImpact(text) {
			t.Fatalf("%q should require high-impact privilege evidence", text)
		}
	}
	for _, text := range []string{"排查是否存在 RCE", "获取权限后的清理痕迹", "验证订单接口是否存在横向越权", "整理测试报告"} {
		if GoalRequiresHighImpact(text) {
			t.Fatalf("%q should NOT require high-impact privilege evidence", text)
		}
	}

	mustJSON := func(m map[string]any) []byte {
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// Generic horizontal IDOR / XSS / CORS without privilege escalation -> peripheral,
	// even when the summary paraphrases goal/auth background words ("后台", "获取权限", "JWT", "上传").
	peripheralCases := []map[string]any{
		{"summary": "测试 /api/orders/{id} 横向越权查看其他用户订单", "risk_area": "idor"},
		{"summary": "测试 JWT 鉴权下后台 /api/orders/{id} IDOR 越权以获取权限", "risk_area": "idor"},
		{"summary": "测试 /api/upload/{file_id} 横向越权读取他人上传文件", "route": "file-idor"},
		{"summary": "检查 /api/profile/{uid} BOLA 越权读取他人资料", "route": "profile-idor"},
		{"summary": "验证评论区反射型 XSS", "risk_area": "xss"},
		{"summary": "检测普通业务接口数据泄露", "contract": map[string]any{"produces": []string{"authz", "disclosure"}}},
	}
	for i, tc := range peripheralCases {
		if !IntentIsPeripheralForHighImpactGoal(mustJSON(tc)) {
			t.Fatalf("case %d expected peripheral=true: %+v", i, tc)
		}
	}
	// Escalation-aligned IDOR (admin token / password reset / takeover) & direct privilege/recon -> NOT peripheral.
	alignedCases := []map[string]any{
		{"summary": "通过 /api/users/{id} 越权读取管理员 API Key 与密码重置 token 以接管后台", "risk_area": "idor"},
		{"summary": "测试文件上传接口绕过写入 webshell 获取 RCE", "risk_area": "upload"},
		{"summary": "验证 /admin 登录认证绕过与 JWT 伪造", "risk_area": "auth-bypass"},
		{"summary": "梳理主站前端 JS 与关键接口攻击面", "route": "surface-recon"},
		{"summary": "离线源码审计", "contract": map[string]any{"produces": []string{"info"}}},
	}
	for i, tc := range alignedCases {
		if IntentIsPeripheralForHighImpactGoal(mustJSON(tc)) {
			t.Fatalf("case %d expected peripheral=false (escalation/aligned): %+v", i, tc)
		}
	}
}

func TestDriftCorrectionQueueAlignmentSkewAndSoftSchedulerRanking(t *testing.T) {
	_, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "获取目标后台管理员权限"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	addGoalIntent := func(summary, route string, prio int) int64 {
		id, err := s.AddIntentGraph(map[string]any{
			"summary": summary,
			"route":   route,
			"goal_id": goal,
		}, prio, nil, "planner", []IntentEdge{{From: goal, Rel: RelSpawns}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	idor1 := addGoalIntent("测试 /api/orders/{id} 横向越权查看他人订单", "orders-idor", 6)
	idor2 := addGoalIntent("测试 /api/invoices/{id} 横向越权查看他人发票", "invoices-idor", 6)
	idor3 := addGoalIntent("测试 /api/profile/{id} IDOR 遍历普通用户资料", "profile-idor", 6)
	privP6 := addGoalIntent("测试 /api/upload 文件上传绕过获取 RCE", "upload-rce", 6)
	idorP8 := addGoalIntent("测试 /api/tickets/{id} IDOR 查看工单正文", "tickets-idor", 8)

	// DriftCorrectionFor must detect queue_alignment_skew (4/5 peripheral IDORs, 0 privilege breakthroughs).
	assess, err := s.DriftCorrectionFor(8)
	if err != nil {
		t.Fatal(err)
	}
	if !assess.Active || len(assess.Goals) != 1 || assess.Goals[0].GoalID != goal {
		t.Fatalf("expected active queue_alignment_skew drift, got: %+v", assess)
	}
	g := assess.Goals[0]
	if g.PeripheralLive != 4 || g.LiveTotal != 5 {
		t.Fatalf("expected PeripheralLive=4 LiveTotal=5, got %+v", g)
	}
	hasSkew := false
	for _, r := range g.Reasons {
		if r == "queue_alignment_skew" {
			hasSkew = true
		}
	}
	if !hasSkew {
		t.Fatalf("missing queue_alignment_skew reason: %+v", g.Reasons)
	}

	// Soft scheduler ranking:
	// - Explicit P8 IDOR still outranks P6 upload-rce (same-tier soft penalty never blocks Planner priority).
	// - At equal P6, upload-rce (GoalAlignment=0) MUST rank ahead of generic P6 IDORs (GoalAlignment=-50).
	ranked, err := s.rankedFrontier(20, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pos := map[int64]int{}
	sched := map[int64]*IntentScheduleExplanation{}
	for i, n := range ranked {
		pos[n.ID] = i
		sched[n.ID] = n.Schedule
	}
	if pos[idorP8] >= pos[privP6] {
		t.Fatalf("explicit P8 intent must still outrank P6 (pos idorP8=%d privP6=%d)", pos[idorP8], pos[privP6])
	}
	for _, id := range []int64{idor1, idor2, idor3} {
		if pos[privP6] >= pos[id] {
			t.Fatalf("equal-priority P6 privilege intent must outrank P6 generic IDOR #%d (pos priv=%d idor=%d, privScore=%.1f idorScore=%.1f)",
				id, pos[privP6], pos[id], sched[privP6].Score, sched[id].Score)
		}
		if sched[id].Components.GoalAlignment != -50 {
			t.Fatalf("expected GoalAlignment=-50 on generic IDOR #%d, got %.1f", id, sched[id].Components.GoalAlignment)
		}
	}
	if sched[privP6].Components.GoalAlignment != 0 {
		t.Fatalf("expected GoalAlignment=0 on upload-rce intent, got %.1f", sched[privP6].Components.GoalAlignment)
	}

	// Once a real active foothold is yielded on the goal, drift clears cleanly.
	fh, err := s.AddNode(KindFoothold, map[string]any{"summary": "webshell www-data"}, 0, StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(privP6, RelYields, fh); err != nil {
		t.Fatal(err)
	}
	assess, err = s.DriftCorrectionFor(8)
	if err != nil {
		t.Fatal(err)
	}
	if assess.Active {
		t.Fatalf("active foothold should clear queue_alignment_skew drift: %+v", assess)
	}
}

func TestHighHorizontalIDORFindingDoesNotClearPrivilegeGoalGapOrAmplifyAncestry(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "获取目标服务器权限"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	idorIntent, err := s.AddIntentGraph(map[string]any{
		"summary": "测试 /api/orders/{id} 横向越权读取他人订单",
		"route":   "orders-idor",
		"goal_id": goal,
	}, 6, nil, "planner", []IntentEdge{{From: goal, Rel: RelSpawns}})
	if err != nil {
		t.Fatal(err)
	}
	// Worker reports horizontal IDOR as severity=high.
	idorFinding, err := s.AddNode(KindFinding, map[string]any{
		"summary":   "订单接口横向越权读取他人敏感订单",
		"vulnclass": "idor",
		"name":      "订单横向越权",
		"severity":  "high",
	}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(idorIntent, RelYields, idorFinding); err != nil {
		t.Fatal(err)
	}
	var taskID int64
	if err := d.QueryRow(`SELECT id FROM tasks WHERE exploration_id=$1`, s.expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO findings(task_id,exploration_id,node_id,vulnclass,name,severity,summary,evidence,status,confidence)
VALUES($1,$2,$3,'idor','订单横向越权','high','订单接口横向越权读取他人敏感订单','HTTP 200 user2 order','confirmed','high')`, taskID, s.expID, idorFinding); err != nil {
		t.Fatal(err)
	}

	// 1) Capability gap on privilege goal MUST remain true!
	caps, err := s.GoalCapabilityProgress([]int64{goal})
	if err != nil {
		t.Fatal(err)
	}
	if !caps[goal].Gap || caps[goal].HighFindings != 0 || caps[goal].PeripheralHighFindings != 1 {
		t.Fatalf("high horizontal IDOR must NOT clear privilege goal gap: %+v", caps[goal])
	}

	// 2) ProveGoal for privilege goal MUST reject a non-escalating horizontal IDOR finding.
	if _, err := s.ProveGoal(goal, idorFinding, "尝试用横向订单 IDOR 证明拿权"); err == nil {
		t.Fatalf("horizontal IDOR finding must not prove a privilege/RCE goal")
	}

	// 3) Child intent derived from that horizontal IDOR must NOT receive +80 AncestryBonus.
	childIDOR, err := s.AddIntentGraph(map[string]any{
		"summary": "继续测试 /api/invoices/{id} 横向越权",
		"route":   "orders-idor",
		"goal_id": goal,
	}, 6, nil, "planner", []IntentEdge{{From: goal, Rel: RelSpawns}, {From: idorFinding, Rel: RelDerivedFrom}})
	if err != nil {
		t.Fatal(err)
	}
	sig, err := s.IntentDispatchSignals([]int64{childIDOR}, map[int64]string{childIDOR: "orders-idor"})
	if err != nil {
		t.Fatal(err)
	}
	if sig.AncestryBonus[childIDOR] > 10 {
		t.Fatalf("horizontal IDOR parent must be capped at <=10 ancestry bonus under open privilege gap, got %.1f", sig.AncestryBonus[childIDOR])
	}
}

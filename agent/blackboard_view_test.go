package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

// graph_overview 默认返回有界黑板视图：totals 与窗口分离，带 revision/events/routes；
// detail=true 才回到完整态势（related_tasks/edges_total 等字段）。
func TestBlackboardViewBoundedAndDetail(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	if _, err := ts.AddIntent(map[string]any{
		"summary":   "对 /search?q= 做报错注入",
		"risk_area": "sqli",
		"contract": map[string]any{
			"mechanism":  "sqli-error",
			"route":      "search-sqli",
			"produces":   []string{"db-error"},
			"acceptance": "出现数据库报错",
		},
	}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.AddNode(db.KindFact, map[string]any{"summary": "首页返回 nginx/1.24"}, 0, "confirmed", "work#1", nil); err != nil {
		t.Fatal(err)
	}

	var compact map[string]any
	if err := json.Unmarshal([]byte(callTool(t, tools.PlannerTools(), "graph_overview", `{}`)), &compact); err != nil {
		t.Fatalf("compact 不是 JSON: %v", err)
	}
	if _, ok := compact["blackboard"]; !ok {
		t.Fatalf("默认视图应带 blackboard 元数据: %+v", compact)
	}
	if _, ok := compact["totals"]; !ok {
		t.Fatalf("默认视图应带 totals: %+v", compact)
	}
	if _, ok := compact["routes"]; !ok {
		t.Fatalf("默认视图应带 routes: %+v", compact)
	}
	routes, _ := compact["routes"].([]any)
	foundRoute := false
	for _, raw := range routes {
		if r, ok := raw.(map[string]any); ok && r["route"] == "search-sqli" {
			foundRoute = true
		}
	}
	if !foundRoute {
		t.Fatalf("routes 应按 contract.route 聚合: %+v", compact["routes"])
	}
	if _, ok := compact["changes"]; !ok {
		t.Fatalf("默认视图应带 changes: %+v", compact)
	}
	if board, _ := compact["blackboard"].(map[string]any); board != nil {
		for _, legacy := range []string{"next_cursor", "node_revision", "legacy_node_cursor", "events"} {
			if _, ok := compact[legacy]; ok {
				t.Fatalf("旧节点游标 %s 不应再出现: %+v", legacy, compact)
			}
			if _, ok := board[legacy]; ok {
				t.Fatalf("旧节点游标 %s 不应再出现在 blackboard 元数据: %+v", legacy, board)
			}
		}
	}
	if _, ok := compact["folded_intents"]; ok {
		t.Fatal("有界视图不该带 folded_intents（完整态势才有）")
	}

	var detail map[string]any
	if err := json.Unmarshal([]byte(callTool(t, tools.PlannerTools(), "graph_overview", `{"detail":true}`)), &detail); err != nil {
		t.Fatalf("detail 不是 JSON: %v", err)
	}
	if _, ok := detail["related_tasks"]; !ok {
		t.Fatal("detail=true 应回到完整态势（缺 related_tasks）")
	}
	if _, ok := detail["folded_intents"]; !ok {
		// 没有折叠节点时该字段本来就不存在；用 edges_total 确认走的是完整分支。
		if _, ok := detail["edges_total"]; !ok {
			t.Fatal("detail=true 应回到完整态势（缺 edges_total）")
		}
	}
}

func TestBlackboardProjectionReadMetadata(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	base, err := ts.BlackboardVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const goalCount = 21
	for range goalCount {
		if _, err := ts.AddGoal(map[string]any{"text": "review observation"}, "test"); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := ts.BlackboardVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	firstChange := base
	firstChange.EventSeq++
	stale := base
	stale.Epoch = "previous"
	for _, tc := range []struct {
		name   string
		view   map[string]any
		cursor string
		goals  int
		state  string
	}{
		{"initial", tools.blackboardViewData(1), latest.Cursor(), 20, "truncated"},
		{"forward", tools.blackboardViewData(1, base.Cursor()), firstChange.Cursor(), 20, "truncated"},
		{"delta", tools.blackboardDeltaData(1, base.Cursor()), firstChange.Cursor(), goalCount, "complete"},
		{"resync", tools.blackboardDeltaData(1, stale.Cursor()), latest.Cursor(), 20, "truncated"},
		{"detail", tools.graphOverviewData(), latest.Cursor(), goalCount, "complete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.view["revision"] != latest.RevisionString() || tc.view["change_cursor"] != tc.cursor {
				t.Fatalf("revision=%v cursor=%v, want %s and %s", tc.view["revision"], tc.view["change_cursor"], latest.RevisionString(), tc.cursor)
			}
			if tc.name != "detail" {
				board, _ := tc.view["blackboard"].(map[string]any)
				if board["revision"] != tc.view["revision"] || tc.view["resync_required"] != (tc.name == "resync") {
					t.Fatalf("blackboard revision=%v resync_required=%v", board["revision"], tc.view["resync_required"])
				}
			}
			status, _ := tc.view["read_status"].(map[string]any)
			sections, _ := status["sections"].(map[string]db.ReadStatus)
			goals := sections["goals"]
			rows, _ := tc.view["goals"].([]map[string]any)
			if status["state"] != "complete" || goals.State != tc.state || goals.Total == nil || *goals.Total != goalCount ||
				len(rows) != tc.goals || goals.SampleCount != len(rows) {
				t.Fatalf("goals=%d read_status=%+v", len(rows), status)
			}
		})
	}
}

// Updates to an existing node must be visible through the revision change feed;
// the removed node-id cursor only saw newly created nodes.
func TestBlackboardViewEventCursor(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	var lastID int64
	for i := 0; i < 3; i++ {
		id, err := ts.AddNode(db.KindFact, map[string]any{"summary": "观察 " + string(rune('A'+i))}, 0, "confirmed", "work#1", nil)
		if err != nil {
			t.Fatal(err)
		}
		lastID = id
	}
	out := callTool(t, tools.PlannerTools(), "graph_overview", `{"limit":1}`)
	var first map[string]any
	if err := json.Unmarshal([]byte(out), &first); err != nil {
		t.Fatalf("graph_overview 不是 JSON: %v", err)
	}
	cursor, _ := first["change_cursor"].(string)
	if cursor == "" {
		t.Fatalf("缺 change_cursor: %s", out)
	}
	if err := ts.SetNodeState(lastID, "dismissed"); err != nil {
		t.Fatal(err)
	}
	second := callTool(t, tools.PlannerTools(), "graph_overview", `{"limit":10,"change_cursor":"`+cursor+`"}`)
	if !strings.Contains(second, `"operation":"update"`) {
		t.Fatalf("对旧节点的更新应出现在增量变更里: %s", second)
	}
}

func TestBlackboardPhase2ArchitecturalSlimming(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	healthyID, err := ts.AddNode(db.KindFact, map[string]any{"summary": "正常事实：端口 80 开放"}, 0, "confirmed", "work#1", nil)
	if err != nil {
		t.Fatal(err)
	}
	staleID, err := ts.AddNode(db.KindFact, map[string]any{"summary": "旧凭据已失效"}, 0, "confirmed", "work#1", nil)
	if err != nil {
		t.Fatal(err)
	}
	newerID, err := ts.AddNode(db.KindFact, map[string]any{"summary": "新凭据生效"}, 0, "confirmed", "work#1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(newerID, db.RelSupersedes, staleID); err != nil {
		t.Fatal(err)
	}

	view := tools.blackboardViewData(20)
	// Legacy wasted / noisy fields must not appear in default compact blackboard view.
	for _, banned := range []string{
		"deferred_parked_total", "dispatch_order", "strict_blocked_intents",
		"validation_open_intents", "validation_claimable_intents", "validation_running_intents",
		"waiting_intents", "blocked_open_intents", "drift", "exploration_focus", "frontier_budget", "route_scorecard",
	} {
		if _, ok := view[banned]; ok {
			t.Fatalf("compact blackboardViewData must omit noisy/wasted key %q: %+v", banned, view[banned])
		}
	}
	// Totals keeps intent state histogram without duplicating top-level counters.
	totals, _ := view["totals"].(map[string]any)
	if _, ok := totals["intents"]; !ok {
		t.Fatalf("totals.intents must be preserved: %+v", totals)
	}
	for _, dup := range []string{"facts", "findings", "confirmed_findings", "open_intents", "done_intents", "claimable"} {
		if _, ok := totals[dup]; ok {
			t.Fatalf("totals must not duplicate top-level counter %q: %+v", dup, totals)
		}
	}
	// Healthy rows must omit empty evidence_state; superseded rows must still carry it.
	facts, _ := view["recent_facts"].([]map[string]any)
	var sawHealthy, sawSuperseded bool
	for _, f := range facts {
		id, _ := f["id"].(int64)
		_, hasES := f["evidence_state"]
		if id == healthyID {
			sawHealthy = true
			if hasES {
				t.Fatalf("healthy fact #%d must omit empty evidence_state: %+v", healthyID, f)
			}
		}
		if id == staleID {
			sawSuperseded = true
			if !hasES {
				t.Fatalf("superseded fact #%d must retain evidence_state: %+v", staleID, f)
			}
		}
	}
	if !sawHealthy || !sawSuperseded {
		t.Fatalf("expected both healthy(%v) and superseded(%v) facts in recent_facts", sawHealthy, sawSuperseded)
	}
}

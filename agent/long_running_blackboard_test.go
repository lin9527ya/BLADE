package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func TestStrategicFrontierProjectionBudgetAndStructuredDigest(t *testing.T) {
	d := testDB(t)
	defer d.Close()

	task, err := d.CreateTaskWithOptions("frontier projection", "verify strategic frontier", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(task.ID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, task.ExplorationID)
	})
	st := d.Exploration(task.ExplorationID)
	as := d.Assets()
	aid, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: "https://frontier-proj.example.test", TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM assets WHERE id=$1`, aid) })

	// Add an unadvanced foothold + salient unconsumed fact on aid.
	fhID, err := st.AddLinkedNode(db.KindFoothold, map[string]any{
		"summary":    "shell access on frontier-proj",
		"access":     "ssh",
		"privilege":  "user",
		"evidence":   "id -> uid=1000",
		"confidence": db.ConfidenceHigh,
	}, 8, db.StateLootActive, "worker#1", []int64{aid}, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddFactGraph(map[string]any{
		"summary":    "sudoers allows nopasswd binary",
		"confidence": db.ConfidenceObserved,
		"evidence":   "sudo -l -> (root) NOPASSWD: /usr/bin/find",
		"polarity":   "positive",
		"enables":    []string{"privilege", "foothold"},
	}, "worker#1", []int64{aid}, 0, nil); err != nil {
		t.Fatal(err)
	}

	tools := NewToolSet(st, "planner")
	tools.SetAssetStore(as, as.Companies())
	tools.SetTaskID(task.ID)

	// 1. Full overview must surface unadvanced_chains & asset_frontier.
	full := tools.graphOverviewData()
	chains, ok := full["unadvanced_chains"].([]map[string]any)
	if !ok || len(chains) == 0 || chains[0]["loot_id"] != fhID {
		t.Fatalf("expected unadvanced_chains containing foothold #%d in full overview, got %+v", fhID, full["unadvanced_chains"])
	}
	frontier, ok := full["asset_frontier"].([]db.AssetFrontierRow)
	if !ok || len(frontier) == 0 || frontier[0].AssetID != aid {
		t.Fatalf("expected asset_frontier containing asset #%d in full overview, got %+v", aid, full["asset_frontier"])
	}

	// 2. diffFullReconcileView must prune unchanged unadvanced_chains & asset_frontier on identical next round.
	p := &Planner{}
	_, _ = p.diffFullReconcileView(full)
	pruned, unchanged := p.diffFullReconcileView(full)
	if _, exists := pruned["unadvanced_chains"]; exists {
		t.Fatalf("expected unchanged unadvanced_chains pruned on second identical round, unchanged=%v", unchanged)
	}
	if _, exists := pruned["asset_frontier"]; exists {
		t.Fatalf("expected unchanged asset_frontier pruned on second identical round, unchanged=%v", unchanged)
	}

	// 3. Projection budget trimming must protect unadvanced_chains & asset_frontier and trim recent_done_intents before cold_digests.
	bigText := string(make([]byte, 800))
	for i := range bigText {
		_ = i
	}
	big := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	view := map[string]any{
		"unadvanced_chains": chains,
		"asset_frontier":    frontier,
		"recent_done_intents": []map[string]any{
			{"id": 1, "summary": big}, {"id": 2, "summary": big},
			{"id": 3, "summary": big}, {"id": 4, "summary": big},
			{"id": 5, "summary": big}, {"id": 6, "summary": big},
		},
		"cold_digests": []map[string]any{
			{"id": 10, "body": big}, {"id": 11, "body": big},
			{"id": 12, "body": big}, {"id": 13, "body": big},
		},
	}
	applyProjectionBudgetWith(view, 1200)
	if _, ok := view["unadvanced_chains"]; !ok {
		t.Fatal("budget trimmer must never drop unadvanced_chains")
	}
	if _, ok := view["asset_frontier"]; !ok {
		t.Fatal("budget trimmer must never drop asset_frontier")
	}
	if trimmed, _ := view["budget_trimmed"].(map[string]int); trimmed["recent_done_intents"] == 0 {
		t.Fatalf("expected recent_done_intents to be trimmed first, got trimmed=%v", trimmed)
	}

	// 4. Structured digestPayload must capture asset_ids, enables, and counts.
	rawFact1, _ := json.Marshal(map[string]any{"summary": "f1", "polarity": "negative", "asset_ids": []int64{aid}, "enables": []string{"surface"}})
	rawFact2, _ := json.Marshal(map[string]any{"summary": "f2", "polarity": "positive", "asset_ids": []int64{aid}, "enables": []string{"access"}})
	rawIntent, _ := json.Marshal(map[string]any{"summary": "i1", "asset_ids": []int64{aid}})
	nodeByID := map[int64]*db.Node{
		1: {ID: 1, Kind: db.KindFact, Payload: rawFact1},
		2: {ID: 2, Kind: db.KindFact, Payload: rawFact2},
		3: {ID: 3, Kind: db.KindIntent, Payload: rawIntent},
	}
	dp := digestPayload("compressed summary", block{Members: []int64{1, 2, 3}, Anchors: []int64{99}}, nodeByID, 1, "sig1")
	if dp["facts_count"] != 2 || dp["intents_count"] != 1 || dp["dead_end_count"] != 1 {
		t.Fatalf("unexpected structured digest counts: %+v", dp)
	}
	aids, _ := dp["asset_ids"].([]int64)
	ens, _ := dp["enables"].([]string)
	if len(aids) != 1 || aids[0] != aid || len(ens) != 2 {
		t.Fatalf("unexpected structured digest metadata: asset_ids=%v enables=%v", aids, ens)
	}
}

func TestWorkerOverviewIsolatesSystemAdvisoriesAndPreservesKVEpoch(t *testing.T) {
	d := testDB(t)
	defer d.Close()

	task, err := d.CreateTaskWithOptions("worker kv epoch", "verify worker prefix stability", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(task.ID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, task.ExplorationID)
	})
	st := d.Exploration(task.ExplorationID)

	// Add one human strategic hint first.
	humanID, _, err := st.AddSystemHint(db.SystemHintSpec{
		Source: db.HintSourceHuman,
		Text:   "优先测试管理员审批流",
	})
	if err != nil || humanID <= 0 {
		t.Fatalf("AddSystemHint(human) failed: id=%d err=%v", humanID, err)
	}
	epochBefore := workerOverviewEpoch(st, false)

	// Emit platform system advisories (stagnation / knowledge_source / midrun_check).
	for _, spec := range []db.SystemHintSpec{
		{Source: db.HintSourceStagnation, Text: "【停滞分叉建议】意图 #1 重复", DedupKey: "stag:1", TTL: 30 * time.Minute},
		{Source: db.HintSourceKnowledge, Text: "【跨身份差分指针】GET /api/admin", DedupKey: "ks:diff:1", TTL: 30 * time.Minute},
		{Source: db.HintSourceMidRunCheck, Text: "【运行中意图抽检建议】请调 get_worker_output", DedupKey: "midrun:1", TTL: 15 * time.Minute},
	} {
		if _, _, err := st.AddSystemHint(spec); err != nil {
			t.Fatalf("AddSystemHint(%s) failed: %v", spec.Source, err)
		}
	}

	// 1. Worker KV-cache epoch MUST remain identical after system advisory writes.
	epochAfterSys := workerOverviewEpoch(st, false)
	if epochAfterSys != epochBefore {
		t.Fatalf("system advisories busted workerOverviewEpoch: before=%s after=%s", epochBefore, epochAfterSys)
	}

	// 2. workerSituationData MUST contain only human hints and NEVER planner-only system_advisories.
	workerTools := NewToolSet(st, "work#1")
	workerTools.SetTaskID(task.ID)
	wView := workerTools.graphOverviewDataForWorker()
	if _, leaked := wView["system_advisories"]; leaked {
		t.Fatalf("workerSituationData leaked planner-only system_advisories: %+v", wView["system_advisories"])
	}
	hints, _ := wView["hints"].([]map[string]any)
	if len(hints) != 1 || hints[0]["id"] != humanID {
		t.Fatalf("expected worker hints to contain only human hint #%d, got %+v", humanID, wView["hints"])
	}

	// 3. Adding a new human strategic hint MUST update workerOverviewEpoch.
	if _, _, err := st.AddSystemHint(db.SystemHintSpec{
		Source: db.HintSourceHuman,
		Text:   "补充重点关注支付回调",
	}); err != nil {
		t.Fatal(err)
	}
	epochAfterHuman := workerOverviewEpoch(st, false)
	if epochAfterHuman == epochBefore {
		t.Fatal("adding a human strategic hint must advance workerOverviewEpoch")
	}
}

func TestDeltaProjectionSurfacesNewSystemAdvisoriesWithoutFullHintBloat(t *testing.T) {
	d := testDB(t)
	defer d.Close()

	task, err := d.CreateTaskWithOptions("delta system advisories", "verify delta advisory visibility", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(task.ID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, task.ExplorationID)
	})
	st := d.Exploration(task.ExplorationID)

	// Capture baseline cursor before system advisories arrive.
	plannerTools := NewToolSet(st, "planner")
	plannerTools.SetTaskID(task.ID)
	baseline := plannerTools.blackboardViewData(20)
	cursor, _ := baseline["change_cursor"].(string)
	if cursor == "" {
		t.Fatalf("expected non-empty baseline change_cursor, got %+v", baseline)
	}

	// Emit one active stagnation advisory and one already-expired advisory.
	stagID, _, err := st.AddSystemHint(db.SystemHintSpec{
		Source:   db.HintSourceStagnation,
		Text:     "【停滞分叉建议】意图 #9 连续重复，建议开辟新方向",
		DedupKey: "delta:stag:9",
		TTL:      30 * time.Minute,
	})
	if err != nil || stagID <= 0 {
		t.Fatalf("AddSystemHint(stagnation) failed: id=%d err=%v", stagID, err)
	}
	ksID, _, err := st.AddSystemHint(db.SystemHintSpec{
		Source:   db.HintSourceKnowledge,
		Text:     "【跨身份差分指针】GET /api/v1/export 身份差分显著",
		DedupKey: "delta:ks:export",
		TTL:      30 * time.Minute,
	})
	if err != nil || ksID <= 0 {
		t.Fatalf("AddSystemHint(knowledge) failed: id=%d err=%v", ksID, err)
	}
	expiredID, _, err := st.AddSystemHint(db.SystemHintSpec{
		Source:   db.HintSourceMidRunCheck,
		Text:     "expired advisory",
		DedupKey: "delta:expired:1",
		TTL:      time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET payload = jsonb_set(payload, '{expires_at}', to_jsonb($2::text)) WHERE id=$1`,
		expiredID, time.Now().UTC().Add(-5*time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	// Next Delta projection must surface the 2 unexpired system advisories via
	// delta_system_advisories without leaking full-only hints/system_advisories keys.
	delta := plannerTools.blackboardDeltaData(20, cursor)
	if resync, _ := delta["resync_required"].(bool); resync {
		t.Fatalf("expected incremental delta without resync, got %+v", delta)
	}
	for _, fullOnly := range []string{"hints", "pending_hints", "system_advisories"} {
		if _, exists := delta[fullOnly]; exists {
			t.Fatalf("delta view must not leak full-only key %q", fullOnly)
		}
	}
	advs, ok := delta["delta_system_advisories"].([]map[string]any)
	if !ok || len(advs) != 2 {
		t.Fatalf("expected 2 unexpired delta_system_advisories (stagnation + ks), got %+v", delta["delta_system_advisories"])
	}
	seen := map[int64]bool{}
	for _, row := range advs {
		if id, ok := row["id"].(int64); ok {
			seen[id] = true
		}
	}
	if !seen[stagID] || !seen[ksID] || seen[expiredID] {
		t.Fatalf("unexpected delta_system_advisories IDs: want {%d,%d} excluding %d, got %+v", stagID, ksID, expiredID, advs)
	}
}

func TestWorkerBudgetBlockAdvertisesSaveCheckpointOnlyWorkerTools(t *testing.T) {
	if !strings.Contains(workerProjectionBudgetBlock, "save_checkpoint") {
		t.Fatal("workerProjectionBudgetBlock must advertise save_checkpoint for long-horizon worker intents")
	}
	if !strings.Contains(workerProjectionBudgetBlock, "add_hypothesis") {
		t.Fatal("workerProjectionBudgetBlock must advertise add_hypothesis")
	}
	for _, plannerOnly := range []string{"list_facts", "expand_digest", "graph_overview"} {
		if strings.Contains(workerProjectionBudgetBlock, plannerOnly) {
			t.Fatalf("workerProjectionBudgetBlock must not reference planner-only tool %q", plannerOnly)
		}
	}
}

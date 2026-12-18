package db

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// TestPlaybookTaskCandidatesAllCardsAndAssets：任务级匹配不再只取两三张卡；
// limit<=0 返回全部命中，并给出每张卡命中的具体资产 id 与主资产标签。
func TestPlaybookTaskCandidatesAllCardsAndAssets(t *testing.T) {
	_, as, taskID := playbookFixture(t)
	addPlaybookService(t, as, taskID, "https://www.matrix-test.example/", []string{"WordPress", "PHP"}, "-all-321", "Example")
	fp := PlaybookFingerprint{Technologies: []string{"wordpress", "php"}, FaviconMMH3: "-all-321", ServiceName: "https", Port: 443}
	want := map[int64]bool{}
	for i := 0; i < 5; i++ {
		p, _, err := as.UpsertPlaybook(Playbook{
			Fingerprint: fp, TechniqueKey: fmt.Sprintf("test-playbook-all-%d", i),
			Title: fmt.Sprintf("test-playbook-all-%d", i), Steps: "steps", Confidence: ConfidenceHigh,
		})
		if err != nil {
			t.Fatal(err)
		}
		want[p.ID] = true
	}
	matches, err := as.MatchPlaybooksForTask(taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) < 5 {
		t.Fatalf("limit=0 应返回全部命中卡片（至少 5 张），实际 %d 张: %+v", len(matches), matches)
	}
	seen := map[int64]bool{}
	for _, m := range matches {
		if want[m.ID] {
			seen[m.ID] = true
		}
	}
	for id := range want {
		if !seen[id] {
			t.Fatalf("命中卡片 #%d 被截断：%+v", id, matches)
		}
	}
	if limited, err := as.MatchPlaybooksForTask(taskID, 2); err != nil || len(limited) != 2 {
		t.Fatalf("limit=2 仍应只截两张：%d %v", len(limited), err)
	}
	cands, err := as.MatchPlaybooksForTaskCandidates(taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range cands {
		if !want[c.ID] {
			continue
		}
		found = true
		if len(c.AssetIDs) != 1 || c.PrimaryAsset == "" || !strings.Contains(c.PrimaryAsset, "matrix-test.example") {
			t.Fatalf("候选缺少资产锚点：%+v", c)
		}
	}
	if !found {
		t.Fatalf("候选未包含目标卡片：%+v", cands)
	}
}

// TestEnsurePlaybookValidationIntentDedup：同一 (exploration, playbook_id) 原子去重，
// 重复调用不新建；锚点资产与起点派生边写入一次。
func TestEnsurePlaybookValidationIntentDedup(t *testing.T) {
	d, taskID, expID := coverageMatrixFixture(t)
	as := d.Assets()
	aid, err := as.UpsertHTTPService(UpsertHTTPServiceReq{
		URL: "https://www.matrix-test.example/", Technologies: []string{"wordpress"}, TaskID: taskID,
	})
	if err != nil {
		t.Fatal(err)
	}
	st := d.Exploration(expID)
	payload := map[string]any{
		"summary": "按命中打法快速验证", "intent_kind": IntentKindPlaybookValidation,
		"playbook_id": 12345, "asset_ids": []int64{aid},
	}
	id, created, err := st.EnsurePlaybookValidationIntent(12345, payload, 8, []int64{aid}, "playbook_auto")
	if err != nil || !created || id <= 0 {
		t.Fatalf("first ensure: id=%d created=%v err=%v", id, created, err)
	}
	id2, created2, err := st.EnsurePlaybookValidationIntent(12345, payload, 8, []int64{aid}, "playbook_auto")
	if err != nil || created2 || id2 != id {
		t.Fatalf("second ensure should dedupe: id=%d created=%v err=%v", id2, created2, err)
	}
	var count int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND payload->>'intent_kind'=$2`, expID, IntentKindPlaybookValidation).Scan(&count); err != nil || count != 1 {
		t.Fatalf("validation intent count=%d err=%v", count, err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM exploration_anchors WHERE node_id=$1 AND asset_id=$2`, id, aid).Scan(&count); err != nil || count != 1 {
		t.Fatalf("anchor count=%d err=%v", count, err)
	}
	nodes, err := st.NodesByIDs([]int64{id})
	if err != nil || len(nodes) != 1 {
		t.Fatalf("load intent: %+v %v", nodes, err)
	}
	var p map[string]any
	if err := json.Unmarshal(nodes[0].Payload, &p); err != nil || p["intent_kind"] != IntentKindPlaybookValidation {
		t.Fatalf("payload: %s err=%v", nodes[0].Payload, err)
	}
}

// TestCountLiveUnlinkedDeclaredIgnoresAutoPlaybookValidation：自动打法的验证意图
// 不占用 Planner 的无目标探索配额（只统计模型/人手动声明的无目标意图）。
func TestCountLiveUnlinkedDeclaredIgnoresAutoPlaybookValidation(t *testing.T) {
	d, _, expID := coverageMatrixFixture(t)
	st := d.Exploration(expID)
	if _, err := st.AddIntent(map[string]any{"summary": "manual exploration", "goal_unlinked_reason": "exploration"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.EnsurePlaybookValidationIntent(77777, map[string]any{
		"summary": "auto probe", "intent_kind": IntentKindPlaybookValidation, "playbook_id": 77777,
		"goal_unlinked_reason": "playbook_validation",
	}, 8, nil, "playbook_auto"); err != nil {
		t.Fatal(err)
	}
	if n, err := st.CountLiveUnlinkedDeclared(); err != nil || n != 1 {
		t.Fatalf("CountLiveUnlinkedDeclared=%d err=%v, want 1 (auto validation must not consume quota)", n, err)
	}
}

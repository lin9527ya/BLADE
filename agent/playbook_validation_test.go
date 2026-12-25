package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func autoPlaybookFixture(t *testing.T, domain, tech string) (*db.DB, *db.AssetStore, int64, *db.ExplorationStore, int64, []int64) {
	t.Helper()
	d := testDB(t)
	as := d.Assets()
	task, err := d.CreateTaskWithOptions("playbook auto trigger", "auto verify", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	taskID, expID := task.ID, task.ExplorationID
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM attack_playbooks WHERE title LIKE 'test-playbook-auto%'`)
		_, _ = d.Exec(`DELETE FROM assets WHERE domain LIKE $1 OR url LIKE $1`, "%"+domain+"%")
		_ = d.DeleteTask(taskID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
		d.Close()
	})
	if _, err := as.AddAgentScope(taskID, "root_domain", domain, "test scope", "agent"); err != nil {
		t.Fatal(err)
	}
	aid, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL: "https://www." + domain + "/", Technologies: []string{tech, "PHP"},
		FaviconMMH3: "-auto-4242", PageTitle: "Auto Fixture", TaskID: taskID,
	})
	if err != nil {
		t.Fatal(err)
	}
	fp := db.PlaybookFingerprint{Technologies: []string{tech, "php"}, FaviconMMH3: "-auto-4242", ServiceName: "https", Port: 443}
	var cards []int64
	for i := 0; i < 5; i++ {
		p, _, err := as.UpsertPlaybook(db.Playbook{
			Fingerprint: fp, TechniqueKey: fmt.Sprintf("auto-tech-%s-%d", tech, i),
			Title:    fmt.Sprintf("test-playbook-auto %s #%d", tech, i),
			Steps:    fmt.Sprintf("## 步骤\n唯一验证路径 %s-%d\n终止证明 success", tech, i),
			Evidence: "curl / -> 200", Confidence: db.ConfidenceHigh,
		})
		if err != nil {
			t.Fatal(err)
		}
		cards = append(cards, p.ID)
	}
	return d, as, taskID, d.Exploration(expID), aid, cards
}

// TestSeedPlaybookValidationIntentsAllCards：指纹命中多少张卡就自动创建多少条验证
// 意图（不只前 2 张），重复调用按 (task, playbook) 去重；payload 带具体卡片/资产锚点
// 与反馈要求；定向 brief 加载对应卡片完整步骤并要求 record_playbook_feedback。
func TestSeedPlaybookValidationIntentsAllCards(t *testing.T) {
	_, as, taskID, st, aid, cards := autoPlaybookFixture(t, "pb-auto-seed.example", "pbookautoseed")
	ts := NewToolSet(st, "planner")
	ts.SetAssetStore(as, as.Companies())
	ts.SetTaskID(taskID)

	// 常驻索引不再固定只吐 2 张卡：5 张命中卡都应出现在索引里。
	lines := ts.playbookLines()
	joined := strings.Join(lines, "\n")
	if len(lines) < 5 {
		t.Fatalf("命中 5 张卡但索引只有 %d 行：\n%s", len(lines), joined)
	}
	for _, id := range cards {
		if !strings.Contains(joined, fmt.Sprintf("[打法 #%d]", id)) {
			t.Fatalf("索引漏掉卡片 #%d：\n%s", id, joined)
		}
	}

	seeded, err := SeedPlaybookValidationIntents(st, as, taskID)
	if err != nil {
		t.Fatal(err)
	}
	created := map[int64]bool{}
	for _, s := range seeded {
		if s.Created {
			created[s.PlaybookID] = true
		}
	}
	if len(seeded) < 5 || len(created) < 5 {
		t.Fatalf("应自动为全部 5 张命中卡创建验证意图：seeded=%+v created=%d", seeded, len(created))
	}
	for _, id := range cards {
		if !created[id] {
			t.Fatalf("卡片 #%d 没有自动验证意图: %+v", id, seeded)
		}
	}

	nodes, err := st.ListByKind(db.KindIntent, 50)
	if err != nil {
		t.Fatal(err)
	}
	var validationNodes []*db.Node
	for _, n := range nodes {
		var p struct {
			IntentKind string  `json:"intent_kind"`
			PlaybookID int64   `json:"playbook_id"`
			AssetIDs   []int64 `json:"asset_ids"`
		}
		if json.Unmarshal(n.Payload, &p) == nil && p.IntentKind == db.IntentKindPlaybookValidation {
			validationNodes = append(validationNodes, n)
			if p.PlaybookID <= 0 || len(p.AssetIDs) != 1 || p.AssetIDs[0] != aid {
				t.Fatalf("验证意图 payload 缺少卡片/资产锚点: %s", n.Payload)
			}
			if !strings.Contains(string(n.Payload), "record_playbook_feedback") {
				t.Fatalf("验证意图没有要求回报反馈: %s", n.Payload)
			}
		}
	}
	if len(validationNodes) != 5 {
		t.Fatalf("validation intents=%d, want 5", len(validationNodes))
	}
	// 再次调用不应重复创建。
	again, err := SeedPlaybookValidationIntents(st, as, taskID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range again {
		if s.Created {
			t.Fatalf("重复调用不应再创建：%+v", s)
		}
	}
	after, _ := st.ListByKind(db.KindIntent, 100)
	validationCount := 0
	for _, n := range after {
		var p struct {
			IntentKind string `json:"intent_kind"`
		}
		if json.Unmarshal(n.Payload, &p) == nil && p.IntentKind == db.IntentKindPlaybookValidation {
			validationCount++
		}
	}
	if validationCount != 5 {
		t.Fatalf("after second seed validation intents=%d, want 5", validationCount)
	}

	// 定向 brief：取 auto 意图节点，应加载该 card 的步骤并强制反馈 id。
	var target *db.Node
	for _, n := range validationNodes {
		var p struct {
			PlaybookID int64 `json:"playbook_id"`
		}
		_ = json.Unmarshal(n.Payload, &p)
		if p.PlaybookID == cards[0] {
			target = n
			break
		}
	}
	if target == nil {
		t.Fatal("missing validation node for first card")
	}
	brief := ts.playbookBriefForIntent(target)
	for _, want := range []string{
		"命中打法自动验证", fmt.Sprintf("record_playbook_feedback(playbook_id=%d", cards[0]),
		"唯一验证路径 pbookautoseed-0", "先确认确实是同一族",
	} {
		if !strings.Contains(brief, want) {
			t.Fatalf("targeted brief missing %q:\n%s", want, brief)
		}
	}

	// 普通意图：索引列出全部命中卡（不只是 Top 1），并给出最强卡步骤。
	plainID, err := st.AddIntent(map[string]any{"summary": "普通意图", "asset_ids": []int64{aid}}, 5, []int64{aid}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	plainNodes, _ := st.NodesByIDs([]int64{plainID})
	plain := ts.playbookBriefForIntent(plainNodes[0])
	for _, want := range []string{"同族打法索引", "record_playbook_feedback", "唯一验证路径"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("ordinary brief missing %q:\n%s", want, plain)
		}
	}
	for _, id := range cards {
		if !strings.Contains(plain, fmt.Sprintf("[打法 #%d]", id)) {
			t.Fatalf("ordinary brief index missing card #%d:\n%s", id, plain)
		}
	}

	// 反馈成功会计入本轮写回数，避免自动验证意图只回报反馈被判 no_output。
	fb := ts.recordPlaybookFeedback()
	if out, isErr := callPlaybookTool(t, fb, map[string]any{
		"playbook_id": cards[0], "outcome": "worked", "note": "自动验证成功",
	}); isErr {
		t.Fatalf("record_playbook_feedback failed: %s", out)
	}
	if w := ts.Writes(); w.PlaybookFeedback != 1 || w.Total() <= 0 {
		t.Fatalf("playbook feedback not counted as write: %+v", w)
	}
}

// TestInsertAssetsAutoSeedsValidation：worker 用 insert_assets 确认新指纹后立即
// 自动创建命中打法验证意图并唤醒 worker 调度（不等 Planner/模型想起来）。
func TestInsertAssetsAutoSeedsValidation(t *testing.T) {
	domain := "pb-auto-insert.example"
	d := testDB(t)
	as := d.Assets()
	task, err := d.CreateTaskWithOptions("playbook auto insert", "auto insert", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM attack_playbooks WHERE title LIKE 'test-playbook-auto%'`)
		_, _ = d.Exec(`DELETE FROM assets WHERE domain LIKE $1 OR url LIKE $1`, "%"+domain+"%")
		_ = d.DeleteTask(task.ID)
		d.Close()
	})
	if _, err := as.AddAgentScope(task.ID, "root_domain", domain, "test scope", "agent"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := as.UpsertPlaybook(db.Playbook{
		Fingerprint:  db.PlaybookFingerprint{Technologies: []string{"pbookautoinsert", "php"}, FaviconMMH3: "-auto-insert"},
		TechniqueKey: "auto-insert-card", Title: "test-playbook-auto insert", Steps: "## 验证\n唯一验证路径 pbookautoinsert", Confidence: db.ConfidenceHigh,
	}); err != nil {
		t.Fatal(err)
	}
	taskID := task.ID
	st := d.Exploration(task.ExplorationID)
	ts := NewToolSet(st, "worker")
	ts.SetAssetStore(as, as.Companies())
	ts.SetTaskID(taskID)
	woken := 0
	ts.SetNotifyWorkers(func() { woken++ })
	tool := ts.insertAssets()
	payload, _ := json.Marshal(map[string]any{"assets": []any{map[string]any{
		"type": "service", "url": "https://www." + domain + "/",
		"technologies": []string{"pbookautoinsert", "PHP"}, "favicon_mmh3": "-auto-insert",
	}}})
	if res, err := tool.Call(context.Background(), payload, nil); err != nil || res.IsError {
		t.Fatalf("insert_assets: %v %v", res, err)
	}
	if woken == 0 {
		t.Fatal("insert_assets 确认指纹后没有唤醒 worker 调度")
	}
	nodes, _ := st.ListByKind(db.KindIntent, 20)
	found := false
	for _, n := range nodes {
		var p struct {
			IntentKind string `json:"intent_kind"`
			PlaybookID int64  `json:"playbook_id"`
		}
		if json.Unmarshal(n.Payload, &p) == nil && p.IntentKind == db.IntentKindPlaybookValidation && p.PlaybookID > 0 {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("insert_assets 后没有自动生成打法验证意图：%+v", nodes)
	}
}

// TestSeedPlaybookValidationIntentsRejectsMismatchAndLowConfidence：真实误配回归。
// 目标只有 IIS/ASP.NET 时，nopCommerce/F5/reCAPTCHA 卡片绝不自动建验证意图；
// 低置信卡片即使指纹严格命中也不自动抢占槽位；高置信同产品卡片仍正常触发。
func TestSeedPlaybookValidationIntentsRejectsMismatchAndLowConfidence(t *testing.T) {
	domain := "pb-mismatch.example"
	d := testDB(t)
	as := d.Assets()
	task, err := d.CreateTaskWithOptions("playbook strict mismatch", "auto verify", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM attack_playbooks WHERE title LIKE 'test-playbook-auto%'`)
		_, _ = d.Exec(`DELETE FROM assets WHERE domain LIKE $1 OR url LIKE $1`, "%"+domain+"%")
		_ = d.DeleteTask(task.ID)
		d.Close()
	})
	if _, err := as.AddAgentScope(task.ID, "root_domain", domain, "test scope", "agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL: "https://iis." + domain + "/", Technologies: []string{"IIS 10", "ASP.NET"},
		PageTitle: "IIS Windows Server", TaskID: task.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL: "https://shop." + domain + "/", Technologies: []string{"Magento", "IIS 10"}, TaskID: task.ID,
	}); err != nil {
		t.Fatal(err)
	}
	mk := func(title string, techs []string, confidence string) int64 {
		p, _, err := as.UpsertPlaybook(db.Playbook{
			Fingerprint:  db.PlaybookFingerprint{Technologies: techs, ServiceName: "https", Port: 443},
			TechniqueKey: "strict-" + title, Title: "test-playbook-auto " + title,
			Steps: "## 验证\nstep", Evidence: "curl / -> 200", Confidence: confidence,
		})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	badIDs := map[int64]bool{
		mk("nopcommerce", []string{"nopcommerce", "asp.net"}, db.ConfidenceHigh):  true,
		mk("f5", []string{"f5 big-ip asm", "iis"}, db.ConfidenceHigh):             true,
		mk("recaptcha", []string{"recaptcha", "iis", "https"}, db.ConfidenceHigh): true,
	}
	lowID := mk("low-magento", []string{"magento", "iis"}, db.ConfidenceLow)
	highID := mk("high-magento", []string{"magento", "iis"}, db.ConfidenceHigh)

	seeded, err := SeedPlaybookValidationIntents(d.Exploration(task.ExplorationID), as, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	created := map[int64]int{}
	for _, s := range seeded {
		if s.Created {
			created[s.PlaybookID]++
		}
		if badIDs[s.PlaybookID] {
			t.Fatalf("IIS/ASP.NET 目标误创建错误卡片验证意图：%+v", s)
		}
		if s.PlaybookID == lowID {
			t.Fatalf("低置信卡片不应自动抢占验证槽位：%+v", s)
		}
	}
	if created[highID] != 1 || len(created) != 1 {
		t.Fatalf("只应自动触发高置信同产品卡片 #%d：created=%v seeded=%+v", highID, created, seeded)
	}
}

// TestSeedPlaybookValidationIntentsRespectsGlobalSwitch：全局开关关闭时不再自动
// 创建验证意图（含重复调用），但已有资产/卡片仍可手动 lookup。
func TestSeedPlaybookValidationIntentsRespectsGlobalSwitch(t *testing.T) {
	_, as, taskID, st, _, _ := autoPlaybookFixture(t, "pb-switch-off.example", "pbookswitchoff")
	prev := PlaybookAutoValidationEnabled
	PlaybookAutoValidationEnabled = func() bool { return false }
	t.Cleanup(func() { PlaybookAutoValidationEnabled = prev })
	seeded, err := SeedPlaybookValidationIntents(st, as, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(seeded) != 0 {
		t.Fatalf("关闭开关后不应自动创建验证意图：%+v", seeded)
	}
	states, err := st.PlaybookValidationIntentStates()
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 0 {
		t.Fatalf("关闭开关后不应有验证意图节点：%+v", states)
	}
}

// TestSeedPlaybookValidationIntentsPerTaskCap：同指纹命中大量卡片时，每任务默认只
// 自动派发有上限的高分匹配卡，避免验证意图洪泛辅助队列；重复调用仍去重。
func TestSeedPlaybookValidationIntentsPerTaskCap(t *testing.T) {
	t.Setenv(playbookAutoValidationMaxPerTaskEnv, "2")
	_, as, taskID, st, _, _ := autoPlaybookFixture(t, "pb-auto-cap.example", "pbookautocap")
	seeded, err := SeedPlaybookValidationIntents(st, as, taskID)
	if err != nil {
		t.Fatal(err)
	}
	created := 0
	for _, s := range seeded {
		if s.Created {
			created++
		}
	}
	if created != 2 || len(seeded) != 2 {
		t.Fatalf("per-task cap should create 2 high-score cards, got seeded=%+v", seeded)
	}
	again, err := SeedPlaybookValidationIntents(st, as, taskID)
	if err != nil || len(again) != 0 {
		t.Fatalf("cap reached should not seed more: again=%+v err=%v", again, err)
	}
	if states, err := st.PlaybookValidationIntentStates(); err != nil || states["open"] != 2 {
		t.Fatalf("validation states=%v err=%v", states, err)
	}
}

// TestSeedPlaybookValidationIntentsSkipsSelfAuthoredCards：本任务刚沉淀出的打法/技巧
// 卡片（source_task_id == 当前 taskID）不得再回灌给本任务自动重测；来自其他任务的同指纹
// 卡片仍正常自动播种。
func TestSeedPlaybookValidationIntentsSkipsSelfAuthoredCards(t *testing.T) {
	d := testDB(t)
	as := d.Assets()
	task, err := d.CreateTaskWithOptions("playbook self-echo guard", "skip self authored cards", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	taskID, expID := task.ID, task.ExplorationID
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM attack_playbooks WHERE title LIKE 'test-playbook-selfecho%'`)
		_, _ = d.Exec(`DELETE FROM assets WHERE domain LIKE '%pb-selfecho.example%' OR url LIKE '%pb-selfecho.example%'`)
		_ = d.DeleteTask(taskID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
		d.Close()
	})
	if _, err := as.AddAgentScope(taskID, "root_domain", "pb-selfecho.example", "test scope", "agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL: "https://www.pb-selfecho.example/", Technologies: []string{"Flask", "selfechotech"},
		FaviconMMH3: "-selfecho-99", PageTitle: "SelfEcho Fixture", TaskID: taskID,
	}); err != nil {
		t.Fatal(err)
	}
	fp := db.PlaybookFingerprint{Technologies: []string{"flask", "selfechotech"}, FaviconMMH3: "-selfecho-99", ServiceName: "https", Port: 443}
	selfCard, _, err := as.UpsertPlaybook(db.Playbook{
		Fingerprint: fp, TechniqueKey: "selfecho-same-task-card",
		Title: "test-playbook-selfecho same-task", Steps: "step 1", Evidence: "ev 1",
		Confidence: db.ConfidenceHigh, SourceTaskID: fmt.Sprint(taskID),
	})
	if err != nil {
		t.Fatal(err)
	}
	otherCard, _, err := as.UpsertPlaybook(db.Playbook{
		Fingerprint: fp, TechniqueKey: "selfecho-other-task-card",
		Title: "test-playbook-selfecho other-task", Steps: "step 2", Evidence: "ev 2",
		Confidence: db.ConfidenceHigh, SourceTaskID: fmt.Sprint(taskID + 99999),
	})
	if err != nil {
		t.Fatal(err)
	}

	st := d.Exploration(expID)
	seeded, err := SeedPlaybookValidationIntents(st, as, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(seeded) != 1 || seeded[0].PlaybookID != otherCard.ID || !seeded[0].Created {
		t.Fatalf("expected only other-task card #%d to seed (skipping self card #%d), got %+v", otherCard.ID, selfCard.ID, seeded)
	}
}

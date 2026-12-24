package db

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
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

// TestStrictPlaybookMatchRejectsPlatformOnlyMiss：真实误配回归——目标资产只有
// IIS 10 + ASP.NET（https:443），绝不能命中需要 nopCommerce / F5 BIG-IP ASM /
// reCAPTCHA 等鉴别性技术的卡片；同产品卡片和版本/别名归一仍要命中。
func TestStrictPlaybookMatchRejectsPlatformOnlyMiss(t *testing.T) {
	target := PlaybookFingerprint{
		Technologies: []string{"IIS 10", "ASP.NET"}, ServiceName: "https", Port: 443,
	}
	for _, tc := range []struct {
		name string
		card PlaybookFingerprint
		want bool
	}{
		{"nopcommerce", PlaybookFingerprint{Technologies: []string{"nopcommerce", "asp.net"}, ServiceName: "https", Port: 443}, false},
		{"f5", PlaybookFingerprint{Technologies: []string{"f5 big-ip asm", "iis"}}, false},
		{"recaptcha", PlaybookFingerprint{Technologies: []string{"recaptcha", "iis", "https"}}, false},
		{"generic-only", PlaybookFingerprint{Technologies: []string{"iis", "asp.net", "https"}}, false},
		{"service-title-only", PlaybookFingerprint{Technologies: []string{"https"}, ServiceName: "https", Port: 443, PageTitle: "IIS Windows Server"}, false},
		{"iis-alias", PlaybookFingerprint{Technologies: []string{"Microsoft-IIS/10.0"}}, false},
	} {
		if got := StrictPlaybookMatch(tc.card, target); got != tc.want {
			t.Fatalf("%s: StrictPlaybookMatch = %v, want %v", tc.name, got, tc.want)
		}
	}
	// 同产品（nopCommerce）即使卡片带版本号且目标只有别名小写，也必须命中。
	nopTarget := PlaybookFingerprint{Technologies: []string{"nopCommerce 4.70", "IIS 10", "ASP.NET"}, ServiceName: "https", Port: 443}
	if !StrictPlaybookMatch(PlaybookFingerprint{Technologies: []string{"nopcommerce", "asp.net"}}, nopTarget) {
		t.Fatal("同产品 + 版本/大小写归一后应严格命中")
	}
	// favicon 必须精确一致：卡片有 favicon 而目标没有或不同都不命中。
	cardFav := PlaybookFingerprint{Technologies: []string{"wordpress", "php"}, FaviconMMH3: "-fav-1"}
	if StrictPlaybookMatch(cardFav, PlaybookFingerprint{Technologies: []string{"wordpress", "php"}}) {
		t.Fatal("卡片有 favicon 时目标 favicon 缺失不得命中")
	}
	if StrictPlaybookMatch(cardFav, PlaybookFingerprint{Technologies: []string{"wordpress", "php"}, FaviconMMH3: "-fav-2"}) {
		t.Fatal("favicon 不一致不得命中")
	}
	if !StrictPlaybookMatch(cardFav, PlaybookFingerprint{Technologies: []string{"wordpress", "php"}, FaviconMMH3: "-fav-1"}) {
		t.Fatal("favicon 一致应命中")
	}
	// 目标只有 favicon（没有可靠技术栈/只有通用标签）时，exact favicon 仍是强身份。
	if !StrictPlaybookMatch(cardFav, PlaybookFingerprint{FaviconMMH3: "-fav-1"}) {
		t.Fatal("目标无技术栈信息时同 favicon 应命中")
	}
	if StrictPlaybookMatch(cardFav, PlaybookFingerprint{Technologies: []string{"shopify"}, FaviconMMH3: "-fav-1"}) {
		t.Fatal("目标已识别出不同具体产品时，卡片鉴别性技术未覆盖不得靠 favicon 命中")
	}
}

// TestMatchPlaybooksForTaskCandidatesRejectsPlatformOnlyMiss：从资产库走任务级
// 候选也必须严格：IIS+ASP.NET 的目标不会为 nopCommerce/F5/reCAPTCHA 卡片生成候选。
func TestMatchPlaybooksForTaskCandidatesRejectsPlatformOnlyMiss(t *testing.T) {
	_, as, taskID := playbookFixture(t)
	addPlaybookService(t, as, taskID, "https://iis-only.matrix-test.example/", []string{"IIS 10", "ASP.NET"}, "", "IIS Windows Server")
	mk := func(title, tech string) int64 {
		p, _, err := as.UpsertPlaybook(Playbook{
			Fingerprint:  PlaybookFingerprint{Technologies: []string{tech, "asp.net"}, ServiceName: "https", Port: 443},
			TechniqueKey: "strict-miss-" + title, Title: "test-playbook-" + title, Steps: "steps", Confidence: ConfidenceHigh,
		})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	mk("nopcommerce", "nopcommerce")
	mk("f5", "f5 big-ip asm")
	mk("recaptcha", "recaptcha")
	cands, err := as.MatchPlaybooksForTaskCandidates(taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cands {
		t.Fatalf("IIS/ASP.NET 目标不应命中卡片：%+v", c)
	}
	// 同产品目标仍应命中。
	addPlaybookService(t, as, taskID, "https://shop.matrix-test.example/", []string{"nopCommerce 4.70", "IIS 10", "ASP.NET"}, "", "Shop")
	wantID := mk("nopcommerce2", "nopcommerce")
	cands, err = as.MatchPlaybooksForTaskCandidates(taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range cands {
		if c.ID == wantID && len(c.AssetIDs) == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("同产品目标应命中 nopCommerce 卡：%+v", cands)
	}
}

// TestCleanupInvalidPlaybookValidationIntents：存量误配的 open/paused 验证意图按
// 严格指纹清理，合法验证意图保留；重复清理幂等。
func TestCleanupInvalidPlaybookValidationIntents(t *testing.T) {
	d, taskID, expID := coverageMatrixFixture(t)
	as := d.Assets()
	aid, err := as.UpsertHTTPService(UpsertHTTPServiceReq{
		URL: "https://stale.matrix-test.example/", Technologies: []string{"IIS 10", "ASP.NET"},
		TaskID: taskID,
	})
	if err != nil {
		t.Fatal(err)
	}
	badCard, _, err := as.UpsertPlaybook(Playbook{
		Fingerprint:  PlaybookFingerprint{Technologies: []string{"nopcommerce", "asp.net"}, ServiceName: "https", Port: 443},
		TechniqueKey: "cleanup-bad", Title: "test-playbook-cleanup-bad", Steps: "steps", Confidence: ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	goodCard, _, err := as.UpsertPlaybook(Playbook{
		Fingerprint:  PlaybookFingerprint{Technologies: []string{"iis 10", "asp.net"}, FaviconMMH3: "-strict-ok"},
		TechniqueKey: "cleanup-good", Title: "test-playbook-cleanup-good", Steps: "steps", Confidence: ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	st := d.Exploration(expID)
	badID, _, err := st.EnsurePlaybookValidationIntent(badCard.ID, map[string]any{
		"summary": "stale wrong card", "intent_kind": IntentKindPlaybookValidation,
		"playbook_id": badCard.ID, "asset_ids": []int64{aid},
	}, 8, []int64{aid}, "playbook_auto")
	if err != nil {
		t.Fatal(err)
	}
	goodID, _, err := st.EnsurePlaybookValidationIntent(goodCard.ID, map[string]any{
		"summary": "valid card", "intent_kind": IntentKindPlaybookValidation,
		"playbook_id": goodCard.ID, "asset_ids": []int64{aid},
	}, 8, []int64{aid}, "playbook_auto")
	if err != nil {
		t.Fatal(err)
	}
	// 给合法卡配套带 favicon 的资产，证明 favicon 精确匹配路径在清理里也保留。
	aid2, err := as.UpsertHTTPService(UpsertHTTPServiceReq{
		URL: "https://same-fav.matrix-test.example/", Technologies: []string{"IIS 10", "ASP.NET"}, FaviconMMH3: "-strict-ok",
		TaskID: taskID,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 把 bad/good 都置为 paused（模拟旧任务里已暂停的存量误配意图）。
	if err := st.SetIntentState(badID, "paused"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIntentState(goodID, "paused"); err != nil {
		t.Fatal(err)
	}
	// goodCard 的指纹是技术 iis/asp.net + favicon -strict-ok；把其意图锚定到带同一
	// favicon 且技术栈一致的 aid2，验证严格匹配在清理中保留合法卡。
	if err := st.SetNodePayload(goodID, "intent", map[string]any{
		"summary": "valid card", "intent_kind": IntentKindPlaybookValidation,
		"playbook_id": goodCard.ID, "asset_ids": []int64{aid2},
	}); err != nil {
		t.Fatal(err)
	}
	res, err := st.CleanupInvalidPlaybookValidationIntents(as, "strict cleanup")
	if err != nil {
		t.Fatal(err)
	}
	if res.Examined != 2 || res.Valid != 1 || res.Invalid != 1 || res.Deleted != 1 {
		t.Fatalf("cleanup result = %+v, want examined=2 valid=1 invalid=1 deleted=1", res)
	}
	nodes, err := st.NodesByIDs([]int64{badID, goodID})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[int64]*Node{}
	for _, n := range nodes {
		byID[n.ID] = n
	}
	if byID[badID] == nil || byID[badID].State != "deleted" || byID[badID].DeleteReason == "" {
		t.Fatalf("错误验证意图应被软删除并留原因：%+v", byID[badID])
	}
	if byID[goodID] == nil || byID[goodID].State != "paused" {
		t.Fatalf("合法验证意图应保留：%+v", byID[goodID])
	}
	again, err := st.CleanupInvalidPlaybookValidationIntents(as, "strict cleanup")
	if err != nil {
		t.Fatal(err)
	}
	if again.Deleted != 0 || again.Examined != 1 || again.Valid != 1 {
		t.Fatalf("重复清理应幂等且只剩合法项：%+v", again)
	}
}

// TestIntentDispatchSnapshotSplitsValidationFromExploration：自动验证意图计入
// 总队列但不算 ExploreClaimable/ExploreRunning，Planner 配额与首轮 kick 不被它占满。
func TestIntentDispatchSnapshotSplitsValidationFromExploration(t *testing.T) {
	d, _, expID := coverageMatrixFixture(t)
	st := d.Exploration(expID)
	normalID, err := st.AddIntent(map[string]any{"summary": "normal exploration"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.EnsurePlaybookValidationIntent(9001, map[string]any{
		"summary": "auto validate", "intent_kind": IntentKindPlaybookValidation,
		"playbook_id": 9001, "goal_unlinked_reason": "playbook_validation",
	}, 6, nil, "playbook_auto"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.EnsurePlaybookValidationIntent(9002, map[string]any{
		"summary": "auto validate open", "intent_kind": IntentKindPlaybookValidation,
		"playbook_id": 9002, "goal_unlinked_reason": "playbook_validation",
	}, 6, nil, "playbook_auto"); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.ClaimIntent(normalID, "worker#normal", 60e9); err != nil || !ok {
		t.Fatalf("claim normal: %v %v", ok, err)
	}
	snap, err := st.IntentDispatchSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snap.Running != 1 || snap.ExploreRunning != 1 || snap.ValidationRunning != 0 {
		t.Fatalf("running split wrong: %+v", snap)
	}
	if snap.Claimable != 2 || snap.ValidationClaimable != 2 || snap.ExploreClaimable != 0 {
		t.Fatalf("claimable split wrong: %+v", snap)
	}
	if rc, cc := snap.ExploreWorkCounts(); rc != 1 || cc != 0 {
		t.Fatalf("ExploreWorkCounts = %d/%d, want 1/0", rc, cc)
	}
	// 构造只含验证意图的可领快照：探索口径应为 0/0，不能被误判为有探索工作。
	validationOnly := IntentDispatch{Open: 2, Claimable: 2, ValidationClaimable: 2, ExploreRunning: 0, ExploreClaimable: 0}
	if rc, cc := validationOnly.ExploreWorkCounts(); rc != 0 || cc != 0 {
		t.Fatalf("validation-only counts = %d/%d, want 0/0", rc, cc)
	}
	if got := PlaybookValidationConcurrencyCap(4); got != 1 {
		t.Fatalf("cap(4)=%d want 1", got)
	}
	if got := PlaybookValidationConcurrencyCap(1); got != 1 {
		t.Fatalf("cap(1)=%d want 1", got)
	}
}

// TestFrontierExcludingValidationPreventsStarvation：大量 priority=6 的自动验证
// 意图不得把普通探索意图挤出候选窗口；验证配额满时派发器能切到排除验证的
// frontier 继续领普通探索意图。
func TestFrontierExcludingValidationPreventsStarvation(t *testing.T) {
	d, _, expID := coverageMatrixFixture(t)
	st := d.Exploration(expID)
	for i := int64(0); i < 30; i++ {
		if _, _, err := st.EnsurePlaybookValidationIntent(20000+i, map[string]any{
			"summary": "auto validate", "intent_kind": IntentKindPlaybookValidation,
			"playbook_id": 20000 + i, "goal_unlinked_reason": "playbook_validation",
		}, 6, nil, "playbook_auto"); err != nil {
			t.Fatal(err)
		}
	}
	normalID, err := st.AddIntent(map[string]any{"summary": "normal exploration", "risk_area": "rce"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	all, err := st.FrontierForConcurrency(20, 4)
	if err != nil {
		t.Fatal(err)
	}
	hasNormal := false
	for _, n := range all {
		if n.ID == normalID {
			hasNormal = true
		}
	}
	if hasNormal {
		t.Fatalf("前置条件失效：普通 priority=1 意图意外挤进 top20（应由验证意图占满）")
	}
	excluded, err := st.FrontierForConcurrencyExcludingValidation(20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(excluded) == 0 || excluded[0].ID != normalID {
		t.Fatalf("排除验证后应能领到普通探索意图 #%d: %+v", normalID, excluded)
	}
	for _, n := range excluded {
		if IntentIsPlaybookValidation(n) {
			t.Fatalf("排除模式混入验证意图：%+v", n)
		}
	}
}

func TestPlaybookAutoValidationEligibleQualityGate(t *testing.T) {
	base := func() *Playbook {
		return &Playbook{Status: PlaybookStatusActive, Confidence: ConfidenceHigh, Steps: "## 步骤\n执行验证"}
	}
	cases := []struct {
		name string
		mod  func(*Playbook)
		want bool
	}{
		{"healthy unvalidated", func(*Playbook) {}, true},
		{"empty steps", func(p *Playbook) { p.Steps = "  " }, false},
		{"low confidence", func(p *Playbook) { p.Confidence = ConfidenceLow }, false},
		{"deprecated", func(p *Playbook) { p.Status = PlaybookStatusDeprecated }, false},
		{"one failure still retryable", func(p *Playbook) { p.Failures = 1 }, true},
		{"two failures no success stops auto", func(p *Playbook) { p.Failures = 2 }, false},
		{"two failures with success still eligible", func(p *Playbook) { p.Failures = 2; p.Successes = 1 }, true},
		{"dominant failing card stops auto", func(p *Playbook) { p.Failures = 6; p.Successes = 2 }, false},
		{"edited failing card gets fresh retry", func(p *Playbook) {
			p.Failures = 2
			old := time.Now().Add(-time.Hour)
			fresh := time.Now()
			p.LastUsedAt = &old
			p.LastVerifiedAt = &fresh
		}, true},
		{"proven card eligible", func(p *Playbook) { p.Failures = 2; p.Successes = 5 }, true},
	}
	for _, tc := range cases {
		p := base()
		tc.mod(p)
		if got := PlaybookAutoValidationEligible(p); got != tc.want {
			t.Fatalf("%s: eligible=%v want %v (%+v)", tc.name, got, tc.want, p)
		}
	}
}

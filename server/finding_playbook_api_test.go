package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

type playbookPromoteResponse struct {
	Playbook db.Playbook `json:"playbook"`
	Inserted bool        `json:"inserted"`
	Redacted bool        `json:"redacted"`
}

// TestFindingPlaybookPromoteAPI 覆盖发现详情页手工沉淀打法库的完整链路：
// 草稿预填资产指纹、表单可改指纹、来源敏感词自动脱敏、同（指纹+手法）更新已有卡、
// 技巧卡障碍校验、被推翻的发现拒绝沉淀。与 Agent record_playbook 共用写入路径。
func TestFindingPlaybookPromoteAPI(t *testing.T) {
	s, base, request := trafficEvidenceServer(t)
	pg := s.m.pg
	as := s.m.Assets()

	baseRow, err := pg.GetFinding(base.FindingID)
	if err != nil || baseRow == nil || baseRow.TaskID == nil {
		t.Fatalf("base finding: %v %+v", err, baseRow)
	}
	taskID := *baseRow.TaskID
	task, err := pg.GetTask(taskID)
	if err != nil || task == nil {
		t.Fatalf("task: %v %+v", err, task)
	}

	assetID, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL:          "https://portal.customer-secret.test:8443/login",
		Technologies: []string{"WordPress", "PHP"},
		FaviconMMH3:  "-424242",
		PageTitle:    "Secret Portal",
		TaskID:       taskID,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM assets WHERE id=$1`, assetID) })

	finding, err := s.evidenceStore().Record(context.Background(), db.RecordFindingInput{
		TaskID:        taskID,
		ExplorationID: task.ExplorationID,
		Worker:        "test",
		VulnClass:     "DESERIALIZATION",
		Name:          "WordPress 反序列化 RCE",
		Severity:      "high",
		Summary:       "portal.customer-secret.test 的 WordPress 插件存在反序列化 RCE",
		Evidence:      "curl -H 'Cookie: session=topsecret' https://portal.customer-secret.test:8443/wp-json/demo",
		Confidence:    db.ConfidenceHigh,
		AssetIDs:      []int64{assetID},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM attack_playbooks WHERE source_task_id=$1`, fmt.Sprint(taskID))
		_, _ = pg.Exec(`DELETE FROM findings WHERE id=$1`, finding.FindingID)
	})

	// 草稿应带上资产真实指纹与 finding 的标题/摘要/证据。
	w := request("GET", fmt.Sprintf("/api/findings/%d/playbook-draft", finding.FindingID), "")
	if w.Code != 200 {
		t.Fatalf("draft: %d %s", w.Code, w.Body)
	}
	var draft struct {
		Title       string                 `json:"title"`
		Summary     string                 `json:"summary"`
		Steps       string                 `json:"steps"`
		Evidence    string                 `json:"evidence"`
		Confidence  string                 `json:"confidence"`
		CardKind    string                 `json:"card_kind"`
		Fingerprint db.PlaybookFingerprint `json:"fingerprint"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &draft); err != nil {
		t.Fatal(err)
	}
	if draft.Title != "WordPress 反序列化 RCE" || draft.Confidence != db.ConfidenceHigh || draft.CardKind != db.PlaybookCardExploit {
		t.Fatalf("draft base fields: %+v", draft)
	}
	if !strings.Contains(draft.Steps, "wp-json/demo") || !strings.Contains(draft.Summary, "反序列化 RCE") {
		t.Fatalf("draft content: %+v", draft)
	}
	if len(draft.Fingerprint.Technologies) != 2 || draft.Fingerprint.FaviconMMH3 != "-424242" ||
		draft.Fingerprint.ServiceName != "https" || draft.Fingerprint.Port != 8443 ||
		draft.Fingerprint.PageTitle != "Secret Portal" {
		t.Fatalf("draft fingerprint should come from bound asset: %+v", draft.Fingerprint)
	}

	// 技巧卡缺 barriers 必须拒绝；confidence 非法拒绝。
	bad := map[string]any{
		"title": "缺障碍的技巧卡", "steps": "步骤", "evidence": "证据",
		"card_kind": db.PlaybookCardTechnique, "technique_key": "tech-no-barrier",
		"fingerprint": map[string]any{"technologies": []string{"wordpress", "php"}},
	}
	body, _ := json.Marshal(bad)
	if w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), string(body)); w.Code != 400 || !strings.Contains(w.Body.String(), "障碍标签") {
		t.Fatalf("technique without barriers should 400: %d %s", w.Code, w.Body)
	}
	bad["card_kind"] = db.PlaybookCardExploit
	bad["confidence"] = "certain"
	body, _ = json.Marshal(bad)
	if w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), string(body)); w.Code != 400 || !strings.Contains(w.Body.String(), "confidence") {
		t.Fatalf("invalid confidence should 400: %d %s", w.Code, w.Body)
	}

	// 正常沉淀 exploit 卡：来源域名与 Cookie 必须自动脱敏；来源 task/node 落库。
	good := map[string]any{
		"title":         "WordPress 插件反序列化 RCE",
		"summary":       "portal.customer-secret.test 的 WordPress 插件可被反序列化利用",
		"steps":         "1. 访问 https://portal.customer-secret.test:8443/login 识别插件\n2. 构造反序列化 payload 打 /wp-json/demo",
		"evidence":      "curl -H 'Cookie: session=topsecret' https://portal.customer-secret.test:8443/wp-json/demo",
		"confidence":    "high",
		"card_kind":     "exploit",
		"technique_key": "wordpress-plugin-deserialization",
		"fingerprint": map[string]any{
			"technologies": []string{"wordpress", "php"},
			"favicon_mmh3": "-424242",
			"service_name": "https",
			"port":         8443,
			"page_title":   "Secret Portal",
		},
	}
	body, _ = json.Marshal(good)
	w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), string(body))
	if w.Code != 200 {
		t.Fatalf("promote exploit: %d %s", w.Code, w.Body)
	}
	var first playbookPromoteResponse
	if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if !first.Inserted || !first.Redacted || first.Playbook.ID <= 0 {
		t.Fatalf("first promote: %+v", first)
	}
	if first.Playbook.SourceTaskID != fmt.Sprint(taskID) || first.Playbook.TechniqueKey != "wordpress-plugin-deserialization" {
		t.Fatalf("source/technique: %+v", first.Playbook)
	}
	if finding.NodeID != 0 && first.Playbook.SourceNodeID != finding.NodeID {
		t.Fatalf("source node=%d want %d", first.Playbook.SourceNodeID, finding.NodeID)
	}
	for _, field := range []string{first.Playbook.Title, first.Playbook.Summary, first.Playbook.Steps, first.Playbook.Evidence} {
		if strings.Contains(field, "customer-secret.test") || strings.Contains(field, "topsecret") {
			t.Fatalf("sensitive source leaked in playbook field: %q", field)
		}
	}
	if !strings.Contains(first.Playbook.Summary, "<REDACTED>") || !strings.Contains(first.Playbook.Evidence, "<REDACTED>") {
		t.Fatalf("expected redaction markers: summary=%q evidence=%q", first.Playbook.Summary, first.Playbook.Evidence)
	}

	// 同（指纹 + 手法）再次沉淀是更新同一张卡，inserted=false 且 revision 递增。
	good["title"] = "WordPress 插件反序列化 RCE（人工修订）"
	good["steps"] = "1. 先识别插件版本\n2. 再打 /wp-json/demo"
	body, _ = json.Marshal(good)
	w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), string(body))
	if w.Code != 200 {
		t.Fatalf("update promote: %d %s", w.Code, w.Body)
	}
	var second playbookPromoteResponse
	if err := json.Unmarshal(w.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	if second.Inserted || second.Playbook.ID != first.Playbook.ID || second.Playbook.Revision <= first.Playbook.Revision {
		t.Fatalf("second promote should update same card: first=%+v second=%+v", first.Playbook, second.Playbook)
	}
	if second.Playbook.Title != "WordPress 插件反序列化 RCE（人工修订）" {
		t.Fatalf("title not updated: %+v", second.Playbook)
	}
	var count int
	if err := pg.QueryRow(`SELECT COUNT(*) FROM attack_playbooks WHERE source_task_id=$1 AND technique_key=$2`,
		fmt.Sprint(taskID), "wordpress-plugin-deserialization").Scan(&count); err != nil || count != 1 {
		t.Fatalf("dedup count=%d err=%v", count, err)
	}

	// 表单显式指纹优先：资产有 wordpress/php/favicon，但人工改成 nginx/http 时不能偷偷合并回去。
	override := map[string]any{
		"title": "显式指纹覆盖测试", "steps": "步骤", "evidence": "证据",
		"card_kind": db.PlaybookCardTechnique, "barriers": []string{"waf", " 429 "},
		"technique_key": "explicit-fingerprint-override",
		"fingerprint":   map[string]any{"technologies": []string{"Nginx"}, "service_name": "HTTP", "port": 80},
	}
	body, _ = json.Marshal(override)
	w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), string(body))
	if w.Code != 200 {
		t.Fatalf("override promote: %d %s", w.Code, w.Body)
	}
	var third playbookPromoteResponse
	if err := json.Unmarshal(w.Body.Bytes(), &third); err != nil {
		t.Fatal(err)
	}
	if third.Playbook.CardKind != db.PlaybookCardTechnique || len(third.Playbook.Barriers) != 2 ||
		third.Playbook.Barriers[0] != "rate_limit" || third.Playbook.Barriers[1] != "waf" {
		t.Fatalf("technique fields: %+v", third.Playbook)
	}
	if len(third.Playbook.Fingerprint.Technologies) != 1 || third.Playbook.Fingerprint.Technologies[0] != "nginx" ||
		third.Playbook.Fingerprint.FaviconMMH3 != "" || third.Playbook.Fingerprint.ServiceName != "http" ||
		third.Playbook.Fingerprint.Port != 80 {
		t.Fatalf("explicit fingerprint should win over asset: %+v", third.Playbook.Fingerprint)
	}

	// 没有资产、也没有手填指纹：拒绝，避免产生无法匹配的卡片。
	bare, err := s.evidenceStore().Record(context.Background(), db.RecordFindingInput{
		TaskID: taskID, ExplorationID: task.ExplorationID, Worker: "test",
		VulnClass: "XSS", Name: "bare finding", Severity: "low", Summary: "s", Evidence: "e", Confidence: db.ConfidenceLow,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM findings WHERE id=$1`, bare.FindingID) })
	body, _ = json.Marshal(map[string]any{
		"title": "无指纹", "steps": "步骤", "evidence": "证据",
		"card_kind": db.PlaybookCardExploit, "technique_key": "no-fingerprint",
		"fingerprint": map[string]any{},
	})
	if w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", bare.FindingID), string(body)); w.Code != 400 || !strings.Contains(w.Body.String(), "指纹为空") {
		t.Fatalf("empty fingerprint should 400: %d %s", w.Code, w.Body)
	}

	// 被撤回/误报/已排除/重复的结论不能沉淀为打法（与公司知识同款纪律）。
	if _, err := pg.SetFindingStatus(finding.FindingID, db.FindingRetracted); err != nil {
		t.Fatal(err)
	}
	body, _ = json.Marshal(good)
	if w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), string(body)); w.Code != 400 || !strings.Contains(w.Body.String(), "不能沉淀为打法") {
		t.Fatalf("retracted finding should 400: %d %s", w.Code, w.Body)
	}

	// 未认证不可达（路由挂在 requireAuth 下）。
	r := httptest.NewRequest("GET", fmt.Sprintf("/api/findings/%d/playbook-draft", finding.FindingID), nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	if rec.Code != 401 {
		t.Fatalf("unauthenticated draft should 401, got %d", rec.Code)
	}
}

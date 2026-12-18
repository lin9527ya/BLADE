package server

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/blade/db"
)

type playbookPromoteResponse struct {
	Playbook db.Playbook `json:"playbook"`
	Inserted bool        `json:"inserted"`
	Redacted bool        `json:"redacted"`
	Warnings []string    `json:"warnings"`
}

type promoteFindingProvider struct {
	request llm.CompletionRequest
	reply   string
	err     error
}

func (p *promoteFindingProvider) Stream(_ context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	p.request = req
	return func(yield func(llm.StreamEvent, error) bool) {
		if p.err != nil {
			yield(llm.StreamEvent{}, p.err)
			return
		}
		if p.reply != "" {
			yield(llm.StreamEvent{Type: llm.SETextDelta, Text: p.reply}, nil)
		}
	}
}

func (p *promoteFindingProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return accumulateStreamForTest(ctx, p.Stream, req)
}

// TestFindingPlaybookPromoteAPI 覆盖发现详情页一键沉淀打法库：
// 确认后由 LLM 总结、资产指纹优先落库、来源敏感信息自动脱敏、同（指纹+手法）更新已有卡、
// 模型拒绝/坏输出错误映射、被推翻的发现拒绝沉淀。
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

	p := &promoteFindingProvider{}
	s.llm.mu.Lock()
	s.llm.direct = p
	s.llm.mu.Unlock()
	t.Cleanup(func() {
		s.llm.mu.Lock()
		s.llm.direct = nil
		s.llm.mu.Unlock()
	})

	// 模型总结结果：故意带上客户域名/Cookie 与错误指纹，验证落库前脱敏与资产指纹优先。
	exploitReply := `{"playbook":{
		"title":"WordPress 插件反序列化 RCE",
		"summary":"portal.customer-secret.test 的 WordPress 插件可被反序列化利用",
		"card_kind":"exploit",
		"technique_key":"wordpress-plugin-deserialization",
		"steps":"1. 访问 https://portal.customer-secret.test:8443/login 识别插件\n2. 构造 payload 打 /wp-json/demo",
		"evidence":"curl -H 'Cookie: session=topsecret' https://portal.customer-secret.test:8443/wp-json/demo",
		"fingerprint":{"technologies":["fake-from-model"],"port":9999}
	},"warnings":["步骤缺少版本号"]}`
	p.reply = exploitReply
	w := request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), `{}`)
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
	if len(first.Warnings) != 1 || !strings.Contains(first.Warnings[0], "版本号") {
		t.Fatalf("model warnings lost: %+v", first.Warnings)
	}
	if first.Playbook.SourceTaskID != fmt.Sprint(taskID) || first.Playbook.TechniqueKey != "wordpress-plugin-deserialization" {
		t.Fatalf("source/technique: %+v", first.Playbook)
	}
	if finding.NodeID != 0 && first.Playbook.SourceNodeID != finding.NodeID {
		t.Fatalf("source node=%d want %d", first.Playbook.SourceNodeID, finding.NodeID)
	}
	// 资产真实指纹优先，模型乱填的指纹不覆盖。
	if len(first.Playbook.Fingerprint.Technologies) != 2 || first.Playbook.Fingerprint.Technologies[0] != "php" ||
		first.Playbook.Fingerprint.Technologies[1] != "wordpress" ||
		first.Playbook.Fingerprint.FaviconMMH3 != "-424242" ||
		first.Playbook.Fingerprint.ServiceName != "https" || first.Playbook.Fingerprint.Port != 8443 ||
		first.Playbook.Fingerprint.PageTitle != "Secret Portal" {
		t.Fatalf("asset fingerprint should win: %+v", first.Playbook.Fingerprint)
	}
	if first.Playbook.Confidence != db.ConfidenceHigh {
		t.Fatalf("confidence should follow finding: %+v", first.Playbook)
	}
	for _, field := range []string{first.Playbook.Title, first.Playbook.Summary, first.Playbook.Steps, first.Playbook.Evidence} {
		if strings.Contains(field, "customer-secret.test") || strings.Contains(field, "topsecret") {
			t.Fatalf("sensitive source leaked in playbook field: %q", field)
		}
	}
	if !strings.Contains(first.Playbook.Summary, "<REDACTED>") || !strings.Contains(first.Playbook.Evidence, "<REDACTED>") {
		t.Fatalf("expected redaction markers: summary=%q evidence=%q", first.Playbook.Summary, first.Playbook.Evidence)
	}
	// 提示词里带上漏洞内容与资产指纹；system 声明输入不可信并要求脱敏。
	if len(p.request.System) != 1 || !strings.Contains(p.request.System[0], "不可信数据") || !strings.Contains(p.request.System[0], "脱敏是硬要求") {
		t.Fatalf("system prompt: %+v", p.request.System)
	}
	userPrompt := p.request.Messages[0].Content[0].Text
	if !strings.Contains(userPrompt, "WordPress 反序列化 RCE") || !strings.Contains(userPrompt, "-424242") ||
		!strings.Contains(userPrompt, "wp-json/demo") {
		t.Fatalf("finding/asset context missing from prompt: %s", userPrompt)
	}

	// 同（指纹 + 手法）再次沉淀是更新同一张卡，inserted=false 且 revision 递增。
	p.reply = strings.Replace(exploitReply, `"title":"WordPress 插件反序列化 RCE"`, `"title":"WordPress 插件反序列化 RCE（模型修订）"`, 1)
	w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), `{}`)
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
	if second.Playbook.Title != "WordPress 插件反序列化 RCE（模型修订）" {
		t.Fatalf("title not updated: %+v", second.Playbook)
	}
	var count int
	if err := pg.QueryRow(`SELECT COUNT(*) FROM attack_playbooks WHERE source_task_id=$1 AND technique_key=$2`,
		fmt.Sprint(taskID), "wordpress-plugin-deserialization").Scan(&count); err != nil || count != 1 {
		t.Fatalf("dedup count=%d err=%v", count, err)
	}

	// 技巧卡：barriers 归一化，保留任务上的置信度。
	p.reply = `{"playbook":{"title":"Cloudflare 拦截绕过","summary":"换编码绕过 WAF","card_kind":"technique","barriers":["waf"," 429 "],"technique_key":"cloudflare-encoding-bypass","steps":"先发原始请求 403，再换编码得到 200","evidence":"403 -> 200"}}`
	w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), `{}`)
	if w.Code != 200 {
		t.Fatalf("promote technique: %d %s", w.Code, w.Body)
	}
	var third playbookPromoteResponse
	if err := json.Unmarshal(w.Body.Bytes(), &third); err != nil {
		t.Fatal(err)
	}
	if third.Playbook.CardKind != db.PlaybookCardTechnique || len(third.Playbook.Barriers) != 2 ||
		third.Playbook.Barriers[0] != "rate_limit" || third.Playbook.Barriers[1] != "waf" {
		t.Fatalf("technique fields: %+v", third.Playbook)
	}

	// 模型判断证据不足（返回 playbook:null）：422 且不落库。
	p.reply = `{"playbook":null,"reason":"只有结论，没有可复现证据"}`
	w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), `{}`)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "没有可复现证据") {
		t.Fatalf("null playbook should 422: %d %s", w.Code, w.Body)
	}
	p.reply = `not json`
	w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), `{}`)
	if w.Code != 502 {
		t.Fatalf("bad model JSON should 502: %d %s", w.Code, w.Body)
	}
	p.err = fmt.Errorf("gateway down")
	w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), `{}`)
	if w.Code != 502 || !strings.Contains(w.Body.String(), "模型总结失败") {
		t.Fatalf("provider error should 502: %d %s", w.Code, w.Body)
	}
	p.err = nil

	// 没有绑定资产的漏洞：允许模型识别指纹兜底；模型也识别不出则 422。
	bare, err := s.evidenceStore().Record(context.Background(), db.RecordFindingInput{
		TaskID: taskID, ExplorationID: task.ExplorationID, Worker: "test",
		VulnClass: "XSS", Name: "裸漏洞", Severity: "low", Summary: "反射型 XSS", Evidence: "参数原样回显",
		Confidence: db.ConfidenceLow,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM findings WHERE id=$1`, bare.FindingID) })
	p.reply = `{"playbook":{"title":"反射型 XSS 验证","card_kind":"technique","technique_key":"reflected-xss-probe","steps":"发送 <script> 看是否原样回显","evidence":"参数原样回显","fingerprint":{"technologies":["nginx"]}}}`
	w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", bare.FindingID), `{}`)
	if w.Code != 200 {
		t.Fatalf("fallback fingerprint promote: %d %s", w.Code, w.Body)
	}
	var fourth playbookPromoteResponse
	if err := json.Unmarshal(w.Body.Bytes(), &fourth); err != nil {
		t.Fatal(err)
	}
	if len(fourth.Playbook.Fingerprint.Technologies) != 1 || fourth.Playbook.Fingerprint.Technologies[0] != "nginx" ||
		fourth.Playbook.CardKind != db.PlaybookCardTechnique || len(fourth.Playbook.Barriers) != 1 ||
		fourth.Playbook.Barriers[0] != "other" || fourth.Playbook.Confidence != db.ConfidenceLow {
		t.Fatalf("fallback card fields: %+v", fourth.Playbook)
	}
	p.reply = `{"playbook":{"title":"无指纹卡","technique_key":"no-fingerprint-card","steps":"步骤","evidence":"证据","fingerprint":{}}}`
	w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", bare.FindingID), `{}`)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "未关联带") {
		t.Fatalf("no fingerprint should 422: %d %s", w.Code, w.Body)
	}

	// 被撤回/误报/已排除/重复的结论不能沉淀为打法（与公司知识同款纪律）。
	if _, err := pg.SetFindingStatus(finding.FindingID, db.FindingRetracted); err != nil {
		t.Fatal(err)
	}
	p.reply = exploitReply
	w = request("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), `{}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "不能沉淀为打法") {
		t.Fatalf("retracted finding should 400: %d %s", w.Code, w.Body)
	}

	// 未认证不可达（路由挂在 requireAuth 下）。
	r := httptest.NewRequest("POST", fmt.Sprintf("/api/findings/%d/promote-playbook", finding.FindingID), strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	if rec.Code != 401 {
		t.Fatalf("unauthenticated promote should 401, got %d", rec.Code)
	}
}

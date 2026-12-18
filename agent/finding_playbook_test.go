package agent

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/blade/db"
)

type findingPlaybookFakeProvider struct {
	request llm.CompletionRequest
	reply   string
	err     error
}

func (p *findingPlaybookFakeProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.request = req
	if p.err != nil {
		return llm.Message{}, "", llm.Usage{}, p.err
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(p.reply)}}, "end_turn", llm.Usage{}, nil
}

func (p *findingPlaybookFakeProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func TestSummarizeFindingPlaybook(t *testing.T) {
	reply := "```json\n" + `{
		"playbook": {
			"title": " WordPress 插件反序列化 → RCE ",
			"summary": " 适合暴露 WordPress 插件入口的目标 ",
			"card_kind": "technique",
			"barriers": ["weird-custom"],
			"technique_key": "WordPress Plugin Deserialization",
			"steps": "## 识别\n访问 /wp-json/demo\n## 利用\n发送 payload",
			"evidence": "GET /wp-json/demo -> 200; 对比之前 403",
			"fingerprint": {"technologies": [" WordPress ", "wordpress", "php"], "port": 99999}
		},
		"warnings": ["步骤缺少版本号，已标注需补验证"]
	}` + "\n```"
	p := &findingPlaybookFakeProvider{reply: reply}
	in := FindingPlaybookInput{
		TaskDescription: "授权测试任务",
		TaskGoal:        "验证 WordPress 目标",
		Title:           "WordPress 反序列化 RCE",
		VulnClass:       "DESERIALIZATION",
		Severity:        "high",
		Status:          db.FindingConfirmed,
		Confidence:      db.ConfidenceHigh,
		Summary:         "portal.customer-secret.test 存在反序列化",
		Evidence:        "GET /wp-json/demo -> 200",
		Report:          "报告正文：插件版本 1.2.3",
		AssetFingerprint: db.PlaybookFingerprint{
			Technologies: []string{"WordPress", "PHP"}, FaviconMMH3: "-424242",
			ServiceName: "https", Port: 8443, PageTitle: "Secret Portal",
		},
	}
	draft, warnings, err := SummarizeFindingPlaybook(context.Background(), p, in, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if draft == nil {
		t.Fatalf("expected draft, warnings=%v", warnings)
	}
	if draft.Title != "WordPress 插件反序列化 → RCE" || draft.TechniqueKey != "wordpress-plugin-deserialization" {
		t.Fatalf("normalized draft: %+v", draft)
	}
	if draft.CardKind != db.PlaybookCardTechnique || len(draft.Barriers) != 1 || draft.Barriers[0] != "weird_custom" {
		t.Fatalf("kind/barriers: %+v", draft)
	}
	if len(draft.Fingerprint.Technologies) != 2 || draft.Fingerprint.Technologies[0] != "php" ||
		draft.Fingerprint.Technologies[1] != "wordpress" || draft.Fingerprint.Port != 0 {
		t.Fatalf("fingerprint normalization: %+v", draft.Fingerprint)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "版本号") {
		t.Fatalf("warnings: %v", warnings)
	}
	if len(p.request.System) != 1 || !strings.Contains(p.request.System[0], "不可信数据") ||
		!strings.Contains(p.request.System[0], "脱敏是硬要求") {
		t.Fatalf("system prompt: %+v", p.request.System)
	}
	user := p.request.Messages[0].Content[0].Text
	if !strings.Contains(user, "WordPress 反序列化 RCE") || !strings.Contains(user, "报告正文") ||
		!strings.Contains(user, "-424242") || !strings.Contains(user, "授权测试任务") {
		t.Fatalf("finding input missing from model prompt: %s", user)
	}
	if strings.Contains(user, "Secret Portal") {
		t.Fatalf("customer page title should not be sent to model: %s", user)
	}
}

func TestSummarizeFindingPlaybookNullAndErrors(t *testing.T) {
	in := FindingPlaybookInput{Title: "XSS", Summary: "反射型 XSS", Evidence: "参数原样回显"}
	p := &findingPlaybookFakeProvider{reply: `{"playbook":null,"reason":"只有结论，没有可复现证据"}`}
	draft, warnings, err := SummarizeFindingPlaybook(context.Background(), p, in, 1024)
	if err != nil || draft != nil {
		t.Fatalf("null playbook: draft=%+v warnings=%v err=%v", draft, warnings, err)
	}
	if len(warnings) == 0 || !strings.Contains(warnings[0], "没有可复现证据") {
		t.Fatalf("reason missing: %v", warnings)
	}

	// 缺少 evidence 的模型输出不能沉淀成空证据卡片。
	p.reply = `{"playbook":{"title":"缺证据","steps":"步骤","evidence":""}}`
	draft, warnings, err = SummarizeFindingPlaybook(context.Background(), p, in, 1024)
	if err != nil || draft != nil || len(warnings) == 0 {
		t.Fatalf("missing evidence should be rejected: draft=%+v warnings=%v err=%v", draft, warnings, err)
	}

	// 技巧卡模型漏填 barriers 时落为 other，而不是失败。
	p.reply = `{"playbook":{"title":"绕过技巧","card_kind":"technique","steps":"步骤","evidence":"403 -> 200"}}`
	draft, _, err = SummarizeFindingPlaybook(context.Background(), p, in, 1024)
	if err != nil || draft == nil || len(draft.Barriers) != 1 || draft.Barriers[0] != "other" {
		t.Fatalf("technique fallback barrier: draft=%+v err=%v", draft, err)
	}

	// 裸对象兜底（部分模型不遵守外层 playbook 包装）。
	p.reply = `{"title":"裸对象","steps":"步骤","evidence":"证据"}`
	draft, _, err = SummarizeFindingPlaybook(context.Background(), p, in, 1024)
	if err != nil || draft == nil || draft.Title != "裸对象" {
		t.Fatalf("bare object fallback: draft=%+v err=%v", draft, err)
	}

	p.reply = "not json at all"
	if _, _, err := SummarizeFindingPlaybook(context.Background(), p, in, 1024); err == nil {
		t.Fatal("invalid model output should fail")
	}
	p.err = errors.New("gateway down")
	if _, _, err := SummarizeFindingPlaybook(context.Background(), p, in, 1024); err == nil {
		t.Fatal("provider error should propagate")
	}
	if _, _, err := SummarizeFindingPlaybook(context.Background(), nil, in, 1024); err == nil {
		t.Fatal("nil provider should fail")
	}
	if _, _, err := SummarizeFindingPlaybook(context.Background(), p, FindingPlaybookInput{}, 1024); err == nil {
		t.Fatal("empty input should fail")
	}
}

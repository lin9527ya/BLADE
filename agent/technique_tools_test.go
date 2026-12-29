package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

// 未打穿目标时，worker 也能通过 record_technique 登记一条实测绕过技巧；
// 只写 observation fact，不写 finding/foothold，不带 capability enables。
func TestRecordTechniqueWritesObservedFactOnly(t *testing.T) {
	tools, ts, intent := newToolWorker(t)
	tools.SetOwnerIntent(intent)
	tool := tools.recordTechnique()

	if out, isErr := callPlaybookTool(t, tool, map[string]any{
		"title": "Cloudflare 403 编码绕过", "steps": "把 payload 改 unicode 编码",
		"evidence": "curl -> 403; curl -d ... -> 200",
	}); !isErr || !strings.Contains(out, "barriers") {
		t.Fatalf("missing barriers must be rejected: isErr=%v out=%s", isErr, out)
	}
	if out, isErr := callPlaybookTool(t, tool, map[string]any{
		"title": "Cloudflare 403 编码绕过", "barriers": []string{"waf"}, "steps": "把 payload 改 unicode 编码",
		"evidence": "  ",
	}); !isErr || !strings.Contains(out, "evidence") {
		t.Fatalf("missing evidence must be rejected: isErr=%v out=%s", isErr, out)
	}

	out, isErr := callPlaybookTool(t, tool, map[string]any{
		"title":     "Cloudflare 403 编码绕过",
		"barriers":  []string{"WAF", "人机验证"},
		"before":    "POST JSON 返回 403 challenge",
		"after":     "改成 unicode 编码 POST 返回 200 登录页",
		"steps":     "1. 记录 403 响应特征\n2. payload 改为 unicode 编码重放",
		"evidence":  "curl -d '{\"a\":1}' -> 403; curl -d '{\"a\":\"\\u0031\"}' -> 200",
		"asset_ids": []int64{},
		"intent_id": intent,
	})
	if isErr {
		t.Fatalf("record_technique failed: %s", out)
	}
	var res struct {
		FactID   int64    `json:"fact_id"`
		Status   string   `json:"status"`
		Barriers []string `json:"barriers"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("result json: %v raw=%s", err, out)
	}
	if res.FactID <= 0 || res.Status != "queued_playbook_distill" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if strings.Join(res.Barriers, ",") != "captcha,waf" {
		t.Fatalf("barriers not normalized: %v", res.Barriers)
	}
	node, err := ts.GetNode(res.FactID)
	if err != nil || node == nil {
		t.Fatalf("fact node not found: %v", err)
	}
	if node.Kind != db.KindFact {
		t.Fatalf("technique report must be a fact node, got kind=%s", node.Kind)
	}
	var payload map[string]any
	if err := json.Unmarshal(node.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	summary, _ := payload["summary"].(string)
	if !strings.Contains(summary, "[绕过技巧] barriers=captcha,waf") || !strings.Contains(summary, "Cloudflare 403") {
		t.Fatalf("summary missing technique marker: %v", payload["summary"])
	}
	if payload["confidence"] != db.ConfidenceObserved || payload["polarity"] != factPolarityPos {
		t.Fatalf("confidence/polarity wrong: %v", payload)
	}
	if _, has := payload["enables"]; has {
		t.Fatalf("technique fact must not carry capability enables: %v", payload["enables"])
	}
	detail, _ := payload["detail"].(string)
	for _, want := range []string{"障碍：captcha/waf", "受阻现象：POST JSON 返回 403", "绕过结果：改成 unicode", "绕过步骤"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail missing %q: %s", want, detail)
		}
	}
}

func TestRecordPlaybookTechniqueCardAndLookupByBarrier(t *testing.T) {
	ts, as, _, assetID := playbookToolSet(t)
	rec := ts.recordPlaybook()

	if out, isErr := callPlaybookTool(t, rec, map[string]any{
		"title": "test-playbook 非法类型", "steps": "s", "evidence": "e", "confidence": "high",
		"card_kind": "bogus", "asset_ids": []int64{assetID},
	}); !isErr || !strings.Contains(out, "card_kind") {
		t.Fatalf("invalid card_kind must reject: isErr=%v out=%s", isErr, out)
	}
	if out, isErr := callPlaybookTool(t, rec, map[string]any{
		"title": "test-playbook 无 barrier", "steps": "s", "evidence": "e", "confidence": "high",
		"card_kind": "technique", "asset_ids": []int64{assetID},
	}); !isErr || !strings.Contains(out, "barrier") {
		t.Fatalf("technique without barriers must reject: isErr=%v out=%s", isErr, out)
	}
	out, isErr := callPlaybookTool(t, rec, map[string]any{
		"title": "test-playbook Cloudflare 编码绕过", "summary": "403 → unicode 编码后 200",
		"technique_key": "cf-unicode-bypass", "card_kind": "technique",
		"barriers": []string{"WAF", "人机验证"},
		"steps":    "## 障碍\n403 challenge\n## 绕过\nunicode 编码重放",
		"evidence": "403 -> 200", "confidence": "high", "asset_ids": []int64{assetID},
	})
	if isErr {
		t.Fatalf("technique card write failed: %s", out)
	}
	var recRes struct {
		PlaybookID int64    `json:"playbook_id"`
		CardKind   string   `json:"card_kind"`
		Barriers   []string `json:"barriers"`
	}
	if err := json.Unmarshal([]byte(out), &recRes); err != nil {
		t.Fatal(err)
	}
	if recRes.PlaybookID <= 0 || recRes.CardKind != db.PlaybookCardTechnique || strings.Join(recRes.Barriers, ",") != "captcha,waf" {
		t.Fatalf("record result wrong: %s", out)
	}
	saved, err := as.GetPlaybook(recRes.PlaybookID)
	if err != nil || saved == nil || saved.CardKind != db.PlaybookCardTechnique {
		t.Fatalf("saved card wrong: %+v %v", saved, err)
	}

	// 没有指纹信号，只传 barriers/q 也能查技巧卡并累加 uses。
	lookup := ts.lookupPlaybooks()
	out, isErr = callPlaybookTool(t, lookup, map[string]any{
		"barriers": []string{"waf"}, "q": "Cloudflare", "limit": 3,
	})
	if isErr {
		t.Fatalf("lookup by barriers failed: %s", out)
	}
	var lres struct {
		TechniqueMatches []db.PlaybookMatch `json:"technique_matches"`
		TechniqueCount   int                `json:"technique_count"`
	}
	if err := json.Unmarshal([]byte(out), &lres); err != nil {
		t.Fatal(err)
	}
	if lres.TechniqueCount == 0 || len(lres.TechniqueMatches) == 0 || lres.TechniqueMatches[0].ID != recRes.PlaybookID {
		t.Fatalf("lookup did not return technique card: %s", out)
	}
	after, _ := as.GetPlaybook(recRes.PlaybookID)
	if after.Uses < 1 {
		t.Fatalf("lookup technique should count uses: %d", after.Uses)
	}

	// 升级成 exploit 后，technique 更新不能降级。
	out, isErr = callPlaybookTool(t, rec, map[string]any{
		"title": "test-playbook Cloudflare 完整链", "technique_key": "cf-unicode-bypass", "card_kind": "exploit",
		"steps": "完整链", "evidence": "shell", "confidence": "high", "asset_ids": []int64{assetID},
	})
	if isErr {
		t.Fatalf("exploit upgrade failed: %s", out)
	}
	out, isErr = callPlaybookTool(t, rec, map[string]any{
		"title": "test-playbook 技巧更新尝试", "technique_key": "cf-unicode-bypass", "card_kind": "technique",
		"barriers": []string{"cdn"}, "steps": "更新步骤", "evidence": "403 -> 200", "confidence": "high",
		"asset_ids": []int64{assetID},
	})
	if isErr {
		t.Fatalf("technique update failed: %s", out)
	}
	finalCard, _ := as.GetPlaybook(recRes.PlaybookID)
	if finalCard.CardKind != db.PlaybookCardExploit || strings.Join(finalCard.Barriers, ",") != "cdn" {
		t.Fatalf("technique update downgraded exploit or lost barriers: %+v", finalCard)
	}
}

func TestPromptsMentionTechniqueCaptureAndPartialDistill(t *testing.T) {
	ws := workerSystem("", "/tmp/ca.crt", "/tmp/data")
	for _, want := range []string{"同伴实时共享（代码持有）", "record_technique", "barriers", "前后对照", "share_with_peers=true"} {
		if !strings.Contains(ws, want) {
			t.Fatalf("worker system prompt missing %q", want)
		}
	}
	prompt := PlaybookDefaultPrompt
	for _, want := range []string{
		"record_technique", "abandon_goal", "收尾补扫", "card_kind", "technique",
		"barriers", "不要求打穿目标", "拿到 shell", "exploit",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("PlaybookDefaultPrompt missing %q", want)
		}
	}
}

package db

import (
	"reflect"
	"strings"
	"testing"
)

func TestPlaybookCardKindAndBarrierNormalization(t *testing.T) {
	if k, err := ParsePlaybookCardKind(""); err != nil || k != PlaybookCardExploit {
		t.Fatalf("empty kind: %q %v", k, err)
	}
	if k, err := ParsePlaybookCardKind("technique"); err != nil || k != PlaybookCardTechnique {
		t.Fatalf("technique: %q %v", k, err)
	}
	if _, err := ParsePlaybookCardKind("invalid-kind"); err == nil {
		t.Fatal("invalid card_kind must error")
	}
	if got := NormalizePlaybookCardKind("bypass"); got != PlaybookCardTechnique {
		t.Fatalf("bypass alias: %q", got)
	}
	if got := NormalizePlaybookCardKind("weird"); got != PlaybookCardExploit {
		t.Fatalf("unknown kind fallback: %q", got)
	}
	got := NormalizePlaybookBarriers([]string{"WAF", "人机验证", "429", "waf", "login", "tls fingerprint", "  "})
	want := []string{"auth", "captcha", "rate_limit", "tls", "waf"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("barriers = %v, want %v", got, want)
	}
	if got := NormalizePlaybookBarriers([]string{"???"}); !reflect.DeepEqual(got, []string{"other"}) {
		t.Fatalf("unknown barrier should fall back to other: %v", got)
	}
}

func TestPlaybookTechniqueUpsertUpgradeAndMatching(t *testing.T) {
	_, as, _ := playbookFixture(t)
	fp := PlaybookFingerprint{Technologies: []string{"wordpress", "php"}, ServiceName: "http", Port: 443}

	// technique 卡必须有 barrier
	if _, _, err := as.UpsertPlaybook(Playbook{
		Fingerprint: fp, TechniqueKey: "test-playbook-waf-encode", CardKind: PlaybookCardTechnique,
		Title: "test-playbook 无 barrier", Steps: "steps", Evidence: "ev", Confidence: ConfidenceHigh,
	}); err == nil {
		t.Fatal("technique without barriers should be rejected")
	}

	card, inserted, err := as.UpsertPlaybook(Playbook{
		Fingerprint: fp, TechniqueKey: "test-playbook-waf-encode", CardKind: PlaybookCardTechnique,
		Barriers: []string{"WAF", "人机验证"},
		Title:    "test-playbook WAF 编码绕过", Summary: "403 → 编码后 200",
		Steps: "遇到 403 后换 unicode 编码", Evidence: "403 -> 200", Confidence: ConfidenceHigh,
	})
	if err != nil || !inserted {
		t.Fatalf("insert technique: %v inserted=%v", err, inserted)
	}
	if card.CardKind != PlaybookCardTechnique || !reflect.DeepEqual(card.Barriers, []string{"captcha", "waf"}) {
		t.Fatalf("technique fields not stored: %+v", card)
	}

	// 无强指纹也能按 barrier/关键词检索技巧卡（云 WAF 场景可能只有 generic 技术栈）。
	matches, err := as.MatchTechniquePlaybooks([]string{"waf"}, "编码", nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) == 0 || matches[0].ID != card.ID || matches[0].CardKind != PlaybookCardTechnique {
		t.Fatalf("technique lookup by barrier/q missed: %+v", matches)
	}
	if empty, err := as.MatchTechniquePlaybooks(nil, "", nil, 5); err != nil || len(empty) != 0 {
		t.Fatalf("empty technique query should return nothing: %v %v", empty, err)
	}

	// 列表过滤 kind/barrier。
	list, total, err := as.ListPlaybooks(PlaybookFilter{Kind: PlaybookCardTechnique, Barrier: "waf", Q: "test-playbook"})
	if err != nil || total != 1 || len(list) != 1 || list[0].ID != card.ID {
		t.Fatalf("ListPlaybooks kind/barrier filter: total=%d list=%+v err=%v", total, list, err)
	}

	// 升级为 exploit：card_kind 变 exploit，旧 barriers 保留；之后 technique 更新不能降级。
	up, _, err := as.UpsertPlaybook(Playbook{
		Fingerprint: fp, TechniqueKey: "test-playbook-waf-encode", CardKind: PlaybookCardExploit,
		Title: "test-playbook WAF 编码绕过完整链", Steps: "完整步骤", Evidence: "shell",
		Confidence: ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	if up.CardKind != PlaybookCardExploit || !reflect.DeepEqual(up.Barriers, []string{"captcha", "waf"}) {
		t.Fatalf("exploit upgrade should keep barriers: %+v", up)
	}
	down, _, err := as.UpsertPlaybook(Playbook{
		Fingerprint: fp, TechniqueKey: "test-playbook-waf-encode", CardKind: PlaybookCardTechnique,
		Barriers: []string{"cdn"}, Title: "test-playbook 降级尝试", Steps: "step", Evidence: "ev", Confidence: ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	if down.CardKind != PlaybookCardExploit || !reflect.DeepEqual(down.Barriers, []string{"cdn"}) {
		t.Fatalf("technique must not downgrade exploit; incoming barriers should update: %+v", down)
	}
}

func TestPlaybookRevisionPreservesTechniqueFields(t *testing.T) {
	_, as, _ := playbookFixture(t)
	fp := PlaybookFingerprint{Technologies: []string{"wordpress", "php"}, FaviconMMH3: "-tech-rev"}
	first, _, err := as.UpsertPlaybook(Playbook{
		Fingerprint: fp, TechniqueKey: "test-playbook-tech-rev", CardKind: PlaybookCardTechnique,
		Barriers: []string{"cdn", "rate_limit"},
		Title:    "test-playbook 技巧 v1", Summary: "v1", Steps: "v1 steps", Evidence: "403->200", Confidence: ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := as.UpsertPlaybook(Playbook{
		Fingerprint: fp, TechniqueKey: "test-playbook-tech-rev", CardKind: PlaybookCardExploit,
		Title: "test-playbook 技巧 v2", Summary: "v2", Steps: "v2 steps", Evidence: "shell", Confidence: ConfidenceHigh,
	})
	if err != nil || second.CardKind != PlaybookCardExploit {
		t.Fatalf("upgrade: %+v %v", second, err)
	}
	revs, err := as.ListPlaybookRevisions(first.ID, 10)
	if err != nil || len(revs) != 1 {
		t.Fatalf("revisions: %+v %v", revs, err)
	}
	if revs[0].CardKind != PlaybookCardTechnique || !reflect.DeepEqual(revs[0].Barriers, []string{"cdn", "rate_limit"}) {
		t.Fatalf("revision lost technique fields: %+v", revs[0])
	}
	restored, err := as.RestorePlaybookRevision(first.ID, revs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.CardKind != PlaybookCardTechnique || !reflect.DeepEqual(restored.Barriers, []string{"cdn", "rate_limit"}) {
		t.Fatalf("restore lost technique fields: %+v", restored)
	}
	if !strings.Contains(restored.Title, "v1") {
		t.Fatalf("restore title: %s", restored.Title)
	}
}

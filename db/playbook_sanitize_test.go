package db

import (
	"strings"
	"testing"
)

func TestSanitizePlaybookTextRedactsSecretsAndTerms(t *testing.T) {
	in := strings.Join([]string{
		"Authorization: Bearer abcdef123456",
		"Cookie: session=deadbeef; csrftoken=xyz",
		"password=hunter2",
		"curl --password s3cr3t https://user:pass@acme.example/login",
		"contact admin@acme.example from 10.1.2.3 or 203.0.113.9",
		"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghij",
		"WordPress admin panel remains useful",
	}, "\n")
	out := SanitizePlaybookText(in, []string{"acme.example", "203.0.113.9"})
	for _, leak := range []string{"abcdef123456", "deadbeef", "hunter2", "s3cr3t", "user:pass", "admin@acme.example", "10.1.2.3", "203.0.113.9", "eyJhbGci"} {
		if strings.Contains(out, leak) {
			t.Fatalf("漏掉敏感值 %q：\n%s", leak, out)
		}
	}
	for _, want := range []string{"<REDACTED>", "<REDACTED_IP>", "<REDACTED_EMAIL>", "<REDACTED_JWT>", "WordPress admin panel remains useful"} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺少脱敏占位 %q：\n%s", want, out)
		}
	}
}

func TestSanitizePlaybookFieldsIncludesFingerprintTitle(t *testing.T) {
	p := &Playbook{
		Title: "test-playbook-acme.example 后台",
		Steps: "访问 acme.example/admin",
		Fingerprint: PlaybookFingerprint{
			Technologies: []string{"wordpress"},
			PageTitle:    "acme.example 管理后台",
		},
	}
	if !SanitizePlaybookFields(p, []string{"acme.example"}) {
		t.Fatal("expected redaction")
	}
	if strings.Contains(p.Title, "acme.example") || strings.Contains(p.Steps, "acme.example") || strings.Contains(p.Fingerprint.PageTitle, "acme.example") {
		t.Fatalf("字段仍含客户域名：%+v", p)
	}
}

func TestSanitizeAllPlaybooksRewritesExistingCards(t *testing.T) {
	d, as, _ := playbookFixture(t)
	p, _, err := as.UpsertPlaybook(Playbook{
		Fingerprint:  PlaybookFingerprint{Technologies: []string{"wordpress"}},
		TechniqueKey: "test-playbook-legacy-secret",
		Title:        "test-playbook-legacy", Steps: "old", Evidence: "old", Confidence: ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 模拟修复前写入的卡片：绕过 Upsert 的清洗直接改回敏感值。
	if _, err := d.Exec(`UPDATE attack_playbooks SET title=$2, steps=$3, evidence=$4 WHERE id=$1`, p.ID,
		"test-playbook-legacy password=hunter2", "curl https://x.example/login --password hunter2", "admin@x.example"); err != nil {
		t.Fatal(err)
	}
	n, err := as.SanitizeAllPlaybooks()
	if err != nil || n < 1 {
		t.Fatalf("sanitize all: n=%d err=%v", n, err)
	}
	saved, err := as.GetPlaybook(p.ID)
	if err != nil || saved == nil {
		t.Fatal(saved, err)
	}
	for _, leak := range []string{"hunter2", "admin@x.example"} {
		if strings.Contains(saved.Title+saved.Steps+saved.Evidence, leak) {
			t.Fatalf("存量卡片仍有 %q：%+v", leak, saved)
		}
	}
	if saved.Revision != p.Revision+1 {
		t.Fatalf("revision=%d want %d", saved.Revision, p.Revision+1)
	}
}

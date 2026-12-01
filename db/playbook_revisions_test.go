package db

import "testing"

func TestPlaybookOverwriteArchivesAndRestores(t *testing.T) {
	_, as, _ := playbookFixture(t)
	fp := PlaybookFingerprint{Technologies: []string{"wordpress", "php"}, FaviconMMH3: "-rev", ServiceName: "http", Port: 443}
	first, inserted, err := as.UpsertPlaybook(Playbook{
		Fingerprint: fp, TechniqueKey: "test-playbook-rev-key",
		Title: "test-playbook-v1", Summary: "v1 summary", Steps: "v1 steps",
		Evidence: "v1 evidence", Confidence: ConfidenceHigh,
	})
	if err != nil || !inserted {
		t.Fatalf("insert: %v inserted=%v", err, inserted)
	}
	second, inserted, err := as.UpsertPlaybook(Playbook{
		Fingerprint: fp, TechniqueKey: "test-playbook-rev-key",
		Title: "test-playbook-v2", Summary: "v2 summary", Steps: "v2 steps",
		Evidence: "v2 evidence", Confidence: ConfidenceHigh,
	})
	if err != nil || inserted || second.ID != first.ID || second.Revision != 2 {
		t.Fatalf("update: %+v inserted=%v err=%v", second, inserted, err)
	}
	revs, err := as.ListPlaybookRevisions(first.ID, 10)
	if err != nil || len(revs) != 1 {
		t.Fatalf("revisions=%+v err=%v", revs, err)
	}
	if revs[0].Revision != 1 || revs[0].Title != "test-playbook-v1" || revs[0].Steps != "v1 steps" || revs[0].ArchivedBy != "upsert" {
		t.Fatalf("archived snapshot wrong: %+v", revs[0])
	}
	restored, err := as.RestorePlaybookRevision(first.ID, revs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Title != "test-playbook-v1" || restored.Steps != "v1 steps" || restored.Revision != 3 {
		t.Fatalf("restore: %+v", restored)
	}
	revs, err = as.ListPlaybookRevisions(first.ID, 10)
	if err != nil || len(revs) != 2 {
		t.Fatalf("after restore revisions=%+v err=%v", revs, err)
	}
	if revs[0].Revision != 2 || revs[0].Title != "test-playbook-v2" || revs[0].ArchivedBy != "restore" {
		t.Fatalf("restore must archive current content first: %+v", revs[0])
	}
}

func TestUpsertPlaybookWithTermsRedactsBeforeStore(t *testing.T) {
	_, as, _ := playbookFixture(t)
	p, _, err := as.UpsertPlaybookWithTerms(Playbook{
		Fingerprint:  PlaybookFingerprint{Technologies: []string{"wordpress"}},
		TechniqueKey: "test-playbook-redact",
		Title:        "test-playbook acme.example 后台", Summary: "登录 acme.example",
		Steps:    "curl https://acme.example/admin password=hunter2",
		Evidence: "admin@acme.example", Confidence: ConfidenceHigh,
	}, []string{"acme.example"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Title == "" || containsAny(p.Title, "acme.example") || containsAny(p.Summary, "acme.example") || containsAny(p.Steps, "acme.example") || containsAny(p.Steps, "hunter2") || containsAny(p.Evidence, "acme.example") {
		t.Fatalf("stored card leaked source terms: %+v", p)
	}
}

func containsAny(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

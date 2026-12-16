package server

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestPlaybookMDCommitInsertsLowConfidenceAndSkipsDuplicates(t *testing.T) {
	s, _, request := trafficEvidenceServer(t)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	tech := "md-api-" + suffix
	body := fmt.Sprintf(`{"drafts":[{
		"title":"API 导入卡片 %s","summary":"外部文档草案","technique_key":%q,
		"steps":"## 步骤\n1. 验证","evidence":"GET / HTTP/1.1","confidence":"low"
	}]}`, suffix, tech)
	t.Cleanup(func() { _, _ = s.m.PG().Exec(`DELETE FROM attack_playbooks WHERE technique_key=$1`, tech) })

	w := request(http.MethodPost, "/api/playbooks/import-md/commit", body)
	if w.Code != http.StatusOK {
		t.Fatalf("commit: %d %s", w.Code, w.Body.String())
	}
	result := decodeIMJSON[map[string]any](t, w)
	if int(result["created"].(float64)) != 1 || int(result["skipped"].(float64)) != 0 {
		t.Fatalf("first commit: %v", result)
	}
	var confidence string
	var verified interface{}
	if err := s.m.PG().QueryRow(`SELECT confidence, to_jsonb(last_verified_at) FROM attack_playbooks WHERE technique_key=$1`, tech).Scan(&confidence, &verified); err != nil {
		t.Fatal(err)
	}
	if confidence != "low" || (verified != nil && verified != "null") {
		t.Fatalf("imported card confidence=%q verified=%v", confidence, verified)
	}

	w = request(http.MethodPost, "/api/playbooks/import-md/commit", body)
	if w.Code != http.StatusOK {
		t.Fatalf("second commit: %d %s", w.Code, w.Body.String())
	}
	result = decodeIMJSON[map[string]any](t, w)
	if int(result["created"].(float64)) != 0 || int(result["skipped"].(float64)) != 1 {
		t.Fatalf("duplicate commit: %v", result)
	}

	w = request(http.MethodPost, "/api/playbooks/import-md/commit", `{"drafts":[]}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty drafts should be rejected: %d %s", w.Code, w.Body.String())
	}
}

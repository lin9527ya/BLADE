package server

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

// TestServerAutoSeedsPlaybookValidationIntents：服务端按已确认指纹立即为全部命中卡
// 创建高优先验证意图（不只前两张），同任务同卡二次调用去重。
func TestServerAutoSeedsPlaybookValidationIntents(t *testing.T) {
	s, base, _ := trafficEvidenceServer(t)
	pg := s.m.pg
	as := s.m.Assets()
	row, err := pg.GetFinding(base.FindingID)
	if err != nil || row == nil || row.TaskID == nil {
		t.Fatalf("load finding: %v %+v", err, row)
	}
	taskID := *row.TaskID
	task, ok := s.m.Task(strconv.FormatInt(taskID, 10))
	if !ok || task == nil {
		t.Fatal("task not loaded")
	}
	domain := "pb-server-auto.example"
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM attack_playbooks WHERE title LIKE 'test-playbook-srvauto%'`)
		_, _ = pg.Exec(`DELETE FROM assets WHERE domain LIKE $1 OR url LIKE $1`, "%"+domain+"%")
	})
	if _, err := as.AddAgentScope(taskID, "root_domain", domain, "test scope", "agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL: "https://www." + domain + "/", Technologies: []string{"srvautotech", "php"},
		FaviconMMH3: "-srvauto", TaskID: taskID,
	}); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for i := 0; i < 4; i++ {
		p, _, err := as.UpsertPlaybook(db.Playbook{
			Fingerprint:  db.PlaybookFingerprint{Technologies: []string{"srvautotech", "php"}, FaviconMMH3: "-srvauto"},
			TechniqueKey: fmt.Sprintf("srvauto-%d", i), Title: fmt.Sprintf("test-playbook-srvauto-%d", i),
			Steps: "## 验证\nstep", Confidence: db.ConfidenceHigh,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, p.ID)
	}
	// 自动打法验证默认关闭：关闭状态下不自动播种验证意图。
	if created := s.seedPlaybookValidationsForTask(task); created != 0 {
		t.Fatalf("default disabled created=%d, want 0", created)
	}
	// 显式开启自动打法验证后，应按已确认指纹为全部命中卡创建去重验证意图。
	origVal, hadOrig, _ := pg.GetSetting(settingPlaybookAutoValidation)
	t.Cleanup(func() {
		if hadOrig {
			_ = pg.SetSetting(settingPlaybookAutoValidation, origVal)
		} else {
			_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, settingPlaybookAutoValidation)
		}
	})
	if err := pg.SetSetting(settingPlaybookAutoValidation, "true"); err != nil {
		t.Fatal(err)
	}
	if created := s.seedPlaybookValidationsForTask(task); created != 4 {
		t.Fatalf("created=%d, want 4", created)
	}
	if created := s.seedPlaybookValidationsForTask(task); created != 0 {
		t.Fatalf("second seed created=%d, want 0", created)
	}
	nodes, err := task.Store.ListByKind(db.KindIntent, 50)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for _, n := range nodes {
		var p struct {
			IntentKind string  `json:"intent_kind"`
			PlaybookID int64   `json:"playbook_id"`
			AssetIDs   []int64 `json:"asset_ids"`
		}
		if json.Unmarshal(n.Payload, &p) != nil || p.IntentKind != db.IntentKindPlaybookValidation {
			continue
		}
		if p.PlaybookID <= 0 || len(p.AssetIDs) == 0 || !strings.Contains(string(n.Payload), "record_playbook_feedback") {
			t.Fatalf("bad auto validation payload: %s", n.Payload)
		}
		seen[p.PlaybookID] = true
	}
	for _, id := range ids {
		if !seen[id] {
			t.Fatalf("auto intent missing for playbook #%d: seen=%v", id, seen)
		}
	}
}

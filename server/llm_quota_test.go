package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func TestLLMQuotaListShowsSnapshotAndLocalUsage(t *testing.T) {
	m := openLifecycleTestManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())
	pid, err := m.pg.SaveProfile(&db.LLMProfile{Name: "quota-profile", Format: "openai", BaseURL: "https://api.deepseek.com", Model: "deepseek-chat", APIKey: "sk-quota"})
	if err != nil {
		t.Fatal(err)
	}
	plainID, err := m.pg.SaveProfile(&db.LLMProfile{Name: "quota-plain", Format: "openai", BaseURL: "https://api.openai.com/v1", Model: "gpt-4o", APIKey: "sk-plain"})
	if err != nil {
		t.Fatal(err)
	}
	taskKey := fmt.Sprintf("quota-test-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM llm_usage WHERE task_id=$1`, taskKey)
		_, _ = m.pg.Exec(`DELETE FROM llm_quota_snapshots WHERE profile_id IN ($1,$2)`, pid, plainID)
		_ = m.pg.DeleteProfile(pid)
		_ = m.pg.DeleteProfile(plainID)
	})
	if err := m.pg.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.InsertLLMUsage(&db.LLMUsage{TaskID: taskKey, Worker: "worker", ProfileName: "quota-profile", InputTokens: 100, OutputTokens: 20, Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.InsertLLMUsage(&db.LLMUsage{TaskID: taskKey, Worker: "worker", ProfileName: "quota-profile", InputTokens: 200, OutputTokens: 30, Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SaveLLMQuotaSnapshot(pid, "deepseek", json.RawMessage(`{"balance":{"remaining":5.5,"unit":"USD"}}`), ""); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	s.pgListLLMQuota(rec, httptest.NewRequest(http.MethodGet, "/api/llm/quota", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Quotas []llmQuotaView `json:"quotas"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, q := range out.Quotas {
		if q.ProfileID != pid {
			continue
		}
		found = true
		if !q.Supported || q.Template != "deepseek" || q.Local5h != 350 || q.Local7d != 350 {
			t.Fatalf("quota=%+v", q)
		}
		var snap struct {
			Balance struct {
				Remaining float64 `json:"remaining"`
			} `json:"balance"`
		}
		if err := json.Unmarshal(q.Snapshot, &snap); err != nil || snap.Balance.Remaining != 5.5 {
			t.Fatalf("snapshot=%s err=%v", q.Snapshot, err)
		}
	}
	if !found {
		t.Fatalf("profile %d missing from quotas: %+v", pid, out.Quotas)
	}

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/llm/quota/%d/refresh", plainID), nil)
	req.SetPathValue("id", fmt.Sprint(plainID))
	rec = httptest.NewRecorder()
	s.pgRefreshLLMQuota(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported refresh status=%d body=%s", rec.Code, rec.Body.String())
	}
}

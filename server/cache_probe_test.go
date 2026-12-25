package server

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

func TestCacheDiagnosticsReturnsEconomicsGuardAndPacer(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("PG unavailable for integration test: %v", err)
	}
	t.Cleanup(func() { m.Close() })
	task, err := m.CreateTask("cache-econ", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = m.pg.DeleteTask(mustTaskID(t, task.ID))
		_, _ = m.pg.Exec(`DELETE FROM llm_usage WHERE task_id=$1`, task.ID)
	})
	_ = m.pg.InsertLLMUsage(&db.LLMUsage{
		TaskID: task.ID, Worker: "worker", SessionID: "exp" + task.ID + "-worker-i1",
		Model: "deepseek-chat", ProfileName: "ds-main",
		InputTokens: 10000, OutputTokens: 500, CacheRead: 8000, Status: "ok",
	})
	_ = m.pg.InsertLLMUsage(&db.LLMUsage{
		TaskID: task.ID, Worker: "worker", SessionID: "exp" + task.ID + "-worker-i1",
		Model: "deepseek-chat", ProfileName: "ds-main",
		InputTokens: 10000, OutputTokens: 500, CacheRead: 9000, Status: "ok",
	})

	s := &Server{m: m}
	w := httptest.NewRecorder()
	s.getCacheDiagnostics(w, httptest.NewRequest("GET", "/api/diagnostics/cache?task="+task.ID, nil))
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Economics   db.CacheEconomicsSummary  `json:"economics"`
		PrefixGuard agent.PrefixGuardSnapshot `json:"prefix_guard"`
		PrefixPacer agent.PrefixPacerSnapshot `json:"prefix_pacer"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Economics.Calls != 2 || resp.Economics.Sessions != 1 || resp.Economics.AvgTurnsPerSession != 2 {
		t.Fatalf("unexpected economics summary: %+v", resp.Economics)
	}
	if resp.Economics.CacheHitTokens != 17000 || resp.Economics.CacheMissTokens != 3000 || resp.Economics.OutputTokens != 1000 {
		t.Fatalf("unexpected 3-way token split: %+v", resp.Economics)
	}
	if len(resp.Economics.ByProfile) != 1 || resp.Economics.ByProfile[0].ProfileName != "ds-main" {
		t.Fatalf("unexpected by_profile: %+v", resp.Economics.ByProfile)
	}
	if resp.PrefixPacer.DefaultMaxInFlight <= 0 {
		t.Fatalf("expected PrefixPacer snapshot populated, got %+v", resp.PrefixPacer)
	}
}

func TestProbeCacheStickinessValidation(t *testing.T) {
	s := &Server{m: &Manager{}}

	// Invalid JSON body -> 400.
	w := httptest.NewRecorder()
	s.probeCacheStickiness(w, httptest.NewRequest("POST", "/api/diagnostics/cache/probe", bytes.NewBufferString("{bad")))
	if w.Code != 400 {
		t.Fatalf("invalid json status=%d, want 400", w.Code)
	}

	// No default profile and no in-memory API key -> 400.
	w2 := httptest.NewRecorder()
	s.probeCacheStickiness(w2, httptest.NewRequest("POST", "/api/diagnostics/cache/probe", bytes.NewBufferString("{}")))
	if w2.Code != 400 {
		t.Fatalf("missing key status=%d, want 400 (body=%s)", w2.Code, w2.Body.String())
	}
}

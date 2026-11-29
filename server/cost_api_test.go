package server

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func TestLLMPriceOffpeakCalendarAndHolidaysAPI(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("database unavailable (%v) — skipping", err)
	}
	if m.pg == nil {
		t.Skip("postgres unavailable — skipping")
	}
	t.Cleanup(func() { _ = m.Close() })
	td := t.TempDir()
	s := New(context.Background(), m, td, td, td)
	h := s.Handler()
	tok, err := signJWT(s.auth.signKey.get())
	if err != nil {
		t.Fatal(err)
	}

	do := func(method, path string, body any) (int, map[string]any) {
		var r *http.Request
		if body != nil {
			b, _ := json.Marshal(body)
			r = httptest.NewRequest(method, path, bytes.NewReader(b))
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		r.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	oldPrices, _ := m.pg.ListLLMPrices()
	t.Cleanup(func() {
		restore := make([]db.LLMPrice, 0, len(oldPrices))
		for _, p := range oldPrices {
			restore = append(restore, *p)
		}
		_ = m.pg.ReplaceLLMPrices(restore)
		_, _ = m.pg.Exec(`DELETE FROM llm_usage WHERE task_id='cost-api-calendar-task'`)
		_, _ = m.pg.Exec(`DELETE FROM llm_holiday_calendar WHERE day='2028-01-15'::date`)
	})

	// 1. Seeded holidays (2025-2027) must be listable via /api/llm/holidays?year=2026
	code, out := do("GET", "/api/llm/holidays?year=2026", nil)
	if code != 200 {
		t.Fatalf("GET /api/llm/holidays failed: %d %v", code, out)
	}
	items, _ := out["items"].([]any)
	if len(items) == 0 {
		t.Fatalf("expected seeded 2026 holidays, got %v", out)
	}

	// 2. Add and delete custom holiday date (e.g. 2028-01-15)
	code, _ = do("POST", "/api/llm/holidays", map[string]any{
		"day":  "2028-01-15",
		"kind": "holiday",
		"name": "测试自定义节假日",
	})
	if code != 200 {
		t.Fatalf("POST /api/llm/holidays failed: %d", code)
	}
	code, out = do("GET", "/api/llm/holidays?year=2028", nil)
	if code != 200 || len(out["items"].([]any)) != 1 {
		t.Fatalf("expected 1 custom 2028 holiday, got %d %v", code, out)
	}
	code, _ = do("DELETE", "/api/llm/holidays/2028-01-15", nil)
	if code != 200 {
		t.Fatalf("DELETE /api/llm/holidays failed: %d", code)
	}

	// 3. Save LLM price with weekend + CN holiday rules and verify round-trip + CostSummary
	code, out = do("PUT", "/api/llm/prices", map[string]any{
		"items": []map[string]any{{
			"model":                          "deepseek-chat-test",
			"input_per_million":              10,
			"output_per_million":             20,
			"cache_read_per_million":         1,
			"cache_write_per_million":        0,
			"offpeak_windows":                []map[string]string{{"start": "00:30", "end": "08:30"}},
			"offpeak_timezone":               "Asia/Shanghai",
			"offpeak_weekends":               true,
			"offpeak_cn_holidays":            true,
			"offpeak_cn_workdays_as_weekend": false,
			"offpeak_input_per_million":      4,
			"offpeak_output_per_million":     8,
			"offpeak_cache_read_per_million": 0.5,
		}},
	})
	if code != 200 {
		t.Fatalf("PUT /api/llm/prices failed: %d %v", code, out)
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if err := m.pg.InsertLLMUsage(&db.LLMUsage{
		TaskID: "cost-api-calendar-task", Worker: "w-holiday", Model: "deepseek-chat-test",
		InputTokens: 1_000_000, OutputTokens: 500_000,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.pg.Exec(`UPDATE llm_usage SET ts=$1 WHERE task_id='cost-api-calendar-task'`,
		time.Date(2026, 10, 2, 15, 0, 0, 0, loc).UTC()); err != nil {
		t.Fatal(err)
	}
	code, sumOut := do("GET", "/api/costs?days=3650", nil)
	if code != 200 {
		t.Fatalf("GET /api/costs failed: %d", code)
	}
	byModel, _ := sumOut["by_model"].([]any)
	found := false
	for _, raw := range byModel {
		row, _ := raw.(map[string]any)
		if row["model"] == "deepseek-chat-test" {
			found = true
			if math.Abs(row["offpeak_cost_usd"].(float64)-8) > 0.0001 {
				t.Fatalf("expected 2026-10-02 15:00 to use offpeak rate ($8), got %v", row)
			}
		}
	}
	if !found {
		t.Fatalf("deepseek-chat-test missing in /api/costs response: %v", byModel)
	}
}

package db

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"
)

func TestCacheEconomicsAggregation(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	taskID := fmt.Sprintf("econ-test-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM llm_usage WHERE task_id=$1`, taskID)
	})

	rows := []*LLMUsage{
		{TaskID: taskID, Worker: "worker", SessionID: "s1", Model: "deepseek-chat", ProfileName: "p1", InputTokens: 10000, OutputTokens: 200, CacheRead: 0, Status: "ok"},
		{TaskID: taskID, Worker: "worker", SessionID: "s1", Model: "deepseek-chat", ProfileName: "p1", InputTokens: 10000, OutputTokens: 300, CacheRead: 9000, Status: "ok"},
		{TaskID: taskID, Worker: "worker", SessionID: "s2", Model: "deepseek-chat", ProfileName: "p1", InputTokens: 10000, OutputTokens: 500, CacheRead: 8000, Status: "ok"},
	}
	for _, r := range rows {
		if err := d.InsertLLMUsage(r); err != nil {
			t.Fatal(err)
		}
	}

	summary, err := d.CacheEconomics(context.Background(), taskID, 24)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Calls != 3 || summary.Sessions != 2 {
		t.Fatalf("calls=%d sessions=%d, want 3/2", summary.Calls, summary.Sessions)
	}
	if math.Abs(summary.AvgTurnsPerSession-1.5) > 0.001 {
		t.Fatalf("avg_turns_per_session=%.4f, want 1.5", summary.AvgTurnsPerSession)
	}
	if summary.CacheHitTokens != 17000 || summary.CacheMissTokens != 13000 || summary.OutputTokens != 1000 {
		t.Fatalf("unexpected token breakdown: %+v", summary)
	}
	wantHitRate := 17000.0 / 30000.0
	if math.Abs(summary.CacheHitRate-wantHitRate) > 0.001 {
		t.Fatalf("cache_hit_rate=%.4f, want %.4f", summary.CacheHitRate, wantHitRate)
	}
	wantOutRatio := 1000.0 / 31000.0
	if math.Abs(summary.OutputTokenRatio-wantOutRatio) > 0.001 {
		t.Fatalf("output_token_ratio=%.4f, want %.4f", summary.OutputTokenRatio, wantOutRatio)
	}
	if len(summary.ByProfile) != 1 || summary.ByProfile[0].ProfileName != "p1" {
		t.Fatalf("unexpected by_profile: %+v", summary.ByProfile)
	}
}

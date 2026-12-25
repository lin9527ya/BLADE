package db

import (
	"encoding/json"
	"testing"
	"time"
)

func TestFilterPrioritizedHintsProtectsHumanHintsAndCapsExpiredSystemHints(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	mk := func(id int64, prio int, payload map[string]any) *Node {
		raw, _ := json.Marshal(payload)
		return &Node{ID: id, Kind: KindHint, State: StateHintActive, Priority: prio, Payload: raw}
	}

	nodes := []*Node{
		// Human hints (unlabeled legacy & explicit human) must NEVER expire or be evicted.
		mk(1, 1, map[string]any{"text": "人工指令 A", "expires_at": now.Add(-time.Hour).Format(time.RFC3339)}),
		mk(2, 1, map[string]any{"text": "人工指令 B", "source": HintSourceHuman}),
		// Expired system hint must be dropped.
		mk(3, 10, map[string]any{"text": "过期系统提示", "source": HintSourceKnowledge, "expires_at": now.Add(-time.Minute).Format(time.RFC3339)}),
		// 6 live system hints with varying priorities -> must keep top 5 only.
		mk(10, 6, map[string]any{"text": "ks 1", "source": HintSourceKnowledge, "expires_at": now.Add(time.Hour).Format(time.RFC3339)}),
		mk(11, 10, map[string]any{"text": "hostile", "source": HintSourceHostile, "expires_at": now.Add(time.Hour).Format(time.RFC3339)}),
		mk(12, 7, map[string]any{"text": "stag 1", "source": HintSourceStagnation, "expires_at": now.Add(time.Hour).Format(time.RFC3339)}),
		mk(13, 6, map[string]any{"text": "ks 2", "source": HintSourceKnowledge, "expires_at": now.Add(time.Hour).Format(time.RFC3339)}),
		mk(14, 8, map[string]any{"text": "tms", "source": HintSourceTMS, "expires_at": now.Add(time.Hour).Format(time.RFC3339)}),
		mk(15, 5, map[string]any{"text": "low prio", "source": HintSourceKnowledge, "expires_at": now.Add(time.Hour).Format(time.RFC3339)}),
	}

	got := FilterPrioritizedHints(nodes, 10, 5, now)
	if len(got) != 7 { // 2 human + 5 system
		t.Fatalf("expected 2 human + 5 system hints = 7, got %d", len(got))
	}
	if got[0].ID != 1 || got[1].ID != 2 {
		t.Fatalf("human hints must stay first in order, got IDs %d, %d", got[0].ID, got[1].ID)
	}
	// Highest priority system hint must be #11 (hostile, prio=10), followed by #14 (8), #12 (7), #13 (6, newer), #10 (6).
	wantSys := []int64{11, 14, 12, 13, 10}
	for i, wantID := range wantSys {
		if got[2+i].ID != wantID {
			t.Fatalf("system slot %d: got #%d, want #%d", i, got[2+i].ID, wantID)
		}
	}
}

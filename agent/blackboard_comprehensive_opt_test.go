package agent

import (
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestPinnedNodesNeverFoldIntoColdDigest(t *testing.T) {
	g := newColdGraph(
		[]cgNode{
			{ID: 1, Kind: db.KindIntent, State: "done"},
			{ID: 2, Kind: db.KindFact, State: "confirmed", Pinned: true},
			{ID: 3, Kind: db.KindFact, State: "confirmed", Pinned: false},
		},
		[]cgEdge{
			{From: 1, Rel: db.RelYields, To: 2},
			{From: 1, Rel: db.RelYields, To: 3},
		},
	)
	hot := g.hotSet()
	cold := g.structuralCold(hot)
	if cold[2] {
		t.Fatal("pinned fact #2 must never be eligible for cold-digest folding")
	}
	if !cold[1] || !cold[3] {
		t.Fatalf("expected unpinned settled nodes #1 and #3 in structuralCold, got %+v", cold)
	}
}

func TestProjectionBudgetPreservesPinnedRows(t *testing.T) {
	rows := make([]map[string]any, 40)
	for i := range rows {
		rows[i] = map[string]any{
			"id":      i + 1,
			"summary": strings.Repeat("x", 1500),
		}
	}
	// Mark two rows near the tail as pinned; naive head slicing would drop them.
	rows[35]["pinned"] = true
	rows[39]["pinned"] = true

	out := map[string]any{"recent_facts": rows}
	applyProjectionBudgetWith(out, 12000)
	kept := out["recent_facts"].([]map[string]any)
	found36, found40 := false, false
	for _, r := range kept {
		switch r["id"] {
		case 36:
			found36 = true
		case 40:
			found40 = true
		}
	}
	if !found36 || !found40 {
		t.Fatalf("pinned rows #36 and #40 must survive budget trimming; kept count=%d", len(kept))
	}
}

func TestRenderWorkerScopedContextAndCheckpointProjection(t *testing.T) {
	view := &db.WorkerScopedView{
		IntentID: 42,
		Checkpoint: map[string]any{
			"summary":        "completed login bypass check",
			"next_steps":     []any{"probe /api/admin/export"},
			"open_questions": []any{"does role header bypass RBAC?"},
		},
		LocalFacts: []db.ScopedFact{
			{ID: 11, Kind: db.KindFact, Confidence: "observed", Polarity: "positive", Summary: "JWT uses HS256"},
		},
		AreaDeadEnds: []db.AreaDeadEnd{
			{ID: 7, Kind: db.KindFact, Summary: "SQLi on /login excluded", Limitations: "prepared statement", Endpoint: "/login"},
		},
		Hypotheses: []db.ScopedHypothesis{
			{ID: 15, State: "open", Summary: "weak JWT secret", Supports: 1, Refutes: 0},
		},
	}
	rendered := renderWorkerScopedContext(view)
	for _, want := range []string{
		"上次保存的检查点 Checkpoint",
		"completed login bypass check",
		"本方向 2 跳因果前提",
		"JWT uses HS256",
		"同资产/同路线已证实死胡同",
		"SQLi on /login excluded",
		"prepared statement",
		"weak JWT secret",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("scoped worker view missing %q:\n%s", want, rendered)
		}
	}

	slim := slimIntentSummary(map[string]any{
		"id":      42,
		"state":   "running",
		"summary": "test",
		"pinned":  true,
		"checkpoint": map[string]any{
			"summary":    "halfway through",
			"next_steps": []any{"check export"},
		},
		"result": map[string]any{
			"status":  "partial",
			"summary": "found leak, verifying scope",
		},
	})
	if slim["pinned"] != true {
		t.Fatalf("expected pinned=true in slimIntentSummary: %+v", slim)
	}
	if cp, ok := slim["checkpoint"].(map[string]any); !ok || cp["summary"] != "halfway through" {
		t.Fatalf("expected checkpoint in slimIntentSummary: %+v", slim)
	}
	if res, ok := slim["result"].(map[string]any); !ok || res["status"] != "partial" {
		t.Fatalf("expected result in slimIntentSummary: %+v", slim)
	}
}

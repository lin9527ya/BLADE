package agent

import "testing"

func TestDiffFullReconcileViewPrunesUnchangedSections(t *testing.T) {
	p := NewPlanner(&recordingProvider{text: "ok"}, "m", t.TempDir(), nil, 0, 4)
	first := map[string]any{
		"revision": "1", "change_cursor": "ev2:1:e:1",
		"goals": []map[string]any{{"id": 1}}, "recent_facts": []map[string]any{{"id": 2, "summary": "a"}},
	}
	if _, unchanged := p.diffFullReconcileView(first); len(unchanged) != 0 {
		t.Fatalf("first snapshot should send everything: %v", unchanged)
	}
	second := map[string]any{
		"revision": "2", "change_cursor": "ev2:1:e:2",
		"goals": []map[string]any{{"id": 1}}, "recent_facts": []map[string]any{{"id": 3, "summary": "b"}},
	}
	pruned, unchanged := p.diffFullReconcileView(second)
	if len(unchanged) != 1 || unchanged[0] != "goals" {
		t.Fatalf("unchanged=%v", unchanged)
	}
	if _, ok := pruned["goals"]; ok {
		t.Fatal("unchanged goals should be pruned")
	}
	if _, ok := pruned["recent_facts"]; !ok {
		t.Fatal("changed recent_facts must be sent")
	}
	if _, ok := pruned["revision"]; !ok {
		t.Fatal("cursor/revision must always be sent")
	}
	if _, ok := first["goals"]; !ok {
		t.Fatal("original map must not be mutated")
	}
}

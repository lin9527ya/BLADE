package db

import (
	"strconv"
	"testing"
)

func TestNodePayloadSchemaStampedAndSemanticDiffCoalesced(t *testing.T) {
	d, st := intentLeaseFixture(t)
	id, err := st.AddNode(KindFact, map[string]any{"summary": "old summary", "confidence": "observed"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	var version string
	if err := d.QueryRow(`SELECT payload->>'schema_version' FROM exploration_nodes WHERE id=$1`, id).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != "1" {
		t.Fatalf("payload schema_version=%q, want 1", version)
	}
	base, err := st.BlackboardVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE exploration_nodes SET payload=payload||'{"summary":"mid summary"}'::jsonb WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE exploration_nodes SET payload=payload||'{"summary":"new summary","confidence":"inferred"}'::jsonb, state='dismissed' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	page, err := st.BlackboardChanges(t.Context(), base.Cursor(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Changes) != 1 {
		t.Fatalf("two updates to one node should coalesce into one event, got %d: %+v", len(page.Changes), page.Changes)
	}
	c := page.Changes[0]
	if c.Operation != "update" || c.After != "dismissed" {
		t.Fatalf("unexpected coalesced event: %+v", c)
	}
	sum, _ := c.SemanticDiff["summary"].(map[string]any)
	if sum == nil || sum["old"] != "old summary" || sum["new"] != "new summary" {
		t.Fatalf("semantic diff lost first-old/last-new summary: %+v", c.SemanticDiff)
	}
	conf, _ := c.SemanticDiff["confidence"].(map[string]any)
	if conf == nil || conf["new"] != "inferred" {
		t.Fatalf("semantic diff missing confidence change: %+v", c.SemanticDiff)
	}
	if want := strconv.FormatInt(base.Revision+1, 10); page.Revision != want {
		t.Fatalf("one coalesced event should advance revision once: got %s, want %s", page.Revision, want)
	}
}

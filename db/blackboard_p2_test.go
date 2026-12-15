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

func TestFlushOneRevisionPerTransactionAndEv1Resync(t *testing.T) {
	d, st := intentLeaseFixture(t)
	a, err := st.AddNode(KindFact, map[string]any{"summary": "a"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.AddNode(KindFact, map[string]any{"summary": "b"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	before, err := st.BlackboardVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE exploration_nodes SET payload=payload||'{"summary":"a2"}'::jsonb WHERE id=$1`, a); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE exploration_nodes SET payload=payload||'{"summary":"b2"}'::jsonb WHERE id=$1`, b); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	after, err := st.BlackboardVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision != before.Revision+1 || after.EventSeq != before.EventSeq+2 {
		t.Fatalf("one tx with two objects: revision %d->%d event_seq %d->%d", before.Revision, after.Revision, before.EventSeq, after.EventSeq)
	}
	page, err := st.BlackboardChanges(t.Context(), before.Cursor(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if page.Resync || len(page.Changes) != 2 || page.Revision != strconv.FormatInt(after.Revision, 10) {
		t.Fatalf("unexpected page: %+v", page)
	}
	for _, c := range page.Changes {
		if c.Revision != page.Revision {
			t.Fatalf("events in one tx must share revision: %+v", c)
		}
	}
	oldCursor := "ev1:" + strconv.FormatInt(st.ID(), 10) + ":" + before.Epoch + ":" + strconv.FormatInt(before.Revision, 10)
	resync, err := st.BlackboardChanges(t.Context(), oldCursor, 10)
	if err != nil || !resync.Resync {
		t.Fatalf("ev1 cursor should force resync: %+v err=%v", resync, err)
	}
}

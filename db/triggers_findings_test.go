package db

import (
	"context"
	"testing"
)

func TestNewFindingsSinceOnlyConfirmedOrHigh(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	task, err := d.CreateTask("finding trigger filter", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	s := d.Exploration(task.ExplorationID)
	ctx := context.Background()
	mk := func(class, summary, confidence string) *RecordedFinding {
		t.Helper()
		rec, err := s.RecordFinding(ctx, RecordFindingInput{
			TaskID: task.ID, ExplorationID: task.ExplorationID,
			VulnClass: class, Severity: SeverityLow, Summary: summary,
			Confidence: confidence, Worker: "worker",
		})
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	candidate := mk("xss", "pending low candidate", ConfidenceLow)
	high := mk("sqli", "pending high confidence", ConfidenceHigh)
	confirmed := mk("idor", "confirmed low", ConfidenceLow)
	if _, err := d.SetFindingStatus(confirmed.FindingID, FindingConfirmed); err != nil {
		t.Fatal(err)
	}
	closed := mk("ssrf", "ruled out high", ConfidenceHigh)
	if _, err := d.SetFindingStatus(closed.FindingID, FindingRuledOut); err != nil {
		t.Fatal(err)
	}
	events, err := d.NewFindingsSince(0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for _, ev := range events {
		seen[ev.NodeID] = true
	}
	if seen[candidate.NodeID] {
		t.Fatal("pending low-confidence candidate must not fire a finding trigger")
	}
	if !seen[high.NodeID] || !seen[confirmed.NodeID] {
		t.Fatalf("high-confidence/confirmed findings missing: %+v", seen)
	}
	if seen[closed.NodeID] {
		t.Fatal("ruled-out finding must not fire even when its confidence label was high")
	}
}

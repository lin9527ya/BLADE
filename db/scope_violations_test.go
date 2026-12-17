package db

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestScopeViolationsRecordCountList(t *testing.T) {
	d, _ := openFixesTestDB(t)
	task, err := d.CreateTaskWithOptions(fmt.Sprintf("scope-viol-%d", time.Now().UnixNano()), "goal", TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	// Invalid task id is a no-op.
	if err := d.RecordScopeViolation(context.Background(), 0, "scope_gate", "evil.example", "x"); err != nil {
		t.Fatal(err)
	}
	// Long target/detail are clipped.
	longTarget := strings.Repeat("t", 700)
	longDetail := strings.Repeat("d", 1500)
	if err := d.RecordScopeViolation(context.Background(), task.ID, "scope_gate", longTarget, longDetail); err != nil {
		t.Fatal(err)
	}
	d.RecordScopeViolationBestEffort(task.ID, "scope_gate", "evil.example", "decision=deny")

	rows, err := d.ListScopeViolations(task.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d: %+v", len(rows), rows)
	}
	if len([]rune(rows[0].Target)) > 512 || len([]rune(rows[1].Detail)) > 1000 {
		t.Fatalf("violation text not clipped: %+v", rows)
	}
	if rows[0].Target != "evil.example" {
		t.Fatalf("newest row not first: %+v", rows)
	}

	n, err := d.CountScopeViolationsSince(task.ID, time.Now().Add(-time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("count last hour = %d (err=%v), want 2", n, err)
	}
	// Move one row outside the window; count must drop.
	if _, err := d.Exec(`UPDATE scope_violations SET created_at=now()-interval '25 hours' WHERE id=$1`, rows[1].ID); err != nil {
		t.Fatal(err)
	}
	n, err = d.CountScopeViolationsSince(task.ID, time.Now().Add(-24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("count last 24h = %d (err=%v), want 1", n, err)
	}
	if empty, err := d.ListScopeViolations(0, 10); err != nil || len(empty) != 0 {
		t.Fatalf("taskID 0 should be empty: %+v err=%v", empty, err)
	}
}

package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDeleteMainSessionCleansActivitiesPreservesTokensAndRejectsBase(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer d.Close()

	expID, err := d.CreateExploration("main session delete", "cleanup segment and preserve rolled-up tokens")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	store := d.Exploration(expID)

	if ok, err := store.MainSessionExists(0); err != nil || !ok {
		t.Fatalf("MainSessionExists(0) = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := store.MainSessionExists(-1); err != nil || ok {
		t.Fatalf("MainSessionExists(-1) = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := store.MainSessionExists(1); err != nil || ok {
		t.Fatalf("MainSessionExists(1) = (%v, %v), want (false, nil)", ok, err)
	}

	if _, _, err := store.DeleteMainSession(0); !errors.Is(err, ErrInvalidMainSessionDelete) {
		t.Fatalf("DeleteMainSession(0) err = %v, want ErrInvalidMainSessionDelete", err)
	}
	if deleted, cur, err := store.DeleteMainSession(99); err != nil || deleted || cur != 0 {
		t.Fatalf("DeleteMainSession(99) = (%v, %d, %v), want (false, 0, nil)", deleted, cur, err)
	}

	m1, err := store.NewMainSession()
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.NewMainSession()
	if err != nil {
		t.Fatal(err)
	}
	if m1.Seq != 1 || m2.Seq != 2 {
		t.Fatalf("unexpected seqs: m1=%+v m2=%+v", m1, m2)
	}
	for _, seq := range []int{1, 2} {
		if ok, err := store.MainSessionExists(seq); err != nil || !ok {
			t.Fatalf("MainSessionExists(%d) = (%v, %v), want (true, nil)", seq, ok, err)
		}
	}

	intPtr := func(v int) *int { return &v }
	seg0, seg1, seg2 := 0, 1, 2
	now := time.Now().UTC()
	dayA := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.UTC).AddDate(0, 0, -3)
	dayB := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.UTC).AddDate(0, 0, -1)

	appendSegAct := func(worker, kind, summary string, seg *int, at *time.Time, in, out, read, write *int) {
		t.Helper()
		id, aerr := store.AppendActivity(Activity{
			Worker: worker, Kind: kind, Summary: summary, MainSeg: seg,
			InputTokens: in, OutputTokens: out, CacheReadTokens: read, CacheWriteTokens: write,
		})
		if aerr != nil {
			t.Fatal(aerr)
		}
		if at != nil {
			if _, uerr := d.Exec(`UPDATE activity SET created_at=$1 WHERE id=$2`, *at, id); uerr != nil {
				t.Fatal(uerr)
			}
		}
	}

	// Base segment 0 + planner rows must remain untouched.
	appendSegAct("mainagent", "user", "base prompt", &seg0, nil, nil, nil, nil, nil)
	appendSegAct("mainagent", "result", "base done", &seg0, &dayA, intPtr(50), intPtr(5), intPtr(10), intPtr(2))
	appendSegAct("planner", "text", "planner step", nil, nil, nil, nil, nil, nil)

	// Extra segment 1 has cumulative usage + authoritative result + trailing interrupted usage.
	appendSegAct("mainagent", "user", "seg1 prompt", &seg1, nil, nil, nil, nil, nil)
	appendSegAct("mainagent", "usage", "", &seg1, &dayA, intPtr(999), intPtr(999), intPtr(999), intPtr(999))
	appendSegAct("mainagent", "result", "seg1 run1", &seg1, &dayA, intPtr(120), intPtr(30), intPtr(40), intPtr(10))
	appendSegAct("mainagent", "usage", "", &seg1, &dayB, intPtr(20), intPtr(5), intPtr(0), intPtr(0))

	// Extra segment 2 has user activity only.
	appendSegAct("mainagent", "user", "seg2 prompt", &seg2, nil, nil, nil, nil, nil)

	deleted, cur, err := store.DeleteMainSession(2)
	if err != nil || !deleted || cur != 1 {
		t.Fatalf("DeleteMainSession(2) = (%v, %d, %v), want (true, 1, nil)", deleted, cur, err)
	}
	if gotCur, err := store.CurrentMainSeg(); err != nil || gotCur != 1 {
		t.Fatalf("CurrentMainSeg() = (%d, %v), want (1, nil)", gotCur, err)
	}

	deleted, cur, err = store.DeleteMainSession(1)
	if err != nil || !deleted || cur != 0 {
		t.Fatalf("DeleteMainSession(1) = (%v, %d, %v), want (true, 0, nil)", deleted, cur, err)
	}
	if ok, err := store.MainSessionExists(1); err != nil || ok {
		t.Fatalf("MainSessionExists(1) after delete = (%v, %v), want (false, nil)", ok, err)
	}
	sessions, err := store.ListMainSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Seq != 0 {
		t.Fatalf("ListMainSessions() after deleting extras = %+v, want only seq=0", sessions)
	}

	for _, s := range []int{1, 2} {
		var cnt int
		if err := d.QueryRow(`SELECT COUNT(*) FROM activity WHERE exploration_id=$1 AND worker='mainagent' AND main_seg=$2`, expID, s).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		if cnt != 0 {
			t.Fatalf("main_seg=%d left %d activities behind", s, cnt)
		}
	}

	acts0, _, err := store.ActivityPage(ActivitySessionFilter{Main: true, MainSeg: &seg0}, 0, 20)
	if err != nil || len(acts0) != 2 {
		t.Fatalf("seg0 activities = (%d, %v), want 2", len(acts0), err)
	}
	actsPlanner, _, err := store.ActivityPage(ActivitySessionFilter{Worker: "planner"}, 0, 20)
	if err != nil || len(actsPlanner) != 1 {
		t.Fatalf("planner activities = (%d, %v), want 1", len(actsPlanner), err)
	}

	total, err := store.TokenTotal()
	if err != nil {
		t.Fatal(err)
	}
	// Expected total: seg0 (50/5/10/2) + seg1 run1 (120/30/40/10) + seg1 trailing (20/5/0/0)
	if total.InputTokens != 190 || total.OutputTokens != 40 || total.CacheReadTokens != 50 || total.CacheWriteTokens != 12 {
		t.Fatalf("unexpected TokenTotal after DeleteMainSession: %+v", total)
	}

	snap, err := store.TokenSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	snapBySession := map[string]SessionTokenSnapshot{}
	for _, s := range snap.Sessions {
		snapBySession[s.Session] = s
	}
	if _, leaked := snapBySession["main:1"]; leaked {
		t.Fatalf("deleted main:1 leaked into TokenSnapshot sessions: %+v", snapBySession)
	}
	if got := snapBySession["main:0"]; got.InputTokens != 50 || got.OutputTokens != 5 || got.CacheReadTokens != 10 || got.CacheWriteTokens != 2 {
		t.Fatalf("expected main:0 snapshot {50 5 10 2}, got %+v", got)
	}
	if snap.Total != (TokenCounts{InputTokens: 190, OutputTokens: 40, CacheReadTokens: 50, CacheWriteTokens: 12}) {
		t.Fatalf("expected TokenSnapshot total {190 40 50 12}, got %+v", snap.Total)
	}

	bySession, err := store.TokenStatsBySession()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range bySession {
		if s.Session == "main:1" || s.Session == "main:2" {
			t.Fatalf("deleted segment leaked into TokenStatsBySession: %+v", bySession)
		}
	}

	var rollupCount int
	if err := d.QueryRow(`SELECT COUNT(*) FROM activity
		WHERE exploration_id=$1 AND worker='token-ledger' AND kind='result'
		  AND metadata->>'deleted_main_seg'='1'`, expID).Scan(&rollupCount); err != nil {
		t.Fatal(err)
	}
	if rollupCount != 2 {
		t.Fatalf("token-ledger rows for deleted_main_seg=1 = %d, want 2 (dayA + dayB)", rollupCount)
	}

	// Second delete is idempotent and does not double-count tokens.
	deleted, cur, err = store.DeleteMainSession(1)
	if err != nil || deleted || cur != 0 {
		t.Fatalf("second DeleteMainSession(1) = (%v, %d, %v), want (false, 0, nil)", deleted, cur, err)
	}
	totalAfterRetry, err := store.TokenTotal()
	if err != nil {
		t.Fatal(err)
	}
	if totalAfterRetry != total {
		t.Fatalf("TokenTotal changed on retry delete: got %+v, want %+v", totalAfterRetry, total)
	}
}

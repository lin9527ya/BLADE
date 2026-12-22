package db

import (
	"testing"
	"time"
)

func TestAPITokenTouchThrottle(t *testing.T) {
	const hash = "test-throttle-hash-0001"
	t0 := time.Now()
	if !shouldTouchAPIToken(hash, t0) {
		t.Fatal("first touch should be allowed")
	}
	if shouldTouchAPIToken(hash, t0.Add(10*time.Second)) {
		t.Fatal("second touch within 60s should be throttled")
	}
	if !shouldTouchAPIToken(hash, t0.Add(61*time.Second)) {
		t.Fatal("touch after 60s should be allowed again")
	}
}

func TestConfiguredPGPoolLimits(t *testing.T) {
	t.Setenv("BLADE_PG_MAX_CONNS", "64")
	t.Setenv("BLADE_PG_MAX_IDLE_CONNS", "16")
	open, idle := configuredPGPoolLimits()
	if open != 64 || idle != 16 {
		t.Fatalf("got open=%d idle=%d want 64/16", open, idle)
	}
	t.Setenv("BLADE_PG_MAX_CONNS", "999")
	t.Setenv("BLADE_PG_MAX_IDLE_CONNS", "999")
	open, idle = configuredPGPoolLimits()
	if open != 200 || idle != 200 {
		t.Fatalf("expected clamping to 200/200, got %d/%d", open, idle)
	}
}

func TestRetentionFilterSupportsContentArtifacts(t *testing.T) {
	col, where, args, err := retentionFilter(RetentionContentArtifacts, time.Now(), nil, []int64{7})
	if err != nil {
		t.Fatal(err)
	}
	if col != "created_at" || where == "" || len(args) != 2 {
		t.Fatalf("unexpected filter: col=%q where=%q args=%v", col, where, args)
	}
	if key := retentionKeyCol(RetentionContentArtifacts); key != "ctid" {
		t.Fatalf("retentionKeyCol(content_artifacts)=%q want ctid", key)
	}
}

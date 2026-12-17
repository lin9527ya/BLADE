package db

import "testing"

func TestInvocationStatusAndDigest(t *testing.T) {
	if got := invocationStatus(0, false, false); got != "not_started" {
		t.Fatalf("status = %q", got)
	}
	if got := invocationStatus(5, true, true); got != "failed" {
		t.Fatalf("status = %q", got)
	}
	if got := invocationStatus(5, false, true); got != "succeeded" {
		t.Fatalf("status = %q", got)
	}
	if digestString("") != "" || len(digestString("abc")) != 64 {
		t.Fatal("digest invariant broken")
	}
}

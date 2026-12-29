package server

import "testing"

func TestCVEDispatchCapBalancesWorkersAndFailsOpen(t *testing.T) {
	// With 5 workers and non-CVE work ready: at most 1 known-CVE worker,
	// and at most 2 combined auxiliary (playbook_validation + known-CVE) workers,
	// preserving >=3 workers for non-CMS target-native testing.
	if got := cveDispatchCap(5, 3); got != 1 {
		t.Fatalf("cveDispatchCap(5, 3) = %d, want 1", got)
	}
	if got := combinedAuxDispatchCap(5, 3); got != 2 {
		t.Fatalf("combinedAuxDispatchCap(5, 3) = %d, want 2", got)
	}
	if got := cveDispatchCap(6, 4); got != 2 {
		t.Fatalf("cveDispatchCap(6, 4) = %d, want 2", got)
	}
	// Single worker prioritizes non-CVE work when ready.
	if got := cveDispatchCap(1, 2); got != 0 {
		t.Fatalf("cveDispatchCap(1, 2) = %d, want 0", got)
	}
	// Fail-open: when NO non-CVE intents are claimable, workers never sit idle.
	if got := cveDispatchCap(5, 0); got != 5 {
		t.Fatalf("cveDispatchCap(5, 0) = %d, want 5 (fail-open)", got)
	}
	if got := combinedAuxDispatchCap(5, 0); got != 5 {
		t.Fatalf("combinedAuxDispatchCap(5, 0) = %d, want 5 (fail-open)", got)
	}
}

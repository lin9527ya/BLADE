package server

import "testing"

// TestAutoRetestMinSeverity pins the retest gate: medium and above only.
// Low/info findings used to get a full retest conversation each, which burns an
// LLM session per non-actionable finding.
func TestAutoRetestMinSeverity(t *testing.T) {
	cases := map[string]bool{
		"critical": true, "high": true, "medium": true, "MEDIUM": true, " high ": true,
		"low": false, "info": false, "informational": false, "": false,
	}
	for sev, want := range cases {
		if got := autoRetestMinSeverity(sev); got != want {
			t.Fatalf("autoRetestMinSeverity(%q)=%v want %v", sev, got, want)
		}
	}
}

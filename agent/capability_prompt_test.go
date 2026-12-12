package agent

import (
	"strings"
	"testing"
)

// Capability goals must not be driven by information-only/reachability work.
func TestPlannerPromptCapabilityProgressBoundary(t *testing.T) {
	p := plannerSystem("拿到 RCE 并执行 id/whoami", "/d", "/w")
	for _, want := range []string{
		"能力型目标", "capability_gap=true", "info/surface", "medium",
		"standby", "不是进展", "access/credential/foothold",
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("planner prompt missing capability boundary %q", want)
		}
	}
}

package agent

import (
	"strings"
	"testing"
)

// Capability goals must require real capability proof (high/critical confirmed finding or active foothold/credential).
func TestPlannerPromptCapabilityProgressBoundary(t *testing.T) {
	p := plannerSystem("拿到 RCE 并执行 id/whoami", "/d", "/w")
	for _, want := range []string{
		"能力型目标", "high/critical confirmed finding", "active", "据点/凭据",
		"standby_target", "事实标签只是线索",
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("planner prompt missing capability boundary %q", want)
		}
	}
}

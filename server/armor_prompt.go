package server

import (
	"strings"

	"github.com/lin9527ya/blade/agent"
)

// armorCue returns the code-owned armor block for the four targeted agents
// (planner, mainagent, pentest, auto). The text and the top-of-system
// prepend live in agent/armor_prompt.go so prompt append and provider wrapper
// share one source. BLADE_ARMOR=0 disables both.
func armorCue(agentKey string) string {
	return agent.ArmorCue(agentKey)
}

// appendArmorCue puts the armor block after the DB-stored append segment and
// before the code-owned tails. The DB segment stays first so operator or
// benchmark instructions are not silently reordered.
func appendArmorCue(agentKey, appendText string) string {
	cue := armorCue(agentKey)
	if cue == "" {
		return appendText
	}
	if s := strings.TrimSpace(appendText); s != "" {
		return s + "\n\n" + cue
	}
	return cue
}

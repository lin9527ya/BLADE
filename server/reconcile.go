package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"strings"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/traffic"
)

// reconcileManagedPrompt upgrades a platform-owned prompt body to the current
// code default. User-owned bodies (origin=user) are never touched. An empty
// system body is the append-only form: it deliberately follows the built-in
// body at render time, so reconciliation must leave it empty instead of
// materializing a new version on every startup.
func reconcileManagedPrompt(pg *db.DB, agentKey, target string) {
	if pg == nil || strings.TrimSpace(target) == "" {
		return
	}
	a, err := pg.GetAgentByKey(agentKey)
	if err != nil || a == nil {
		return
	}
	cur, err := pg.CurrentPrompt(a.ID)
	if err != nil {
		log.Printf("[prompts] read %s failed, skip reconcile: %v", agentKey, err)
		return
	}
	origin, err := pg.CurrentPromptOrigin(a.ID)
	if err != nil {
		log.Printf("[prompts] read %s origin failed, skip reconcile: %v", agentKey, err)
		return
	}
	if strings.TrimSpace(cur) == "" {
		if origin == "" { // no prompt version yet
			if _, err := pg.SavePromptWithAppendOrigin(a.ID, target, "", "内置默认", "system", "system"); err != nil {
				log.Printf("[prompts] seed %s failed: %v", agentKey, err)
			}
		}
		return // empty system body = append-only: keep it empty.
	}
	if origin != "system" {
		// A body that is byte-identical to the code default is managed by
		// definition, whatever wrote it last. Test fixtures and one-off scripts
		// flipped such rows to origin=user, which froze agents on an old version
		// because reconcile only upgrades system-owned bodies. Repair the row
		// once (re-saving the same text with system origin), then continue.
		if strings.TrimSpace(cur) == strings.TrimSpace(target) {
			appendText, aerr := pg.CurrentPromptAppend(a.ID)
			if aerr != nil {
				return
			}
			if _, serr := pg.SavePromptWithAppendOrigin(a.ID, target, appendText, "恢复代码默认正文的托管归属", "system", "system"); serr != nil {
				log.Printf("[prompts] %s origin repair failed: %v", agentKey, serr)
			} else {
				log.Printf("[prompts] %s origin repaired to system (body already equals code default)", agentKey)
			}
		}
		return
	}
	if strings.TrimSpace(cur) == strings.TrimSpace(target) {
		return
	}
	appendText, err := pg.CurrentPromptAppend(a.ID)
	if err != nil {
		log.Printf("[prompts] read %s append failed, skip reconcile: %v", agentKey, err)
		return
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(cur)))
	if _, err := pg.SavePromptWithAppendOrigin(a.ID, target, appendText, "同步代码内置正文", "system", "system"); err != nil {
		log.Printf("[prompts] reconcile %s failed: %v", agentKey, err)
		return
	}
	log.Printf("[prompts] %s body reconciled to code default (old sha=%s)", agentKey, hex.EncodeToString(sum[:8]))
}

// reconcileRuntimeProfiles is the last writer during startup. It runs after all
// agent/tool seeds, so no legacy reseed can overwrite a user's prompt afterwards.
func (s *Server) reconcileRuntimeProfiles() {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	targets := agent.BuiltinPromptSeeds()
	targets["reporter"] = agent.ReporterDefaultPrompt
	targets[db.SrcReportAgentKey] = agent.SrcReporterDefaultPrompt
	targets[db.FindingRetestAgentKey] = agent.RetesterDefaultPrompt
	for key, body := range targets {
		reconcileManagedPrompt(s.m.pg, key, body)
	}
	// Tool profile reconciliation is the other code-owned runtime profile.
	s.reconcilePlannerToolProfile()
	// Retire old code-owned tool rows that are no longer in any provider and are
	// not bound to any agent. Bound worker/host/traffic tools and custom tools are
	// deliberately left alone.
	if retired, err := s.m.pg.RetireUnknownSystemTools(s.knownSystemToolKeys()); err == nil && len(retired) > 0 {
		log.Printf("[tools] retired unknown unbound system tools: %v", retired)
	}
	s.recordPlannerRuntimeProfile()
}

func (s *Server) knownSystemToolKeys() []string {
	seen := map[string]bool{}
	add := func(tools []actool.CoreTool) {
		for _, t := range tools {
			if t != nil {
				seen[t.Name()] = true
			}
		}
	}
	for _, seed := range agent.BuiltinToolSeeds() {
		seen[seed.Key] = true
	}
	add(s.orchestrationTools())
	add(s.platformTools())
	add(s.intelTools())
	add(s.graphIngestTools())
	add(s.scanIngestTools())
	add(s.findingRetestTools())
	add(s.srcReportTools())
	add(s.findingCaseTools())
	add(traffic.SeedToolMetas())
	if host, _ := s.hostTools(); len(host) > 0 {
		add(host)
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	return out
}

func (s *Server) recordPlannerRuntimeProfile() {
	a, err := s.m.pg.GetAgentByKey("planner")
	if err != nil || a == nil {
		return
	}
	cur, _ := s.m.pg.CurrentPrompt(a.ID)
	origin, _ := s.m.pg.CurrentPromptOrigin(a.ID)
	sum := sha256.Sum256([]byte(cur))
	// Report the same key set reconciliation uses (built-in + server-seeded),
	// otherwise the profile claims 54 tools while 58 are actually bound.
	keys := append(agent.PlannerDefaultToolKeys(), plannerServerSeedTools...)
	profile := map[string]any{
		"prompt_origin": origin,
		"prompt_sha256": hex.EncodeToString(sum[:]),
		"prompt_bytes":  len(cur),
		"tool_count":    len(keys),
		"tool_digest":   plannerToolProfileDigestWith(plannerServerSeedTools),
	}
	if versions, err := s.m.pg.ListPromptVersions(a.ID); err == nil && len(versions) > 0 {
		profile["prompt_version"] = versions[0].Version
	}
	if b, err := json.Marshal(profile); err == nil {
		_ = s.m.pg.SetSetting("planner_runtime_profile", string(b))
	}
	log.Printf("[planner] profile prompt_origin=%s prompt_bytes=%d tools=%d", origin, len(cur), len(keys))
}

// reconcilePlannerToolProfile makes the database planner bindings match the
// code-owned tool profile exactly. It only runs while the agent's
// tool_profile_origin is "system"; editing bindings in the UI flips that to
// "user" and opts out. Custom/MCP tools (system=false) are never touched.
// plannerServerSeedTools are planner bindings created by server-side seeders
// (not by agent.BuiltinToolSeeds). Keep this list in sync with the SeedTool calls
// in orchestration.go / finding_workflow.go that include "planner".
func plannerToolProfileDigestWith(extra []string) string {
	keys := append(agent.PlannerDefaultToolKeys(), extra...)
	h := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return hex.EncodeToString(h[:])
}

var plannerServerSeedTools = []string{
	"intel_search", "ingest_ad_data", "ingest_cloud_data", "get_finding_traffic",
}

func (s *Server) reconcilePlannerToolProfile() {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	a, err := s.m.pg.GetAgentByKey("planner")
	if err != nil || a == nil {
		return
	}
	origin, err := s.m.pg.GetAgentToolProfileOrigin(a.ID)
	if err != nil {
		return
	}
	if origin != "system" {
		// The planner contract references goal_board/goal_status/set_goal_prerequisite. If the user owns
		// the binding profile, do not rewrite it, but repair only these
		// contract-critical tools once per code profile so the prompt cannot point
		// at a tool the runtime dropped. Log the additive repair.
		digest := agent.PlannerToolProfileDigest()
		if v, ok, _ := s.m.pg.GetSetting("planner_tool_additive_digest"); ok && v == digest {
			return
		}
		var missing []string
		for _, key := range []string{"goal_board", "goal_status", "set_goal_prerequisite"} {
			row, gerr := s.m.pg.GetTool(key)
			if gerr != nil || row == nil {
				continue
			}
			bound := false
			for _, ak := range row.Agents {
				if ak == "planner" {
					bound = true
					break
				}
			}
			if !bound {
				missing = append(missing, key)
			}
		}
		if len(missing) > 0 {
			if aerr := s.m.pg.AddAgentToToolBinding("planner", missing); aerr != nil {
				log.Printf("[planner] additive contract tool binding failed: %v", aerr)
				return
			}
			log.Printf("[planner] additive contract tools bound to user-owned profile: %v", missing)
		}
		_ = s.m.pg.SetSetting("planner_tool_additive_digest", digest)
		return
	}
	// The stored digest must cover the server-seeded tools too, otherwise adding
	// one would not invalidate the previously-reconciled profile.
	digest := plannerToolProfileDigestWith(plannerServerSeedTools)
	if v, ok, _ := s.m.pg.GetSetting("planner_tool_profile_digest"); ok && v == digest {
		return
	}
	// The code-owned profile comes from agent.BuiltinToolSeeds(), but the server
	// seeds a few planner-bound tools of its own (intel_search, ingest_ad_data,
	// ingest_cloud_data, get_finding_traffic). Reconciling against the built-in
	// list alone silently unbinds those on every fresh install — the planner then
	// loses graph-ingest and intel lookup without anyone editing anything.
	keys := append(agent.PlannerDefaultToolKeys(), plannerServerSeedTools...)
	if len(keys) == 0 {
		return
	}
	// Keep a one-time snapshot of the pre-profile bindings for manual rollback.
	if _, ok, _ := s.m.pg.GetSetting("planner_tool_bindings_backup"); !ok {
		rows, qerr := s.m.pg.Query(`SELECT key FROM tools WHERE agents ? 'planner' ORDER BY key`)
		if qerr == nil {
			var old []string
			for rows.Next() {
				var k string
				if rows.Scan(&k) == nil {
					old = append(old, k)
				}
			}
			rows.Close()
			if b, _ := json.Marshal(old); len(b) > 0 {
				_ = s.m.pg.SetSetting("planner_tool_bindings_backup", string(b))
			}
		}
	}
	added, removed, err := s.m.pg.ReconcileAgentToolBindings("planner", keys)
	if err != nil {
		log.Printf("[planner] tool profile reconcile failed: %v", err)
		return
	}
	_ = s.m.pg.SetSetting("planner_tool_profile_digest", digest)
	log.Printf("[planner] tool profile reconciled: profile=%d added=%d removed=%d", len(keys), len(added), len(removed))
}

package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

func TestReconcileManagedPlannerPrompt(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	a, err := m.pg.GetAgentByKey("planner")
	if err != nil || a == nil {
		t.Fatalf("planner: %v", err)
	}
	s := &Server{m: m}
	const oldSystem = "旧系统正文：仍然等于某个历史内置版本"
	const customAppend = "只测用户明确给出的主机。"
	t.Cleanup(func() {
		_, _ = m.pg.SavePromptWithAppendOrigin(a.ID, agent.PlannerPromptBody(), "", "test cleanup", "system", "system")
	})

	// System-owned body is upgraded; append survives.
	if _, err := m.pg.SavePromptWithAppendOrigin(a.ID, oldSystem, customAppend, "legacy system", "system", "system"); err != nil {
		t.Fatal(err)
	}
	s.reconcileRuntimeProfiles()
	got, _ := m.pg.CurrentPrompt(a.ID)
	if strings.TrimSpace(got) != strings.TrimSpace(agent.PlannerPromptBody()) {
		t.Fatalf("system body not reconciled: %d bytes", len(got))
	}
	app, _ := m.pg.CurrentPromptAppend(a.ID)
	if app != customAppend {
		t.Fatalf("append lost: %q", app)
	}

	// User-owned body is never touched.
	if _, err := m.pg.SavePromptWithAppendOrigin(a.ID, "用户自定义正文", customAppend, "user edit", "ui", "user"); err != nil {
		t.Fatal(err)
	}
	s.reconcileRuntimeProfiles()
	got, _ = m.pg.CurrentPrompt(a.ID)
	if got != "用户自定义正文" {
		t.Fatalf("user body overwritten: %q", got)
	}

	// Empty system body is append-only and stays empty (no version churn).
	if _, err := m.pg.SavePromptWithAppendOrigin(a.ID, "", customAppend, "append only", "ui", "system"); err != nil {
		t.Fatal(err)
	}
	before, _ := m.pg.ListPromptVersions(a.ID)
	s.reconcileRuntimeProfiles()
	got, _ = m.pg.CurrentPrompt(a.ID)
	if got != "" {
		t.Fatalf("append-only body materialized: %q", got)
	}
	after, _ := m.pg.ListPromptVersions(a.ID)
	if len(after) != len(before) {
		t.Fatalf("append-only reconcile created versions: %d -> %d", len(before), len(after))
	}
}

func TestReconcilePlannerToolProfile(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	s := &Server{m: m}
	a, err := m.pg.GetAgentByKey("planner")
	if err != nil || a == nil {
		t.Fatalf("planner: %v", err)
	}
	t.Cleanup(func() { _ = m.pg.SetAgentToolProfileOrigin(a.ID, "system") })
	if err := m.pg.SetAgentToolProfileOrigin(a.ID, "system"); err != nil {
		t.Fatal(err)
	}
	// Simulate a stale built-in row and a custom tool bound to planner.
	if err := m.pg.SeedTool("coverage_matrix", "stale", nil, []byte(`["planner"]`)); err != nil {
		t.Fatal(err)
	}
	customKey := fmt.Sprintf("my_custom_%d", time.Now().UnixNano())
	custom := &db.Tool{Key: customKey, System: false, Description: "custom", Schema: []byte(`{}`), Agents: []string{"planner"}, Enabled: true, Kind: "builtin"}
	if err := m.pg.CreateCustomTool(custom); err != nil {
		t.Fatal(err)
	}
	_, _ = m.pg.Exec(`DELETE FROM settings WHERE key='planner_tool_profile_digest'`)

	s.reconcilePlannerToolProfile()

	stale, _ := m.pg.GetTool("coverage_matrix")
	if stale != nil && containsAgent(stale.Agents, "planner") {
		t.Fatalf("stale tool still bound to planner: %v", stale.Agents)
	}
	c, _ := m.pg.GetTool(customKey)
	if c == nil || !containsAgent(c.Agents, "planner") {
		t.Fatalf("custom tool binding lost: %+v", c)
	}
	for _, key := range agent.PlannerDefaultToolKeys() {
		row, err := m.pg.GetTool(key)
		if err != nil || row == nil || !containsAgent(row.Agents, "planner") {
			t.Fatalf("profile tool %s not bound: %+v err=%v", key, row, err)
		}
	}
	// User ownership opts out.
	if err := m.pg.SetAgentToolProfileOrigin(a.ID, "user"); err != nil {
		t.Fatal(err)
	}
	_, _ = m.pg.Exec(`DELETE FROM settings WHERE key='planner_tool_profile_digest'`)
	if err := m.pg.AddAgentToToolBinding("planner", []string{"coverage_matrix"}); err != nil {
		t.Fatal(err)
	}
	s.reconcilePlannerToolProfile()
	stale, _ = m.pg.GetTool("coverage_matrix")
	if stale == nil || !containsAgent(stale.Agents, "planner") {
		t.Fatalf("user-owned profile was overwritten: %+v", stale)
	}
}

func containsAgent(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// TestReconcilePlannerToolProfileKeepsServerSeedTools: the code-owned planner
// profile comes from agent.BuiltinToolSeeds, but the server seeds its own
// planner bindings (intel_search / ingest_* / get_finding_traffic). Reconciling
// against the built-in list alone silently unbinds them on every fresh install.
func TestReconcilePlannerToolProfileKeepsServerSeedTools(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	srv := &Server{m: m}
	for _, key := range plannerServerSeedTools {
		if err := m.pg.SeedTool(key, "server-seeded", nil, []byte(`["planner"]`)); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
	if err := m.pg.SetSetting("planner_tool_profile_digest", ""); err != nil {
		t.Fatal(err)
	}
	srv.reconcilePlannerToolProfile()
	for _, key := range plannerServerSeedTools {
		var bound bool
		if err := m.pg.QueryRow(`SELECT agents ? 'planner' FROM tools WHERE key=$1`, key).Scan(&bound); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		if !bound {
			t.Fatalf("%s was unbound from planner by the profile reconcile", key)
		}
	}
}

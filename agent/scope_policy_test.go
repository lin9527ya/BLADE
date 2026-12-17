package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func withScopeExpansionPolicy(t *testing.T, d *db.DB, val string) func() {
	t.Helper()
	old, had, err := d.GetSetting(db.SettingAgentScopeExpansionPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetSetting(db.SettingAgentScopeExpansionPolicy, val); err != nil {
		t.Fatal(err)
	}
	return func() {
		if had {
			_ = d.SetSetting(db.SettingAgentScopeExpansionPolicy, old)
			return
		}
		_, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, db.SettingAgentScopeExpansionPolicy)
	}
}

func TestAgentScopeExpansionPolicyModes(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	cleanup := withScopeExpansionPolicy(t, d, db.AgentScopeExpansionAuto)
	defer cleanup()

	task, err := d.CreateTaskWithOptions(fmt.Sprintf("scope-policy-%d", time.Now().UnixNano()), "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	as := d.Assets()
	ts := d.Exploration(task.ExplorationID)
	tools := NewToolSet(ts, "planner")
	tools.SetTaskID(task.ID)
	tools.SetAssetStore(as, as.Companies())

	call := func(input string) map[string]any {
		out := callTool(t, tools.PlannerTools(), "add_task_scope", input)
		var m map[string]any
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			// 错误返回值不是 JSON，按文本保留
			m = map[string]any{"raw": out}
		}
		return m
	}

	// reason 必填（所有策略）。
	if out := call(`{"kind":"root_domain","value":"noreason-test.com"}`); !strings.Contains(fmt.Sprint(out), "reason") {
		t.Fatalf("empty reason should be rejected: %v", out)
	}

	// 默认 auto：凭可审计 reason 可自主扩面（恢复加固前的探索自主性）。
	m := call(`{"kind":"root_domain","value":"auto-policy-test.com","reason":"whois registrant"}`)
	if fmt.Sprint(m["policy"]) != db.AgentScopeExpansionAuto || fmt.Sprint(m["errors"]) != "<nil>" {
		t.Fatalf("auto policy should add scope: %v", m)
	}
	rows, err := as.ListTaskScope(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundRoot := false
	for _, r := range rows {
		if r.Kind == "root_domain" && r.Domain == "auto-policy-test.com" {
			foundRoot = true
		}
	}
	if !foundRoot {
		t.Fatalf("auto policy did not persist root_domain scope: %+v", rows)
	}

	// strict：只能补既有根域内的细粒度，新根域被拒。
	if err := d.SetSetting(db.SettingAgentScopeExpansionPolicy, db.AgentScopeExpansionStrict); err != nil {
		t.Fatal(err)
	}
	m = call(`{"kind":"root_domain","value":"strict-new-test.com","reason":"whois"}`)
	if fmt.Sprint(m["errors"]) == "<nil>" {
		t.Fatalf("strict policy must reject new root_domain: %v", m)
	}
	m = call(`{"kind":"subdomain","value":"www.auto-policy-test.com","reason":"same root"}`)
	if fmt.Sprint(m["errors"]) != "<nil>" {
		t.Fatalf("strict policy should allow in-boundary subdomain: %v", m)
	}

	// confirm：不直接落库，转待确认请求。
	if err := d.SetSetting(db.SettingAgentScopeExpansionPolicy, db.AgentScopeExpansionConfirm); err != nil {
		t.Fatal(err)
	}
	m = call(`{"kind":"root_domain","value":"confirm-pending-test.com","reason":"cert SAN"}`)
	if fmt.Sprint(m["status"]) != "pending_admin_confirmation" {
		t.Fatalf("confirm policy should queue confirmation: %v", m)
	}
	rows, _ = as.ListTaskScope(task.ID)
	for _, r := range rows {
		if r.Domain == "confirm-pending-test.com" {
			t.Fatalf("confirm policy must not add scope directly: %+v", rows)
		}
	}
}

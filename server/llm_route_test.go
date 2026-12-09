package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func TestLLMPresetsAndModelMetaEndpoints(t *testing.T) {
	s := &Server{}
	rec := httptest.NewRecorder()
	s.llmPresets(rec, httptest.NewRequest(http.MethodGet, "/api/llm/presets", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"presets"`) || !strings.Contains(rec.Body.String(), "anthropic") {
		t.Fatalf("presets status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.llmModelMeta(rec, httptest.NewRequest(http.MethodGet, "/api/llm/model-meta?model=gpt-5.2&format=openai", nil))
	var meta map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	if meta["source"] != "meta" || meta["max_tokens_field"] != "max_completion_tokens" {
		t.Fatalf("meta=%v", meta)
	}
}

func TestAgentLLMRouteProjectionShowsLayersChainAndHistory(t *testing.T) {
	m := openLifecycleTestManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())
	task, err := m.CreateTask(fmt.Sprintf("llm-route-%d", time.Now().UnixNano()), "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	p1, err := m.pg.SaveProfile(&db.LLMProfile{Name: "route-primary", Format: "openai", BaseURL: "https://secret-primary.invalid/v1", Model: "gpt-test", APIKey: "sk-route-secret-primary", IsDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := m.pg.SaveProfile(&db.LLMProfile{Name: "route-backup", Format: "openai", BaseURL: "https://secret-backup.invalid/v1", Model: "gpt-backup", APIKey: "sk-route-secret-backup"})
	if err != nil {
		t.Fatal(err)
	}
	taskNum, _ := strconv.ParseInt(task.ID, 10, 64)
	if err := m.pg.ReplaceTaskLLMProfiles(taskNum, []int64{p1, p2}, p1); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SetAgentLLMProfile("worker", &p2); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM llm_usage WHERE task_id=$1`, task.ID)
		_, _ = m.pg.Exec(`DELETE FROM activity WHERE exploration_id=$1 AND kind IN ('llm_switch','llm_failover')`, task.ExpID)
		_, _ = m.DeleteTask(task.ID, DeleteTaskOptions{})
		_ = m.pg.SetAgentLLMProfile("worker", nil)
		_, _ = m.pg.Exec(`UPDATE llm_profiles SET is_default=false WHERE id IN ($1,$2)`, p1, p2)
		_ = m.pg.DeleteProfile(p1)
		_ = m.pg.DeleteProfile(p2)
	})
	if err := m.pg.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.InsertLLMUsage(&db.LLMUsage{
		TaskID: task.ID, ExplorationID: task.ExpID, Worker: "worker",
		Model: "gpt-backup", ProfileName: "route-backup", Status: "ok",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.pg.Exec(`INSERT INTO activity(exploration_id,kind,worker,summary) VALUES($1,'llm_failover','system','route-primary -> route-backup')`, task.ExpID); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/agents/worker/llm-route?task_id="+task.ID, nil)
	req.SetPathValue("key", "worker")
	rec := httptest.NewRecorder()
	s.agentLLMRoute(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("route status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, secret := range []string{"sk-route-secret-primary", "sk-route-secret-backup", "secret-primary.invalid", "secret-backup.invalid"} {
		if strings.Contains(body, secret) {
			t.Fatalf("route projection leaked %q: %s", secret, body)
		}
	}
	var out agentLLMRoute
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Scope != "task" || out.Task == nil || out.Task.ID != task.ID {
		t.Fatalf("scope/task=%+v", out.Task)
	}
	if out.ActiveProfile == nil || *out.ActiveProfile != p1 {
		t.Fatalf("active=%v want %d", out.ActiveProfile, p1)
	}
	var hit string
	for _, l := range out.Precedence {
		if l.Hit {
			hit = l.Layer
		}
	}
	if hit != "agent_binding" {
		t.Fatalf("hit layer=%q precedence=%+v", hit, out.Precedence)
	}
	if len(out.Chain) != 2 || !out.Chain[0].IsCursor {
		t.Fatalf("chain=%+v", out.Chain)
	}
	if out.LastUsed == nil || out.LastUsed.ProfileName != "route-backup" || out.LastUsed.Model != "gpt-backup" {
		t.Fatalf("last_used=%+v", out.LastUsed)
	}
	if len(out.Transitions) == 0 || !strings.Contains(out.Transitions[0].Summary, "route-primary") {
		t.Fatalf("transitions=%+v", out.Transitions)
	}
	if out.Pool["chain"] == nil {
		t.Fatalf("pool missing chain: %+v", out.Pool)
	}
}

func TestAgentLLMRouteStaticScopeUsesGlobalProfile(t *testing.T) {
	m := openLifecycleTestManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())
	globalID, err := m.pg.SaveProfile(&db.LLMProfile{Name: "route-global", Format: "anthropic", Model: "claude-test", APIKey: "sk-route-global", IsDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SetActiveProfile(globalID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`UPDATE llm_profiles SET is_default=false WHERE id=$1`, globalID)
		_ = m.pg.DeleteProfile(globalID)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/agents/planner/llm-route", nil)
	req.SetPathValue("key", "planner")
	rec := httptest.NewRecorder()
	s.agentLLMRoute(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out agentLLMRoute
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Scope != "static" || out.Task != nil {
		t.Fatalf("scope=%q task=%+v", out.Scope, out.Task)
	}
	var hit string
	for _, l := range out.Precedence {
		if l.Hit {
			hit = l.Layer
		}
	}
	if hit != "global_profile" {
		t.Fatalf("hit layer=%q precedence=%+v", hit, out.Precedence)
	}
}

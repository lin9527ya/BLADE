package server

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

func TestPlaybookTechniqueAPIFilterAndUpdatePreserves(t *testing.T) {
	s, _, request := trafficEvidenceServer(t)
	as := s.m.Assets()
	unique := fmt.Sprintf("tech-api-%d", time.Now().UnixNano())
	tech, _, err := as.UpsertPlaybook(db.Playbook{
		Fingerprint:  db.PlaybookFingerprint{Technologies: []string{"wordpress", "php"}},
		TechniqueKey: unique, CardKind: db.PlaybookCardTechnique, Barriers: []string{"waf"},
		Title: unique + " 技巧", Summary: "403 绕过", Steps: "步骤", Evidence: "403->200", Confidence: db.ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM attack_playbooks WHERE id=$1`, tech.ID) })

	w := request("GET", "/api/playbooks?kind=technique&barrier=waf&q="+url.QueryEscape(unique), "")
	if w.Code != 200 {
		t.Fatalf("list technique: %d %s", w.Code, w.Body)
	}
	var list struct {
		Playbooks []db.Playbook `json:"playbooks"`
		Total     int           `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || list.Total != 1 || len(list.Playbooks) != 1 || list.Playbooks[0].CardKind != db.PlaybookCardTechnique {
		t.Fatalf("technique filter failed: %v %s", err, w.Body)
	}
	if strings.Join(list.Playbooks[0].Barriers, ",") != "waf" {
		t.Fatalf("barriers missing in API response: %s", w.Body)
	}

	w = request("GET", "/api/playbooks?kind=exploit&q="+url.QueryEscape(unique), "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"total":0`) {
		t.Fatalf("exploit filter should exclude technique card: %d %s", w.Code, w.Body)
	}

	// 编辑为 technique + barriers。
	body, _ := json.Marshal(map[string]any{
		"fingerprint":   map[string]any{"technologies": []string{"wordpress", "php"}},
		"technique_key": unique, "title": unique + " 技巧编辑", "summary": "更新", "steps": "步骤2",
		"evidence": "403->200 v2", "confidence": "high", "card_kind": "technique", "barriers": []string{"cdn", "waf"},
	})
	w = request("PUT", fmt.Sprintf("/api/playbooks/%d", tech.ID), string(body))
	if w.Code != 200 {
		t.Fatalf("update technique: %d %s", w.Code, w.Body)
	}
	var updated db.Playbook
	if err := json.Unmarshal(w.Body.Bytes(), &updated); err != nil || updated.CardKind != db.PlaybookCardTechnique || strings.Join(updated.Barriers, ",") != "cdn,waf" {
		t.Fatalf("updated fields wrong: %s", w.Body)
	}

	// 旧客户端不传新字段：保留原 technique/barriers，不静默降级。
	body, _ = json.Marshal(map[string]any{
		"fingerprint":   map[string]any{"technologies": []string{"wordpress", "php"}},
		"technique_key": unique, "title": unique + " 技巧编辑2", "summary": "更新2", "steps": "步骤3",
		"evidence": "403->200 v3", "confidence": "high",
	})
	w = request("PUT", fmt.Sprintf("/api/playbooks/%d", tech.ID), string(body))
	if w.Code != 200 {
		t.Fatalf("update without kind: %d %s", w.Code, w.Body)
	}
	var preserved db.Playbook
	if err := json.Unmarshal(w.Body.Bytes(), &preserved); err != nil || preserved.CardKind != db.PlaybookCardTechnique || strings.Join(preserved.Barriers, ",") != "cdn,waf" {
		t.Fatalf("omitted fields must preserve technique/barriers: %s", w.Body)
	}
}

func TestSeedPlaybookTechniqueTriggersPromptAndTools(t *testing.T) {
	s, _, _ := trafficEvidenceServer(t)
	pg := s.m.pg
	a, err := pg.GetAgentByKey("playbook")
	if err != nil || a == nil {
		t.Fatalf("playbook agent missing: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pg.SavePrompt(a.ID, agent.PlaybookDefaultPrompt, "restore test fixture", "test")
	})

	// 模拟老库：没有新触发器与新标记。
	if _, err := pg.Exec(`DELETE FROM agent_triggers WHERE agent_key='playbook' AND (tool_names LIKE '%record_technique%' OR tool_names LIKE '%abandon_goal%')`); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"playbook_technique_triggers_v1", "playbook_prompt_technique_v1", "playbook_technique_tools_v1"} {
		if _, err := pg.Exec(`DELETE FROM settings WHERE key=$1`, k); err != nil {
			t.Fatal(err)
		}
	}
	const oldMarker = "本轮有两类触发：worker 用 report_foothold 登记了据点，或任务刚达成目标（on_goal_met）"
	if _, err := pg.SavePromptWithAppendOrigin(a.ID, oldMarker+" 旧默认正文", "", "legacy system seed", "system", "system"); err != nil {
		t.Fatal(err)
	}

	s.seedPlaybookTechniqueTriggers()
	s.reseedPlaybookPromptForTechnique()
	s.seedPlaybookTechniqueTools()

	triggers, err := pg.ListTriggersFor("playbook")
	if err != nil {
		t.Fatal(err)
	}
	hasTech, hasAbandon := false, false
	for _, tr := range triggers {
		if tr.OnToolCall && containsFold(tr.ToolNames, "record_technique") && strings.Contains(tr.ToolCallMessage, "technique") {
			hasTech = true
		}
		if tr.OnToolCall && containsFold(tr.ToolNames, "abandon_goal") {
			hasAbandon = true
		}
	}
	if !hasTech || !hasAbandon {
		t.Fatalf("technique/abandon triggers not backfilled: %+v", triggers)
	}
	// 再跑一次幂等。
	before := len(triggers)
	if _, err := pg.Exec(`DELETE FROM settings WHERE key='playbook_technique_triggers_v1'`); err != nil {
		t.Fatal(err)
	}
	s.seedPlaybookTechniqueTriggers()
	after, _ := pg.ListTriggersFor("playbook")
	if len(after) != before {
		t.Fatalf("trigger backfill not idempotent: %d -> %d", before, len(after))
	}

	cur, _ := pg.CurrentPrompt(a.ID)
	for _, want := range []string{"record_technique", "card_kind", "technique", "barriers", "收尾补扫", "abandon_goal"} {
		if !strings.Contains(cur, want) {
			t.Fatalf("prompt migration missed %q: %s", want, cur)
		}
	}
	// 用户自定义正文不能被覆盖。
	const custom = "用户自定义打法沉淀提示词"
	if _, err := pg.SavePrompt(a.ID, custom, "user", "user"); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`DELETE FROM settings WHERE key='playbook_prompt_technique_v1'`); err != nil {
		t.Fatal(err)
	}
	s.reseedPlaybookPromptForTechnique()
	if got, _ := pg.CurrentPrompt(a.ID); got != custom {
		t.Fatalf("custom prompt overwritten: %s", got)
	}
	t.Cleanup(func() { _, _ = pg.SavePrompt(a.ID, agent.PlaybookDefaultPrompt, "restore test fixture", "test") })

	rt, err := pg.GetTool("record_technique")
	if err != nil || rt == nil || !contains(rt.Agents, "worker") {
		t.Fatalf("record_technique not seeded/bound to worker: %+v %v", rt, err)
	}
	recTool, _ := pg.GetTool("record_playbook")
	if recTool == nil || !strings.Contains(string(recTool.Schema), "card_kind") || !strings.Contains(string(recTool.Schema), "barriers") {
		t.Fatalf("record_playbook schema not refreshed: %v", recTool)
	}
	lookupTool, _ := pg.GetTool("lookup_playbooks")
	if lookupTool == nil || !strings.Contains(string(lookupTool.Schema), "barriers") || !strings.Contains(string(lookupTool.Schema), "technique_matches") && !strings.Contains(lookupTool.Description, "technique_matches") {
		t.Fatalf("lookup_playbooks schema/description not refreshed: %+v", lookupTool)
	}
}

func TestTerminalPlaybookSweepSelectsOnlyUnmetTasksAndFiresOnce(t *testing.T) {
	s, _, _ := trafficEvidenceServer(t)
	pg := s.m.pg

	// 先把当前已有的终态任务记为已见，隔离共享测试库的历史数据。
	sc := &Scheduler{s: s, pg: pg}
	initial := map[string]bool{}
	if evs, err := pg.TerminalTasksForPlaybookSweep(); err == nil {
		for _, e := range evs {
			initial[playbookEndKey(e.TaskID, e.CompletedAt)] = true
		}
	}
	sc.savePlaybookEndFiredSet(initial)

	// 未达成目标的失败任务：应被收尾补扫。
	failed, err := pg.CreateTaskWithOptions("playbook-sweep-failed-"+strconv.FormatInt(time.Now().UnixNano(), 10), "目标未达成", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteTask(failed.ID) })
	if err := pg.SetStatus(failed.ID, "failed"); err != nil {
		t.Fatal(err)
	}

	// 有 goal met 的终态任务：由 on_goal_met 覆盖，收尾补扫应跳过。
	met, err := pg.CreateTaskWithOptions("playbook-sweep-met-"+strconv.FormatInt(time.Now().UnixNano(), 10), "目标已达成", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteTask(met.ID) })
	es := pg.Exploration(met.ExplorationID)
	gid, err := es.AddGoal(map[string]any{"text": "已达成目标"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`UPDATE exploration_nodes SET state='met' WHERE id=$1`, gid); err != nil {
		t.Fatal(err)
	}
	if err := pg.SetStatus(met.ID, "done"); err != nil {
		t.Fatal(err)
	}

	var calls []string
	sc.startTriggered = func(agentKey, title, message string, taskID int64, mergeable bool, taskDesc, taskGoal string) bool {
		calls = append(calls, fmt.Sprintf("%s|%d|%s|%s", agentKey, taskID, title, message))
		return true
	}
	sc.firePlaybookTerminalDistill()
	if len(calls) != 1 {
		t.Fatalf("expected exactly one sweep call for unmet task, got %d: %v", len(calls), calls)
	}
	if !strings.Contains(calls[0], fmt.Sprintf("|%d|", failed.ID)) || !strings.Contains(calls[0], "收尾补扫") || !strings.Contains(calls[0], "record_playbook") {
		t.Fatalf("sweep call wrong: %s", calls[0])
	}
	for _, c := range calls {
		if strings.Contains(c, fmt.Sprintf("|%d|", met.ID)) {
			t.Fatalf("task with met goal must be skipped: %s", c)
		}
	}

	// 重复调用不重放。
	sc.firePlaybookTerminalDistill()
	if len(calls) != 1 {
		t.Fatalf("sweep must be idempotent after fire, calls=%v", calls)
	}
}

func TestFailedTechniqueAndAbandonCallsDoNotTriggerPlaybook(t *testing.T) {
	s, _, _ := trafficEvidenceServer(t)
	pg := s.m.pg
	task, err := pg.CreateTaskWithOptions("failed tool trigger test-"+strconv.FormatInt(time.Now().UnixNano(), 10), "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteTask(task.ID) })
	es := pg.Exploration(task.ExplorationID)
	var last int64
	if err := pg.QueryRow(`SELECT COALESCE(max(id),0) FROM activity`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if err := pg.SetSchedState(schedKeyLastToolCall, strconv.FormatInt(last, 10)); err != nil {
		t.Fatal(err)
	}
	var lastID int64
	for _, toolName := range []string{"record_technique", "abandon_goal"} {
		id, err := es.AppendActivity(db.Activity{Kind: "tool_result", Tool: toolName, ToolUseID: "failure-" + toolName, IsError: true, Detail: "bad input"})
		if err != nil {
			t.Fatal(err)
		}
		lastID = id
	}
	// s=nil：若错误调用没有被跳过，StartTriggeredRun 会 panic。
	sched := &Scheduler{pg: pg}
	sched.fireToolCalls([]*db.AgentTrigger{
		{OnToolCall: true, ToolNames: []string{"record_technique"}, AgentKey: "playbook"},
		{OnToolCall: true, ToolNames: []string{"abandon_goal"}, AgentKey: "playbook"},
	})
	if got := sched.mustState(schedKeyLastToolCall); got != strconv.FormatInt(lastID, 10) {
		t.Fatalf("failed technique/abandon calls must advance watermark without firing: got=%s want=%d", got, lastID)
	}
}

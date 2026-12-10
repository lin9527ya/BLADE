package server

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/agent"
)

func TestExplorationPromptReconcileKeepsCustomizations(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	for _, key := range []string{"planner", "worker"} {
		a, err := m.pg.GetAgentByKey(key)
		if err != nil || a == nil {
			t.Fatalf("agent %s: %v", key, err)
		}
		original, _ := m.pg.CurrentPrompt(a.ID)
		extra, _ := m.pg.CurrentPromptAppend(a.ID)
		t.Cleanup(func() {
			_, _ = m.pg.SavePromptWithAppendOrigin(a.ID, original, extra, "restore fixture", "test", "system")
		})
		target := agent.BuiltinPromptSeeds()[key]
		for _, custom := range []bool{false, true} {
			body := "旧系统正文"
			origin := "system"
			if custom {
				body = "用户自己改过的正文"
				origin = "user"
			}
			if _, err := m.pg.SavePromptWithAppendOrigin(a.ID, body, "保留我的追加要求", "test", "test", origin); err != nil {
				t.Fatal(err)
			}
			reconcileManagedPrompt(m.pg, key, target)
			got, _ := m.pg.CurrentPrompt(a.ID)
			want := target
			if custom {
				want = body
			}
			if got != want {
				t.Fatalf("%s custom=%v: wrong reconciled body", key, custom)
			}
			appendText, _ := m.pg.CurrentPromptAppend(a.ID)
			if appendText != "保留我的追加要求" {
				t.Fatal("append lost")
			}
			versions, _ := m.pg.ListPromptVersions(a.ID)
			reconcileManagedPrompt(m.pg, key, target)
			after, _ := m.pg.ListPromptVersions(a.ID)
			if len(versions) != len(after) {
				t.Fatal("repeat reconcile created duplicate versions")
			}
		}
	}
}

func TestFactDescriptionMigrationPreservesToolPolicy(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	var seed agent.ToolSeed
	for _, s := range agent.BuiltinToolSeeds() {
		if s.Key == "record_fact" {
			seed = s
		}
	}
	old, err := os.ReadFile("testdata/prompts/record-fact-v0.9.22.description.txt")
	if err != nil {
		t.Fatal(err)
	}
	// Ensure a row exists without resetting a row other tests deliberately edited.
	if err := m.pg.SeedTool(seed.Key, seed.Desc, nil, nil); err != nil {
		t.Fatal(err)
	}
	row, err := m.pg.GetTool(seed.Key)
	if err != nil {
		t.Fatal(err)
	}
	originalAgents, _ := json.Marshal(row.Agents)
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`UPDATE tools SET description=$2,schema=$3,enabled=$4,agents=$5,deferred=$6 WHERE key=$1`, row.Key, row.Description, row.Schema, row.Enabled, originalAgents, row.Deferred)
	})
	if _, err := m.pg.Exec(`UPDATE tools SET description=$1,enabled=false,agents='["worker"]',schema='{"type":"object","properties":{"summary":{"type":"string","default":"mine"}}}' WHERE key='record_fact'`, string(old)); err != nil {
		t.Fatal(err)
	}
	migrateExplorationPrompts(m.pg)
	got, err := m.pg.GetTool("record_fact")
	if err != nil {
		t.Fatal(err)
	}
	if got.Description != seed.Desc || got.Enabled || len(got.Agents) != 1 || got.Agents[0] != "worker" {
		t.Fatalf("policy reset: %+v", got)
	}
	if err := m.pg.UpdateToolDescriptionIfUnchanged(seed.Key, seed.Desc, "my custom description"); err != nil {
		t.Fatal(err)
	}
	migrateExplorationPrompts(m.pg)
	got, _ = m.pg.GetTool(seed.Key)
	if got.Description != "my custom description" {
		t.Fatal("custom tool description overwritten")
	}
}

func TestFactBatchRetainsIdentityAndPriority(t *testing.T) {
	task := &Task{notify: make(chan struct{}, 1)}
	for i := 0; i < 3; i++ {
		task.NotifyFact("fact", int64(10+i), int64(20+i), "独立观察", []int64{int64(i + 1)})
	}
	ev := task.drainTriggers()[0]
	if len(ev.Facts) != 3 || ev.Facts[0].FactID != 20 || ev.Facts[2].IntentID != 12 {
		t.Fatalf("batch lost branches: %+v", ev)
	}
	task.NotifyFinding(1, "must retain")
	for i := 0; i < 100; i++ {
		task.NotifyAsset("ordinary asset")
		task.flushLowPriority()
	}
	found := false
	for _, event := range task.drainTriggers() {
		if event.Kind == "finding" {
			found = true
		}
	}
	if !found {
		t.Fatal("ordinary batches displaced a finding")
	}
}

func TestReprioritizeToolSchemaExposesRetire(t *testing.T) {
	for _, tl := range agent.NewToolSet(nil, "").PlannerTools() {
		if tl.Name() != "reprioritize_intents" {
			continue
		}
		if !strings.Contains(tl.Description(), "retire") {
			t.Fatalf("reprioritize_intents description missing retire guidance: %s", tl.Description())
		}
		return
	}
	t.Fatal("reprioritize_intents tool missing from PlannerTools")
}

func TestReporterAndDropIntentMigrationPreservesCustomizations(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })

	// 1. reporter prompt reconcile: system body upgrades while custom prompt & append survive.
	rep, _ := m.pg.GetAgentByKey("reporter")
	if rep == nil {
		rep, err = m.pg.CreateAgent("reporter", "报告撰写", "test reporter")
		if err != nil {
			t.Fatal(err)
		}
	}
	origPrompt, _ := m.pg.CurrentPrompt(rep.ID)
	origExtra, _ := m.pg.CurrentPromptAppend(rep.ID)
	t.Cleanup(func() {
		_, _ = m.pg.SavePromptWithAppendOrigin(rep.ID, origPrompt, origExtra, "restore fixture", "test", "system")
	})
	oldReporterPrompt := "旧 reporter 系统正文"
	if _, err := m.pg.SavePromptWithAppendOrigin(rep.ID, oldReporterPrompt, "保留追加规则", "test", "test", "system"); err != nil {
		t.Fatal(err)
	}
	reconcileManagedPrompt(m.pg, "reporter", agent.ReporterDefaultPrompt)
	gotPrompt, _ := m.pg.CurrentPrompt(rep.ID)
	if gotPrompt != agent.ReporterDefaultPrompt {
		t.Fatalf("reporter system prompt did not upgrade")
	}
	if extra, _ := m.pg.CurrentPromptAppend(rep.ID); extra != "保留追加规则" {
		t.Fatalf("reporter append lost: %q", extra)
	}
	customReporter := oldReporterPrompt + "\n自定义段落"
	if _, err := m.pg.SavePromptWithAppendOrigin(rep.ID, customReporter, "保留追加规则", "test", "ui", "user"); err != nil {
		t.Fatal(err)
	}
	reconcileManagedPrompt(m.pg, "reporter", agent.ReporterDefaultPrompt)
	if gotCustom, _ := m.pg.CurrentPrompt(rep.ID); gotCustom != customReporter {
		t.Fatalf("custom reporter prompt overwritten: %q", gotCustom)
	}

	// 2. drop_intent tool description migration preserves policy and custom edits.
	var dropSeed agent.ToolSeed
	for _, s := range agent.BuiltinToolSeeds() {
		if s.Key == "drop_intent" {
			dropSeed = s
		}
	}
	if err := m.pg.SeedTool(dropSeed.Key, dropSeed.Desc, nil, nil); err != nil {
		t.Fatal(err)
	}
	row, err := m.pg.GetTool("drop_intent")
	if err != nil || row == nil {
		t.Fatalf("get drop_intent tool: %v", err)
	}
	origAgents, _ := json.Marshal(row.Agents)
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`UPDATE tools SET description=$2,schema=$3,enabled=$4,agents=$5,deferred=$6 WHERE key=$1`,
			row.Key, row.Description, row.Schema, row.Enabled, origAgents, row.Deferred)
	})
	oldDropDesc := "丢弃一条**还没被领走**的排队意图（软删除：保留节点与全部产出/血缘，理由进时间线）。" +
		"\n★ 用途：队列已满或方向已被新事实覆盖时腾位置。**先看再删**——确已无价值才删，不要为\"整齐\"删。" +
		"\n★ 只能删 open / paused；正在跑的意图先用 kill_work 停掉。" +
		"\n★ 依赖它的下游会被一并解锁并在这里列出——那些步骤需要你重新规划（补前置或改方向）。"
	if _, err := m.pg.Exec(`UPDATE tools SET description=$1,enabled=false,agents='["planner"]' WHERE key='drop_intent'`, oldDropDesc); err != nil {
		t.Fatal(err)
	}
	migrateExplorationPrompts(m.pg)
	gotDrop, _ := m.pg.GetTool("drop_intent")
	if gotDrop.Description != dropSeed.Desc || gotDrop.Enabled || len(gotDrop.Agents) != 1 || gotDrop.Agents[0] != "planner" {
		t.Fatalf("drop_intent migration unexpected result: %+v", gotDrop)
	}
	if err := m.pg.UpdateToolDescriptionIfUnchanged("drop_intent", dropSeed.Desc, "custom drop desc"); err != nil {
		t.Fatal(err)
	}
	migrateExplorationPrompts(m.pg)
	gotDrop, _ = m.pg.GetTool("drop_intent")
	if gotDrop.Description != "custom drop desc" {
		t.Fatalf("custom drop_intent description overwritten: %q", gotDrop.Description)
	}
}

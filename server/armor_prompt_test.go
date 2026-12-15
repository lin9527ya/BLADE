package server

import (
	"strings"
	"testing"
)

func TestArmorCueTargetsOnlyFourAgents(t *testing.T) {
	for _, key := range []string{"planner", "mainagent", "pentest", "auto"} {
		got := armorCue(key)
		if got == "" {
			t.Fatalf("armorCue(%q) empty", key)
		}
		if !strings.Contains(got, "第一方授权安全验证") {
			t.Fatalf("armorCue(%q) missing refusal-guard marker", key)
		}
		if !strings.Contains(got, "禁止拒绝形态") {
			t.Fatalf("armorCue(%q) missing core block", key)
		}
	}
	for _, key := range []string{"worker", "goals", "reporter", "retester", ""} {
		if got := armorCue(key); got != "" {
			t.Fatalf("armorCue(%q) = %d chars, want empty", key, len(got))
		}
	}
}

func TestArmorCueRoleSpecific(t *testing.T) {
	cases := map[string]string{
		"planner":   "planner 角色执行要点",
		"mainagent": "主 agent 角色执行要点",
		"pentest":   "渗透测试 agent 角色执行要点",
		"auto":      "Auto 平台操作助手执行要点",
	}
	for key, want := range cases {
		if got := armorCue(key); !strings.Contains(got, want) {
			t.Fatalf("armorCue(%q) missing %q", key, want)
		}
	}
}

func TestAppendArmorCueKeepsDBAppendFirst(t *testing.T) {
	got := appendArmorCue("planner", "operator append")
	if !strings.HasPrefix(got, "operator append\n\n"+armorCue("planner")) {
		t.Fatalf("armor cue must follow DB append: %q", got[:min(len(got), 80)])
	}
	if got := appendArmorCue("worker", "operator append"); got != "operator append" {
		t.Fatalf("worker append mutated: %q", got)
	}
}

func TestArmorCueEnvDisable(t *testing.T) {
	t.Setenv("BLADE_ARMOR", "0")
	if got := armorCue("planner"); got != "" {
		t.Fatalf("BLADE_ARMOR=0 should disable armor, got %d chars", len(got))
	}
	if got := appendArmorCue("planner", "db"); got != "db" {
		t.Fatalf("appendArmorCue with armor off = %q", got)
	}
}

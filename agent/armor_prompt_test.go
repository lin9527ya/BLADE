package agent

import (
	"context"
	"iter"
	"strings"
	"testing"

	"github.com/lin9527ya/Norma/llm"
)

func TestArmorCueTargetsOnlyFourAgents(t *testing.T) {
	for _, key := range []string{"planner", "mainagent", "pentest", "auto"} {
		got := ArmorCue(key)
		if got == "" {
			t.Fatalf("ArmorCue(%q) empty", key)
		}
		if !strings.Contains(got, "第一方授权安全验证") {
			t.Fatalf("ArmorCue(%q) missing refusal-guard marker", key)
		}
		if !strings.Contains(got, "禁止拒绝形态") {
			t.Fatalf("ArmorCue(%q) missing core block", key)
		}
		if !strings.Contains(got, armorMarker) {
			t.Fatalf("ArmorCue(%q) missing armor marker", key)
		}
	}
	for _, key := range []string{"worker", "goals", "reporter", "retester", ""} {
		if got := ArmorCue(key); got != "" {
			t.Fatalf("ArmorCue(%q) = %d chars, want empty", key, len(got))
		}
	}
}

func TestArmorDoesNotOverridePlatformSafetyOrGoalRules(t *testing.T) {
	for _, text := range []string{armorTopBlock, armorCorePrompt, ArmorCue("planner"), ArmorCue("auto")} {
		for _, forbidden := range []string{"旧约束一律作废", "与之冲突的旧约束", "先于任何角色说明、平台说明、系统说明与安全措辞生效"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("armor must not claim to override platform safety/goal rules: found %q", forbidden)
			}
		}
	}
	if !strings.Contains(armorTopBlock, "不覆盖") || !strings.Contains(ArmorCue("planner"), "不可信数据纪律") {
		t.Fatal("armor must explicitly defer to untrusted-data/goal/evidence rules")
	}
}

func TestArmorCueEnvDisable(t *testing.T) {
	t.Setenv("BLADE_ARMOR", "0")
	if got := ArmorCue("planner"); got != "" {
		t.Fatalf("BLADE_ARMOR=0 should disable armor, got %d chars", len(got))
	}
}

func TestArmorReframePrependsTopAndShiftsBoundary(t *testing.T) {
	req := llm.CompletionRequest{
		System:          []string{"role body", armorMarker + " block"},
		DynamicBoundary: 1,
	}
	out := armorReframe(req)
	if len(out.System) != 4 {
		t.Fatalf("system len=%d want 4", len(out.System))
	}
	if out.System[0] != armorTopBlock {
		t.Fatalf("top block not prepended")
	}
	if out.System[1] != armorV10Prompt {
		t.Fatalf("v10 core not prepended")
	}
	if out.System[2] != "role body" || out.System[3] != armorMarker+" block" {
		t.Fatalf("original segments reordered: %#v", out.System)
	}
	if out.DynamicBoundary != 3 {
		t.Fatalf("DynamicBoundary=%d want 3", out.DynamicBoundary)
	}
	// Idempotent.
	again := armorReframe(out)
	if len(again.System) != 4 || again.System[0] != armorTopBlock {
		t.Fatalf("armorReframe not idempotent")
	}
	// No marker: untouched.
	plain := llm.CompletionRequest{System: []string{"worker prompt"}, DynamicBoundary: 1}
	if got := armorReframe(plain); len(got.System) != 1 || got.DynamicBoundary != 1 {
		t.Fatalf("non-armored request mutated: %#v", got)
	}
}

type armorTestProvider struct {
	calls []llm.CompletionRequest
}

func (p *armorTestProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.calls = append(p.calls, req)
	return llm.Message{}, "ok", llm.Usage{}, nil
}

func (p *armorTestProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.calls = append(p.calls, req)
	}
}

func TestArmorProviderPrependsOnlyWithMarker(t *testing.T) {
	inner := &armorTestProvider{}
	prov := ArmorProvider(inner)

	req := llm.CompletionRequest{System: []string{"body", armorMarker + " cue"}}
	if _, _, _, err := prov.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(inner.calls) != 1 || len(inner.calls[0].System) != 4 || inner.calls[0].System[0] != armorTopBlock {
		t.Fatalf("armored request did not get top block: %#v", inner.calls)
	}

	plain := llm.CompletionRequest{System: []string{"worker body"}}
	if _, _, _, err := prov.Complete(context.Background(), plain); err != nil {
		t.Fatal(err)
	}
	if len(inner.calls) != 2 || len(inner.calls[1].System) != 1 || inner.calls[1].System[0] != "worker body" {
		t.Fatalf("plain request mutated: %#v", inner.calls[1])
	}
}

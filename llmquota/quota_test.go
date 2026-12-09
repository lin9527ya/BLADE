package llmquota

import (
	"context"
	"errors"
	"testing"
)

func withFake(t *testing.T, body map[string]any, err error) {
	t.Helper()
	old := getJSONFn
	getJSONFn = func(context.Context, string, map[string]string, string) (map[string]any, error) {
		return body, err
	}
	t.Cleanup(func() { getJSONFn = old })
}

func TestBalanceAdaptersParseShapes(t *testing.T) {
	withFake(t, map[string]any{"balance_infos": []any{map[string]any{"total_balance": 12.5, "currency": "CNY"}}}, nil)
	snap, err := queryDeepSeekBalance(context.Background(), Profile{APIKey: "k"})
	if err != nil || snap.Balance == nil || *snap.Balance.Remaining != 12.5 || snap.Balance.Unit != "CNY" {
		t.Fatalf("deepseek=%+v err=%v", snap, err)
	}

	withFake(t, map[string]any{"data": map[string]any{"total_credits": 100.0, "total_usage": 30.0}}, nil)
	snap, err = queryOpenRouterBalance(context.Background(), Profile{APIKey: "k"})
	if err != nil || snap.Balance == nil || *snap.Balance.Remaining != 70.0 || *snap.Balance.Used != 30.0 {
		t.Fatalf("openrouter=%+v err=%v", snap, err)
	}

	withFake(t, map[string]any{"data": map[string]any{"totalBalance": 8.8}}, nil)
	snap, err = querySiliconFlowBalance(context.Background(), Profile{BaseURL: "https://api.siliconflow.cn/v1", APIKey: "k"})
	if err != nil || snap.Balance == nil || *snap.Balance.Remaining != 8.8 || snap.Balance.Unit != "CNY" {
		t.Fatalf("siliconflow=%+v err=%v", snap, err)
	}
}

func TestBalanceAdaptersSurfaceShapesAndStatus(t *testing.T) {
	withFake(t, map[string]any{"unexpected": true}, nil)
	if _, err := queryDeepSeekBalance(context.Background(), Profile{APIKey: "k"}); err == nil {
		t.Fatal("unexpected DeepSeek shape must fail")
	}
	withFake(t, nil, errors.New("status 401"))
	if _, err := queryOpenRouterBalance(context.Background(), Profile{APIKey: "k"}); err == nil {
		t.Fatal("upstream error must surface")
	}
}

func TestOpenCodeGoWindows(t *testing.T) {
	withFake(t, map[string]any{"usage": map[string]any{
		"rolling": map[string]any{"percent": 25.5},
		"weekly":  map[string]any{"percent": 60.0, "resetsAt": "2026-12-10T00:00:00Z"},
	}}, nil)
	snap, err := queryOpenCodeGo(context.Background(), Profile{BaseURL: "https://opencode.ai/zen/go", APIKey: "k"})
	if err != nil || len(snap.Windows) != 2 || snap.Windows[0].Utilization != 25.5 || snap.Windows[1].ResetsAt == nil {
		t.Fatalf("opencode go=%+v err=%v", snap, err)
	}
}

func TestCommandCodeFlexibleShape(t *testing.T) {
	withFake(t, map[string]any{"usage": map[string]any{
		"rolling": map[string]any{"percent": 32.0},
		"weekly":  map[string]any{"used_percent": 41.0},
	}}, nil)
	snap, err := queryCommandCode(context.Background(), Profile{BaseURL: "https://api.commandcode.ai/provider/v1", APIKey: "k"})
	if err != nil || len(snap.Windows) != 2 || snap.Windows[0].Utilization != 32 || snap.Windows[1].Utilization != 41 {
		t.Fatalf("commandcode=%+v err=%v", snap, err)
	}
	withFake(t, map[string]any{"balance": 9.5, "currency": "USD"}, nil)
	snap, err = queryCommandCode(context.Background(), Profile{APIKey: "k"})
	if err != nil || snap.Balance == nil || *snap.Balance.Remaining != 9.5 {
		t.Fatalf("commandcode balance=%+v err=%v", snap, err)
	}
}

func TestDetectTemplates(t *testing.T) {
	cases := map[string]string{
		"https://api.deepseek.com":               "deepseek",
		"https://openrouter.ai/api/v1":           "openrouter",
		"https://api.siliconflow.cn/v1":          "siliconflow",
		"https://api.stepfun.com/v1":             "stepfun",
		"https://opencode.ai/zen/go":             "opencode_go",
		"https://opencode.ai/zen/v1":             "opencode_zen",
		"https://api.commandcode.ai/provider/v1": "commandcode",
		"https://api.openai.com/v1":              "",
	}
	for base, want := range cases {
		if got := Detect(Profile{BaseURL: base}); got != want {
			t.Errorf("Detect(%q)=%q want %q", base, got, want)
		}
	}
}

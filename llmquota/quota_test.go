package llmquota

import (
	"context"
	"errors"
	"strings"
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

	// DeepSeek 真实返回：金额是字符串，且多币种里 USD 为 0.00——必须选中
	// 有余额的 CNY 1.26 而不是第一项 USD 0.00（此前的 shape 错误就来自这里）。
	withFake(t, map[string]any{"is_available": true, "balance_infos": []any{
		map[string]any{"currency": "USD", "total_balance": "0.00", "granted_balance": "0.00", "topped_up_balance": "0.00"},
		map[string]any{"currency": "CNY", "total_balance": "1.26", "granted_balance": "0.00", "topped_up_balance": "1.26"},
	}}, nil)
	snap, err = queryDeepSeekBalance(context.Background(), Profile{APIKey: "k"})
	if err != nil || snap.Balance == nil || *snap.Balance.Remaining != 1.26 || snap.Balance.Unit != "CNY" {
		t.Fatalf("deepseek string balance=%+v err=%v", snap, err)
	}

	// 全零时退回第一项，而不是报错。
	withFake(t, map[string]any{"balance_infos": []any{
		map[string]any{"currency": "USD", "total_balance": "0.00"},
		map[string]any{"currency": "CNY", "total_balance": "0.00"},
	}}, nil)
	snap, err = queryDeepSeekBalance(context.Background(), Profile{APIKey: "k"})
	if err != nil || snap.Balance == nil || *snap.Balance.Remaining != 0 || snap.Balance.Unit != "USD" {
		t.Fatalf("deepseek all-zero=%+v err=%v", snap, err)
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

func TestDetectTemplates(t *testing.T) {
	cases := map[string]string{
		"https://api.deepseek.com":      "deepseek",
		"https://openrouter.ai/api/v1":  "openrouter",
		"https://api.siliconflow.cn/v1": "siliconflow",
		"https://api.stepfun.com/v1":    "stepfun",
		"https://opencode.ai/zen/go":    "opencode_go",
		"https://opencode.ai/zen/v1":    "opencode_zen",
		// CommandCode 的额度在 /alpha 控制面（推理平面没有 usage 路由）。
		"https://api.commandcode.ai/provider/v1": "commandcode",
		"https://api.openai.com/v1":              "",
	}
	for base, want := range cases {
		if got := Detect(Profile{BaseURL: base}); got != want {
			t.Errorf("Detect(%q)=%q want %q", base, got, want)
		}
	}
}

// TestCommandCodeAlphaShapes mirrors the live /alpha payloads: rolling windows
// only appear when limited=true, and monthly utilization folds credit pools plus
// period spend the same way cc-switch does.
func TestCommandCodeAlphaShapes(t *testing.T) {
	live := map[string]map[string]any{
		"/alpha/whoami": {
			"success": true,
			"user":    map[string]any{"id": "u1"},
			"org":     nil,
		},
		"/alpha/billing/credits": {
			"credits": map[string]any{
				"monthlyCredits": 0.05, "purchasedCredits": 0, "freeCredits": 0,
			},
			"windowLimits": map[string]any{
				"limited":  true,
				"fiveHour": map[string]any{"used": 3.5, "cap": 14.0, "resetAt": float64(1798761600000)},
				"weekly":   map[string]any{"used": 7.0, "cap": 35.0, "resetAt": 0.0},
			},
		},
		"/alpha/billing/subscriptions": {
			"success": true,
			"data": map[string]any{
				"status": "active", "planId": "price_1",
				"currentPeriodStart": "2026-11-18T07:51:25.000Z",
				"currentPeriodEnd":   "2026-12-18T07:51:25.000Z",
			},
		},
		"/alpha/usage/summary": {"totalCost": 70.0},
	}
	old := getJSONFn
	getJSONFn = func(_ context.Context, endpoint string, _ map[string]string, _ string) (map[string]any, error) {
		for path, body := range live {
			if strings.HasPrefix(endpoint, "https://api.commandcode.ai"+path) {
				return body, nil
			}
		}
		return nil, &Error{Kind: "http", Status: 404}
	}
	t.Cleanup(func() { getJSONFn = old })

	snap, err := queryCommandCode(context.Background(), Profile{BaseURL: "https://api.commandcode.ai/provider/v1", APIKey: "k"})
	if err != nil {
		t.Fatalf("commandcode err=%v", err)
	}
	if len(snap.Windows) != 3 {
		t.Fatalf("windows=%+v, want fiveHour/weekly/monthly", snap.Windows)
	}
	if snap.Windows[0].Utilization < 24.9 || snap.Windows[0].Utilization > 25.1 {
		t.Fatalf("fiveHour util=%v want 25", snap.Windows[0].Utilization)
	}
	if snap.Windows[1].ResetsAt != nil {
		t.Fatalf("resetAt=0 must not produce a reset time, got %v", snap.Windows[1].ResetsAt)
	}
	// total = 70 spent + 0.05 remaining → 99.93%
	if m := snap.Windows[2].Utilization; m < 99.9 || m > 99.96 {
		t.Fatalf("monthly util=%v want ~99.93", m)
	}
	if snap.Windows[2].ResetsAt == nil {
		t.Fatal("monthly window should carry the subscription period end")
	}

	// limited=false：不给滚动窗口，只剩月度。
	live["/alpha/billing/credits"] = map[string]any{
		"credits":      map[string]any{"monthlyCredits": 5.0},
		"windowLimits": map[string]any{"limited": false},
	}
	snap, err = queryCommandCode(context.Background(), Profile{APIKey: "k"})
	if err != nil || len(snap.Windows) != 1 || snap.Windows[0].Key != "monthly" {
		t.Fatalf("unlimited plan=%+v err=%v", snap, err)
	}
}

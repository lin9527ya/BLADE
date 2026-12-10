// Package llmquota queries a small set of provider-side balance endpoints for
// display only. It never participates in routing, never writes configuration,
// and never returns upstream response bodies in errors. Only providers with a
// stable, documented-enough balance endpoint are included; unsupported profiles
// simply show local token usage.
package llmquota

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Window struct {
	Key         string     `json:"key"`
	Label       string     `json:"label"`
	Utilization float64    `json:"utilization"` // used percentage 0..100
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
}

type Balance struct {
	Remaining *float64 `json:"remaining,omitempty"`
	Used      *float64 `json:"used,omitempty"`
	Total     *float64 `json:"total,omitempty"`
	Unit      string   `json:"unit,omitempty"`
}

type Snapshot struct {
	Plan    string   `json:"plan,omitempty"`
	Windows []Window `json:"windows,omitempty"`
	Balance *Balance `json:"balance,omitempty"`
}

type Profile struct {
	ID      int64
	Name    string
	BaseURL string
	Model   string
	Proxy   string
	APIKey  string
}

type Meta struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	AutoDetect  bool   `json:"auto_detect"`
	ShowBalance bool   `json:"show_balance"`
}

type Template struct {
	Meta
	Detect func(Profile) bool
	Query  func(context.Context, Profile) (Snapshot, error)
}

type Error struct {
	Kind   string
	Status int
	Cause  error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Kind == "" {
		if e.Cause != nil {
			return e.Cause.Error()
		}
		return "quota error"
	}
	if e.Status > 0 {
		return fmt.Sprintf("%s (status %d)", e.Kind, e.Status)
	}
	if e.Cause == nil {
		return e.Kind
	}
	return e.Kind + ": " + e.Cause.Error()
}

var registry = []*Template{
	{
		Meta:   Meta{ID: "deepseek", Label: "DeepSeek 余额", AutoDetect: true, ShowBalance: true},
		Detect: func(p Profile) bool { return hostIn(hostOf(p.BaseURL), "api.deepseek.com") },
		Query:  queryDeepSeekBalance,
	},
	{
		Meta:   Meta{ID: "openrouter", Label: "OpenRouter 余额", AutoDetect: true, ShowBalance: true},
		Detect: func(p Profile) bool { return hostIn(hostOf(p.BaseURL), "openrouter.ai") },
		Query:  queryOpenRouterBalance,
	},
	{
		Meta:   Meta{ID: "siliconflow", Label: "硅基流动余额", AutoDetect: true, ShowBalance: true},
		Detect: func(p Profile) bool { return hostIn(hostOf(p.BaseURL), "api.siliconflow.cn", "api.siliconflow.com") },
		Query:  querySiliconFlowBalance,
	},
	{
		Meta:   Meta{ID: "stepfun", Label: "阶跃星辰余额", AutoDetect: true, ShowBalance: true},
		Detect: func(p Profile) bool { return hostIn(hostOf(p.BaseURL), "api.stepfun.com") },
		Query:  queryStepFunBalance,
	},
	{
		Meta:   Meta{ID: "opencode_go", Label: "OpenCode Go 订阅额度", AutoDetect: true},
		Detect: func(p Profile) bool { return hostIn(hostOf(p.BaseURL), "opencode.ai") && pathHas(p.BaseURL, "/zen/go") },
		Query:  queryOpenCodeGo,
	},
	{
		Meta: Meta{ID: "opencode_zen", Label: "OpenCode Zen 额度", AutoDetect: true},
		Detect: func(p Profile) bool {
			return hostIn(hostOf(p.BaseURL), "opencode.ai") && pathHas(p.BaseURL, "/zen") && !pathHas(p.BaseURL, "/zen/go")
		},
		Query: queryOpenCodeZen,
	},
	{
		// CommandCode 的额度不在推理数据面（/provider/*，那里没有任何 usage 路由），
		// 而在官方 CLI 使用的 /alpha 控制面：whoami、billing/credits、
		// billing/subscriptions、usage/summary 四个只读端点。参考 cc-switch 的实现。
		Meta:   Meta{ID: "commandcode", Label: "CommandCode 额度", AutoDetect: true},
		Detect: func(p Profile) bool { return hostIn(hostOf(p.BaseURL), "api.commandcode.ai") },
		Query:  queryCommandCode,
	},
}

func List() []Meta {
	out := make([]Meta, 0, len(registry))
	for _, t := range registry {
		out = append(out, t.Meta)
	}
	return out
}

func Find(id string) *Template {
	for _, t := range registry {
		if strings.EqualFold(t.ID, id) {
			return t
		}
	}
	return nil
}

func Detect(p Profile) string {
	for _, t := range registry {
		if t.AutoDetect && t.Detect != nil && t.Detect(p) {
			return t.ID
		}
	}
	return ""
}

func hostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func hostIn(host string, domains ...string) bool {
	for _, d := range domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

func pathHas(raw string, parts ...string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	path := strings.ToLower(u.Path)
	for _, p := range parts {
		if strings.Contains(path, p) {
			return true
		}
	}
	return false
}

func timeField(m map[string]any, keys ...string) *time.Time {
	for _, key := range keys {
		if s, ok := m[key].(string); ok && s != "" {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				return &t
			}
		}
	}
	return nil
}

func ptr(v float64) *float64 { return &v }

// getJSONFn is replaceable in tests; production always uses getJSON.
var getJSONFn = getJSON

func getJSON(ctx context.Context, endpoint string, headers map[string]string, proxy string) (map[string]any, error) {
	var transport http.RoundTripper = &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err != nil {
			return nil, &Error{Kind: "proxy", Cause: err}
		}
		transport = &http.Transport{Proxy: http.ProxyURL(u), TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, &Error{Kind: "request", Cause: err}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &Error{Kind: "network", Cause: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Kind: "http", Status: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, &Error{Kind: "read", Cause: err}
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: "shape", Cause: err}
	}
	return out, nil
}

func obj(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func arr(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}

func num(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		v, ok := m[k]
		if !ok {
			continue
		}
		switch x := v.(type) {
		case float64:
			return x, true
		case json.Number:
			f, err := x.Float64()
			return f, err == nil
		case string:
			// 不少供应商把金额作为字符串返回（DeepSeek 的 total_balance 就是
			// "1.26"）。只接受能完整解析成数字的字符串，空串/带单位的一律视为
			// 缺失，避免把 "N/A" 这类占位符读成 0。
			s := strings.TrimSpace(x)
			if s == "" {
				return 0, false
			}
			f, err := strconv.ParseFloat(s, 64)
			return f, err == nil
		}
	}
	return 0, false
}

func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok {
			return v
		}
	}
	return ""
}

func bearer(p Profile) string { return "Bearer " + strings.TrimSpace(p.APIKey) }

func queryDeepSeekBalance(ctx context.Context, p Profile) (Snapshot, error) {
	body, err := getJSONFn(ctx, "https://api.deepseek.com/user/balance", map[string]string{"Authorization": bearer(p)}, p.Proxy)
	if err != nil {
		return Snapshot{}, err
	}
	infos := arr(body["balance_infos"])
	if len(infos) == 0 {
		return Snapshot{}, &Error{Kind: "shape"}
	}
	// 接口通常同时返回多个币种（例如 USD 0.00 + CNY 1.26）。取余额非零的那个，
	// 全为零时退回第一项——展示"有余额的币种"比"API 返回的第一项"更符合卡片用途。
	var picked map[string]any
	var pickedTotal float64
	for _, raw := range infos {
		info := obj(raw)
		total, ok := num(info, "total_balance")
		if !ok {
			continue
		}
		if picked == nil || (pickedTotal == 0 && total != 0) {
			picked, pickedTotal = info, total
		}
	}
	if picked == nil {
		return Snapshot{}, &Error{Kind: "shape"}
	}
	unit := str(picked, "currency")
	if unit == "" {
		unit = "USD"
	}
	return Snapshot{Balance: &Balance{Remaining: ptr(pickedTotal), Unit: unit}}, nil
}

func queryOpenRouterBalance(ctx context.Context, p Profile) (Snapshot, error) {
	body, err := getJSONFn(ctx, "https://openrouter.ai/api/v1/credits", map[string]string{"Authorization": bearer(p)}, p.Proxy)
	if err != nil {
		return Snapshot{}, err
	}
	data := obj(body["data"])
	credits, ok1 := num(data, "total_credits")
	used, ok2 := num(data, "total_usage")
	if !ok1 || !ok2 {
		return Snapshot{}, &Error{Kind: "shape"}
	}
	return Snapshot{Balance: &Balance{Remaining: ptr(credits - used), Used: ptr(used), Total: ptr(credits), Unit: "USD"}}, nil
}

func querySiliconFlowBalance(ctx context.Context, p Profile) (Snapshot, error) {
	domain := "api.siliconflow.cn"
	unit := "CNY"
	if hostIn(hostOf(p.BaseURL), "api.siliconflow.com") {
		domain, unit = "api.siliconflow.com", "USD"
	}
	body, err := getJSONFn(ctx, "https://"+domain+"/v1/user/info", map[string]string{"Authorization": bearer(p)}, p.Proxy)
	if err != nil {
		return Snapshot{}, err
	}
	data := obj(body["data"])
	if data == nil {
		data = body
	}
	total, ok := num(data, "totalBalance", "balance")
	if !ok {
		return Snapshot{}, &Error{Kind: "shape"}
	}
	return Snapshot{Balance: &Balance{Remaining: ptr(total), Unit: unit}}, nil
}

func queryOpenCodeZen(ctx context.Context, p Profile) (Snapshot, error) {
	return queryOpenCodeUsage(ctx, p, "https://opencode.ai/zen/v1/usage")
}

func queryOpenCodeGo(ctx context.Context, p Profile) (Snapshot, error) {
	return queryOpenCodeUsage(ctx, p, "https://opencode.ai/zen/go/v1/usage")
}

func queryOpenCodeUsage(ctx context.Context, p Profile, endpoint string) (Snapshot, error) {
	body, err := getJSONFn(ctx, endpoint, map[string]string{"Authorization": bearer(p)}, p.Proxy)
	if err != nil {
		var qe *Error
		if errors.As(err, &qe) && qe.Status == http.StatusForbidden {
			return Snapshot{}, &Error{Kind: "no_plan", Cause: errors.New("该 Key 没有 OpenCode 订阅或订阅已结束")}
		}
		return Snapshot{}, err
	}
	usage := obj(body["usage"])
	windows := []Window{}
	for _, w := range []struct{ key, label string }{
		{"rolling", "滚动 5 小时"},
		{"weekly", "每周"},
		{"monthly", "每月"},
	} {
		item := obj(usage[w.key])
		if item == nil {
			continue
		}
		percent, ok := num(item, "percent")
		if !ok {
			continue
		}
		win := Window{Key: w.key, Label: w.label, Utilization: math.Max(0, math.Min(100, percent))}
		if percent > 0 {
			win.ResetsAt = timeField(item, "resetsAt")
		}
		windows = append(windows, win)
	}
	if len(windows) == 0 {
		return Snapshot{}, &Error{Kind: "shape"}
	}
	return Snapshot{Windows: windows}, nil
}

// commandCodeAPIBase 是 /alpha 控制面的固定根域名：推理数据面用
// /provider/v1，控制面始终在根域名下，不能复用配置里的 Base URL 路径。
const commandCodeAPIBase = "https://api.commandcode.ai"

// queryCommandCode reads CommandCode's subscription quota from the /alpha
// control-plane endpoints used by its own CLI. The provider API documents no
// usage route on the inference plane (/provider/v1/usage is 404), so a naive
// implementation reports a permanent error; these four read-only routes are what
// the official client uses.
//
// Shape (verified against a live key):
//
//	/alpha/whoami?limits=1        -> {user, org, limits}
//	/alpha/billing/credits        -> {credits:{monthlyCredits,purchasedCredits,freeCredits},
//	                                  windowLimits:{limited,fiveHour:{used,cap,resetAt},weekly:{...}}}
//	/alpha/billing/subscriptions  -> {data:{currentPeriodStart,currentPeriodEnd,planId,status}}
//	/alpha/usage/summary          -> {totalCost,...}
//
// We surface the rolling windows as utilization percentages and fold the credit
// pools plus period spend into a monthly utilization, matching cc-switch so both
// tools read the same numbers.
func queryCommandCode(ctx context.Context, p Profile) (Snapshot, error) {
	hdr := map[string]string{"Authorization": bearer(p), "Accept": "application/json"}
	fetch := func(path, query string) (map[string]any, error) {
		return getJSONFn(ctx, commandCodeAPIBase+path+query, hdr, p.Proxy)
	}

	who, err := fetch("/alpha/whoami", "?limits=1")
	if err != nil {
		return Snapshot{}, err
	}
	orgID := ""
	if org := obj(who["org"]); org != nil {
		orgID, _ = org["id"].(string)
	}
	orgQuery := ""
	if orgID != "" {
		orgQuery = "?orgId=" + url.QueryEscape(orgID)
	}

	credits, err := fetch("/alpha/billing/credits", orgQuery)
	if err != nil {
		return Snapshot{}, err
	}
	// 订阅是可选的：个人 Key 可能没有订阅记录，缺它只影响套餐名与周期重置时间。
	subscription, _ := fetch("/alpha/billing/subscriptions", orgQuery)
	var periodStart string
	if data := obj(subscription["data"]); data != nil {
		periodStart, _ = data["currentPeriodStart"].(string)
	}
	summaryQuery := orgQuery
	if periodStart != "" {
		sep := "?"
		if summaryQuery != "" {
			sep = "&"
		}
		summaryQuery += sep + "since=" + url.QueryEscape(periodStart)
	}
	summary, err := fetch("/alpha/usage/summary", summaryQuery)
	if err != nil {
		return Snapshot{}, err
	}

	snap := Snapshot{}

	// 滚动窗口：只在 limited=true 时返回，百分比 = used/cap；cap<=0 视为缺失。
	if wl := obj(credits["windowLimits"]); wl != nil {
		if limited, _ := wl["limited"].(bool); limited {
			for _, w := range []struct{ key, label string }{
				{"fiveHour", "滚动 5 小时"},
				{"weekly", "每周"},
			} {
				item := obj(wl[w.key])
				if item == nil {
					continue
				}
				used, ok1 := num(item, "used")
				cap, ok2 := num(item, "cap")
				if !ok1 || !ok2 || cap <= 0 {
					continue
				}
				win := Window{
					Key: w.key, Label: w.label,
					Utilization: math.Max(0, math.Min(100, used/cap*100)),
				}
				// resetAt 是毫秒时间戳；0 表示"本窗口尚未开始/无重置"。
				if ms, ok := num(item, "resetAt"); ok && ms > 0 {
					t := time.UnixMilli(int64(ms))
					win.ResetsAt = &t
				}
				snap.Windows = append(snap.Windows, win)
			}
		}
	}

	// 月度额度：已花 + 剩余 = 总池；口径与 cc-switch 一致（credits 三池相加）。
	if pool := obj(credits["credits"]); pool != nil {
		remaining := 0.0
		for _, k := range []string{"monthlyCredits", "purchasedCredits", "freeCredits"} {
			if v, ok := num(pool, k); ok && v > 0 {
				remaining += v
			}
		}
		spent, _ := num(summary, "totalCost")
		if spent < 0 {
			spent = 0
		}
		total := spent + remaining
		util := 0.0
		if total > 0 {
			util = spent / total * 100
		}
		win := Window{Key: "monthly", Label: "本月额度", Utilization: math.Max(0, math.Min(100, util))}
		if data := obj(subscription["data"]); data != nil {
			if s, _ := data["currentPeriodEnd"].(string); s != "" {
				if t, perr := time.Parse(time.RFC3339, s); perr == nil {
					win.ResetsAt = &t
				}
			}
		}
		snap.Windows = append(snap.Windows, win)
	}

	if len(snap.Windows) == 0 {
		return Snapshot{}, &Error{Kind: "shape"}
	}
	return snap, nil
}

func queryStepFunBalance(ctx context.Context, p Profile) (Snapshot, error) {
	body, err := getJSONFn(ctx, "https://api.stepfun.com/v1/accounts", map[string]string{"Authorization": bearer(p)}, p.Proxy)
	if err != nil {
		return Snapshot{}, err
	}
	balance, ok := num(body, "balance")
	if !ok {
		return Snapshot{}, &Error{Kind: "shape"}
	}
	return Snapshot{Balance: &Balance{Remaining: ptr(balance), Unit: "CNY"}}, nil
}

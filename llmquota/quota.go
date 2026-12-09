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
	"fmt"
	"io"
	"net/http"
	"net/url"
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
	Kind  string
	Cause error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Kind == "" {
		return e.Cause.Error()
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
		return nil, fmt.Errorf("status %d", resp.StatusCode)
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
		if v, ok := m[k]; ok {
			switch x := v.(type) {
			case float64:
				return x, true
			case json.Number:
				f, err := x.Float64()
				return f, err == nil
			}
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
	info := obj(infos[0])
	total, ok := num(info, "total_balance")
	if !ok {
		return Snapshot{}, &Error{Kind: "shape"}
	}
	unit := str(info, "currency")
	if unit == "" {
		unit = "USD"
	}
	return Snapshot{Balance: &Balance{Remaining: ptr(total), Unit: unit}}, nil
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

package intel

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	hunterDefaultBaseURL = "https://hunter.qianxin.com"
	hunterMaxSize        = 100
)

func init() { register("hunter", func(cfg Config) Provider { return &hunter{cfg: cfg} }) }

type hunter struct {
	cfg    Config
	mu     sync.Mutex
	cached *http.Client
}

func (h *hunter) Name() string { return "hunter" }

func (h *hunter) base() string {
	if b := strings.TrimSpace(h.cfg.BaseURL); b != "" {
		return strings.TrimRight(b, "/")
	}
	return hunterDefaultBaseURL
}

func (h *hunter) client() (*http.Client, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cached != nil {
		return h.cached, nil
	}
	cl, err := buildIntelHTTPClient(h.cfg)
	if err != nil {
		return nil, err
	}
	h.cached = cl
	return cl, nil
}

func (h *hunter) get(ctx context.Context, pathAndQuery string) ([]byte, error) {
	cl, err := h.client()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.base()+pathAndQuery, nil)
	if err != nil {
		return nil, err
	}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上 Hunter（%v）：检查网络/代理设置", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 Hunter 应答失败：%v", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("Hunter 拒绝访问（HTTP %d）：API Key 可能无效或已过期", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("Hunter 返回 HTTP %d：%s", resp.StatusCode, clipBody(raw))
	}
	return raw, nil
}

func hunterErr(code int, msg string) error {
	m := strings.TrimSpace(msg)
	low := strings.ToLower(m)
	switch {
	case code == 401 || strings.Contains(low, "key") || strings.Contains(m, "认证") || strings.Contains(m, "无效"):
		return fmt.Errorf("Hunter 拒绝了这次查询：%s（检查 系统设置 → 情报源 里的 Hunter Key）", m)
	case strings.Contains(low, "quota") || strings.Contains(m, "积分") || strings.Contains(m, "额度") || strings.Contains(m, "不足"):
		return fmt.Errorf("Hunter 额度不足：%s", m)
	case strings.Contains(low, "syntax") || strings.Contains(m, "语法"):
		return fmt.Errorf("Hunter 查询语法有误：%s（使用 Hunter 原生语法，如 domain=\"example.com\"）", m)
	}
	return fmt.Errorf("Hunter 查询失败（code=%d）：%s", code, m)
}

func (h *hunter) Search(ctx context.Context, req Query) (Result, error) {
	if strings.TrimSpace(h.cfg.Key) == "" {
		return Result{}, fmt.Errorf("未配置 Hunter API Key：请在 系统设置 → 情报源 里填入")
	}
	expr := strings.TrimSpace(req.Expr)
	if expr == "" {
		return Result{}, fmt.Errorf("查询表达式不能为空（Hunter 语法，如 domain=\"example.com\"）")
	}
	limit := normalizeIntelLimit(req.Limit, hunterMaxSize)
	vals := url.Values{}
	vals.Set("api-key", strings.TrimSpace(h.cfg.Key))
	vals.Set("search", base64.URLEncoding.EncodeToString([]byte(expr)))
	vals.Set("page", "1")
	vals.Set("page_size", strconv.Itoa(limit))
	vals.Set("is_web", "3")

	raw, err := h.get(ctx, "/openApi/search?"+vals.Encode())
	if err != nil {
		return Result{}, err
	}
	var resp struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Total     int    `json:"total"`
			RestQuota string `json:"rest_quota"`
			Arr       []struct {
				URL      string `json:"url"`
				IP       string `json:"ip"`
				Port     int    `json:"port"`
				Domain   string `json:"domain"`
				WebTitle string `json:"web_title"`
				Protocol string `json:"protocol"`
				Number   string `json:"number"`
				Company  string `json:"company"`
				Banner   string `json:"banner"`
			} `json:"arr"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return Result{}, fmt.Errorf("Hunter 应答不是合法 JSON（%v）：%s", err, clipBody(raw))
	}
	if resp.Code != 200 {
		return Result{}, hunterErr(resp.Code, resp.Message)
	}
	total := resp.Data.Total
	if total < len(resp.Data.Arr) {
		total = len(resp.Data.Arr)
	}
	out := Result{
		Provider:  "hunter",
		Expr:      expr,
		Fields:    []string{"host", "ip", "port", "protocol", "domain", "title", "icp"},
		Total:     total,
		QueriedAt: time.Now(),
	}
	for _, row := range resp.Data.Arr {
		host := strings.TrimSpace(row.URL)
		if host == "" {
			host = strings.TrimSpace(row.Domain)
		}
		a := Asset{
			Host:     host,
			IP:       strings.TrimSpace(row.IP),
			Port:     row.Port,
			Protocol: strings.TrimSpace(row.Protocol),
			Domain:   strings.TrimSpace(row.Domain),
			Title:    strings.TrimSpace(row.WebTitle),
			ICP:      strings.TrimSpace(row.Number),
		}
		if c := strings.TrimSpace(row.Company); c != "" {
			a.setExtra("company", c)
		}
		out.Assets = append(out.Assets, a)
	}
	return out, nil
}

func (h *hunter) Info(ctx context.Context) (map[string]any, error) {
	if strings.TrimSpace(h.cfg.Key) == "" {
		return nil, fmt.Errorf("未配置 Hunter API Key")
	}
	vals := url.Values{}
	vals.Set("api-key", strings.TrimSpace(h.cfg.Key))
	vals.Set("search", base64.URLEncoding.EncodeToString([]byte(`ip="1.1.1.1"`)))
	vals.Set("page", "1")
	vals.Set("page_size", "1")
	raw, err := h.get(ctx, "/openApi/search?"+vals.Encode())
	if err != nil {
		return nil, err
	}
	var resp struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("Hunter 应答不是合法 JSON（%v）：%s", err, clipBody(raw))
	}
	if resp.Code != 200 {
		return nil, hunterErr(resp.Code, resp.Message)
	}
	info := map[string]any{"provider": "hunter"}
	for _, k := range []string{"rest_quota", "consume_quota", "account_type"} {
		if v, ok := resp.Data[k]; ok {
			info[k] = v
		}
	}
	return info, nil
}

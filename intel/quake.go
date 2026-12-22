package intel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	quakeDefaultBaseURL = "https://quake.360.net"
	quakeMaxSize        = 100
)

func init() { register("quake", func(cfg Config) Provider { return &quake{cfg: cfg} }) }

type quake struct {
	cfg    Config
	mu     sync.Mutex
	cached *http.Client
}

func (q *quake) Name() string { return "quake" }

func (q *quake) base() string {
	if b := strings.TrimSpace(q.cfg.BaseURL); b != "" {
		return strings.TrimRight(b, "/")
	}
	return quakeDefaultBaseURL
}

func (q *quake) client() (*http.Client, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.cached != nil {
		return q.cached, nil
	}
	cl, err := buildIntelHTTPClient(q.cfg)
	if err != nil {
		return nil, err
	}
	q.cached = cl
	return cl, nil
}

func (q *quake) do(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	cl, err := q.client()
	if err != nil {
		return nil, err
	}
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, q.base()+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-QuakeToken", strings.TrimSpace(q.cfg.Key))
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上 Quake（%v）：检查网络/代理设置", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 Quake 应答失败：%v", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("Quake 拒绝访问（HTTP %d）：API Key 可能无效或已过期", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("Quake 返回 HTTP %d：%s", resp.StatusCode, clipBody(raw))
	}
	return raw, nil
}

func quakeErr(code any, msg string) error {
	m := strings.TrimSpace(msg)
	low := strings.ToLower(m)
	switch {
	case strings.Contains(low, "token") || strings.Contains(low, "auth") || strings.Contains(m, "认证") || strings.Contains(m, "无效"):
		return fmt.Errorf("Quake 拒绝了这次查询：%s（检查 系统设置 → 情报源 里的 Quake Key）", m)
	case strings.Contains(low, "credit") || strings.Contains(low, "quota") || strings.Contains(m, "积分") || strings.Contains(m, "额度"):
		return fmt.Errorf("Quake 额度不足：%s", m)
	case strings.Contains(low, "syntax") || strings.Contains(m, "语法"):
		return fmt.Errorf("Quake 查询语法有误：%s（使用 Quake 原生语法，如 domain:\"example.com\"）", m)
	}
	return fmt.Errorf("Quake 查询失败（code=%v）：%s", code, m)
}

func (q *quake) Search(ctx context.Context, req Query) (Result, error) {
	if strings.TrimSpace(q.cfg.Key) == "" {
		return Result{}, fmt.Errorf("未配置 Quake API Key：请在 系统设置 → 情报源 里填入")
	}
	expr := strings.TrimSpace(req.Expr)
	if expr == "" {
		return Result{}, fmt.Errorf("查询表达式不能为空（Quake 语法，如 domain:\"example.com\"）")
	}
	limit := normalizeIntelLimit(req.Limit, quakeMaxSize)
	payload, _ := json.Marshal(map[string]any{
		"query":        expr,
		"start":        0,
		"size":         limit,
		"ignore_cache": false,
	})
	raw, err := q.do(ctx, http.MethodPost, "/api/v3/search/quake_service", payload)
	if err != nil {
		return Result{}, err
	}
	var resp struct {
		Code    any    `json:"code"`
		Message string `json:"message"`
		Data    []struct {
			IP       string `json:"ip"`
			Port     int    `json:"port"`
			Hostname string `json:"hostname"`
			Domain   string `json:"domain"`
			Service  struct {
				Name string `json:"name"`
				HTTP struct {
					Host   string `json:"host"`
					Title  string `json:"title"`
					Server string `json:"server"`
					ICP    struct {
						MainLicence struct {
							Licence string `json:"licence"`
						} `json:"main_licence"`
					} `json:"icp"`
				} `json:"http"`
			} `json:"service"`
		} `json:"data"`
		Meta struct {
			Pagination struct {
				Total int `json:"total"`
			} `json:"pagination"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return Result{}, fmt.Errorf("Quake 应答不是合法 JSON（%v）：%s", err, clipBody(raw))
	}
	if n, ok := numOf(resp.Code); !ok || n != 0 {
		return Result{}, quakeErr(resp.Code, resp.Message)
	}
	total := resp.Meta.Pagination.Total
	if total < len(resp.Data) {
		total = len(resp.Data)
	}
	out := Result{
		Provider:  "quake",
		Expr:      expr,
		Fields:    []string{"host", "ip", "port", "protocol", "domain", "title", "server", "icp"},
		Total:     total,
		QueriedAt: time.Now(),
	}
	for _, row := range resp.Data {
		host := strings.TrimSpace(row.Service.HTTP.Host)
		if host == "" {
			host = strings.TrimSpace(row.Hostname)
		}
		if host == "" {
			host = strings.TrimSpace(row.Domain)
		}
		a := Asset{
			Host:     host,
			IP:       strings.TrimSpace(row.IP),
			Port:     row.Port,
			Protocol: strings.TrimSpace(row.Service.Name),
			Domain:   strings.TrimSpace(row.Domain),
			Title:    strings.TrimSpace(row.Service.HTTP.Title),
			Server:   strings.TrimSpace(row.Service.HTTP.Server),
			ICP:      strings.TrimSpace(row.Service.HTTP.ICP.MainLicence.Licence),
		}
		out.Assets = append(out.Assets, a)
	}
	return out, nil
}

func (q *quake) Info(ctx context.Context) (map[string]any, error) {
	if strings.TrimSpace(q.cfg.Key) == "" {
		return nil, fmt.Errorf("未配置 Quake API Key")
	}
	raw, err := q.do(ctx, http.MethodGet, "/api/v3/user/info", nil)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("Quake 应答不是合法 JSON（%v）：%s", err, clipBody(raw))
	}
	if n, ok := numOf(root["code"]); !ok || n != 0 {
		msg, _ := root["message"].(string)
		return nil, quakeErr(root["code"], msg)
	}
	if data, ok := root["data"].(map[string]any); ok {
		return data, nil
	}
	return root, nil
}

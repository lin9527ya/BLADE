package intel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	shodanDefaultBaseURL = "https://api.shodan.io"
	shodanMaxSize        = 100
)

func init() { register("shodan", func(cfg Config) Provider { return &shodan{cfg: cfg} }) }

type shodan struct {
	cfg    Config
	mu     sync.Mutex
	cached *http.Client
}

func (s *shodan) Name() string { return "shodan" }

func (s *shodan) base() string {
	if b := strings.TrimSpace(s.cfg.BaseURL); b != "" {
		return strings.TrimRight(b, "/")
	}
	return shodanDefaultBaseURL
}

func (s *shodan) client() (*http.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached != nil {
		return s.cached, nil
	}
	cl, err := buildIntelHTTPClient(s.cfg)
	if err != nil {
		return nil, err
	}
	s.cached = cl
	return cl, nil
}

func (s *shodan) get(ctx context.Context, pathAndQuery string) ([]byte, error) {
	cl, err := s.client()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base()+pathAndQuery, nil)
	if err != nil {
		return nil, err
	}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上 Shodan（%v）：检查网络/代理设置", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 Shodan 应答失败：%v", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("Shodan 拒绝访问（HTTP %d）：API Key 可能无效或权限不足", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errObj) == nil && strings.TrimSpace(errObj.Error) != "" {
			return nil, fmt.Errorf("Shodan 查询失败：%s", strings.TrimSpace(errObj.Error))
		}
		return nil, fmt.Errorf("Shodan 返回 HTTP %d：%s", resp.StatusCode, clipBody(raw))
	}
	return raw, nil
}

func (s *shodan) Search(ctx context.Context, req Query) (Result, error) {
	if strings.TrimSpace(s.cfg.Key) == "" {
		return Result{}, fmt.Errorf("未配置 Shodan API Key：请在 系统设置 → 情报源 里填入")
	}
	expr := strings.TrimSpace(req.Expr)
	if expr == "" {
		return Result{}, fmt.Errorf("查询表达式不能为空（Shodan 语法，如 hostname:example.com port:443）")
	}
	limit := normalizeIntelLimit(req.Limit, shodanMaxSize)
	vals := url.Values{}
	vals.Set("key", strings.TrimSpace(s.cfg.Key))
	vals.Set("query", expr)
	vals.Set("minify", "true")

	raw, err := s.get(ctx, "/shodan/host/search?"+vals.Encode())
	if err != nil {
		return Result{}, err
	}
	var resp struct {
		Total   int `json:"total"`
		Matches []struct {
			IPStr     string   `json:"ip_str"`
			Port      int      `json:"port"`
			Transport string   `json:"transport"`
			Product   string   `json:"product"`
			Hostnames []string `json:"hostnames"`
			Domains   []string `json:"domains"`
			HTTP      *struct {
				Host   string `json:"host"`
				Title  string `json:"title"`
				Server string `json:"server"`
			} `json:"http"`
		} `json:"matches"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return Result{}, fmt.Errorf("Shodan 应答不是合法 JSON（%v）：%s", err, clipBody(raw))
	}
	out := Result{
		Provider:  "shodan",
		Expr:      expr,
		Fields:    []string{"host", "ip", "port", "protocol", "domain", "title", "server"},
		Total:     resp.Total,
		QueriedAt: time.Now(),
	}
	for i, m := range resp.Matches {
		if i >= limit {
			break
		}
		host := ""
		title := ""
		server := strings.TrimSpace(m.Product)
		if m.HTTP != nil {
			host = strings.TrimSpace(m.HTTP.Host)
			title = strings.TrimSpace(m.HTTP.Title)
			if sv := strings.TrimSpace(m.HTTP.Server); sv != "" {
				server = sv
			}
		}
		if host == "" && len(m.Hostnames) > 0 {
			host = strings.TrimSpace(m.Hostnames[0])
		}
		domain := ""
		if len(m.Domains) > 0 {
			domain = strings.TrimSpace(m.Domains[0])
		}
		proto := strings.TrimSpace(m.Transport)
		if m.HTTP != nil {
			if m.Port == 443 || m.Port == 8443 {
				proto = "https"
			} else {
				proto = "http"
			}
		}
		out.Assets = append(out.Assets, Asset{
			Host:     host,
			IP:       strings.TrimSpace(m.IPStr),
			Port:     m.Port,
			Protocol: proto,
			Domain:   domain,
			Title:    title,
			Server:   server,
		})
	}
	if out.Total < len(out.Assets) {
		out.Total = len(out.Assets)
	}
	return out, nil
}

func (s *shodan) Info(ctx context.Context) (map[string]any, error) {
	if strings.TrimSpace(s.cfg.Key) == "" {
		return nil, fmt.Errorf("未配置 Shodan API Key")
	}
	vals := url.Values{}
	vals.Set("key", strings.TrimSpace(s.cfg.Key))
	raw, err := s.get(ctx, "/api-info?"+vals.Encode())
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("Shodan 应答不是合法 JSON（%v）：%s", err, clipBody(raw))
	}
	return m, nil
}

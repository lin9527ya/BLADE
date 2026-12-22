package intel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	crtshDefaultBaseURL = "https://crt.sh"
	crtshMaxSize        = 200
)

func init() { register("crtsh", func(cfg Config) Provider { return &crtsh{cfg: cfg} }) }

// crtsh queries Certificate Transparency logs on crt.sh for passive subdomain
// discovery. It requires zero API key and deduplicates wildcard/SAN entries.
type crtsh struct {
	cfg    Config
	mu     sync.Mutex
	cached *http.Client
}

func (c *crtsh) Name() string { return "crtsh" }

func (c *crtsh) base() string {
	if b := strings.TrimSpace(c.cfg.BaseURL); b != "" {
		return strings.TrimRight(b, "/")
	}
	return crtshDefaultBaseURL
}

func (c *crtsh) client() (*http.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached != nil {
		return c.cached, nil
	}
	cl, err := buildIntelHTTPClient(c.cfg)
	if err != nil {
		return nil, err
	}
	c.cached = cl
	return cl, nil
}

// normalizeCrtshDomain accepts either a bare domain ("example.com") or a
// FOFA-like expression (`domain="example.com"` / `*.example.com`).
func normalizeCrtshDomain(expr string) string {
	s := strings.TrimSpace(expr)
	for _, prefix := range []string{"domain=", "cert=", "host="} {
		if strings.HasPrefix(strings.ToLower(s), prefix) {
			s = strings.TrimSpace(s[len(prefix):])
			break
		}
	}
	s = strings.Trim(s, `"' `)
	s = strings.TrimPrefix(s, "*.")
	s = strings.TrimPrefix(s, "%.")
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return strings.ToLower(strings.TrimSpace(s))
}

func (c *crtsh) Search(ctx context.Context, req Query) (Result, error) {
	domain := normalizeCrtshDomain(req.Expr)
	if domain == "" || !strings.Contains(domain, ".") || strings.ContainsAny(domain, " \t\r\n") {
		return Result{}, fmt.Errorf("crtsh 表达式需为有效域名（如 example.com），收到 %q", req.Expr)
	}
	limit := normalizeIntelLimit(req.Limit, crtshMaxSize)
	cl, err := c.client()
	if err != nil {
		return Result{}, err
	}
	vals := url.Values{}
	vals.Set("q", "%."+domain)
	vals.Set("output", "json")
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base()+"/?"+vals.Encode(), nil)
	if err != nil {
		return Result{}, err
	}
	httpReq.Header.Set("Accept", "application/json")
	resp, err := cl.Do(httpReq)
	if err != nil {
		return Result{}, fmt.Errorf("连不上 crt.sh（%v）：检查网络/代理设置", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 12<<20))
	if err != nil {
		return Result{}, fmt.Errorf("读取 crt.sh 应答失败：%v", err)
	}
	if resp.StatusCode >= 400 {
		return Result{}, fmt.Errorf("crt.sh 返回 HTTP %d：%s", resp.StatusCode, clipBody(raw))
	}
	var entries []struct {
		NameValue  string `json:"name_value"`
		CommonName string `json:"common_name"`
		IssuerName string `json:"issuer_name"`
		NotAfter   string `json:"not_after"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return Result{}, fmt.Errorf("crt.sh 应答不是合法 JSON（%v）：%s", err, clipBody(raw))
	}
	byHost := map[string]Asset{}
	for _, e := range entries {
		names := strings.Split(e.NameValue+"\n"+e.CommonName, "\n")
		for _, n := range names {
			h := strings.ToLower(strings.TrimSpace(n))
			h = strings.TrimPrefix(h, "*.")
			if h == "" || strings.ContainsAny(h, " \t@*") || !strings.Contains(h, ".") {
				continue
			}
			if _, exists := byHost[h]; exists {
				continue
			}
			a := Asset{
				Host:     h,
				Domain:   domain,
				Protocol: "https",
				Port:     443,
			}
			if e.NotAfter != "" {
				a.setExtra("cert_not_after", e.NotAfter)
			}
			byHost[h] = a
		}
	}
	hosts := make([]string, 0, len(byHost))
	for h := range byHost {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	out := Result{
		Provider:  "crtsh",
		Expr:      domain,
		Fields:    []string{"host", "domain", "protocol", "port"},
		Total:     len(hosts),
		QueriedAt: time.Now(),
	}
	for i, h := range hosts {
		if i >= limit {
			break
		}
		out.Assets = append(out.Assets, byHost[h])
	}
	return out, nil
}

func (c *crtsh) Info(ctx context.Context) (map[string]any, error) {
	return map[string]any{
		"provider":     "crtsh",
		"key_required": false,
		"base_url":     c.base(),
		"status":       "ready",
	}, nil
}

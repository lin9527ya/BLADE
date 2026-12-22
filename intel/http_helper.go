package intel

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func buildIntelHTTPClient(cfg Config) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if p := strings.TrimSpace(cfg.Proxy); p != "" {
		pu, err := url.Parse(p)
		if err != nil {
			return nil, fmt.Errorf("代理地址不合法：%v", err)
		}
		switch strings.ToLower(pu.Scheme) {
		case "http", "https", "socks5":
		case "socks5h":
			pu.Scheme = "socks5"
		default:
			return nil, fmt.Errorf("代理只支持 http/https/socks5/socks5h，收到 %q", p)
		}
		transport.Proxy = http.ProxyURL(pu)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &http.Client{Transport: transport, Timeout: timeout}, nil
}

func normalizeIntelLimit(limit, maxLimit int) int {
	if limit <= 0 {
		limit = 20
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	return limit
}

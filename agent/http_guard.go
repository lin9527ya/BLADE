package agent

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/lin9527ya/blade/guard"
)

// HTTP 侧防蜜罐反制护栏：初始 URL 与实际拨号 IP 都不得落到云元数据/链路本地/
// 多播/未指定地址；DNS rebinding 通过“解析后只拨已校验的 IP”收敛。平台本机
// 管理端口/密钥路径由 guard 的平台自身硬守卫在工具调用前拦下。
const httpMaxResponseBytes = 16 << 20 // 单次响应体上限（解压后）；避免大响应/压缩炸弹拖垮平台

func httpForbiddenIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip.Equal(awsIPv6MetaIP) || ip.Equal(net.ParseIP("169.254.169.254")) || ip.Equal(net.ParseIP("169.254.170.2")) {
		return true
	}
	return false
}

func httpForbiddenHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	switch h {
	case "metadata.google.internal", "instance-data", "instance-data.ec2.internal":
		return true
	}
	return false
}

// validateInitialHTTPTarget validates the first URL of an HTTP tool call with the
// same metadata/link-local class checks used for redirects (redirect validation
// remains in validateRedirectTarget). Loopback/private addresses stay allowed here
// because authorized local/internal targets and tests use them; platform self-ports
// are blocked by guard's self-guard before the tool runs.
func (t *ToolSet) validateInitialHTTPTarget(ctx context.Context, u *url.URL) error {
	if u == nil {
		return fmt.Errorf("目标 URL 为空")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("仅允许 http/https 目标（当前 %q）", u.Scheme)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return fmt.Errorf("目标 URL 缺少主机名")
	}
	if httpForbiddenHost(host) {
		return fmt.Errorf("目标主机 %q 是云元数据域名，已拒绝", host)
	}
	if reason, blocked := guard.CheckOutboundDestination(host, effectivePort(u), net.ParseIP(host)); blocked {
		return fmt.Errorf("%s", reason)
	}
	if ip := net.ParseIP(host); ip != nil {
		if httpForbiddenIP(ip) {
			return fmt.Errorf("目标地址 %s 属于受限地址（元数据/链路本地/多播/未指定）", ip)
		}
		return nil
	}
	lctx, cancel := context.WithTimeout(ctx, 3_000_000_000)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(lctx, host)
	if err != nil {
		return nil // 解析失败交给实际请求报错；不把 DNS 抖动伪装成安全拒绝
	}
	for _, a := range addrs {
		if httpForbiddenIP(a.IP) {
			return fmt.Errorf("目标主机 %q 解析到受限地址 %s（元数据/链路本地/多播/未指定），已拒绝", host, a.IP)
		}
		if reason, blocked := guard.CheckOutboundDestination(host, effectivePort(u), a.IP); blocked {
			return fmt.Errorf("%s", reason)
		}
	}
	return nil
}

// safeDialContext resolves the destination, rejects forbidden IPs, then dials the
// validated IP directly so a DNS answer cannot change between check and connect
// (DNS rebinding). Hostname SNI/HTTP Host stays handled by net/http.
func safeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip != nil {
		if httpForbiddenIP(ip) {
			return nil, fmt.Errorf("拒绝连接受限地址 %s", ip)
		}
		if reason, blocked := guard.CheckOutboundDestination(host, port, ip); blocked {
			return nil, fmt.Errorf("%s", reason)
		}
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("无法解析主机 %q", host)
	}
	var lastErr error
	for _, a := range addrs {
		if httpForbiddenIP(a.IP) {
			return nil, fmt.Errorf("主机 %q 解析到受限地址 %s，已拒绝连接", host, a.IP)
		}
		if reason, blocked := guard.CheckOutboundDestination(host, port, a.IP); blocked {
			return nil, fmt.Errorf("%s", reason)
		}
	}
	for _, a := range addrs {
		var d net.Dialer
		conn, derr := d.DialContext(ctx, network, net.JoinHostPort(a.IP.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	return nil, lastErr
}

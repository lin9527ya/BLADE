package guard

import (
	"fmt"
	"net"
	"strings"
)

// protectedServiceHosts are platform-internal service hostnames that a model
// tool (or a redirect/DNS answer induced by target content) must never reach.
// They are defense-in-depth alongside the task scope gate; loopback self-ports
// are handled by isSelfGuardPort below.
var protectedServiceHosts = map[string]bool{
	"postgres":             true,
	"searxng":              true,
	"blade":                true,
	"redis":                true,
	"host.docker.internal": true,
}

// CheckOutboundDestination is the shared dial-time policy used by control-plane
// HTTP clients. It rejects cloud metadata/link-local addresses, platform
// self-ports reached through loopback/private addresses, and protected internal
// service hostnames. It is intentionally independent of the task-scope check
// (which runs earlier on tool arguments) so redirects, encoded IPs and DNS
// rebinding cannot bypass the platform self-protection boundary.
//
// It returns (reason, blocked). ip may be nil when only a hostname is known.
func CheckOutboundDestination(host, port string, ip net.IP) (string, bool) {
	h := strings.ToLower(strings.TrimSuffix(strings.Trim(strings.TrimSpace(host), "[]"), "."))
	if h == "" {
		return "", false
	}
	if ip == nil && net.ParseIP(h) != nil {
		ip = net.ParseIP(h)
	}
	if protectedServiceHosts[h] {
		return fmt.Sprintf("访问平台内部服务主机 %s 被拒绝", h), true
	}
	if metadataDomain.MatchString(h) || (ip != nil && (ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast())) {
		return fmt.Sprintf("访问云元数据/链路本地地址 %s 被拒绝", h), true
	}
	if ip != nil {
		if v4 := ip.To4(); v4 != nil {
			ip = v4
		}
		if ip.Equal(net.ParseIP("169.254.169.254")) || ip.Equal(net.ParseIP("169.254.170.2")) ||
			(awsIPv6MetaIP != nil && ip.Equal(awsIPv6MetaIP)) {
			return fmt.Sprintf("访问云元数据地址 %s 被拒绝", ip), true
		}
		if ip.IsMulticast() || ip.IsUnspecified() {
			return fmt.Sprintf("访问受限地址 %s 被拒绝", ip), true
		}
	}
	loopbackish := isLoopbackHost(h) || (ip != nil && (ip.IsLoopback() || ip.IsUnspecified()))
	if loopbackish && isSelfGuardPort(port) {
		return fmt.Sprintf("访问平台本机自身监听端口 %s:%s 被拒绝（模型/目标内容不得调用平台管理接口）", h, port), true
	}
	// Private and loopback targets stay allowed when the task scope authorizes
	// them (local/internal pentest targets); only platform-owned addresses/ports
	// are hard-blocked here.
	return "", false
}

// awsIPv6MetaIP mirrors the IPv6 EC2 metadata endpoint (fd00:ec2::254).
var awsIPv6MetaIP = net.ParseIP("fd00:ec2::254")

package db

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// ErrAssetIPFakeIP marks an address inside RFC 2544 (198.18.0.0/15), the
// standard virtual fake-ip pool allocated by Clash / Mihomo / Sing-Box / Surge
// TUN proxies. Those addresses are host-local placeholders that never belong to
// the target and must not be stored as target IP assets or task scopes.
var ErrAssetIPFakeIP = errors.New("tun fake-ip address")

// IsTUNFakeIPAddr reports whether ip falls inside RFC 2544 (198.18.0.0/15),
// used by transparent TUN proxy enhanced-mode fake-ip pools.
func IsTUNFakeIPAddr(ip net.IP) bool {
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	return v4[0] == 198 && (v4[1] == 18 || v4[1] == 19)
}

// IsTUNFakeIP reports whether raw (an IP literal or CIDR such as
// "198.18.0.239" or "198.18.0.0/24") falls inside RFC 2544 (198.18.0.0/15).
func IsTUNFakeIP(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	if ip := net.ParseIP(s); ip != nil {
		return IsTUNFakeIPAddr(ip)
	}
	if ip, _, err := net.ParseCIDR(s); err == nil {
		return IsTUNFakeIPAddr(ip)
	}
	return false
}

// FakeIPRejectionError returns a descriptive error wrapping ErrAssetIPFakeIP so
// callers and LLM agents immediately understand why the address was rejected.
func FakeIPRejectionError(ip string) error {
	return fmt.Errorf(
		"%w: 检测到 %s 属于本机 TUN fake-ip 网段（198.18.0.0/15，Clash/Mihomo 虚拟占位地址），非目标真实 IP，已拒绝登记；"+
			"请勿依据本地 DNS 判断子域存活或扫描该地址，核实真实解析/存活请通过出口代理 HTTP/TLS 探活或 DoH",
		ErrAssetIPFakeIP, strings.TrimSpace(ip),
	)
}

// FilterFakeIPRecordValues strips RFC 2544 (198.18.0.0/15) entries from a
// subdomain's DNS record values (including legacy comma-separated elements),
// returning the kept values and the stripped fake IPs.
func FilterFakeIPRecordValues(values []string) (kept []string, stripped []string) {
	if len(values) == 0 {
		return nil, nil
	}
	for _, rv := range values {
		parts := strings.Split(rv, ",")
		if len(parts) == 1 {
			candidate := strings.TrimSpace(rv)
			if IsTUNFakeIP(candidate) {
				stripped = append(stripped, candidate)
				continue
			}
			kept = append(kept, rv)
			continue
		}
		var subKept []string
		for _, p := range parts {
			candidate := strings.TrimSpace(p)
			if candidate == "" {
				continue
			}
			if IsTUNFakeIP(candidate) {
				stripped = append(stripped, candidate)
				continue
			}
			subKept = append(subKept, candidate)
		}
		if len(subKept) > 0 {
			kept = append(kept, strings.Join(subKept, ","))
		}
	}
	return kept, stripped
}

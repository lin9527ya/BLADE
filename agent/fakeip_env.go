package agent

import (
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lin9527ya/blade/db"
)

type tunFakeIPMatch struct {
	Iface string
	IP    string
}

var (
	tunFakeIPMu        sync.Mutex
	tunFakeIPCheckedAt time.Time
	tunFakeIPCached    []tunFakeIPMatch
	tunFakeIPCacheTTL  = 30 * time.Second

	// listNetInterfaceAddrs is swappable in tests so unit tests stay deterministic
	// regardless of whether the developer's host currently runs a TUN proxy.
	listNetInterfaceAddrs = defaultListNetInterfaceAddrs
)

func defaultListNetInterfaceAddrs() ([]tunFakeIPMatch, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var matches []tunFakeIPMatch
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if db.IsTUNFakeIPAddr(ip) {
				v4 := ip.To4()
				if v4 != nil {
					ip = v4
				}
				matches = append(matches, tunFakeIPMatch{
					Iface: iface.Name,
					IP:    ip.String(),
				})
			}
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].Iface != matches[j].Iface {
			return matches[i].Iface < matches[j].Iface
		}
		return matches[i].IP < matches[j].IP
	})
	return matches, nil
}

// detectHostTUNFakeIP returns active host network interfaces bound to RFC 2544
// (198.18.0.0/15), cached briefly so repeated prompt assembly stays cheap while
// still reflecting live TUN proxy toggles.
func detectHostTUNFakeIP() []tunFakeIPMatch {
	tunFakeIPMu.Lock()
	defer tunFakeIPMu.Unlock()
	if !tunFakeIPCheckedAt.IsZero() && time.Since(tunFakeIPCheckedAt) < tunFakeIPCacheTTL {
		return append([]tunFakeIPMatch(nil), tunFakeIPCached...)
	}
	matches, err := listNetInterfaceAddrs()
	if err != nil {
		return nil
	}
	tunFakeIPCached = matches
	tunFakeIPCheckedAt = time.Now()
	return append([]tunFakeIPMatch(nil), matches...)
}

func resetTUNFakeIPCache() {
	tunFakeIPMu.Lock()
	tunFakeIPCheckedAt = time.Time{}
	tunFakeIPCached = nil
	tunFakeIPMu.Unlock()
}

// tunFakeIPEnvBlock returns a short, purely factual host-environment notice when
// the host currently has a TUN fake-ip interface (198.18.0.0/15) up, and an empty
// string otherwise. It does not restrict exploration; it only prevents agents from
// mistaking Clash/Mihomo virtual DNS placeholders for real target IPs or live subdomains.
func tunFakeIPEnvBlock() string {
	matches := detectHostTUNFakeIP()
	if len(matches) == 0 {
		return ""
	}
	parts := make([]string, 0, len(matches))
	for _, m := range matches {
		if m.Iface != "" {
			parts = append(parts, fmt.Sprintf("%s: %s", m.Iface, m.IP))
		} else {
			parts = append(parts, m.IP)
		}
	}
	return fmt.Sprintf(
		"\n\n【运行环境事实：本机 TUN fake-ip】\n"+
			"检测到当前宿主机网络接口（%s）启用了 TUN fake-ip 模式（198.18.0.0/15，RFC 2544）。"+
			"本机直接发起的 DNS 查询（包括 dig/nslookup/host/dnsx 指定 8.8.8.8 或 1.1.1.1）均会被 TUN 劫持并返回 198.18.x.x 虚拟占位地址——"+
			"该网段不是目标真实 IP，也不能证明子域存在或存活，请勿将其当作目标主机、登记为 IP 资产或用于端口扫描；"+
			"核实域名真实解析或存活请通过出口代理进行 HTTP/TLS 探测或使用 DoH（HTTPS DNS）查询。",
		strings.Join(parts, ", "),
	)
}

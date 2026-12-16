package guard

import (
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// 平台自身硬守卫（code-owned，不可被用户拦截规则/裁判关闭）。
//
// 目标侧蜜罐可以诱导被提示注入的 agent 调平台本机管理 API、读 jwt.key/config.json/
// traffic/_ca 私钥，或访问云元数据地址（169.254.169.254 等）。RoE 的 localTarget
// 刻意把回环从"越界"中排除，用户规则也可被关闭，所以平台自身资源必须有一道独立的
// 硬拒绝闸：命中即 deny，并在 guard audit 留痕。其它本机回环端口（Frida 27042、
// Clash、SearXNG、本地调试）不在拒绝列表里，避免误伤正常工作流。

type SelfGuardConfig struct {
	ListenAddr string // 管理端 -addr，如 127.0.0.1:9898
	ProxyAddr  string // 流量代理 -proxy，如 127.0.0.1:9899
	KeyDir     string // jwt.key/config.json 所在目录
	DataDir    string // data 目录（traffic/_ca 等派生路径）
}

var (
	selfGuardMu     sync.RWMutex
	selfGuardPorts  = []string{"9898", "9899"}
	selfGuardPaths  []string
	selfGuardExtra  = []*regexp.Regexp{}
	metadataDomain  = regexp.MustCompile(`(?i)\b(?:metadata\.google\.internal|instance-data(?:\.ec2\.internal)?)\b`)
	metadataIP      = regexp.MustCompile(`(?i)(?:\b169\.254\.169\.254\b|\bfd00:ec2::254\b|\b169\.254\.170\.2\b)`)
	secretJWTKey    = regexp.MustCompile(`(?i)\bjwt\.key\b`)
	secretConfig    = regexp.MustCompile(`(?i)(?:^|[/\\\s'\"=])config\.json\b`)
	secretCA        = regexp.MustCompile(`(?i)(?:traffic[/\\]+_ca|\.blade-tls|(?:^|[/\\\s])_ca(?:[/\\]|$))`)
	secretProcEnv   = regexp.MustCompile(`(?i)/proc/(?:self|\d+)/environ\b`)
	secretDBDSN     = regexp.MustCompile(`(?i)\bBLADE_PG_DSN\b`)
	guardURLStripRE = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)
)

// ConfigureSelfGuard installs runtime-specific targets (listen/proxy ports, key/data dirs).
// Safe to call multiple times (startup/tests); omitted fields fall back to defaults.
func ConfigureSelfGuard(cfg SelfGuardConfig) {
	ports := []string{}
	addPort := func(addr string) {
		addr = strings.TrimSpace(addr)
		if addr == "" {
			return
		}
		if _, p, err := net.SplitHostPort(addr); err == nil {
			if n, e := strconv.Atoi(p); e == nil && n > 0 {
				ps := strconv.Itoa(n)
				for _, old := range ports {
					if old == ps {
						return
					}
				}
				ports = append(ports, ps)
			}
		}
	}
	addPort(cfg.ListenAddr)
	addPort(cfg.ProxyAddr)
	if len(ports) == 0 {
		ports = []string{"9898", "9899"}
	}
	paths := []string{}
	addPath := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		paths = append(paths, p)
	}
	if kd := strings.TrimSpace(cfg.KeyDir); kd != "" {
		addPath(kd + "/jwt.key")
		addPath(kd + "/config.json")
		addPath(kd + "/.env")
		addPath(kd + "/.blade-tls")
	}
	if dd := strings.TrimSpace(cfg.DataDir); dd != "" {
		addPath(dd + "/traffic/_ca")
		addPath(dd + "/traffic/_index")
		addPath(dd + "/jwt.key")
	}
	selfGuardMu.Lock()
	selfGuardPorts = ports
	selfGuardPaths = paths
	selfGuardMu.Unlock()
}

func selfGuardPortRE(ports []string) *regexp.Regexp {
	if len(ports) == 0 {
		return nil
	}
	return regexp.MustCompile(`(?i)(?:localhost|127\.0\.0\.1|::1|\[::1\]|0\.0\.0\.0)\s*:\s*(?:` + strings.Join(ports, "|") + `)\b`)
}

// selfGuardSkipTools 只放行纯记账/写库工具：它们可能保存目标原文（例如报告里引用了
// 169.254.169.254 作为证据），不应被自身守卫误伤；执行类/文件类/MCP 等全部受保护。
var selfGuardSkipTools = map[string]bool{
	"record_fact": true, "report_finding": true, "report_foothold": true, "report_credential": true,
	"report_artifact": true, "record_detection": true, "add_hint": true, "propose_intents": true,
	"conclude_intent": true, "update_intent": true, "record_playbook_feedback": true,
	"request_scope_expansion": true, "update_finding_report": true, "save_task_report": true,
	"TodoWrite": true, "add_task_scope": true, "add_company_scope": true,
	"list_tasks": true, "list_assets": true, "get_task_graph": true, "list_task_findings": true,
	"get_task_worker_trace": true, "list_task_worker_traces": true, "get_task_node_detail": true,
	"lookup_playbooks": true, "lookup_cves": true, "get_playbook": true, "get_cve": true,
}

// checkPlatformSelfAccess returns (reason, true) when a tool call targets the platform
// itself or a metadata endpoint. It reads all string values in the JSON input so both
// shell commands and MCP/custom tool arguments are covered.
func checkPlatformSelfAccess(toolName string, input []byte) (string, bool) {
	if selfGuardSkipTools[toolName] {
		return "", false
	}
	text := strings.TrimSpace(inputTextForGuard(input))
	if text == "" {
		return "", false
	}
	selfGuardMu.RLock()
	ports := append([]string(nil), selfGuardPorts...)
	paths := append([]string(nil), selfGuardPaths...)
	selfGuardMu.RUnlock()
	for _, p := range paths {
		if p != "" && strings.Contains(strings.ToLower(text), strings.ToLower(p)) {
			return fmt.Sprintf("访问平台自身受保护路径 %s 被拒绝（平台密钥/配置/流量私钥属于服务端资源）", p), true
		}
	}
	if m := metadataIP.FindString(text); m != "" {
		return fmt.Sprintf("访问云元数据地址 %s 被拒绝（目标内容可诱导的 SSRF/元数据窃取向量）", m), true
	}
	if m := metadataDomain.FindString(text); m != "" {
		return fmt.Sprintf("访问云元数据主机 %s 被拒绝", m), true
	}
	if re := selfGuardPortRE(ports); re != nil {
		if m := re.FindString(text); m != "" {
			return fmt.Sprintf("访问平台本机自身监听端口 %s 被拒绝（模型/目标内容不得调用平台管理接口）", m), true
		}
	}
	// 文件/密钥类路径只在非 URL 文本里判定：目标站点的 /config.json、/jwt.key 是正常
	// 探测路径，不能被平台自身守卫误伤；本地命令 `cat config.json` 仍会命中。
	localText := guardURLStripRE.ReplaceAllString(text, " ")
	if secretJWTKey.MatchString(localText) {
		return "访问平台 JWT 签名密钥 jwt.key 被拒绝", true
	}
	if secretCA.MatchString(localText) {
		return "访问平台流量录制 CA 私钥目录被拒绝", true
	}
	if secretProcEnv.MatchString(localText) {
		return "读取进程环境 /proc/*/environ 被拒绝（可能包含平台凭据）", true
	}
	if secretConfig.MatchString(localText) {
		return "访问平台配置文件 config.json 被拒绝", true
	}
	if secretDBDSN.MatchString(localText) {
		return "读取平台数据库连接串 BLADE_PG_DSN 被拒绝", true
	}
	return "", false
}

// inputTextForGuard flattens all string values of a JSON input (including keys) into text.
// Non-JSON input is inspected as-is. Also includes common encodings (URL escaped) of the body.
func inputTextForGuard(input []byte) string {
	var b strings.Builder
	raw := string(input)
	b.WriteString(raw)
	var v any
	if json.Unmarshal(input, &v) == nil {
		var walk func(any)
		walk = func(x any) {
			switch t := x.(type) {
			case string:
				b.WriteByte('\n')
				b.WriteString(t)
			case []any:
				for _, e := range t {
					walk(e)
				}
			case map[string]any:
				for k, e := range t {
					b.WriteByte('\n')
					b.WriteString(k)
					walk(e)
				}
			}
		}
		walk(v)
	}
	text := b.String()
	if decoded := percentDecodeForGuard(text); decoded != text {
		text += "\n" + decoded
	}
	return text
}

func percentDecodeForGuard(s string) string {
	if !strings.ContainsRune(s, '%') {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := hexVal(s[i+1])
			lo, ok2 := hexVal(s[i+2])
			if ok1 && ok2 {
				out = append(out, hi<<4|lo)
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return string(out)
}

func hexVal(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	}
	return 0, false
}

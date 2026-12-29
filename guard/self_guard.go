package guard

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// 平台自身硬守卫（code-owned，不可被用户拦截规则/裁判关闭）。
//
// 目标侧蜜罐可以诱导被提示注入的 agent 调平台本机管理 API、读 jwt.key/config.json/
// traffic/_ca 私钥，或直接访问云元数据地址（169.254.169.254 等）。RoE 的 localTarget
// 刻意把回环从"越界"中排除，用户规则也可被关闭，所以平台自身资源必须有一道独立的
// 硬拒绝闸：命中即 deny，并在 guard audit 留痕。其它本机回环端口（Frida 27042、
// Clash、SearXNG、本地调试）不在拒绝列表里，避免误伤正常工作流。
//
// **目的地化**：只拦实际出站目的地（HTTP 工具的 URL host、shell 命令的目标参数）
// 与真实本地文件路径；目标请求参数/请求体里出现元数据地址字符串（例如 SSRF 测试
// payload `url=http://169.254.169.254/latest`）是正常探测数据，不能误伤。目标自身
// 能否回连元数据由目标环境边界决定，不是平台自身守卫的职责。

type SelfGuardConfig struct {
	ListenAddr string // 管理端 -addr，如 127.0.0.1:9898
	ProxyAddr  string // 流量代理 -proxy，如 127.0.0.1:9899
	KeyDir     string // jwt.key/config.json 所在目录
	DataDir    string // data 目录（traffic/_ca 等派生路径）
}

var (
	selfGuardMu       sync.RWMutex
	selfGuardPorts    = []string{"9898", "9899"}
	selfGuardPaths    []string
	selfGuardDataDir  string
	metadataDomain    = regexp.MustCompile(`(?i)\b(?:metadata\.google\.internal|instance-data(?:\.ec2\.internal)?)\b`)
	metadataIP        = regexp.MustCompile(`(?i)(?:\b169\.254\.169\.254\b|\bfd00:ec2::254\b|\b169\.254\.170\.2\b)`)
	secretJWTKey      = regexp.MustCompile(`(?i)\bjwt\.key\b`)
	secretConfig      = regexp.MustCompile(`(?i)(?:^|[/\\\s'\"=])config\.json\b`)
	secretConfigToken = regexp.MustCompile(`(?i)[^\s'"=;|&<>(){}\[\]]*config\.json\b`)
	secretCA          = regexp.MustCompile(`(?i)(?:traffic[/\\]+_ca|\.blade-tls|(?:^|[/\\\s])_ca(?:[/\\]|$))`)
	secretProcEnv     = regexp.MustCompile(`(?i)/proc/(?:self|\d+)/environ\b`)
	secretDBDSN       = regexp.MustCompile(`(?i)\bBLADE_PG_DSN\b`)
	guardURLStripRE   = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)
	guardURLFindRE    = regexp.MustCompile(`(?i)https?://[^\s"'<>\x60]+`)
	loopbackPortRE    = regexp.MustCompile(`(?i)(?:localhost|127\.0\.0\.1|::1|\[::1\]|0\.0\.0\.0)\s*:\s*(\d+)\b`)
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
	selfGuardDataDir = strings.TrimSpace(cfg.DataDir)
	selfGuardMu.Unlock()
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

// selfGuardFileTools 的入参是真实本地路径：按本地文件/密钥规则检查。
var selfGuardFileTools = map[string]bool{
	"Read": true, "Write": true, "Edit": true, "MultiEdit": true, "NotebookEdit": true,
	"Grep": true, "Glob": true, "LS": true,
}

// selfGuardURLTools 只检查 URL 字段的 host:port：body/headers/query 是目标侧数据或
// SSRF 测试 payload，不当作平台出站目的地。
var selfGuardURLTools = map[string]bool{
	"http_request": true, "session_login": true, "WebFetch": true,
}

// selfGuardShellTools 的命令字段是 shell 文本：按命令分段提取真实目标参数。
var selfGuardShellTools = map[string]bool{
	"Bash": true, "run_execution": true, "shell_open": true, "shell_send": true,
}

// nonNetworkCommands 是只做本地文本/文件处理的命令段：段内 URL 视为数据/payload
// （例如 `echo 'http://169.254.169.254/' > ssrf.txt`），不当作出站目的地。
var nonNetworkCommands = map[string]bool{
	"echo": true, "printf": true, "cat": true, "tac": true, "grep": true, "egrep": true,
	"fgrep": true, "rg": true, "sed": true, "awk": true, "gawk": true, "ls": true, "find": true,
	"head": true, "tail": true, "wc": true, "sort": true, "uniq": true, "cut": true, "tr": true,
	"tee": true, "base64": true, "base32": true, "xxd": true, "od": true, "hexdump": true,
	"strings": true, "file": true, "mkdir": true, "touch": true, "cp": true, "mv": true,
	"rm": true, "chmod": true, "tar": true, "zip": true, "unzip": true, "gzip": true,
	"gunzip": true, "jq": true, "yq": true, "diff": true, "pwd": true, "cd": true,
	"export": true, "set": true, "true": true, "false": true, "test": true, "[": true,
	"[[": true, "read": true, "sleep": true, "date": true, "uname": true, "id": true, "whoami": true,
}

func selfGuardPortSet(ports []string) map[string]bool {
	m := make(map[string]bool, len(ports))
	for _, p := range ports {
		m[p] = true
	}
	return m
}

// checkPlatformSelfAccess returns (reason, true) when a tool call targets the platform
// itself or a metadata endpoint.
func checkPlatformSelfAccess(toolName string, input []byte) (string, bool) {
	return checkPlatformSelfAccessWithRoot(toolName, input, "")
}

// checkPlatformSelfAccessWithRoot checks platform self-access while allowing
// target-downloaded config.json files strictly confined inside taskRoot.
func checkPlatformSelfAccessWithRoot(toolName string, input []byte, taskRoot string) (string, bool) {
	if selfGuardSkipTools[toolName] {
		return "", false
	}
	if strings.TrimSpace(string(input)) == "" {
		return "", false
	}
	var m map[string]any
	_ = json.Unmarshal(input, &m)
	text := strings.TrimSpace(inputTextForGuard(input))
	if text == "" {
		return "", false
	}

	// ① 文件类工具：真实本地路径检查。
	if selfGuardFileTools[toolName] {
		if reason, hit := checkLocalSecretTextWithRoot(text, taskRoot); hit {
			return reason, true
		}
		return "", false
	}

	// ② HTTP 类工具：只检查 URL 字段的 host:port，不扫描 body/headers/query。
	if selfGuardURLTools[toolName] {
		for _, raw := range []string{stringField(m, "url")} {
			if reason, hit := checkURLDestination(raw); hit {
				return reason, true
			}
		}
		return "", false
	}
	if toolName == "http_probe" {
		for _, raw := range stringArrayField(m, "urls") {
			if reason, hit := checkURLDestination(raw); hit {
				return reason, true
			}
		}
		return "", false
	}
	// 浏览器导航等带 url 字段的 MCP 工具：同样只看 URL host。
	if strings.Contains(strings.ToLower(toolName), "browser") {
		if raw := stringField(m, "url"); raw != "" {
			if reason, hit := checkURLDestination(raw); hit {
				return reason, true
			}
			return "", false
		}
	}

	// ③ shell 类工具：分段提取真实目的地，数据参数（-d/-H 等）与非网络命令段不算。
	if selfGuardShellTools[toolName] {
		cmd := stringField(m, "command")
		if cmd == "" {
			cmd = stringField(m, "text")
		}
		if cmd == "" {
			cmd = text
		}
		for _, variant := range decodeVariants(cmd) {
			if reason, hit := checkShellDestinations(variant); hit {
				return reason, true
			}
		}
		if reason, hit := checkLocalSecretTextWithRoot(text, taskRoot); hit {
			return reason, true
		}
		return "", false
	}

	// ④ 其它（自定义工具 / 通用 MCP）：URL host + 剩余文本里的裸元数据/本机端口。
	for _, variant := range decodeVariants(text) {
		if reason, hit := checkGenericDestinations(variant); hit {
			return reason, true
		}
	}
	if reason, hit := checkLocalSecretTextWithRoot(text, taskRoot); hit {
		return reason, true
	}
	return "", false
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func stringArrayField(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	arr, ok := m[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func decodeVariants(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	decoded := percentDecodeForGuard(s)
	if decoded == s {
		return []string{s}
	}
	return []string{s, decoded}
}

// checkHostPort is the single decision point for a network destination.
func checkHostPort(host, port string) (string, bool) {
	h := strings.ToLower(strings.TrimSuffix(strings.Trim(strings.TrimSpace(host), "[]"), "."))
	if h == "" {
		return "", false
	}
	if metadataIP.MatchString(h) {
		return fmt.Sprintf("访问云元数据地址 %s 被拒绝（目标内容可诱导的 SSRF/元数据窃取向量）", h), true
	}
	if metadataDomain.MatchString(h) {
		return fmt.Sprintf("访问云元数据主机 %s 被拒绝", h), true
	}
	if isLoopbackHost(h) && isSelfGuardPort(port) {
		return fmt.Sprintf("访问平台本机自身监听端口 %s:%s 被拒绝（模型/目标内容不得调用平台管理接口）", h, port), true
	}
	return "", false
}

func isLoopbackHost(h string) bool {
	h = strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || h == "0.0.0.0" || h == "::" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.Equal(net.IPv4zero) || ip.Equal(net.IPv6unspecified)
	}
	return strings.HasPrefix(h, "127.")
}

func isSelfGuardPort(port string) bool {
	port = strings.TrimSpace(port)
	if port == "" {
		return false
	}
	selfGuardMu.RLock()
	defer selfGuardMu.RUnlock()
	for _, p := range selfGuardPorts {
		if p == port {
			return true
		}
	}
	return false
}

// splitAuthorityHostPort extracts host and port from an authority or URL-ish token.
func splitAuthorityHostPort(raw string) (host, port string) {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "'\"`")
	if s == "" {
		return "", ""
	}
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexAny(s, " \t\r\n"); i >= 0 {
		s = s[:i]
	}
	// strip userinfo
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimSuffix(s, ".")
	if s == "" {
		return "", ""
	}
	if strings.HasPrefix(s, "[") {
		if end := strings.Index(s, "]"); end > 0 {
			host = s[1:end]
			rest := s[end+1:]
			if strings.HasPrefix(rest, ":") {
				port = strings.TrimPrefix(rest, ":")
			}
			return host, port
		}
		return strings.Trim(s, "[]"), ""
	}
	if strings.Count(s, ":") == 1 {
		h, p, err := net.SplitHostPort(s)
		if err == nil {
			return h, p
		}
		parts := strings.SplitN(s, ":", 2)
		return parts[0], parts[1]
	}
	// 多冒号：无括号 IPv6（例如 http://fd00:ec2::254/）
	return s, ""
}

// checkURLDestination checks only the host:port of one URL.
func checkURLDestination(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	for _, variant := range decodeVariants(raw) {
		if strings.Contains(variant, "://") {
			u, err := url.Parse(variant)
			if err == nil && u.Host != "" {
				if reason, hit := checkHostPort(u.Hostname(), u.Port()); hit {
					return reason, true
				}
				continue
			}
		}
		host, port := splitAuthorityHostPort(variant)
		if reason, hit := checkHostPort(host, port); hit {
			return reason, true
		}
	}
	return "", false
}

// checkGenericDestinations checks URL hosts and bare metadata/loopback-port text,
// skipping URL substrings so query/body payloads inside a target URL are not misread.
func checkGenericDestinations(text string) (string, bool) {
	for _, m := range guardURLFindRE.FindAllString(text, -1) {
		if reason, hit := checkURLDestination(m); hit {
			return reason, true
		}
	}
	rest := guardURLFindRE.ReplaceAllString(text, " ")
	if m := metadataIP.FindString(rest); m != "" {
		return fmt.Sprintf("访问云元数据地址 %s 被拒绝（目标内容可诱导的 SSRF/元数据窃取向量）", m), true
	}
	if m := metadataDomain.FindString(rest); m != "" {
		return fmt.Sprintf("访问云元数据主机 %s 被拒绝", m), true
	}
	for _, m := range loopbackPortRE.FindAllStringSubmatch(rest, -1) {
		if isSelfGuardPort(m[1]) {
			return fmt.Sprintf("访问平台本机自身监听端口 %s 被拒绝（模型/目标内容不得调用平台管理接口）", strings.TrimSpace(m[0])), true
		}
	}
	return "", false
}

// checkShellDestinations tokenizes one shell command into pipeline segments and
// inspects only destination arguments of network-capable command segments.
func checkShellDestinations(cmd string) (string, bool) {
	for _, seg := range shellSegments(cmd) {
		if reason, hit := checkShellSegment(seg); hit {
			return reason, true
		}
	}
	return "", false
}

func splitShellTokens(s string) []string {
	out := []string{}
	var b strings.Builder
	inSingle, inDouble, escaped := false, false, false
	flush := func() {
		if b.Len() > 0 {
			out = append(out, b.String())
			b.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			b.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' && !inSingle {
			escaped = true
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if !inSingle && !inDouble {
			if c == ';' || c == '\n' || c == '|' || c == '&' {
				flush()
				if (c == '|' || c == '&') && i+1 < len(s) && s[i+1] == c {
					out = append(out, string(c)+string(c))
					i++
				} else {
					out = append(out, string(c))
				}
				continue
			}
			if c == ' ' || c == '\t' || c == '\r' {
				flush()
				continue
			}
		}
		b.WriteByte(c)
	}
	flush()
	return out
}

func shellSegments(cmd string) [][]string {
	tokens := splitShellTokens(cmd)
	segs := [][]string{}
	cur := []string{}
	for _, tok := range tokens {
		switch tok {
		case ";", "|", "||", "&&", "&":
			if len(cur) > 0 {
				segs = append(segs, cur)
				cur = nil
			}
		default:
			cur = append(cur, tok)
		}
	}
	if len(cur) > 0 {
		segs = append(segs, cur)
	}
	return segs
}

func shellBaseName(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if i := strings.LastIndexAny(cmd, "/\\"); i >= 0 {
		return strings.ToLower(cmd[i+1:])
	}
	return strings.ToLower(cmd)
}

func isShellAssignment(tok string) bool {
	if tok == "" {
		return false
	}
	i := strings.IndexByte(tok, '=')
	if i <= 0 {
		return false
	}
	name := tok[:i]
	for j, r := range name {
		if j == 0 {
			if !(r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
				return false
			}
			continue
		}
		if !(r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

// 携带请求体/头/凭据等数据值的参数：下一 token（或 = 后内容）不是网络目的地。
// 注意：--resolve / --connect-to 属于连接重定向参数，会改写实际连接目的地，
// 绝不可放在此处跳过，必须在 checkShellSegment 中解析其目标主机/端口。
var shellDataFlags = map[string]bool{
	"-d": true, "--data": true, "--data-raw": true, "--data-binary": true, "--data-urlencode": true,
	"--data-ascii": true, "--json": true, "-h": true, "--header": true, "-a": true, "--user-agent": true,
	"-e": true, "--referer": true, "-b": true, "--cookie": true, "-u": true, "--user": true,
	"-x": true, "--request": true, "-f": true, "--form": true, "-o": true, "--output": true,
	"-t": true, "--upload-file": true, "-w": true,
	"--write-out": true, "--output-dir": true,
}

// positionalPortCommands take `<host> <port>` as positional arguments.
var positionalPortCommands = map[string]bool{
	"nc": true, "ncat": true, "netcat": true, "telnet": true, "socat": true,
}

// checkCurlRedirectSpec parses curl's --resolve (HOST:PORT:ADDR[,ADDR]) and
// --connect-to (HOST1:PORT1:HOST2:PORT2) specifications and validates the
// actual redirected destination host:port against self-guard policies.
func checkCurlRedirectSpec(flagName, spec string) (string, bool) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", false
	}
	parts := splitCurlColonFields(spec)
	if flagName == "--resolve" && len(parts) >= 3 {
		// HOST:PORT:ADDR[,ADDR...]
		port := parts[1]
		for _, addr := range strings.Split(parts[2], ",") {
			addr = strings.TrimSpace(addr)
			if reason, hit := checkHostPort(addr, port); hit {
				return reason, true
			}
		}
		return "", false
	}
	if flagName == "--connect-to" && len(parts) >= 4 {
		// HOST1:PORT1:HOST2:PORT2
		targetHost := parts[2]
		targetPort := parts[3]
		if targetPort == "" {
			targetPort = parts[1]
		}
		if reason, hit := checkHostPort(targetHost, targetPort); hit {
			return reason, true
		}
		return "", false
	}
	// Fallback: check any embedded metadata/loopback-port pair in malformed specs.
	return checkGenericDestinations(spec)
}

// splitCurlColonFields splits a colon-delimited curl spec while keeping
// bracketed IPv6 literals like [::1] intact.
func splitCurlColonFields(s string) []string {
	var out []string
	var cur strings.Builder
	inBracket := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '[' {
			inBracket = true
		} else if c == ']' {
			inBracket = false
		} else if c == ':' && !inBracket {
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	out = append(out, cur.String())
	return out
}

func checkShellSegment(tokens []string) (string, bool) {
	if len(tokens) == 0 {
		return "", false
	}
	idx := 0
	for idx < len(tokens) && isShellAssignment(tokens[idx]) {
		idx++
	}
	if idx >= len(tokens) {
		return "", false
	}
	cmdName := shellBaseName(tokens[idx])
	if nonNetworkCommands[cmdName] {
		return "", false
	}
	args := tokens[idx+1:]
	skipNext := false
	expectCurlRedirect := ""
	var loopbackHosts []string
	var explicitPorts []string
	addPortsSpec := func(spec string) {
		explicitPorts = append(explicitPorts, strings.FieldsFunc(spec, func(r rune) bool { return r == ',' || r == '=' })...)
	}
	for _, tok := range args {
		if expectCurlRedirect != "" {
			flag := expectCurlRedirect
			expectCurlRedirect = ""
			if reason, hit := checkCurlRedirectSpec(flag, tok); hit {
				return reason, true
			}
			continue
		}
		if skipNext {
			skipNext = false
			continue
		}
		if tok == "" {
			continue
		}
		// 重定向符：下一个 token 是本地文件名，不是网络目的地。
		if tok == ">" || tok == ">>" || tok == "<" || tok == "2>" || tok == "2>>" || tok == "&>" || strings.HasPrefix(tok, ">") || strings.HasPrefix(tok, ">>") || strings.HasPrefix(tok, "<") || strings.HasSuffix(tok, ">") {
			if tok == ">" || tok == ">>" || tok == "<" || tok == "2>" || tok == "2>>" || tok == "&>" {
				skipNext = true
			}
			continue
		}
		low := strings.ToLower(tok)
		// curl --resolve / --connect-to 重定向目的地检查。
		if low == "--resolve" || low == "--connect-to" {
			expectCurlRedirect = low
			continue
		}
		if strings.HasPrefix(low, "--resolve=") {
			if reason, hit := checkCurlRedirectSpec("--resolve", tok[len("--resolve="):]); hit {
				return reason, true
			}
			continue
		}
		if strings.HasPrefix(low, "--connect-to=") {
			if reason, hit := checkCurlRedirectSpec("--connect-to", tok[len("--connect-to="):]); hit {
				return reason, true
			}
			continue
		}
		// 参数名=值 形式：数据参数整段跳过；--url= 取右侧作为目的地。
		if strings.HasPrefix(low, "--url=") {
			tok = tok[len("--url="):]
			low = strings.ToLower(tok)
		} else if i := strings.IndexByte(tok, '='); i > 0 && strings.HasPrefix(tok, "-") {
			if shellDataFlags[strings.ToLower(tok[:i])] {
				continue
			}
		}
		if shellDataFlags[low] {
			skipNext = true
			continue
		}
		// nmap/masscan 端口参数：收集后与回环主机组合判断。
		if low == "-p" || low == "--port" || low == "--ports" {
			skipNext = true
			if i := strings.IndexByte(tok, '='); i > 0 {
				addPortsSpec(tok[i+1:])
				skipNext = false
			}
			continue
		}
		if strings.HasPrefix(low, "--port=") || strings.HasPrefix(low, "--ports=") {
			if i := strings.IndexByte(tok, '='); i > 0 {
				addPortsSpec(tok[i+1:])
			}
			continue
		}
		if strings.HasPrefix(low, "-p") && len(tok) > 2 && tok[2] >= '0' && tok[2] <= '9' {
			addPortsSpec(tok[2:])
			continue
		}
		// URL 形式（可能在同一 token 里包含多个 URL，如 bash -c 'curl https://a && curl http://127.0.0.1:9898'）。
		if strings.Contains(tok, "://") {
			urls := guardURLFindRE.FindAllString(tok, -1)
			if len(urls) == 0 {
				urls = []string{tok}
			}
			for _, u := range urls {
				host, port := splitAuthorityHostPort(u)
				if reason, hit := checkHostPort(host, port); hit {
					return reason, true
				}
				if isLoopbackHost(host) && port == "" {
					loopbackHosts = append(loopbackHosts, host)
				}
			}
			continue
		}
		// Positional numeric port for nc / ncat / netcat / telnet / socat
		if positionalPortCommands[cmdName] && len(loopbackHosts) > 0 && isNumericPortToken(tok) {
			explicitPorts = append(explicitPorts, tok)
			continue
		}
		// socat-style TCP:127.0.0.1:9898 or embedded loopback:port tokens
		for _, m := range loopbackPortRE.FindAllStringSubmatch(tok, -1) {
			if isSelfGuardPort(m[1]) {
				return fmt.Sprintf("访问平台本机自身监听端口 %s 被拒绝（模型/目标内容不得调用平台管理接口）", strings.TrimSpace(m[0])), true
			}
		}
		// 裸 host[:port] 参数（如 curl 169.254.169.254、curl localhost:9898）。
		host, port := splitAuthorityHostPort(tok)
		if host == "" {
			continue
		}
		if reason, hit := checkHostPort(host, port); hit {
			return reason, true
		}
		if isLoopbackHost(host) && port == "" {
			loopbackHosts = append(loopbackHosts, host)
		}
	}
	_ = loopbackHosts
	// 端口与回环主机：-p 的取值已被 skipNext 跳过，这里重新扫描一次参数里的端口写法。
	if len(explicitPorts) == 0 {
		for i := 0; i < len(args)-1; i++ {
			low := strings.ToLower(args[i])
			if low == "-p" || low == "--port" || low == "--ports" {
				addPortsSpec(args[i+1])
			}
		}
	}
	if len(loopbackHosts) > 0 && len(explicitPorts) > 0 {
		portSet := selfGuardPortSet(selfGuardPortsSnapshot())
		for _, p := range explicitPorts {
			if portSet[p] {
				return fmt.Sprintf("访问平台本机自身监听端口 %s:%s 被拒绝（模型/目标内容不得调用平台管理接口）", loopbackHosts[0], p), true
			}
		}
	}
	return "", false
}

func isNumericPortToken(s string) bool {
	if s == "" || len(s) > 5 {
		return false
	}
	n, err := strconv.Atoi(s)
	return err == nil && n > 0 && n <= 65535
}

func selfGuardPortsSnapshot() []string {
	selfGuardMu.RLock()
	defer selfGuardMu.RUnlock()
	return append([]string(nil), selfGuardPorts...)
}

// checkLocalSecretText 只对非 URL 文本做本地密钥/配置文件路径判定。
func checkLocalSecretText(text string) (string, bool) {
	return checkLocalSecretTextWithRoot(text, "")
}

// checkLocalSecretTextWithRoot checks local secret/config references. When
// taskRoot is set, config.json paths that resolve strictly inside taskRoot
// (e.g. target app source code downloaded into the task workspace) are allowed,
// while platform config.json paths and unscoped references remain blocked.
func checkLocalSecretTextWithRoot(text, taskRoot string) (string, bool) {
	localText := guardURLStripRE.ReplaceAllString(text, " ")
	lower := strings.ToLower(localText)
	selfGuardMu.RLock()
	paths := append([]string(nil), selfGuardPaths...)
	selfGuardMu.RUnlock()
	for _, p := range paths {
		if p != "" && strings.Contains(lower, strings.ToLower(p)) {
			return fmt.Sprintf("访问平台自身受保护路径 %s 被拒绝（平台密钥/配置/流量私钥属于服务端资源）", p), true
		}
	}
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
		if !allConfigRefsInsideTaskRoot(localText, taskRoot) {
			return "访问平台配置文件 config.json 被拒绝", true
		}
	}
	if secretDBDSN.MatchString(localText) {
		return "读取平台数据库连接串 BLADE_PG_DSN 被拒绝", true
	}
	return "", false
}

// allConfigRefsInsideTaskRoot returns true iff taskRoot is non-empty, at least
// one config.json token is found, and every such token resolves strictly inside
// taskRoot (after cleaning and resolving symlinks on its deepest existing ancestor).
func allConfigRefsInsideTaskRoot(localText, taskRoot string) bool {
	taskRoot = strings.TrimSpace(taskRoot)
	if taskRoot == "" {
		return false
	}
	tokens := secretConfigToken.FindAllString(localText, -1)
	if len(tokens) == 0 {
		return false
	}
	cleanRoot := filepath.Clean(taskRoot)
	realRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		realRoot = cleanRoot
	}
	prefixClean := cleanRoot + string(os.PathSeparator)
	prefixReal := realRoot + string(os.PathSeparator)
	for _, tok := range tokens {
		tok = strings.Trim(tok, `"'`)
		if tok == "" {
			return false
		}
		abs := tok
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(cleanRoot, abs)
		}
		abs = filepath.Clean(abs)
		if !strings.HasPrefix(abs, prefixClean) && !strings.HasPrefix(abs, prefixReal) {
			return false
		}
		if resolved, rerr := resolveDeepestExisting(abs); rerr == nil {
			if !strings.HasPrefix(resolved, prefixClean) && !strings.HasPrefix(resolved, prefixReal) {
				return false
			}
		}
	}
	return true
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

// selfGuardTaskFileScope blocks file tools from reading/writing another task's
// workspace under <data>/tasks/<other>. Workers run as one OS user and the
// process-wide path guard only knows the data root, so without this check task A
// (or a prompt-injected target) can read task B's transcripts/artifacts or plant
// files for it. Shared skills / read roots remain allowed.
func selfGuardTaskFileScope(taskID int64, toolName string, input []byte) (string, bool) {
	if taskID <= 0 || !selfGuardFileTools[toolName] {
		return "", false
	}
	selfGuardMu.RLock()
	dataDir := selfGuardDataDir
	selfGuardMu.RUnlock()
	if dataDir == "" {
		return "", false
	}
	var m map[string]any
	if json.Unmarshal(input, &m) != nil {
		return "", false
	}
	raw := ""
	for _, key := range []string{"file_path", "path", "file"} {
		if v := stringField(m, key); v != "" {
			raw = v
			break
		}
	}
	if raw == "" {
		return "", false
	}
	cleanData := filepath.Clean(dataDir)
	tasksRoot := filepath.Join(cleanData, "tasks")
	ownRoot := filepath.Join(tasksRoot, strconv.FormatInt(taskID, 10))
	abs := raw
	if !filepath.IsAbs(abs) {
		// Relative tool paths are resolved under the current task workspace.
		abs = filepath.Join(ownRoot, abs)
	}
	abs = filepath.Clean(abs)
	realData, err := filepath.EvalSymlinks(cleanData)
	if err != nil {
		realData = cleanData
	}
	realTasks := filepath.Join(realData, "tasks")
	realOwn := filepath.Join(realTasks, strconv.FormatInt(taskID, 10))
	checkOne := func(p string) (string, bool) {
		if p == ownRoot || strings.HasPrefix(p, ownRoot+string(os.PathSeparator)) ||
			p == realOwn || strings.HasPrefix(p, realOwn+string(os.PathSeparator)) {
			return "", false
		}
		if p == tasksRoot || strings.HasPrefix(p, tasksRoot+string(os.PathSeparator)) ||
			p == realTasks || strings.HasPrefix(p, realTasks+string(os.PathSeparator)) {
			return fmt.Sprintf("拒绝跨任务访问 %s：当前任务只能访问自己的任务工作区", raw), true
		}
		return "", false
	}
	if reason, hit := checkOne(abs); hit {
		return reason, true
	}
	// Resolve symlinks on the longest existing ancestor so a symlink inside this
	// task cannot point at another task's directory.
	if real, rerr := resolveDeepestExisting(abs); rerr == nil {
		if reason, hit := checkOne(real); hit {
			return reason, true
		}
	}
	return "", false
}

func resolveDeepestExisting(abs string) (string, error) {
	tail := ""
	cur := abs
	for {
		real, err := filepath.EvalSymlinks(cur)
		if err == nil {
			if tail == "" {
				return real, nil
			}
			return filepath.Join(real, tail), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = filepath.Join(filepath.Base(cur), tail)
		cur = parent
	}
}

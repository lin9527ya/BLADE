package intercept

// RoE（授权范围）执行层：工具调用携带的网络目标若落在任务 task_scope 之外，在
// intercept 规则与 LLM 兜底裁判之前先行裁决（ask / deny）——授权边界高于一切
// 规则配置。默认 **ask**；模式存 setting `intercept_scope_mode`（off|ask|deny），
// 环境变量 BLADE_SCOPE_ENFORCEMENT 优先，供 .env 驱动的部署直接指定。
//
// 默认取 ask 而不是 off：off 意味着越界调用**静默放行**——agent 走出授权范围时没有任何
// 人被告知，而这正是最该被看见的一件事。ask 让越界先落到人手里（宁停勿越）。
//
// 注意 ask 的决策**不带超时**（见 CheckScope 返回的 Decision 不设 TimeoutEnabled），
// 所以它会一直等到人裁决、或该工作被取消为止。这是刻意的：授权边界上「等」比「替你
// 决定」更安全，而且等待期间会持续续租、不会被看门狗回收（见 HandleAsk）。要自动裁决
// 就写 setting 为 deny，或用 BLADE_SCOPE_ENFORCEMENT=deny。
//
// 只在任务声明了可用的范围行（root_domain/subdomain/ip/cidr/keyword）时才生效；
// 纯 company/icp 行不参与主机匹配（公司展开由资产图侧完成），无可用范围行的任务
// 不改变原有行为。
//
// 时间维度见 window.go：授权不只是「能打哪些目标」，还包括「什么时候能打」——窗口存
// setting `intercept_scope_hours`（如 `09:00-18:00`，跨夜写 `22:00-06:00`，空 = 不限时），
// 与空间门共用上面这个模式开关，并在同一路径上**先于目标判定**生效。
//
// 这两个设置目前都只能经 DB（settings 表）或环境变量配置，未进系统配置页——与
// scope_mode 的现状一致；要改成页面可配的话，两者一起做才合理。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/toolpolicy"
)

// SettingScopeMode / SettingScopeHours 是授权边界的两个设置键。导出是为了让设置接口
// 用同一个常量而不是复制字符串字面量——复制迟早会漂移成两个不一样的 key。
const SettingScopeMode = "intercept_scope_mode"

// SettingScopeEmptyPolicy 控制任务没有任何可用 task_scope 行时的空间门行为：
//
//	compat（默认）—— 沿用兼容语义：无从判起时不拦截（停机开关、作业时间窗、资产闸门仍然生效）。
//	strict        —— 无法证明目标在范围内时转人工确认（ask），与安全加固期行为一致。
const SettingScopeEmptyPolicy = "intercept_scope_empty_policy"

// ScopeEmptyPolicy 返回无范围行策略：env 不可覆盖，默认 compat。
func (i *Interceptor) ScopeEmptyPolicy() string {
	return i.getSettingChoice(SettingScopeEmptyPolicy, "compat", "compat", "strict")
}

// scopeCacheTTL bounds how long a task's scope rows are reused between checks
// (Bash calls are frequent; scope rows change rarely).
const scopeCacheTTL = 30 * time.Second

type scopeCacheEntry struct {
	rows []db.TaskScope
	at   time.Time
}

// ScopeMode resolves the enforcement mode: env override > DB setting > ask.
// 未被 env 或 setting 指定时取 ask——见包注释里为什么不是 off。
func (i *Interceptor) ScopeMode() string {
	if v := strings.TrimSpace(os.Getenv("BLADE_SCOPE_ENFORCEMENT")); v == "off" || v == "ask" || v == "deny" {
		return v
	}
	return i.getSettingChoice(SettingScopeMode, "ask", "off", "ask", "deny")
}

// InvalidateTaskScope 清掉一个任务的 scope 缓存（策略切换/手工加范围后立即生效）。
func (i *Interceptor) InvalidateTaskScope(taskID int64) {
	if i == nil || taskID <= 0 {
		return
	}
	i.scopeMu.Lock()
	delete(i.scopeCache, taskID)
	i.scopeMu.Unlock()
}

// shellCommandOf extracts the network-target-bearing surface a tool call carries:
// the command field for shell-class tools, the URL for WebFetch. Tools not listed
// here carry no target this gate can read — a network-capable tool that gets added
// without a case here silently loses RoE coverage, so register new ones here (and
// in defaultEnabledTools) alongside the tool itself.
func shellCommandOf(toolName string, input []byte) string {
	return toolpolicy.Surface(toolName, input)
}

// legacyShellCommandOf 是拆分到 toolpolicy 之前的实现，保留用于对照测试；
// 生产路径已经统一走 toolpolicy.Surface。
func legacyShellCommandOf(toolName string, input []byte) string {
	switch toolName {
	case "Bash", "shell_open", "run_execution":
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(input, &in)
		return in.Command
	case "shell_send":
		var in struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(input, &in)
		return in.Text
	case "loot_upload", "loot_download":
		// 文件传输的目标同样在 host 里；远端路径一并带上（路径里可能出现内网域名/IP）。
		var in struct {
			Host       string `json:"host"`
			RemotePath string `json:"remote_path"`
		}
		_ = json.Unmarshal(input, &in)
		return strings.TrimSpace(in.Host + " " + in.RemotePath)
	case "tunnel_open":
		// 隧道只认跳板机（host）——命令由平台生成，输入里没有 command 字段。
		var in struct {
			Host string `json:"host"`
		}
		_ = json.Unmarshal(input, &in)
		return in.Host
	case "foothold_exec":
		// 与 loot_exec 同理：命令本身不含目标地址，目标在 host 里。host 是工具侧强制必填的。
		var in struct {
			Host    string `json:"host"`
			Command string `json:"command"`
		}
		_ = json.Unmarshal(input, &in)
		return strings.TrimSpace(in.Host + " " + in.Command)
	case "loot_exec":
		// host 是**必填**的（工具侧强制），因为命令本身是"在目标上执行的命令"，
		// 里面通常不含目标地址——只看 command 等于让这条工具绕过 RoE。
		var in struct {
			Host    string `json:"host"`
			Command string `json:"command"`
		}
		_ = json.Unmarshal(input, &in)
		return strings.TrimSpace(in.Host + " " + in.Command)
	case "cve_exploit":
		// 脚本正文不在模型入参里（只给 CVE 编号/资产/目标），所以必须显式提取
		// target + args 交给 RoE；否则范围门会因取不到目标而 fail-open。
		var in struct {
			Target string   `json:"target"`
			Args   []string `json:"args"`
		}
		_ = json.Unmarshal(input, &in)
		return strings.TrimSpace(in.Target + " " + strings.Join(in.Args, " "))
	case "WebFetch", "http_request":
		var in struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(input, &in)
		return in.URL
	case "session_login":
		var in struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(input, &in)
		return in.URL
	}
	return ""
}

// builtinActionTools 是**会对外动手**的内置工具：停机开关与作业时间窗管的是动手，
// 不是看图/记事实。新增动作类工具必须登记在这里，否则它只受规则/裁判约束，不受停机
// 与时间窗约束。读类内置工具刻意不在表里。
// 由 toolpolicy 的 Action 类派生。新增动作类工具在登记表里标 Class: Action 即可，
// 停机开关 / 作业时间窗 / RoE 目标提取会同时覆盖到它。
var builtinActionTools = toolpolicy.ActionTools()

// BuiltinActionTool 报告某个内置工具是否登记为动作类（受停机开关 / 作业时间窗约束）。
// 导出给测试与审计使用：这条登记漏了不会报错，只会静默失去约束。
func BuiltinActionTool(name string) bool { return builtinActionTools[name] }

// actionCacheEntry 缓存一次 tools 表查询：是否为动作类，以及执行规格里可能携带的
// 目标面（自定义 HTTP/命令工具的 URL/命令模板不在调用入参里，只在 exec 里）。
type actionCacheEntry struct {
	action  bool
	surface string
	at      time.Time
}

const actionCacheTTL = 60 * time.Second

// actionSurface 判断一次调用是否属于「动手」，并返回可做 RoE 目标提取的文本。
//
// 分类规则：
//   - 内置动作工具 → 按 shellCommandOf 抽目标；
//   - MCP 工具 → 一律算动作（平台无法证明它是只读的），扫描全部字符串入参；
//   - 自定义工具 → 回查 tools.kind，command/script/http 算动作，附带 exec 规格文本。
//
// 读类内置工具返回 false，因此不会被停机开关或范围门误伤。
func (i *Interceptor) actionSurface(toolName string, input []byte) (string, bool) {
	if builtinActionTools[toolName] {
		return shellCommandOf(toolName, input), true
	}
	if strings.HasPrefix(toolName, "mcp__") {
		return rawInputText(input), true
	}
	action, surface := i.customToolAction(toolName)
	if !action {
		return "", false
	}
	return strings.TrimSpace(rawInputText(input) + " " + surface), true
}

// customToolAction 回查 tools 表并缓存结果。DB 抖动时返回 false（不阻断工具），
// 与 enabled-tools 的失效语义一致：读不出来就退回原有行为。
func (i *Interceptor) customToolAction(toolName string) (bool, string) {
	if i.db == nil || strings.TrimSpace(toolName) == "" {
		return false, ""
	}
	i.actionMu.Lock()
	if e, ok := i.actionCache[toolName]; ok && time.Since(e.at) < actionCacheTTL {
		i.actionMu.Unlock()
		return e.action, e.surface
	}
	i.actionMu.Unlock()

	t, err := i.db.GetTool(toolName)
	if err != nil || t == nil {
		return false, ""
	}
	// builtin 工具的 kind 为空；只有自定义执行类（command/script/http）算动作。
	action := t.Kind == "command" || t.Kind == "script" || t.Kind == "http"
	surface := ""
	if action {
		surface = string(t.Exec)
	}
	i.actionMu.Lock()
	if i.actionCache == nil {
		i.actionCache = map[string]actionCacheEntry{}
	}
	i.actionCache[toolName] = actionCacheEntry{action: action, surface: surface, at: time.Now()}
	i.actionMu.Unlock()
	return action, surface
}

// rawInputText 把任意 JSON 入参里的所有字符串值拼成一段文本，供自定义/MCP 工具做
// 目标提取。它们的 schema 是用户或外部 server 定义的，平台没有字段可依赖。
func rawInputText(input []byte) string {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return string(input)
	}
	var b strings.Builder
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case string:
			b.WriteString(t)
			b.WriteByte(' ')
		case []any:
			for _, e := range t {
				walk(e)
			}
		case map[string]any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	walk(v)
	return b.String()
}

var (
	scopeURLRe    = regexp.MustCompile(`(?i)https?://([^\s/?#"'\x60]+)`)
	scopeIPRe     = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?:/\d{1,2})?\b`)
	scopeDomainRe = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:com\.cn|net\.cn|org\.cn|gov\.cn|edu\.cn|com|net|org|cn|io|gov|edu|mil|info|biz|me|co|top|xyz|shop|app|dev|tech|site|online|store|club|vip|pro|cc|tv|us|uk|jp|kr|de|fr|ru|hk|tw|sg|in|au|br|nl|eu|asia)\b`)
)

func isASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }

func isASCIIAlpha(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

func isProductIdentChar(b byte) bool {
	return isASCIIAlpha(b) || isASCIIDigit(b) || b == '-' || b == '_'
}

// isNonTargetIPContext filters false-positive dotted-quads such as RFC 9110
// User-Agent product versions (Chrome/120.0.0.0, Edg/121.0.2277.83) and 5+ segment
// numeric versions/OIDs (1.3.6.1.4.1), while keeping real IPs in URLs (//1.2.3.4),
// /dev/tcp/1.2.3.4, path-embedded IPs (/api/1.2.3.4), host:port (1.2.3.4:8080),
// and CIDRs (1.2.3.4/24).
func isNonTargetIPContext(text string, start, end int, m string) bool {
	// Reject partial matches inside 5+ segment dotted numbers/OIDs (1.2.3.4.5).
	if end+1 < len(text) && text[end] == '.' && isASCIIDigit(text[end+1]) {
		return true
	}
	if start >= 2 && text[start-1] == '.' && isASCIIDigit(text[start-2]) {
		return true
	}
	if strings.Contains(m, "/") {
		return false
	}
	if end < len(text) && text[end] == ':' && end+1 < len(text) && isASCIIDigit(text[end+1]) {
		return false
	}
	// Product/Major.Minor.Build.Patch (e.g. Chrome/120.0.0.0): single slash
	// preceded by a single-label [A-Za-z0-9_-]+ product identifier containing at
	// least one letter, and not nested after '/', '.', ':', or '@'.
	if start < 2 || text[start-1] != '/' || text[start-2] == '/' {
		return false
	}
	k := start - 1
	hasLetter := false
	for k > 0 && isProductIdentChar(text[k-1]) {
		k--
		if isASCIIAlpha(text[k]) {
			hasLetter = true
		}
	}
	if !hasLetter || k == start-1 {
		return false
	}
	if k > 0 {
		switch text[k-1] {
		case '/', '.', ':', '@':
			return false
		}
	}
	return true
}

// localTargets are never treated as out-of-scope targets: loopback and the
// machine's own proxy surface are part of the platform, not the engagement.
func localTarget(host string) bool {
	h := strings.ToLower(host)
	return h == "localhost" || h == "::1" || strings.HasPrefix(h, "127.") || h == "0.0.0.0"
}

// stripBracketsPort drops [v6]:port brackets and a trailing :port from a
// host:port token, leaving the bare host. Bare v4/v6 values pass through.
func stripBracketsPort(v string) string {
	if strings.HasPrefix(v, "[") {
		if end := strings.Index(v, "]"); end > 0 {
			return v[1:end]
		}
		return strings.Trim(v, "[]")
	}
	if strings.Count(v, ":") == 1 {
		if _, _, err := net.SplitHostPort(v); err == nil {
			return v[:strings.LastIndex(v, ":")]
		}
	}
	return v
}

// TargetHit 是一次目标抽取的命中，带来源标注（raw | percent_decoded:N | base64），
// 供越界裁决的消息与审计复盘「这个目标是怎么被看出来的」。
type TargetHit struct {
	Value  string
	Source string
}

// ExtractTargets pulls the network targets (hosts / IPs / CIDRs) out of a shell
// command. Loopback and the local recording proxy are never treated as targets.
// 保持既有签名（纯目标列表）；需要来源标注时用 ExtractTargetsDetailed。
func ExtractTargets(cmd string) []string {
	hits := ExtractTargetsDetailed(cmd)
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.Value)
	}
	return out
}

// scopeB64Re 匹配可能是 base64 载荷的 token（≥24 字符，允许尾部 = 填充）。
var scopeB64Re = regexp.MustCompile(`[A-Za-z0-9+/]{24,}={0,2}`)

// ExtractTargetsDetailed 对原文、最多 3 轮百分号解码、以及最多一层 base64 段各抽
// 一遍目标（P12 对抗混淆）：`curl http://%65%76%69%6c...`、
// `echo aHR0cDovL2V2aWwuZXhhbXBsZS5jb20= | base64 -d | bash` 这类编码过的目标不再
// 静默绕过授权范围。base64 只解一层、且解出的文本必须是可打印且含 url/域名标记
// 才采信（不递归解码，避免解码炸弹与乱码误报）。
func ExtractTargetsDetailed(cmd string) []TargetHit {
	if cmd == "" {
		return nil
	}
	cmd = expandSimpleShellVars(cmd)
	seen := map[string]bool{}
	out := make([]TargetHit, 0, 4)
	add := func(raw, source string) {
		host := cleanScopeHost(raw)
		if host == "" || localTarget(host) || seen[host] {
			return
		}
		seen[host] = true
		out = append(out, TargetHit{Value: host, Source: source})
	}
	collect := func(text, source string) {
		for _, m := range scopeURLRe.FindAllStringSubmatch(text, -1) {
			add(m[1], source)
		}
		for _, idx := range scopeIPRe.FindAllStringIndex(text, -1) {
			m := text[idx[0]:idx[1]]
			if isNonTargetIPContext(text, idx[0], idx[1], m) {
				continue
			}
			if strings.Contains(m, "/") {
				if _, _, err := net.ParseCIDR(m); err == nil {
					add(m, source)
				}
				continue
			}
			if net.ParseIP(m) != nil {
				add(m, source)
			}
		}
		for _, m := range scopeDomainRe.FindAllString(text, -1) {
			add(m, source)
		}
	}

	collect(cmd, "raw")
	cur := cmd
	for round := 1; round <= candidateDecodeRounds; round++ {
		next := decodePercentEscapes(cur)
		if next == cur {
			break
		}
		collect(next, "percent_decoded:"+strconv.Itoa(round))
		cur = next
	}
	for _, decoded := range decodeBase64Segments(cmd) {
		collect(decoded, "base64")
	}
	return out
}

// cleanScopeHost 把「抽出来的候选串」收敛成一个可判定的主机名。
//
// 为什么需要它：命令里到处是 shell 变量——`curl https://games-island.eu$p`（$p 是路径）、
// `curl https://$h/`（$h 是主机）、`curl "https://${h}/x"`。正则按分隔符截断时会把
// `$p`/`${h}` 一起吞进 host，于是范围门拿 `games-island.eu$p` 去比对授权范围——它当然
// 不匹配任何一条范围行，任务就在完全合法的请求上被判「越界」并要求审批（VPS 实测）。
//
// 规则：主机名（含 IPv6 方括号）不可能包含 shell 展开字符，遇到就截断；截断后为空
// 表示「这个候选完全由变量构成、无法静态判定」，直接丢弃（不是越界，是不知道）。
// 百分号同理：`http://%65%76...` 是编码过的目标，交给后面的百分号解码轮次去抽，
// 原始形态不该被当成一个叫 %65%76 的主机。
func cleanScopeHost(raw string) string {
	host := strings.ToLower(stripBracketsPort(raw))
	host = strings.TrimSuffix(host, ".")
	if i := strings.IndexAny(host, "$`{%}"); i >= 0 {
		host = host[:i]
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return ""
	}
	// 主机名只可能是字母/数字/点/连字符/下划线（部分内部主机）、IPv6 的冒号与方括号；
	// 出现别的字符说明抽取边界没切干净，丢弃比误判越界安全。
	// `/` 只在 CIDR 里合法（10.0.0.0/24 由 IP 正则抽出来）：主机名本身不含斜杠，
	// URL 正则也在 `/` 处截断，所以放行它不会把「主机+路径」混成一个值。
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-', r == '_', r == ':', r == '[', r == ']', r == '/':
		default:
			return ""
		}
	}
	return host
}

// scopeAssignRe 匹配命令里「简单变量赋值」：name=value / name='value' / name="value"。
// 只认字面量，不解析命令替换（`x=$(...)`）——那种解析不了，按原样留给 cleanScopeHost 丢弃。
var scopeAssignRe = regexp.MustCompile(`(?:^|[;\s&|])([A-Za-z_][A-Za-z0-9_]*)=("[^"]*"|'[^']*'|[^\s;|&]+)`)

// expandSimpleShellVars 把同一条命令里的简单赋值展开到文本里（两轮，够覆盖
// `base=https://x; api=$base/v1` 这种链式写法）。
//
// 目的只有一个：让范围门看到**真实主机**，而不是 `$h`。展开失败（变量来自环境、
// 命令替换、循环变量）时保持原样，后续 cleanScopeHost 会把无法判定的候选丢掉——
// 宁可「不知道」也不要把一个合法请求判成越界。
func expandSimpleShellVars(cmd string) string {
	vars := map[string]string{}
	for _, m := range scopeAssignRe.FindAllStringSubmatch(cmd, -1) {
		name, val := m[1], strings.TrimSpace(m[2])
		val = strings.Trim(val, `"'`)
		if name == "" || val == "" || strings.ContainsAny(val, "$`") {
			continue
		}
		vars[name] = val
	}
	if len(vars) == 0 {
		return cmd
	}
	for round := 0; round < 2; round++ {
		out := cmd
		for name, val := range vars {
			out = strings.ReplaceAll(out, "${"+name+"}", val)
			out = strings.ReplaceAll(out, "$"+name, val)
		}
		if out == cmd {
			break
		}
		cmd = out
	}
	return cmd
}

// decodeBase64Segments 找出命令里可能的 base64 段并尝试解码；只接受解出「可打印
// ASCII、有效 UTF-8、且含 http/.  /: 标记」的结果（上限 20 个 token）。
func decodeBase64Segments(cmd string) []string {
	if !strings.ContainsAny(cmd, "+/=") && !scopeB64Re.MatchString(cmd) {
		return nil
	}
	tokens := scopeB64Re.FindAllString(cmd, 20)
	var out []string
	for _, tok := range tokens {
		var decoded []byte
		var err error
		if len(tok)%4 == 0 {
			decoded, err = base64.StdEncoding.DecodeString(tok)
		} else {
			decoded, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(tok, "="))
		}
		if err != nil || len(decoded) == 0 {
			continue
		}
		s := string(decoded)
		if !utf8.ValidString(s) || !printableASCII(s) {
			continue
		}
		if !strings.Contains(s, "http") && !strings.Contains(s, ".") && !strings.Contains(s, ":") {
			continue
		}
		out = append(out, s)
	}
	return out
}

// printableASCII 报告字符串是否全部是可打印 ASCII（含空格）——base64 解出的二进制
// 垃圾在这里被挡掉。
func printableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// usableScope keeps only the scope rows that can be matched against a network
// host; company/icp rows do not participate (see the package comment).
func usableScope(rows []db.TaskScope) []db.TaskScope {
	out := make([]db.TaskScope, 0, len(rows))
	for _, r := range rows {
		switch r.Kind {
		case "root_domain", "subdomain", "ip", "cidr", "keyword":
			if scopeValue(r) != "" {
				out = append(out, r)
			}
		}
	}
	return out
}

func scopeValue(r db.TaskScope) string {
	for _, v := range []string{r.Domain, r.Net, r.Value} {
		if s := strings.TrimSpace(v); s != "" {
			return strings.ToLower(s)
		}
	}
	return ""
}

// TargetInScope reports whether one target (hostname, IP, or CIDR) is covered
// by the task's usable scope rows (Domain / Net / Value). Shared SSOT used by
// both Interceptor and Guard's taint_guard ScopeChecker.
func TargetInScope(rows []db.TaskScope, target string) bool {
	return targetInScope(usableScope(rows), target)
}

// targetInScope reports whether one target is covered by the usable scope rows:
// domain/subdomain suffix match, ip equality, cidr containment (a cidr TARGET
// must sit fully inside a scope cidr), keyword substring.
func targetInScope(rows []db.TaskScope, target string) bool {
	t := strings.ToLower(target)
	for _, r := range rows {
		v := scopeValue(r)
		if v == "" {
			continue
		}
		switch r.Kind {
		case "root_domain", "subdomain":
			if t == v || strings.HasSuffix(t, "."+v) {
				return true
			}
		case "ip":
			if t == v {
				return true
			}
		case "cidr":
			_, rn, err := net.ParseCIDR(v)
			if err != nil {
				continue
			}
			if ip := net.ParseIP(t); ip != nil {
				if rn.Contains(ip) {
					return true
				}
				continue
			}
			if _, tn, err := net.ParseCIDR(t); err == nil {
				tOnes, _ := tn.Mask.Size()
				rOnes, _ := rn.Mask.Size()
				if rn.Contains(tn.IP) && tOnes >= rOnes {
					return true
				}
			}
		case "keyword":
			if strings.Contains(t, v) {
				return true
			}
		}
	}
	return false
}

// scopeRows loads one task's scope rows through a tiny TTL cache.
func (i *Interceptor) scopeRows(taskID int64) ([]db.TaskScope, error) {
	i.scopeMu.Lock()
	entry, ok := i.scopeCache[taskID]
	i.scopeMu.Unlock()
	if ok && time.Since(entry.at) < scopeCacheTTL {
		return entry.rows, nil
	}
	rows, err := i.db.Assets().ListTaskScope(taskID)
	if err != nil {
		return nil, err
	}
	i.scopeMu.Lock()
	if i.scopeCache == nil {
		i.scopeCache = map[int64]scopeCacheEntry{}
	}
	i.scopeCache[taskID] = scopeCacheEntry{rows: rows, at: time.Now()}
	i.scopeMu.Unlock()
	return rows, nil
}

// CheckScope gates one tool call on the task's authorization scope. It returns
// (decision, true) only when the call must be gated (ask/deny); in-scope calls,
// tasks without usable scope rows, **read-only tools**, mode=off, and DB errors
// all return (zero, false) — enforcement fails open for reads, matching the
// judge's failure behavior. Action-class tools (builtin action set, custom
// command/script/http, and MCP) never bypass the kill switch or work-hours gate
// just because no target could be extracted.
func (i *Interceptor) CheckScope(ctx context.Context, taskID int64, toolName string, input json.RawMessage) (Decision, bool) {
	// 只判**动作类**工具（能对目标动手的那些）。停机期间读图、记事实这类仍然可用：
	// 停的是"动手"，不是"看"——把人锁在平台外面没有任何安全收益。
	// 分类必须覆盖自定义/MCP 工具：否则一个平台不认识的工具名会连停机开关一起跳过。
	surface, action := i.actionSurface(toolName, input)
	if !action {
		return Decision{}, false
	}
	// ① 停机开关（P35）：排在目标提取与模式判定**之前**。它不是"授权范围的一档"，
	// 而是"现在就停"——即使这条动作抽不出目标，也必须拦住。
	if on, reason := i.KillSwitchOn(); on {
		return Decision{
			Action:   "deny",
			RuleName: "[停机开关]",
			Message:  "平台已启用停机开关，所有动作一律拒绝（理由：" + reason + "）。解除开关后任务需要手动继续。",
		}, true
	}
	// ② 作业时间窗：授权不只是「能打哪些目标」，还包括「什么时候能打」。同样排在空间判定之前
	// ——窗口之外根本不该发起动作，与目标在不在范围内无关。
	//
	// P35 起窗口**与 scope_mode 解耦**：窗口是你自己配的授权边界，配了就该生效。
	// 此前 off 档会连窗口一起跳过，"设了窗口却什么都没拦"；现在 off 只关空间判定。
	// 窗口外是**硬拒**而不是审批项：窗口外该不该动手不是一个人临时能答的问题，
	// 要放宽就去改窗口设置（页面上写着怎么改）。
	//
	// 配置解析失败时如实交人工：一条写错的窗口设置若静默失效，恰恰会让客户验收时要核对的
	// 那一项无声消失（同 P12「范围读不出来时不放行」的理由）。
	if w, tzName, err := i.scopeHoursAndTZ(); err != nil {
		return Decision{
			Action:   "ask",
			RuleName: "[RoE] 作业时间窗",
			Message:  "作业时间窗设置无法解析，无法确认当前是否在允许时段内，需要人工确认：" + err.Error(),
		}, true
	} else if loc, lerr := LoadScopeLocation(tzName); lerr != nil {
		// 时区写错与窗口写错同等对待：判定口径不明确时不放行，交人工。
		return Decision{
			Action:   "ask",
			RuleName: "[RoE] 作业时间窗",
			Message:  "作业时间窗的时区设置无法识别，无法确认当前是否在允许时段内，需要人工确认：" + lerr.Error(),
		}, true
	} else if now := scopeNow(); !w.allows(now.In(loc)) {
		// 两个时间都给：一个是窗口时区里的时间（判定依据），一个是机器本地时间（人对照
		// 日志/系统时间用）。只给一个时，跨时区部署时人根本看不出为什么"明明在窗口内却被拦"。
		return Decision{
			Action:   "deny",
			RuleName: "[RoE] 作业时间窗",
			Message: fmt.Sprintf("当前不在授权作业时间窗内（允许 %s，窗口时区 %s，本机时间 %s）：窗口外不发动作；要放宽请改作业时间窗设置",
				w.Describe(), ScopeClock(now, loc), ScopeClock(now, time.Local)),
		}, true
	}
	// ③ 空间门。mode 在资产闸门之后判定：.gov/.edu 等 block 即使 scope_mode=off 也要转人工。
	// taskID == 0 是**没有任务**的上下文（对话页 / 平台 Auto agent）：它们没有 task_scope 行
	// 可比，所以这里不是"漏判"，而是**无从判起**——那类上下文照常受拦截规则与 LLM 兜底裁判
	// 约束，只是不落在 RoE 上。任务**内**的人在环路（mainagent）拿得到任务的真实 id，走的是
	// 正常判定路径，不受这条影响。
	if taskID == 0 {
		return Decision{}, false
	}
	// 动作类工具但抽不出目标：停机与时间窗已经生效，空间门无从判起。
	if surface == "" {
		return Decision{}, false
	}
	hits := ExtractTargetsDetailed(surface)
	if len(hits) == 0 {
		return Decision{}, false
	}
	// 资产闸门（全局 block ∪ 任务级 block，task allow 可覆盖）：放在空间判定之前，
	// 即使 scope_mode=off 也不让 .gov/.edu 等规则静默放行。
	if i.db != nil {
		for _, h := range hits {
			if strings.TrimSpace(h.Value) == "" {
				continue
			}
			reason, blocked, gerr := i.db.Assets().AssetBlockedOverride(taskID, h.Value)
			if gerr != nil {
				return Decision{Action: "ask", RuleName: "[资产闸门]",
					Message: "资产闸门规则读取失败，无法确认目标是否被拦截，需要人工确认：" + gerr.Error()}, true
			}
			if blocked {
				return Decision{Action: "ask", RuleName: "[资产闸门]",
					Message: fmt.Sprintf("目标 %s 命中资产拦截规则：%s", h.Value, reason)}, true
			}
		}
	}
	mode := i.ScopeMode()
	if mode == "off" {
		return Decision{}, false
	}
	rows, err := i.scopeRows(taskID)
	if err != nil {
		// 失效安全（P12）：范围读不出来时不放行——授权边界宁停勿越。此前实现与
		// 裁判一致地 fail-open，对「配了 deny 模式」的用户意味着边界静默消失。
		return Decision{
			Action:   "ask",
			RuleName: "[RoE] 授权范围",
			Message:  "授权范围读取失败，无法确认目标是否在范围内，需要人工确认：" + err.Error(),
		}, true
	}
	usable := usableScope(rows)
	var outside []string
	var outsideTargets []string
	for _, h := range hits {
		if i.isOASTCallbackHost(h.Value) {
			continue
		}
		if targetInScope(usable, h.Value) {
			continue
		}
		// company/icp 范围、target 策略下的本任务资产（task_ids/anchors）不在 usableScope，
		// 用成员判定补上；读失败按失效安全转人工。
		inDeclared, derr := i.db.HostInDeclaredScope(taskID, h.Value)
		if derr != nil {
			return Decision{Action: "ask", RuleName: "[RoE] 授权范围",
				Message: "授权范围成员判定失败，无法确认目标是否在范围内，需要人工确认：" + derr.Error()}, true
		}
		if inDeclared {
			continue
		}
		if len(rows) == 0 {
			// 默认 compat：没有可用授权范围行的老任务不因升级被全部卡审批（停机开关、作业
			// 时间窗与资产闸门仍在前面生效）；需要「无从证明范围即转人工」的部署可把
			// intercept_scope_empty_policy 设为 strict。
			if i.ScopeEmptyPolicy() != "strict" {
				return Decision{}, false
			}
			labels := make([]string, 0, len(hits))
			for _, hh := range hits {
				labels = append(labels, hh.Value)
			}
			return Decision{
				Action:   "ask",
				RuleName: "[RoE] 授权范围",
				Message:  fmt.Sprintf("任务没有可用的授权范围（task_scope），无法确认目标 %s 是否在范围内，需要人工确认；请先在任务范围页添加授权范围", strings.Join(labels, ", ")),
			}, true
		}
		label := h.Value
		if h.Source != "raw" {
			label += "（" + sourceLabel(h.Source) + "）"
		}
		outside = append(outside, label)
		outsideTargets = append(outsideTargets, h.Value)
	}
	if len(outside) == 0 {
		return Decision{}, false
	}
	msg := fmt.Sprintf("越界：%s 不在任务授权范围（task_scope）内", strings.Join(outside, ", "))
	// 闸 4（越界台账）：只做 best-effort 记账，不改变 ask/deny 决策，也不影响
	// 停机开关/时间窗/资产闸门/空范围策略；范围外且被拦下才记。
	if i.db != nil {
		i.db.RecordScopeViolationBestEffort(taskID, "scope_gate", strings.Join(outsideTargets, ", "), fmt.Sprintf("decision=%s; %s", mode, msg))
	}
	return Decision{
		Action:   mode,
		RuleName: "[RoE] 授权范围",
		Message:  msg,
	}, true
}

// sourceLabel 把目标来源翻成中文标注（越界消息与审计里出现）。
func sourceLabel(source string) string {
	switch {
	case source == "base64":
		return "base64 解码后"
	case strings.HasPrefix(source, "percent_decoded:"):
		return "百分号解码第 " + strings.TrimPrefix(source, "percent_decoded:") + " 轮后"
	}
	return source
}

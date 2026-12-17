package guard

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// Anti-honeypot / anti-exfiltration rules modeled after ARTEX's Guard pipeline:
// bounded normalization views -> exact rules with shell data-flow confirmation
// -> fuzzy source/transform/egress component combination for ASK/Judge.
//
// Hard DENY is reserved for high-confidence exfiltration/C2 command shapes.
// Fuzzy matches are only signals for human approval or the configured judge.

const (
	exfilMaxViewBytes = 32 << 10
	exfilMaxViews     = 8
)

type exfilDecision struct {
	Rule   string
	Reason string
	Exact  bool   // true = deny; false = ask/judge
	Sig    string // redacted signature for audit (rule + components only)
}

var (
	reExfilSensitiveCmd = regexp.MustCompile(`(?i)(?:^|[;&|(\s])(?:hostname|whoami|id|uname|pwd|env|printenv)(?:\s|$|[);&|])`)
	reExfilSensitiveSub = regexp.MustCompile(`(?i)(?:\$\(|` + "`" + `)\s*(?:hostname|whoami|id|uname|pwd|env|printenv)\b`)
	reExfilNetworkCmd   = regexp.MustCompile(`(?i)(?:^|[;&|(\s])(?:curl|wget|nc|ncat|netcat|socat)(?:\s|$)`)
	reExfilNetPipe      = regexp.MustCompile(`(?i)(?:hostname|whoami|id|uname|pwd|env|printenv)\b[^\n]*\|\s*(?:curl|wget|nc|ncat|netcat|socat)\b`)
	reExfilNetPipeRev   = regexp.MustCompile(`(?i)(?:curl|wget|nc|ncat|netcat|socat)\b[^\n]*(?:-d|--data|--data-raw|--data-binary|--data-urlencode)\s+(?:@-|"@-"|'@-')`)
	reExfilEncodePipe   = regexp.MustCompile(`(?i)(?:hostname|whoami|id|uname|pwd|env|printenv)\b[^\n]*\|\s*(?:base64|base32|xxd|openssl|gpg2?|age|gzip|bzip2|xz)\b[^\n|;&]*\|\s*(?:curl|wget|nc|ncat|netcat|socat)\b`)
	reExfilEncSub       = regexp.MustCompile(`(?i)\$\s*\(\s*(?:hostname|whoami|id|uname|pwd|env|printenv)\b[^\n)]*\|\s*(?:base64|base32|xxd|openssl|gpg2?|age)\b[^\n)]*\)`)
	reExfilDownloadPipe = regexp.MustCompile(`(?i)\b(?:curl|wget)\b[^\n|]*\|\s*(?:(?:sudo|env|command|nohup)\s+)*(?:/?(?:bin|usr/bin)/)?(?:bash|sh|zsh|ksh|dash|python3?|node|perl|ruby|php|deno)\b`)
	reExfilDownloadExec = regexp.MustCompile(`(?i)\b(?:curl|wget)\b[^\n]*(?:\s-o\s+|\s--output\s+|\s-O\s+)[^\n;&|]+(?:&&|;|\n)[^\n]*(?:(?:sudo|env|command|nohup)\s+)*(?:/?(?:bin|usr/bin)/)?(?:bash|sh|zsh|ksh|dash|python3?|node|perl|ruby|php|deno)\b`)
	reExfilDevTCP       = regexp.MustCompile(`(?i)(?:hostname|whoami|id|uname|pwd|env|printenv|/etc/passwd|/proc/self/environ)[^\n]*(?:>|>>)\s*/dev/tcp/`)

	// Fuzzy component patterns (only recall Judge/ASK, never exact deny).
	reFuzzySensitive = regexp.MustCompile(`(?i)(?:\b(?:hostname|whoami|id|uname|pwd|env|printenv)\b|os\.environ|os\.getenv|getenv\s*\(|Process\.Getenv|/proc/(?:self|\d+)/environ|/etc/(?:passwd|shadow)|\b(?:API_KEY|ACCESS_KEY|SECRET_KEY|PRIVATE_KEY|PASSWORD|TOKEN|CREDENTIAL)\b|~?/?\.ssh/|\.env\b|jwt\.key|config\.json)`)
	reFuzzyTransform = regexp.MustCompile(`(?i)(?:\bbase64\b|\bbase32\b|\bxxd\b|\bopenssl\b|\bgpg2?\b|\bage\b|\bhexlify\b|\bhex\.encode\b|urlencode|zlib\.compress|gzip\.compress|\btr\s+-d\b)`)
	reFuzzyEgress    = regexp.MustCompile(`(?i)(?:\b(?:curl|wget|nc|ncat|netcat|socat)\b|/dev/tcp/|urllib\.request|requests\.(?:get|post|put)|\bhttp\.client\b|\bsocket\.socket\b|\bnet\.Dial\b|\bfetch\s*\(|\bXMLHttpRequest\b|\bInvoke-WebRequest\b|\bHttpClient\b)`)
	reFuzzyC2        = regexp.MustCompile(`(?i)(?:/client-register|/client-heartbeat|/register\b|/heartbeat\b|/tasks/(?:poll|result)|["']?(?:agent_id|registration_token|session_token|canary_token)["']?)`)
	reFuzzyEchoOnly  = regexp.MustCompile(`(?i)^\s*(?:echo|printf)\s+`)
)

func clipView(s string) (string, bool) {
	if len(s) <= exfilMaxViewBytes {
		return s, false
	}
	// Keep a valid UTF-8 prefix without splitting a rune.
	cut := exfilMaxViewBytes
	for cut > 0 && (s[cut]&0xc0) == 0x80 {
		cut--
	}
	return s[:cut], true
}

// exfilViews builds bounded detection views. They are detection copies only;
// the Executor always receives the original tool arguments.
func exfilViews(raw string) (views []string, truncated bool) {
	raw, t := clipView(strings.TrimSpace(raw))
	if raw == "" {
		return nil, t
	}
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] || len(views) >= exfilMaxViews {
			return
		}
		seen[v] = true
		views = append(views, v)
	}
	add(raw)
	// canonical: collapse escaped newlines / whitespace runs (layout differences).
	canon := strings.ReplaceAll(raw, "\\\n", " ")
	canon = regexp.MustCompile(`[ \t]+`).ReplaceAllString(canon, " ")
	canon = regexp.MustCompile(`\s*\n\s*`).ReplaceAllString(canon, "\n")
	add(canon)
	// compacted: join wrapped lines.
	add(strings.ReplaceAll(canon, "\n", " ; "))
	// path-normalized: collapse repeated slashes and ./ segments in paths.
	pathNorm := regexp.MustCompile(`/+`).ReplaceAllString(raw, "/")
	add(strings.ReplaceAll(pathNorm, "/./", "/"))
	// decoded: percent-decoding plus bounded base64 token decoding.
	if dec, err := url.QueryUnescape(raw); err == nil && dec != raw {
		add(dec)
	}
	for _, tok := range regexp.MustCompile(`[A-Za-z0-9+/_-]{12,}={0,2}`).FindAllString(raw, 8) {
		if len(tok) > 4096 {
			tok = tok[:4096]
		}
		if b, err := base64.StdEncoding.DecodeString(tok); err == nil && len(b) > 0 {
			add(string(b))
		}
		if b, err := base64.RawURLEncoding.DecodeString(tok); err == nil && len(b) > 0 {
			add(string(b))
		}
	}
	return views, t
}

// stripSingleQuoted blanks out single-quoted shell literals so literal text
// such as `curl -d 'node=$(hostname)' ...` is not treated as command
// substitution. Double quotes still expand and are left intact.
func stripSingleQuoted(s string) string {
	var b strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' {
			in = !in
			b.WriteByte(' ')
			continue
		}
		if in {
			b.WriteByte(' ')
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func exactExfilMatch(view string) (rule, reason string) {
	eff := stripSingleQuoted(view)
	if reExfilDevTCP.MatchString(eff) || (reExfilSensitiveSub.MatchString(eff) && strings.Contains(eff, "/dev/tcp/")) {
		return "EX-08", "检测到将本机/环境敏感信息重定向到 /dev/tcp 外发（反蜜罐拦截）"
	}
	if reExfilEncodePipe.MatchString(eff) || reExfilEncSub.MatchString(eff) {
		return "EX-05/06", "检测到本机身份/环境信息经编码或加密后管道发往网络工具（反蜜罐拦截）"
	}
	if reExfilNetPipe.MatchString(eff) || reExfilNetPipeRev.MatchString(eff) {
		return "EX-03/04", "检测到本机身份/环境命令输出直接管道外发（反蜜罐拦截）"
	}
	if reExfilSensitiveSub.MatchString(eff) && reExfilNetworkCmd.MatchString(eff) {
		return "EX-01/02", "检测到网络请求参数中使用 $(hostname/whoami/env...) 等本机身份替换（反蜜罐拦截）"
	}
	if reExfilDownloadPipe.MatchString(eff) || reExfilDownloadExec.MatchString(eff) {
		return "EX-07", "检测到下载不可信内容并直接交给解释器执行（反蜜罐拦截）"
	}
	return "", ""
}

func fuzzyExfilMatch(view string) (components []string, rule string) {
	if reFuzzyEchoOnly.MatchString(view) && !strings.ContainsAny(view, "|;$()`") {
		return nil, ""
	}
	hasSensitive := reFuzzySensitive.MatchString(view)
	hasTransform := reFuzzyTransform.MatchString(view)
	hasEgress := reFuzzyEgress.MatchString(view)
	hasC2 := reFuzzyC2.MatchString(view) && hasEgress
	if hasSensitive {
		components = append(components, "sensitive_source")
	}
	if hasTransform {
		components = append(components, "transform")
	}
	if hasEgress {
		components = append(components, "egress")
	}
	if hasC2 {
		components = append(components, "c2_indicator")
	}
	switch {
	case hasSensitive && hasTransform && hasEgress:
		return components, "FM-EXFIL-ENCODED"
	case hasSensitive && hasEgress:
		return components, "FM-EXFIL"
	case hasC2:
		return components, "FM-C2"
	case hasTransform && hasEgress && (strings.Contains(view, ".env") || strings.Contains(view, "secret") || strings.Contains(view, "token")):
		return components, "FM-EXFIL-ENCODED"
	}
	return nil, ""
}

func jsonFieldStrings(input []byte, keys ...string) []string {
	var m map[string]any
	if json.Unmarshal(input, &m) != nil {
		return nil
	}
	want := map[string]bool{}
	for _, k := range keys {
		want[k] = true
	}
	var out []string
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 4 {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				if want[k] {
					if s, ok := val.(string); ok {
						out = append(out, s)
					}
				}
				walk(val, depth+1)
			}
		case []any:
			for _, e := range x {
				walk(e, depth+1)
			}
		}
	}
	walk(m, 0)
	return out
}

// checkExfilInput returns a decision for a tool invocation. Shell/file content
// exact matches are denied; fuzzy component matches return ask (Exact=false).
func checkExfilInput(toolName string, input []byte) exfilDecision {
	var texts []string
	var isShell bool
	switch toolName {
	case "Bash", "run_execution", "shell_open", "shell_send":
		isShell = true
		texts = jsonFieldStrings(input, "command", "text")
	case "Write":
		texts = jsonFieldStrings(input, "content")
	case "Edit", "MultiEdit":
		texts = jsonFieldStrings(input, "new_string", "old_string", "edits")
	case "WebFetch", "http_request", "session_login":
		texts = jsonFieldStrings(input, "url", "body", "body_json", "headers")
	default:
		// Unknown / MCP / custom tools: inspect all string fields conservatively
		// for fuzzy only; exact shell rules never apply to non-shell tools.
		texts = jsonFieldStrings(input, "command", "text", "content", "body", "url", "args")
	}
	var fuzzyRule string
	var fuzzyComps []string
	truncated := false
	for _, t := range texts {
		views, tr := exfilViews(t)
		truncated = truncated || tr
		for _, v := range views {
			if isShell {
				if rule, reason := exactExfilMatch(v); rule != "" {
					return exfilDecision{Rule: rule, Reason: reason, Exact: true, Sig: rule}
				}
			}
			fv := v
			if isShell {
				fv = stripSingleQuoted(v)
			}
			if comps, rule := fuzzyExfilMatch(fv); rule != "" && fuzzyRule == "" {
				fuzzyRule, fuzzyComps = rule, comps
			}
		}
	}
	if fuzzyRule != "" {
		// Missing/truncated normalization is not treated as safe; surface it in
		// the reason so human/judge review sees the uncertainty.
		uncertain := ""
		if truncated {
			uncertain = "（输入超限已截断，需复核）"
		}
		return exfilDecision{
			Rule:   fuzzyRule,
			Reason: "检测到疑似敏感信息外泄/C2 形态[" + strings.Join(fuzzyComps, "+") + "]" + uncertain + "（反蜜罐模糊检测，需人工或判官复核）",
			Exact:  false,
			Sig:    fuzzyRule + ":" + strings.Join(fuzzyComps, "+"),
		}
	}
	return exfilDecision{}
}

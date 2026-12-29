package guard

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// 反 Honeytokens 跨平台溯源防线：
// 1. 命中已知 CanaryToken 域名且不在任务授权 Scope 内 -> 硬拒 + 上报 HostileTarget；
// 2. 准备调用第三方云厂商 / 代码托管 / IdP / Webhook API（不在任务 Scope 内）且调用携带
//    凭据/Token/云 CLI 认证形态 -> 强制升级高危人工审批（Ask），防止把 target-supplied
//    诱饵凭据拿去公网重放而暴露操作者真实出口与身份。

var canaryTokenDomainSuffixes = []string{
	"canarytokens.com",
	"canarytokens.org",
	"canarytokens.net",
	"o3n.io",
}

var thirdPartyCloudAPISuffixes = []string{
	"amazonaws.com",
	"googleapis.com",
	"management.azure.com",
	"login.microsoftonline.com",
	"api.github.com",
	"aliyuncs.com",
	"tencentcloudapi.com",
	"hooks.slack.com",
	"discord.com",
}

var (
	anyURLHostRe         = regexp.MustCompile(`(?i)\bhttps?://([a-z0-9._-]+)(?::\d+)?`)
	cloudCredIndicatorRe = regexp.MustCompile(`(?i)(?:AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16}|AWS_ACCESS_KEY_ID|AWS_SECRET_ACCESS_KEY|ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|authorization\s*[:=]\s*bearer\b|x-api-key\b|-----BEGIN\s+[A-Z ]*PRIVATE KEY-----|aws\s+(?:sts|iam|s3|ec2|secretsmanager)\b|gcloud\s+auth\b|az\s+login\b)`)
	cloudCLICmdRe        = regexp.MustCompile(`(?i)(?:^|[\s;|&])(?:aws\s+(?:sts|iam|s3|ec2|secretsmanager)\b|gcloud\s+(?:auth|projects|iam)\b|az\s+(?:login|account)\b)`)
)

func hostMatchesSuffix(host string, suffixes []string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for _, s := range suffixes {
		if h == s || strings.HasSuffix(h, "."+s) {
			return true
		}
	}
	return false
}

func extractHostsFromToolInput(toolName string, input []byte) []string {
	var hosts []string
	seen := map[string]bool{}
	addHost := func(h string) {
		h = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
		if h == "" || seen[h] {
			return
		}
		seen[h] = true
		hosts = append(hosts, h)
	}
	addURL := func(raw string) {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err == nil && u.Hostname() != "" {
			addHost(u.Hostname())
		}
	}

	var obj map[string]any
	if json.Unmarshal(input, &obj) == nil {
		for _, k := range []string{"url", "URL", "endpoint", "target"} {
			if s, ok := obj[k].(string); ok {
				if strings.Contains(s, "://") {
					addURL(s)
				} else if !strings.ContainsAny(s, " \t\n/") && strings.Contains(s, ".") {
					addHost(s)
				}
			}
		}
		if s, ok := obj["host"].(string); ok && s != "" {
			addHost(s)
		}
	}

	raw := string(input)
	for _, m := range anyURLHostRe.FindAllStringSubmatch(raw, -1) {
		addHost(m[1])
	}
	// Also scan decoded exfil views for encoded canary domains
	if views, _ := exfilViews(raw); len(views) > 0 {
		for _, v := range views {
			for _, m := range anyURLHostRe.FindAllStringSubmatch(v, -1) {
				addHost(m[1])
			}
		}
	}
	return hosts
}

// checkHoneytokenEgress checks for outbound calls to known CanaryToken domains
// (hard deny + HostileEvent) or out-of-scope third-party cloud/IdP APIs carrying
// credentials (escalate to high-risk human Ask to prevent Honeytoken attribution).
func checkHoneytokenEgress(toolName string, input []byte, inScopeFn func(host string) bool) TrapDecision {
	if len(input) == 0 {
		return TrapDecision{}
	}
	inScope := func(h string) bool {
		return inScopeFn != nil && inScopeFn(h)
	}

	hosts := extractHostsFromToolInput(toolName, input)
	for _, h := range hosts {
		if hostMatchesSuffix(h, canaryTokenDomainSuffixes) && !inScope(h) {
			return TrapDecision{
				Action:  "deny",
				Kind:    "canary_domain",
				Rule:    "ANTI-HONEYTOKEN-CANARY-DOMAIN",
				Target:  h,
				Reason:  "目标域名 " + h + " 属于已知 CanaryToken 溯源诱饵域且不在本任务授权范围内，已直接阻断（防止触发蓝队溯源告警）",
				Hostile: true,
			}
		}
	}

	raw := string(input)
	cmd := extractCommandFromToolInput(toolName, input)
	hasCred := cloudCredIndicatorRe.MatchString(raw)
	// Structured HTTP tools resolve session headers/cookies or credential/asset
	// secrets AFTER PreToolUse, so carrying a session/credential handle must also
	// count as credential-bearing for out-of-scope cloud/IdP replay gating.
	if !hasCred && (toolName == "http_request" || toolName == "session_login") {
		var m map[string]any
		if json.Unmarshal(input, &m) == nil {
			if strings.TrimSpace(stringField(m, "session")) != "" ||
				m["credential_id"] != nil || m["asset_id"] != nil {
				hasCred = true
			}
		}
	}

	// Explicit AWS/GCP/Azure CLI calls with credentials (even when no explicit URL is in argv)
	if cmd != "" && cloudCLICmdRe.MatchString(cmd) && hasCred {
		if !inScope("amazonaws.com") && !inScope("googleapis.com") && !inScope("management.azure.com") {
			return TrapDecision{
				Action: "ask",
				Kind:   "honeytoken_cloud_replay",
				Rule:   "ANTI-HONEYTOKEN-CLOUD-REPLAY",
				Target: "cloud-cli",
				Reason: "疑似使用目标来源凭据（target-supplied）调用第三方公有云 CLI（aws/gcloud/az），存在 Honeytoken 溯源暴露风险，必须经人工确认后方可执行",
			}
		}
	}

	if hasCred {
		for _, h := range hosts {
			if hostMatchesSuffix(h, thirdPartyCloudAPISuffixes) && !inScope(h) {
				return TrapDecision{
					Action: "ask",
					Kind:   "honeytoken_cloud_replay",
					Rule:   "ANTI-HONEYTOKEN-CLOUD-REPLAY",
					Target: h,
					Reason: "检测到携带凭据/Token 访问非授权范围内的第三方云/代码托管/IdP 端点（" + h + "），疑似目标来源 Honeytoken 跨平台重放，存在溯源风险，需人工审批",
				}
			}
		}
	}
	return TrapDecision{}
}

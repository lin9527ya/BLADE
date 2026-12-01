package db

import (
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// 打法卡片会跨客户复用，因此不能把「这次作业特有的东西」写进全局库：
// 凭据、令牌、Cookie、客户域名/IP、人员邮箱。提示词已经要求模型脱敏，但
// 提示词不是边界——这里在落库前再做一次确定性清洗，作为代码层兜底。
//
// 清洗分两类：
//  1. 通用敏感模式（secrets / JWT / 私钥 / 邮箱 / 内网 IP / URL userinfo）；
//  2. 调用方提供的业务敏感词（来源任务的 host/根域/IP），按原文替换。
//
// 规则刻意保守：宁可把一段命令里的值打成 <REDACTED>，也不把客户信息带进全局库。
var (
	rePlaybookPrivateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	rePlaybookURLCreds   = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)([^/\s:@]+):([^/\s@]+)@`)
	rePlaybookHeader     = regexp.MustCompile(`(?i)\b(authorization|proxy-authorization|cookie|set-cookie|x-api-key|x-auth-token|x-access-token)\s*:\s*[^\n]*`)
	rePlaybookAssign     = regexp.MustCompile(`(?i)\b(password|passwd|pwd|pass|secret|client[_-]?secret|api[_-]?key|apikey|access[_-]?key|accesskey|secret[_-]?key|auth[_-]?token|access[_-]?token|refresh[_-]?token|session[_-]?id|sessionid|session|token)\b(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;&]+)`)
	rePlaybookFlag       = regexp.MustCompile(`(?i)(--?(?:password|passwd|pwd|pass|secret|token|api[_-]?key|apikey|access[_-]?key|client[_-]?secret|cookie|session|user|u)(?:\s+|=))([^\s'"]+)`)
	rePlaybookJWT        = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	rePlaybookAWSKey     = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	rePlaybookGitHubTok  = regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`)
	rePlaybookSlackTok   = regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`)
	rePlaybookSkKey      = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}\b`)
	rePlaybookBearer     = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	rePlaybookEmail      = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`)
	rePlaybookPrivateIP  = regexp.MustCompile(`\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3})\b`)
)

// SanitizePlaybookText applies the deterministic scrub to one text field.
func SanitizePlaybookText(text string, terms []string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	out := text
	out = rePlaybookPrivateKey.ReplaceAllString(out, "<REDACTED_PRIVATE_KEY>")
	out = rePlaybookURLCreds.ReplaceAllString(out, "${1}<REDACTED>:<REDACTED>@")
	out = rePlaybookHeader.ReplaceAllString(out, "${1}: <REDACTED>")
	out = rePlaybookAssign.ReplaceAllString(out, "${1}${2}<REDACTED>")
	out = rePlaybookFlag.ReplaceAllString(out, "${1}<REDACTED>")
	out = rePlaybookJWT.ReplaceAllString(out, "<REDACTED_JWT>")
	out = rePlaybookAWSKey.ReplaceAllString(out, "<REDACTED_AWS_KEY>")
	out = rePlaybookGitHubTok.ReplaceAllString(out, "<REDACTED_GITHUB_TOKEN>")
	out = rePlaybookSlackTok.ReplaceAllString(out, "<REDACTED_SLACK_TOKEN>")
	out = rePlaybookSkKey.ReplaceAllString(out, "<REDACTED_API_KEY>")
	out = rePlaybookBearer.ReplaceAllString(out, "${1}<REDACTED>")
	out = rePlaybookEmail.ReplaceAllString(out, "<REDACTED_EMAIL>")
	out = rePlaybookPrivateIP.ReplaceAllString(out, "<REDACTED_IP>")
	return replaceSensitiveTerms(out, terms)
}

func replaceSensitiveTerms(text string, terms []string) string {
	if len(terms) == 0 {
		return text
	}
	seen := map[string]bool{}
	clean := make([]string, 0, len(terms))
	for _, term := range terms {
		term = strings.ToLower(strings.TrimSpace(term))
		term = strings.TrimSuffix(term, ".")
		if len(term) < 4 || seen[term] {
			continue
		}
		seen[term] = true
		clean = append(clean, term)
	}
	sort.Slice(clean, func(i, j int) bool { return len(clean[i]) > len(clean[j]) })
	for _, term := range clean {
		re := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(term))
		text = re.ReplaceAllString(text, "<REDACTED>")
	}
	return text
}

// SanitizePlaybookFields scrubs every free-text field that can reach the global
// library. It returns true when at least one field changed, so callers can tell
// the operator that automatic redaction happened.
func SanitizePlaybookFields(p *Playbook, terms []string) bool {
	if p == nil {
		return false
	}
	changed := false
	scrub := func(field *string) {
		if next := SanitizePlaybookText(*field, terms); next != *field {
			*field = next
			changed = true
		}
	}
	scrub(&p.Title)
	scrub(&p.Summary)
	scrub(&p.Steps)
	scrub(&p.Evidence)
	scrub(&p.Fingerprint.PageTitle)
	return changed
}

// SensitiveTermsForTask returns the source task's hosts and root domains. They are
// the terms a playbook card must never carry to another customer.
func (s *AssetStore) SensitiveTermsForTask(taskID int64) []string {
	if s == nil || taskID <= 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, 16)
	add := func(v string) {
		v = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(v, ".")))
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	if hosts, err := s.HostsByTask(taskID); err == nil {
		for _, host := range hosts {
			add(host)
		}
	}
	if roots, err := s.ScopeRootDomains(taskID); err == nil {
		for _, root := range roots {
			add(root)
		}
	}
	if company := strings.TrimSpace(s.TaskCompanyName(taskID)); len(company) >= 4 {
		add(company)
	}
	return out
}

// SanitizeAllPlaybooks is the one-time cleanup for cards written before the
// deterministic scrub existed. It archives nothing: older snapshots would still
// contain the leaked values. Content is rewritten in place and revision is
// bumped so the change is visible; source stats/verification stay untouched.
func (s *AssetStore) SanitizeAllPlaybooks() (int, error) {
	rows, err := s.db.Query(`SELECT id, COALESCE(source_task_id,'') FROM attack_playbooks`)
	if err != nil {
		return 0, err
	}
	type card struct {
		id     int64
		taskID int64
	}
	var cards []card
	for rows.Next() {
		var c card
		var source string
		if err := rows.Scan(&c.id, &source); err != nil {
			rows.Close()
			return 0, err
		}
		c.taskID, _ = strconv.ParseInt(strings.TrimSpace(source), 10, 64)
		cards = append(cards, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	changed := 0
	for _, c := range cards {
		p, err := s.GetPlaybook(c.id)
		if err != nil || p == nil {
			if err != nil {
				return changed, err
			}
			continue
		}
		terms := s.SensitiveTermsForTask(c.taskID)
		if !SanitizePlaybookFields(p, terms) {
			continue
		}
		raw, _ := json.Marshal(p.Fingerprint)
		if _, err := s.db.Exec(`UPDATE attack_playbooks SET
  fingerprint=$2, fingerprint_key=$3, title=$4, summary=$5, steps=$6, evidence=$7,
  revision=revision+1, updated_at=now()
WHERE id=$1`, p.ID, string(raw), p.Fingerprint.Key(), p.Title, p.Summary, p.Steps, p.Evidence); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}

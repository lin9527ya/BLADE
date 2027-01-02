package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	actool "github.com/lin9527ya/Norma/tool"

	"github.com/lin9527ya/blade/db"
)

// 凭据复用工具：把「资产上已经登记的凭据」变成「可直接执行的带认证请求」。
//
// ## 为什么需要它
//
// 资产表有 `auth` 字段（username / password / token / type / description），
// `list_assets` 也能把它读出来。但**读出来只是文本**——模型要自己判断哪个凭据
// 对应哪个站点、是账号密码还是 token、该放 Cookie 还是 Authorization 头，
// 然后手写 curl。格式错一个地方（`token` 该放 `Cookie: token=xxx` 还是
// `Authorization: Bearer xxx`）请求就 401，模型会误判成「凭据无效」。
//
// 而横向测试里**越权挖掘的前提就是「两个身份」**：拿到 A 的凭据去访问 B 的对象。
// 没有这个工具，模型只能手工搬运凭据字符串，既容易错也留不下证据。
//
// ## 设计原则
//
// **只组命令，不自己发请求**——与 scan_with_nuclei 同一个模式。命令交给 Bash
// 工具执行，于是流量录制、审批管控、审计全部自动生效；平台自己发请求会绕过
// 整条管控链。
//
// **凭据值默认不返回**。工具返回的是**可执行的命令**，凭据本身以 shell 变量的
// 形式出现在命令里（模型看得到，因为它要执行），但不会出现在结构化返回的
// 字段里——避免凭据被写进 fact/报告/图谱。
//
// **不猜、不补全**：资产上没有的凭据，工具不生成、不提示用户去猜，只如实说
// 「这个资产没有登记凭据」。

// authEntry 是资产上一条凭据记录（结构与 db.Asset.Auth 一致）。
type authEntry struct {
	Type        string `json:"type"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	Token       string `json:"token"`
	Description string `json:"description"`
}

// authRequest 组装一条带认证的请求命令。
func (t *ToolSet) authRequest() actool.CoreTool {
	return readTool(
		"auth_request",
		"用【资产上已登记的凭据】组装一条带认证的 HTTP 请求命令，交给 Bash 执行"+
			"（本工具只组命令不执行）。\n"+
			"场景：横向测试与越权验证——手上有一个身份，要用**另一个**身份（资产上登记过的）"+
			"去访问同一资源做对照；或者要复用一个已发现的 token 验证会话是否还有效。\n"+
			"输入 asset_id（凭据登记在哪个资产上）+ url（要访问的地址）+ 可选 method/"+
			"body/header/auth_index（用哪一条凭据）。\n"+
			"返回的是可直接粘进 Bash 执行的 curl 命令。**命令里含明文凭据**——执行后请勿把"+
			"命令原文写进 fact 或报告（把凭据用「资产#123 的 token」指代即可）。\n"+
			"没有凭据的资产会明确报「未登记凭据」，不会替你猜。",
		obj(map[string]any{
			"asset_id":   intp("凭据登记在哪个资产上（list_assets 返回的 service 类资产 id）"),
			"url":        str("要访问的 URL（绝对地址）"),
			"method":     str("HTTP 方法，默认 GET"),
			"body":       str("请求体（可选，POST/PUT 等）"),
			"header":     str("附加请求头（可选，格式 'Key: Value'，多行用 \\n 分隔）"),
			"auth_index": intp("用该资产上的第几条凭据（从 0 开始；不传则用第一条可用凭据）"),
		}, "asset_id", "url"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("auth_request 未启用: AssetStore 未初始化"), nil
			}
			var a struct {
				AssetID   int64  `json:"asset_id"`
				URL       string `json:"url"`
				Method    string `json:"method"`
				Body      string `json:"body"`
				Header    string `json:"header"`
				AuthIndex int    `json:"auth_index"`
			}
			_ = json.Unmarshal(in, &a)
			if a.AssetID <= 0 {
				return actool.Errorf("asset_id 必须为正整数"), nil
			}
			if strings.TrimSpace(a.URL) == "" {
				return actool.Errorf("url 不能为空"), nil
			}
			if !strings.HasPrefix(a.URL, "http://") && !strings.HasPrefix(a.URL, "https://") {
				return actool.Errorf("url 必须是绝对地址（http:// 或 https:// 开头）"), nil
			}

			// 取资产（限定在本任务范围内——不能拿别的任务的凭据）。
			assets, err := t.as.GetByIDsInScope(t.taskID, []int64{a.AssetID})
			if err != nil {
				return actool.Errorf("读取资产失败: " + err.Error()), nil
			}
			if len(assets) == 0 {
				return actool.Errorf(fmt.Sprintf("资产 %d 不在本任务范围内（或不存在）", a.AssetID)), nil
			}
			asset := assets[0]

			entries := parseAuthEntries(asset.Auth)
			if len(entries) == 0 {
				return actool.Errorf(fmt.Sprintf(
					"资产 %d 上没有登记凭据——先确认是否已采集到认证信息；本工具不猜、不生成凭据",
					a.AssetID)), nil
			}
			idx := a.AuthIndex
			if idx < 0 {
				idx = 0
			}
			if idx >= len(entries) {
				return actool.Errorf(fmt.Sprintf(
					"资产 %d 上只有 %d 条凭据，auth_index=%d 越界", a.AssetID, len(entries), idx)), nil
			}
			entry := entries[idx]

			method := strings.ToUpper(strings.TrimSpace(a.Method))
			if method == "" {
				method = "GET"
			}
			cmd, err := buildAuthCurl(a.URL, method, a.Body, a.Header, entry, OutboundProfileForTask(t.taskID))
			if err != nil {
				return actool.Errorf("组装命令失败: " + err.Error()), nil
			}
			return jsonResult(map[string]any{
				"run_with_bash": cmd,
				"auth_kind":     authKind(entry),
				"auth_source":   fmt.Sprintf("资产#%d 的第 %d 条凭据", a.AssetID, idx),
				"note": "用 Bash 工具执行上面这条命令。**命令含明文凭据**——不要把命令原文" +
					"写进 fact/报告，用「资产#<id> 的 <类型> 凭据」指代。响应 401/403 说明" +
					"凭据或认证方式不对，换资产上的另一条凭据试（auth_index）。",
			})
		},
	)
}

// parseAuthEntries 把资产上的 auth 字段转成结构化凭据列表。
//
// 资产上的 auth 是 []map[string]any（键名不固定，历史上用过 username/
// password/token/type/description）。这里做宽松解析：认得就用，不认得的
// 键忽略，但**至少要有一个可用字段**才算一条凭据。
func parseAuthEntries(raw []map[string]any) []authEntry {
	out := []authEntry{}
	for _, m := range raw {
		if m == nil {
			continue
		}
		var e authEntry
		for k, v := range m {
			s, _ := v.(string)
			s = strings.TrimSpace(s)
			switch strings.ToLower(k) {
			case "type", "kind", "auth_type":
				e.Type = s
			case "username", "user", "account", "login":
				e.Username = s
			case "password", "pass", "pwd":
				e.Password = s
			case "token", "session", "cookie", "jwt", "bearer":
				e.Token = s
			case "description", "desc", "note", "comment":
				e.Description = s
			}
		}
		if e.Username == "" && e.Password == "" && e.Token == "" {
			continue // 没有可用字段，不算一条凭据
		}
		out = append(out, e)
	}
	// 排序：token 优先（无需拼装），其次账号密码——默认 auth_index=0 拿到最省事的那条。
	sort.SliceStable(out, func(i, j int) bool {
		ti := out[i].Token != ""
		tj := out[j].Token != ""
		if ti != tj {
			return ti
		}
		return false
	})
	return out
}

// authKind 描述这条凭据的形态（用于返回结果里的说明，不含凭据值）。
func authKind(e authEntry) string {
	switch {
	case e.Token != "":
		if e.Type != "" {
			return e.Type + "(token)"
		}
		return "token"
	case e.Username != "" && e.Password != "":
		if e.Type != "" {
			return e.Type + "(账号密码)"
		}
		return "账号密码"
	case e.Username != "":
		return "仅用户名"
	default:
		return "未知形态"
	}
}

// buildAuthCurl 组装一条带认证的 curl 命令。
//
// 认证方式的选择：
//   - 有 token：默认放 `Authorization: Bearer <token>`；若 type 里出现
//     "cookie" 则放 `Cookie: <token>`（有些系统的会话值就是 cookie 值）。
//   - 只有账号密码：用 `-u user:pass`（curl 自己去协商 Basic/Digest/NTLM）。
//
// 转义：凭据与 URL 里的引号、反斜杠、$ 都要处理——凭据里出现 `'` 或 `$` 是
// 常态（密码生成器出来的），不做转义命令会跑错。
func buildAuthCurl(rawURL, method, body, extraHeader string, e authEntry, prof OutboundProfile) (string, error) {
	// 全部值用单引号包裹并转义内部单引号（POSIX sh 的标准做法：
	// ' -> '\''）。这样凭据里的 $ ` " \ 都不会被 shell 解释。
	q := func(s string) string {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = "GET"
	}
	var customLines []string
	hasUA, hasAccept, hasLang := false, false, false
	if strings.TrimSpace(extraHeader) != "" {
		for _, line := range strings.Split(extraHeader, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			customLines = append(customLines, line)
			low := strings.ToLower(line)
			if strings.HasPrefix(low, "user-agent:") {
				hasUA = true
			} else if strings.HasPrefix(low, "accept:") {
				hasAccept = true
			} else if strings.HasPrefix(low, "accept-language:") {
				hasLang = true
			}
		}
	}
	parts := []string{"curl", "-sS", "-i", "--max-time", "20"}
	if !hasUA && prof.UserAgent != "" {
		parts = append(parts, "-A", q(prof.UserAgent))
	}
	if !hasAccept && prof.AcceptAPI != "" {
		parts = append(parts, "-H", q("Accept: "+prof.AcceptAPI))
	}
	if !hasLang && prof.AcceptLanguage != "" {
		parts = append(parts, "-H", q("Accept-Language: "+prof.AcceptLanguage))
	}
	parts = append(parts, "-X", q(method))
	parts = append(parts, q(rawURL))

	if e.Token != "" {
		lowerType := strings.ToLower(e.Type)
		if strings.Contains(lowerType, "cookie") || strings.Contains(lowerType, "session") {
			parts = append(parts, "-H", q("Cookie: "+e.Token))
		} else if strings.Contains(lowerType, "basic") {
			parts = append(parts, "-u", q(e.Token))
		} else {
			parts = append(parts, "-H", q("Authorization: Bearer "+e.Token))
		}
	} else if e.Username != "" && e.Password != "" {
		parts = append(parts, "-u", q(e.Username+":"+e.Password))
	} else if e.Username != "" {
		parts = append(parts, "-u", q(e.Username))
	}

	for _, line := range customLines {
		parts = append(parts, "-H", q(line))
	}
	if strings.TrimSpace(body) != "" {
		parts = append(parts, "--data-raw", q(body))
	}
	return strings.Join(parts, " "), nil
}

// 编译期确认 db 包被使用（authEntry 的字段与 db.Asset.Auth 对应）。
var _ = db.Asset{}

// SanitizeSessionName normalizes a session identifier to [a-zA-Z0-9_-] (max 64 chars).
func SanitizeSessionName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		}
		return -1
	}, name)
	if clean == "" || len(clean) > 64 {
		return ""
	}
	return clean
}

// SessionHeadersPath returns the per-task persistent auth-headers JSON path for a named session
// (tasks/<id>/shared/sessions/<clean>.headers.json), sibling to the Netscape cookie jar.
func SessionHeadersPath(taskRoot, name string) string {
	clean := SanitizeSessionName(name)
	if clean == "" || strings.TrimSpace(taskRoot) == "" {
		return ""
	}
	return filepath.Join(taskRoot, "shared", "sessions", clean+".headers.json")
}

// SessionCookieJarPath returns the per-task Netscape cookie jar path for a named session.
func SessionCookieJarPath(taskRoot, name string) string {
	clean := SanitizeSessionName(name)
	if clean == "" || strings.TrimSpace(taskRoot) == "" {
		return ""
	}
	return filepath.Join(taskRoot, "shared", "sessions", clean+".jar")
}

// SessionHeaderStore persists per-host auth headers (Authorization, X-Auth-Token, Token, etc.)
// alongside a session's cookie jar so mobile token-based sessions work seamlessly with http_request(session=...).
type SessionHeaderStore struct {
	Hosts     map[string]map[string]string `json:"hosts"`
	UpdatedAt string                       `json:"updated_at"`
}

// isSensitiveAuthHeaderName reports whether a header carries authentication
// credentials/tokens that must never be wildcard-broadcast across unrelated hosts.
func isSensitiveAuthHeaderName(k string) bool {
	lk := strings.ToLower(strings.TrimSpace(k))
	switch lk {
	case "authorization", "proxy-authorization", "cookie", "x-auth-token", "x-access-token", "x-api-key", "api-key", "token", "x-token", "x-csrf-token", "x-xsrf-token":
		return true
	}
	return strings.Contains(lk, "auth") || strings.Contains(lk, "token") || strings.Contains(lk, "secret") || strings.Contains(lk, "session")
}

// SaveSessionHeaders merges per-host auth headers into tasks/<id>/shared/sessions/<name>.headers.json
// and syncs any Cookie header pairs into the companion <name>.jar so headless HTTP workers can replay
// mobile/bypass sessions directly via http_request(session="<name>").
// Concurrency-safe (serialized via jarLockFor + unique atomic temp file) and refuses to store
// sensitive auth headers under wildcard host="*".
func SaveSessionHeaders(taskRoot, name, host string, headers map[string]string) (string, error) {
	path := SessionHeadersPath(taskRoot, name)
	if path == "" {
		return "", fmt.Errorf("invalid session name %q or task directory", name)
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(host, ':'); i > 0 {
		host = host[:i]
	}
	if host == "" || host == "*" {
		for k := range headers {
			if isSensitiveAuthHeaderName(k) {
				return "", fmt.Errorf("保存认证/Cookie 头 %q 必须指定明确的 host（禁止写入通配 host=\"*\" 以防跨站凭据泄露）", k)
			}
		}
		host = "*"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}

	mu := jarLockFor(path)
	mu.Lock()
	var store SessionHeaderStore
	if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &store)
	}
	if store.Hosts == nil {
		store.Hosts = make(map[string]map[string]string)
	}
	if store.Hosts[host] == nil {
		store.Hosts[host] = make(map[string]string)
	}

	var cookiePairs []*http.Cookie
	for k, v := range headers {
		k = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(k, "\r", ""), "\n", ""))
		v = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(v, "\r", ""), "\n", ""))
		if k == "" || v == "" {
			continue
		}
		if strings.EqualFold(k, "Cookie") {
			for _, part := range strings.Split(v, ";") {
				cn, cv, ok := strings.Cut(strings.TrimSpace(part), "=")
				cn = strings.TrimSpace(cn)
				cv = strings.TrimSpace(cv)
				if ok && cn != "" {
					cookiePairs = append(cookiePairs, &http.Cookie{Name: cn, Value: cv, Path: "/"})
				}
			}
			// When host is explicit, cookies are persisted authoritatively in the
			// companion .jar to avoid stale duplicate Cookie entries in .headers.json.
			if host != "*" && len(cookiePairs) > 0 {
				delete(store.Hosts[host], k)
				delete(store.Hosts[host], "Cookie")
				delete(store.Hosts[host], "cookie")
				continue
			}
		}
		store.Hosts[host][k] = v
	}
	store.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	raw, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		mu.Unlock()
		return "", err
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(path), ".headers-*.tmp")
	if err != nil {
		mu.Unlock()
		return "", err
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(raw); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		mu.Unlock()
		return "", err
	}
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		mu.Unlock()
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		mu.Unlock()
		return "", err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		mu.Unlock()
		return "", err
	}
	mu.Unlock()

	if len(cookiePairs) > 0 && host != "*" {
		if jarPath := SessionCookieJarPath(taskRoot, name); jarPath != "" {
			jar := newJarStore(jarPath)
			if u, perr := url.Parse("https://" + host + "/"); perr == nil {
				jar.SetCookies(u, cookiePairs)
			}
		}
	}
	return path, nil
}

// LoadSessionHeadersForHost loads saved per-host auth headers for a session
// deterministically: wildcard ("*") -> parent domains shortest-to-longest -> exact host.
func LoadSessionHeadersForHost(taskRoot, name, host string) map[string]string {
	path := SessionHeadersPath(taskRoot, name)
	if path == "" {
		return nil
	}
	mu := jarLockFor(path)
	mu.Lock()
	raw, err := os.ReadFile(path)
	mu.Unlock()
	if err != nil || len(raw) == 0 {
		return nil
	}
	var store SessionHeaderStore
	if json.Unmarshal(raw, &store) != nil || len(store.Hosts) == 0 {
		return nil
	}
	h := strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(h, ':'); i > 0 {
		h = h[:i]
	}
	out := make(map[string]string)
	// Apply wildcard first (only non-sensitive headers), then parent domains
	// sorted shortest-to-longest so the most specific parent wins deterministically,
	// then exact host last.
	if wild, ok := store.Hosts["*"]; ok {
		for k, v := range wild {
			if isSensitiveAuthHeaderName(k) {
				continue
			}
			out[k] = v
		}
	}
	if h != "" {
		type parentMatch struct {
			domain string
			hdrs   map[string]string
		}
		var parents []parentMatch
		for storedHost, hdrs := range store.Hosts {
			sh := strings.ToLower(strings.TrimSpace(storedHost))
			if sh == "" || sh == "*" || sh == h {
				continue
			}
			if strings.HasSuffix(h, "."+sh) {
				parents = append(parents, parentMatch{domain: sh, hdrs: hdrs})
			}
		}
		sort.Slice(parents, func(i, j int) bool {
			if len(parents[i].domain) != len(parents[j].domain) {
				return len(parents[i].domain) < len(parents[j].domain)
			}
			return parents[i].domain < parents[j].domain
		})
		for _, pm := range parents {
			for k, v := range pm.hdrs {
				out[k] = v
			}
		}
		if exact, ok := store.Hosts[h]; ok {
			for k, v := range exact {
				out[k] = v
			}
		}
	}
	return out
}

// LoadSessionCookiesForURL performs a read-only load of cookies matching u from
// the task's named Netscape cookie jar without modifying disk state.
func LoadSessionCookiesForURL(taskRoot, name string, u *url.URL) []*http.Cookie {
	if u == nil {
		return nil
	}
	jarPath := SessionCookieJarPath(taskRoot, name)
	if jarPath == "" {
		return nil
	}
	jar := newJarStore(jarPath)
	return jar.Cookies(u)
}

// ListSavedSessionNames returns sorted session names that have saved jars or header stores under taskRoot.
func ListSavedSessionNames(taskRoot string) []string {
	if strings.TrimSpace(taskRoot) == "" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(taskRoot, "shared", "sessions"))
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		switch {
		case strings.HasSuffix(n, ".headers.json"):
			n = strings.TrimSuffix(n, ".headers.json")
		case strings.HasSuffix(n, ".jar"):
			n = strings.TrimSuffix(n, ".jar")
		default:
			continue
		}
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// SharedSessionInfo summarizes one populated task-shared HTTP session stored
// under tasks/<id>/shared/sessions/. It exposes ONLY session/host/cookie/header
// names — never secret cookie or token values.
type SharedSessionInfo struct {
	Name        string   `json:"name"`
	Hosts       []string `json:"hosts,omitempty"`
	CookieNames []string `json:"cookie_names,omitempty"`
	HeaderNames []string `json:"header_names,omitempty"`
}

// ListSharedSessions scans tasks/<id>/shared/sessions for populated cookie jars
// (.jar) and companion auth/bypass header files (.headers.json).
func ListSharedSessions(taskRoot string) []SharedSessionInfo {
	if strings.TrimSpace(taskRoot) == "" {
		return nil
	}
	dir := filepath.Join(taskRoot, "shared", "sessions")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return nil
	}
	type acc struct {
		hosts   map[string]struct{}
		cookies map[string]struct{}
		headers map[string]struct{}
	}
	byName := map[string]*acc{}
	ensure := func(name string) *acc {
		a, ok := byName[name]
		if !ok {
			a = &acc{
				hosts:   map[string]struct{}{},
				cookies: map[string]struct{}{},
				headers: map[string]struct{}{},
			}
			byName[name] = a
		}
		return a
	}
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		fn := de.Name()
		full := filepath.Join(dir, fn)
		switch {
		case strings.HasSuffix(fn, ".jar"):
			name := strings.TrimSuffix(fn, ".jar")
			if name == "" {
				continue
			}
			raw, err := os.ReadFile(full)
			if err != nil || len(raw) == 0 {
				continue
			}
			var a *acc
			for _, line := range strings.Split(string(raw), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || (strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "#HttpOnly_")) {
					continue
				}
				line = strings.TrimPrefix(line, "#HttpOnly_")
				cols := strings.Split(line, "\t")
				if len(cols) < 7 {
					continue
				}
				dom := strings.TrimPrefix(strings.TrimSpace(cols[0]), ".")
				cname := strings.TrimSpace(cols[5])
				if cname == "" {
					continue
				}
				if a == nil {
					a = ensure(name)
				}
				a.cookies[cname] = struct{}{}
				if dom != "" {
					a.hosts[dom] = struct{}{}
				}
			}
		case strings.HasSuffix(fn, ".headers.json"):
			name := strings.TrimSuffix(fn, ".headers.json")
			if name == "" {
				continue
			}
			raw, err := os.ReadFile(full)
			if err != nil || len(raw) == 0 {
				continue
			}
			var st SessionHeaderStore
			if json.Unmarshal(raw, &st) != nil || len(st.Hosts) == 0 {
				continue
			}
			var a *acc
			for host, hdrs := range st.Hosts {
				for k := range hdrs {
					k = strings.TrimSpace(k)
					if k == "" {
						continue
					}
					if a == nil {
						a = ensure(name)
					}
					a.headers[k] = struct{}{}
					if h := strings.TrimSpace(host); h != "" && h != "*" {
						a.hosts[h] = struct{}{}
					}
				}
			}
		}
	}
	if len(byName) == 0 {
		return nil
	}
	sortedKeys := func(m map[string]struct{}, limit int) []string {
		if len(m) == 0 {
			return nil
		}
		xs := make([]string, 0, len(m))
		for k := range m {
			xs = append(xs, k)
		}
		sort.Strings(xs)
		if limit > 0 && len(xs) > limit {
			xs = xs[:limit]
		}
		return xs
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]SharedSessionInfo, 0, len(names))
	for _, name := range names {
		a := byName[name]
		if len(a.cookies) == 0 && len(a.headers) == 0 {
			continue
		}
		out = append(out, SharedSessionInfo{
			Name:        name,
			Hosts:       sortedKeys(a.hosts, 4),
			CookieNames: sortedKeys(a.cookies, 6),
			HeaderNames: sortedKeys(a.headers, 6),
		})
	}
	return out
}

// sessionJarPath 返回任务级 cookie jar 路径（tasks/<id>/shared/sessions/<name>.jar）。
// 空/无法识别的任务根或非法会话名返回空串。跨意图复用同一任务目录，登录一次即可多处使用。
// （红队版 v0.7.0 同款实现，随 http_request/session_login 一并下放。）
func (t *ToolSet) sessionJarPath(name string) string {
	if t.runDir == "" {
		return ""
	}
	clean := SanitizeSessionName(name)
	if clean == "" {
		return ""
	}
	root := t.taskRootDir()
	if root == "" {
		return ""
	}
	dir := filepath.Join(root, "shared", "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	return filepath.Join(dir, clean+".jar")
}

package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/intel"
)

// FOFA 多账号：支持为每个账号配置不同的 API 端点、Key、邮箱与独立出口代理；
// 查询时在启用的账号间轮询，某个账号失败（Key 无效/额度不足/网络/端点异常）时自动尝试下一个。
// 旧版单账号字段（fofa_key/fofa_email/fofa_base_url/fofa_proxy）保留兼容：未配置 fofa_accounts
// 时自动折算为一个 legacy 账号；通过新接口保存账号列表时会清空旧字段，避免两套配置并存产生歧义。

const maxFofaAccounts = 20

// fofaAccount 是持久化在 settings.fofa_accounts 里的账号配置（key 只存服务端）。
type fofaAccount struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Key     string `json:"key,omitempty"`
	Email   string `json:"email,omitempty"`
	BaseURL string `json:"base_url,omitempty"`
	Proxy   string `json:"proxy,omitempty"`
	Enabled bool   `json:"enabled"`
}

// fofaAccountInput 是 PUT /api/settings 的账号输入：key 留空表示沿用同 id 已存 Key
// （旧客户端/编辑表单无需回显明文即可改其他字段）；新账号必须填 key。
type fofaAccountInput struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	Key     string `json:"key,omitempty"`
	Email   string `json:"email,omitempty"`
	BaseURL string `json:"base_url,omitempty"`
	Proxy   string `json:"proxy,omitempty"`
	Enabled *bool  `json:"enabled,omitempty"`
}

// fofaAccountView 是 GET /api/settings 回显的脱敏账号：只给 key_set 布尔，绝不下发 key。
type fofaAccountView struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Email   string `json:"email,omitempty"`
	BaseURL string `json:"base_url,omitempty"`
	Proxy   string `json:"proxy,omitempty"`
	Enabled bool   `json:"enabled"`
	KeySet  bool   `json:"key_set"`
}

func newFofaAccountID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "acc-" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("acc-%d", time.Now().UnixNano())
}

// loadFofaAccountsSetting 读取持久化的账号列表；configured=false 表示从未保存过
// （使用 legacy 单账号字段）；configured=true 且空列表表示用户明确清空。
func loadFofaAccountsSetting(pg *db.DB) ([]fofaAccount, bool) {
	if pg == nil {
		return nil, false
	}
	raw, ok, err := pg.GetSetting(settingIntelAccounts)
	if err != nil || !ok {
		return nil, false
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []fofaAccount{}, true
	}
	var out []fofaAccount
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		log.Printf("[intel] fofa_accounts 设置解析失败，按未配置处理：%v", err)
		return nil, false
	}
	return out, true
}

func legacyFofaAccount(pg *db.DB) (fofaAccount, bool) {
	if pg == nil {
		return fofaAccount{}, false
	}
	get := func(key string) string {
		v, _, _ := pg.GetSetting(key)
		return strings.TrimSpace(v)
	}
	key := get(settingIntelKey)
	if key == "" {
		return fofaAccount{}, false
	}
	return fofaAccount{
		ID: "legacy", Name: "默认账号", Key: key,
		Email: get(settingIntelEmail), BaseURL: get(settingIntelBaseURL), Proxy: get(settingIntelProxy),
		Enabled: true,
	}, true
}

// fofaAccountsView 给设置页回显：已保存账号优先；否则若 legacy 单账号有 key，折算成一行。
func (s *Server) fofaAccountsView() []fofaAccountView {
	stored, configured := loadFofaAccountsSetting(s.m.pg)
	if configured && len(stored) > 0 {
		out := make([]fofaAccountView, 0, len(stored))
		for _, a := range stored {
			out = append(out, fofaAccountView{
				ID: a.ID, Name: a.Name, Email: a.Email, BaseURL: a.BaseURL, Proxy: a.Proxy,
				Enabled: a.Enabled, KeySet: strings.TrimSpace(a.Key) != "",
			})
		}
		return out
	}
	if a, ok := legacyFofaAccount(s.m.pg); ok {
		return []fofaAccountView{{
			ID: a.ID, Name: a.Name, Email: a.Email, BaseURL: a.BaseURL, Proxy: a.Proxy,
			Enabled: true, KeySet: true,
		}}
	}
	return []fofaAccountView{}
}

// fofaAccountsEffective 返回参与轮询的账号（启用且配置了 key）。已保存账号列表非空时
// 以它为准（不看 legacy）；否则回落到 legacy 单账号。
func (s *Server) fofaAccountsEffective() []fofaAccount {
	stored, configured := loadFofaAccountsSetting(s.m.pg)
	var base []fofaAccount
	if configured && len(stored) > 0 {
		base = stored
	} else if a, ok := legacyFofaAccount(s.m.pg); ok {
		base = []fofaAccount{a}
	}
	out := make([]fofaAccount, 0, len(base))
	for _, a := range base {
		if !a.Enabled || strings.TrimSpace(a.Key) == "" {
			continue
		}
		out = append(out, a)
	}
	return out
}

func (s *Server) intelConfigForAccount(a fofaAccount) intel.Config {
	proxy := strings.TrimSpace(a.Proxy)
	if proxy == "" {
		proxy = s.m.EgressProxy()
	}
	return intel.Config{
		Key: strings.TrimSpace(a.Key), Email: strings.TrimSpace(a.Email),
		BaseURL: strings.TrimSpace(a.BaseURL), Proxy: proxy, Timeout: 30 * time.Second,
	}
}

// intelAccountsFor 返回某 provider 参与轮询的账号：
//   - fofa：多账号池（回落到 legacy 单账号）；
//   - quake / hunter / shodan：各自独立的 key / base_url / proxy 设置；
//   - crtsh：免 Key 公共被动证书透明度数据源，开箱即用。
func (s *Server) intelAccountsFor(name string) []fofaAccount {
	norm := strings.ToLower(strings.TrimSpace(name))
	if norm == "" || norm == intel.DefaultProvider {
		return s.fofaAccountsEffective()
	}
	get := func(key string) string {
		if s == nil || s.m == nil || s.m.pg == nil {
			return ""
		}
		v, _, _ := s.m.pg.GetSetting(key)
		return strings.TrimSpace(v)
	}
	switch norm {
	case "quake":
		key := get(settingQuakeKey)
		if key == "" {
			return nil
		}
		return []fofaAccount{{ID: "quake-default", Name: "Quake", Key: key, BaseURL: get(settingQuakeBaseURL), Proxy: get(settingQuakeProxy), Enabled: true}}
	case "hunter":
		key := get(settingHunterKey)
		if key == "" {
			return nil
		}
		return []fofaAccount{{ID: "hunter-default", Name: "Hunter", Key: key, BaseURL: get(settingHunterBaseURL), Proxy: get(settingHunterProxy), Enabled: true}}
	case "shodan":
		key := get(settingShodanKey)
		if key == "" {
			return nil
		}
		return []fofaAccount{{ID: "shodan-default", Name: "Shodan", Key: key, BaseURL: get(settingShodanBaseURL), Proxy: get(settingShodanProxy), Enabled: true}}
	case "crtsh":
		return []fofaAccount{{ID: "crtsh-public", Name: "crt.sh (免 Key)", BaseURL: get(settingCrtshBaseURL), Proxy: get(settingCrtshProxy), Enabled: true}}
	}
	cfg := s.intelConfig()
	if strings.TrimSpace(cfg.Key) == "" && intel.RequiresKey(norm) {
		return nil
	}
	return []fofaAccount{{ID: "default", Key: cfg.Key, Email: cfg.Email, BaseURL: cfg.BaseURL, Proxy: cfg.Proxy, Enabled: true}}
}

// intelProvidersView summarizes every registered intel provider for settings UI
// and agent diagnostics without exposing plaintext API keys.
func (s *Server) intelProvidersView() []map[string]any {
	names := intel.Names()
	out := make([]map[string]any, 0, len(names))
	for _, n := range names {
		accts := s.intelAccountsFor(n)
		out = append(out, map[string]any{
			"name":         n,
			"requires_key": intel.RequiresKey(n),
			"configured":   len(accts) > 0,
			"accounts":     len(accts),
		})
	}
	return out
}

func (s *Server) nextIntelAccountIndex(provider string, n int) int {
	if n <= 1 {
		return 0
	}
	s.intelMu.Lock()
	defer s.intelMu.Unlock()
	if s.intelNext == nil {
		s.intelNext = map[string]int{}
	}
	idx := s.intelNext[provider] % n
	if idx < 0 {
		idx = 0
	}
	s.intelNext[provider] = (idx + 1) % n
	return idx
}

func (s *Server) resetIntelRotation(provider string) {
	s.intelMu.Lock()
	defer s.intelMu.Unlock()
	if s.intelNext == nil {
		s.intelNext = map[string]int{}
	}
	s.intelNext[provider] = 0
}

func validateFofaBaseURL(raw string) error {
	if raw == "" {
		return nil
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return fmt.Errorf("FOFA API 端点不能包含空白字符")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") {
		return fmt.Errorf("FOFA API 端点需以 http:// 或 https:// 开头且包含主机名（收到 %q）", raw)
	}
	return nil
}

func validateFofaProxy(raw string) error {
	if raw == "" {
		return nil
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return fmt.Errorf("FOFA 账号代理地址不能包含空白字符")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("FOFA 账号代理地址不合法（收到 %q）", raw)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return fmt.Errorf("FOFA 账号代理只支持 http/https/socks5/socks5h（收到 %q）", raw)
	}
	return nil
}

// validateFofaAccountsInput 只做与存量无关的结构校验（在写库前调用）。
func validateFofaAccountsInput(inputs []fofaAccountInput) error {
	if len(inputs) > maxFofaAccounts {
		return fmt.Errorf("FOFA 账号最多 %d 个（收到 %d 个）", maxFofaAccounts, len(inputs))
	}
	for i, in := range inputs {
		label := fmt.Sprintf("第 %d 个 FOFA 账号", i+1)
		if utf8.RuneCountInString(strings.TrimSpace(in.Name)) > 80 {
			return fmt.Errorf("%s名称过长（最多 80 字）", label)
		}
		if utf8.RuneCountInString(strings.TrimSpace(in.Email)) > 200 {
			return fmt.Errorf("%s邮箱过长（最多 200 字）", label)
		}
		if utf8.RuneCountInString(strings.TrimSpace(in.Key)) > 1024 {
			return fmt.Errorf("%s API Key 过长", label)
		}
		if err := validateFofaBaseURL(strings.TrimSpace(in.BaseURL)); err != nil {
			return fmt.Errorf("%s：%w", label, err)
		}
		if err := validateFofaProxy(strings.TrimSpace(in.Proxy)); err != nil {
			return fmt.Errorf("%s：%w", label, err)
		}
	}
	return nil
}

// resolveFofaAccountsInput 把 PUT 输入解析成可持久化账号：保留同 id 的旧 key，
// 新账号必须有 key；生成缺失 id；未传 enabled 时新账号默认启用、旧账号沿用旧值。
func (s *Server) resolveFofaAccountsInput(inputs []fofaAccountInput) ([]fofaAccount, error) {
	if err := validateFofaAccountsInput(inputs); err != nil {
		return nil, err
	}
	byID := map[string]fofaAccount{}
	if stored, configured := loadFofaAccountsSetting(s.m.pg); configured && len(stored) > 0 {
		for _, a := range stored {
			byID[a.ID] = a
		}
	} else if a, ok := legacyFofaAccount(s.m.pg); ok {
		byID[a.ID] = a
	}
	seen := map[string]bool{}
	out := make([]fofaAccount, 0, len(inputs))
	for i, in := range inputs {
		label := fmt.Sprintf("第 %d 个 FOFA 账号", i+1)
		id := strings.TrimSpace(in.ID)
		var existing *fofaAccount
		if id == "" {
			id = newFofaAccountID()
		} else if old, ok := byID[id]; ok {
			existing = &old
		}
		if seen[id] {
			return nil, fmt.Errorf("%s的 id 重复（%s）", label, id)
		}
		seen[id] = true
		key := strings.TrimSpace(in.Key)
		if key == "" && existing != nil {
			key = strings.TrimSpace(existing.Key)
		}
		if key == "" {
			return nil, fmt.Errorf("%s还没有填写 API Key", label)
		}
		enabled := true
		if in.Enabled != nil {
			enabled = *in.Enabled
		} else if existing != nil {
			enabled = existing.Enabled
		}
		out = append(out, fofaAccount{
			ID: id, Name: strings.TrimSpace(in.Name), Key: key,
			Email: strings.TrimSpace(in.Email), BaseURL: strings.TrimSpace(in.BaseURL),
			Proxy: strings.TrimSpace(in.Proxy), Enabled: enabled,
		})
	}
	return out, nil
}

// intelErrorAllowsFailover 判断某账号失败后是否值得换下一个账号再试：
// 语法/空表达式/未知源属于请求本身的问题，换账号也一样；其余（key/额度/网络/端点）可轮换。
func intelErrorAllowsFailover(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, no := range []string{"语法", "表达式不能为空", "未知情报源"} {
		if strings.Contains(msg, no) {
			return false
		}
	}
	return true
}

package db

import (
	"database/sql"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

// TaskScope is one row of a task's test scope — the coverage denominator and the
// per-task authorization edge. Rows come either from insertAssets (source='auto',
// conservative, one per explicitly-inserted asset) or from the add_task_scope tool
// (source='agent', for company / domain / network / ICP / keyword scope).
type TaskScope struct {
	ID        int64  `json:"id"`
	TaskID    int64  `json:"task_id"`
	Kind      string `json:"kind"` // company|root_domain|subdomain|ip|cidr|icp|keyword
	CompanyID *int64 `json:"company_id,omitempty"`
	// CompanyName is resolved for kind=company so callers can label a scope row
	// without a second lookup. Empty when the row is not a company reference.
	CompanyName string `json:"company_name,omitempty"`
	Domain      string `json:"domain,omitempty"`
	Net         string `json:"net,omitempty"`
	Value       string `json:"value,omitempty"`
	Source      string `json:"source"`
	Reason      string `json:"reason,omitempty"`
}

// stripHostPort drops a trailing :port from a host:port / ip:port / [ipv6]:port
// value, returning the bare host. Bare hosts, bare IPs (v4 or v6, whose colons make
// them ambiguous), and anything not in host:port form are returned unchanged. Scope
// is host/net based, so the port from a target like "10.0.188.136:3000" or
// "api.example.com:8080" is simply discarded rather than baked into the key.
func stripHostPort(v string) string {
	v = strings.TrimSpace(v)
	if host, _, err := net.SplitHostPort(v); err == nil {
		return host
	}
	return v
}

// ipToHostCIDR turns a bare IP into its single-host CIDR (/32 or /128). "" if invalid.
func ipToHostCIDR(ip string) string {
	ip = strings.TrimSpace(ip)
	p := net.ParseIP(ip)
	if p == nil {
		return ""
	}
	if p.To4() != nil {
		return ip + "/32"
	}
	return ip + "/128"
}

// upsertTaskScope inserts one scope row idempotently (uq_task_scope). A duplicate is
// silently ignored. taskID<=0 or empty kind → no-op.
func (s *AssetStore) upsertTaskScopeResult(ts TaskScope) (bool, error) {
	if ts.TaskID <= 0 || ts.Kind == "" {
		return false, nil
	}
	var domainVal, netVal, companyVal, valueVal any
	if ts.Domain != "" {
		domainVal = ts.Domain
	}
	if ts.Net != "" {
		netVal = ts.Net
	}
	if ts.CompanyID != nil && *ts.CompanyID > 0 {
		companyVal = *ts.CompanyID
	}
	if ts.Value != "" {
		valueVal = ts.Value
	}
	src := ts.Source
	if src == "" {
		src = "auto"
	}
	query := `
INSERT INTO task_scope(task_id, kind, company_id, domain, net, value, source, reason)
VALUES ($1,$2,$3,$4,$5::cidr,$6,$7,NULLIF($8,''))
ON CONFLICT DO NOTHING`
	var (
		result sql.Result
		err    error
	)
	if s.tx != nil {
		result, err = s.tx.Exec(query, ts.TaskID, ts.Kind, companyVal, domainVal, netVal, valueVal, src, ts.Reason)
	} else {
		result, err = s.db.Exec(query, ts.TaskID, ts.Kind, companyVal, domainVal, netVal, valueVal, src, ts.Reason)
	}
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows > 0, err
}

func (s *AssetStore) upsertTaskScope(ts TaskScope) error {
	_, err := s.upsertTaskScopeResult(ts)
	return err
}

// AddAutoScope records the conservative task scope implied by ONE explicitly-inserted
// asset item (source='auto'). MUST be called only from insertAssets' top-level loop —
// never from a db-layer side effect (linkHostAssets), so派生资产不会盲目扩大范围。
// Rule: scope granularity follows the asset's own type; CNAME record values are
// CDN/WAF edges and are excluded from auto scope. taskID<=0 → no-op.
func (s *AssetStore) AddAutoScope(taskID int64, assetType, domain, rawURL, ip string) error {
	if taskID <= 0 {
		return nil
	}
	switch assetType {
	case "root_domain":
		if d := DomainKey(domain); d != "" && !IsTUNFakeIP(d) {
			return s.upsertTaskScope(TaskScope{TaskID: taskID, Kind: "root_domain", Domain: d})
		}
	case "subdomain":
		if d := DomainKey(domain); d != "" && !IsTUNFakeIP(d) {
			return s.upsertTaskScope(TaskScope{TaskID: taskID, Kind: "subdomain", Domain: d})
		}
	case "service", "endpoint":
		host := domain
		if host == "" && rawURL != "" {
			host, _, _ = parseURL(normalizeURL(rawURL))
		}
		host = DomainKey(host)
		if host != "" && IsTUNFakeIP(host) {
			return nil
		}
		if host != "" && net.ParseIP(host) == nil {
			return s.upsertTaskScope(TaskScope{TaskID: taskID, Kind: "subdomain", Domain: host})
		}
		if IsTUNFakeIP(ip) {
			return nil
		}
		// IP-literal host or no host → fall back to ip scope if we have one.
		edge, err := s.isCNAMEEdgeIP(taskID, ip)
		if err != nil {
			return err
		}
		if edge {
			return nil // CDN/WAF 边缘地址不自动扩范围
		}
		if c := ipToHostCIDR(ip); c != "" {
			return s.upsertTaskScope(TaskScope{TaskID: taskID, Kind: "ip", Net: c})
		}
	case "ip":
		if IsTUNFakeIP(ip) {
			return nil
		}
		edge, err := s.isCNAMEEdgeIP(taskID, ip)
		if err != nil {
			return err
		}
		if edge {
			return nil // CDN/WAF 边缘地址：登记资产可以，但不能自动成为授权范围
		}
		if c := ipToHostCIDR(ip); c != "" {
			return s.upsertTaskScope(TaskScope{TaskID: taskID, Kind: "ip", Net: c})
		}
	}
	return nil
}

// isCNAMEEdgeIP reports whether ip is a value of a CNAME record already linked
// to this task. Such IPs are CDN/WAF edge infrastructure resolved from the
// target's DNS chain, not the target's own origin: registering them as assets
// is useful for topology, but promoting them to task_scope would silently widen
// the authorization boundary. Only CNAME values are considered; A/AAAA values
// are normally the origin and keep the existing auto-scope behavior.
func (s *AssetStore) isCNAMEEdgeIP(taskID int64, ip string) (bool, error) {
	raw := strings.TrimSpace(ip)
	parsed := net.ParseIP(raw)
	if taskID <= 0 || parsed == nil {
		return false, nil
	}
	normalized := parsed.String()
	var found bool
	err := s.db.QueryRow(`
SELECT EXISTS (
    SELECT 1
      FROM assets a
     WHERE a.type = 'subdomain'
       AND lower(COALESCE(a.record_type, '')) = 'cname'
       AND $1 = ANY(a.task_ids)
       AND EXISTS (
           SELECT 1
             FROM unnest(COALESCE(a.record_value, '{}'::text[])) AS rv
            WHERE btrim(rv) = $2 OR btrim(rv) = $3
       )
)`, taskID, normalized, raw).Scan(&found)
	return found, err
}

// AddSiblingScope 把「与已入范围资产同根域」的兄弟子域纳入本任务范围（source='auto'，
// reason 写明依据）。这是用户要求的「确认属于目标的资产都可以加入测试范围」：
//
// 判定依据只有一个，且必须可审计——**同一个注册域（eTLD+1）**。它正好是"同一主体"在
// DNS 层面能自证的最强信号，也是 add_task_scope 的 root_domain 语义；不同根域一律不动
// （那要靠 company / icp 这类显式授权，绝不能因为"看起来像"就扩）。
//
// 返回真正新增的条数（已存在的不重复计）。
func (s *AssetStore) AddSiblingScope(taskID int64, domain, reason string) (int, error) {
	if taskID <= 0 {
		return 0, nil
	}
	host := DomainKey(domain)
	if host == "" || net.ParseIP(host) != nil {
		return 0, nil
	}
	root, isApex := RootDomain(host)
	if root == "" {
		return 0, nil
	}
	// 自身是裸根域时登记 root_domain（覆盖整域），否则登记精确子域。
	ts := TaskScope{TaskID: taskID, Source: "auto", Reason: reason}
	if isApex {
		ts.Kind, ts.Domain = "root_domain", root
	} else {
		ts.Kind, ts.Domain = "subdomain", host
	}
	added, err := s.upsertTaskScopeResult(ts)
	if err != nil {
		return 0, err
	}
	if added {
		return 1, nil
	}
	return 0, nil
}

// ScopeRootDomains 返回本任务范围里出现过的注册域（root_domain 行 + subdomain 行的 eTLD+1）。
// 用于「同根兄弟资产入范围」的判定与 planner 态势展示。
func (s *AssetStore) ScopeRootDomains(taskID int64) ([]string, error) {
	rows, err := s.ListTaskScope(taskID)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []string{}
	for _, r := range rows {
		switch r.Kind {
		case "root_domain":
			if r.Domain != "" && !seen[r.Domain] {
				seen[r.Domain] = true
				out = append(out, r.Domain)
			}
		case "subdomain":
			if root, _ := RootDomain(r.Domain); root != "" && !seen[root] {
				seen[root] = true
				out = append(out, root)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// CountSiblingsInGraph 返回这些注册域在**资产图里已登记的主机数**。
//
// 按**主机**去重，不按资产行数：同一个主机下的 endpoint 有几十条，它们不说明"还有别的
// 站点"。判断"同根子域发现做过没有"要的是"知道几个不同的主机"，所以只数
// subdomain / ip / app（各自的自然键），endpoint 与 service 是挂在主机下的属性。
//
// 这个数不依赖本任务范围——资产图是全局共享的，别的任务登记过的兄弟主机同样算
// "已经知道它存在"。
func (s *AssetStore) CountSiblingsInGraph(roots []string) (int, error) {
	if len(roots) == 0 {
		return 0, nil
	}
	var n int
	err := s.db.QueryRow(`
SELECT count(DISTINCT COALESCE(NULLIF(domain,''), NULLIF(ip,''), NULLIF(app_name,''), NULLIF(url,'')))
FROM assets
WHERE type IN ('subdomain','app','ip') AND root_domain = ANY($1::text[])`, roots).Scan(&n)
	return n, err
}

// UntouchedSiblings 返回指定注册域下、**没有被本任务任何意图引用过**的具体资产。
//
// 「没被引用过」比「没被事实覆盖过」更严格，也更贴近这里的用途：一条意图只要派出去过
// （哪怕最后 blocked / no_output），就说明这个面已经试过了；只有连意图都没派过的资产，
// 才是「还没试过、值得在正面受阻时转过去」的候选。
//
// 排除 root_domain（聚合，不是可测点）与 service（host:port 属性，覆盖由宿主承担）。
// limit<=0 → 12。返回窗口 + 真实总数。
func (s *AssetStore) UntouchedSiblings(taskID int64, roots []string, limit int) ([]CoverageAsset, int, error) {
	if taskID <= 0 {
		return nil, 0, nil
	}
	if limit <= 0 {
		limit = 12
	}
	// 没有注册域范围时 roots 为空是合法的：任务可能只按 ip/cidr 授权（$2::text[] 空数组
	// 让 `= ANY` 恒为 false，下面的 ip/cidr 分支照常生效）。
	if roots == nil {
		roots = []string{}
	}
	// 范围内资产有两个来源，缺一不可：同注册域（$2），以及按 ip/cidr 纳入的范围行
	// （IP 资产的 root_domain 为空，只按 root_domain 匹配会把它们整片漏掉）。
	const filter = `
  AND a.type IN ('subdomain','app','endpoint','ip')
  AND NOT EXISTS (
    SELECT 1 FROM exploration_anchors ea
    JOIN exploration_nodes en ON en.id = ea.node_id
    JOIN tasks t ON t.exploration_id = en.exploration_id
    WHERE t.id = $1 AND en.kind = 'intent' AND ea.asset_id = a.id)`
	const inScope = `
  (a.root_domain = ANY($2::text[])
   OR EXISTS (SELECT 1 FROM task_scope ts
              WHERE ts.task_id = $1 AND ts.kind IN ('ip','cidr')
                AND ts.net >>= try_inet(a.ip)))`
	label := `COALESCE(NULLIF(a.url,''), NULLIF(a.domain,''), NULLIF(a.ip,''), NULLIF(a.app_name,''), a.type)`
	var total int
	if err := s.db.QueryRow(`SELECT count(*) FROM assets a WHERE `+inScope+filter,
		taskID, roots).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(`SELECT a.id, a.type, `+label+`
FROM assets a WHERE `+inScope+filter+`
ORDER BY a.id LIMIT $3`, taskID, roots, limit)
	if err != nil {
		return nil, total, err
	}
	defer rows.Close()
	out := []CoverageAsset{}
	for rows.Next() {
		var a CoverageAsset
		if err := rows.Scan(&a.ID, &a.Type, &a.Label); err != nil {
			return nil, total, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// SweepSiblingScope 把「已知属于同一注册域」的资产批量纳入任务范围。
//
// 与 AddSiblingScope 的分工：那个用于「刚发现一个主机 → 立刻把同根兄弟收进来」；
// 这个用于**回扫**——任务范围建立之后，资产图里又出现了同根域的主机（别的任务登记过、
// 或 enrichment 补出的），一次性补进来。两者判定同一件事：同 eTLD+1。
//
// 只认 root_domain 字段完全相等的资产（数据库已按 eTLD+1 归一），不做模糊匹配。
// 返回新增条数。
func (s *AssetStore) SweepSiblingScope(taskID int64, reason string) (int, error) {
	if taskID <= 0 {
		return 0, nil
	}
	// target 策略下根域/公司行已覆盖全部同主体资产；逐主机补 scope 是冗余的，
	// 也会让 worker 发现的第三方根域被整域授权，因此明确 no-op。
	if s.TaskAssetScopePolicy(taskID) == AssetScopePolicyTarget {
		return 0, nil
	}
	roots, err := s.ScopeRootDomains(taskID)
	if err != nil || len(roots) == 0 {
		return 0, err
	}
	rows, err := s.db.Query(`
SELECT DISTINCT COALESCE(NULLIF(domain,''),
       split_part(split_part(COALESCE(url,''),'://',2),'/',1), '')
FROM assets
WHERE type IN ('subdomain','service','endpoint','app')
  AND root_domain = ANY($1)
  AND COALESCE(NULLIF(domain,''), split_part(split_part(COALESCE(url,''),'://',2),'/',1), '') <> ''
LIMIT 5000`,
		roots)
	if err != nil {
		return 0, err
	}
	var hosts []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return 0, err
		}
		hosts = append(hosts, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	added := 0
	for _, h := range hosts {
		n, err := s.AddSiblingScope(taskID, h, reason)
		if err != nil {
			return added, err
		}
		added += n
	}
	return added, nil
}

// AddAgentScope parses a (kind,value) pair and records it as task scope.
// source is "agent" when called from an LLM tool, "manual" from the UI.
// company: value = company name or id (must already exist). root_domain/subdomain:
// value = a domain. ip/cidr: value = an IP or CIDR (bare IP → /32,/128).
func (s *AssetStore) AddAgentScope(taskID int64, kind, value, reason, source string) (TaskScope, error) {
	return s.addAgentScope(taskID, kind, value, reason, source, false)
}

// 模型扩面策略（settings.agent_scope_expansion_policy）：
//
//	auto    —— 默认。模型凭可审计归属证据（reason 必填）可自主扩面（新增 root_domain /
//	           company / ip / cidr / icp），恢复安全加固前的探索自主性；仍有资产闸门、
//	           RoE scope 检查与审计留痕。
//	strict  —— 模型只能补既有授权范围内的细粒度（AddAgentScopeGuarded），扩大边界必须
//	           管理员在任务范围页手工确认。
//	confirm —— 模型扩面请求不直接落库，转成待确认的 scope_request fact 供人工处理。
const (
	SettingAgentScopeExpansionPolicy = "agent_scope_expansion_policy"
	AgentScopeExpansionAuto          = "auto"
	AgentScopeExpansionStrict        = "strict"
	AgentScopeExpansionConfirm       = "confirm"
)

// NormalizeAgentScopeExpansionPolicy 归一策略值；空值/非法值按 auto（保持自主探索的默认）。
func NormalizeAgentScopeExpansionPolicy(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case AgentScopeExpansionStrict:
		return AgentScopeExpansionStrict
	case AgentScopeExpansionConfirm:
		return AgentScopeExpansionConfirm
	default:
		return AgentScopeExpansionAuto
	}
}

// AgentScopeExpansionPolicy 读取全局模型扩面策略；未设置或读失败按 auto。
func (s *AssetStore) AgentScopeExpansionPolicy() string {
	if s == nil || s.db == nil {
		return AgentScopeExpansionAuto
	}
	raw, ok, err := s.db.GetSetting(SettingAgentScopeExpansionPolicy)
	if err != nil || !ok {
		return AgentScopeExpansionAuto
	}
	return NormalizeAgentScopeExpansionPolicy(raw)
}

// AddAgentScopeGuarded 用于模型工具 add_task_scope 的 strict 路径：在既有授权边界内才允许落库
// （子域在既有根域/同注册域内、IP/网段在既有 CIDR 内；新根域/公司/网段需人工）。
func (s *AssetStore) AddAgentScopeGuarded(taskID int64, kind, value, reason, source string) (TaskScope, error) {
	return s.addAgentScope(taskID, kind, value, reason, source, true)
}

func (s *AssetStore) addAgentScope(taskID int64, kind, value, reason, source string, guard bool) (TaskScope, error) {
	if source == "" {
		source = "agent"
	}
	ts := TaskScope{TaskID: taskID, Kind: kind, Source: source, Reason: reason}
	if taskID <= 0 {
		return ts, fmt.Errorf("需要 task_id")
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return ts, fmt.Errorf("value 不能为空")
	}
	switch kind {
	case "company":
		if s.company == nil {
			return ts, fmt.Errorf("company store 未启用")
		}
		var comp *Company
		var err error
		if id, e := strconv.ParseInt(value, 10, 64); e == nil {
			comp, err = s.company.GetCompany(id)
		} else {
			comp, err = s.company.GetCompanyByName(value)
		}
		if err != nil {
			return ts, err
		}
		if comp == nil {
			return ts, fmt.Errorf("company 不存在: %s（先用 list_companies 确认，或建好企业）", value)
		}
		ts.CompanyID = &comp.ID
	case "root_domain":
		d := DomainKey(stripHostPort(value))
		root, _ := RootDomain(d)
		if root == "" {
			root = d
		}
		if root == "" {
			return ts, fmt.Errorf("无效根域: %s", value)
		}
		ts.Domain = root
	case "subdomain":
		d := DomainKey(stripHostPort(value))
		if d == "" {
			return ts, fmt.Errorf("无效子域: %s", value)
		}
		ts.Domain = d
	case "ip", "cidr":
		v := value
		if !strings.Contains(v, "/") {
			// 明确选了「网段」却不给掩码时，不能静默当成 /32——那正是
			// "选了网段也只能加 192.168.1.1/32" 的来源。让调用方写清 /24。
			if kind == "cidr" {
				return ts, fmt.Errorf("网段需要掩码长度，如 192.168.1.0/24（单个 IP 请选 ip）")
			}
			v = ipToHostCIDR(stripHostPort(v))
			ts.Kind = "ip"
		} else {
			ts.Kind = "cidr"
		}
		if v == "" {
			return ts, fmt.Errorf("无效 ip/cidr: %s", value)
		}
		_, ipnet, err := net.ParseCIDR(v)
		if err != nil {
			return ts, fmt.Errorf("无效 ip/cidr: %s", value)
		}
		// 必须存**规范化后的网络地址**：PostgreSQL 的 cidr 类型拒绝带主机位的值，
		// 而用户常把 C 段写成 192.168.1.1/24。原样保存会被 PG 拒绝（表现为
		// "网段加不进去，只能加 /32"）；ipnet.String() 会归一到 192.168.1.0/24。
		ts.Net = ipnet.String()
	case "icp", "keyword":
		// keyword 范围目前没有对应的资产匹配谓词（covTargetCTE 只认 company/root_domain/
		// subdomain/ip/cidr/icp）：接受它会让一条永远匹配不到资产的 scope 混进范围账，
		// 看起来"已纳入"，实际覆盖度里一条都不算。宁可当场拒绝并给出替代做法。
		if kind == "keyword" {
			return ts, fmt.Errorf("keyword 范围暂不支持覆盖度匹配：请改用 company（整个公司）/root_domain（整域）/subdomain 或 ip/cidr；关键词检索请用 list_assets 的 DSL")
		}
		parsed, err := ParseScopeInput(ScopeInput{Kind: kind, Value: value})
		if err != nil {
			return ts, err
		}
		ts.Value = parsed.Value
	default:
		return ts, fmt.Errorf("不支持的 kind: %s（company/root_domain/subdomain/ip/cidr/icp/keyword）", kind)
	}
	if guard && source == "agent" {
		rows, err := s.ListTaskScope(taskID)
		if err != nil {
			return ts, fmt.Errorf("读取既有授权范围失败: %w", err)
		}
		if err := validateAgentScopeWithinRows(rows, ts); err != nil {
			return ts, err
		}
	}
	if err := s.upsertTaskScope(ts); err != nil {
		return ts, err
	}
	return ts, nil
}

// validateAgentScopeWithinRows 限制 **模型**（source=agent）只能在既有授权边界内
// 补细粒度范围：子域必须落在既有根域/同注册域内，IP 必须在既有 ip/cidr 内，网段必须
// 是既有 cidr 的子网。扩大授权边界（新根域/新公司/新网段/ICP）只能由人工在任务范围页
// 添加，防止蜜罐内容经提示注入诱导 planner 把任意目标/内网纳入本任务授权范围。
func validateAgentScopeWithinRows(rows []TaskScope, ts TaskScope) error {
	deny := func(msg string) error {
		return fmt.Errorf("%s；扩大授权范围需管理员在任务范围页手工确认（模型只能补既有范围内的细粒度）", msg)
	}
	scopeNet := func(r TaskScope) *net.IPNet {
		raw := strings.TrimSpace(r.Net)
		if raw == "" {
			raw = strings.TrimSpace(r.Domain)
		}
		if raw == "" {
			return nil
		}
		if !strings.Contains(raw, "/") {
			raw = ipToHostCIDR(stripHostPort(raw))
		}
		_, n, err := net.ParseCIDR(raw)
		if err != nil {
			return nil
		}
		return n
	}
	switch ts.Kind {
	case "subdomain":
		d := DomainKey(ts.Domain)
		if d == "" {
			return deny("无效子域")
		}
		nroot, _ := RootDomain(d)
		if nroot == "" {
			nroot = d
		}
		for _, r := range rows {
			if r.Kind == "root_domain" {
				root := DomainKey(r.Domain)
				if root != "" && (d == root || strings.HasSuffix(d, "."+root)) {
					return nil
				}
				if rr, _ := RootDomain(root); rr != "" && strings.EqualFold(rr, nroot) {
					return nil
				}
			}
			if r.Kind == "subdomain" {
				rr := DomainKey(r.Domain)
				rroot, _ := RootDomain(rr)
				if rroot == "" {
					rroot = rr
				}
				if nr, _ := RootDomain(d); nr != "" && strings.EqualFold(rroot, nr) {
					return nil
				}
			}
		}
		return deny("子域 " + d + " 不在既有授权根域/同注册域内")
	case "ip":
		n := scopeNet(ts)
		if n == nil {
			return deny("无效 ip")
		}
		for _, r := range rows {
			if r.Kind != "ip" && r.Kind != "cidr" {
				continue
			}
			if rn := scopeNet(r); rn != nil && rn.Contains(n.IP) {
				return nil
			}
		}
		return deny("IP " + ts.Net + " 不在既有授权 IP/网段内")
	case "cidr":
		n := scopeNet(ts)
		if n == nil {
			return deny("无效 cidr")
		}
		nones, _ := n.Mask.Size()
		for _, r := range rows {
			if r.Kind != "cidr" {
				continue
			}
			rn := scopeNet(r)
			if rn == nil || !rn.Contains(n.IP) {
				continue
			}
			rones, _ := rn.Mask.Size()
			if nones >= rones {
				return nil
			}
		}
		return deny("网段 " + ts.Net + " 不在既有授权网段内")
	default:
		return deny("模型不能新增 " + ts.Kind + " 授权范围")
	}
}

// DeleteTaskScope removes a single scope row by id, scoped to the given task.
// Returns whether a row was actually deleted.
func (s *AssetStore) DeleteTaskScope(taskID, scopeID int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM task_scope WHERE id=$1 AND task_id=$2`, scopeID, taskID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ListTaskScope returns all scope rows for a task.
func (s *AssetStore) ListTaskScope(taskID int64) ([]TaskScope, error) {
	rows, err := s.db.Query(`
SELECT ts.id, ts.kind, COALESCE(ts.company_id,0), COALESCE(c.name,''), COALESCE(ts.domain,''),
       COALESCE(ts.net::text,''), COALESCE(ts.value,''), ts.source, COALESCE(ts.reason,'')
FROM task_scope ts
LEFT JOIN companies c ON c.id=ts.company_id
WHERE ts.task_id=$1 ORDER BY ts.id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskScope{}
	for rows.Next() {
		var t TaskScope
		var cid int64
		if err := rows.Scan(&t.ID, &t.Kind, &cid, &t.CompanyName, &t.Domain, &t.Net, &t.Value, &t.Source, &t.Reason); err != nil {
			return nil, err
		}
		t.TaskID = taskID
		if cid > 0 {
			t.CompanyID = &cid
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CoverageAsset is one in-scope asset (used for the untested backlog sample).
type CoverageAsset struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"`
	Label string `json:"label"`
}

// CoverageByType is per-asset-type coverage: total in scope vs tested.
type CoverageByType struct {
	Type   string `json:"type"`
	Total  int    `json:"total"`
	Tested int    `json:"tested"`
}

// Coverage is a task's rough asset test coverage — a reference figure for the agent,
// NOT a precise metric. Denominator = assets matching any active task_scope row;
// Tested = those anchored to at least one fact node in the exploration.
type Coverage struct {
	Enabled     bool             `json:"enabled"`     // 资产覆盖度功能是否开启；false 时其余字段为零值
	ScopeRows   int              `json:"scope_rows"`  // 0 → 范围未锚定
	Denominator int              `json:"denominator"` // 范围内资产数
	Tested      int              `json:"tested"`      // 已测(约)
	Pct         *float64         `json:"pct"`         // 覆盖度；分母 0 时 null
	ByType      []CoverageByType `json:"by_type"`     // 按资产类型的 总数/已测
}

// CoverageEnabled reports whether a task has the asset-coverage feature turned on
// (tasks.coverage_enabled). Missing row / error → true (fail open to the default),
// so unknown/legacy tasks keep the historical behavior. taskID<=0 → true.
func (s *AssetStore) CoverageEnabled(taskID int64) bool {
	if taskID <= 0 {
		return true
	}
	var enabled bool
	if err := s.db.QueryRow(`SELECT COALESCE(coverage_enabled,true) FROM tasks WHERE id=$1`, taskID).Scan(&enabled); err != nil {
		return true
	}
	return enabled
}

// task_scope→assets match predicate, reused by the count / by-type / untested queries. $1=taskID.
const covTargetCTE = `
target AS (
  SELECT DISTINCT a.id, a.type,
         COALESCE(a.url, a.domain, a.ip, a.app_name, a.root_domain, '') AS label
  FROM assets a
  JOIN task_scope ts ON ts.task_id = $1 AND (
       (ts.kind='company'     AND a.company_id = ts.company_id)
    OR (ts.kind='root_domain' AND a.root_domain = ts.domain)
    OR (ts.kind='subdomain'   AND a.domain = ts.domain)
    OR (ts.kind IN ('ip','cidr') AND ts.net >>= try_inet(a.ip))
    OR (ts.kind='icp' AND (
         lower(regexp_replace(COALESCE(a.icp,''), '[[:space:]]+', '', 'g')) = ts.value
         OR lower(regexp_replace(COALESCE(a.app_icp,''), '[[:space:]]+', '', 'g')) = ts.value
       ))
  )
),
tested AS (
  SELECT DISTINCT ea.asset_id
  FROM exploration_anchors ea
  JOIN exploration_nodes en ON en.id = ea.node_id
  WHERE en.exploration_id = $2 AND en.kind = 'fact'
    -- inferred 事实只是"据现象推断"，不是真的测过：让它把资产标成已测
    -- 会把"没验过的东西"从待测清单里抹掉。历史为空（未标定）的保持计入，
    -- 否则升级会让所有老任务的覆盖度一次性倒退回 0。
    AND COALESCE(en.payload->>'confidence','') <> 'inferred'
    -- 产出该事实的意图必须自己带资产锚点：否则"读本地源码/离线分析"产出的
    -- 观察会把根本没碰过的资产标成已测（生产里曾用 4 个资产虚增覆盖度）。
    -- 未关联产出来源（历史行）保持计入，避免升级把老任务覆盖度清零。
    AND (
      NOT EXISTS (SELECT 1 FROM exploration_edges ye
                  WHERE ye.exploration_id = en.exploration_id AND ye.dst_id = en.id AND ye.rel = 'yields')
      OR EXISTS (
        SELECT 1 FROM exploration_edges ye
        JOIN exploration_nodes src ON src.id = ye.src_id AND src.exploration_id = ye.exploration_id
        WHERE ye.exploration_id = en.exploration_id AND ye.dst_id = en.id AND ye.rel = 'yields'
          AND jsonb_typeof(src.payload->'asset_ids') = 'array'
          AND jsonb_array_length(src.payload->'asset_ids') > 0
      )
    )
)`

// CoverageMatrixCell is one (in-scope asset × risk area) cell of the coverage matrix.
type CoverageMatrixCell struct {
	RiskArea   string   `json:"risk_area"`
	Tested     int      `json:"tested"`       // 终态 done/negative
	Failed     int      `json:"failed"`       // blocked/exhausted —— 未测成
	InFlight   int      `json:"in_flight"`    // open/running/paused
	OutOfScope int      `json:"out_of_scope"` // out-of-scope —— 越界结论，不算已测也不算未测成
	Intents    []string `json:"intents"`      // "#<id> <state>"，供报告点名
}

// CoverageMatrixAsset is one in-scope asset row of the matrix (cells keyed by risk area).
type CoverageMatrixAsset struct {
	ID    int64                `json:"id"`
	Type  string               `json:"type"`
	Label string               `json:"label"`
	Facts int                  `json:"facts"` // 锚定于该资产的事实数（证据）
	Cells []CoverageMatrixCell `json:"cells"`
}

// CoverageMatrix derives the per-asset risk-area coverage matrix of THIS task:
// in-scope assets (task_scope × assets) × the risk areas recorded on their
// anchored intents, with outcome counts (已测/未测成/进行中/范围外) and fact
// evidence. Areas with no recorded intent are absent — callers compare against
// db.RiskAreas for 未触及.
func (s *ExplorationStore) CoverageMatrix(taskID int64) ([]CoverageMatrixAsset, error) {
	rows, err := s.db.Query(`WITH `+covTargetCTE+`
SELECT t.id, t.type, t.label FROM target t ORDER BY t.type, t.label`, taskID, s.expID)
	if err != nil {
		return nil, err
	}
	assets := []CoverageMatrixAsset{}
	index := map[int64]int{}
	for rows.Next() {
		var a CoverageMatrixAsset
		if err := rows.Scan(&a.ID, &a.Type, &a.Label); err != nil {
			rows.Close()
			return nil, err
		}
		a.Cells = []CoverageMatrixCell{}
		index[a.ID] = len(assets)
		assets = append(assets, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 意图引用一律用**全局 id**。此前这里渲染成「#序号（id 全局id）」两个数，
	// 模型分不清该用哪个去调工具，拿着序号找错节点（VPS 实测）。
	intentRef := func(id int64) string { return fmt.Sprintf("#%d", id) }

	type cellKey struct {
		asset int64
		area  string
	}
	cellIdx := map[cellKey]int{}
	prows, err := s.db.Query(`WITH `+covTargetCTE+`
SELECT ea.asset_id, COALESCE(NULLIF(en.payload->>'risk_area',''),'other') AS area, en.state, en.id,
       -- verify 意图只给它**实际验证过**的资产记覆盖：validated_asset_ids 缺失时
       -- 不再退化为“锚定的都算测过”——只挂了资产、没记录验证结论的意图，覆盖不可证，
       -- 该格保持未触及（债），而不是凭一个锚点就变绿。discovery 意图不受此限。
       COALESCE(en.state IN ('done','negative')
        AND en.payload->>'intent_kind' = 'verify'
        AND NOT COALESCE(
              jsonb_typeof(en.payload->'validated_asset_ids') = 'array'
              AND (en.payload->'validated_asset_ids') @> to_jsonb(ea.asset_id), false), false) AS validates_other_asset
FROM target t
JOIN exploration_anchors ea ON ea.asset_id = t.id
JOIN exploration_nodes en ON en.id = ea.node_id AND en.exploration_id = $2 AND en.kind = 'intent'
ORDER BY ea.asset_id, area, en.id`, taskID, s.expID)
	if err != nil {
		return nil, err
	}
	for prows.Next() {
		var assetID, nodeID int64
		var area, state string
		var validatesOther bool
		if err := prows.Scan(&assetID, &area, &state, &nodeID, &validatesOther); err != nil {
			prows.Close()
			return nil, err
		}
		// verify 意图终态但没验证这个资产：这条意图对该资产不算已测。
		// 跳过整行（而不是记 failed）——「没验证」不等于「测失败」，该格应显示未触及。
		if validatesOther {
			continue
		}
		// 已删除（drop_intent/UI 取消）与已停止（kill/stop）的意图既不是"进行中"、也不是"测过"：
		// 落进 default 会让那一格永远显示"在跑"，既误导人也不反映真实覆盖。直接不参与矩阵。
		// race_lost（被同组先证者取代）同理：它没有跑完这条假设，也不该显示为在跑。
		if state == "deleted" || state == "stopped" || state == "race_lost" {
			continue
		}
		ai, ok := index[assetID]
		if !ok {
			continue
		}
		key := cellKey{assetID, area}
		ci, ok := cellIdx[key]
		if !ok {
			assets[ai].Cells = append(assets[ai].Cells, CoverageMatrixCell{RiskArea: area, Intents: []string{}})
			ci = len(assets[ai].Cells) - 1
			cellIdx[key] = ci
		}
		cell := &assets[ai].Cells[ci]
		switch state {
		case "done", "negative":
			cell.Tested++
		case "blocked", "exhausted", "no_output":
			// no_output = 跑完了却什么都没写回：按"未测成"计，绝不进 Tested。
			cell.Failed++
		case "out-of-scope":
			cell.OutOfScope++
		default:
			cell.InFlight++
		}
		cell.Intents = append(cell.Intents, intentRef(nodeID)+" "+state)
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		return nil, err
	}

	frows, err := s.db.Query(`WITH `+covTargetCTE+`
SELECT ea.asset_id, count(DISTINCT en.id)
FROM target t
JOIN exploration_anchors ea ON ea.asset_id = t.id
JOIN exploration_nodes en ON en.id = ea.node_id AND en.exploration_id = $2 AND en.kind = 'fact'
GROUP BY ea.asset_id`, taskID, s.expID)
	if err != nil {
		return nil, err
	}
	defer frows.Close()
	for frows.Next() {
		var assetID int64
		var n int
		if err := frows.Scan(&assetID, &n); err != nil {
			return nil, err
		}
		if ai, ok := index[assetID]; ok {
			assets[ai].Facts = n
		}
	}
	return assets, frows.Err()
}

// TaskCoverage computes rough per-type coverage for a task. taskID indexes
// task_scope + assets; expID indexes the fact anchors. Reference figure only.
func (s *AssetStore) TaskCoverage(taskID, expID int64) (*Coverage, error) {
	cov := &Coverage{ByType: []CoverageByType{}}
	_ = s.db.QueryRow(`SELECT count(*) FROM task_scope WHERE task_id=$1`, taskID).Scan(&cov.ScopeRows)
	rows, err := s.db.Query(`WITH `+covTargetCTE+`
SELECT t.type, count(*) AS total,
       count(*) FILTER (WHERE t.id IN (SELECT asset_id FROM tested)) AS tested
FROM target t GROUP BY t.type ORDER BY t.type`, taskID, expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var bt CoverageByType
		if err := rows.Scan(&bt.Type, &bt.Total, &bt.Tested); err != nil {
			return nil, err
		}
		cov.ByType = append(cov.ByType, bt)
		cov.Denominator += bt.Total
		cov.Tested += bt.Tested
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if cov.Denominator > 0 {
		p := float64(cov.Tested) / float64(cov.Denominator)
		cov.Pct = &p
	}
	return cov, nil
}

// ---------------------------------------------------------------------------
// Coverage graph — a force-directed view of a task's in-scope assets.
// ---------------------------------------------------------------------------

// CoverageGraphNode is one node of the asset coverage graph. Node identity is a
// string key: an asset row is "a:<id>", a company is "c:<id>", and a root domain
// with no asset row of its own is the synthetic "r:<domain>". Out-of-scope
// connector nodes (roots pulled in only to link subdomains, and the companies
// above them) carry InScope=false and are rendered gray.
type CoverageGraphNode struct {
	Key         string `json:"key"`
	Kind        string `json:"kind"` // company|root_domain|subdomain|ip|service|app|endpoint
	Label       string `json:"label"`
	Tested      bool   `json:"tested"`
	InScope     bool   `json:"in_scope"`
	AssetID     int64  `json:"asset_id,omitempty"` // 0 for company / synthetic root
	CompanyID   int64  `json:"company_id,omitempty"`
	Domain      string `json:"domain,omitempty"`
	RootDomain  string `json:"root_domain,omitempty"`
	IP          string `json:"ip,omitempty"`
	URL         string `json:"url,omitempty"`
	Port        int    `json:"port,omitempty"`
	ServiceType string `json:"service_type,omitempty"`
	AppName     string `json:"app_name,omitempty"`
	PageTitle   string `json:"page_title,omitempty"`
	StatusCode  int    `json:"status_code,omitempty"`
	// Zone 是保守的网络层级（internet/boundary/internal），由地址证据计算；
	// 前端「网络拓扑」视图按它分区布局。
	Zone       string `json:"zone,omitempty"`
	ZoneReason string `json:"zone_reason,omitempty"`
}

// coverageZone 给覆盖图节点一个保守的网络层级：公网域名/公网 IP 是互联网区，
// 有公开主机证据的服务/应用/端点是边界区，私有/回环/链路本地地址是内网区。
// 只看 kind 不够——公网 endpoint 不能因为类型是 endpoint 就被放进内网。
func coverageZone(n *CoverageGraphNode) {
	if n == nil {
		return
	}
	host := strings.TrimSpace(n.IP)
	if host == "" {
		host = strings.TrimSpace(n.Domain)
	}
	if host == "" && n.URL != "" {
		parsed, _, _ := parseURL(normalizeURL(n.URL))
		host = parsed
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			n.Zone, n.ZoneReason = "internal", "私有、回环或链路本地地址"
			return
		}
	}
	switch n.Kind {
	case "company", "root_domain", "subdomain":
		n.Zone, n.ZoneReason = "internet", "公网域名或外部入口"
	case "service", "app", "endpoint":
		if host != "" {
			n.Zone, n.ZoneReason = "boundary", "存在可访问的域名、IP或URL暴露面"
		} else {
			n.Zone, n.ZoneReason = "internal", "未发现公网主机证据，按业务资产处理"
		}
	case "ip":
		n.Zone, n.ZoneReason = "internet", "未识别为私有地址的IP入口"
	default:
		n.Zone, n.ZoneReason = "internal", "按业务资产默认归类"
	}
}

// CoverageGraphEdge is a child→parent containment link (endpoint→service→
// subdomain/ip→root_domain→company, app→company).
type CoverageGraphEdge struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
}

// CoverageGraphData is the whole graph for one task.
type CoverageGraphData struct {
	Nodes []CoverageGraphNode `json:"nodes"`
	Edges []CoverageGraphEdge `json:"edges"`
}

func assetKey(id int64) string   { return "a:" + strconv.FormatInt(id, 10) }
func companyKey(id int64) string { return "c:" + strconv.FormatInt(id, 10) }

// hostPortOf returns the (host, port) a service / endpoint node hangs off — the
// domain if set, otherwise the URL host, otherwise the IP.
func hostPortOf(n *CoverageGraphNode) (string, int) {
	host, port := n.Domain, n.Port
	if host == "" && n.URL != "" {
		h, p, _ := parseURL(normalizeURL(n.URL))
		host = h
		if port == 0 {
			port = p
		}
	}
	if host == "" {
		host = n.IP
	}
	return host, port
}

// BuildCoverageGraph assembles the full coverage graph for a task and its direct
// read-only sources: every in-scope asset plus connector root domains/companies,
// with current-or-source fact anchors reflected in Tested. The legacy expID
// argument is retained for API compatibility; the task registry is authoritative.
func (s *AssetStore) BuildCoverageGraph(taskID, _ int64) (*CoverageGraphData, error) {
	g := &CoverageGraphData{Nodes: []CoverageGraphNode{}, Edges: []CoverageGraphEdge{}}
	if taskID <= 0 {
		return g, nil
	}
	rows, err := s.db.Query(`WITH `+contextCoverageCTE+`
SELECT a.id, a.type, COALESCE(a.company_id,0),
       COALESCE(a.domain,''), COALESCE(a.root_domain,''), COALESCE(a.ip,''),
       COALESCE(a.url,''), COALESCE(a.port,0), COALESCE(a.service_type,''),
       COALESCE(a.app_name,''), COALESCE(a.page_title,''), COALESCE(a.status_code,0),
       (a.id IN (SELECT asset_id FROM tested)) AS tested
FROM assets a JOIN target t ON t.id = a.id
ORDER BY a.id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byKey := map[string]*CoverageGraphNode{}
	rootByDomain := map[string]string{} // root domain → node key
	subByDomain := map[string]string{}  // subdomain    → node key
	ipByAddr := map[string]string{}     // ip literal   → node key
	svcByHostPort := map[string]string{}
	svcByHost := map[string]string{}
	companyIDs := map[int64]bool{} // referenced company ids (need a node)

	add := func(n CoverageGraphNode) *CoverageGraphNode {
		if n.Zone == "" {
			coverageZone(&n)
		}
		if _, ok := byKey[n.Key]; ok {
			return byKey[n.Key]
		}
		g.Nodes = append(g.Nodes, n)
		p := &g.Nodes[len(g.Nodes)-1]
		byKey[n.Key] = p
		return p
	}

	for rows.Next() {
		var n CoverageGraphNode
		var companyID int64
		if err := rows.Scan(&n.AssetID, &n.Kind, &companyID,
			&n.Domain, &n.RootDomain, &n.IP, &n.URL, &n.Port, &n.ServiceType,
			&n.AppName, &n.PageTitle, &n.StatusCode, &n.Tested); err != nil {
			return nil, err
		}
		n.Key = assetKey(n.AssetID)
		n.CompanyID = companyID
		n.InScope = true
		n.Label = coverageNodeLabel(&n)
		p := add(n)
		switch n.Kind {
		case "root_domain":
			if n.Domain != "" {
				rootByDomain[n.Domain] = p.Key
			}
		case "subdomain":
			if n.Domain != "" {
				subByDomain[n.Domain] = p.Key
			}
		case "ip":
			if n.IP != "" {
				ipByAddr[n.IP] = p.Key
			}
		case "service":
			host, port := hostPortOf(p)
			if host != "" {
				svcByHost[host] = p.Key
				svcByHostPort[host+"|"+strconv.Itoa(port)] = p.Key
			}
		}
		if companyID > 0 {
			companyIDs[companyID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Connector root domains: any subdomain whose root domain is not itself an
	// in-scope node. Pull the real asset row if one exists (so the drawer shows
	// real detail), else synthesize a bare "r:<domain>" placeholder. Both gray.
	missingRoots := map[string]bool{}
	for _, n := range g.Nodes {
		if n.Kind == "subdomain" && n.RootDomain != "" {
			if _, ok := rootByDomain[n.RootDomain]; !ok {
				missingRoots[n.RootDomain] = true
			}
		}
	}
	for root := range missingRoots {
		var id, companyID int64
		err := s.db.QueryRow(`SELECT id, COALESCE(company_id,0) FROM assets
WHERE type='root_domain' AND domain=$1 LIMIT 1`, root).Scan(&id, &companyID)
		var node CoverageGraphNode
		if err == nil && id > 0 {
			node = CoverageGraphNode{Key: assetKey(id), Kind: "root_domain", AssetID: id,
				CompanyID: companyID, Domain: root, Label: root}
			if companyID > 0 {
				companyIDs[companyID] = true
			}
		} else {
			node = CoverageGraphNode{Key: "r:" + root, Kind: "root_domain", Domain: root, Label: root}
		}
		add(node)
		rootByDomain[root] = node.Key
	}

	// Company nodes for every referenced company id — always gray context.
	for id := range companyIDs {
		key := companyKey(id)
		if _, ok := byKey[key]; ok {
			continue
		}
		var name string
		if err := s.db.QueryRow(`SELECT name FROM companies WHERE id=$1`, id).Scan(&name); err != nil {
			continue
		}
		add(CoverageGraphNode{Key: key, Kind: "company", CompanyID: id,
			Label: name, AssetID: 0})
	}

	// Derived containment edges (only when the parent node exists).
	link := func(childKey, parentKey string) {
		if parentKey == "" || parentKey == childKey {
			return
		}
		if _, ok := byKey[parentKey]; !ok {
			return
		}
		g.Edges = append(g.Edges, CoverageGraphEdge{Src: childKey, Dst: parentKey})
	}
	firstOf := func(keys ...string) string {
		for _, k := range keys {
			if k != "" {
				if _, ok := byKey[k]; ok {
					return k
				}
			}
		}
		return ""
	}
	for i := range g.Nodes {
		n := &g.Nodes[i]
		switch n.Kind {
		case "subdomain":
			link(n.Key, rootByDomain[n.RootDomain])
		case "root_domain", "app", "ip":
			if n.CompanyID > 0 {
				link(n.Key, companyKey(n.CompanyID))
			}
		case "service":
			link(n.Key, firstOf(subByDomain[n.Domain], ipByAddr[n.IP], rootByDomain[n.RootDomain]))
		case "endpoint":
			host, port := hostPortOf(n)
			parent := firstOf(
				svcByHostPort[host+"|"+strconv.Itoa(port)], svcByHost[host],
				subByDomain[host], subByDomain[n.Domain], ipByAddr[host], ipByAddr[n.IP],
				rootByDomain[n.RootDomain])
			link(n.Key, parent)
		}
	}
	return g, nil
}

// coverageNodeLabel picks the human label for a coverage-graph node.
func coverageNodeLabel(n *CoverageGraphNode) string {
	switch n.Kind {
	case "endpoint", "service":
		if n.URL != "" {
			return n.URL
		}
	case "app":
		if n.AppName != "" {
			return n.AppName
		}
	}
	for _, v := range []string{n.URL, n.Domain, n.IP, n.AppName, n.RootDomain} {
		if v != "" {
			return v
		}
	}
	return n.Key
}

// ListUntestedAssets returns a task's in-scope, not-yet-tested assets, optionally
// filtered by asset type, paginated. Returns the page + the total count. limit<=0 → 10.
func (s *AssetStore) ListUntestedAssets(taskID, expID int64, typ string, limit, offset int) ([]CoverageAsset, int, error) {
	if limit <= 0 {
		limit = 10
	}
	if offset < 0 {
		offset = 0
	}
	typeFilter := ""
	args := []any{taskID, expID}
	if typ != "" {
		typeFilter = " AND t.type = $3"
		args = append(args, typ)
	}
	var total int
	_ = s.db.QueryRow(`WITH `+covTargetCTE+`
SELECT count(*) FROM target t WHERE t.id NOT IN (SELECT asset_id FROM tested)`+typeFilter, args...).Scan(&total)
	pageArgs := append(append([]any{}, args...), limit, offset)
	limPos := strconv.Itoa(len(args) + 1)
	offPos := strconv.Itoa(len(args) + 2)
	rows, err := s.db.Query(`WITH `+covTargetCTE+`
SELECT t.id, t.type, t.label FROM target t
WHERE t.id NOT IN (SELECT asset_id FROM tested)`+typeFilter+`
ORDER BY t.id LIMIT $`+limPos+` OFFSET $`+offPos, pageArgs...)
	if err != nil {
		return nil, total, err
	}
	defer rows.Close()
	out := []CoverageAsset{}
	for rows.Next() {
		var a CoverageAsset
		if err := rows.Scan(&a.ID, &a.Type, &a.Label); err != nil {
			return nil, total, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

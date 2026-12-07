package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Clash 出口切换：目标 WAF 封的是**出口 IP**，代理端口本身仍然健康，现有的代理池
// 健康检查永远不会因此切换。要让 BLADE 换出口，必须调用 Clash 的 external-controller
// API，在一个 Selector 组里改选另一个节点。
//
// 安全约束（与代理池同一条纪律：绝不直连）：
//   - 只允许选择非 DIRECT/REJECT 的叶子节点；嵌套组会递归解析，解析到 DIRECT 就拒绝。
//   - 切换后必须经**当前生效代理**查询出口 IP：IP 必须变化且不等于本机网卡地址，
//     否则继续换下一个；全部失败就恢复原节点并报错，绝不退回直连。
//   - 自动检测只处理强 WAF 特征（Cloudflare/Incapsula/Akamai 等挑战页 + 403/429），
//     普通登录 403 不会触发。

const (
	settingClashAPIURL         = "clash_api_url"
	settingClashAPISecret      = "clash_api_secret"
	settingClashProxyGroup     = "clash_proxy_group"
	settingClashProxyGroups    = "clash_proxy_groups"
	settingClashTaskEndpoints  = "clash_task_endpoints"
	settingClashAutoRotate     = "clash_auto_rotate"
	settingClashRotateCooldown = "clash_rotate_cooldown_seconds"

	defaultClashRotateCooldown = 120 * time.Second
	// 每个区域最多连续尝试的节点数；区域之间轮换，避免目标把某个地区整片封禁。
	clashRegionAttempts = 3
	// 区域轮换可能跨多个地区，给足探测时间；调用方 ctx 仍可提前取消。
	clashRotateTimeout = 3 * time.Minute
)

// errClashGroupExhausted 表示当前组按区域策略试完仍没有可用节点，
// 调用方可以据此回退默认组；API/冷却/并发错误不能触发回退。
var errClashGroupExhausted = errors.New("当前出口组没有可用节点")

// ClashEgressConfig 是设置页保存的 Clash 控制器配置。
type ClashEndpoint struct {
	Group string
	Proxy string
}

type ClashEgressConfig struct {
	APIURL string
	Secret string
	// Group 是默认/回退 Selector 组（设置页单组字段，兼容旧配置）。
	Group string
	// Groups 是任务出口组池：每个任务稳定绑定一个组，组内节点互不影响。
	// 只有一组时退化为所有任务共用一个出口；空 = 使用 Group。
	Groups []string
	// Endpoints 把组映射到独立 listener（组名|代理URL）。真正让任务走不同
	// 出口 IP 的是 listener；只给组名时只能做节点轮换，流量仍走全局代理端口。
	Endpoints []ClashEndpoint
	Auto      bool
	Cooldown  time.Duration
}

// ClashRotation 是一次成功切换的结果。
type ClashRotation struct {
	Group    string `json:"group"`
	From     string `json:"from"`
	To       string `json:"to"`
	EgressIP string `json:"egress_ip"`
	// SameIP is set for an explicit node selection that lands on the same
	// egress IP. Automatic rotation treats that as a failed switch; a manual
	// "use this node" is still a legitimate no-op and should be reported.
	SameIP bool `json:"same_ip,omitempty"`
}

// ClashNodeInfo is one selectable leaf node shown in the settings catalog.
type ClashNodeInfo struct {
	Name    string `json:"name"`
	Type    string `json:"type,omitempty"`
	Region  string `json:"region,omitempty"`
	DelayMS int    `json:"delay_ms,omitempty"`
	Current bool   `json:"current,omitempty"`
}

// ClashNodeCatalog is the "all nodes in this selector" view used by the
// settings page, similar to Clash's own proxy list. It never exposes the
// controller secret; the caller only receives node names and metadata.
type ClashNodeCatalog struct {
	Group         string          `json:"group"`
	Now           string          `json:"now,omitempty"`
	Groups        []string        `json:"groups,omitempty"`
	FallbackGroup string          `json:"fallback_group,omitempty"`
	Nodes         []ClashNodeInfo `json:"nodes"`
}

func (r ClashRotation) Summary() string {
	return fmt.Sprintf("Clash 出口已切换：%s → %s（组 %s，出口 IP %s）", r.From, r.To, r.Group, r.EgressIP)
}

// ClashEgressStatus 是设置页展示的运行时状态（不实时请求 Clash，避免拖慢 GET）。
type ClashEgressStatus struct {
	Configured  bool     `json:"configured"`
	Auto        bool     `json:"auto"`
	Group       string   `json:"group,omitempty"`
	Groups      []string `json:"groups,omitempty"`
	Node        string   `json:"node,omitempty"`
	EgressIP    string   `json:"egress_ip,omitempty"`
	RotatedAt   string   `json:"rotated_at,omitempty"`
	LastError   string   `json:"last_error,omitempty"`
	LastReason  string   `json:"last_reason,omitempty"`
	CooldownSec int      `json:"cooldown_seconds"`
}

type clashEgressState struct {
	mu       sync.Mutex
	group    string
	node     string
	egressIP string
	lastAt   time.Time
	lastErr  string
	reason   string
	rotating bool
}

// clashProbeEgressIP 是变量以便测试替换（真实实现只走代理，没有直连分支）。
var clashProbeEgressIP = probeEgressIP

// ClashEgressConfig reads the persisted Clash controller config.
func (m *Manager) ClashEgressConfig() ClashEgressConfig {
	c := ClashEgressConfig{Cooldown: defaultClashRotateCooldown}
	if m == nil || m.pg == nil {
		return c
	}
	get := func(k, def string) string {
		if v, ok, err := m.pg.GetSetting(k); err == nil && ok {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
		return def
	}
	c.APIURL = strings.TrimRight(get(settingClashAPIURL, ""), "/")
	c.Secret = get(settingClashAPISecret, "")
	c.Group = get(settingClashProxyGroup, "")
	c.Groups = splitProxyCandidates(get(settingClashProxyGroups, ""))
	c.Endpoints = parseClashEndpoints(get(settingClashTaskEndpoints, ""))
	// 显式组池决定任务可分配哪些组；listener 表里的默认组只是回退/手动手动入口，
	// 不能反过来把默认组塞进任务池。只有组池为空时才从 listener 推导。
	if len(c.Groups) == 0 {
		for _, ep := range c.Endpoints {
			if !containsString(c.Groups, ep.Group) {
				c.Groups = append(c.Groups, ep.Group)
			}
		}
	}
	if len(c.Groups) == 0 && c.Group != "" {
		c.Groups = []string{c.Group}
	}
	c.Auto = m.pg.GetBool(settingClashAutoRotate, true)
	if v := get(settingClashRotateCooldown, ""); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			c.Cooldown = time.Duration(n) * time.Second
		}
	}
	if c.Cooldown > 10*time.Minute {
		c.Cooldown = 10 * time.Minute
	}
	return c
}

// ClashAutoRotateEnabled reports whether automatic WAF-driven rotation should run.
func (m *Manager) ClashAutoRotateEnabled() bool {
	c := m.ClashEgressConfig()
	return c.Auto && c.APIURL != ""
}

// ClashTaskBindings 返回任务 → 出口组绑定的只读快照（任务 id 字符串 → 组名）。
// 只读视图；不改变租约，也不暴露 Clash 控制器密钥。
func (m *Manager) ClashTaskBindings() map[string]string {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]string, len(m.clashTaskGroups))
	for task, group := range m.clashTaskGroups {
		out[task] = group
	}
	return out
}

// ClashEgressStatus returns cached last-rotation info for the settings page.
func (m *Manager) ClashEgressStatus() ClashEgressStatus {
	cfg := m.ClashEgressConfig()
	st := ClashEgressStatus{Configured: cfg.APIURL != "", Auto: cfg.Auto, Group: cfg.Group, Groups: cfg.Groups, CooldownSec: int(cfg.Cooldown.Seconds())}
	if m == nil {
		return st
	}
	group := cfg.Group
	if group == "" && len(cfg.Groups) > 0 {
		group = cfg.Groups[0]
	}
	s := m.clashState(group)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.group != "" {
		st.Group = s.group
	}
	st.Node, st.EgressIP, st.LastError, st.LastReason = s.node, s.egressIP, s.lastErr, s.reason
	if !s.lastAt.IsZero() {
		st.RotatedAt = s.lastAt.Format(time.RFC3339)
	}
	return st
}

func (m *Manager) clashState(group string) *clashEgressState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.clashStates == nil {
		m.clashStates = map[string]*clashEgressState{}
	}
	if s := m.clashStates[group]; s != nil {
		return s
	}
	s := &clashEgressState{group: group}
	m.clashStates[group] = s
	return s
}

// taskEgressPool returns the groups that can actually isolate a task: listed in
// the configured pool AND mapped to a non-blocked dedicated listener. Group
// names alone only rotate a shared listener; they must not consume an exclusive
// slot. Empty means there is no strict isolation pool.
func taskEgressPool(cfg ClashEgressConfig) []string {
	if len(cfg.Groups) == 0 {
		return nil
	}
	listeners := map[string]string{}
	for _, ep := range cfg.Endpoints {
		if ep.Group != "" && ep.Proxy != "" && ep.Proxy != blockedProxyURL {
			listeners[ep.Group] = ep.Proxy
		}
	}
	out := make([]string, 0, len(cfg.Groups))
	seen := map[string]bool{}
	for _, g := range cfg.Groups {
		if g == "" || seen[g] || listeners[g] == "" {
			continue
		}
		seen[g] = true
		out = append(out, g)
	}
	return out
}

// TaskEgressCapacity is the number of tasks that can hold an exclusive group.
// Zero means no strict pool is available: no groups, no dedicated listeners, or
// traffic capture is on (the process-wide MITM must see every request and uses
// the global proxy).
func (m *Manager) TaskEgressCapacity() int {
	if m == nil || m.taskEgressIsolationDisabled() {
		return 0
	}
	return len(taskEgressPool(m.ClashEgressConfig()))
}

// taskEgressIsolationDisabled mirrors ProxySnapshotForTask: a live recording
// MITM is process-wide, so per-task listeners cannot be used while it is on.
func (m *Manager) taskEgressIsolationDisabled() bool {
	return m != nil && m.Traffic() != nil && m.TrafficEnabled()
}

// TaskEgressInUse counts running tasks that currently hold a strict-pool group.
// Fallback/default-group tasks do not consume a pool slot.
func (m *Manager) TaskEgressInUse() int {
	if m == nil || m.taskEgressIsolationDisabled() {
		return 0
	}
	pool := taskEgressPool(m.ClashEgressConfig())
	if len(pool) == 0 {
		return 0
	}
	held := make(map[string]bool, len(pool))
	for _, g := range pool {
		held[g] = true
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, g := range m.clashTaskGroups {
		if held[g] {
			n++
		}
	}
	return n
}

// TaskEgressClaim is the result of one admission-time lease attempt. Pooled is
// false when no strict pool exists, so the caller should not queue on capacity.
// Acquired is true only when this call took a free slot and must release it if
// the subsequent admission fails.
type TaskEgressClaim struct {
	Group    string
	Pooled   bool
	Acquired bool
}

// ClaimTaskEgress reserves one exclusive group for a task at admission time.
// Paused, queued and terminal tasks must not hold a lease; their release paths
// clear both the in-memory map and tasks.egress_group.
func (m *Manager) ClaimTaskEgress(taskID string) (TaskEgressClaim, error) {
	if m == nil || taskID == "" || m.taskEgressIsolationDisabled() {
		return TaskEgressClaim{}, nil
	}
	cfg := m.ClashEgressConfig()
	pool := taskEgressPool(cfg)
	if len(pool) == 0 {
		return TaskEgressClaim{}, nil
	}
	out := TaskEgressClaim{Pooled: true}
	defaultGroup := cfg.Group
	if defaultGroup == "" {
		defaultGroup = cfg.Groups[0]
	}

	m.mu.Lock()
	if m.clashTaskGroups == nil {
		m.clashTaskGroups = map[string]string{}
	}
	if g, ok := m.clashTaskGroups[taskID]; ok && g != "" {
		if containsString(pool, g) || g == defaultGroup {
			m.mu.Unlock()
			out.Group = g
			return out, nil
		}
		delete(m.clashTaskGroups, taskID)
	}
	counts := map[string]int{}
	for _, g := range m.clashTaskGroups {
		counts[g]++
	}
	best := ""
	for _, g := range pool {
		if counts[g] == 0 {
			best = g
			break
		}
	}
	if best == "" {
		m.mu.Unlock()
		return out, nil
	}
	m.clashTaskGroups[taskID] = best
	m.mu.Unlock()
	out.Group, out.Acquired = best, true

	if n, err := strconv.ParseInt(taskID, 10, 64); err == nil {
		if err := m.pg.SetTaskEgressGroup(n, best); err != nil {
			m.mu.Lock()
			if m.clashTaskGroups[taskID] == best {
				delete(m.clashTaskGroups, taskID)
			}
			m.mu.Unlock()
			return TaskEgressClaim{Pooled: true}, fmt.Errorf("persist task egress group: %w", err)
		}
	}
	return out, nil
}

// TaskEgressGroup returns the task's stable group. With a strict pool it only
// ever assigns a free exclusive group; when none is free it returns "" so the
// task falls back to the global proxy instead of silently sharing another
// task's exit. Without dedicated listeners, it keeps the legacy least-loaded
// behavior used for rotation-only configurations.
func (m *Manager) TaskEgressGroup(taskID string) string {
	if m == nil {
		return ""
	}
	cfg := m.ClashEgressConfig()
	if len(cfg.Groups) == 0 {
		return cfg.Group
	}
	pool := taskEgressPool(cfg)
	strict := len(pool) > 0 && !m.taskEgressIsolationDisabled()
	defaultGroup := cfg.Group
	if defaultGroup == "" {
		defaultGroup = cfg.Groups[0]
	}

	m.mu.Lock()
	if m.clashTaskGroups == nil {
		m.clashTaskGroups = map[string]string{}
	}
	if g, ok := m.clashTaskGroups[taskID]; ok && g != "" {
		valid := false
		if strict {
			valid = containsString(pool, g) || g == defaultGroup
		} else {
			valid = containsString(cfg.Groups, g) || g == defaultGroup
		}
		if valid {
			m.mu.Unlock()
			return g
		}
		delete(m.clashTaskGroups, taskID)
	}
	best := ""
	if strict {
		counts := map[string]int{}
		for _, g := range m.clashTaskGroups {
			counts[g]++
		}
		for _, g := range pool {
			if counts[g] == 0 {
				best = g
				break
			}
		}
		if best == "" {
			m.mu.Unlock()
			return ""
		}
	} else {
		counts := map[string]int{}
		for _, g := range m.clashTaskGroups {
			counts[g]++
		}
		best = cfg.Groups[0]
		for _, g := range cfg.Groups[1:] {
			if counts[g] < counts[best] {
				best = g
			}
		}
	}
	m.clashTaskGroups[taskID] = best
	m.mu.Unlock()
	m.persistTaskEgressGroup(taskID, best)
	return best
}

// TaskEgressProxy returns the task's dedicated listener URL, or the global
// active proxy when the group has no dedicated listener. This is what makes
// two tasks actually use different exit IPs; group rotation alone only changes
// the Clash selector that a shared listener may or may not be bound to.
func (m *Manager) TaskEgressProxy(taskID string) string {
	if m == nil {
		return ""
	}
	return m.egressProxyForGroup(m.PeekTaskEgressGroup(taskID))
}

// PeekTaskEgressProxy is the read-only listener lookup for a task. It never
// allocates an egress slot; an unassigned task falls back to the global proxy.
func (m *Manager) PeekTaskEgressProxy(taskID string) string {
	if m == nil {
		return ""
	}
	group := m.PeekTaskEgressGroup(taskID)
	if group == "" {
		return ""
	}
	return m.egressProxyForGroup(group)
}

// PeekTaskEgressGroup is the read-only half of TaskEgressGroup. Snapshot probes
// must not allocate/persist a new exclusive slot merely by observing a task.
func (m *Manager) PeekTaskEgressGroup(taskID string) string {
	if m == nil || taskID == "" {
		return ""
	}
	m.mu.Lock()
	g := m.clashTaskGroups[taskID]
	m.mu.Unlock()
	return g
}

// egressProxyForGroup returns the dedicated listener for a group, or the global
// active proxy when no listener is configured for it.
func (m *Manager) egressProxyForGroup(group string) string {
	for _, ep := range m.ClashEgressConfig().Endpoints {
		if ep.Group == group && ep.Proxy != "" {
			return ep.Proxy
		}
	}
	return m.EgressProxy()
}

// ReleaseTaskEgress returns a task's exclusive group. It is called on terminal
// status/delete and from every pause/queue commit, because those states must not
// keep a pool slot while another task could run.
func (m *Manager) ReleaseTaskEgress(taskID string) {
	if m == nil || taskID == "" {
		return
	}
	m.mu.Lock()
	delete(m.clashTaskGroups, taskID)
	m.mu.Unlock()
	if n, err := strconv.ParseInt(taskID, 10, 64); err == nil && m.pg != nil {
		if err := m.pg.SetTaskEgressGroup(n, ""); err != nil {
			log.Printf("[egress] task %s release group: %v", taskID, err)
		}
	}
}

func (m *Manager) persistTaskEgressGroup(taskID, group string) {
	if m == nil || m.pg == nil {
		return
	}
	n, err := strconv.ParseInt(taskID, 10, 64)
	if err != nil {
		return
	}
	if err := m.pg.SetTaskEgressGroup(n, group); err != nil {
		log.Printf("[egress] task %s persist group %q: %v", taskID, group, err)
	}
}

func formatClashEndpoints(eps []ClashEndpoint) string {
	var b strings.Builder
	for _, ep := range eps {
		if ep.Group == "" {
			continue
		}
		b.WriteString(ep.Group)
		if ep.Proxy != "" {
			b.WriteString("=")
			b.WriteString(ep.Proxy)
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

func parseClashEndpoints(raw string) []ClashEndpoint {
	var out []ClashEndpoint
	seen := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		group, proxy := line, ""
		if i := strings.IndexAny(line, "=|"); i >= 0 {
			group, proxy = strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:])
		}
		if group == "" || seen[group] {
			continue
		}
		seen[group] = true
		out = append(out, ClashEndpoint{Group: group, Proxy: proxy})
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// ClashNodeCatalog lists safe leaf nodes in the requested (or default) selector.
// It is read-only and never touches the proxy pool's active state.
func (m *Manager) ClashNodeCatalog(ctx context.Context, group string) (*ClashNodeCatalog, error) {
	cfg := m.ClashEgressConfig()
	if cfg.APIURL == "" {
		return nil, fmt.Errorf("未配置 Clash 外部控制器（设置 → 网络与代理 → Clash 出口切换）")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	client := clashClient{apiURL: cfg.APIURL, secret: cfg.Secret}
	proxies, err := client.proxies(ctx)
	if err != nil {
		return nil, err
	}
	want := strings.TrimSpace(group)
	if want == "" {
		want = m.defaultEgressGroup()
	}
	groupName, groupEntry, err := clashPickSelector(proxies, want)
	if err != nil {
		return nil, err
	}
	cat := &ClashNodeCatalog{Group: groupName, Now: groupEntry.Now, Groups: clashSelectorList(proxies), FallbackGroup: m.defaultEgressGroup()}
	if !containsString(cat.Groups, groupName) {
		cat.Groups = append(cat.Groups, groupName)
		sort.Strings(cat.Groups)
	}
	for _, name := range groupEntry.All {
		if !clashNodeSafe(name, proxies, 0) {
			continue
		}
		p, ok := proxies[name]
		if !ok || clashGroupType(p.Type) {
			continue
		}
		node := ClashNodeInfo{Name: name, Type: p.Type, Region: clashNodeRegion(name), Current: name == groupEntry.Now}
		if len(p.History) > 0 {
			node.DelayMS = p.History[len(p.History)-1].Delay
		}
		cat.Nodes = append(cat.Nodes, node)
	}
	return cat, nil
}

// SelectEgressNode switches a selector to the exact requested leaf node and
// verifies the egress IP through that group's proxy. Unlike automatic rotation,
// selecting a node whose IP is unchanged is allowed (SameIP=true): the operator
// asked for that node, not necessarily a different IP. DIRECT/REJECT and nested
// group names are always rejected, and a failed probe restores the previous node.
func (m *Manager) SelectEgressNode(ctx context.Context, group, node, reason string) (ClashRotation, error) {
	var out ClashRotation
	node = strings.TrimSpace(node)
	if node == "" {
		return out, fmt.Errorf("node 不能为空")
	}
	cfg := m.ClashEgressConfig()
	if cfg.APIURL == "" {
		return out, fmt.Errorf("未配置 Clash 外部控制器（设置 → 网络与代理 → Clash 出口切换）")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	client := clashClient{apiURL: cfg.APIURL, secret: cfg.Secret}
	proxies, err := client.proxies(ctx)
	if err != nil {
		return out, err
	}
	want := strings.TrimSpace(group)
	if want == "" {
		want = m.defaultEgressGroup()
	}
	groupName, groupEntry, err := clashPickSelector(proxies, want)
	if err != nil {
		return out, err
	}
	if !containsString(groupEntry.All, node) {
		return out, fmt.Errorf("节点 %q 不在 Clash 组 %q 的候选列表中", node, groupName)
	}
	if !clashNodeSafe(node, proxies, 0) {
		return out, fmt.Errorf("节点 %q 是 DIRECT/REJECT 或嵌套组，拒绝作为指定出口", node)
	}
	if p, ok := proxies[node]; !ok || clashGroupType(p.Type) {
		return out, fmt.Errorf("节点 %q 不是可单独选择的叶子节点", node)
	}
	proxyURL := m.egressProxyForGroup(groupName)
	if proxyURL == "" || proxyURL == blockedProxyURL {
		return out, fmt.Errorf("出口代理未配置或已阻断：无法验证新出口 IP，拒绝切换（绝不直连）")
	}
	s := m.clashState(groupName)
	s.mu.Lock()
	if s.rotating {
		s.mu.Unlock()
		return out, fmt.Errorf("已有一次出口切换正在进行")
	}
	s.rotating = true
	cachedGroup, cachedIP := s.group, s.egressIP
	s.mu.Unlock()
	success := false
	original := groupEntry.Now
	defer func() {
		s.mu.Lock()
		s.rotating = false
		if success {
			s.group, s.node, s.egressIP = groupName, out.To, out.EgressIP
			s.lastAt = time.Now()
			s.lastErr = ""
			s.reason = strings.TrimSpace(reason)
		}
		s.mu.Unlock()
		if !success && clashNodeSafe(original, proxies, 0) && original != "" && original != node {
			_ = client.selectNode(ctx, groupName, original)
		}
	}()

	out = ClashRotation{Group: groupName, From: original, To: node}
	if original == node {
		ip, err := clashProbeEgressIP(ctx, proxyURL, m.EgressIPURL(), 8*time.Second)
		if err != nil {
			return out, fmt.Errorf("节点 %q 已是当前节点，但出口 IP 检测失败：%w", node, err)
		}
		if isLocalEgressIP(ip) {
			return out, fmt.Errorf("节点 %q 的出口 IP %s 与本机网卡地址相同（疑似未走代理），拒绝采用", node, ip)
		}
		if cachedGroup == groupName && cachedIP != "" && cachedIP == ip {
			out.SameIP = true
		}
		out.EgressIP = ip
		success = true
		return out, nil
	}
	if err := client.selectNode(ctx, groupName, node); err != nil {
		return out, err
	}
	now, err := client.groupNow(ctx, groupName)
	if err != nil {
		return out, err
	}
	if now != node {
		return out, fmt.Errorf("Clash 未接受节点 %q（当前仍是 %q）", node, now)
	}
	ip, err := clashProbeEgressIP(ctx, proxyURL, m.EgressIPURL(), 8*time.Second)
	if err != nil {
		return out, fmt.Errorf("节点 %q 已选中但出口 IP 检测失败：%w", node, err)
	}
	select {
	case <-time.After(400 * time.Millisecond):
	case <-ctx.Done():
		return out, ctx.Err()
	}
	if ip2, err2 := clashProbeEgressIP(ctx, proxyURL, m.EgressIPURL(), 8*time.Second); err2 == nil {
		ip = ip2
	}
	if isLocalEgressIP(ip) {
		return out, fmt.Errorf("节点 %q 的出口 IP %s 与本机网卡地址相同（疑似未走代理），拒绝采用", node, ip)
	}
	if cachedGroup == groupName && cachedIP != "" && cachedIP == ip {
		out.SameIP = true
	}
	out.EgressIP = ip
	success = true
	log.Printf("[clash] 指定节点切换：%s → %s（组 %s，出口 IP %s%s）；原因：%s",
		out.From, out.To, out.Group, out.EgressIP, map[bool]string{true: "，IP 未变化"}[out.SameIP], clipRunes(strings.TrimSpace(reason), 120))
	return out, nil
}

func clashSelectorList(proxies map[string]clashProxyEntry) []string {
	names := make([]string, 0, 8)
	for name, p := range proxies {
		if strings.EqualFold(p.Type, "Selector") && len(p.All) > 1 {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// ClashNodeCatalogForTask lists only the groups a task may switch: its bound
// selector group and the default fallback group. This prevents a worker from
// moving another task's exclusive group.
func (m *Manager) ClashNodeCatalogForTask(ctx context.Context, taskID, group string) (*ClashNodeCatalog, error) {
	taskGroup := m.PeekTaskEgressGroup(taskID)
	defaultGroup := m.defaultEgressGroup()
	if taskGroup == "" {
		taskGroup = defaultGroup
	}
	want := strings.TrimSpace(group)
	if want == "" {
		want = taskGroup
	}
	if want != taskGroup && want != defaultGroup {
		return nil, fmt.Errorf("组 %q 不属于当前任务出口（可用：%s / %s）", want, taskGroup, defaultGroup)
	}
	cat, err := m.ClashNodeCatalog(ctx, want)
	if err != nil {
		return nil, err
	}
	allowed := []string{}
	for _, g := range []string{taskGroup, defaultGroup} {
		if g != "" && !containsString(allowed, g) {
			allowed = append(allowed, g)
		}
	}
	cat.Groups = allowed
	cat.FallbackGroup = defaultGroup
	return cat, nil
}

// SelectEgressNodeForTask selects an exact node from the task's bound group or
// the default fallback group. If no group is supplied it tries the task group
// first, then the default group by node name; selecting a default node assigns
// the task to that fallback group (same behavior as RotateEgressForTask).
func (m *Manager) SelectEgressNodeForTask(ctx context.Context, taskID, group, node, reason string) (ClashRotation, error) {
	taskGroup := m.PeekTaskEgressGroup(taskID)
	defaultGroup := m.defaultEgressGroup()
	if taskGroup == "" {
		taskGroup = defaultGroup
	}
	want := strings.TrimSpace(group)
	if want != "" && want != taskGroup && want != defaultGroup {
		return ClashRotation{}, fmt.Errorf("组 %q 不属于当前任务出口（可用：%s / %s）", want, taskGroup, defaultGroup)
	}
	if want == "" {
		cat, err := m.ClashNodeCatalog(ctx, taskGroup)
		if err != nil {
			return ClashRotation{}, err
		}
		if !clashCatalogHasNode(cat, node) {
			if defaultGroup == "" || defaultGroup == taskGroup {
				return ClashRotation{}, fmt.Errorf("节点 %q 不在当前任务出口组 %q 中", node, taskGroup)
			}
			cat, err = m.ClashNodeCatalog(ctx, defaultGroup)
			if err != nil {
				return ClashRotation{}, err
			}
			if !clashCatalogHasNode(cat, node) {
				return ClashRotation{}, fmt.Errorf("节点 %q 不在任务组或默认回退组中", node)
			}
			want = defaultGroup
		} else {
			want = taskGroup
		}
	}
	res, err := m.SelectEgressNode(ctx, want, node, reason)
	if err != nil {
		return res, err
	}
	if want == defaultGroup && taskGroup != defaultGroup {
		m.assignTaskEgressGroup(taskID, defaultGroup)
	}
	return res, nil
}

func clashCatalogHasNode(cat *ClashNodeCatalog, node string) bool {
	if cat == nil {
		return false
	}
	for _, n := range cat.Nodes {
		if n.Name == node {
			return true
		}
	}
	return false
}

// RotateEgress rotates the default/fallback group. The settings-page manual
// button uses it; task traffic uses RotateEgressForTask so one task cannot move
// another task's exit IP.
func (m *Manager) RotateEgress(ctx context.Context, reason string) (ClashRotation, error) {
	group := m.defaultEgressGroup()
	res, _, err := m.rotateEgressGroup(ctx, group, m.egressProxyForGroup(group), reason, nil)
	return res, err
}

// DefaultEgressGroup is the all-nodes fallback group (not necessarily in the
// task group pool).
func (m *Manager) DefaultEgressGroup() string { return m.defaultEgressGroup() }

func (m *Manager) defaultEgressGroup() string {
	cfg := m.ClashEgressConfig()
	if cfg.Group != "" {
		return cfg.Group
	}
	if len(cfg.Groups) > 0 {
		return cfg.Groups[0]
	}
	return ""
}

// RotateEgressForTask rotates only the Selector group assigned to this task.
// If the task group is exhausted, it falls back to the default all-nodes group
// while avoiding regions already attempted in the task group.
func (m *Manager) RotateEgressForTask(ctx context.Context, taskID, reason string) (ClashRotation, error) {
	group := m.PeekTaskEgressGroup(taskID)
	if group == "" {
		group = m.defaultEgressGroup()
	}
	res, tried, err := m.rotateEgressGroup(ctx, group, m.egressProxyForGroup(group), reason, nil)
	if err == nil || !errors.Is(err, errClashGroupExhausted) {
		return res, err
	}
	fallback := m.defaultEgressGroup()
	if fallback == "" || fallback == group {
		return res, err
	}
	fres, _, ferr := m.rotateEgressGroup(ctx, fallback,
		m.egressProxyForGroup(fallback),
		reason+"（原组不可用，回退默认组）", tried)
	if ferr != nil {
		return fres, fmt.Errorf("%v；默认组回退失败：%w", err, ferr)
	}
	m.assignTaskEgressGroup(taskID, fallback)
	return fres, nil
}

// assignTaskEgressGroup pins a task to a group (including the default fallback
// group, which may not be in the task pool).
func (m *Manager) assignTaskEgressGroup(taskID, group string) {
	if taskID == "" || group == "" {
		return
	}
	m.mu.Lock()
	if m.clashTaskGroups == nil {
		m.clashTaskGroups = map[string]string{}
	}
	m.clashTaskGroups[taskID] = group
	m.mu.Unlock()
	m.persistTaskEgressGroup(taskID, group)
}

func (m *Manager) rotateEgressGroup(ctx context.Context, group, proxyURL, reason string, avoidRegions map[string]bool) (ClashRotation, map[string]bool, error) {
	var out ClashRotation
	cfg := m.ClashEgressConfig()
	if cfg.APIURL == "" {
		return out, nil, fmt.Errorf("未配置 Clash 外部控制器（设置 → 网络与代理 → Clash 出口切换）")
	}
	if strings.TrimSpace(group) == "" {
		return out, nil, fmt.Errorf("未配置任务出口 Selector 组（设置 → 网络与代理 → 任务出口组池）")
	}
	if proxyURL == "" || proxyURL == blockedProxyURL {
		return out, nil, fmt.Errorf("出口代理未配置或已阻断：无法验证新出口 IP，拒绝切换（绝不直连）")
	}
	s := m.clashState(group)
	s.mu.Lock()
	if s.rotating {
		s.mu.Unlock()
		return out, nil, fmt.Errorf("已有一次出口切换正在进行")
	}
	if cfg.Cooldown > 0 && !s.lastAt.IsZero() {
		if remain := cfg.Cooldown - time.Since(s.lastAt); remain > 0 {
			s.mu.Unlock()
			return out, nil, fmt.Errorf("出口刚切换过，请 %.0f 秒后再试", remain.Seconds()+0.5)
		}
	}
	s.rotating = true
	cachedGroup, cachedIP := s.group, s.egressIP
	s.mu.Unlock()
	success := false
	defer func() {
		s.mu.Lock()
		s.rotating = false
		if success {
			s.group, s.node, s.egressIP = out.Group, out.To, out.EgressIP
			s.lastAt = time.Now()
			s.lastErr = ""
			s.reason = strings.TrimSpace(reason)
		}
		s.mu.Unlock()
	}()

	// 上限 45 秒，但派生自调用方的 ctx：进程/任务停掉时不该再继续切出口。
	// 此前是 context.Background()，关停之后最多还会跑 45 秒并改写设置与出口。
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, clashRotateTimeout)
	defer cancel()
	client := clashClient{apiURL: cfg.APIURL, secret: cfg.Secret}
	proxies, err := client.proxies(ctx)
	if err != nil {
		s.setErr(err)
		return out, nil, err
	}
	groupName, groupEntry, err := clashPickSelector(proxies, group)
	if err != nil {
		s.setErr(err)
		return out, nil, err
	}
	out.Group, out.From = groupName, groupEntry.Now
	lastIP := ""
	if cachedGroup == groupName {
		// 同一组内比较旧出口 IP：即使 Clash 侧节点被别人改过，也要保证这次切换
		// 真的换了出口——否则“切成功但 IP 没变”就是假切换。
		lastIP = cachedIP
	}
	if !clashNodeSafe(groupEntry.Now, proxies, 0) {
		// 当前节点是 DIRECT/REJECT：先不要探测（那会把真实 IP 发给出口检测服务），
		// 直接换到一个安全节点，再验证新出口。
		lastIP = ""
	}
	plans := clashRegionPlans(groupEntry, proxies, avoidRegions)
	if len(plans) == 0 {
		err = fmt.Errorf("%w：代理组 %q 没有可用的非 DIRECT 节点（现有：%s）", errClashGroupExhausted, groupName, strings.Join(groupEntry.All, ", "))
		s.setErr(err)
		return out, nil, err
	}
	tried := map[string]bool{}
	var lastErr error
	for _, plan := range plans {
		tried[plan.Region] = true
		for _, node := range plan.Nodes { // 每个区域最多 clashRegionAttempts 个
			if err := client.selectNode(ctx, groupName, node); err != nil {
				lastErr = err
				continue
			}
			now, err := client.groupNow(ctx, groupName)
			if err != nil || now != node {
				if err == nil {
					err = fmt.Errorf("Clash 未接受节点 %q（当前仍是 %q）", node, now)
				}
				lastErr = err
				continue
			}
			ip, err := clashProbeEgressIP(ctx, proxyURL, m.EgressIPURL(), 8*time.Second)
			if err != nil {
				lastErr = fmt.Errorf("节点 %q 已选中但出口 IP 检测失败：%w", node, err)
				continue
			}
			// Clash 切换节点后已有连接/新连接可能短暂走旧节点；稍等再查一次，用稳定后的
			// 出口 IP 作为结果（第一次查询只用来确认链路通）。
			select {
			case <-time.After(400 * time.Millisecond):
			case <-ctx.Done():
				lastErr = ctx.Err()
				continue
			}
			if ip2, err2 := clashProbeEgressIP(ctx, proxyURL, m.EgressIPURL(), 8*time.Second); err2 == nil {
				ip = ip2
			}
			if isLocalEgressIP(ip) {
				lastErr = fmt.Errorf("节点 %q 的出口 IP %s 与本机网卡地址相同（疑似未走代理），拒绝采用", node, ip)
				continue
			}
			if lastIP != "" && ip == lastIP {
				lastErr = fmt.Errorf("节点 %q 的出口 IP 仍为 %s（未变化），继续尝试下一个", node, ip)
				continue
			}
			out.To, out.EgressIP = node, ip
			success = true
			log.Printf("[clash] %s；原因：%s", out.Summary(), clipRunes(strings.TrimSpace(reason), 120))
			return out, tried, nil
		}
	}
	// 全部区域/节点失败：尽力恢复原节点（仅当它是安全节点时），保持原来的出口。
	if clashNodeSafe(groupEntry.Now, proxies, 0) && groupEntry.Now != "" {
		_ = client.selectNode(ctx, groupName, groupEntry.Now)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可切换的安全节点")
	}
	err = fmt.Errorf("%w：%v", errClashGroupExhausted, lastErr)
	s.setErr(err)
	return out, tried, err
}

func (s *clashEgressState) setErr(err error) {
	if s == nil || err == nil {
		return
	}
	s.mu.Lock()
	s.lastErr = err.Error()
	s.mu.Unlock()
}

// isLocalEgressIP reports whether ip equals one of this host's interface addresses.
func isLocalEgressIP(raw string) bool {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return true // 解析不了就不采信
	}
	for _, local := range localInterfaceIPs() {
		if local.Equal(ip) {
			return true
		}
	}
	return false
}

// --- Clash external-controller client ---

type clashClient struct {
	apiURL string
	secret string
}

type clashProxyEntry struct {
	Type    string   `json:"type"`
	Now     string   `json:"now"`
	All     []string `json:"all"`
	History []struct {
		Delay int `json:"delay"`
	} `json:"history"`
}

type clashProxiesResp struct {
	Proxies map[string]clashProxyEntry `json:"proxies"`
}

func (c clashClient) do(ctx context.Context, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.apiURL, "/")+path, rdr)
	if err != nil {
		return fmt.Errorf("Clash 控制器地址无效：%w", err)
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true} // 控制器通常在本机/局域网，绝不走目标代理
	cl := &http.Client{Transport: tr, Timeout: 15 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		return fmt.Errorf("连接 Clash 控制器失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len([]rune(msg)) > 160 {
			msg = string([]rune(msg)[:160]) + "…"
		}
		return fmt.Errorf("Clash 控制器 HTTP %d：%s", resp.StatusCode, msg)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("Clash 控制器返回无法解析：%w", err)
		}
	}
	return nil
}

func (c clashClient) proxies(ctx context.Context) (map[string]clashProxyEntry, error) {
	var out clashProxiesResp
	if err := c.do(ctx, http.MethodGet, "/proxies", nil, &out); err != nil {
		return nil, err
	}
	return out.Proxies, nil
}

func (c clashClient) selectNode(ctx context.Context, group, node string) error {
	path := "/proxies/" + url.PathEscape(group)
	return c.do(ctx, http.MethodPut, path, map[string]string{"name": node}, nil)
}

func (c clashClient) groupNow(ctx context.Context, group string) (string, error) {
	proxies, err := c.proxies(ctx)
	if err != nil {
		return "", err
	}
	p, ok := proxies[group]
	if !ok {
		return "", fmt.Errorf("Clash 代理组 %q 不存在", group)
	}
	return p.Now, nil
}

// clashPickSelector selects the configured group (or the first deterministic
// Selector with more than one node when unset).
func clashPickSelector(proxies map[string]clashProxyEntry, want string) (string, clashProxyEntry, error) {
	if want != "" {
		p, ok := proxies[want]
		if !ok {
			return want, clashProxyEntry{}, fmt.Errorf("Clash 代理组 %q 不存在（可用 Selector：%s）", want, clashSelectorNames(proxies))
		}
		if !strings.EqualFold(p.Type, "Selector") {
			return want, clashProxyEntry{}, fmt.Errorf("Clash 组 %q 类型是 %s，不是 Selector：无法手动切换", want, p.Type)
		}
		return want, p, nil
	}
	names := strings.Split(clashSelectorNames(proxies), ", ")
	if len(names) == 0 || names[0] == "" {
		return "", clashProxyEntry{}, fmt.Errorf("Clash 里没有可用的 Selector 组，请在设置页指定组名")
	}
	p := proxies[names[0]]
	return names[0], p, nil
}

func clashSelectorNames(proxies map[string]clashProxyEntry) string {
	var names []string
	for name, p := range proxies {
		if strings.EqualFold(p.Type, "Selector") && len(p.All) > 1 {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// clashCandidateNodes returns safe, non-current **leaf** nodes ordered by observed
// delay. Nested groups are skipped: selecting a group name hands control back to
// Clash (url-test/fallback inside it), and the egress IP may not change at all —
// the caller must be able to name and verify the exact exit node.
func clashCandidateNodes(group clashProxyEntry, proxies map[string]clashProxyEntry) []string {
	delay := map[string]int{}
	if p, ok := proxies[group.Now]; ok && len(p.History) > 0 {
		delay[group.Now] = p.History[len(p.History)-1].Delay
	}
	type cand struct {
		name  string
		delay int
	}
	var out []cand
	for _, name := range group.All {
		if !clashNodeSafe(name, proxies, 0) {
			continue
		}
		if p, ok := proxies[name]; ok && clashGroupType(p.Type) {
			continue // 嵌套组不作为切换目标：出口由组内策略决定，无法保证换 IP
		}
		d := 1 << 30
		if p, ok := proxies[name]; ok && len(p.History) > 0 && p.History[len(p.History)-1].Delay > 0 {
			d = p.History[len(p.History)-1].Delay
		}
		out = append(out, cand{name, d})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].delay != out[j].delay {
			return out[i].delay < out[j].delay
		}
		return out[i].name < out[j].name
	})
	nodes := make([]string, 0, len(out))
	for _, c := range out {
		nodes = append(nodes, c.name)
	}
	return nodes
}

// clashNodeSafe rejects built-in DIRECT/REJECT leaves and resolves nested groups
// recursively. Unknown names are rejected (safer than guessing what they are).
func clashNodeSafe(name string, proxies map[string]clashProxyEntry, depth int) bool {
	if clashBlockedName(name) || depth > 4 {
		return false
	}
	p, ok := proxies[name]
	if !ok {
		return false
	}
	if clashGroupType(p.Type) {
		return p.Now != "" && clashNodeSafe(p.Now, proxies, depth+1)
	}
	return true
}

// clashNodeRegion maps a node name to a coarse region used for rotation. The
// first three attempts stay inside one region; after that the next region is
// tried, so a WAF cannot force a whole region to be burned before we diversify.
var clashRegionFlags = []struct{ prefix, region string }{
	{"🇭🇰", "香港"}, {"🇹🇼", "台湾"}, {"🇯🇵", "日本"}, {"🇸🇬", "新加坡"},
	{"🇰🇷", "韩国"}, {"🇬🇧", "英国"}, {"🇩🇪", "德国"}, {"🇺🇸", "美国"},
	{"🇧🇷", "巴西"}, {"🇹🇷", "土耳其"}, {"🇮🇳", "印度"}, {"🇲🇾", "马来西亚"},
	{"🇹🇭", "泰国"}, {"🇵🇭", "菲律宾"},
}

func clashNodeRegion(name string) string {
	// 很多订阅用英文国家名 + 国旗 emoji（例如 “🇨🇳 Taiwan 01”），而不是中文
	// “台湾”。此前只识别 🇹🇼/中文，整组英文节点都会落进“其他”桶，区域轮换
	// 永远只在一个桶里取前 3 个节点——表现为“在台湾节点之间循环”。
	// 先识别国家名，再用国旗前缀兜底；未知国家按国旗分桶，避免全部塞进“其他”。
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "taiwan") || strings.Contains(name, "台湾"):
		return "台湾"
	case strings.Contains(lower, "hong kong") || strings.Contains(name, "香港"):
		return "香港"
	case strings.Contains(lower, "japan") || strings.Contains(name, "日本"):
		return "日本"
	case strings.Contains(lower, "singapore") || strings.Contains(name, "新加坡"):
		return "新加坡"
	case strings.Contains(lower, "korea") || strings.Contains(lower, "seoul") || strings.Contains(name, "韩国"):
		return "韩国"
	case strings.Contains(lower, "united kingdom") || strings.Contains(lower, "london") || strings.Contains(name, "英国"):
		return "英国"
	case strings.Contains(lower, "germany") || strings.Contains(lower, "frankfurt") || strings.Contains(name, "德国"):
		return "德国"
	case strings.Contains(lower, "united states") || strings.Contains(lower, " usa ") || strings.HasPrefix(lower, "usa ") || strings.Contains(name, "美国"):
		return "美国"
	case strings.Contains(lower, "ukraine") || strings.Contains(name, "乌克兰"):
		return "乌克兰"
	}
	for _, f := range clashRegionFlags {
		if strings.HasPrefix(name, f.prefix) {
			return f.region
		}
	}
	if flag := clashLeadingFlag(name); flag != "" {
		return flag
	}
	return "其他"
}

// clashLeadingFlag returns the two regional-indicator runes at the start of a
// node name. Unknown countries still get a stable per-country bucket.
func clashLeadingFlag(name string) string {
	runes := []rune(strings.TrimSpace(name))
	if len(runes) < 2 {
		return ""
	}
	const first, last = 0x1F1E6, 0x1F1FF
	if runes[0] < first || runes[0] > last || runes[1] < first || runes[1] > last {
		return ""
	}
	return string(runes[:2])
}

type clashRegionPlan struct {
	Region string
	Nodes  []string
}

// clashRegionPlans orders safe leaf nodes by region (starting at the current
// node's region), caps each region at clashRegionAttempts nodes, and skips
// avoidRegions. This is the core "don't burn one region" rule.
func clashRegionPlans(group clashProxyEntry, proxies map[string]clashProxyEntry, avoid map[string]bool) []clashRegionPlan {
	buckets := map[string][]string{}
	var order []string
	for _, name := range group.All {
		if !clashNodeSafe(name, proxies, 0) {
			continue
		}
		if p, ok := proxies[name]; ok && clashGroupType(p.Type) {
			continue
		}
		region := clashNodeRegion(name)
		if avoid != nil && avoid[region] {
			continue
		}
		if _, ok := buckets[region]; !ok {
			order = append(order, region)
		}
		buckets[region] = append(buckets[region], name)
	}
	// Start at the current node's region so a rotation changes something, then
	// continue with the remaining regions in group order.
	current := clashNodeRegion(group.Now)
	if i := indexString(order, current); i > 0 {
		order = append(order[i:], order[:i]...)
	}
	out := make([]clashRegionPlan, 0, len(order))
	for _, region := range order {
		nodes := rotateCandidatesAfter(buckets[region], group.Now)
		filtered := nodes[:0]
		for _, name := range nodes {
			if name != group.Now {
				filtered = append(filtered, name)
			}
		}
		nodes = filtered
		if len(nodes) > clashRegionAttempts {
			nodes = nodes[:clashRegionAttempts]
		}
		if len(nodes) > 0 {
			out = append(out, clashRegionPlan{Region: region, Nodes: nodes})
		}
	}
	return out
}

func indexString(list []string, want string) int {
	for i, v := range list {
		if v == want {
			return i
		}
	}
	return -1
}

// rotateCandidatesAfter 把候选列表旋转到 after 之后（after 不在列表里则原样返回）。
func rotateCandidatesAfter(candidates []string, after string) []string {
	if len(candidates) < 2 {
		return candidates
	}
	idx := -1
	for i, name := range candidates {
		if name == after {
			idx = i
			break
		}
	}
	if idx < 0 {
		return candidates
	}
	out := make([]string, 0, len(candidates))
	out = append(out, candidates[idx+1:]...)
	out = append(out, candidates[:idx+1]...)
	return out
}

func clashGroupType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "selector", "urltest", "fallback", "loadbalance", "relay":
		return true
	}
	return false
}

func clashBlockedName(name string) bool {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE":
		return true
	}
	return false
}

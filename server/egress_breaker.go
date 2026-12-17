package server

import (
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

// 「目标连续不可达」任务级熔断：目标把所有出口都封死（或当前没有可用出口）时，
// 全部请求在连接阶段失败、窗口内没有任何成功请求，继续派发/重试只会空烧 token。
// 这里按任务统计联网工具调用：失败 ≥5 写系统 error 活动预警；失败 ≥10、跨度 ≥5
// 分钟（或单次结果批量 ≥10）且窗口内无成功请求 → 暂停任务并交给退避恢复。
//
// 与现有 WAF/不可达自动切换 Clash 协同：触发切换时暂缓/清空熔断窗口，避免刚切
// 出口就被误暂停；切换失败或未启用自动切换时才进入暂停判定。
// 只统计连接阶段失败（超时/DNS/无路由/TLS 超时/网关 502/504）；目标返回 4xx/5xx、
// connection refused（端口扫描常见）不算——那说明出口/目标是通的。
const (
	egressBreakerWindow     = 15 * time.Minute
	egressBreakerWarnAt     = 5
	egressBreakerPauseAt    = 10
	egressBreakerPauseSpan  = 5 * time.Minute
	egressBreakerWarnEvery  = 15 * time.Minute
	egressBreakerToolCap    = 256
	egressBreakerTaskCap    = 512
	egressBreakerInputCap   = 4 << 10
	egressBreakerMaxUnits   = 32
	egressBreakerRotateHold = 2 * time.Minute
	egressUnreachableReason = "目标连续不可达，自动暂停"
)

// egressBreakerNetTools 是名字本身即触目标的工具（调用成功=出口可用）。
var egressBreakerNetTools = map[string]bool{
	"WebFetch": true, "http_request": true, "http_probe": true,
	"session_login": true, "auth_request": true, "diff_responses": true,
	"api_contract": true, "js_audit": true, "miniapp_audit": true,
	"api_fuzz": true, "validate_finding": true, "validate_oob": true,
	"authz_matrix": true, "jwt_probe": true, "cors_probe": true,
	"graphql_probe": true, "upload_probe": true, "webshell_exec": true,
	"webshell_deploy": true, "lateral_move": true, "oob_poll": true,
	"oob_register": true, "cve_exploit": true, "foothold_exec": true,
	"loot_exec": true, "tunnel_open": true,
}

var egressBreakerShellMarkers = []string{
	"curl", "wget", "http://", "https://", "nmap", "masscan", "nuclei", "ffuf",
	"gobuster", "dirsearch", "httpx", "sqlmap", "hydra", "netcat", "nc ",
	"telnet", "ssh ", "dig ", "nslookup", "ping ", "openssl s_client",
}

var egressBreakerConnectMarkers = []string{
	"connection timed out", "connect timeout", "connect: connection timed out",
	"i/o timeout", "tls handshake timeout", "no route to host", "network is unreachable",
	"host is unreachable", "destination unreachable", "temporary failure in name resolution",
	"could not resolve host", "name or service not known", "operation timed out",
	"curl: (28)", "curl: (35)", "curl: (52)", "curl: (56)",
	"502 bad gateway", "504 gateway timeout",
}

var (
	egressBreakerDialRE = regexp.MustCompile(`(?i)dial tcp (\[[^\]]+\]|[a-z0-9._-]+):`)
	egressBreakerConnRE = regexp.MustCompile(`(?i)connect to ([a-z0-9._-]+)(?::|\s+port)`)
	egressBreakerURLRE  = regexp.MustCompile(`(?i)https?://([^/:?#\s]+)`)
)

type egressBreakerState struct {
	toolInputs  map[string]string
	fails       []time.Time
	hosts       map[string]int
	firstFail   time.Time
	lastSuccess time.Time
	warnedAt    time.Time
	paused      bool
	holdUntil   time.Time
}

type egressBreaker struct {
	mu    sync.Mutex
	tasks map[string]*egressBreakerState
	now   func() time.Time
}

func newEgressBreaker() *egressBreaker {
	return &egressBreaker{tasks: map[string]*egressBreakerState{}, now: time.Now}
}

func (b *egressBreaker) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// observe consumes one activity: tool_use records input for pairing; tool_result
// decides success/failure. Returns a warning activity and whether to pause.
func (b *egressBreaker) observe(taskID string, a db.Activity) (warn *db.Activity, pause bool) {
	if b == nil || taskID == "" {
		return nil, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	st := b.tasks[taskID]
	if st == nil {
		if len(b.tasks) >= egressBreakerTaskCap {
			for k := range b.tasks {
				delete(b.tasks, k)
				break
			}
		}
		st = &egressBreakerState{toolInputs: map[string]string{}, hosts: map[string]int{}}
		b.tasks[taskID] = st
	}
	switch a.Kind {
	case "tool_use":
		if a.ToolUseID == "" {
			return nil, false
		}
		in := a.Detail
		if len(in) > egressBreakerInputCap {
			in = in[:egressBreakerInputCap]
		}
		if len(st.toolInputs) >= egressBreakerToolCap {
			for k := range st.toolInputs {
				delete(st.toolInputs, k)
				break
			}
		}
		st.toolInputs[a.ToolUseID] = in
		return nil, false
	case "tool_result":
	default:
		return nil, false
	}
	input := st.toolInputs[a.ToolUseID]
	delete(st.toolInputs, a.ToolUseID)
	if !egressBreakerIsTool(a.Tool, input) {
		return nil, false
	}
	if now.Before(st.holdUntil) {
		return nil, false // 刚触发/正在切换出口，给切换一个观察窗口
	}
	detail := a.Detail
	if strings.TrimSpace(detail) == "" {
		detail = a.Summary
	}
	if !egressBreakerLooksLikeConnectFailure(detail) {
		// 4xx/5xx、refused、正常输出都说明出口/目标链路是通的：重置失败窗口。
		// 不因 IsError 保留旧失败：端口扫描大量 refused 不能把任务推向暂停。
		st.lastSuccess = now
		st.fails = st.fails[:0]
		st.hosts = map[string]int{}
		st.firstFail = time.Time{}
		st.warnedAt = time.Time{}
		st.paused = false
		return nil, false
	}
	units := egressBreakerConnectFailureUnits(detail)
	cut := now.Add(-egressBreakerWindow)
	kept := st.fails[:0]
	for _, ts := range st.fails {
		if ts.After(cut) {
			kept = append(kept, ts)
		}
	}
	st.fails = kept
	for i := 0; i < units; i++ {
		st.fails = append(st.fails, now)
	}
	if st.firstFail.IsZero() {
		st.firstFail = now
	}
	if host := egressBreakerHost(detail, input); host != "" {
		st.hosts[host]++
	} else {
		st.hosts["未知主机"]++
	}
	n := len(st.fails)
	if n >= egressBreakerWarnAt && (st.warnedAt.IsZero() || now.Sub(st.warnedAt) >= egressBreakerWarnEvery) {
		st.warnedAt = now
		w := db.Activity{Worker: "system", Kind: "error", IsError: true,
			Summary: fmt.Sprintf("目标连续不可达：近 %d 分钟连接失败 %d 次（%s），没有任何成功请求。可先处理范围内其它资产；若持续无成功请求，达到 %d 次将暂停任务，并按 5/15/30/60/120 分钟退避自动重试。",
				int(egressBreakerWindow.Minutes()), n, egressBreakerTopHosts(st.hosts, 3), egressBreakerPauseAt)}
		warn = &w
	}
	span := now.Sub(st.firstFail)
	noRecentSuccess := st.lastSuccess.IsZero() || now.Sub(st.lastSuccess) >= egressBreakerWindow
	bulk := units >= egressBreakerPauseAt
	if !st.paused && n >= egressBreakerPauseAt && (span >= egressBreakerPauseSpan || bulk) && noRecentSuccess {
		st.paused = true
		pause = true
	}
	return warn, pause
}

// hold pauses failure accumulation for a short window after an egress rotation
// is triggered, so the breaker does not pause the task while the new exit is
// being tried. Existing failure counts are cleared (a fresh exit gets a fresh
// observation window).
func (b *egressBreaker) hold(taskID string, d time.Duration) {
	if b == nil || taskID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.tasks[taskID]
	if st == nil {
		st = &egressBreakerState{toolInputs: map[string]string{}, hosts: map[string]int{}}
		b.tasks[taskID] = st
	}
	st.fails = st.fails[:0]
	st.hosts = map[string]int{}
	st.firstFail = time.Time{}
	st.holdUntil = b.clock().Add(d)
}

func (b *egressBreaker) forget(taskID string) {
	if b == nil || taskID == "" {
		return
	}
	b.mu.Lock()
	delete(b.tasks, taskID)
	b.mu.Unlock()
}

func egressBreakerIsTool(tool, input string) bool {
	if egressBreakerNetTools[strings.TrimSpace(tool)] {
		return true
	}
	switch tool {
	case "Bash", "run_execution", "shell_open", "shell_send", "job_start":
		s := strings.ToLower(input)
		for _, m := range egressBreakerShellMarkers {
			if strings.Contains(s, m) {
				return true
			}
		}
	}
	return false
}

func egressBreakerLooksLikeConnectFailure(detail string) bool {
	if detail == "" {
		return false
	}
	if len(detail) > 16384 {
		detail = detail[:16384]
	}
	lower := strings.ToLower(detail)
	for _, m := range egressBreakerConnectMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

func egressBreakerConnectFailureUnits(detail string) int {
	n := 0
	for _, line := range strings.Split(detail, "\n") {
		lower := strings.ToLower(line)
		for _, m := range egressBreakerConnectMarkers {
			if strings.Contains(lower, m) {
				n++
				break
			}
		}
		if n >= egressBreakerMaxUnits {
			break
		}
	}
	if n == 0 {
		n = 1
	}
	return n
}

func egressBreakerHost(detail, input string) string {
	// URL first: "Failed to connect to https://t.example/" must yield t.example,
	// not the scheme token "https" captured by the generic "connect to <host>" regex.
	for _, re := range []*regexp.Regexp{egressBreakerURLRE, egressBreakerDialRE, egressBreakerConnRE} {
		if mm := re.FindStringSubmatch(detail); len(mm) > 1 {
			h := strings.ToLower(mm[1])
			if h == "http" || h == "https" {
				continue
			}
			return h
		}
	}
	if mm := egressBreakerURLRE.FindStringSubmatch(input); len(mm) > 1 {
		return strings.ToLower(mm[1])
	}
	return ""
}

func egressBreakerTopHosts(hosts map[string]int, n int) string {
	if len(hosts) == 0 {
		return "未知主机"
	}
	type kv struct {
		h string
		c int
	}
	items := make([]kv, 0, len(hosts))
	for h, c := range hosts {
		items = append(items, kv{h, c})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].c != items[j].c {
			return items[i].c > items[j].c
		}
		return items[i].h < items[j].h
	})
	if n > 0 && len(items) > n {
		items = items[:n]
	}
	parts := make([]string, 0, len(items))
	for _, it := range items {
		parts = append(parts, fmt.Sprintf("%s×%d", it.h, it.c))
	}
	return strings.Join(parts, ", ")
}

// --- Engine wiring ---

func (e *Engine) egressBreakerFor() *egressBreaker {
	if e == nil {
		return nil
	}
	e.egressBreakerMu.Lock()
	defer e.egressBreakerMu.Unlock()
	if e.egressBreaker == nil {
		e.egressBreaker = newEgressBreaker()
	}
	return e.egressBreaker
}

// SetEgressPauseHandler wires the server's full pause path (persist paused flag,
// cancel runs, schedule backoff resume). nil falls back to in-memory Pause.
func (e *Engine) SetEgressPauseHandler(fn func(*Task) error) {
	if e != nil {
		e.egressPause = fn
	}
}

// ForgetEgress clears a task's breaker window (called on resume / manual control).
func (e *Engine) ForgetEgress(taskID string) {
	if b := e.egressBreakerFor(); b != nil {
		b.forget(taskID)
	}
}

// HoldEgressBreaker is called when the existing WAF/unreachable auto-rotation
// starts a Clash exit switch.
func (e *Engine) HoldEgressBreaker(taskID string) {
	if b := e.egressBreakerFor(); b != nil {
		b.hold(taskID, egressBreakerRotateHold)
	}
}

func (e *Engine) observeEgressBreaker(t *Task, r db.Activity) {
	if e == nil || t == nil {
		return
	}
	if r.Kind != "tool_use" && r.Kind != "tool_result" {
		return
	}
	b := e.egressBreakerFor()
	if b == nil {
		return
	}
	warn, pause := b.observe(t.ID, r)
	if warn != nil {
		e.emitActivity(t, *warn)
	}
	if pause {
		e.pauseForEgress(t)
	}
}

func (e *Engine) pauseForEgress(t *Task) {
	if e == nil || t == nil {
		return
	}
	e.emitActivity(t, db.Activity{Worker: "system", Kind: "error", IsError: true,
		Summary: "目标连续不可达，任务已暂停",
		Detail:  "近 15 分钟内该任务的目标请求全部在连接阶段失败（timeout/DNS/无路由/TLS 超时等），且没有任何成功请求：已自动暂停任务以避免继续消耗 token。已写入的事实、资产、漏洞与证据全部保留；将按 5/15/30/60/120 分钟退避自动恢复重试，也可在任务页手动「继续」。"})
	log.Printf("[egress] task %s 目标连续不可达，暂停任务并进入退避恢复", t.ID)
	if e.egressPause == nil {
		e.Pause(t.ID, agent.AbortPausedEgressUnreachable)
		return
	}
	if err := e.egressPause(t); err != nil {
		log.Printf("[egress] task %s 暂停失败: %v（先内存暂停，避免继续消耗）", t.ID, err)
		e.Pause(t.ID, agent.AbortPausedEgressUnreachable)
	}
}

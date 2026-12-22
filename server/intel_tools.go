package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/intel"
	"github.com/lin9527ya/blade/safefs"
)

// P21 情报/测绘工具面：让 agent 自己去外部测绘引擎（先接 FOFA）查目标面资产，
// 而不是靠人搜完再喂给平台。
//
// 三条边界（写在工具描述里，也写在 docs/README.md「情报与计划任务」）：
//   - **只查不扩**：本工具只返回候选，不写资产库、不动任务范围；要用哪条由 agent 显式
//     调 insert_assets / add_task_scope（与人手工喂资产走同一条路）。
//   - **不过 RoE 但也不绕过它**：查 FOFA 是访问第三方 API，不是访问目标，因此不落在
//     授权范围门（intercept/scope.go 的 shellCommandOf 只从 Bash/shell_*/run_execution/
//     WebFetch 的参数里抽目标）——但 agent 拿结果去 curl/nmap 真目标时照样被 RoE 拦，
//     边界不缺。**注意：查询表达式本身不做范围判定**，表达式里若带内部资产线索（公司名、
//     内网域名），它会原样发给第三方引擎——这是"只查不扩"的另一面，用它之前请自行确认
//     可接受。
//   - **配额与审计**：每次真实外呼都落 intel_queries 台账，并有平台侧每日上限
//     （intel_daily_quota，默认 200）——FOFA 自己的额度之外再加一道闸。

func (s *Server) intelTools() []actool.CoreTool {
	return []actool.CoreTool{s.toolIntelSearch()}
}

// intelConfig 从设置**现读** provider 配置：改 key/端点立即生效，不需要重建 agent。
// 多账号配置存在时返回第一个启用账号（查询主路径用 intelAccountsFor 做轮询）。
func (s *Server) intelConfig() intel.Config {
	if accts := s.fofaAccountsEffective(); len(accts) > 0 {
		return s.intelConfigForAccount(accts[0])
	}
	get := func(key string) string {
		v, _, _ := s.m.pg.GetSetting(key)
		return strings.TrimSpace(v)
	}
	proxy := get(settingIntelProxy)
	if proxy == "" {
		// 没配独立出口就跟随全局出口代理（与 LLM 之外的出站调用同一条纪律：
		// 全局代理是"这台机器的出口"，每个子系统想覆盖才单独配）。
		proxy = s.m.EgressProxy()
	}
	return intel.Config{
		Key:     get(settingIntelKey),
		Email:   get(settingIntelEmail),
		BaseURL: get(settingIntelBaseURL),
		Proxy:   proxy,
		Timeout: 30 * time.Second,
	}
}

// intelDailyQuota 是平台侧每日调用上限（0/未设 = 用默认值）。
func (s *Server) intelDailyQuota() int {
	v, ok, _ := s.m.pg.GetSetting(settingIntelDailyQuota)
	if !ok || strings.TrimSpace(v) == "" {
		return defaultIntelDailyQuota
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return defaultIntelDailyQuota
	}
	return n
}

// intelUsageToday 返回今日已用次数与配额（本地时区自然日）。
func (s *Server) intelUsageToday(ctx context.Context) (int, int) {
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	n, err := s.m.pg.CountIntelQueriesSince(ctx, midnight)
	if err != nil {
		n = 0
	}
	return n, s.intelDailyQuota()
}

func (s *Server) toolIntelSearch() actool.CoreTool {
	return roTool("intel_search",
		"向外部空间测绘/被动情报源查询互联网资产。当前可用源："+strings.Join(intel.Names(), "、")+"（默认 fofa；其中 crtsh 为免 API Key 的证书透明度被动子域数据源，可直接传域名如 example.com）。\n"+
			"★表达式用【对应源的原生语法】：\n"+
			"  - fofa: domain=\"example.com\" && protocol=\"http\" / cert=\"example.com\" / ip=\"1.2.3.0/24\"\n"+
			"  - quake: domain:\"example.com\" AND service:\"http\" / ip:\"1.2.3.0/24\"\n"+
			"  - hunter: domain=\"example.com\" && web.status_code=\"200\"\n"+
			"  - shodan: hostname:example.com port:443 / org:\"Example\"\n"+
			"  - crtsh: example.com（免 Key，自动去重返回证书日志子域）\n"+
			"返回：命中总数 + 前若干条的紧凑清单 + **完整结果的绝对路径**（大结果落盘，需要就 Read）。\n"+
			"⚠️ 本工具**只查询、不入库、不扩范围**：要把结果变成平台里的资产，请再用 insert_assets 登记；\n"+
			"要纳入本任务测试范围，请用 add_task_scope（以及注意资产拦截规则会拦掉不该碰的目标）。\n"+
			"⚠️ 每次调用都计入平台侧每日配额（设置页可见用量）。",
		objSchema(map[string]any{
			"provider": strParam("情报源名：fofa | quake | hunter | shodan | crtsh（省略默认 fofa；crtsh 无需 API Key）"),
			"expr":     strParam("对应情报源的原生查询表达式（crtsh 直接填域名如 example.com）"),
			"limit":    map[string]any{"type": "integer", "description": "取回条数，默认 20，上限 100（命中总数可能远大于它）"},
			"fields": map[string]any{
				"type": "array", "items": map[string]any{"type": "string"},
				"description": "要请求的字段（默认 host/ip/port/protocol/domain/title/server；想要 icp/cert/os 等就显式给）",
			},
		}, "expr"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Provider string   `json:"provider"`
				Expr     string   `json:"expr"`
				Limit    int      `json:"limit"`
				Fields   []string `json:"fields"`
			}
			_ = json.Unmarshal(in, &a)
			ri := agent.RunInfoFrom(ctx)
			start := time.Now()
			res, spoolPath, used, quota, note, err := s.intelSearch(ctx, ri, intelSearchRequest{
				Provider: a.Provider, Expr: a.Expr, Limit: a.Limit, Fields: a.Fields,
			})
			if err != nil {
				return actool.Errorf(err.Error() + note), nil
			}
			s.auditIntelQuery(ri, res.Provider, res.Expr, res, spoolPath, time.Since(start))
			return actool.Text(renderIntelResult(res, spoolPath, used+1, quota) + note), nil
		})
}

// intelSearchRequest 是一次情报查询的入参（agent 工具与资产页的 FOFA 检索共用）。
type intelSearchRequest struct {
	Provider string
	Expr     string
	Limit    int
	Fields   []string
}

// intelUserError 标记"改配置就能解决"的失败（没配 key、配额用尽、表达式为空、未知源）。
// HTTP 端点据此回 400（用户可修），其余（上游失败/解析失败）回 502（可重试）。
type intelUserError struct{ msg string }

func (e intelUserError) Error() string { return e.msg }

// intelSearch 是情报查询的**唯一执行路径**：未配 key、配额耗尽、外呼失败、台账写失败的
// 分支与话术只有这一份——agent 工具与 HTTP 端点若各写一遍，迟早一处改了一处没改
// （配额是闸，闸的判定只能有一处）。
// 返回值：结果、落盘路径、今日已用、每日上限、台账告警附言、（面向用户的）错误。
func (s *Server) intelSearch(ctx context.Context, ri agent.RunInfo, req intelSearchRequest) (intel.Result, string, int, int, string, error) {
	if strings.TrimSpace(req.Expr) == "" {
		return intel.Result{}, "", 0, 0, "", intelUserError{"expr 不能为空（FOFA 语法，如 domain=\"example.com\"）"}
	}
	name := strings.ToLower(strings.TrimSpace(req.Provider))
	if name == "" {
		name = intel.DefaultProvider
	}
	if _, err := intel.New(name, intel.Config{}); err != nil {
		return intel.Result{}, "", 0, 0, "", intelUserError{err.Error()}
	}
	// 多账号：按 provider 轮询起始账号；某个账号失败（key/额度/网络/端点）时尝试下一个，
	// 语法类错误不换账号（换账号也一样失败）。
	accounts := s.intelAccountsFor(name)
	if len(accounts) == 0 {
		// 未配置 key 是"本地就没法发"的情况：给可读指引，不占配额、不落台账。
		return intel.Result{}, "", 0, 0, "", intelUserError{fmt.Sprintf(
			"情报源 %s 还没配 API Key：请在 系统设置 → 情报源 里填入（平台不代你申请 key）", name)}
	}
	used, quota := s.intelUsageToday(ctx)
	if quota > 0 && used >= quota {
		return intel.Result{}, "", used, quota, "", intelUserError{fmt.Sprintf(
			"情报查询已达平台侧每日上限（今日 %d/%d 次）：请明天再查，或在 系统设置 → 情报源 调整上限；"+
				"也可以用已有资产继续推进，不必依赖新查询", used, quota)}
	}

	start := s.nextIntelAccountIndex(name, len(accounts))
	var res intel.Result
	var serr error
	tried := 0
	for i := 0; i < len(accounts); i++ {
		acct := accounts[(start+i)%len(accounts)]
		cfg := s.intelConfigForAccount(acct)
		prov, perr := intel.New(name, cfg)
		tried++
		if perr != nil {
			serr = perr
			if !intelErrorAllowsFailover(perr) {
				break
			}
			continue
		}
		res, serr = prov.Search(ctx, intel.Query{Expr: req.Expr, Limit: req.Limit, Fields: req.Fields})
		if serr == nil {
			break
		}
		if !intelErrorAllowsFailover(serr) || ctx.Err() != nil {
			break
		}
		if i+1 < len(accounts) {
			log.Printf("[intel] %s 账号 %s（%s）查询失败，轮询下一个账号重试：%v", name, acct.ID, acct.Name, serr)
		}
	}
	if serr != nil && tried > 1 {
		serr = fmt.Errorf("已尝试 %d 个账号，最后错误：%w", tried, serr)
	}
	taskID := ""
	if ri.TaskID > 0 {
		taskID = strconv.FormatInt(ri.TaskID, 10)
	}
	// 台账：成功与真实外呼失败都记（失败的调用也算用掉一次尝试）。
	row := db.IntelQuery{Provider: name, Expr: req.Expr, TaskID: taskID, IntentID: ri.IntentID}
	if serr != nil {
		row.Error = serr.Error()
		note := ""
		if lerr := s.m.pg.RecordIntelQuery(ctx, row); lerr != nil {
			note = ledgerWriteWarn(lerr)
		}
		return intel.Result{}, "", used, quota, note, fmt.Errorf("查询失败：%w", serr)
	}
	row.TotalHits, row.Returned = res.Total, len(res.Assets)
	note := ""
	if lerr := s.m.pg.RecordIntelQuery(ctx, row); lerr != nil {
		note = ledgerWriteWarn(lerr)
	}
	return res, s.spoolIntelResult(taskID, name, res), used, quota, note, nil
}

// ledgerWriteWarn 处置「配额台账写失败」：一条日志 + 一段附在回执里的话。
//
// 台账同时是**配额计数器**（intelUsageToday 读它），所以静默失败不只是少一条审计记录：这次
// 调用没被计数 → 下一次读到的 used 偏低 → 平台侧每日上限可以被悄悄超出。**静默失效的闸等于
// 没有闸**，而且模型与人都看不到。查询本身已经发生、收不回来，所以不中断调用，但必须说出来。
func ledgerWriteWarn(err error) string {
	log.Printf("[intel] 配额台账写入失败：本次未计数，平台每日配额统计会偏低：%v", err)
	return "\n\n（注意：本次查询未能记入台账——它同时是配额计数器，因此平台侧每日配额统计会偏低，请留意额度。）"
}

// spoolIntelResult 把完整结果落盘并返回绝对路径（大结果不灌进模型上下文；
// 与 P13 执行输出、P17 产物同根：任务级产物都落在 <数据目录>/tasks/<task>/ 下）。
func (s *Server) spoolIntelResult(taskID, provider string, res intel.Result) string {
	dir := filepath.Join(s.m.dir, "intel")
	if taskID != "" {
		dir = filepath.Join(s.m.dir, "tasks", taskID, "intel")
	}
	if err := safefs.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	raw, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return ""
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.json", provider, time.Now().Unix()))
	if err := safefs.WriteFile(path, raw, 0o600); err != nil {
		return ""
	}
	return path
}

// auditIntelQuery 把这次查询写进任务时间线（有任务上下文时）。
func (s *Server) auditIntelQuery(ri agent.RunInfo, provider, expr string, res intel.Result, spool string, took time.Duration) {
	if ri.TaskID <= 0 {
		return
	}
	t, ok := s.m.Task(strconv.FormatInt(ri.TaskID, 10))
	if !ok || t.Store == nil {
		return
	}
	detail := fmt.Sprintf("表达式：%s\n命中：%d 条，取回 %d 条（%.1fs）", expr, res.Total, len(res.Assets), took.Seconds())
	if spool != "" {
		detail += "\n完整结果：" + spool
	}
	_, _ = t.Store.AppendActivity(db.Activity{
		Worker: "system", Kind: "intel_query",
		Summary: fmt.Sprintf("情报查询（%s）：命中 %d 条", provider, res.Total),
		Detail:  detail,
	})
}

// renderIntelResult 渲染给模型看的紧凑回执：够它判断"这条线有没有货"，又不灌上下文。
func renderIntelResult(res intel.Result, spool string, used, quota int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "intel_search(%s) 命中 %d 条，本次取回 %d 条\n", res.Provider, res.Total, len(res.Assets))
	if quota > 0 {
		fmt.Fprintf(&b, "（平台侧今日用量 %d/%d）\n", used, quota)
	}
	if len(res.Assets) == 0 {
		b.WriteString("没有命中：换个表达式（放宽条件/换字段）或换关键词再试；空结果也是一条可写进 fact 的结论。\n")
	}
	const maxLines = 20
	for i, a := range res.Assets {
		if i >= maxLines {
			fmt.Fprintf(&b, "… 其余 %d 条见完整结果文件\n", len(res.Assets)-maxLines)
			break
		}
		addr := a.IP
		if a.Port > 0 {
			addr = fmt.Sprintf("%s:%d", a.IP, a.Port)
		}
		title := a.Title
		if r := []rune(title); len(r) > 60 {
			title = string(r[:60]) + "…"
		}
		fmt.Fprintf(&b, "%2d. %-42s %-21s %s\n", i+1, clipIntel(a.Display(), 42), addr, title)
	}
	if spool != "" {
		b.WriteString("完整结果（JSON，含全部字段）：" + spool + "\n")
	} else {
		b.WriteString("（完整结果落盘失败，仅上面这些可用）\n")
	}
	b.WriteString("下一步：要用哪条就显式调 insert_assets 登记（本工具不入库）；要纳入本任务范围用 add_task_scope。\n")
	return b.String()
}

func clipIntel(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

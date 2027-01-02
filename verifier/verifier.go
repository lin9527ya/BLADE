package verifier

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lin9527ya/Norma/agentcore"
	"github.com/lin9527ya/Norma/harness"
	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/Norma/permission"
	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/Norma/transcript"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/llmpool"
	"github.com/lin9527ya/blade/llmrec"
	"github.com/lin9527ya/blade/traffic"
)

// ErrRetryableVerify indicates an infrastructure / transient LLM failure during
// verification (never business refutation of the finding).
var ErrRetryableVerify = errors.New("verifier: retryable verification failure")

// VerifyResult summarizes the independent verifier's outcome for one finding.
type VerifyResult struct {
	FindingID    int64
	TaskID       int64
	NodeID       int64
	VerifyStatus string // proven | refuted | needs_human_confirm
	VerifiedBy   string // verifier_tier0 | verifier_tier1
	Reason       string
	UnlockHint   string
	ArtifactSHA  string
}

// Options configures the Route A independent 3-stage Verifier.
type Options struct {
	PG               *db.DB
	Traffic          *traffic.Traffic
	WorkDir          string
	MinHostInterval  time.Duration // minimum spacing between non-concurrent requests to the same non-loopback host (0 -> default 350ms; <0 -> disabled)
	ResolveTier1Prov func(taskID int64) llm.Provider
	ProxySnapshot    func(taskID int64) (addr, caCert string)
	OnWAFBlock       func(taskID int64, rawURL string, status int, detail string)
	OnResult         func(VerifyResult)
	EmitActivity     func(taskID int64, act db.Activity)
}

const defaultMinHostInterval = 350 * time.Millisecond

// Engine executes independent three-stage finding verification directly against
// native findings, 8788 proxy recordings, BLADE's CAS output artifacts, and
// immutable top-level tasks.goal_oracles.
type Engine struct {
	pg               *db.DB
	traffic          *traffic.Traffic
	workDir          string
	minHostInterval  time.Duration
	resolveTier1Prov func(taskID int64) llm.Provider
	proxySnapshot    func(taskID int64) (addr, caCert string)
	onWAFBlock       func(taskID int64, rawURL string, status int, detail string)
	onResult         func(VerifyResult)
	emitActivity     func(taskID int64, act db.Activity)
	hostThrottleMu   sync.Mutex
	hostLastReq      map[string]time.Time
}

func New(opts Options) *Engine {
	interval := opts.MinHostInterval
	if interval == 0 {
		interval = defaultMinHostInterval
	}
	return &Engine{
		pg:               opts.PG,
		traffic:          opts.Traffic,
		workDir:          opts.WorkDir,
		minHostInterval:  interval,
		resolveTier1Prov: opts.ResolveTier1Prov,
		proxySnapshot:    opts.ProxySnapshot,
		onWAFBlock:       opts.OnWAFBlock,
		onResult:         opts.OnResult,
		emitActivity:     opts.EmitActivity,
		hostLastReq:      map[string]time.Time{},
	}
}

func (e *Engine) emit(taskID int64, act db.Activity) {
	if e == nil || e.emitActivity == nil || taskID <= 0 {
		return
	}
	act.Worker = "verifier"
	e.emitActivity(taskID, act)
}

type freshReplay struct {
	Method      string
	URL         string
	Status      int
	Headers     http.Header
	Body        []byte
	ArtifactSHA string
	Preview     string
	SummaryLog  string
}

var reArtifactSHA256 = regexp.MustCompile(`(?i)\b[0-9a-f]{64}\b`)

// VerifyFinding verifies one finding through the 3-stage Route A pipeline:
//  1. Non-replayable / one-shot fast lane -> deterministic CAS SHA-256 + 8788 traffic audit -> needs_human_confirm
//  2. Tier-0 zero-token HTTP replay of bound 8788 proxy traffic against tasks.goal_oracles
//  3. Tier-1 zero-history blind LLM verifier with mandatory Settlement + non-empty verdict reason
func (e *Engine) VerifyFinding(ctx context.Context, findingID int64) (*VerifyResult, error) {
	if e == nil || e.pg == nil {
		return nil, errors.New("verifier: db not configured")
	}
	finding, err := e.pg.GetFinding(findingID)
	if err != nil {
		return nil, err
	}
	if finding == nil {
		return nil, db.ErrFindingNotFound
	}
	if finding.VerifyStatus == db.VerifyStatusProven || finding.VerifyStatus == db.VerifyStatusRefuted {
		return &VerifyResult{
			FindingID:    finding.ID,
			TaskID:       derefInt64(finding.TaskID),
			NodeID:       derefInt64(finding.NodeID),
			VerifyStatus: finding.VerifyStatus,
			VerifiedBy:   finding.VerifiedBy,
			Reason:       finding.VerifyReason,
		}, nil
	}

	taskID := derefInt64(finding.TaskID)
	var expID int64
	if taskID > 0 {
		if tk, terr := e.pg.GetTask(taskID); terr == nil && tk != nil {
			expID = tk.ExplorationID
		}
	}
	e.emit(taskID, db.Activity{
		Kind:    "round",
		Summary: fmt.Sprintf("独立核验 Finding #%d · %s (%s)", finding.ID, firstNonEmpty(finding.Name, finding.VulnClass), finding.Severity),
		Detail:  fmt.Sprintf("Finding #%d (%s / %s)\n摘要：%s", finding.ID, finding.VulnClass, finding.Severity, finding.Summary),
	})
	var oracles map[string]GoalOracle
	if taskID > 0 {
		if raw, oerr := e.pg.GetTaskGoalOracles(ctx, taskID); oerr == nil {
			oracles, _ = ParseGoalOracles(raw)
		}
	}
	ft, _ := e.pg.GetFindingTraffic(ctx, finding.ID)

	// Stage 1: Non-replayable / one-shot / race fast lane.
	if finding.IsNonReplayable {
		return e.auditNonReplayable(ctx, finding, expID, ft)
	}

	jar, _ := cookiejar.New(nil)

	// Stage 2: Tier-0 zero-token deterministic replay from 8788 recorded traffic.
	var preReplays []freshReplay
	if ft != nil && len(ft.Bindings) > 0 {
		preReplays = e.replayBoundTraffic(ctx, taskID, expID, jar, ft.Bindings)
		for i, rep := range preReplays {
			e.emit(taskID, db.Activity{
				Kind:    "tool_result",
				Tool:    "tier0_replay",
				Summary: fmt.Sprintf("Tier-0 流量重放 #%d: %s %s -> HTTP %d", i+1, rep.Method, rep.URL, rep.Status),
				Detail:  rep.SummaryLog,
			})
		}
		for _, rep := range preReplays {
			for _, o := range oracles {
				if o.HasMachineRules() {
					if ok, reason := EvaluateOracle(o, rep.Status, rep.Headers, rep.Body); ok {
						return e.finalize(ctx, finding, db.VerifyStatusProven, db.VerifiedByTier0,
							"Tier-0 确定性重放命中顶层判据: "+reason, "", rep.ArtifactSHA, rep.Preview)
					}
				}
			}
		}
	}

	// Stage 3: Tier-1 zero-history blind LLM verifier.
	var prov llm.Provider
	if e.resolveTier1Prov != nil {
		prov = e.resolveTier1Prov(taskID)
	}
	if prov == nil {
		return e.finalize(ctx, finding, db.VerifyStatusNeedsHumanConfirm, db.VerifiedByTier0,
			"当前未配置可用的 Tier-1 验证模型，已转交人工确认", "", "", "")
	}
	return e.runTier1Blind(ctx, prov, finding, taskID, expID, jar, oracles, ft, preReplays)
}

func (e *Engine) auditNonReplayable(ctx context.Context, finding *db.DBFinding, expID int64, ft *db.FindingTraffic) (*VerifyResult, error) {
	verifiedArtifacts := 0
	var firstSHA string
	if expID > 0 {
		es := e.pg.Exploration(expID)
		shas := extractArtifactSHAs(finding.Evidence)
		for _, sha := range shas {
			if _, err := es.VerifyOutputArtifactSHA(sha); err != nil {
				if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "no rows") {
					continue
				}
				return e.finalize(ctx, finding, db.VerifyStatusRefuted, db.VerifiedByTier0,
					fmt.Sprintf("引用的不可变产物 %s SHA-256 完整性校验失败: %v", sha[:12], err),
					"重新采集并保存完整原始证据后再上报", "", "")
			}
			if firstSHA == "" {
				firstSHA = sha
			}
			verifiedArtifacts++
		}
	}
	trafficCount := 0
	if ft != nil {
		trafficCount = len(ft.Bindings)
	}
	reason := fmt.Sprintf("一次性/不可重放突破：已通过确定性证据完整性审计（cas_artifacts=%d, 8788流量=%d），等待人工最终确认", verifiedArtifacts, trafficCount)
	return e.finalize(ctx, finding, db.VerifyStatusNeedsHumanConfirm, db.VerifiedByTier0, reason, "", firstSHA, "")
}

func extractArtifactSHAs(text string) []string {
	matches := reArtifactSHA256.FindAllString(text, 8)
	if len(matches) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		low := strings.ToLower(m)
		if !seen[low] {
			seen[low] = true
			out = append(out, low)
		}
	}
	return out
}

func (e *Engine) replayBoundTraffic(ctx context.Context, taskID, expID int64, jar http.CookieJar, bindings []db.FindingTrafficBinding) []freshReplay {
	var out []freshReplay
	for _, b := range bindings {
		if b.Role == "baseline" {
			continue
		}
		snap := b.Snapshot
		if strings.TrimSpace(snap.URL) == "" || strings.TrimSpace(snap.Method) == "" {
			continue
		}
		headers := parseRawHTTPHeaders(snap.ReqHead)
		var reqBody []byte
		if e.traffic != nil && snap.SourceTrafficID != "" {
			_ = e.traffic.ReadEvidence(ctx, []string{snap.SourceTrafficID}, func(ex traffic.EvidenceExchange) error {
				if ex.Request != nil {
					reqBody, _ = io.ReadAll(io.LimitReader(ex.Request, 1<<20))
				}
				return nil
			})
		}
		noRedirect := snap.Status >= 300 && snap.Status < 400
		rep, err := e.doReplayHTTP(ctx, taskID, expID, jar, snap.Method, snap.URL, headers, string(reqBody), noRedirect)
		if err != nil {
			continue
		}
		out = append(out, *rep)
		if len(out) >= 3 {
			break
		}
	}
	return out
}

func (e *Engine) runTier1Blind(ctx context.Context, prov llm.Provider, finding *db.DBFinding, taskID, expID int64, jar http.CookieJar, oracles map[string]GoalOracle, ft *db.FindingTraffic, preReplays []freshReplay) (*VerifyResult, error) {
	var (
		mu                sync.Mutex
		freshList         = append([]freshReplay(nil), preReplays...)
		appReachableCount int
		proxyFailCount    int
		verdictCommitted  bool
		verdictStatus     string
		verdictReason     string
		verdictUnlock     string
	)
	for i := range preReplays {
		if blocked, _ := classifyEnvBlock(&preReplays[i]); blocked {
			proxyFailCount++
		} else {
			appReachableCount++
		}
	}

	httpTool := actool.Build(actool.Spec{
		Name:        "verify_http",
		Description: "发出独立新鲜 HTTP 请求验证结果（自动套用任务浏览器指纹、只读预载默认会话 Cookie 并自动维护独立 CookieJar；测试 3xx 跳转请设 no_redirect=true；仅在验证竞态类漏洞时使用 concurrency>1）。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"method":      map[string]any{"type": "string", "description": "HTTP 方法，默认 GET"},
				"url":         map[string]any{"type": "string", "description": "完整目标 URL"},
				"headers":     map[string]any{"type": "object", "description": "可选请求头键值"},
				"body":        map[string]any{"type": "string", "description": "可选请求体"},
				"no_redirect": map[string]any{"type": "boolean", "description": "是否禁止自动跟随 3xx 重定向"},
				"concurrency": map[string]any{"type": "integer", "description": "可选：并发请求数（默认 1，上限 10，仅用于竞态/并发漏洞复测）"},
			},
			"required": []string{"url"},
		},
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(rctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var a struct {
				Method      string            `json:"method"`
				URL         string            `json:"url"`
				Headers     map[string]string `json:"headers"`
				Body        string            `json:"body"`
				NoRedirect  bool              `json:"no_redirect"`
				Concurrency int               `json:"concurrency"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if strings.TrimSpace(a.Method) == "" {
				a.Method = http.MethodGet
			}
			if a.Concurrency <= 1 {
				rep, err := e.doReplayHTTPWithOpts(rctx, taskID, expID, jar, a.Method, a.URL, a.Headers, a.Body, a.NoRedirect, false)
				if err != nil {
					mu.Lock()
					proxyFailCount++
					mu.Unlock()
					return actool.Errorf(fmt.Sprintf("HTTP 重放失败: %v（请求未触达目标应用；若持续不可达请提交 verdict=\"inconclusive\"，严禁据此证伪漏洞）", err)), nil
				}
				envBlocked, blockKind := classifyEnvBlock(rep)
				mu.Lock()
				freshList = append(freshList, *rep)
				idx := len(freshList)
				if envBlocked {
					proxyFailCount++
				} else {
					appReachableCount++
				}
				mu.Unlock()
				out := fmt.Sprintf("fresh_replay#%d: %s", idx, rep.SummaryLog)
				if envBlocked {
					if blockKind == "waf_rate_limit" {
						if e.onWAFBlock != nil {
							e.onWAFBlock(taskID, rep.URL, rep.Status, rep.SummaryLog)
						}
						e.waitBackoff(rctx, rep)
						out += "\n[WARN: 检测到目标 WAF 拦截或速率限制（429/WAF 阻断页），本次请求被防护层拦下而非应用正常业务拒绝；已触发出口观察/退避。严禁据此将漏洞判为 refuted（证伪），若持续被拦截请提交 verdict=\"inconclusive\"]"
					} else {
						out += "\n[WARN: 检测到代理/网关故障（如 502/503/504 空响应或 407），本次请求未触达目标应用；严禁据此将漏洞判为 refuted（证伪），若目标/代理持续不可达请提交 verdict=\"inconclusive\"]"
					}
				}
				return actool.Text(out), nil
			}
			n := a.Concurrency
			if n > 10 {
				n = 10
			}
			reps := make([]*freshReplay, n)
			errs := make([]error, n)
			startGate := make(chan struct{})
			var wg sync.WaitGroup
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					<-startGate
					reps[idx], errs[idx] = e.doReplayHTTPWithOpts(rctx, taskID, expID, jar, a.Method, a.URL, a.Headers, a.Body, a.NoRedirect, true)
				}(i)
			}
			close(startGate)
			wg.Wait()
			var summary strings.Builder
			fmt.Fprintf(&summary, "concurrent_replay(n=%d) %s %s:\n", n, strings.ToUpper(a.Method), a.URL)
			statusCounts := map[int]int{}
			errCount := 0
			batchEnvBlocks := 0
			batchAppReachable := 0
			sawWAF := false
			var firstWAF *freshReplay
			var firstSample string
			for i := 0; i < n; i++ {
				if errs[i] != nil {
					errCount++
					batchEnvBlocks++
					continue
				}
				if reps[i] != nil {
					statusCounts[reps[i].Status]++
					envBlocked, blockKind := classifyEnvBlock(reps[i])
					mu.Lock()
					freshList = append(freshList, *reps[i])
					if envBlocked {
						proxyFailCount++
						batchEnvBlocks++
						if blockKind == "waf_rate_limit" {
							sawWAF = true
							if firstWAF == nil {
								firstWAF = reps[i]
							}
						}
					} else {
						appReachableCount++
						batchAppReachable++
					}
					mu.Unlock()
					if firstSample == "" {
						firstSample = reps[i].SummaryLog
					}
				}
			}
			if errCount > 0 {
				mu.Lock()
				proxyFailCount += errCount
				mu.Unlock()
			}
			if sawWAF && firstWAF != nil {
				if e.onWAFBlock != nil {
					e.onWAFBlock(taskID, firstWAF.URL, firstWAF.Status, firstWAF.SummaryLog)
				}
				e.waitBackoff(rctx, firstWAF)
			}
			fmt.Fprintf(&summary, "status_counts=%v errors=%d\nfirst_sample: %s", statusCounts, errCount, firstSample)
			if batchAppReachable == 0 && batchEnvBlocks > 0 {
				summary.WriteString("\n[WARN: 本批并发请求全部命中 WAF/限流/代理网关故障或网络错误，未触达目标应用；严禁据此将漏洞判为 refuted，请提交 verdict=\"inconclusive\"]")
			}
			return actool.Text(summary.String()), nil
		},
	})

	commitTool := actool.Build(actool.Spec{
		Name:        "commit_verdict",
		Description: "提交独立双盲终审裁决。支持三态 verdict：proven（新鲜复现确证漏洞）、refuted（目标应用正常响应但证实漏洞不存在/误报）、inconclusive（代理/网关 502/503/504 或网络不可达，未能触达目标应用，转交人工确认而不证伪）。结束前必须调用本工具并写明非空 reason。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"verdict":     map[string]any{"type": "string", "enum": []string{"proven", "refuted", "inconclusive"}, "description": "推荐必填三态结论：proven=确证漏洞；refuted=应用正常响应下证伪；inconclusive=代理/网关/网络不可达未能触达应用，不得证伪"},
				"proven":      map[string]any{"type": "boolean", "description": "兼容字段：true 对应 proven，false 对应 refuted（当 verdict=inconclusive 时忽略）"},
				"reason":      map[string]any{"type": "string", "description": "必填：具体响应状态码、关键回显或未触发/不可达依据"},
				"unlock_hint": map[string]any{"type": "string", "description": "可选：若 verdict=refuted/inconclusive，指出未来什么前置条件变化可重新解锁该方向"},
			},
			"required": []string{"reason"},
		},
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(_ context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var a struct {
				Verdict    string `json:"verdict"`
				Proven     bool   `json:"proven"`
				Reason     string `json:"reason"`
				UnlockHint string `json:"unlock_hint"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			reason := strings.TrimSpace(a.Reason)
			if reason == "" {
				return actool.Errorf("reason 不能为空，请写明具体核验依据与观察到的响应"), nil
			}
			v := strings.ToLower(strings.TrimSpace(a.Verdict))
			if v == "" {
				if a.Proven {
					v = "proven"
				} else {
					v = "refuted"
				}
			}
			mu.Lock()
			hasFresh := len(freshList) > 0
			reachable := appReachableCount
			pFails := proxyFailCount
			switch v {
			case "proven":
				if !hasFresh || reachable == 0 {
					mu.Unlock()
					return actool.Errorf("proven 必须先通过 verify_http 产生至少一条有效的应用层新鲜独立观测，不能仅凭 Worker 文本或代理报错通过"), nil
				}
				verdictStatus = db.VerifyStatusProven
			case "inconclusive", "needs_human_confirm":
				verdictStatus = db.VerifyStatusNeedsHumanConfirm
			case "refuted":
				if reachable == 0 && pFails > 0 {
					// Physical anti-false-refutation guard: never refute a finding when
					// every single probe hit WAF/rate-limit/proxy/gateway/network failures
					// and never reached the target application.
					verdictStatus = db.VerifyStatusNeedsHumanConfirm
					if !strings.HasPrefix(reason, "[环境/WAF/代理受阻，未证伪]") {
						reason = "[环境/WAF/代理受阻，未证伪] " + reason
					}
				} else {
					verdictStatus = db.VerifyStatusRefuted
				}
			default:
				mu.Unlock()
				return actool.Errorf("verdict 必须为 proven、refuted 或 inconclusive"), nil
			}
			verdictCommitted = true
			verdictReason = reason
			verdictUnlock = strings.TrimSpace(a.UnlockHint)
			mu.Unlock()
			return actool.Text("verdict committed: " + verdictStatus), nil
		},
	})

	tools := []actool.CoreTool{commitTool, httpTool}
	if expID > 0 {
		es := e.pg.Exploration(expID)
		tools = append(tools, actool.Build(actool.Spec{
			Name:        "read_artifact",
			Description: "按 SHA-256 分片读取本任务落盘的不可变原始输出证据。",
			Schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sha256": map[string]any{"type": "string", "description": "64 位 SHA-256"},
					"offset": map[string]any{"type": "integer", "description": "起始字节偏移，默认 0"},
					"limit":  map[string]any{"type": "integer", "description": "读取字节数，默认 4096"},
				},
				"required": []string{"sha256"},
			},
			ReadOnly:   func(json.RawMessage) bool { return true },
			Concurrent: func(json.RawMessage) bool { return true },
			Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
				return permission.Allowed()
			},
			Run: func(_ context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
				var a struct {
					SHA256 string `json:"sha256"`
					Offset int64  `json:"offset"`
					Limit  int    `json:"limit"`
				}
				if err := json.Unmarshal(in, &a); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				txt, size, trunc, err := es.ReadOutputBySHA(a.SHA256, a.Offset, a.Limit)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return actool.Text(fmt.Sprintf("[artifact sha256=%s bytes=%d truncated=%v]\n%s", a.SHA256, size, trunc, txt)), nil
			},
		}))
	}

	var prompt strings.Builder
	prompt.WriteString("你是独立双盲漏洞验收器（Verifier）。你完全看不到 Worker 的探索对话，严禁轻信 Worker 叙事，必须依据新鲜重放响应独立裁决。\n\n")
	if taskID > 0 {
		if tk, terr := e.pg.GetTask(taskID); terr == nil && tk != nil {
			fmt.Fprintf(&prompt, "【任务背景与授权测试凭据（来自任务原始定义，非 Worker 历史）】\n- 任务描述: %s\n- 任务目标: %s\n\n",
				clipText(tk.Description, 1500), clipText(tk.Goal, 800))
		}
	}
	if len(oracles) > 0 {
		ob, _ := json.Marshal(oracles)
		fmt.Fprintf(&prompt, "【顶层权威 Goal Oracles（不可篡改）】\n%s\n\n", string(ob))
	}
	fmt.Fprintf(&prompt, "【待核验漏洞】\n- ID: %d\n- 名称: %s\n- 类别: %s\n- 严重度: %s\n- 摘要: %s\n- Worker 复现说明/证据:\n%s\n",
		finding.ID, finding.Name, finding.VulnClass, finding.Severity, finding.Summary, clipText(finding.Evidence, 3000))
	if ft != nil && len(ft.Bindings) > 0 {
		prompt.WriteString("\n【已绑定的 8788 录制流量索引】\n")
		for _, b := range ft.Bindings {
			fmt.Fprintf(&prompt, "- [%s] %s %s -> HTTP %d (%s)\n", b.Role, b.Snapshot.Method, b.Snapshot.URL, b.Snapshot.Status, b.Note)
		}
	}
	if len(preReplays) > 0 {
		prompt.WriteString("\n【Tier-0 刚完成的新鲜独立重放结果（可直接作为新鲜观测依据）】\n")
		for i, rep := range preReplays {
			fmt.Fprintf(&prompt, "- fresh_replay#%d: %s\n", i+1, rep.SummaryLog)
		}
	}
	if taskID > 0 && strings.TrimSpace(finding.VulnClass) != "" {
		if existing, _, ferr := e.pg.ListFindingsPage(db.FindingFilter{TaskID: strconv.FormatInt(taskID, 10)}, 1, 100); ferr == nil {
			var siblings []string
			for _, ef := range existing {
				if ef.ID == finding.ID || ef.VerifyStatus != db.VerifyStatusProven {
					continue
				}
				if strings.EqualFold(strings.TrimSpace(ef.VulnClass), strings.TrimSpace(finding.VulnClass)) {
					siblings = append(siblings, fmt.Sprintf("#%d %s", ef.ID, clipText(ef.Name, 80)))
					if len(siblings) >= 3 {
						break
					}
				}
			}
			if len(siblings) > 0 {
				fmt.Fprintf(&prompt, "\n【降频提示】本任务同类别(%s)已有已确证漏洞：%s。请用最小 1–2 次精准验证确认当前条目是否独立成立，避免重复登录或大批量请求触发目标限流/WAF。\n",
					finding.VulnClass, strings.Join(siblings, "；"))
			}
		}
	}
	prompt.WriteString("\n【裁决要求】\n1. 若上方已有新鲜重放且直接证实漏洞机制，可直接调用 commit_verdict(verdict=\"proven\", proven=true, reason=...)。\n2. 否则用 verify_http 做最小必要的新鲜独立复现（系统已只读预载任务默认会话 Cookie，若直接已登录则无需重复 POST /login；若遇 302 /login 或 401 且上方提供了测试凭据再登录复现，严禁因未登录拦截直接驳回）。\n3. 若请求全部命中代理/网关故障（502/503/504 空响应、407、520–526）、WAF 拦截/429 限速或网络错误，说明未触达目标应用，应立即停止无效重试并调用 commit_verdict(verdict=\"inconclusive\", reason=...) 转交人工确认，严禁将封禁/限流/代理故障误判为 refuted（证伪）。\n4. 仅当目标应用本身正常响应且独立复现证实漏洞不成立时，才调用 commit_verdict(verdict=\"refuted\", proven=false, reason=...)。")

	vctx := llmpool.WithMinTier(ctx, llmpool.TierVerify)
	vctx = llmrec.WithTaskID(vctx, strconv.FormatInt(taskID, 10))
	vctx = llmrec.WithWorker(vctx, "verifier")
	if expID > 0 {
		vctx = llmrec.WithExplorationID(vctx, expID)
	}
	sid := fmt.Sprintf("verify-f%d", finding.ID)
	vctx = transcript.WithSessionID(vctx, sid)
	vctx = llmpool.WithCacheAffinity(vctx, sid)

	sys := []string{"你是 BLADE 独立双盲漏洞验收器（Verifier）。只信新鲜独立观测与顶层判据，不信 Worker 叙事。结束前必须调用 commit_verdict 提交结构化结论。"}
	_, _, runErr := agent.CaptureRun(vctx, agentcore.Options{
		Provider:                prov,
		SystemPrompt:            sys,
		DynamicBoundary:         len(sys),
		Tools:                   tools,
		PermissionMode:          permission.ModeBypass,
		OmitCurrentDateReminder: true,
		PromptCacheKey:          sid,
		MaxTurns:                20,
		Settlement: &harness.Settlement{
			Prompt:        "验收轮次即将结束，请立即停止额外请求，基于当前已获得的新鲜观测调用 commit_verdict(verdict=\"proven\"|\"refuted\"|\"inconclusive\", reason=...) 提交最终结论（若因代理/网关 502/503/504 或网络故障未能触达应用，必须提交 verdict=\"inconclusive\" 而非 refuted）。",
			MaxTurns:      2,
			DisabledTools: []string{"verify_http"},
		},
	}, prompt.String(), func(r db.Activity) {
		e.emit(taskID, r)
	})
	if runErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: tier-1 run failed: %v", ErrRetryableVerify, runErr)
	}
	mu.Lock()
	committed := verdictCommitted
	status := verdictStatus
	reason := verdictReason
	unlock := verdictUnlock
	var lastSHA, lastPreview string
	if len(freshList) > 0 {
		last := freshList[len(freshList)-1]
		lastSHA = last.ArtifactSHA
		lastPreview = last.Preview
	}
	mu.Unlock()

	if !committed {
		return nil, fmt.Errorf("%w: tier-1 verifier finished without calling commit_verdict", ErrRetryableVerify)
	}
	if status == db.VerifyStatusProven {
		return e.finalize(ctx, finding, db.VerifyStatusProven, db.VerifiedByTier1, reason, "", lastSHA, lastPreview)
	}
	if status == db.VerifyStatusNeedsHumanConfirm {
		return e.finalize(ctx, finding, db.VerifyStatusNeedsHumanConfirm, db.VerifiedByTier1, reason, unlock, "", "")
	}
	return e.finalize(ctx, finding, db.VerifyStatusRefuted, db.VerifiedByTier1, reason, unlock, "", "")
}

func (e *Engine) finalize(ctx context.Context, finding *db.DBFinding, status, verifiedBy, reason, unlockHint, artifactSHA, preview string) (*VerifyResult, error) {
	if err := e.pg.UpdateFindingVerification(finding.ID, status, verifiedBy, reason); err != nil {
		return nil, err
	}
	taskID := derefInt64(finding.TaskID)
	nodeID := derefInt64(finding.NodeID)
	if status == db.VerifyStatusProven && nodeID > 0 {
		note := RenderVerificationNote(finding, verifiedBy, reason, artifactSHA, preview)
		if strings.TrimSpace(finding.Report) == "" {
			_, _ = e.pg.SetFindingReportByNodeID(nodeID, note)
		} else if !strings.Contains(finding.Report, "独立核验存证（PROVEN）") {
			_, _ = e.pg.SetFindingReportByNodeID(nodeID, strings.TrimSpace(finding.Report)+"\n\n"+note)
		}
	}
	if status == db.VerifyStatusRefuted && taskID > 0 {
		if task, err := e.pg.GetTask(taskID); err == nil && task != nil && task.ExplorationID > 0 {
			es := e.pg.Exploration(task.ExplorationID)
			intentID := int64(0)
			if nodeID > 0 {
				if intentMap, err := es.FindingIntentsWithSources(); err == nil {
					intentID = intentMap[nodeID]
				}
			}
			summary := fmt.Sprintf("Verifier 证伪漏洞「%s」：%s", firstNonEmpty(finding.Name, finding.VulnClass), clipText(reason, 180))
			_, _ = es.AddRefutedFact(intentID, summary, reason, unlockHint, "verifier", finding.AssetIDs)
		}
	}
	res := &VerifyResult{
		FindingID:    finding.ID,
		TaskID:       taskID,
		NodeID:       nodeID,
		VerifyStatus: status,
		VerifiedBy:   verifiedBy,
		Reason:       reason,
		UnlockHint:   unlockHint,
		ArtifactSHA:  artifactSHA,
	}
	verdictSummary := fmt.Sprintf("Finding #%d 终审结论 [%s | %s]：%s", finding.ID, strings.ToUpper(status), verifiedBy, clipText(reason, 220))
	verdictDetail := fmt.Sprintf("Finding #%d（%s）\n裁决：%s（%s）\n依据：%s", finding.ID, firstNonEmpty(finding.Name, finding.VulnClass), strings.ToUpper(status), verifiedBy, reason)
	if unlockHint != "" {
		verdictDetail += "\n解锁条件：" + unlockHint
	}
	e.emit(taskID, db.Activity{
		Kind:    "text",
		IsError: status == db.VerifyStatusRefuted,
		Summary: verdictSummary,
		Detail:  verdictDetail,
	})
	if e.onResult != nil {
		e.onResult(*res)
	}
	return res, nil
}

func (e *Engine) doReplayHTTP(ctx context.Context, taskID, expID int64, jar http.CookieJar, method, rawURL string, headers map[string]string, body string, noRedirect bool) (*freshReplay, error) {
	return e.doReplayHTTPWithOpts(ctx, taskID, expID, jar, method, rawURL, headers, body, noRedirect, false)
}

func (e *Engine) doReplayHTTPWithOpts(ctx context.Context, taskID, expID int64, jar http.CookieJar, method, rawURL string, headers map[string]string, body string, noRedirect, skipThrottle bool) (*freshReplay, error) {
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(strings.TrimSpace(method)), strings.TrimSpace(rawURL), strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	if !skipThrottle && req.URL != nil {
		if err := e.throttleHost(ctx, req.URL.Hostname()); err != nil {
			return nil, err
		}
	}
	customHeaders := map[string]bool{}
	for k := range headers {
		if kl := strings.ToLower(strings.TrimSpace(k)); kl != "" {
			customHeaders[kl] = true
		}
	}
	// Inherit saved task default session headers & read-only cookies (without writing
	// back to disk) to avoid redundant POST /login storms that trigger account lockouts.
	if e.workDir != "" && taskID > 0 && req.URL != nil {
		taskRoot := filepath.Join(e.workDir, "tasks", strconv.FormatInt(taskID, 10))
		for hk, hv := range agent.LoadSessionHeadersForHost(taskRoot, "default", req.URL.Hostname()) {
			kl := strings.ToLower(strings.TrimSpace(hk))
			if kl == "" || kl == "host" || kl == "content-length" || customHeaders[kl] {
				continue
			}
			req.Header.Set(hk, hv)
			customHeaders[kl] = true
		}
		if jar != nil && !customHeaders["cookie"] && len(jar.Cookies(req.URL)) == 0 {
			if cookies := agent.LoadSessionCookiesForURL(taskRoot, "default", req.URL); len(cookies) > 0 {
				jar.SetCookies(req.URL, cookies)
			}
		}
	}
	// Align HTTP browser fingerprint with the task's Workers so WAF/CDN does not
	// immediately block bare Go-http-client/1.1 traffic.
	lowPath := ""
	if req.URL != nil {
		lowPath = strings.ToLower(req.URL.Path)
	}
	apiStyle := strings.EqualFold(req.Method, http.MethodPost) ||
		strings.EqualFold(req.Method, http.MethodPut) ||
		strings.EqualFold(req.Method, http.MethodPatch) ||
		strings.Contains(lowPath, "/api/") ||
		strings.Contains(lowPath, "graphql")
	agent.ApplyRequestProfile(req, agent.OutboundProfileForTask(taskID), apiStyle, customHeaders)
	for k, v := range headers {
		if strings.EqualFold(k, "Host") || strings.EqualFold(k, "Content-Length") {
			continue
		}
		req.Header.Set(k, v)
	}
	client := e.buildHTTPClient(taskID, jar, noRedirect)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	var artifactSHA string
	preview := clipText(string(respBytes), 800)
	if e.workDir != "" && taskID > 0 && expID > 0 && len(respBytes) > 0 {
		taskRoot := filepath.Join(e.workDir, "tasks", strconv.FormatInt(taskID, 10))
		if sha, _, prev, perr := e.pg.Exploration(expID).StoreOutputArtifact(taskRoot, "verifier_http", 0, respBytes); perr == nil && sha != "" {
			artifactSHA = sha
			if prev != "" {
				preview = prev
			}
		}
	}
	loc := resp.Header.Get("Location")
	var sum strings.Builder
	fmt.Fprintf(&sum, "%s %s -> HTTP %d (%d bytes)", req.Method, req.URL.String(), resp.StatusCode, len(respBytes))
	if loc != "" {
		fmt.Fprintf(&sum, " Location=%q", loc)
	}
	if artifactSHA != "" {
		fmt.Fprintf(&sum, " [artifact_sha256=%s]", artifactSHA)
	}
	if preview != "" {
		fmt.Fprintf(&sum, "\npreview: %s", preview)
	}
	return &freshReplay{
		Method:      req.Method,
		URL:         req.URL.String(),
		Status:      resp.StatusCode,
		Headers:     resp.Header.Clone(),
		Body:        respBytes,
		ArtifactSHA: artifactSHA,
		Preview:     preview,
		SummaryLog:  sum.String(),
	}, nil
}

func (e *Engine) buildHTTPClient(taskID int64, jar http.CookieJar, noRedirect bool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tlsCfg := &tls.Config{InsecureSkipVerify: true} //nolint:gosec // authorized pentest replay
	proxyAddr, caPath := "", ""
	if e.proxySnapshot != nil {
		proxyAddr, caPath = e.proxySnapshot(taskID)
	}
	if caPath = strings.TrimSpace(caPath); caPath != "" {
		if pemBytes, err := os.ReadFile(caPath); err == nil {
			pool, _ := x509.SystemCertPool()
			if pool == nil {
				pool = x509.NewCertPool()
			}
			if pool.AppendCertsFromPEM(pemBytes) {
				tlsCfg = &tls.Config{RootCAs: pool}
			}
		}
	}
	tr.TLSClientConfig = tlsCfg
	if proxyAddr = strings.TrimSpace(proxyAddr); proxyAddr != "" {
		raw := proxyAddr
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
		if u, err := traffic.TransportProxyURL(raw); err == nil {
			if caPath != "" {
				// Local MITM recording proxy: keep routing loopback through it so traffic is
				// captured (traffic.Traffic itself dials loopback targets directly without
				// forwarding them to an upstream remote egress proxy).
				tr.Proxy = http.ProxyURL(u)
			} else {
				// External egress proxy (e.g. Clash/VPN node): never route loopback targets
				// (127.0.0.1 / localhost / ::1) to a remote exit node, which causes 502 Bad Gateway.
				tr.Proxy = func(req *http.Request) (*url.URL, error) {
					if req != nil && req.URL != nil && isLoopbackHost(req.URL.Hostname()) {
						return nil, nil
					}
					return u, nil
				}
			}
		}
	}
	client := &http.Client{
		Transport: tr,
		Jar:       jar,
		Timeout:   25 * time.Second,
	}
	if noRedirect {
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return client
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	if h == "" {
		return false
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func (e *Engine) throttleHost(ctx context.Context, host string) error {
	if e == nil || e.minHostInterval <= 0 || isLoopbackHost(host) {
		return nil
	}
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return nil
	}
	e.hostThrottleMu.Lock()
	if e.hostLastReq == nil {
		e.hostLastReq = map[string]time.Time{}
	}
	now := time.Now()
	var wait time.Duration
	if prev, ok := e.hostLastReq[h]; ok {
		if elapsed := now.Sub(prev); elapsed < e.minHostInterval {
			wait = e.minHostInterval - elapsed
		}
	}
	e.hostLastReq[h] = now.Add(wait)
	e.hostThrottleMu.Unlock()
	if wait <= 0 {
		return nil
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Engine) waitBackoff(ctx context.Context, rep *freshReplay) {
	wait := 1500 * time.Millisecond
	if rep != nil && rep.Headers != nil {
		if ra := strings.TrimSpace(rep.Headers.Get("Retry-After")); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil && secs > 0 {
				wait = time.Duration(secs) * time.Second
			}
		}
	}
	if wait > 5*time.Second {
		wait = 5 * time.Second
	}
	if e != nil && e.minHostInterval < 0 {
		// Tests that explicitly disable throttling also skip backoff sleeps.
		return
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

var verifierWAFMarkers = []string{
	"cf-mitigated",
	"just a moment",
	"attention required",
	"cloudflare",
	"incapsula",
	"akamai",
	"akamaighost",
	"sucuri",
	"aws waf",
	"web application firewall",
	"modsecurity",
	"request blocked",
	"request unsuccessful",
	"the requested url was rejected",
	"reference #",
	"safeline",
	"雷池",
	"长亭",
	"aliyun",
	"阿里云",
	"腾讯云",
	"access denied by waf",
	"rate limit exceeded",
	"too many requests",
}

func classifyEnvBlock(rep *freshReplay) (bool, string) {
	if rep == nil {
		return true, "proxy_gateway"
	}
	if rep.Status == http.StatusProxyAuthRequired {
		return true, "proxy_gateway"
	}
	if rep.Status >= 520 && rep.Status <= 526 {
		return true, "proxy_gateway"
	}
	if rep.Status == http.StatusBadGateway || rep.Status == http.StatusServiceUnavailable || rep.Status == http.StatusGatewayTimeout {
		if len(rep.Body) == 0 {
			return true, "proxy_gateway"
		}
		if rep.Headers != nil && strings.TrimSpace(rep.Headers.Get("Proxy-Connection")) != "" {
			return true, "proxy_gateway"
		}
	}
	if rep.Status == http.StatusTooManyRequests {
		return true, "waf_rate_limit"
	}
	if rep.Status == http.StatusForbidden || rep.Status == http.StatusNotAcceptable || rep.Status == http.StatusTeapot {
		if rep.Headers != nil {
			if strings.TrimSpace(rep.Headers.Get("Cf-Mitigated")) != "" {
				return true, "waf_rate_limit"
			}
			srv := strings.ToLower(rep.Headers.Get("Server"))
			if strings.Contains(srv, "akamaighost") || strings.Contains(srv, "sucuri") || strings.Contains(srv, "awselb") {
				if len(rep.Body) == 0 {
					return true, "waf_rate_limit"
				}
			}
		}
		body := rep.Body
		if len(body) > 16384 {
			body = body[:16384]
		}
		lower := strings.ToLower(string(body))
		for _, m := range verifierWAFMarkers {
			if strings.Contains(lower, m) {
				return true, "waf_rate_limit"
			}
		}
	}
	return false, ""
}

func isProxyOrGatewayFailure(rep *freshReplay) bool {
	blocked, _ := classifyEnvBlock(rep)
	return blocked
}

func parseRawHTTPHeaders(reqHead string) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(reqHead))
	first := true
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r\n")
		if first {
			first = false
			continue
		}
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

func derefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func clipText(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes]) + "…"
}

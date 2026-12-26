package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/llmrec"
	"github.com/lin9527ya/blade/mobile"
	"github.com/lin9527ya/blade/safefs"
	"github.com/lin9527ya/blade/traffic"
)

type mobileExtractedCred struct {
	Host   string `json:"host"`
	Header string `json:"header"`
	Value  string `json:"value"`
	ExID   string `json:"exchange_id"`
}

func (s *Server) taskDirPath(taskID int64) string {
	if s == nil || s.m == nil || strings.TrimSpace(s.m.dir) == "" || taskID <= 0 {
		return ""
	}
	return filepath.Join(s.m.dir, "tasks", strconv.FormatInt(taskID, 10))
}

func (s *Server) taskScreenGraph(taskID int64, pkg string) *mobile.ScreenGraphStore {
	dir := s.taskDirPath(taskID)
	path := ""
	if dir != "" {
		path = filepath.Join(dir, "mobile_state", "screen_graph.json")
	}
	return mobile.NewScreenGraphStore(path, taskID, pkg)
}

func (s *Server) taskActionTraces(taskID int64) *mobile.ActionTraceStore {
	dir := s.taskDirPath(taskID)
	path := ""
	if dir != "" {
		path = filepath.Join(dir, "mobile_state", "action_traces.jsonl")
	}
	return mobile.NewActionTraceStore(path)
}

func (s *Server) listTaskSavedSessions(taskID int64) []string {
	dir := s.taskDirPath(taskID)
	if dir == "" {
		return nil
	}
	return agent.ListSavedSessionNames(dir)
}

func (s *Server) collectTaskScopeHosts(taskID int64) []string {
	var scopeHosts []string
	if s == nil || s.m == nil {
		return nil
	}
	if as := s.m.Assets(); as != nil {
		if rows, err := as.ListTaskScopeWithSources(taskID); err == nil {
			for _, row := range rows {
				v := strings.ToLower(strings.TrimSpace(row.Value))
				if v != "" {
					scopeHosts = appendUniqueStr(scopeHosts, v)
				}
			}
		}
	}
	return scopeHosts
}

func (s *Server) syncTaskMobileScopeFilter(taskID int64, mode string) (string, []string, error) {
	tr := s.m.Traffic()
	if tr == nil {
		return "off", nil, fmt.Errorf("流量录制代理未启用")
	}
	if strings.TrimSpace(mode) == "" {
		mode, _ = tr.MobileScopeFilter()
	}
	hosts := s.collectTaskScopeHosts(taskID)
	if err := tr.SetMobileScopeHosts(hosts, mode); err != nil {
		return "", nil, err
	}
	effMode, effHosts := tr.MobileScopeFilter()
	return effMode, effHosts, nil
}

// extractTaskMobileSessionCore extracts recent mobile auth headers/cookies from recorded traffic,
// writes Credential & Fact nodes into the blackboard, and persists per-host headers + cookie jar
// under tasks/<id>/shared/sessions/<sessionName>.headers.json so headless API workers can immediately
// call http_request(session="<sessionName>").
func (s *Server) extractTaskMobileSessionCore(t *Task, hostFilter, accountLabel string) ([]mobileExtractedCred, string, string, []int64, error) {
	if t == nil {
		return nil, "", "", nil, fmt.Errorf("task not found")
	}
	accountLabel = normalizeAccountLabel(accountLabel)
	tr := s.m.Traffic()
	if tr == nil {
		return nil, "", "", nil, fmt.Errorf("流量录制代理未启用")
	}
	rows, _, err := tr.Page(traffic.PageQuery{
		Host:         strings.TrimSpace(hostFilter),
		Source:       "mobile",
		ExcludeNoise: true,
		RespMin:      -1,
		RespMax:      -1,
	}, 0, 40)
	if err != nil {
		return nil, "", "", nil, err
	}
	// Fall back to recent non-noise exchanges if mobile source filter had none (e.g. adb reverse flows go to loopback as "web").
	if len(rows) == 0 {
		rows, _, _ = tr.Page(traffic.PageQuery{
			Host:         strings.TrimSpace(hostFilter),
			ExcludeNoise: true,
			RespMin:      -1,
			RespMax:      -1,
		}, 0, 25)
	}

	seen := map[string]bool{}
	var found []mobileExtractedCred
	byHost := map[string]map[string]string{}
	beginFact := int64(0)
	if t.Store != nil {
		beginFact, _ = t.Store.OriginFactID()
	}
	for _, ex := range rows {
		rawReq, _, err := tr.Get(ex.ID)
		if err != nil {
			continue
		}
		matches := reHeaderAuthLine.FindAllString(rawReq, 10)
		for _, line := range matches {
			k, v, has := strings.Cut(line, ":")
			if !has {
				continue
			}
			key := strings.TrimSpace(k)
			val := strings.TrimSpace(v)
			if len(val) < 8 || seen[ex.Host+"\x00"+key+"\x00"+val] {
				continue
			}
			seen[ex.Host+"\x00"+key+"\x00"+val] = true
			found = append(found, mobileExtractedCred{Host: ex.Host, Header: key, Value: val, ExID: ex.ID})
			if byHost[ex.Host] == nil {
				byHost[ex.Host] = make(map[string]string)
			}
			if _, exists := byHost[ex.Host][key]; !exists {
				byHost[ex.Host][key] = val
			}
			if t.Store != nil {
				ident := key + "@" + ex.Host
				credSummary := fmt.Sprintf("移动端登录提取会话头 %s (%s)", key, ex.Host)
				if accountLabel != "" {
					ident = "[" + accountLabel + "] " + ident
					credSummary = fmt.Sprintf("移动端登录[%s]提取会话头 %s (%s)", accountLabel, key, ex.Host)
				}
				credPayload := map[string]any{
					"kind":        "token",
					"identity":    ident,
					"secret":      val,
					"summary":     credSummary,
					"targets":     []string{ex.Host},
					"exchange_id": ex.ID,
				}
				if accountLabel != "" {
					credPayload["account_label"] = accountLabel
				}
				_, _ = t.Store.AddLinkedNode(db.KindCredential, credPayload, 0, db.StateLootActive, "human", nil, beginFact, db.RelYields)
			}
			if len(found) >= 12 {
				break
			}
		}
		if len(found) >= 12 {
			break
		}
	}

	sessionName := agent.SanitizeSessionName(accountLabel)
	if sessionName == "" {
		sessionName = "mobile_default"
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	taskRoot := s.taskDirPath(taskID)
	sessionPath := ""
	if taskRoot != "" && len(byHost) > 0 {
		for host, hdrs := range byHost {
			if p, serr := agent.SaveSessionHeaders(taskRoot, sessionName, host, hdrs); serr == nil && sessionPath == "" {
				sessionPath = p
			}
		}
	}

	var wokenIntents []int64
	if len(found) > 0 && t.Store != nil {
		factSummary := fmt.Sprintf("移动端提取了 %d 条实时会话凭据（session=%s），无头 API Worker 可直接调用 http_request(session=%q) 开展越权与接口测试", len(found), sessionName, sessionName)
		if accountLabel != "" {
			factSummary = fmt.Sprintf("移动端（账号：%s，session=%s）提取了 %d 条实时会话凭据，可直接用 http_request(session=%q) 开展多账号越权对比测试", accountLabel, sessionName, len(found), sessionName)
		}
		factPayload := map[string]any{
			"summary":      factSummary,
			"tokens":       found,
			"session_name": sessionName,
			"confidence":   "observed",
			"evidence":     fmt.Sprintf("extract_session(%s) -> %d headers", sessionName, len(found)),
			"polarity":     "positive",
		}
		if accountLabel != "" {
			factPayload["account_label"] = accountLabel
			factPayload["enables"] = []string{"mobile_auth:" + sessionName, "mobile_auth:" + accountLabel}
		} else {
			factPayload["enables"] = []string{"mobile_auth:" + sessionName}
		}
		factID, woken, _ := t.Store.AddFactGraphWake(factPayload, "human", nil, 0, nil)
		wokenIntents = woken
		if factID > 0 {
			t.NotifyFact("credential", 0, factID, factSummary, nil)
		}
	}
	return found, sessionName, sessionPath, wokenIntents, nil
}

// inspectTaskMobileScreen captures a screenshot, overlays Set-of-Mark numbered widget boxes (or an 8x12
// coordinate grid on sparse UIs), persists the image under tasks/<id>/screenshots/, and runs a single
// bounded vision query via server/human_vision.go's visionModel + agent.ManualImageAnswer.
// If the configured LLM does not support vision, it gracefully degrades to CompactUIView + grid hint.
func (s *Server) inspectTaskMobileScreen(ctx context.Context, taskID int64, cfg db.TaskMobileConfig, req mobile.UIActionRequest) (map[string]any, error) {
	mob := s.m.Mobile()
	var pngBytes []byte
	var dump *mobile.UIDumpResult
	err := mob.WithDeviceLock(ctx, cfg.MobileDeviceID, func() error {
		var serr error
		pngBytes, serr = mob.Screenshot(ctx, cfg.MobileDeviceID)
		if serr != nil {
			return serr
		}
		dump, _ = mob.UIDump(ctx, cfg.MobileDeviceID)
		return nil
	})
	if err != nil {
		return nil, err
	}

	annotate := true
	if req.AnnotateSoM != nil {
		annotate = *req.AnnotateSoM
	}
	var elems []mobile.UIElement
	if dump != nil {
		elems = dump.Elements
	}
	outPNG := pngBytes
	drewGrid := false
	if annotate {
		if annotated, grid, aerr := mobile.AnnotateScreenshotWithSoM(pngBytes, elems); aerr == nil && len(annotated) > 0 {
			outPNG = annotated
			drewGrid = grid
		}
	}

	fileName := fmt.Sprintf("som_%s.png", time.Now().Format("20060102_150405"))
	taskDir := s.taskDirPath(taskID)
	shotRel := filepath.ToSlash(filepath.Join("screenshots", fileName))
	if taskDir != "" {
		shotDir := filepath.Join(taskDir, "screenshots")
		if err := safefs.MkdirAll(shotDir, 0o755); err == nil {
			_ = safefs.WriteFile(filepath.Join(shotDir, fileName), outPNG, 0o600)
		}
	}

	graph := s.taskScreenGraph(taskID, cfg.AppPackageName)
	var visited map[string]bool
	if dump != nil {
		h := graph.ObserveDump(dump, shotRel)
		visited = graph.VisitedTargetsFor(h)
	}
	compact := mobile.CompactUIForLLM(dump, visited)

	res := map[string]any{
		"ok":              true,
		"screenshot_path": shotRel,
		"bytes":           len(outPNG),
		"som_annotated":   annotate,
		"drew_grid":       drewGrid,
		"compact_ui":      compact,
		"vision_used":     false,
	}

	t, _ := s.m.Task(strconv.FormatInt(taskID, 10))
	model, verr := s.visionModel(t, nil)
	if verr != nil {
		res["vision_fallback_reason"] = "当前任务未配置可用模型：" + verr.Error() + "；已降级返回 SoM 标注截图路径与裁剪控件树。"
		return res, nil
	}
	if s.m != nil && s.m.pg != nil {
		if status, _, gerr := s.m.pg.GetSetting(model.key); gerr == nil && status == "unsupported" {
			res["vision_fallback_reason"] = "当前任务模型不支持视觉输入（已缓存探测结果）；已降级返回 SoM 标注截图路径与裁剪控件树。"
			return res, nil
		}
	}

	question := strings.TrimSpace(req.Question)
	if question == "" {
		question = "请分析这张带有 Set-of-Mark 编号框（或绿色像素坐标网格）的移动应用界面截图：1) 说明当前页面功能与状态（如登录页/验证码/业务列表/弹窗）；2) 列出最值得点击或输入的控件编号 [#idx] 或参考坐标 (x,y)；3) 判断是否存在需要人工协助的障碍（短信验证码/滑块/人脸）。请简洁作答。"
	}
	if compact.FormattedText != "" {
		question += "\n\n当前控件树摘要（编号与图中红/蓝/绿框一致）：\n" + compact.FormattedText
	}
	vCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	reply, aerr := agent.ManualImageAnswer(
		llmrec.WithWorker(vCtx, "mobile-inspect-screen"),
		model.provider,
		model.format,
		question,
		[]agent.ChatImage{{MIME: "image/png", Data: outPNG}},
	)
	if aerr != nil {
		res["vision_fallback_reason"] = fmt.Sprintf("视觉模型调用失败（%v）；已降级返回 SoM 标注截图路径与裁剪控件树，不影响继续探索。", aerr)
		return res, nil
	}
	res["vision_used"] = true
	res["vision_analysis"] = reply
	return res, nil
}

// performTrackedMobileUIAction executes mobile_ui_explore actions with per-device serialization,
// persistent Screen State Graph updates, UI<->HTTP<->Storage causal ActionTrace recording,
// on-demand SoM vision inspection, and non-blocking HITL assist creation.
func (s *Server) performTrackedMobileUIAction(ctx context.Context, taskID int64, cfg db.TaskMobileConfig, req mobile.UIActionRequest, extraSaveName string, traceLimit int) (map[string]any, error) {
	mob := s.m.Mobile()
	act := strings.ToLower(strings.TrimSpace(req.Action))
	if req.Package == "" {
		req.Package = cfg.AppPackageName
	}
	graph := s.taskScreenGraph(taskID, req.Package)
	traces := s.taskActionTraces(taskID)

	switch act {
	case "screen_graph":
		return map[string]any{
			"ok":      true,
			"summary": graph.Summary(),
			"graph":   graph.Snapshot(),
		}, nil

	case "action_traces":
		if traceLimit <= 0 {
			traceLimit = 20
		}
		return map[string]any{
			"ok":     true,
			"traces": traces.List(req.IntentID, traceLimit),
		}, nil

	case "inspect_screen":
		return s.inspectTaskMobileScreen(ctx, taskID, cfg, req)

	case "request_human_assist":
		return s.createTaskMobileAssist(ctx, taskID, cfg, req)

	case "dump":
		var dump *mobile.UIDumpResult
		err := mob.WithDeviceLock(ctx, cfg.MobileDeviceID, func() error {
			var derr error
			dump, derr = mob.UIDump(ctx, cfg.MobileDeviceID)
			return derr
		})
		if err != nil {
			return nil, err
		}
		h := graph.ObserveDump(dump, "")
		compact := mobile.CompactUIForLLM(dump, graph.VisitedTargetsFor(h))
		return map[string]any{
			"ok":         true,
			"compact_ui": compact,
			"graph":      graph.Summary(),
		}, nil

	case "screenshot":
		var pngBytes []byte
		var dump *mobile.UIDumpResult
		err := mob.WithDeviceLock(ctx, cfg.MobileDeviceID, func() error {
			var serr error
			pngBytes, serr = mob.Screenshot(ctx, cfg.MobileDeviceID)
			if serr != nil {
				return serr
			}
			dump, _ = mob.UIDump(ctx, cfg.MobileDeviceID)
			return nil
		})
		if err != nil {
			return nil, err
		}
		fileName := sanitizeScreenshotName(extraSaveName)
		taskDir := s.taskDirPath(taskID)
		shotDir := filepath.Join(taskDir, "screenshots")
		if err := safefs.MkdirAll(shotDir, 0o755); err != nil {
			return nil, err
		}
		if err := safefs.WriteFile(filepath.Join(shotDir, fileName), pngBytes, 0o600); err != nil {
			return nil, err
		}
		rel := filepath.ToSlash(filepath.Join("screenshots", fileName))
		out := map[string]any{
			"ok":              true,
			"screenshot_path": rel,
			"bytes":           len(pngBytes),
		}
		if dump != nil {
			h := graph.ObserveDump(dump, rel)
			out["foreground_pkg"] = dump.ForegroundPkg
			out["element_count"] = dump.ElementCount
			out["compact_ui"] = mobile.CompactUIForLLM(dump, graph.VisitedTargetsFor(h))
		}
		return out, nil
	}

	// Interactive UI action -> serialize on device + capture before/after UI, HTTP traffic window, and optional storage delta.
	var (
		beforeDump  *mobile.UIDumpResult
		afterDump   *mobile.UIDumpResult
		beforePrefs map[string]string
		afterPrefs  map[string]string
		actionMsg   string
		targetKey   string
		targetLabel string
	)
	t0 := time.Now().Unix() - 1
	pinBefore := 0
	if tr := s.m.Traffic(); tr != nil {
		pinBefore = len(tr.PinningAlerts())
	}

	err := mob.WithDeviceLock(ctx, cfg.MobileDeviceID, func() error {
		beforeDump, _ = mob.UIDump(ctx, cfg.MobileDeviceID)
		if beforeDump != nil && (act == "tap_node" || act == "input_node") {
			if el, desc, rerr := mobile.ResolveUIElement(beforeDump.Elements, req); rerr == nil && el != nil {
				targetKey = mobile.ElementTargetKey(*el)
				targetLabel = desc
			}
		}
		if req.CheckStorageDelta && req.Package != "" {
			beforePrefs = mob.QuickPrefsFingerprint(ctx, cfg.MobileDeviceID, req.Package)
		}
		var perr error
		actionMsg, perr = mob.PerformUIAction(ctx, cfg.MobileDeviceID, req)
		if perr != nil {
			return perr
		}
		// Short settle window for UI redraw and async API requests to hit MITM proxy.
		select {
		case <-time.After(600 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
		afterDump, _ = mob.UIDump(ctx, cfg.MobileDeviceID)
		if req.CheckStorageDelta && req.Package != "" {
			afterPrefs = mob.QuickPrefsFingerprint(ctx, cfg.MobileDeviceID, req.Package)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if targetLabel == "" {
		targetLabel = actionMsg
		if targetLabel == "" {
			targetLabel = act
		}
	}

	// Correlate HTTP exchanges triggered during [t0, now].
	var trafficRefs []mobile.ActionTraceTrafficRef
	var trafficIDs []string
	var newEndpoints []string
	if tr := s.m.Traffic(); tr != nil {
		rows, _ := tr.ListSince(t0, "", true, 25)
		scopeHosts := s.collectTaskScopeHosts(taskID)
		as := s.m.Assets()
		seenEP := map[string]bool{}
		for _, ex := range rows {
			path := ex.URLTemplate
			if u, uerr := url.Parse(ex.URL); uerr == nil && u.Path != "" {
				path = u.Path
			}
			trafficIDs = append(trafficIDs, ex.ID)
			trafficRefs = append(trafficRefs, mobile.ActionTraceTrafficRef{
				ID:     ex.ID,
				Method: ex.Method,
				Host:   ex.Host,
				Path:   path,
				Status: ex.Status,
			})
			// Register in-scope endpoints automatically into the Asset Graph for headless API workers.
			if as != nil && ex.URL != "" && (len(scopeHosts) == 0 || hostInList(ex.Host, scopeHosts)) {
				epKey := ex.Method + " " + ex.Host + path
				if !seenEP[epKey] {
					seenEP[epKey] = true
					newEndpoints = append(newEndpoints, epKey)
					_, _ = as.UpsertEndpoint(db.UpsertEndpointReq{
						URL:    ex.URL,
						Method: ex.Method,
						TaskID: taskID,
					})
				}
			}
		}
	}

	fromHash, toHash, loopWarn := graph.RecordTransition(beforeDump, act, targetKey, targetLabel, afterDump, len(trafficRefs), "")
	storageDelta := diffPrefsFingerprints(beforePrefs, afterPrefs)

	traceRec := mobile.ActionTraceRecord{
		ActionID:            fmt.Sprintf("act_%d", time.Now().UnixNano()),
		IntentID:            req.IntentID,
		Timestamp:           time.Now().UTC(),
		ScreenBefore:        fromHash,
		ScreenAfter:         toHash,
		Action:              act,
		ActionSummary:       targetLabel,
		TrafficIDs:          trafficIDs,
		TrafficRefs:         trafficRefs,
		NewEndpoints:        newEndpoints,
		StorageDeltaSummary: storageDelta,
		LoopWarning:         loopWarn,
	}
	_ = traces.Append(traceRec)

	var compact mobile.CompactUIView
	if afterDump != nil {
		compact = mobile.CompactUIForLLM(afterDump, graph.VisitedTargetsFor(toHash))
	}
	resp := map[string]any{
		"ok":                    true,
		"message":               actionMsg,
		"action_id":             traceRec.ActionID,
		"screen_before":         fromHash,
		"screen_after":          toHash,
		"compact_ui":            compact,
		"triggered_traffic":     trafficRefs,
		"new_endpoints":         newEndpoints,
		"storage_delta_summary": storageDelta,
		"loop_warning":          loopWarn,
	}
	if tr := s.m.Traffic(); tr != nil && len(trafficRefs) == 0 {
		alerts := tr.PinningAlerts()
		var blockedHosts []string
		for _, al := range alerts {
			if len(alerts) > pinBefore || al.LastSeenUnix >= t0 {
				blockedHosts = appendUniqueStr(blockedHosts, al.Host)
			}
		}
		if len(blockedHosts) > 0 {
			resp["capture_warning"] = fmt.Sprintf(
				"本次交互未录到明文 HTTP 流量，但检测到 %d 个域名触发 TLS Pinning / CA 拒绝 (%s)。建议立即调用 mobile_frida_hook(action=\"start\", modules=[\"ssl_unpinning\", \"native_tls_hook\"]) 绕过证书校验后再重试。",
				len(blockedHosts), strings.Join(blockedHosts, ", "),
			)
		}
	}
	return resp, nil
}

func hostInList(host string, list []string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(h, ':'); i > 0 {
		h = h[:i]
	}
	for _, s := range list {
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.TrimPrefix(s, "*.")
		if s != "" && (h == s || strings.HasSuffix(h, "."+s)) {
			return true
		}
	}
	return false
}

func diffPrefsFingerprints(before, after map[string]string) string {
	if len(before) == 0 && len(after) == 0 {
		return ""
	}
	var changed []string
	for k, v := range after {
		if old, ok := before[k]; !ok {
			changed = append(changed, "+"+k)
		} else if old != v {
			changed = append(changed, "~"+k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			changed = append(changed, "-"+k)
		}
	}
	if len(changed) == 0 {
		return ""
	}
	sort.Strings(changed)
	return "shared_prefs 变更: " + strings.Join(changed, ", ")
}

func (s *Server) createTaskMobileAssist(ctx context.Context, taskID int64, cfg db.TaskMobileConfig, req mobile.UIActionRequest) (map[string]any, error) {
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "移动端遇到需要人工介入的交互卡点（如短信 OTP、滑块验证码、生物识别或登录认证）"
	}
	accountLabel := normalizeAccountLabel(req.AccountLabel)
	sessionKey := agent.SanitizeSessionName(accountLabel)
	if sessionKey == "" {
		sessionKey = "default"
	}
	requiresKey := "mobile_auth:" + sessionKey

	var shotRel, screenHash string
	mob := s.m.Mobile()
	_ = mob.WithDeviceLock(ctx, cfg.MobileDeviceID, func() error {
		if pngBytes, err := mob.Screenshot(ctx, cfg.MobileDeviceID); err == nil && len(pngBytes) > 0 {
			fileName := fmt.Sprintf("assist_%s.png", time.Now().Format("20060102_150405"))
			taskDir := s.taskDirPath(taskID)
			if taskDir != "" {
				shotDir := filepath.Join(taskDir, "screenshots")
				if safefs.MkdirAll(shotDir, 0o755) == nil && safefs.WriteFile(filepath.Join(shotDir, fileName), pngBytes, 0o600) == nil {
					shotRel = fileName
				}
			}
		}
		if dump, derr := mob.UIDump(ctx, cfg.MobileDeviceID); derr == nil && dump != nil {
			screenHash = mobile.NormalizeScreenHash(dump)
		}
		return nil
	})

	rec, err := s.m.pg.CreateMobileAssistRequest(db.MobileAssistRequest{
		TaskID:       taskID,
		IntentID:     req.IntentID,
		DeviceSerial: cfg.MobileDeviceID,
		Reason:       reason,
		ScreenHash:   screenHash,
		Screenshot:   shotRel,
		AccountLabel: accountLabel,
		Status:       "pending",
	})
	if err != nil {
		return nil, err
	}

	if t, ok := s.m.Task(strconv.FormatInt(taskID, 10)); ok && t != nil {
		if t.Store != nil {
			beginFact, _ := t.Store.OriginFactID()
			factSummary := fmt.Sprintf("【等待人工协助 #%d】%s（账号=%s；任务未暂停，其它无头 API 探索可继续；依赖该登录态的下游意图可声明 requires:[{\"type\":\"fact\",\"key\":%q}] 自动挂起等待唤醒）", rec.ID, reason, fallbackStr(accountLabel, "default"), requiresKey)
			_, _ = t.Store.AddLinkedNode(db.KindFact, map[string]any{
				"summary":       factSummary,
				"category":      "mobile_assist_pending",
				"assist_id":     rec.ID,
				"account_label": accountLabel,
				"requires_key":  requiresKey,
				"screenshot":    shotRel,
			}, 0, "confirmed", "worker", nil, beginFact, db.RelYields)
		}
	}

	return map[string]any{
		"ok":           true,
		"assist":       rec,
		"requires_key": requiresKey,
		"non_blocking": true,
		"guidance":     fmt.Sprintf("已向「移动端工作台」发出非阻塞人工协助请求 #%d（不会暂停任务）。你现在可以记录此阻塞事实并结束本设备探索分支，或为依赖该登录态的下游意图设置 requires:[{\"type\":\"fact\",\"key\":%q}]；操作者在工作台完成验证后系统将自动保存快照、提取会话并唤醒等待意图。", rec.ID, requiresKey),
	}, nil
}

// ---- New HTTP Handlers for Screen Graph, Action Traces, Snapshots, and Async HITL Assists ----

func (s *Server) getTaskMobileScreenGraph(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseTaskIDOr404(s, w, r)
	if !ok {
		return
	}
	cfg, _ := s.m.pg.TaskMobileInfo(taskID)
	graph := s.taskScreenGraph(taskID, cfg.AppPackageName)
	writeJSON(w, 200, map[string]any{
		"summary": graph.Summary(),
		"graph":   graph.Snapshot(),
	})
}

func (s *Server) getTaskMobileActionTraces(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseTaskIDOr404(s, w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	intentID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("intent_id")), 10, 64)
	if limit <= 0 {
		limit = 30
	}
	writeJSON(w, 200, map[string]any{
		"traces": s.taskActionTraces(taskID).List(intentID, limit),
	})
}

func (s *Server) listTaskMobileSnapshots(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseTaskIDOr404(s, w, r)
	if !ok {
		return
	}
	cfg, _ := s.m.pg.TaskMobileInfo(taskID)
	if cfg.MobileDeviceID == "" {
		writeJSON(w, 200, map[string]any{"mode": "", "snapshots": []mobile.SnapshotInfo{}})
		return
	}
	list, err := s.m.Mobile().ListSnapshots(r.Context(), cfg.MobileDeviceID, cfg.AppPackageName)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if list == nil {
		list = []mobile.SnapshotInfo{}
	}
	writeJSON(w, 200, map[string]any{
		"mode":      mobile.SnapshotMode(cfg.MobileDeviceID),
		"snapshots": list,
	})
}

func (s *Server) saveTaskMobileSnapshot(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseTaskIDOr404(s, w, r)
	if !ok {
		return
	}
	var req struct {
		Name    string `json:"name"`
		Package string `json:"package"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json")
		return
	}
	cfg, _ := s.m.pg.TaskMobileInfo(taskID)
	if cfg.MobileDeviceID == "" {
		writeErr(w, 400, "任务未绑定移动测试机")
		return
	}
	pkg := strings.TrimSpace(req.Package)
	if pkg == "" {
		pkg = cfg.AppPackageName
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "baseline_" + time.Now().Format("150405")
	}
	var info *mobile.SnapshotInfo
	err := s.m.Mobile().WithDeviceLock(r.Context(), cfg.MobileDeviceID, func() error {
		var serr error
		info, serr = s.m.Mobile().SaveSnapshot(r.Context(), cfg.MobileDeviceID, pkg, name)
		return serr
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "snapshot": info})
}

func (s *Server) resetTaskMobileSnapshot(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseTaskIDOr404(s, w, r)
	if !ok {
		return
	}
	var req struct {
		Name     string `json:"name"`
		Package  string `json:"package"`
		Relaunch bool   `json:"relaunch"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json")
		return
	}
	cfg, _ := s.m.pg.TaskMobileInfo(taskID)
	if cfg.MobileDeviceID == "" {
		writeErr(w, 400, "任务未绑定移动测试机")
		return
	}
	pkg := strings.TrimSpace(req.Package)
	if pkg == "" {
		pkg = cfg.AppPackageName
	}
	err := s.m.Mobile().WithDeviceLock(r.Context(), cfg.MobileDeviceID, func() error {
		if rerr := s.m.Mobile().ResetSnapshot(r.Context(), cfg.MobileDeviceID, pkg, req.Name); rerr != nil {
			return rerr
		}
		if req.Relaunch && pkg != "" && !mobile.IsAVDSerial(cfg.MobileDeviceID) {
			_, _ = s.m.Mobile().PerformUIAction(r.Context(), cfg.MobileDeviceID, mobile.UIActionRequest{Action: "launch", Package: pkg})
		}
		return nil
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "restored": req.Name, "mode": mobile.SnapshotMode(cfg.MobileDeviceID)})
}

func (s *Server) listTaskMobileAssists(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseTaskIDOr404(s, w, r)
	if !ok {
		return
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	list, err := s.m.pg.ListMobileAssistRequests(taskID, status)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if list == nil {
		list = []db.MobileAssistRequest{}
	}
	writeJSON(w, 200, map[string]any{"assists": list})
}

func (s *Server) resolveTaskMobileAssist(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	assistID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("assistId")), 10, 64)
	if err != nil || assistID <= 0 {
		writeErr(w, 400, "invalid assist id")
		return
	}
	existing, err := s.m.pg.GetMobileAssistRequest(taskID, assistID)
	if err != nil {
		writeErr(w, 404, "协助请求不存在")
		return
	}

	var req struct {
		Status         string `json:"status"` // resolved | dismissed
		Note           string `json:"note"`
		AccountLabel   string `json:"account_label"`
		SaveSnapshot   *bool  `json:"save_snapshot"`
		ExtractSession *bool  `json:"extract_session"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	status := strings.ToLower(strings.TrimSpace(req.Status))
	if status != "dismissed" {
		status = "resolved"
	}

	label := normalizeAccountLabel(req.AccountLabel)
	if label == "" {
		label = existing.AccountLabel
	}
	sessionKey := agent.SanitizeSessionName(label)
	if sessionKey == "" {
		sessionKey = "default"
	}

	saveSnap := true
	if req.SaveSnapshot != nil {
		saveSnap = *req.SaveSnapshot
	}
	extractSess := true
	if req.ExtractSession != nil {
		extractSess = *req.ExtractSession
	}

	var snapshotName string
	var warnings []string
	var extractedCount int
	var extractedSessionName string
	var wokenIntents []int64

	if status == "resolved" {
		cfg, _ := s.m.pg.TaskMobileInfo(taskID)
		if saveSnap && cfg.MobileDeviceID != "" {
			snapCandidate := "auth_" + sessionKey
			if mobile.ValidateSnapshotName(snapCandidate) == nil {
				serr := s.m.Mobile().WithDeviceLock(r.Context(), cfg.MobileDeviceID, func() error {
					_, e := s.m.Mobile().SaveSnapshot(r.Context(), cfg.MobileDeviceID, cfg.AppPackageName, snapCandidate)
					return e
				})
				if serr == nil {
					snapshotName = snapCandidate
				} else {
					warnings = append(warnings, "自动保存登录快照跳过："+serr.Error())
				}
			}
		}
		if extractSess {
			creds, sName, _, wokenFromExtract, eerr := s.extractTaskMobileSessionCore(t, "", label)
			if eerr == nil {
				extractedCount = len(creds)
				extractedSessionName = sName
				wokenIntents = append(wokenIntents, wokenFromExtract...)
			} else {
				warnings = append(warnings, "自动提取会话跳过："+eerr.Error())
			}
		}
	}

	updated, err := s.m.pg.ResolveMobileAssistRequest(taskID, assistID, status, req.Note, snapshotName)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}

	if status == "resolved" && t.Store != nil {
		enables := []string{"mobile_auth:" + sessionKey, "mobile_auth:any"}
		if extractedSessionName != "" && extractedSessionName != sessionKey {
			enables = append(enables, "mobile_auth:"+extractedSessionName)
		}
		summary := fmt.Sprintf("操作者已完成移动端人工协助 #%d（%s；快照=%s；提取会话=%s/%d条），依赖登录态的等待意图已自动唤醒",
			assistID, fallbackStr(req.Note, "验证已完成"), fallbackStr(snapshotName, "无"), fallbackStr(extractedSessionName, sessionKey), extractedCount)
		factID, woken, _ := t.Store.AddFactGraphWake(map[string]any{
			"summary":       summary,
			"category":      "mobile_assist_resolved",
			"assist_id":     assistID,
			"account_label": label,
			"session_name":  fallbackStr(extractedSessionName, sessionKey),
			"snapshot_name": snapshotName,
			"confidence":    "observed",
			"evidence":      fmt.Sprintf("human resolved mobile assist #%d", assistID),
			"polarity":      "positive",
			"enables":       enables,
		}, "human", nil, 0, nil)
		for _, id := range woken {
			foundID := false
			for _, ex := range wokenIntents {
				if ex == id {
					foundID = true
					break
				}
			}
			if !foundID {
				wokenIntents = append(wokenIntents, id)
			}
		}
		if factID > 0 {
			t.NotifyFact("credential", 0, factID, summary, nil)
		}
	}

	writeJSON(w, 200, map[string]any{
		"ok":              true,
		"assist":          updated,
		"snapshot_name":   snapshotName,
		"session_name":    extractedSessionName,
		"extracted_count": extractedCount,
		"woken_intents":   wokenIntents,
		"warnings":        warnings,
	})
}

// spillStaticManifestToDisk saves full static manifest JSON into tasks/<id>/mobile_audit/static_manifest.json
// and returns the relative artifact path so blackboard origin facts stay compact (cold/hot separation).
func spillStaticManifestToDisk(taskDir string, manRaw []byte) string {
	if strings.TrimSpace(taskDir) == "" || len(manRaw) == 0 {
		return ""
	}
	auditDir := filepath.Join(taskDir, "mobile_audit")
	if err := os.MkdirAll(auditDir, 0o755); err != nil {
		return ""
	}
	target := filepath.Join(auditDir, "static_manifest.json")
	if err := os.WriteFile(target, manRaw, 0o600); err != nil {
		return ""
	}
	return filepath.ToSlash(filepath.Join("mobile_audit", "static_manifest.json"))
}

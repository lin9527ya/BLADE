package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	actool "github.com/lin9527ya/Norma/tool"
)

// MobileBridge defines the host-provided mobile device & Frida runtime operations
// exposed dynamically to agents only when a task has a bound mobile device.
type MobileBridge interface {
	DeviceStatus(ctx context.Context, taskID int64) (string, error)
	AppControl(ctx context.Context, taskID int64, action, pkg, sampleOrSubpath string) (string, error)
	ProxyControl(ctx context.Context, taskID int64, action, mode string) (string, error)
	UIExplore(ctx context.Context, taskID int64, reqJSON json.RawMessage) (string, error)
	FridaHook(ctx context.Context, taskID int64, action, pkg, mode, sessionID string, modules []string, customJS string) (string, error)
	RPCSign(ctx context.Context, taskID int64, sessionID, method string, args []any) (string, error)
	IPCProbe(ctx context.Context, taskID int64, kind, pkg, component, uri, action string, extras map[string]string) (string, error)
	Audit(ctx context.Context, taskID int64, kind string, opts json.RawMessage) (string, error)
}

// Package-level overrides wired via SetOverrides / CurrentOverrides in server/assembly.go.
var (
	Mobile         MobileBridge
	TaskMobileInfo func(taskID int64) (summary string, hasApp bool, hasDevice bool)
)

func (t *ToolSet) requireMobileTask(ctx context.Context, toolName string) (int64, MobileBridge, actool.Result, bool) {
	if Mobile == nil {
		return 0, nil, actool.Errorf(fmt.Sprintf("%s: mobile bridge is not wired in this runtime", toolName)), false
	}
	taskID := RunInfoFrom(ctx).TaskID
	if taskID <= 0 {
		return 0, nil, actool.Errorf(fmt.Sprintf("%s: task context required", toolName)), false
	}
	return taskID, Mobile, actool.Result{}, true
}

func (t *ToolSet) mobileDeviceStatus() actool.CoreTool {
	return readTool("mobile_device_status",
		"检查当前任务绑定的移动测试机状态（ADB 在线态、型号、Android 版本、Root 能力、系统 CA 安装情况、frida-server 进程、前台包名与代理状态）。",
		obj(map[string]any{}),
		func(ctx context.Context, _ json.RawMessage) (actool.Result, error) {
			taskID, br, errRes, ok := t.requireMobileTask(ctx, "mobile_device_status")
			if !ok {
				return errRes, nil
			}
			out, err := br.DeviceStatus(ctx, taskID)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(out), nil
		})
}

func (t *ToolSet) mobileAppCtrl() actool.CoreTool {
	return writeTool("mobile_app_ctrl",
		"在绑定安卓测试机上管理被测 APP、拉取已装应用、快照基线、多账号会话提取与本地存储/日志审计：action 支持 list_packages（列出手机已装第三方应用包名，可用 package 或 sample_or_subpath 做关键字过滤）/ pull_app（直接从手机拉取已装 APK/Split-APKs 至任务 samples/ 并自动登记与静态解析，随后可调 mobile_decompile_audit 反编译）/ install / uninstall / clear_data / push_ca（Root 装系统 CA，非 Root 推 .crt 并拉起系统证书安装）/ list_sandbox / read_sandbox / sandbox_audit / logcat_audit / static_audit / extract_session（从实时抓包提取认证头与 Cookie 并写入 http_request(session=<account_label>)）/ save_snapshot / reset_snapshot / list_snapshots（AVD 整机快照或 Root 真机应用沙箱 tar 快照）。",
		obj(map[string]any{
			"action":            str("操作类型：list_packages | pull_app | install | uninstall | clear_data | push_ca | list_sandbox | read_sandbox | sandbox_audit | logcat_audit | static_audit | extract_session | save_snapshot | reset_snapshot | list_snapshots"),
			"package":           str("应用包名（pull_app 指定要拉取的包名；list_packages 可选作关键字过滤；其他操作省略时使用任务默认 package_name）"),
			"sample_or_subpath": str("install 时为样本路径；sandbox 时为 /data/data/<pkg>/ 下子路径；list_packages 可选作过滤关键字"),
			"account_label":     str("extract_session 时用于区分多账号（如 user_a / user_b），落盘为 http_request(session=<account_label>)"),
			"host":              str("extract_session 可选主机过滤"),
			"snapshot_name":     str("save_snapshot / reset_snapshot 的快照名称（字母数字下划线横线，如 auth_user_a / baseline）"),
		}, "action"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			taskID, br, errRes, ok := t.requireMobileTask(ctx, "mobile_app_ctrl")
			if !ok {
				return errRes, nil
			}
			var a struct {
				Action          string `json:"action"`
				Package         string `json:"package"`
				SampleOrSubpath string `json:"sample_or_subpath"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			act := strings.ToLower(strings.TrimSpace(a.Action))
			switch act {
			case "sandbox_audit", "logcat_audit", "static_audit", "extract_session", "save_snapshot", "reset_snapshot", "list_snapshots":
				out, err := br.Audit(ctx, taskID, act, in)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return actool.Text(out), nil
			}
			out, err := br.AppControl(ctx, taskID, a.Action, a.Package, a.SampleOrSubpath)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(out), nil
		})
}

func (t *ToolSet) mobileProxyCtrl() actool.CoreTool {
	return writeTool("mobile_proxy_ctrl",
		"一键管理并实测绑定设备与 BLADE MITM 流量代理链路及三方 SDK 降噪策略：enable_usb / enable_transparent（Root iptables 透明接管+阻断 QUIC）/ enable_lan / disable / verify_capture（端到端实测 adb reverse 隧道、手机全局代理、MITM 200 连通性、已录包数与 Pinning 告警）/ pinning_alerts / clear_alerts / set_scope_filter（mode=off|tag_noise|bypass_mitm，控制非授权三方 SDK 流量标噪或透明透传）。",
		obj(map[string]any{
			"action": str("enable_usb | enable_transparent | enable_lan | disable | verify_capture | pinning_alerts | clear_alerts | set_scope_filter"),
			"mode":   str("代理模式（usb_reverse | transparent | lan）或 set_scope_filter 策略（off | tag_noise | bypass_mitm）"),
		}, "action"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			taskID, br, errRes, ok := t.requireMobileTask(ctx, "mobile_proxy_ctrl")
			if !ok {
				return errRes, nil
			}
			var a struct {
				Action string `json:"action"`
				Mode   string `json:"mode"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			out, err := br.ProxyControl(ctx, taskID, a.Action, a.Mode)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(out), nil
		})
}

func (t *ToolSet) mobileUIExplore() actool.CoreTool {
	return writeTool("mobile_ui_explore",
		"与绑定安卓设备的双通道 UI 交互、持久化页面状态图、三路因果追踪与异步人工协助：优先用 dump 获取裁剪控件树并用 tap_node/input_node 语义定位交互（每次动作自动返回触发的 HTTP 流量 ID 与新接口）；遇 Flutter/Canvas/验证码或稀疏树时按需调 inspect_screen（Set-of-Mark 视觉识别）；遇 OTP/滑块/人脸等人工门槛时调 request_human_assist（非阻塞，不暂停其他并行探索）；另支持 screen_graph / action_traces / auto_crawl / screenshot / launch / deeplink / tap / input / swipe / back / home / force_stop。",
		obj(map[string]any{
			"action":              str("dump | tap_node | input_node | inspect_screen | screen_graph | action_traces | request_human_assist | screenshot | auto_crawl | launch | deeplink | tap | input | swipe | back | home | force_stop"),
			"node_index":          intp("tap_node / input_node 目标控件编号（来自 dump 或 SoM 编号）"),
			"resource_id":         str("tap_node / input_node 目标控件 resource_id（支持短 ID 匹配）"),
			"text_match":          str("tap_node / input_node 目标控件文案匹配"),
			"content_desc":        str("tap_node / input_node 目标控件 content-desc 匹配"),
			"question":            str("inspect_screen 可选视觉提问（如「找出登录按钮或验证码输入框位置与内容」）"),
			"check_storage_delta": map[string]any{"type": "boolean", "description": "交互动作前后是否轻量比对 shared_prefs 变更（适合登录/支付等关键节点）"},
			"reason":              str("request_human_assist 人工协助原因（如「需要短信验证码登录账号 user_a」）"),
			"account_label":       str("request_human_assist 可选账号标签（如 user_a / user_b），协助完成后自动抽会话并唤醒 mobile_auth:<label>"),
			"limit":               intp("action_traces 查询条数上限（默认 20）"),
			"save_name":           str("screenshot 可选输出文件名（默认按时间戳命名并保存至 tasks/<id>/screenshots/）"),
			"x":                   intp("点击或滑动起点 X 坐标"),
			"y":                   intp("点击或滑动起点 Y 坐标"),
			"x2":                  intp("滑动终点 X 坐标"),
			"y2":                  intp("滑动终点 Y 坐标"),
			"text":                str("input / input_node 要输入的文本"),
			"max_steps":           intp("auto_crawl 最大步数（默认 12，上限 40）"),
			"package":             str("目标包名（省略用默认包名）"),
			"activity":            str("可选指定 Activity"),
			"uri":                 str("deeplink URI"),
		}, "action"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			taskID, br, errRes, ok := t.requireMobileTask(ctx, "mobile_ui_explore")
			if !ok {
				return errRes, nil
			}
			var hdr struct {
				Action string `json:"action"`
			}
			_ = json.Unmarshal(in, &hdr)
			if strings.EqualFold(strings.TrimSpace(hdr.Action), "auto_crawl") {
				out, err := br.Audit(ctx, taskID, "ui_crawl", in)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return actool.Text(out), nil
			}
			// Inject current intent_id into payload when omitted so ActionTrace & HITL bind accurately.
			if ri := RunInfoFrom(ctx); ri.IntentID > 0 {
				var rawMap map[string]any
				if json.Unmarshal(in, &rawMap) == nil && rawMap != nil {
					if _, exists := rawMap["intent_id"]; !exists {
						rawMap["intent_id"] = ri.IntentID
						if patched, perr := json.Marshal(rawMap); perr == nil {
							in = patched
						}
					}
				}
			}
			out, err := br.UIExplore(ctx, taskID, in)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(out), nil
		})
}

func (t *ToolSet) mobileFridaHook() actool.CoreTool {
	return writeTool("mobile_frida_hook",
		"管理 Frida 动态插桩评估会话：支持启动 frida-server、加载内置模块（ssl_unpinning / flutter_ssl_bypass / native_tls_hook / anti_detection / crypto_monitor / okhttp_plaintext / webview_bridge / storage_crypto_audit / flag_secure_bypass / socket_traffic_tap）或自定义脚本；native_tls_hook 可将无视代理的底层 HTTPS 明文直接写入流量库。",
		obj(map[string]any{
			"action":     str("start_server | start | logs | stop | list | catalog"),
			"package":    str("目标应用包名（省略用默认包名）"),
			"mode":       str("spawn（冷启动防早期 pinning）或 attach（附加运行中进程），默认 spawn"),
			"modules":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "内置模块 ID 列表"},
			"custom_js":  str("可选自定义 Frida JS 脚本"),
			"session_id": str("logs / stop 时的会话 ID（省略则用本任务最近活跃会话）"),
		}, "action"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			taskID, br, errRes, ok := t.requireMobileTask(ctx, "mobile_frida_hook")
			if !ok {
				return errRes, nil
			}
			var a struct {
				Action    string   `json:"action"`
				Package   string   `json:"package"`
				Mode      string   `json:"mode"`
				Modules   []string `json:"modules"`
				CustomJS  string   `json:"custom_js"`
				SessionID string   `json:"session_id"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			out, err := br.FridaHook(ctx, taskID, a.Action, a.Package, a.Mode, a.SessionID, a.Modules, a.CustomJS)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(out), nil
		})
}

func (t *ToolSet) mobileRPCSign() actool.CoreTool {
	return writeTool("mobile_rpc_sign",
		"调用活跃 Frida 会话通过 rpc.exports 暴露的方法，按需生成移动端的签名/加解密参数供重放与接口安全测试使用。",
		obj(map[string]any{
			"method":     str("Frida 脚本 rpc.exports 导出的函数名"),
			"args":       map[string]any{"type": "array", "description": "传递给导出函数的 JSON 参数列表"},
			"session_id": str("可选指定 Frida 会话 ID（省略使用当前任务活跃会话）"),
		}, "method"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			taskID, br, errRes, ok := t.requireMobileTask(ctx, "mobile_rpc_sign")
			if !ok {
				return errRes, nil
			}
			var a struct {
				SessionID string `json:"session_id"`
				Method    string `json:"method"`
				Args      []any  `json:"args"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			out, err := br.RPCSign(ctx, taskID, a.SessionID, a.Method, a.Args)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(out), nil
		})
}

func (t *ToolSet) mobileIPCProbe() actool.CoreTool {
	return writeTool("mobile_ipc_probe",
		"针对 Android Manifest 暴露组件执行单点或批量边界探测：支持 activity / service / deeplink / broadcast / provider / auto_fuzz（自动按样本导出组件与 Scheme 批量测试边界防护）。",
		obj(map[string]any{
			"kind":       str("activity | service | deeplink | broadcast | provider | auto_fuzz"),
			"package":    str("目标包名（省略用任务默认包名）"),
			"component":  str("组件全名（如 com.app.WebActivity）"),
			"uri":        str("deeplink URI 或 content:// URI"),
			"action":     str("broadcast action"),
			"max_probes": intp("auto_fuzz 最大探测数（默认 25，上限 60）"),
			"extras":     map[string]any{"type": "object", "description": "可选 --es 字符串参数键值对"},
		}, "kind"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			taskID, br, errRes, ok := t.requireMobileTask(ctx, "mobile_ipc_probe")
			if !ok {
				return errRes, nil
			}
			var a struct {
				Kind      string            `json:"kind"`
				Package   string            `json:"package"`
				Component string            `json:"component"`
				URI       string            `json:"uri"`
				Action    string            `json:"action"`
				Extras    map[string]string `json:"extras"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if strings.EqualFold(strings.TrimSpace(a.Kind), "auto_fuzz") {
				out, err := br.Audit(ctx, taskID, "ipc_fuzz", in)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return actool.Text(out), nil
			}
			out, err := br.IPCProbe(ctx, taskID, a.Kind, a.Package, a.Component, a.URI, a.Action, a.Extras)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(out), nil
		})
}

func mobilePlannerContextBlock(summary string, hasDevice bool) string {
	var b strings.Builder
	b.WriteString("\n\n【移动 APP / 小程序评估上下文（动态注入）】\n")
	b.WriteString(summary)
	isMiniApp := strings.Contains(strings.ToLower(summary), "miniapp") || strings.Contains(strings.ToLower(summary), ".wxapkg")
	hasSample := strings.Contains(summary, "样本路径")
	if isMiniApp {
		b.WriteString("\n规范指引（微信小程序）：优先加载 `mini-program` 技能，使用 `mobile_decompile_audit`（自动 V1MMWX 解密+白盒提取）或 `${SKILL_DIR}/scripts/miniapp_unpack.sh` + `miniapp_audit` 提取 AppID、页面路由、CloudBase 云函数/集合与脱敏密钥；再用 A/B 双身份经 `http_request`/`diff_responses` 测试后端与云开发权限；提交前调用 `mobile_evidence_check` 自检。")
	} else if !hasDevice {
		b.WriteString("\n规范指引：优先按需加载 `apk-reverse`（若为 `.wxapkg`/小程序则加载 `mini-program`），先用 `mobile_decompile_audit` 安全解包并完成源码白盒扫描；提交结论或收尾前调用 `mobile_evidence_check` 自检证据闭环。")
	} else {
		b.WriteString("\n规范指引（USB 真机动态优先 + 动静双轨并行）：已绑定 USB 移动测试机，严禁只做静态反编译！首轮即并行推进：① **动态真机抓包轨**：确认 USB 代理连通（`mobile_device_status` / `mobile_proxy_ctrl(verify_capture / enable_usb / enable_transparent)`）→ 用 `mobile_ui_explore` 启动并交互遍历 APP 真实业务流 → 直接用 `traffic_search` / `traffic_get` / `traffic_blob` 检索手机实时捕获的 HTTP/HTTPS 请求、接口参数与认证凭据（绑机任务已自动放行流量工具，无需开全局开关）；若抓包命中 TLS Pinning 或出现 `capture_warning`，立即启用 `mobile_frida_hook(action=\"start\", modules=[\"ssl_unpinning\", \"native_tls_hook\"])` 绕过并抓明文。")
		if hasSample {
			b.WriteString(" ② **静态辅助轨（与动态并行）**：同步用 `mobile_decompile_audit`（按需加载 `apk-reverse`）提取隐藏端点、签名算法与导出组件，反哺动态抓包与 IPC/API 验证。")
		} else {
			b.WriteString(" ② **纯真机模式**：当前未上传本地 APK，直接以 USB 动态探索+抓包为主轨；如需源码/签名算法辅助，可自主调 `mobile_app_ctrl(action=\"list_packages\")` 与 `mobile_app_ctrl(action=\"pull_app\", package=...)` 从手机直接拉取 APK 再做 `mobile_decompile_audit`。")
		}
		b.WriteString(" 提交结论或收尾前调用 `mobile_evidence_check` 自检证据闭环。")
	}
	if !hasDevice {
		if !isMiniApp {
			b.WriteString("\n当前尚未绑定移动测试机：可依据 `mobile_decompile_audit`、静态 SAST/ELF/签名画像或 Bash (jadx / apktool / apksigner / radare2) 对工作目录 samples/ 下样本深化逆向并验证后端接口（XAPK/APKM/IPA/WXAPKG 亦自动支持解包审计）；如需动态测试，可提示操作者在任务详情「移动端工作台」绑定设备。")
		}
	} else {
		b.WriteString("\n端云并发分工提示（自主规划决策）：单台设备的操作会自动串行互斥，建议用单条设备腿负责 UI/抓包/Frida/本地存储探索（优先 tap_node/input_node + inspect_screen 视觉兜底 + screen_graph 防环路；登录完成后可 save_snapshot 留基线并通过 extract_session 抽取多账号 session）；遇到 OTP/滑块等人工卡点可发起 request_human_assist（非阻塞，可对依赖登录态的下游意图配置 requires: [{\"type\":\"fact\",\"key\":\"mobile_auth:<account_label>\"}]，操作者完成后会自动唤醒）。凡通过实时抓包（traffic_search / ActionTrace 因果回执）或静态解包发现的后端 API 与已保存 session（如 user_a/user_b），立即自由分叉为多条高并发无头 API 意图使用 http_request(session=..., mobile_sign_method=...) / diff_responses 深挖越权、注入与业务逻辑漏洞。")
	}
	return b.String()
}

func mobileWorkerContextBlock(summary string, hasDevice bool) string {
	var b strings.Builder
	b.WriteString("\n\n【当前任务移动样本 / 小程序与设备上下文】\n")
	b.WriteString(summary)
	b.WriteString("\n可用静态与质量自检工具：mobile_decompile_audit（安全解压/质量门控反编译/白盒扫描，兼容 APK/IPA/WXAPKG）、miniapp_audit（小程序源码目录深度审计）、mobile_evidence_check（报告与 SRC 闭环自检）；深入逆向可读取 Skill `apk-reverse` 或 `mini-program`。")
	if hasDevice {
		b.WriteString("\n已绑定真机/模拟器动态与抓包工具：mobile_device_status / mobile_app_ctrl(含 list_packages/pull_app/install/push_ca/sandbox_audit/logcat_audit/static_audit/extract_session/save_snapshot/reset_snapshot/list_snapshots) / mobile_proxy_ctrl(含 enable_usb/enable_transparent/verify_capture/pinning_alerts/set_scope_filter) / mobile_ui_explore(含 dump/tap_node/input_node/inspect_screen/screen_graph/action_traces/request_human_assist/screenshot/auto_crawl) / mobile_frida_hook / mobile_rpc_sign / mobile_ipc_probe(含 service/auto_fuzz)。")
		b.WriteString(" 实时抓包分析：绑机任务已自动开放 `traffic_search` / `traffic_get` / `traffic_blob`，每次 UI 交互后可直接结合 `triggered_traffic` 与 `traffic_search` 查看手机真实 HTTP/HTTPS 流量；若回执出现 `capture_warning` 或 `pinning_alerts` 非空，立即调用 `mobile_frida_hook(action=\"start\", modules=[\"ssl_unpinning\", \"native_tls_hook\"])` 绕过证书校验。")
		b.WriteString(" 此外 http_request(session=<account_label>, mobile_sign_method=...) 会自动注入 extract_session 保存的移动端认证 Header/Cookie 并按需调用 Frida RPC 签名。")
	}
	return b.String()
}

func applyMobileRPCSignResult(rawRes string, targetURL **url.URL, headersText, bodyText *string) error {
	trimmed := strings.TrimSpace(rawRes)
	if trimmed == "" {
		return nil
	}
	var obj map[string]any
	if json.Unmarshal([]byte(trimmed), &obj) == nil && obj != nil {
		// Unwrap server bridge envelope {"method":"...", "result": ...} when present.
		if _, hasMethod := obj["method"]; hasMethod {
			if inner, hasRes := obj["result"]; hasRes {
				switch v := inner.(type) {
				case map[string]any:
					obj = v
				case string:
					return applyMobileRPCSignResult(v, targetURL, headersText, bodyText)
				default:
					rawInner, _ := json.Marshal(v)
					return applyMobileRPCSignResult(string(rawInner), targetURL, headersText, bodyText)
				}
			}
		}
		if hdrs, ok := obj["headers"].(map[string]any); ok {
			for k, v := range hdrs {
				k = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(k, "\r", ""), "\n", ""))
				val := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(fmt.Sprint(v), "\r", ""), "\n", ""))
				if k != "" {
					if *headersText != "" {
						*headersText += "\n"
					}
					*headersText += k + ": " + val
				}
			}
		}
		if newURL, ok := obj["url"].(string); ok && strings.TrimSpace(newURL) != "" {
			nu, err := url.Parse(strings.TrimSpace(newURL))
			if err != nil {
				return err
			}
			// Security guard: allow query/path signing mutations on same host, forbid unexpected off-host redirect.
			if *targetURL != nil && !strings.EqualFold(nu.Hostname(), (*targetURL).Hostname()) {
				return fmt.Errorf("Frida RPC 不允许将请求重定向到不同主机 (%s -> %s)", (*targetURL).Hostname(), nu.Hostname())
			}
			*targetURL = nu
		}
		if newBody, ok := obj["body"].(string); ok {
			*bodyText = newBody
		}
		return nil
	}
	var scalar string
	if json.Unmarshal([]byte(trimmed), &scalar) == nil && scalar != "" {
		trimmed = scalar
	}
	trimmed = strings.ReplaceAll(strings.ReplaceAll(trimmed, "\r", ""), "\n", "")
	if *headersText != "" {
		*headersText += "\n"
	}
	*headersText += "X-Sign: " + trimmed
	return nil
}

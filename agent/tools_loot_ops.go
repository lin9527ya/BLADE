package agent

import (
	"context"
	"encoding/json"
	"fmt"
	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
	"strconv"
	"strings"
)

// =====================================================================
// 战果（据点 / 凭据）
// =====================================================================
//
// 利用成功之后的产物此前无处安放：worker 只能把「拿到了 shell」压成一段 fact 文本，于是
// 规划层看不到「我有哪些据点、能横到哪、握着哪些凭据」——每轮都从外面重新打一遍，报告里的
// 「提权/横向」也只能靠文案。这里给两者各自的 kind，复用既有的节点 / 锚点 / 边机制
// （不新造存储）：graph_overview 与报告按 kind 取用即可。

// lootBase 是据点与凭据共有的字段，形状照 fact：一句话结论 + 细节 + 一行证据 + 置信度，
// 外加归属的意图与资产。
type lootBase struct {
	Summary    string            `json:"summary"`
	Detail     string            `json:"detail"`
	Evidence   string            `json:"evidence"`
	Confidence string            `json:"confidence"`
	IntentID   json.RawMessage   `json:"intent_id"`
	AssetIDs   []json.RawMessage `json:"asset_ids"`
	// State 是节点的初始状态；空 = 用该 kind 的默认（战果一律 StateLootActive）。
	// 只有遗留物会用到它——"落了但没确认还在不在"必须能如实记成 unknown。
	State string `json:"state"`
}

type footholdItem struct {
	lootBase
	Access    string `json:"access"`    // 怎么进去的：反弹 shell / SSH / RDP / webshell
	Privilege string `json:"privilege"` // 进去时的权限：user / root / SYSTEM
	// 结构化连法（可选）：有它，平台才能再进去（foothold_exec），也才能对"连到哪"
	// 做授权范围校验。没有它，据点就只是一段自由文本。
	Protocol     string          `json:"protocol"`
	Host         string          `json:"host"`
	Port         int             `json:"port"`
	URL          string          `json:"url"`
	Param        string          `json:"param"`
	CredentialID json.RawMessage `json:"credential_id"`
}

type credentialItem struct {
	lootBase
	Kind     string `json:"kind"`     // password / hash / key / token
	Username string `json:"username"` // 凭据对应的账号（哈希/密钥可能没有）
	Secret   string `json:"secret"`   // 凭据本体
	// Targets 是「这条凭据能登哪」（P36）。每条可带自己的 verified + evidence：
	// 验证是**对某条目标**的结论——同一条口令在 A 机器能登、B 机器不能很常见。
	Targets []db.CredentialTarget `json:"targets"`
}

// normalizeTargets 清掉空目标、去重合并、稳定排序，并**挡住"声称验证过却没有证据"**。
// 与战果那套证据门同一条理由：verified 会被规划层当成既定事实（"这条能登，直接用它横向"），
// 一条编出来的验证会让后续意图跑空，而且看不出是哪里错的。
func normalizeTargets(in []db.CredentialTarget) ([]db.CredentialTarget, error) {
	var out []db.CredentialTarget
	for _, t := range in {
		t.Host = strings.TrimSpace(t.Host)
		t.Service = strings.TrimSpace(t.Service)
		t.Protocol = strings.TrimSpace(t.Protocol)
		t.Evidence = strings.TrimSpace(t.Evidence)
		t.Note = strings.TrimSpace(t.Note)
		if t.Host == "" {
			continue
		}
		if t.Verified && t.Evidence == "" {
			return nil, fmt.Errorf("目标 %s 标了 verified=true，但没有 evidence：验证过的结论必须留下那一行输出（它会被拿去规划「直接用这条凭据横向」）", t.Host)
		}
		out = db.MergeCredentialTarget(out, t)
	}
	db.SortCredentialTargets(out)
	return out, nil
}

// recordLoot 写一个战果节点并连到产生它的意图（intent→yields→战果，与 fact/finding 同链）。
//
// **故意比 record_fact 严**：summary、evidence、confidence 三者缺一不可。战果会被规划层
// 当作既定事实拿去规划「能从这条通路往下做什么」，一条编出来的 shell 会让后续所有意图跑空，
// 而且看不出是哪里错的——所以宁可拒收，也不要一条没有证据的战果入库。
// recordAssetCredential 把 insert_assets.auth 里的一条认证信息转成凭据节点。
// 与 report_credential 的区别：这里没有「读到它的命令与输出」，所以不设证据门，
// 只标 verification=unverified / confidence=low；按 kind+username+secret 去重，
// 跳过没有 secret 的条目（用户名、服务名这类不算凭据）。
func (t *ToolSet) recordAssetCredential(assetID int64, host string, port int, entry map[string]any) (int64, error) {
	if t.ts == nil || len(entry) == 0 {
		return 0, nil
	}
	field := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := entry[k]; ok {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		return ""
	}
	secret := field("secret", "password", "pass", "passwd", "token", "key", "hash", "cookie")
	if secret == "" {
		return 0, nil
	}
	user := field("username", "user", "login", "account", "email")
	kind := strings.ToLower(field("kind", "type"))
	switch {
	case strings.Contains(kind, "token"), strings.Contains(kind, "cookie"):
		kind = "token"
	case strings.Contains(kind, "key"):
		kind = "key"
	case strings.Contains(kind, "hash"):
		kind = "hash"
	default:
		kind = "password"
	}
	service := field("service", "protocol", "proto")
	// 去重：同一 kind+username+secret 已经登记过就不重复造节点。
	if nodes, err := t.ts.ListByKind(db.KindCredential, 1000); err == nil {
		for _, n := range nodes {
			var p struct {
				Kind     string `json:"kind"`
				Username string `json:"username"`
				Secret   string `json:"secret"`
			}
			if json.Unmarshal(n.Payload, &p) != nil {
				continue
			}
			if p.Kind == kind && p.Username == user && p.Secret == secret {
				return n.ID, nil
			}
		}
	}
	label := host
	if label == "" {
		label = fmt.Sprintf("asset#%d", assetID)
	}
	payload := map[string]any{
		"summary":      fmt.Sprintf("资产登记时记录的凭据：%s @ %s", user, label),
		"kind":         kind,
		"username":     user,
		"secret":       secret,
		"verification": "unverified",
		"source":       "asset_registration",
		"confidence":   "low",
		"evidence":     "insert_assets auth 字段",
	}
	if host != "" {
		target := map[string]any{"host": host}
		if port > 0 {
			target["port"] = port
		}
		if service != "" {
			target["service"] = service
		}
		payload["targets"] = []map[string]any{target}
	}
	id, err := t.ts.AddNode(db.KindCredential, payload, 8, db.StateLootActive, t.worker, []int64{assetID})
	if err != nil {
		return 0, err
	}
	t.writes.Credentials++
	return id, nil
}

func (t *ToolSet) recordLoot(kind string, base lootBase, extra map[string]any) (int64, error) {
	summary := strings.TrimSpace(base.Summary)
	if summary == "" {
		return 0, fmt.Errorf("summary 不能为空")
	}
	if strings.TrimSpace(base.Evidence) == "" {
		return 0, fmt.Errorf("evidence 不能为空：战果会被规划层当作既定事实使用，没留下可核对的一行输出就不算数")
	}
	// 注意这里比 report_finding 严一档：db.ValidConfidence("") 是放行的（对漏洞而言空 =
	// 未标定，报告会点名），但战果的 schema 把 confidence 列进了 required——那就让它真的必填，
	// 而不是留一个只有模型才看得见的摆设。
	if strings.TrimSpace(base.Confidence) == "" {
		return 0, fmt.Errorf("confidence 不能为空：战果要标清你有多确定（high 亲手敲过 / medium 成功但未复验 / low 据现象推断）")
	}
	if !db.ValidConfidence(base.Confidence) {
		return 0, fmt.Errorf("confidence 取值必须是 high|medium|low（诚实标定）")
	}
	intent, err := t.writeIntent(base.IntentID)
	if err != nil {
		return 0, err
	}
	if intent > 0 {
		node, err := t.ts.GetNode(intent)
		if err != nil || node == nil || node.Kind != db.KindIntent {
			return 0, fmt.Errorf("intent_id 必须是本任务的意图（关联任务意图只读）")
		}
	}
	payload := map[string]any{"summary": summary}
	for k, v := range map[string]string{
		"detail": base.Detail, "evidence": base.Evidence, "confidence": base.Confidence,
	} {
		if s := strings.TrimSpace(v); s != "" {
			payload[k] = s
		}
	}
	for k, v := range extra {
		switch val := v.(type) {
		case string:
			if s := strings.TrimSpace(val); s != "" {
				payload[k] = s
			}
		case []db.CredentialTarget:
			if len(val) > 0 {
				payload[k] = val
			}
		case nil:
			// 空值不写：payload 里出现 "targets": [] 只会让读的人以为"确实一条都没有"。
		default:
			payload[k] = val
		}
	}
	// priority 8：frontier 只取 intent，这个值不影响调度；它只如实标出这是高价值产物。
	state := strings.TrimSpace(base.State)
	if state == "" {
		state = db.StateLootActive
	}
	// 痕迹记的是「这条意图在目标上留下了什么」：用 leaves 而不是 yields。
	// yields 是产出物，会被意图删除的独占级联带走；痕迹是交付证据，必须留得住。
	// 节点、锚点与血缘同事务提交——事后 best-effort 连边失败会留下无法归因的战果。
	rel := db.RelYields
	if kind == db.KindFootprint {
		rel = db.RelLeaves
	}
	anchors := t.resolveInheritedAssetIDs(pidList(base.AssetIDs), intent)
	id, woken, err := t.ts.AddLinkedNodeWake(kind, payload, 8, state, t.worker, anchors, intent, rel)
	if err != nil {
		return 0, err
	}
	if len(woken) > 0 && t.notifyWake != nil {
		t.notifyWake(woken, id)
	}
	return id, nil
}

// resolveInheritedAssetIDs fills empty asset_ids by inheriting the parent
// intent's anchored assets, or falling back to the single service asset in
// the current task scope when unambiguous (never guesses across multiple assets).
func (t *ToolSet) resolveInheritedAssetIDs(assetIDs []int64, intentID int64) []int64 {
	if len(assetIDs) > 0 || t == nil {
		return assetIDs
	}
	if intentID > 0 && t.ts != nil {
		if anchors, err := t.ts.NodeAnchors(intentID); err == nil && len(anchors) > 0 {
			return anchors
		}
	}
	if t.as != nil && t.taskID > 0 {
		if assets, err := t.as.ListInScope(t.taskID, "service", 2, 0); err == nil && len(assets) == 1 && assets[0] != nil && assets[0].ID > 0 {
			return []int64{assets[0].ID}
		}
	}
	return assetIDs
}

// resolveFindingRace is the finding analogue of resolveRace: a confirmed
// high/medium finding produced by a racing intent ends its group the same way.
func (t *ToolSet) resolveFindingRace(nodeID int64) {
	if t.notifyRace == nil || t.ts == nil {
		return
	}
	out, err := t.ts.ResolveRaceForFinding(nodeID)
	if err != nil || out == nil || !out.Won {
		return
	}
	t.notifyRace(*out)
}

// resolveRace asks the host to resolve this fact's race group. No-op when the
// fact's intent carries no race_group (the common case, and cheap: one indexed
// lookup). A nil callback is fine in unit contexts.
func (t *ToolSet) resolveRace(nodeID int64) {
	if t.notifyRace == nil || t.ts == nil {
		return
	}
	out, err := t.ts.ResolveRaceForWinner(nodeID)
	if err != nil || out == nil || !out.Won {
		return
	}
	t.notifyRace(*out)
}

// notifyLoot wakes the planner immediately for a new foothold/credential. These
// are high-value capabilities: waiting for the next 45s fact batch would let the
// planner keep dispatching peripheral work without knowing the team already has a
// way in. Best-effort; a nil callback is fine in unit contexts.
func (t *ToolSet) notifyLoot(kind string, intentRaw json.RawMessage, id int64, summary string, assets []json.RawMessage) {
	iid, err := t.writeIntent(intentRaw)
	if err != nil {
		iid = 0
	}
	if t.notifyFact != nil {
		t.notifyFact(kind, iid, id, summary, pidList(assets))
		return
	}
	if t.notify != nil {
		t.notify()
	}
}

// reportFoothold 记录一个真正拿到手的据点。worker 侧。
func (t *ToolSet) reportFoothold() actool.CoreTool {
	return t.writeExpTool("report_foothold",
		"记录一个【真正拿到手、现在还能用】的据点（反弹 shell / SSH / webshell / 会话），连到产生它的意图。"+
			"这是规划层判断「能往哪深打」的依据：**不记等于没拿到**——别的 worker 不知道这条通路存在，会从外面重新打一遍。"+
			"必须给 evidence（命令 + 能证明这条通路真的存在的输出）与 confidence；拿不出可核对的输出就不算数（工具会拒收）。"+
			"据点已失效时不要新记一条，改为用 record_fact 说明它掉了。",
		obj(map[string]any{
			"summary":       str("一句话：【哪台主机】上拿到了【什么权限】的【什么通路】"),
			"access":        str("怎么进去的：反弹 shell / SSH / RDP / webshell / 其他（如实写）"),
			"privilege":     str("进去时的权限：user / root / SYSTEM / 其他（如实标，别拔高）"),
			"detail":        str("细节：连法、端口、会话标识、后续可用的命令等"),
			"protocol":      str("**结构化连法**（可选，但能填就填）：ssh | webshell。填了它平台才能用 foothold_exec 再进去，也才能做授权范围校验；不填就只是自由文本，后续只能由 worker 自己重连。"),
			"host":          str("连哪：目标主机（域名或 IP）。protocol 非空时必填（webshell 可从 url 推导）"),
			"port":          intp("端口（ssh 默认 22）"),
			"url":           str("webshell 的入口 URL（protocol=webshell 时必填）"),
			"param":         str("webshell 的命令参数名（默认 cmd）"),
			"credential_id": idp("ssh 用哪条凭据节点（report_credential 返回的 id）：口令/私钥由它提供，平台执行时临时落盘、读完即删，明文不进命令与台账"),
			"evidence":      str("【一行】关键证据：命令 + 能证明这条通路真的存在的输出（必填）"),
			"confidence":    str("high（亲手敲过、当场有效）| medium（成功但未复验）| low（据现象推断、尚未确认）"),
			"intent_id":     idp("当前任务的意图 id（你领到的意图）"),
			"asset_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "被攻陷的资产 id"},
		}, "summary", "evidence", "confidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a footholdItem
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			conn, err := t.normalizeFootholdAccess(a)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			conn["access"] = a.Access
			conn["privilege"] = a.Privilege
			id, err := t.recordLoot(db.KindFoothold, a.lootBase, conn)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			t.notifyLoot("foothold", a.IntentID, id, a.Summary, a.AssetIDs)
			if t.notifyPeerTechnique != nil && !strings.EqualFold(strings.TrimSpace(a.Confidence), db.ConfidenceLow) {
				srcIntent := t.ownerNode
				if parsed := pid(a.IntentID); parsed > 0 {
					srcIntent = parsed
				}
				host, _ := conn["host"].(string)
				t.notifyPeerTechnique(PeerTechniqueEvent{
					Kind:           "foothold",
					SourceIntentID: srcIntent,
					FactID:         id,
					Title:          strings.TrimSpace(a.Summary),
					Host:           strings.TrimSpace(host),
					Detail:         strings.TrimSpace(strings.TrimSpace(a.Access) + " " + strings.TrimSpace(a.Privilege)),
				})
			}
			t.writes.Footholds++
			t.writes.noteValidationAssets(pidList(a.AssetIDs))
			// 拿到了机器，域内图也要知道：把对应的 AD 计算机对象标成 owned，
			// 否则攻击路径的起点永远停在"用户手标的"而不是"我们打下来的"。
			note := ""
			if host, _ := conn["host"].(string); host != "" {
				ids := t.markADOwned(host)
				for _, aid := range ids {
					_ = t.ts.Link(id, db.RelReaches, aid)
				}
				if len(ids) > 0 {
					note = fmt.Sprintf("\n已把 %d 个 AD 计算机对象标为 owned 并连上「可达」边（攻击路径可从它们出发）", len(ids))
				}
			}
			return actool.Text(fmt.Sprintf("foothold recorded: %d%s", id, note)), nil
		})
}

// verifyCredential 把一条已有凭据的**可利用性**补上：在哪条目标上实测登入成功过。
//
// 为什么单独一个工具而不是"再 report 一次"：重复 report 会多出一条凭据节点，图上就出现两条
// 一样的凭据、规划层还得自己判断哪条是真的。凭据的身份是它自己（那个节点），验证是对它的补充。
//
// 证据门与战果同一条：没有那一行输出，verified 就只是一个说法——而它会被拿去规划"直接用这条
// 凭据横向"，说不清的验证等于把后续意图往空里送。
func (t *ToolSet) verifyCredential() actool.CoreTool {
	return t.writeExpTool("verify_credential",
		"把一条【已记录】的凭据标成「在某条目标上实测登入成功」。用在：你真的拿它登进去了（ssh/mysql/rdp/smb… 成功）。"+
			"必须给 evidence（登录成功的命令 + 关键输出行）与 host；重复验证同一目标会自动合并，已验证过不会被抹掉。"+
			"**只在真的成功时用**：没成功就如实记 fact（「试过、不通」也是有价值的结论），不要标 verified。",
		obj(map[string]any{
			"credential_id": idp("要标记的凭据节点 id（report_credential 回执里的那个数）"),
			"host":          str("在哪台目标上登成功了（域名或 IP）"),
			"port":          intp("端口（可省略）"),
			"service":       str("什么服务：ssh / rdp / smb / winrm / mysql / http / 其他"),
			"protocol":      str("怎么连（可省略）"),
			"evidence":      str("【一行】登录成功的命令 + 关键输出行（必填）"),
			"note":          str("备注（可省略）"),
			"observed_at":   str("实际验证时间RFC3339，未知则省略"),
			"valid_until":   str("验证适用到何时RFC3339，可选"),
		}, "credential_id", "host", "evidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				ObservedAt   string          `json:"observed_at"`
				ValidUntil   string          `json:"valid_until"`
				CredentialID json.RawMessage `json:"credential_id"`
				Host         string          `json:"host"`
				Port         int             `json:"port"`
				Service      string          `json:"service"`
				Protocol     string          `json:"protocol"`
				Evidence     string          `json:"evidence"`
				Note         string          `json:"note"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if err := t.ts.ValidateEvidenceMetadata(&db.EvidenceMetadata{ObservedAt: a.ObservedAt, ValidUntil: a.ValidUntil}); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			id := pid(a.CredentialID)
			if id <= 0 {
				return actool.Errorf("credential_id 必填：要标记哪一条凭据（report_credential 的回执里给了）"), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || node.Kind != db.KindCredential {
				return actool.Errorf("credential_id 必须是本任务里的一条凭据节点"), nil
			}
			// 合并后整份写回：payload 里还有 secret/summary 等字段，只改 targets 而不动其余。
			var payload map[string]any
			if err := json.Unmarshal(node.Payload, &payload); err != nil || payload == nil {
				payload = map[string]any{}
			}
			cur := db.ParseCredential(node)
			merged := db.MergeCredentialTarget(cur.Targets, db.CredentialTarget{
				Host: a.Host, Port: a.Port, Service: a.Service, Protocol: a.Protocol,
				ObservedAt: a.ObservedAt, ValidUntil: a.ValidUntil, ValidationStatus: "verified",
				Verified: true, Evidence: strings.TrimSpace(a.Evidence), Note: a.Note,
			})
			db.SortCredentialTargets(merged)
			payload["targets"] = merged
			if err := t.ts.SetNodePayload(id, db.KindCredential, payload); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if _, err := t.ts.RecordCredentialCheck(id, a.Host, a.Port, a.Service, "verified",
				strings.TrimSpace(a.Evidence), a.Note, a.ObservedAt, a.ValidUntil, "agent", ""); err != nil {
				return actool.Errorf("凭据已标记 verified，但验证流水写入失败：" + err.Error()), nil
			}
			return actool.Text(fmt.Sprintf("credential %d verified on %s（指纹 %s）",
				id, merged[len(merged)-1].Label(), cur.Fingerprint())), nil
		})
}

// recordCredentialCheck 记录一次凭据复核结果（verified/failed/locked/expired/unknown）。
// 只写台账与节点 targets，不接触目标；实际尝试由 loot_exec/foothold_exec/Bash 完成。
func (t *ToolSet) recordCredentialCheck() actool.CoreTool {
	return t.writeExpTool("record_credential_check",
		"记录一次【凭据在某条目标上的复核结果】：verified / failed / locked / expired / unknown。"+
			"它只写台账与时间线，**不接触目标**；实际尝试用 loot_exec / foothold_exec / Bash。"+
			"verified 必须给 evidence（实测命令 + 关键输出）；failed/locked/expired 不会抹掉历史已验证记录，"+
			"只更新这条目标的状态，页面与链路据此判断凭据还能不能用。",
		obj(map[string]any{
			"credential_id": idp("凭据节点 id（report_credential 回执里的那个数）"),
			"host":          str("目标主机（域名或 IP）"),
			"port":          intp("端口（可省略）"),
			"service":       str("什么服务：ssh / rdp / smb / winrm / mysql / http / 其他"),
			"protocol":      str("怎么连（可省略）"),
			"result":        str("verified | failed | locked | expired | unknown"),
			"evidence":      str("实测命令 + 关键输出；result 不是 unknown 时必填"),
			"note":          str("备注（可省略）"),
			"observed_at":   str("实际观察时间 RFC3339，未知则省略"),
			"valid_until":   str("结果适用到何时 RFC3339，可选"),
		}, "credential_id", "host", "result"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				ObservedAt   string          `json:"observed_at"`
				ValidUntil   string          `json:"valid_until"`
				CredentialID json.RawMessage `json:"credential_id"`
				Host         string          `json:"host"`
				Port         int             `json:"port"`
				Service      string          `json:"service"`
				Protocol     string          `json:"protocol"`
				Result       string          `json:"result"`
				Evidence     string          `json:"evidence"`
				Note         string          `json:"note"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			id := pid(a.CredentialID)
			if id <= 0 {
				return actool.Errorf("credential_id 必填"), nil
			}
			result := strings.ToLower(strings.TrimSpace(a.Result))
			if !db.ValidCredentialCheckResult(result) {
				return actool.Errorf(fmt.Sprintf("result 必须是 %s 之一", strings.Join(db.CredentialCheckResults, " / "))), nil
			}
			a.Host = strings.TrimSpace(a.Host)
			if a.Host == "" {
				return actool.Errorf("host 必填"), nil
			}
			a.Evidence = strings.TrimSpace(a.Evidence)
			if result != "unknown" && a.Evidence == "" {
				return actool.Errorf(fmt.Sprintf("result=%s 时必须给 evidence（实测命令 + 关键输出）", result)), nil
			}
			if err := t.ts.ValidateEvidenceMetadata(&db.EvidenceMetadata{ObservedAt: a.ObservedAt, ValidUntil: a.ValidUntil}); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || node.Kind != db.KindCredential {
				return actool.Errorf("credential_id 必须是本任务里的一条凭据节点"), nil
			}
			var payload map[string]any
			if err := json.Unmarshal(node.Payload, &payload); err != nil || payload == nil {
				payload = map[string]any{}
			}
			cur := db.ParseCredential(node)
			verified := result == "verified"
			merged := db.MergeCredentialTarget(cur.Targets, db.CredentialTarget{
				Host: a.Host, Port: a.Port, Service: a.Service, Protocol: a.Protocol,
				ObservedAt: a.ObservedAt, ValidUntil: a.ValidUntil, ValidationStatus: result,
				Verified: verified, Evidence: a.Evidence, Note: a.Note,
			})
			// MergeCredentialTarget 只在 verified 时更新状态；失败/锁定/过期要单独写回，
			// 但不改动 Verified（历史成功记录保留）。
			if !verified {
				for i := range merged {
					if strings.EqualFold(strings.TrimSpace(merged[i].Host), a.Host) &&
						merged[i].Port == a.Port &&
						strings.EqualFold(strings.TrimSpace(merged[i].Service), strings.TrimSpace(a.Service)) {
						merged[i].ValidationStatus = result
						if a.Note != "" {
							merged[i].Note = a.Note
						}
					}
				}
			}
			db.SortCredentialTargets(merged)
			payload["targets"] = merged
			if err := t.ts.SetNodePayload(id, db.KindCredential, payload); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if _, err := t.ts.RecordCredentialCheck(id, a.Host, a.Port, a.Service, result,
				a.Evidence, a.Note, a.ObservedAt, a.ValidUntil, "agent", ""); err != nil {
				return actool.Errorf("状态已更新，但验证流水写入失败：" + err.Error()), nil
			}
			t.auditLootExec("record_credential_check",
				fmt.Sprintf("凭据 %d 在 %s 上复核：%s", id, a.Host, result),
				fmt.Sprintf("服务 %s，证据：%s", a.Service, a.Evidence))
			return actool.Text(fmt.Sprintf("credential %d 在 %s 上的复核结果：%s（指纹 %s）",
				id, a.Host, result, cur.Fingerprint())), nil
		})
}

// markLootLost 把一条据点/凭据标记为失效，并列出仍在跑的关联隧道（不自动取消）。
func (t *ToolSet) markLootLost() actool.CoreTool {
	return t.writeExpTool("mark_loot_lost",
		"把一条【据点 / 凭据】标记为失效：连接断了、口令被改、账号被锁等。"+
			"必须给 evidence（哪次尝试、什么报错）。它只改状态与时间线，**不接触目标**；"+
			"已开启的隧道不会自动关闭——回执会列出仍在跑的 execution，由你决定是否 cancel。"+
			"标记后 loot_exec/foothold_exec 会拒绝再用这条战果；确需复用先重新验证并 report。",
		obj(map[string]any{
			"loot_id":  idp("据点或凭据节点 id"),
			"reason":   str("为什么失效：ssh 拒绝 / 口令已改 / 账号锁定 / webshell 404 …"),
			"evidence": str("实测证据：命令 + 关键输出（必填）"),
		}, "loot_id", "reason", "evidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				LootID   json.RawMessage `json:"loot_id"`
				Reason   string          `json:"reason"`
				Evidence string          `json:"evidence"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			id := pid(a.LootID)
			if id <= 0 {
				return actool.Errorf("loot_id 必填"), nil
			}
			reason := strings.TrimSpace(a.Reason)
			evidence := strings.TrimSpace(a.Evidence)
			if reason == "" || evidence == "" {
				return actool.Errorf("reason 与 evidence 都必填：失效状态会进报告，不能只写一句「掉了」"), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || (node.Kind != db.KindFoothold && node.Kind != db.KindCredential) {
				return actool.Errorf("loot_id 必须是本任务里的一条据点或凭据节点"), nil
			}
			if node.State == db.StateLootLost {
				return actool.Text(fmt.Sprintf("节点 %d 已经是 lost 状态（%s）；无需重复标记", id, reason)), nil
			}
			if err := t.ts.SetNodeState(id, db.StateLootLost); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			// 只提示关联隧道，不替操作者关闭：隧道可能正在被别的 worker 使用。
			var tunnels []string
			tunnelWarning := ""
			if t.execService != nil && t.taskID > 0 {
				rows, queryErr := t.execService.ActiveForTask(t.taskIDStr())
				if queryErr != nil {
					tunnelWarning = "；执行台账读取失败：关联隧道状态未知，未自动关闭"
				}
				for _, r := range rows {
					if r.Tool != "tunnel_open" && !strings.HasPrefix(r.Description, tunnelDescPrefix) {
						continue
					}
					var m struct {
						FootholdID int64 `json:"foothold_id"`
					}
					_ = json.Unmarshal(r.Meta, &m)
					if m.FootholdID == id || (m.FootholdID == 0 && r.Tool != "tunnel_open") {
						tunnels = append(tunnels, fmt.Sprintf("#%d", r.ID))
					}
				}
			}
			t.auditLootExec("mark_loot_lost",
				fmt.Sprintf("战果 %d（%s）标记失效：%s", id, node.Kind, reason),
				evidence)
			msg := fmt.Sprintf("节点 %d 已标记 lost（%s）", id, node.Kind)
			if len(tunnels) > 0 {
				msg += "；仍在跑的相关隧道：" + strings.Join(tunnels, ", ") + "（未自动关闭，必要时 cancel_execution）"
			}
			msg += tunnelWarning
			return actool.Text(msg), nil
		})
}

// reportCredential 记录一条从据点上读到的凭据。worker 侧。
func (t *ToolSet) reportCredential() actool.CoreTool {
	return t.writeExpTool("report_credential",
		"记录一条【真实读到】的凭据（口令 / 哈希 / 密钥 / 令牌），连到产生它的意图。"+
			"凭据是横向与提权的抓手：记下来，规划层才会派「拿它去哪试」的意图；不记就只能重挖一遍。"+
			"必须给 evidence（读到它的那条命令与输出）与 confidence；**不要把猜测的、试出来的弱口令当成读到的凭据**——"+
			"后者用 record_fact 记结论。"+
			"\n\n**尽量给 targets（这条凭据能登哪）**：只写「我握着 wp_user 的口令」时，规划层只能派一条"+
			"「拿它去试试」的意图，试出来的结论又会丢掉；写清能登的目标（主机/端口/服务），"+
			"它就能直接派「用它登 X 做 Y」。已经实测登入成功的那条目标标 `verified: true` **并附上那一行输出**"+
			"（没证据的 verified 会被拒收）——verified 是比 confidence 更硬的东西：confidence 说的是"+
			"「我多确定读到的是真凭据」，verified 说的是「我用它真的进去了」。",
		obj(map[string]any{
			"summary":  str("一句话：【在哪台主机/哪个位置】读到了【谁】的【什么凭据】"),
			"kind":     str("password（明文口令）| hash（哈希）| key（私钥/密钥）| token（令牌/票据）"),
			"username": str("凭据对应的账号（哈希、密钥可能没有，可省略）"),
			"secret":   str("凭据本体（原文；报告与交付包只印身份与指纹，不印这一项）"),
			"targets": map[string]any{
				"type":        "array",
				"description": "这条凭据能登哪（可选但强烈建议）：每条 {host, port?, service?, protocol?, verified?, evidence?, note?}。同一条目标重复给会自动合并。",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"host":     str("目标主机（域名或 IP）"),
						"port":     intp("端口（可省略）"),
						"service":  str("什么服务：ssh / rdp / smb / winrm / mysql / http / 其他（如实写）"),
						"protocol": str("怎么连（可与 service 不同，可省略）"),
						"verified": map[string]any{"type": "boolean", "description": "是否在这条目标上**实测登入成功**（true 时必须给 evidence）"},
						"evidence": str("验证的那一行输出（verified=true 时必填）"),
						"note":     str("备注（可省略）"),
					},
				},
			},
			"detail":     str("细节：从哪个文件/配置/内存里读到的等"),
			"evidence":   str("【一行】关键证据：读到它的那条命令 + 关键输出行（必填）"),
			"confidence": str("high（明文直接读到）| medium（格式像但未验证）| low（据线索推断，尚未确认）"),
			"intent_id":  idp("当前任务的意图 id（你领到的意图）"),
			"asset_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "凭据所在的资产 id"},
		}, "summary", "evidence", "confidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a credentialItem
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			targets, err := normalizeTargets(a.Targets)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			// Deduplicate active credentials with identical (kind, username, secret)
			// — e.g. when sibling workers share and independently report the same account.
			if existing, merged := t.dedupActiveCredential(a, targets); existing > 0 {
				t.writes.Credentials++
				t.writes.noteValidationAssets(pidList(a.AssetIDs))
				if len(targets) > 0 {
					hosts := make([]string, 0, len(targets))
					for _, tg := range targets {
						if strings.TrimSpace(tg.Host) != "" {
							hosts = append(hosts, tg.Host)
						}
					}
					t.linkReaches(existing, hosts...)
				}
				if merged {
					return actool.Text(fmt.Sprintf("credential already recorded: %d (deduplicated, targets merged)", existing)), nil
				}
				return actool.Text(fmt.Sprintf("credential already recorded: %d (deduplicated)", existing)), nil
			}
			id, err := t.recordLoot(db.KindCredential, a.lootBase, map[string]any{
				"kind": a.Kind, "username": a.Username, "secret": a.Secret, "targets": targets,
				// 探索中由 Agent 发现并登记的凭据一律打不可变污点标记 target-supplied，
				// 防止后续被误当成操作者凭据拿到第三方云平台/IdP 重放触发 Honeytoken 溯源。
				"source": "target-supplied",
			})
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			t.notifyLoot("credential", a.IntentID, id, a.Summary, a.AssetIDs)
			if t.notifyPeerTechnique != nil && !strings.EqualFold(strings.TrimSpace(a.Confidence), db.ConfidenceLow) {
				srcIntent := t.ownerNode
				if parsed := pid(a.IntentID); parsed > 0 {
					srcIntent = parsed
				}
				var hostList []string
				for _, tg := range targets {
					if h := strings.TrimSpace(tg.Host); h != "" {
						hostList = append(hostList, h)
					}
				}
				// Never include a.Secret in peer broadcasts; peers reuse by credential_id.
				t.notifyPeerTechnique(PeerTechniqueEvent{
					Kind:           "credential",
					SourceIntentID: srcIntent,
					FactID:         id,
					Title:          strings.TrimSpace(a.Summary),
					Username:       strings.TrimSpace(a.Username),
					Detail:         strings.TrimSpace(a.Kind),
					Host:           strings.Join(hostList, ","),
				})
			}
			t.writes.Credentials++
			t.writes.noteValidationAssets(pidList(a.AssetIDs))
			// 能登哪 → 图上连一条 reaches（但**不**标 owned：能认证不等于机器已经在手）。
			if len(targets) > 0 {
				hosts := make([]string, 0, len(targets))
				for _, tg := range targets {
					if strings.TrimSpace(tg.Host) != "" {
						hosts = append(hosts, tg.Host)
					}
				}
				t.linkReaches(id, hosts...)
			}
			return actool.Text(fmt.Sprintf("credential recorded: %d", id)), nil
		})
}

// dedupActiveCredential returns (existingID, mergedTargets) when an active
// credential with identical (kind, username, secret) already exists in this
// exploration, merging any newly supplied targets onto the existing node.
func (t *ToolSet) dedupActiveCredential(a credentialItem, targets []db.CredentialTarget) (int64, bool) {
	if t == nil || t.ts == nil {
		return 0, false
	}
	// Let recordLoot handle missing required fields with its standard error messages.
	if strings.TrimSpace(a.Summary) == "" || strings.TrimSpace(a.Evidence) == "" || !db.ValidConfidence(a.Confidence) {
		return 0, false
	}
	kind := strings.ToLower(strings.TrimSpace(a.Kind))
	user := strings.ToLower(strings.TrimSpace(a.Username))
	secret := strings.TrimSpace(a.Secret)
	if secret == "" && user == "" {
		return 0, false
	}
	nodes, err := t.ts.ListByKind(db.KindCredential, 200)
	if err != nil || len(nodes) == 0 {
		return 0, false
	}
	for _, n := range nodes {
		if n == nil || n.State != db.StateLootActive {
			continue
		}
		cur := db.ParseCredential(n)
		curKind := strings.ToLower(strings.TrimSpace(cur.Kind))
		curUser := strings.ToLower(strings.TrimSpace(cur.Username))
		curSecret := strings.TrimSpace(cur.Secret)
		if curKind != kind || curUser != user {
			continue
		}
		if secret != "" {
			if curSecret != secret {
				continue
			}
		} else {
			if curSecret != "" || !strings.EqualFold(strings.TrimSpace(cur.Summary), strings.TrimSpace(a.Summary)) {
				continue
			}
		}
		mergedAny := false
		var payload map[string]any
		if json.Unmarshal(n.Payload, &payload) == nil && payload != nil {
			changed := false
			if len(targets) > 0 {
				beforeCopy := append([]db.CredentialTarget(nil), cur.Targets...)
				merged := append([]db.CredentialTarget(nil), cur.Targets...)
				for _, tg := range targets {
					merged = db.MergeCredentialTarget(merged, tg)
				}
				db.SortCredentialTargets(merged)
				if !credentialTargetsEqual(beforeCopy, merged) {
					payload["targets"] = merged
					changed = true
				}
			}
			// Upgrade confidence/evidence/detail when a subsequent verification
			// supplies stronger confidence or newly verified evidence.
			if confidenceRank(a.Confidence) > confidenceRank(cur.Confidence) {
				payload["confidence"] = strings.ToLower(strings.TrimSpace(a.Confidence))
				changed = true
			}
			if ev := strings.TrimSpace(a.Evidence); ev != "" && strings.TrimSpace(cur.Evidence) == "" {
				payload["evidence"] = ev
				changed = true
			}
			if det := strings.TrimSpace(a.Detail); det != "" && strings.TrimSpace(cur.Detail) == "" {
				payload["detail"] = det
				changed = true
			}
			if changed && t.ts.SetNodePayload(n.ID, db.KindCredential, payload) == nil {
				mergedAny = true
			}
		}
		return n.ID, mergedAny
	}
	return 0, false
}

func credentialTargetsEqual(a, b []db.CredentialTarget) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func confidenceRank(c string) int {
	switch strings.ToLower(strings.TrimSpace(c)) {
	case db.ConfidenceHigh:
		return 3
	case db.ConfidenceMedium:
		return 2
	case db.ConfidenceLow:
		return 1
	default:
		return 0
	}
}

// detectionItem 是一次检测验证的记录。
type detectionItem struct {
	Summary    string            `json:"summary"`
	Technique  string            `json:"technique"`
	Result     string            `json:"result"`
	Detail     string            `json:"detail"`
	Evidence   string            `json:"evidence"`
	Confidence string            `json:"confidence"`
	IntentID   json.RawMessage   `json:"intent_id"`
	AssetIDs   []json.RawMessage `json:"asset_ids"`
}

// reportArtifact 记录一件**我们留在目标上**的东西：webshell、上传的文件、建的账号、计划任务、改过的配置。
//
// 它跟其它战果是反的——据点与凭据记"我们拿到了什么"，它记"我们给客户留下了什么"。
// 没清掉的 webshell 就是留在客户系统上的后门，而交付时也要能说清我们动过什么。
//
// **它不是一道流程要求，是一条信息**：落了东西说一声，仅此而已。工具描述只陈述后果，
// 不排序、不强制——与 report_detection_check 那条反强制条款同调。
func (t *ToolSet) reportArtifact() actool.CoreTool {
	return t.writeExpTool("report_artifact",
		"记一件【你留在目标上】的东西：webshell、上传的工具/脚本、建的账号、计划任务、改过的配置。"+
			"**没清掉的 webshell 是留在客户系统上的后门**，而且交付时说不清我们动过什么——所以落了东西就记一条。"+
			"必须给 evidence（落地/创建的那一行输出）与 confidence（战果同一条证据门）。"+
			"**文件类 locator 必须写目标上的绝对路径**（如 /var/www/html/upload/x.php），url 写访问入口"+
			"（如 http://host/upload/x.php）：绝对路径给清理，URL 给复现。**目标侧标识符（账号/文件名/任务名/服务名）"+
			"必须中性，不得带平台名（BLADE）或项目特征**——客户也会看到这些名字。清掉之后用 mark_artifact_cleared 销账，不要重复 report。",
		obj(map[string]any{
			"summary":    str("一句话：在【哪台主机】的【哪里】放了/建了【什么】"),
			"kind":       str("分类：webshell / upload（上传的文件）/ account（账号）/ scheduled_task / config_change / service / other"),
			"host":       str("落在哪台目标上（域名或 IP）"),
			"locator":    str("具体位置：**文件写目标上的绝对路径**（如 /var/www/html/upload/x.php）/ 账号名 / 任务名 / 注册表键——报告与清理都靠它"),
			"url":        str("访问入口：webshell/上传文件的 URL 或可执行方式（如 http://host/upload/x.php）；文件类尽量填，报告要同时给出绝对路径与访问入口"),
			"cleanup":    str("怎么清（命令或步骤）；写下来，清理的人不用重新推一遍"),
			"state":      str("active（确认还在，默认）| unknown（落了但没确认还在不在）——**别把 unknown 写成 active**"),
			"detail":     str("细节：为什么放它、有没有用上、注意什么"),
			"evidence":   str("【一行】落地/创建时的命令 + 关键输出（必填）"),
			"confidence": str("high（亲手敲过、当场可见）| medium（成功但未复验）| low（据现象推断、尚未确认）"),
			"intent_id":  idp("当前任务的意图 id（你领到的意图）"),
			"asset_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "所在的资产 id"},
		}, "summary", "evidence", "confidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				lootBase
				Kind    string `json:"kind"`
				Host    string `json:"host"`
				Locator string `json:"locator"`
				URL     string `json:"url"`
				Cleanup string `json:"cleanup"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			// 状态**不做归一**：猜错会让"没清"显示成"清了"，那是这本账唯一不能犯的错。
			if s := strings.TrimSpace(a.State); s != "" && !db.ValidArtifactState(s) {
				return actool.Errorf("state 必须是 active | removed | unknown（别把没确认的写成 active，也别把没清的写成 removed）"), nil
			}
			id, err := t.recordLoot(db.KindArtifact, a.lootBase, map[string]any{
				"kind":    db.NormalizeArtifactKind(a.Kind),
				"host":    a.Host,
				"locator": a.Locator,
				"url":     a.URL,
				"cleanup": a.Cleanup,
			})
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			t.writes.Artifacts++
			t.writes.noteValidationAssets(pidList(a.AssetIDs))
			return actool.Text(fmt.Sprintf("artifact recorded: %d", id)), nil
		})
}

// markArtifactCleared 把一件遗留物标成【已清理】。
//
// 与 verify_credential 是同一个形状、同一条理由：**没有清理时的那行输出，"我清掉了"就只是个说法**，
// 而它决定的是"客户系统上还有没有后门"。所以 evidence 必填，与战果的证据门同一条线。
func (t *ToolSet) markArtifactCleared() actool.CoreTool {
	return t.writeExpTool("mark_artifact_cleared",
		"把一件【已记录】的遗留物标成「已清理」。用在：你真的把它删掉/停掉/恢复了，并留下了输出。"+
			"必须给 evidence（清理命令 + 关键输出行）——没有它，「清掉了」只是个说法，而它决定的是客户系统上还有没有后门。"+
			"**只在真的清掉时用**：没清就说没清，不要销账。",
		obj(map[string]any{
			"artifact_id": idp("要销账的遗留物节点 id（report_artifact 回执里的那个数）"),
			"evidence":    str("【一行】清理命令 + 关键输出行（必填）"),
			"note":        str("备注（可省略）：残留、需人工确认的部分等"),
		}, "artifact_id", "evidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				ArtifactID json.RawMessage `json:"artifact_id"`
				Evidence   string          `json:"evidence"`
				Note       string          `json:"note"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			id := pid(a.ArtifactID)
			if id <= 0 {
				return actool.Errorf("artifact_id 必填：要销账哪一件遗留物（report_artifact 的回执里给了）"), nil
			}
			if strings.TrimSpace(a.Evidence) == "" {
				return actool.Errorf("evidence 必填：清理的那一行输出——没有它，「清掉了」只是个说法，而它决定的是客户系统上还有没有后门"), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || node.Kind != db.KindArtifact {
				return actool.Errorf("artifact_id 必须是本任务里的一件遗留物节点"), nil
			}
			var payload map[string]any
			if err := json.Unmarshal(node.Payload, &payload); err != nil || payload == nil {
				payload = map[string]any{}
			}
			payload["removed_evidence"] = strings.TrimSpace(a.Evidence)
			if n := strings.TrimSpace(a.Note); n != "" {
				payload["removed_note"] = n
			}
			if err := t.ts.SetNodePayload(id, db.KindArtifact, payload); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if err := t.ts.SetNodeState(id, db.StateArtifactRemoved); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(fmt.Sprintf("artifact %d marked cleared", id)), nil
		})
}

// reportDetection 记录一次检测验证：这一手做完之后，防御侧有没有响。
//
// 这是本仓唯一一个**主动去问"我们被抓到了吗"**的工具，也是「平台」与「扫描器」的分水岭。
// 三态里 unknown 必须与 not_triggered 分开：**「日志里没这条」和「日志里没有该时段」是两回事**，
// 合成一档就是把"没看见"读成"没拦住"——那时给出的结论比不给更危险。
func (t *ToolSet) reportDetection() actool.CoreTool {
	return t.writeExpTool("report_detection_check",
		"记录一次【检测验证】：你刚做的这一手（按 ATT&CK 技术标），防御侧有没有响。"+
			"三态必须分清：**triggered**=确实响了（有日志/告警为证）、**not_triggered**=确实没响（你查过、该时段确实没有记录）、"+
			"**unknown**=你没法判定（没有日志源、没权限看、时段对不上）——**unknown 不是「没响」**，别把「我没看到」写成「它没拦住」。"+
			"必须给 evidence（你查了哪里、看到了什么）与 confidence；查不出所以然就老实记 unknown。",
		obj(map[string]any{
			"summary":    str("一句话：【这个动作】有没有被【哪一侧的什么】发现"),
			"technique":  str("被验证的 ATT&CK 技术 ID（T#### 或 T####.###；本动作对应哪一手）"),
			"result":     map[string]any{"type": "string", "enum": []string{db.StateDetectionTriggered, db.StateDetectionNotTriggered, db.StateDetectionUnknown}, "description": "triggered=确实响了 / not_triggered=确实没响 / unknown=无从判定（**不是「没响」**）"},
			"detail":     str("细节：查的是哪个日志源/告警平台、时间窗怎么对的、看到了什么"),
			"evidence":   str("【一行】关键证据：查询命令 + 关键输出（或「该时段无记录」这一事实本身）"),
			"confidence": str("high（直接看到日志/告警）/ medium（间接推断）/ low（仅凭现象）"),
			"intent_id":  idp("当前任务的意图 id（你领到的意图）"),
			"asset_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "被测试/被观测的资产 id"},
		}, "summary", "technique", "result", "evidence", "confidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a detectionItem
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			summary := strings.TrimSpace(a.Summary)
			if summary == "" {
				return actool.Errorf("summary 不能为空"), nil
			}
			// 与人工录入共用同一套校验（三态 / 技术 ID / 证据 / 置信度）。
			tech, err := db.ValidateDetectionResult(a.Result, a.Technique, a.Evidence, a.Confidence)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			intent, err := t.writeIntent(a.IntentID)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if intent > 0 {
				node, err := t.ts.GetNode(intent)
				if err != nil || node == nil || node.Kind != db.KindIntent {
					return actool.Errorf("intent_id 必须是本任务的意图（关联任务意图只读）"), nil
				}
			}
			payload := map[string]any{"summary": summary, "technique": tech}
			for k, v := range map[string]string{
				"detail": a.Detail, "evidence": a.Evidence, "confidence": a.Confidence,
			} {
				if s := strings.TrimSpace(v); s != "" {
					payload[k] = s
				}
			}
			// state 就是结果本身：kind='detection' 的三态在 schema 里已经定死，这里不另立一档。
			// 与 fact/finding/战果同一条链，节点与血缘同事务落库。
			id, err := t.ts.AddLinkedNode(db.KindDetection, payload, 6, a.Result, t.worker, pidList(a.AssetIDs), intent, db.RelYields)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			t.writes.Detections++
			t.writes.noteValidationAssets(pidList(a.AssetIDs))
			return actool.Text(fmt.Sprintf("detection check recorded: %d", id)), nil
		})
}

type hintItem struct {
	Text        string            `json:"text"`
	AssetIDs    []json.RawMessage `json:"asset_ids"`
	TrafficRefs []db.TrafficRef   `json:"traffic_refs"`
}

// addOneHint 挂一条 hint 节点(active/human)到探索图,可锚定资产,返回 id。
func (t *ToolSet) addOneHint(it hintItem) (int64, error) {
	if len(it.TrafficRefs) > 0 && !findingTrafficBindingEnabled() {
		return 0, fmt.Errorf("Agent 自动绑定流量已关闭，未保存携带 traffic_refs 的提示；可在系统设置开启，或仅交接文字")
	}
	if strings.TrimSpace(it.Text) == "" {
		return 0, fmt.Errorf("text 不能为空")
	}
	var anchors []int64
	for _, raw := range it.AssetIDs {
		if tid := pid(raw); tid > 0 {
			anchors = append(anchors, tid)
		}
	}
	refs, err := db.NormalizeTrafficRefs(it.TrafficRefs)
	if err != nil {
		return 0, err
	}
	payload := map[string]any{"text": it.Text}
	if len(refs) > 0 {
		payload["traffic_refs"] = refs
	}
	// 唤醒 planner 不在此处逐条做——由 addHint 在整批写完后统一触发一次（带上提示文本），
	// 避免一次 add_hint 多条提示逐条刷屏 planner 的触发行。
	return t.ts.AddNode(db.KindHint, payload, 0, "active", "human", anchors)
}

// consumeHint marks adopted hints as consumed. It exists so a hint can leave the
// planner's active window after being acted on: without this, every hint stays
// active forever and is re-read each round. Consumption is idempotent — an already
// consumed id is reported as skipped, not an error, so a retried batch still succeeds.
func (t *ToolSet) consumeHint() actool.CoreTool {
	return t.writeExpTool("consume_hint",
		"把已采纳的**战略提示**标记为已采纳（consumed），此后它不再出现在态势的 hints 里。\n"+
			"★ 采纳=你已经据它派了意图，或已判断它与现状重复/不适用并在 note 写明理由。\n"+
			"★ 同一轮里派完意图就调用本工具；幂等——已采纳的 id 会列入 skipped，不报错。\n"+
			"★ 只能处理本任务的提示；不要用它删除提示（删除是人的操作）。",
		obj(map[string]any{
			"hint_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "要标记已采纳的提示 id 数组（graph_overview 的 hints）"},
			"note":     str("可选：采纳理由/对应意图 id；不采纳时写清为什么不适用"),
		}, "hint_ids"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("consume_hint 需要任务上下文"), nil
			}
			var a struct {
				HintIDs []json.RawMessage `json:"hint_ids"`
				Note    string            `json:"note"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if len(a.HintIDs) == 0 {
				return actool.Errorf("consume_hint: hint_ids 不能为空"), nil
			}
			consumed := make([]int64, 0, len(a.HintIDs))
			skipped := make([]map[string]string, 0)
			for _, raw := range a.HintIDs {
				id := pid(raw)
				if id <= 0 {
					skipped = append(skipped, map[string]string{"id": "0", "reason": "不是有效的提示 id"})
					continue
				}
				n, err := t.ts.GetNode(id)
				if err != nil {
					skipped = append(skipped, map[string]string{"id": strconv.FormatInt(id, 10), "reason": err.Error()})
					continue
				}
				if n == nil || n.Kind != db.KindHint {
					skipped = append(skipped, map[string]string{"id": strconv.FormatInt(id, 10), "reason": "不存在于本任务或不是提示"})
					continue
				}
				ok, err := t.ts.ConsumeHint(id, a.Note)
				if err != nil {
					skipped = append(skipped, map[string]string{"id": strconv.FormatInt(id, 10), "reason": err.Error()})
					continue
				}
				if !ok {
					skipped = append(skipped, map[string]string{"id": strconv.FormatInt(id, 10), "reason": "已采纳，无需重复标记"})
					continue
				}
				consumed = append(consumed, id)
			}
			return jsonResult(map[string]any{"consumed": consumed, "skipped": skipped})
		})
}

type goalItem struct {
	Text      string `json:"text"`
	VulnClass string `json:"vulnclass"`
	// Acceptance is the machine-readable "done" check for this goal. Optional but
	// strongly recommended: without it prove_goal can only be judged from the
	// planner's own prose, and the planner has no structured "what is still
	// missing" to compare against. Hint-style goals ("拿下后台") stay legal.
	Acceptance string `json:"acceptance"`
}

// addOneGoal 新增一条 goal 节点(open)。目标初始**不**连任务根：起点与目标之间
// 不该有一条"看起来进度已连上"的边；只有真正被事实/漏洞证明时，prove_goal 才会写
// evidence --proves--> goal。origin 取 t.worker(缺省 system):goals 拆解器写入的记
// "goals"、主 agent 运行时记 "human"。唤醒 planner 由 setGoals 在整批写完后统一做。
func (t *ToolSet) addOneGoal(it goalItem) (int64, error) {
	text := strings.TrimSpace(it.Text)
	if text == "" {
		return 0, fmt.Errorf("text 不能为空")
	}
	payload := map[string]any{"text": text}
	if vc := strings.TrimSpace(it.VulnClass); vc != "" {
		payload["vulnclass"] = vc
	}
	if acc := strings.TrimSpace(it.Acceptance); acc != "" {
		payload["acceptance"] = clipLine(acc, 600)
	}
	origin := t.worker
	if origin == "" {
		origin = "system"
	}
	id, err := t.ts.AddNode(db.KindGoal, payload, 0, "open", origin, nil)
	if err != nil {
		return 0, err
	}
	// 目标只保留「起点 → 目标」这条初始派生链；目标与意图之间不再建边。
	if of, _ := t.ts.OriginFactID(); of > 0 && id > 0 {
		_ = t.ts.Link(of, db.RelSpawns, id)
	}
	return id, nil
}

// setGoals 给【本任务】新增探索目标(goal 节点)。既是目标拆解器的提交工具,也是主
// agent 运行时补目标的工具——同一个受管工具,可在 web 端改描述/schema、按 agent 绑定。
func (t *ToolSet) setGoals() actool.CoreTool {
	return writeTool("set_goals",
		"给【本任务】新增探索目标(goal)。目标=最终可交付/可核验的结果,不是攻击步骤或侦察动作。\n"+
			"★优先批量:多个目标放进 goals 数组一次提交,返回 ids 与之等长同序(失败项 id=0,详情见 errors)。单条则省略 goals 直接给顶层 text。\n"+
			"vulnclass 可选:对应漏洞类(如 SQLi/IDOR),业务逻辑类目标留空。目标是否达成由系统判定标记 met,本工具只负责新增。",
		obj(map[string]any{
			"goals":      map[string]any{"type": "array", "description": "【优先用这个】要新增的目标数组,按顺序处理。每个元素:text(必填,一个独立可验证的最终目标)+ vulnclass(可选)+ acceptance(可选,达成判据)。返回 ids 与本数组等长、同序。", "items": map[string]any{"type": "object"}},
			"text":       str("[单条] 一个独立可验证的最终目标"),
			"vulnclass":  str("[单条] 对应漏洞类(若明确),如 SQLi/IDOR;业务逻辑目标可留空"),
			"acceptance": str("[单条] 可选但强烈建议:达成判据(可引用实测值,如「覆盖度>=95%」「存在 high/critical confirmed 漏洞」);写清后 prove_goal 与缺口核对都以它为准"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("set_goals 未启用: ExplorationStore 未初始化"), nil
			}
			var a struct {
				Goals    []goalItem `json:"goals"`
				goalItem            // 单条模式:顶层 text/vulnclass
			}
			_ = json.Unmarshal(in, &a)
			batch := len(a.Goals) > 0
			items := a.Goals
			if !batch {
				items = []goalItem{a.goalItem}
			}

			ids := make([]int64, len(items))
			errs := map[string]string{}
			var addedTexts []string
			for i, it := range items {
				id, err := t.addOneGoal(it)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
				addedTexts = append(addedTexts, strings.TrimSpace(it.Text))
			}
			if len(addedTexts) > 0 {
				// 唤醒 planner(整批一次)。优先 notifyGoal:一次 set_goals 记一条「人新增了
				// N 个目标:…」触发,不逐条刷屏;拆解器/worker 无此回调 → 退回纯 notify(拆解器
				// round-0 连 notify 也没接,即无操作,因为此时 planner 尚未启动)。
				switch {
				case t.notifyGoal != nil:
					t.notifyGoal(addedTexts)
				case t.notify != nil:
					t.notify()
				}
				// 主 agent 运行时新增目标 → 把已完成/暂停的任务拉回 running 继续跑(终态门会
				// 吞掉普通 notify,必须显式复活)。仅 mainagent 接了此回调;拆解器/worker 为 nil。
				if t.resumeTask != nil {
					t.resumeTask()
				}
			}

			if !batch { // 单条:保持原返回
				if e, bad := errs["0"]; bad {
					return actool.Errorf(e), nil
				}
				return actool.Text(fmt.Sprintf("goal added: %d", ids[0])), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		})
}

type constraintItem struct {
	Text string `json:"text"`
	Type string `json:"type"` // allow | deny
}

// addOneConstraint 落一条操作约束到 task_constraints。origin 取 t.worker(缺省 system):
// 拆解器写 "goals"、主 agent 写 "human"。
func (t *ToolSet) addOneConstraint(it constraintItem) (int64, error) {
	text := strings.TrimSpace(it.Text)
	if text == "" {
		return 0, fmt.Errorf("text 不能为空")
	}
	kind := strings.TrimSpace(strings.ToLower(it.Type))
	if kind == "" {
		kind = "deny" // 默认按禁止处理:未标注类型时更保守
	}
	if kind != "allow" && kind != "deny" {
		return 0, fmt.Errorf("type 必须是 allow 或 deny")
	}
	return t.ts.AddConstraint(kind, text, t.worker)
}

// setConstraints 给【本任务】新增操作约束(allow=允许做什么 / deny=禁止做什么)。既是目标
// 拆解器 round-0 抽约束的提交工具,也是主 agent 运行时补约束的工具——同一受管工具,可在 web
// 端改描述/schema、按 agent 绑定。约束会被注入 planner/worker 的系统提示以约束探索边界。
func (t *ToolSet) setConstraints() actool.CoreTool {
	return writeTool("set_constraints",
		"给【本任务】新增操作约束,用来框定探索边界:type=allow(允许做的操作)或 deny(禁止做的操作)。\n"+
			"约束=对『可以/不可以做哪些操作』的规定(如『仅测当前端口,不扫其他端口』『禁止对生产库做写操作』『只允许被动侦察』),不是目标、也不是攻击步骤。\n"+
			"★优先批量:多条放进 constraints 数组一次提交,返回 ids 与之等长同序(失败项 id=0,详情见 errors)。单条则省略 constraints 直接给顶层 text/type。\n"+
			"只登记任务目标/描述里【明确写出】的约束,不要臆造;拿不准类型时用 deny(更保守)。",
		obj(map[string]any{
			"constraints": map[string]any{"type": "array", "description": "【优先用这个】要新增的约束数组,按顺序处理。每个元素:text(必填,一条约束)+ type(allow|deny)。返回 ids 与本数组等长、同序。", "items": map[string]any{"type": "object"}},
			"text":        str("[单条] 一条操作约束的内容"),
			"type":        str("[单条] allow(允许)或 deny(禁止);缺省按 deny 处理"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("set_constraints 未启用: ExplorationStore 未初始化"), nil
			}
			var a struct {
				Constraints    []constraintItem `json:"constraints"`
				constraintItem                  // 单条模式:顶层 text/type
			}
			_ = json.Unmarshal(in, &a)
			batch := len(a.Constraints) > 0
			items := a.Constraints
			if !batch {
				items = []constraintItem{a.constraintItem}
			}
			ids := make([]int64, len(items))
			errs := map[string]string{}
			for i, it := range items {
				id, err := t.addOneConstraint(it)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
			}
			if !batch { // 单条:保持简单返回
				if e, bad := errs["0"]; bad {
					return actool.Errorf(e), nil
				}
				return actool.Text(fmt.Sprintf("constraint added: %d", ids[0])), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		})
}

func (t *ToolSet) addHint() actool.CoreTool {
	return t.writeExpTool("add_hint", "把人类/主 agent 的战略提示挂到探索图，规划者下次生成意图时会读到它。\n"+
		"★优先批量：多条提示放进 hints 数组一次提交（比逐条调用省往返）。返回 ids 数组，与 hints 等长同序（失败项 id=0，详情见 errors）。单条则省略 hints 直接给顶层 text。",
		obj(map[string]any{
			"hints":        map[string]any{"type": "array", "description": "【优先用这个】要新增的提示数组，按顺序处理。每个元素字段同下方顶层字段（text/asset_ids/traffic_refs）。返回 ids 与本数组等长、同序。", "items": obj(map[string]any{"text": str("提示内容"), "asset_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}, "traffic_refs": HintTrafficSchema()})},
			"text":         str("[单条] 提示内容，如'重点挖认证后接口'"),
			"traffic_refs": HintTrafficSchema(),
			"asset_ids":    map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "锚定的资产 id（可选，0/1/多个）"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Hints    []hintItem `json:"hints"`
				hintItem            // 单条模式：顶层 text/asset_ids
			}
			_ = json.Unmarshal(in, &a)
			batch := len(a.Hints) > 0
			items := a.Hints
			if !batch {
				items = []hintItem{a.hintItem}
			}

			ids := make([]int64, len(items))
			errs := map[string]string{}
			var addedTexts []string
			for i, it := range items {
				id, err := t.addOneHint(it)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
				addedTexts = append(addedTexts, strings.TrimSpace(it.Text))
			}
			if len(addedTexts) > 0 {
				// 唤醒 planner（整批一次）。优先 notifyHint：一次 add_hint 记一条「人新增了
				// N 条战略提示：…」触发，让 planner 明确"本轮由新增 hint 触发"并看到提示内容；
				// 未接该回调时退回纯 notify（bare wake，hint 仍折在图里供其自行读取）。
				switch {
				case t.notifyHint != nil:
					t.notifyHint(addedTexts)
				case t.notify != nil:
					t.notify()
				}
			}

			if !batch { // 单条：保持原返回
				if e, bad := errs["0"]; bad {
					return actool.Errorf(e), nil
				}
				return actool.Text(fmt.Sprintf("hint added: %d", ids[0])), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		})
}

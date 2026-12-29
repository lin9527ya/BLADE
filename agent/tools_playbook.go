package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
)

// 指纹打法库（agent 侧）：打穿目标后沉淀「目标指纹 → 攻击手法」，后来人按指纹命中后
// 直接复用验证路径。它和 company_knowledge 的分工见 db/playbooks.go 的包注释。
//
// 三个工具：
//   - lookup_playbooks：按资产 id / 指纹查打法（worker/planner/main 都用）；
//   - record_playbook：沉淀一张卡片（playbook agent 自动调用；planner 可手动补记）；
//   - record_playbook_feedback：实战结果回流（worked/failed），卡片按成功率排序。

const playbookFingerprintSchemaDesc = "指纹对象：technologies(数组)、favicon_mmh3、service_name、port、page_title。" +
	"优先传 asset_ids，让平台从资产库取真实指纹；手填只用于库里没有的记录。"

func fingerprintFromAssets(base db.PlaybookFingerprint, assets []*db.Asset) db.PlaybookFingerprint {
	fp := base
	for _, a := range assets {
		if a == nil {
			continue
		}
		fp.Technologies = append(fp.Technologies, a.Technologies...)
		if fp.FaviconMMH3 == "" {
			fp.FaviconMMH3 = a.FaviconMMH3
		}
		if fp.ServiceName == "" {
			fp.ServiceName = a.ServiceName
		}
		if fp.Port == 0 && a.Port != nil {
			fp.Port = *a.Port
		}
		if fp.PageTitle == "" {
			fp.PageTitle = a.PageTitle
		}
	}
	return fp.Normalize()
}

const (
	// 常驻上下文/Worker 启动提示里的打法索引按字符预算展开，而不是只读固定 2 张卡：
	// 打法库会随任务增长，命中多少就尽量展示多少；超出预算时由模型用 lookup_playbooks
	// 按资产/指纹/limit 继续翻。
	playbookIndexMaxRunes      = 6000
	playbookBriefMaxRunes      = 3000
	playbookBriefStepsRunes    = 6000
	playbookBriefEvidenceRunes = 1500
)

// playbookLines 给常驻索引用的一行式（空 = 不注入）。不再固定只取 2 张：命中
// 多少张就按渲染预算尽量展开，给规划者/worker 一个随库增长的可见索引。
func (t *ToolSet) playbookLines() []string {
	if t == nil || t.as == nil || t.taskID <= 0 {
		return nil
	}
	matches, err := t.as.MatchPlaybooksForTask(t.taskID, 0)
	if err != nil || len(matches) == 0 {
		return nil
	}
	return renderPlaybookMatchLines(matches, playbookIndexMaxRunes)
}

// renderPlaybookMatchLines 把匹配列表压成带字符预算的紧凑行；放不下时追加一条
// 可操作的溢出提示，而不是静默丢掉后面的卡片。
func renderPlaybookMatchLines(matches []db.PlaybookMatch, maxRunes int) []string {
	if len(matches) == 0 {
		return nil
	}
	out := make([]string, 0, len(matches))
	used := 0
	for i, m := range matches {
		line := clipLine(renderPlaybookLine(m), 150)
		cost := utf8.RuneCountInString(line) + 4
		if len(out) > 0 && maxRunes > 0 && used+cost > maxRunes {
			out = append(out, fmt.Sprintf("…另有 %d 张匹配打法/技巧未展开（共 %d 张）：用 lookup_playbooks(asset_id=<资产>, limit=%d) 查全部", len(matches)-i, len(matches), len(matches)))
			break
		}
		out = append(out, line)
		used += cost
	}
	return out
}

// renderPlaybookLine 把一张卡片压成态势里的一行（与 company_knowledge 同一条纪律：
// 它是"别忘了历史打法"的提示，不是完整步骤——完整内容用 lookup_playbooks 取）。
func renderPlaybookLine(m db.PlaybookMatch) string {
	fp := m.Fingerprint.Normalize()
	var fpParts []string
	if len(fp.Technologies) > 0 {
		fpParts = append(fpParts, strings.Join(fp.Technologies, "/"))
	}
	if fp.FaviconMMH3 != "" {
		fpParts = append(fpParts, "favicon "+fp.FaviconMMH3)
	}
	if fp.ServiceName != "" {
		if fp.Port > 0 {
			fpParts = append(fpParts, fmt.Sprintf("%s:%d", fp.ServiceName, fp.Port))
		} else {
			fpParts = append(fpParts, fp.ServiceName)
		}
	}
	stats := "尚无实战反馈"
	if total := m.Successes + m.Failures; total > 0 {
		stats = fmt.Sprintf("成功 %d/%d", m.Successes, total)
	}
	label := fmt.Sprintf("[打法 #%d]", m.ID)
	if m.CardKind == db.PlaybookCardTechnique {
		label = fmt.Sprintf("[技巧 #%d]", m.ID)
	}
	line := label + " " + clipKnowledge(m.Title, 80)
	if len(fpParts) > 0 {
		line += "（指纹 " + strings.Join(fpParts, " · ") + " · " + stats + "）"
	} else {
		line += "（" + stats + "）"
	}
	if len(m.Barriers) > 0 {
		line += " [障碍 " + strings.Join(m.Barriers, "/") + "]"
	}
	if m.Summary != "" {
		line += " — " + clipKnowledge(m.Summary, 120)
	}
	return line
}

// playbookIntentMeta 读取自动验证意图 payload 中的卡片锚点。
func playbookIntentMeta(intent *db.Node) (intentKind string, playbookID int64) {
	if intent == nil || len(intent.Payload) == 0 {
		return "", 0
	}
	var p struct {
		IntentKind string `json:"intent_kind"`
		PlaybookID int64  `json:"playbook_id"`
	}
	if json.Unmarshal(intent.Payload, &p) != nil {
		return "", 0
	}
	return strings.TrimSpace(p.IntentKind), p.PlaybookID
}

// playbookValidationBrief 为「平台按指纹命中自动触发」的验证意图定向加载卡片：
// 直接给完整步骤（预算内）、明确必须回报 record_playbook_feedback，并把卡片 id
// 固化为这次验证的反馈对象，避免 worker 验证完只写事实不回流统计。
func (t *ToolSet) playbookValidationBrief(playbookID int64) string {
	if playbookID <= 0 {
		return "\n\n【自动打法验证（代码持有守则）】本意图缺少 playbook_id，无法加载对应打法；请直接结束本意图并说明。"
	}
	p, err := t.as.GetPlaybook(playbookID)
	if err != nil || p == nil || p.Status != db.PlaybookStatusActive {
		return fmt.Sprintf("\n\n【自动打法验证（代码持有守则）】指定打法卡 #%d 已不存在或已废弃，本意图无需继续验证；请直接结束并说明。", playbookID)
	}
	total := p.Successes + p.Failures
	label := fmt.Sprintf("[打法 #%d]", p.ID)
	guard := "本意图由平台在目标指纹确认后自动触发。下面这张卡片是同类指纹目标上验证过的打法，**先确认确实是同一族**（同产品/同版本/同入口形态/同障碍）再按步骤实际触发；不是同一族就停止并回报 not_applicable/inconclusive，不要硬套——套错比不套更贵，历史命中不是漏洞结论。"
	if db.NormalizePlaybookCardKind(p.CardKind) == db.PlaybookCardTechnique {
		label = fmt.Sprintf("[技巧 #%d]", p.ID)
		guard = "本意图由平台在目标指纹确认后自动触发。下面这张是同类场景下的**过程技巧卡**（不是完整利用链）。先核对当前障碍/指纹/现象是否一致，再按步骤实际验证；不要把局部绕过当成已打穿的完整打法，也不要把历史命中当成当前目标必然有洞。"
	}
	head := fmt.Sprintf("%s %s（技术 %s · 成功 %d/%d）", label, clipKnowledge(p.Title, 80), p.TechniqueKey, p.Successes, total)
	if len(p.Barriers) > 0 {
		head = fmt.Sprintf("%s %s（技术 %s · 障碍 %s · 成功 %d/%d）", label, clipKnowledge(p.Title, 80), p.TechniqueKey, strings.Join(p.Barriers, "/"), p.Successes, total)
	}
	body := head + "\n" + clipBlock(p.Steps, playbookBriefStepsRunes)
	if ev := strings.TrimSpace(p.Evidence); ev != "" {
		body += "\n\n【原始证据（脱敏）】\n" + clipBlock(ev, playbookBriefEvidenceRunes)
	}
	return "\n\n【命中打法自动验证（代码持有守则）】\n" + guard + "\n" +
		FenceUntrusted("打法卡片", body) +
		fmt.Sprintf("\n本意图的验证对象就是打法 #%d。完成后**必须**调用 record_playbook_feedback(playbook_id=%d, outcome=\"worked\"|\"failed\"|\"inconclusive\"|\"not_applicable\", note=...)：worked=按卡片在当前资产验证成功；failed=同族目标上验证失败/被拦（说明打法可能过期或需修正）；inconclusive=未试成/环境阻塞无法判断；not_applicable=目标与卡片不同族（版本/入口/障碍等前置不匹配）——不要把不适用记成 failed。note 写清目标差异或失败原因。若实测打出漏洞或可复用局部技巧，仍照常用 report_finding / record_technique 上报；若卡片步骤被截断，可用 lookup_playbooks(playbook_id=%d) 取完整内容。", p.ID, p.ID, p.ID)
}

// playbookBriefForIntent 在领取意图时**主动推送**命中的同族打法。
//
// 两条路径：
//   - 自动触发的 playbook_validation 意图：定向加载显式 playbook_id 的完整步骤，
//     并强制以 record_playbook_feedback 回流结果（让同一指纹越打越聪明）。
//   - 普通意图：按意图资产指纹列出**所有**命中卡片的紧凑索引（按字符预算裁剪），
//     同时把最强一张的步骤作为立即进场起点；其余卡片由自动验证意图分别覆盖，
//     不再固定只读 1–2 张卡。
//
// 卡片是**模型据别的目标写出来的**（可能夹带目标页面文字），因此整体进围栏；
// "先确认同族"的守则由代码持有，编辑默认正文删不掉。
func (t *ToolSet) playbookBriefForIntent(intent *db.Node) string {
	if t == nil || t.as == nil || intent == nil {
		return ""
	}
	intentKind, pinnedPlaybookID := playbookIntentMeta(intent)
	if pinnedPlaybookID > 0 || intentKind == PlaybookValidationIntentKind {
		return t.playbookValidationBrief(pinnedPlaybookID)
	}
	ids := intentAssetIDs(intent)
	if len(ids) == 0 {
		return ""
	}
	assets, err := t.as.GetByIDs(ids)
	if err != nil || len(assets) == 0 {
		return ""
	}
	fp := fingerprintFromAssets(db.PlaybookFingerprint{}, assets)
	if fp.Key() == (db.PlaybookFingerprint{}).Key() {
		return "" // 资产上没有任何指纹可用：不推送，避免把无关卡片塞进每条意图
	}
	matches, err := t.as.MatchPlaybooks(fp, 0)
	if err != nil || len(matches) == 0 {
		return ""
	}
	m := matches[0]
	total := m.Successes + m.Failures
	label := fmt.Sprintf("[打法 #%d]", m.ID)
	guard := "下面这张卡片是同类指纹目标上验证过的打法。**先确认确实是同一族**（同产品/同版本/同入口形态）再套用；不是同一族就当新目标，不要硬套——套错比不套更贵。"
	if m.CardKind == db.PlaybookCardTechnique {
		label = fmt.Sprintf("[技巧 #%d]", m.ID)
		guard = "下面这张是同类场景下的**过程技巧卡**（不是完整利用链）。先核对当前障碍/指纹/现象是否一致，再按步骤验证；不要把局部绕过当成已打穿的完整打法。"
	}
	head := fmt.Sprintf("%s %s（技术 %s · 成功 %d/%d）", label, clipKnowledge(m.Title, 80), m.TechniqueKey, m.Successes, total)
	if len(m.Barriers) > 0 {
		head = fmt.Sprintf("%s %s（技术 %s · 障碍 %s · 成功 %d/%d）", label, clipKnowledge(m.Title, 80), m.TechniqueKey, strings.Join(m.Barriers, "/"), m.Successes, total)
	}
	indexLines := renderPlaybookMatchLines(matches, playbookBriefMaxRunes)
	var index strings.Builder
	index.WriteString("【同族打法索引（本意图资产指纹命中，按强度排序）】")
	for _, line := range indexLines {
		index.WriteString("\n  · " + line)
	}
	body := head + "\n" + clipBlock(m.Steps, playbookBriefStepsRunes)
	return "\n\n【同族打法（代码持有守则）】\n" + guard + "\n" + index.String() + "\n" +
		FenceUntrusted("当前优先打法卡片", body) +
		"\n先按上面最强的卡片验证；其余命中卡不要在当前意图里逐张硬套——系统会按命中卡片生成各自的自动验证意图，或用 lookup_playbooks 取完整步骤后再派。每验证一张都要用 record_playbook_feedback 回报 worked/failed/inconclusive/not_applicable（带 playbook_id），卡片靠成功率与置信度排序。"
}

// lookupPlaybooks 按资产 id 或指纹检索匹配的历史打法，并可按障碍/关键词检索过程技巧卡。
func (t *ToolSet) lookupPlaybooks() actool.CoreTool {
	return readTool("lookup_playbooks",
		"查【指纹打法库】：遇到可识别的技术栈/CMS/中间件/登录口时，先看历史上有没有在同类指纹上打穿过的完整打法；遇到 WAF/CDN/人机验证/限速等障碍时，传 barriers（如 [\"waf\"]）或 q 查同类绕过技巧卡。\n"+
			"优先传 asset_id（平台从资产库取真实指纹）；没有资产时可直接传 technologies/favicon_mmh3/service_name/port，或只传 barriers/q 查技巧卡。\n"+
			"返回 fingerprint、matches（按指纹匹配的卡片，含 card_kind/barriers）与 technique_matches（按 barrier/q 匹配的技巧卡）。**先确认指纹/障碍仍然匹配**，再按步骤验证；用完用 record_playbook_feedback 回报结果。\n"+
			"它是先验不是结论：历史打法命中不等于目标一定有洞/仍可绕过，仍要实际触发；完整打法（exploit）与过程技巧（technique）不要混用。",
		obj(map[string]any{
			"asset_id":     idp("资产 id（优先；平台从该资产读 technologies/favicon/port 等指纹）"),
			"playbook_id":  idp("可选：按打法 id 直接取完整卡片（自动验证意图/已知卡片 id 时用）"),
			"technologies": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "技术栈（可选，如 [\"wordpress\",\"php\"]）"},
			"favicon_mmh3": str("favicon MMH3 哈希（可选，最强信号）"),
			"service_name": str("服务名（可选，如 http/https/ssh）"),
			"port":         intp("端口（可选，如 443）"),
			"page_title":   str("页面标题（可选，弱信号）"),
			"barriers":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "障碍标签（可选）：waf/cdn/captcha/rate_limit/auth/tls/other 等；用于匹配技巧卡"},
			"q":            str("关键词（可选）：在技巧卡标题/摘要/步骤/手法键中搜索，例如 \"cloudflare\" / \"编码绕过\""),
			"kind":         str("可选过滤：exploit=只看完整打法，technique=只看技巧卡"),
			"limit":        intp("返回上限，默认 3（每类最多该值）"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("lookup_playbooks 未启用: AssetStore 未初始化"), nil
			}
			var a struct {
				AssetID      json.RawMessage `json:"asset_id"`
				PlaybookID   json.RawMessage `json:"playbook_id"`
				Technologies []string        `json:"technologies"`
				FaviconMMH3  string          `json:"favicon_mmh3"`
				ServiceName  string          `json:"service_name"`
				Port         int             `json:"port"`
				PageTitle    string          `json:"page_title"`
				Barriers     []string        `json:"barriers"`
				Q            string          `json:"q"`
				Kind         string          `json:"kind"`
				Limit        int             `json:"limit"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			kindFilter := strings.ToLower(strings.TrimSpace(a.Kind))
			if kindFilter != "" && kindFilter != db.PlaybookCardExploit && kindFilter != db.PlaybookCardTechnique {
				return actool.Errorf("kind 只能是 exploit 或 technique"), nil
			}
			if pbID := pid(a.PlaybookID); pbID > 0 {
				card, err := t.as.GetPlaybook(pbID)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if card == nil || card.Status != db.PlaybookStatusActive {
					return actool.Errorf(fmt.Sprintf("打法 #%d 不存在或已废弃", pbID)), nil
				}
				t.as.TouchPlaybookUses([]int64{pbID})
				return jsonResult(map[string]any{
					"fingerprint": card.Fingerprint, "matches": []db.PlaybookMatch{{Playbook: *card, Score: 0}}, "count": 1,
					"technique_matches": []db.PlaybookMatch{}, "technique_count": 0,
					"note": "按 playbook_id 直接返回的完整卡片；先在当前目标核对指纹/障碍一致再按 steps 验证，完成后用 record_playbook_feedback 回报结果。",
				})
			}
			fp := db.PlaybookFingerprint{
				Technologies: a.Technologies, FaviconMMH3: a.FaviconMMH3,
				ServiceName: a.ServiceName, Port: a.Port, PageTitle: a.PageTitle,
			}
			assetID := pid(a.AssetID)
			var assetView map[string]any
			if assetID > 0 {
				var assets []*db.Asset
				var err error
				if t.taskID > 0 {
					assets, err = t.as.GetByIDsInScope(t.taskID, []int64{assetID})
				} else {
					assets, err = t.as.GetByIDs([]int64{assetID})
				}
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if len(assets) == 0 {
					return actool.Errorf(fmt.Sprintf("asset_id=%d 不在本任务范围内或不存在", assetID)), nil
				}
				fp = fingerprintFromAssets(fp, assets)
				assetView = map[string]any{
					"id": assets[0].ID, "type": assets[0].Type, "url": assets[0].URL,
					"domain": assets[0].Domain, "technologies": assets[0].Technologies,
					"favicon_mmh3": assets[0].FaviconMMH3, "port": assets[0].Port,
				}
			}
			fp = fp.Normalize()
			barriers := db.NormalizePlaybookBarriers(a.Barriers)
			q := strings.TrimSpace(a.Q)
			hasFP := len(fp.Technologies) > 0 || fp.FaviconMMH3 != "" || fp.ServiceName != ""
			if !hasFP && len(barriers) == 0 && q == "" {
				return actool.Errorf("没有可用的查询条件：传 asset_id，或至少给 technologies/favicon_mmh3/service_name 之一；查绕过技巧可传 barriers 或 q"), nil
			}
			limit := a.Limit
			if limit <= 0 {
				limit = 3
			}
			matches := []db.PlaybookMatch{}
			var err error
			if hasFP {
				matches, err = t.as.MatchPlaybooks(fp, limit)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if kindFilter != "" {
					filtered := matches[:0]
					for _, m := range matches {
						if (kindFilter == db.PlaybookCardTechnique) == (m.CardKind == db.PlaybookCardTechnique) {
							filtered = append(filtered, m)
						}
					}
					matches = filtered
				}
			}
			techniqueMatches := []db.PlaybookMatch{}
			if len(barriers) > 0 || q != "" || kindFilter == db.PlaybookCardTechnique {
				techniqueMatches, err = t.as.MatchTechniquePlaybooks(barriers, q, fp.Technologies, limit)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
			}
			ids := make([]int64, 0, len(matches)+len(techniqueMatches))
			seen := map[int64]bool{}
			for _, m := range matches {
				if !seen[m.ID] {
					seen[m.ID] = true
					ids = append(ids, m.ID)
				}
			}
			for _, m := range techniqueMatches {
				if !seen[m.ID] {
					seen[m.ID] = true
					ids = append(ids, m.ID)
				}
			}
			if len(ids) > 0 {
				t.as.TouchPlaybookUses(ids)
			}
			out := map[string]any{
				"fingerprint": fp, "matches": matches, "count": len(matches),
				"technique_matches": techniqueMatches, "technique_count": len(techniqueMatches),
				"note": "匹配只是先验：先确认目标指纹/障碍与卡片一致，再按 steps 实际验证（完整打法 exploit 与过程技巧 technique 分开看）；" +
					"验证后用 record_playbook_feedback 回报 worked/failed/inconclusive/not_applicable。空结果不代表目标安全。",
			}
			if len(barriers) > 0 {
				out["barriers"] = barriers
			}
			if assetView != nil {
				out["asset"] = assetView
			}
			return jsonResult(out)
		})
}

// recordPlaybook 沉淀一张打法卡片。
func (t *ToolSet) recordPlaybook() actool.CoreTool {
	return writeTool("record_playbook",
		"把一次真实可复用的方法沉淀成打法卡片：目标指纹 + 攻击手法 + 步骤 + 证据。\n"+
			"card_kind=exploit（默认）记录完整利用链；card_kind=technique 记录过程技巧（绕过 CDN/WAF/人机验证/限速/登录墙、参数编码/入口发现/局部验证等，**不要求打穿目标或拿到 shell**），technique 必须给 barriers。\n"+
			"confidence 必须 high：指本任务内实测可复现（完整链路，或有前后对照回显/请求证据的绕过/验证技巧），不要求拿到 shell；只是猜测/未复验（medium/low）不写。\n"+
			"指纹优先由 asset_ids 从资产库取（不要凭空写技术栈）。同 (指纹, 手法) 会更新已有卡片而不是重复创建；已有 exploit 卡不会被 technique 覆盖降级。\n"+
			"**脱敏**：不写凭据、token、cookie、客户域名/IP、人员信息；主机名用占位符，路径与 payload 可保留。\n"+
			"步骤要能换一个同指纹/同场景的目标照着做：识别线索/障碍 → 验证 → 利用/绕过 → 落地/结果 → 坑与失败分支。",
		obj(map[string]any{
			"title":         str("打法名（一句话，如「WordPress + WP File Manager 插件 → 未授权上传 getshell」或「Cloudflare 5 秒盾 → 编码绕过」）"),
			"summary":       str("一行式：适用条件 + 效果"),
			"card_kind":     str("exploit（完整利用链，默认）| technique（过程/绕过技巧，不要求打穿目标）"),
			"barriers":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "障碍标签（technique 必填至少一个）：waf/cdn/captcha/rate_limit/auth/tls/other"},
			"technique_key": str("手法 slug（如 shiro-rememberme-deser）；留空由 title 归一，用于去重"),
			"steps":         str("完整步骤（Markdown）：识别线索/障碍→验证→利用/绕过→落地/结果→提权/横向→坑/失败分支"),
			"evidence":      str("原始证据（必填）：证明本次真实走通/绕过成功的命令/请求与关键回显（脱敏后）；技巧卡写明前后对照"),
			"confidence":    str("必须 high（本次实测可复现的证据；不要求拿到 shell）；medium/low 不收"),
			"fingerprint": map[string]any{
				"type": "object", "description": playbookFingerprintSchemaDesc,
				"properties": map[string]any{
					"technologies": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "技术栈（小写，如 wordpress/php/shiro）"},
					"favicon_mmh3": str("favicon MMH3 哈希（最强信号）"),
					"service_name": str("服务名（如 http/https/ssh）"),
					"port":         intp("端口"),
					"page_title":   str("页面标题（弱信号）"),
				},
			},
			"asset_ids":      map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "被攻陷目标的资产 id（平台据此取真实指纹，强烈建议传）"},
			"source_task_id": str("来源任务 id（可回溯）"),
			"source_node_id": idp("来源据点节点 id（report_foothold 返回的那个数）"),
			"source_company": str("来源客户名（审计用；留空时按 source_task_id 自动补）"),
		}, "title", "steps", "evidence", "confidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("record_playbook 未启用: AssetStore 未初始化"), nil
			}
			var a struct {
				Title         string                 `json:"title"`
				Summary       string                 `json:"summary"`
				CardKind      string                 `json:"card_kind"`
				Barriers      []string               `json:"barriers"`
				TechniqueKey  string                 `json:"technique_key"`
				Steps         string                 `json:"steps"`
				Evidence      string                 `json:"evidence"`
				Confidence    string                 `json:"confidence"`
				Fingerprint   db.PlaybookFingerprint `json:"fingerprint"`
				AssetIDs      []json.RawMessage      `json:"asset_ids"`
				SourceTaskID  string                 `json:"source_task_id"`
				SourceNodeID  json.RawMessage        `json:"source_node_id"`
				SourceCompany string                 `json:"source_company"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if db.NormalizeConfidence(a.Confidence) != db.ConfidenceHigh {
				return actool.Errorf("confidence 必须是 high：只沉淀本次实测可复现（有请求/命令/回显证据）的方法，不要求拿到 shell"), nil
			}
			if strings.TrimSpace(a.Evidence) == "" {
				return actool.Errorf("evidence 必填：给出证明本次真实走通/绕过成功的命令/请求与关键回显"), nil
			}
			cardKind, err := db.ParsePlaybookCardKind(a.CardKind)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			barriers := db.NormalizePlaybookBarriers(a.Barriers)
			if cardKind == db.PlaybookCardTechnique && len(barriers) == 0 {
				return actool.Errorf("card_kind=technique 需要至少一个 barriers（如 waf/cdn/captcha/rate_limit/auth/tls/other）"), nil
			}
			ids := pidList(a.AssetIDs)
			fp := a.Fingerprint.Normalize()
			var assets []*db.Asset
			if len(ids) > 0 {
				var err error
				if t.taskID > 0 {
					assets, err = t.as.GetByIDsInScope(t.taskID, ids)
				} else {
					assets, err = t.as.GetByIDs(ids)
				}
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				fp = fingerprintFromAssets(fp, assets) // 库里的真实指纹优先/补齐
			}
			if len(fp.Technologies) == 0 && fp.FaviconMMH3 == "" && fp.ServiceName == "" {
				return actool.Errorf("指纹为空：传 asset_ids，或在 fingerprint 里给 technologies/favicon_mmh3/service_name"), nil
			}
			taskID := t.taskID
			sourceTask := strings.TrimSpace(a.SourceTaskID)
			if sourceTask == "" && taskID > 0 {
				sourceTask = strconv.FormatInt(taskID, 10)
			}
			// 卡片跨客户复用：把来源任务的 host/根域和本次涉及资产的标识作为
			// 敏感词交给落库层做确定性替换，避免客户域名/IP 被模型漏删。
			terms := t.as.SensitiveTermsForTask(taskID)
			if sourceID, _ := strconv.ParseInt(sourceTask, 10, 64); sourceID > 0 && sourceID != taskID {
				terms = append(terms, t.as.SensitiveTermsForTask(sourceID)...)
			}
			for _, asset := range assets {
				terms = append(terms, asset.Domain, asset.RootDomain, asset.IP)
				if asset.URL != "" {
					if u, err := url.Parse(asset.URL); err == nil {
						terms = append(terms, u.Hostname())
					}
				}
			}
			company := strings.TrimSpace(a.SourceCompany)
			if company == "" {
				forCompany := taskID
				if forCompany <= 0 {
					forCompany, _ = strconv.ParseInt(sourceTask, 10, 64)
				}
				company = t.as.TaskCompanyName(forCompany)
			}
			card := db.Playbook{
				Fingerprint: fp, TechniqueKey: a.TechniqueKey, Title: a.Title, Summary: a.Summary,
				Steps: a.Steps, Evidence: a.Evidence, Confidence: db.ConfidenceHigh,
				CardKind: cardKind, Barriers: barriers,
				SourceTaskID: sourceTask, SourceNodeID: pid(a.SourceNodeID), SourceCompany: company,
			}
			redacted := db.SanitizePlaybookFields(&card, terms)
			saved, inserted, err := t.as.UpsertPlaybookWithTerms(card, terms)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(map[string]any{
				"playbook_id": saved.ID, "inserted": inserted, "revision": saved.Revision,
				"fingerprint": saved.Fingerprint, "technique_key": saved.TechniqueKey,
				"card_kind": saved.CardKind, "barriers": saved.Barriers,
				"redacted": redacted,
				"note": "已入打法库（全局）。同一指纹/手法再次沉淀会更新这张卡而不是重复创建；" +
					"敏感信息已由落库层自动脱敏，旧版本可从卡片历史恢复。",
			})
		})
}

// recordTechnique 让 worker 在**未打穿目标**时也能即时上报一条实测有效的绕过/中间技巧。
// 它写一条结构化 observation fact，立即通过 notifyPeerTechnique 广播给本任务内其他正在运行的
// 同伴 Worker，并由调度层的 on_tool_call 触发器唤醒 playbook agent 核对 trace 后沉淀为技巧卡。
func (t *ToolSet) recordTechnique() actool.CoreTool {
	return t.writeExpTool("record_technique",
		"记录一条**中途得来的可复用技巧**（不要求打穿目标、不要求拿到 shell 或达成 goal）：绕过 CDN/WAF/Cloudflare/人机验证/验证码/限速/登录墙、参数/编码变形、入口/指纹发现或局部验证方法等。\n"+
			"调用后会**立即实时广播给本任务内所有并发在跑的同伴 Worker**（避免同伴重复攻克同一障碍），同时唤醒打法沉淀 agent 核对并沉淀为技巧卡（card_kind=technique）。\n"+
			"若已拿到可复用的 Cookie（如 cf_clearance/登录态）或配套请求头（如 User-Agent/绕过头），请传 session（与可选 headers、host），平台会自动写入任务级共享会话，同伴直接调用 http_request(session=...) 即可复用。\n"+
			"只报真实观察到的：必须给 evidence（前后对照请求/命令/关键回显）与 steps；只是猜测/未验证不要报。一条技巧只报一次，已有技巧不要重复报。",
		obj(map[string]any{
			"title":         str("【必填】一句话技巧名（如「Cloudflare 挑战绕过 → 共享 cf_bypass 会话」）"),
			"barriers":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "【必填】障碍标签：waf/cdn/captcha/rate_limit/auth/tls/other（可多个）"},
			"technique_key": str("可选：手法 slug，同一技巧去重用"),
			"summary":       str("可选：一行适用条件 + 效果"),
			"before":        str("可选：被拦截/受阻时的现象（状态码/页面/规则回显）"),
			"after":         str("可选：绕过后的可观测变化（状态码/正文/头/可访问资源）"),
			"steps":         str("【必填】怎么绕过的可复用步骤"),
			"evidence":      str("【必填】前后对照的原始证据：请求/命令与关键回显"),
			"session":       str("可选：可复用的任务级共享 HTTP 会话名（如 cf_bypass / admin）；填写后同伴可用 http_request(session=...) 直接复用"),
			"host":          str("可选：配合 session/headers 生效的目标主机名（如 target.com，默认 *）"),
			"headers":       map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "可选：配套请求头（如 {\"User-Agent\": \"...\", \"Cookie\": \"cf_clearance=...\"}）；提供 session 时自动持久化到共享会话"},
			"asset_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "相关资产 id（可选）"},
			"intent_id":     idp("当前意图 id（你领到的意图；默认取当前运行意图）"),
		}, "title", "barriers", "steps", "evidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Title        string            `json:"title"`
				Barriers     []string          `json:"barriers"`
				TechniqueKey string            `json:"technique_key"`
				Summary      string            `json:"summary"`
				Before       string            `json:"before"`
				After        string            `json:"after"`
				Steps        string            `json:"steps"`
				Evidence     string            `json:"evidence"`
				Session      string            `json:"session"`
				Host         string            `json:"host"`
				Headers      map[string]string `json:"headers"`
				AssetIDs     []json.RawMessage `json:"asset_ids"`
				IntentID     json.RawMessage   `json:"intent_id"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			title := strings.TrimSpace(a.Title)
			steps := strings.TrimSpace(a.Steps)
			evidence := strings.TrimSpace(a.Evidence)
			barriers := db.NormalizePlaybookBarriers(a.Barriers)
			if title == "" {
				return actool.Errorf("title 必填"), nil
			}
			if len(barriers) == 0 {
				return actool.Errorf("barriers 必填至少一个（waf/cdn/captcha/rate_limit/auth/tls/other）"), nil
			}
			if steps == "" {
				return actool.Errorf("steps 必填：写清怎么绕过的可复用步骤"), nil
			}
			if evidence == "" {
				return actool.Errorf("evidence 必填：给出前后对照的请求/命令与关键回显；没有实测证据不要报"), nil
			}
			sessionName := SanitizeSessionName(a.Session)
			host := strings.ToLower(strings.TrimSpace(a.Host))
			var headerNames []string
			var cookieNames []string
			sessionSaved := false
			if sessionName != "" && len(a.Headers) > 0 {
				for k, v := range a.Headers {
					kn := strings.TrimSpace(k)
					if kn == "" || strings.TrimSpace(v) == "" {
						continue
					}
					headerNames = append(headerNames, kn)
					if strings.EqualFold(kn, "Cookie") {
						for _, part := range strings.Split(v, ";") {
							if cn, _, ok := strings.Cut(strings.TrimSpace(part), "="); ok && strings.TrimSpace(cn) != "" {
								cookieNames = append(cookieNames, strings.TrimSpace(cn))
							}
						}
					}
				}
				if root := t.taskRootDir(); root != "" {
					if _, serr := SaveSessionHeaders(root, sessionName, host, a.Headers); serr == nil {
						sessionSaved = true
					}
				}
			}

			detail := "障碍：" + strings.Join(barriers, "/")
			if v := strings.TrimSpace(a.TechniqueKey); v != "" {
				detail += "\n手法键：" + v
			}
			if v := strings.TrimSpace(a.Summary); v != "" {
				detail += "\n摘要：" + v
			}
			if sessionName != "" {
				detail += "\n共享会话：http_request(session=" + strconv.Quote(sessionName) + ")"
				if host != "" {
					detail += "（host=" + host + "）"
				}
			}
			if v := strings.TrimSpace(a.Before); v != "" {
				detail += "\n受阻现象：" + v
			}
			detail += "\n绕过步骤：\n" + steps
			if v := strings.TrimSpace(a.After); v != "" {
				detail += "\n绕过结果：" + v
			}

			extra := map[string]any{
				"fact_type":          "technique",
				"technique_title":    title,
				"technique_barriers": barriers,
				"technique_steps":    steps,
			}
			if v := strings.TrimSpace(a.TechniqueKey); v != "" {
				extra["technique_key"] = v
			}
			if sessionName != "" {
				extra["technique_session"] = sessionName
			}
			if host != "" {
				extra["technique_host"] = host
			}

			id, err := t.recordOneFact(factItem{
				Summary:      fmt.Sprintf("[绕过技巧] barriers=%s %s", strings.Join(barriers, ","), title),
				Detail:       detail,
				Evidence:     evidence,
				Confidence:   db.ConfidenceObserved,
				Polarity:     factPolarityPos,
				IntentID:     a.IntentID,
				AssetIDs:     a.AssetIDs,
				ExtraPayload: extra,
			}, 0)
			if err != nil {
				return actool.Errorf("记录绕过技巧失败：" + err.Error()), nil
			}
			srcIntent := t.ownerNode
			if parsed := pid(a.IntentID); parsed > 0 {
				srcIntent = parsed
			}
			if t.notifyPeerTechnique != nil {
				t.notifyPeerTechnique(PeerTechniqueEvent{
					Kind:           "technique",
					SourceIntentID: srcIntent,
					FactID:         id,
					Title:          title,
					Barriers:       barriers,
					Steps:          steps,
					Session:        sessionName,
					Host:           host,
					TechniqueKey:   strings.TrimSpace(a.TechniqueKey),
					CookieNames:    cookieNames,
					HeaderNames:    headerNames,
				})
			}
			resp := map[string]any{
				"fact_id":          id,
				"status":           "queued_playbook_distill",
				"barriers":         barriers,
				"peer_broadcasted": t.notifyPeerTechnique != nil,
				"note":             "已实时广播给本任务内并发在跑的同伴 Worker，并登记为过程技巧事实；打法沉淀 agent 会核对执行过程后决定是否写入技巧卡。该记录不作为目标达成/能力证明。",
			}
			if sessionName != "" {
				resp["session"] = sessionName
				resp["session_saved"] = sessionSaved
			}
			return jsonResult(resp)
		})
}

// recordPlaybookFeedback 记录一次实战反馈。
func (t *ToolSet) recordPlaybookFeedback() actool.CoreTool {
	return writeTool("record_playbook_feedback",
		"回报一条打法在本次目标上的实战结果：worked（按它打通/验证成功）、failed（同族目标上验证失败或被拦，说明打法可能过期/需修正）、inconclusive（没试成/环境阻塞，无法判断）、not_applicable（目标与卡片不同族，版本/入口/障碍等前置不匹配——不要记成 failed）。\n"+
			"worked 会刷新卡片的「最近验证」并抬升排序；failed 才计入失败率；inconclusive/not_applicable 只留痕，不污染成功率。note 写清目标差异或失败原因。",
		obj(map[string]any{
			"playbook_id": idp("打法 id（lookup_playbooks 返回）"),
			"outcome":     str("worked | failed | inconclusive | not_applicable"),
			"note":        str("一句话：本次怎么用的、结果差异/失败原因（例如「WAF 拦了原 payload，换成编码后成功」；不同族写清版本/入口差异）"),
		}, "playbook_id", "outcome"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("record_playbook_feedback 未启用: AssetStore 未初始化"), nil
			}
			var a struct {
				PlaybookID json.RawMessage `json:"playbook_id"`
				Outcome    string          `json:"outcome"`
				Note       string          `json:"note"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			id := pid(a.PlaybookID)
			if id <= 0 {
				return actool.Errorf("playbook_id 无效"), nil
			}
			saved, err := t.as.RecordPlaybookFeedback(id, a.Outcome, a.Note)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			t.writes.PlaybookFeedback++
			out := map[string]any{
				"playbook_id": saved.ID, "outcome": saved.LastOutcome,
				"successes": saved.Successes, "failures": saved.Failures,
				"last_verified_at": saved.LastVerifiedAt,
			}
			// 族内统计：同一 technique_key 的其他目标上的成败，比单卡成功率更能说明
			// "这道打法真能用"。只有族内多于一张卡时才播报，避免把单卡说成"族"。
			if cards, wins, losses, ferr := t.as.PlaybookFamilyStats(saved.TechniqueKey); ferr == nil && cards > 1 {
				out["family"] = map[string]any{
					"technique_key": saved.TechniqueKey, "cards": cards,
					"successes": wins, "failures": losses,
				}
			}
			return jsonResult(out)
		})
}

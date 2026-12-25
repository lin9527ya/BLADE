package agent

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/lin9527ya/blade/db"
)

// PlaybookAutoValidationEnabled 是宿主的全局开关（默认开启）：关闭后不再自动
// 播种新的打法验证意图（已排队的不再被派发），仍保留手动 lookup/反馈能力。
var PlaybookAutoValidationEnabled func() bool

func playbookAutoValidationEnabled() bool {
	return PlaybookAutoValidationEnabled == nil || PlaybookAutoValidationEnabled()
}

const (
	// PlaybookValidationIntentKind 与 db.IntentKindPlaybookValidation 对齐；写入
	// intent payload 供自动触发、去重、worker 定向加载卡片和 UI 查询使用。
	PlaybookValidationIntentKind = db.IntentKindPlaybookValidation
	// PlaybookValidationPriority 是自动验证意图的默认优先级：指纹已确认，属于
	// 直通目标的高价值验证方向，但低于人工/漏洞链的 9–10，也不该压过 Planner
	// 自己的高优突破方向（8）。自动验证另有独立并发配额（max(1, workers/3)），
	// 因此调到 6：正常排在探索主力之后，在独立配额内逐步消化全部命中卡。
	PlaybookValidationPriority = 6
	// PlaybookValidationGoalReason 是自动验证意图的无目标原因声明：它服务任务目标，
	// 但没有单一 goal 关联边；显式声明避免被漂移诊断当成静默偏航，也不占用纯探索配额。
	PlaybookValidationGoalReason = "playbook_validation"
	// 每个任务自动派发的验证意图默认上限：避免同指纹命中大量卡片时把辅助队列灌爆、
	// 长期占用 1/3 worker 配额与 token。设为 0 可恢复不限量（环境变量可调）。
	defaultPlaybookAutoValidationMaxPerTask = 6
	playbookAutoValidationMaxPerTaskEnv     = "BLADE_PLAYBOOK_AUTO_VALIDATION_MAX_PER_TASK"
)

func playbookAutoValidationMaxPerTask() int {
	raw := strings.TrimSpace(os.Getenv(playbookAutoValidationMaxPerTaskEnv))
	if raw == "" {
		return defaultPlaybookAutoValidationMaxPerTask
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > 100 {
		return defaultPlaybookAutoValidationMaxPerTask
	}
	return n
}

// PlaybookValidationSeed 是本次自动创建（或已存在）的打法验证意图摘要。
type PlaybookValidationSeed struct {
	ID           int64  `json:"id"`
	PlaybookID   int64  `json:"playbook_id"`
	Title        string `json:"title"`
	CardKind     string `json:"card_kind"`
	TechniqueKey string `json:"technique_key,omitempty"`
	PrimaryAsset string `json:"primary_asset,omitempty"`
	Score        int    `json:"score"`
	Created      bool   `json:"created"`
}

// SeedPlaybookValidationIntents 在任务范围内按已确认的资产指纹匹配所有活跃打法
// 卡片，并为每张尚未在本任务自动触发过的卡片创建一条高优先验证意图。去重由
// ExplorationStore.EnsurePlaybookValidationIntent 按 (exploration, playbook_id)
// 原子保证；卡片数量不设固定小上限（受匹配扫描上限保护），上下文展示另按字符
// 预算裁剪，避免「只读 2 张卡」导致新沉淀的打法永远轮不到验证。
func SeedPlaybookValidationIntents(ts *db.ExplorationStore, as *db.AssetStore, taskID int64) ([]PlaybookValidationSeed, error) {
	if ts == nil || as == nil || taskID <= 0 || !playbookAutoValidationEnabled() {
		return nil, nil
	}
	candidates, err := as.MatchPlaybooksForTaskCandidates(taskID, 0)
	if err != nil || len(candidates) == 0 {
		return nil, err
	}
	// 一次查出本任务已自动触发过的卡片，跳过 Ensure 的逐卡事务； Planner 每轮
	// 调这里时对增长中的打法库保持 O(1) 查询，而不是每张卡开事务。
	existing, err := ts.PlaybookValidationIntentIDs()
	if err != nil {
		return nil, err
	}
	// 批量取一次候选资产，做第二道严格匹配校验（防止候选与资产指纹、卡片状态
	// 之间出现竞态/脏数据时把错误卡片重新灌进队列）；只有仍严格命中的资产
	// 才会被锚定到验证意图。
	ids := make([]int64, 0, len(candidates)*2)
	seenID := map[int64]bool{}
	for _, c := range candidates {
		for _, aid := range c.AssetIDs {
			if aid > 0 && !seenID[aid] {
				seenID[aid] = true
				ids = append(ids, aid)
			}
		}
	}
	assetByID := map[int64]*db.Asset{}
	if len(ids) > 0 {
		assets, aerr := as.GetByIDs(ids)
		if aerr != nil {
			return nil, aerr
		}
		for _, a := range assets {
			if a != nil {
				assetByID[a.ID] = a
			}
		}
	}
	seeded := make([]PlaybookValidationSeed, 0, len(candidates))
	maxPerTask := playbookAutoValidationMaxPerTask()
	selfTaskID := strconv.FormatInt(taskID, 10)
	for _, c := range candidates {
		if c.ID <= 0 || len(c.AssetIDs) == 0 {
			continue
		}
		if strings.TrimSpace(c.SourceTaskID) == selfTaskID {
			continue // 本任务刚沉淀出的打法/技巧卡片，不再回灌给本任务自动重测
		}
		if _, ok := existing[c.ID]; ok {
			continue // 本任务已自动触发过（含已结束/已删除），不重复播种
		}
		if maxPerTask > 0 && len(existing) >= maxPerTask {
			break // 任务级验证队列已满：保留高匹配分卡片，其余交给后续任务
		}
		if !db.PlaybookAutoValidationEligible(&c.Playbook) {
			continue // 低置信导入卡不自动抢占验证槽位，仍可人工 lookup/验证
		}
		strictIDs := make([]int64, 0, len(c.AssetIDs))
		for _, aid := range c.AssetIDs {
			a := assetByID[aid]
			if a != nil && db.StrictPlaybookMatch(c.Fingerprint, db.AssetPlaybookFingerprint(a)) {
				strictIDs = append(strictIDs, aid)
			}
		}
		if len(strictIDs) == 0 {
			continue
		}
		label := clipLine(strings.TrimSpace(c.PrimaryAsset), 120)
		if label == "" {
			label = fmt.Sprintf("资产 #%d", strictIDs[0])
		}
		kind := db.NormalizePlaybookCardKind(c.CardKind)
		kindLabel := "打法"
		if kind == db.PlaybookCardTechnique {
			kindLabel = "技巧"
		}
		summary := fmt.Sprintf("按命中%s快速验证：%s ← %s #%d「%s」", kindLabel, label, kindLabel, c.ID, clipLine(c.Title, 80))
		payload := map[string]any{
			"summary":              summary,
			"intent_kind":          PlaybookValidationIntentKind,
			"goal_unlinked_reason": PlaybookValidationGoalReason,
			"playbook_id":          c.ID,
			"playbook_title":       c.Title,
			"playbook_card_kind":   kind,
			"technique_key":        c.TechniqueKey,
			"asset_ids":            strictIDs,
			"hypothesis": fmt.Sprintf(
				"资产 %s 的已确认指纹严格命中历史%s #%d（%s）：先核对当前目标与卡片是否为同族（同产品/同版本/同入口或同障碍），再按卡片步骤实际触发验证；历史命中只是先验，不代表当前目标一定有洞，也不要把局部技巧当成完整利用链。",
				label, kindLabel, c.ID, c.TechniqueKey,
			),
			"success_criteria": fmt.Sprintf(
				"实际执行卡片步骤并拿到真实请求/命令与关键回显，然后必须调用 record_playbook_feedback(playbook_id=%d, outcome=\"worked\"|\"failed\"|\"inconclusive\"|\"not_applicable\", note=目标差异/失败原因)。worked=按卡片验证成功；failed=同族目标上验证失败/被拦；inconclusive=未试成/环境阻塞；not_applicable=目标与卡片不同族（版本/入口/障碍等前置不匹配）——不要把不适用记成 failed。验证出漏洞用 report_finding、发现可复用局部技巧用 record_technique 照常上报。",
				c.ID,
			),
			"stop_condition": "拿到明确的 worked / failed / inconclusive / not_applicable 结论并回报 record_playbook_feedback；或确认当前目标指纹/前置条件与卡片不同族后立即停止并回报 not_applicable。",
		}
		id, created, err := ts.EnsurePlaybookValidationIntent(c.ID, payload, PlaybookValidationPriority, strictIDs, "playbook_auto")
		if err != nil {
			return seeded, fmt.Errorf("自动创建打法 #%d 验证意图失败：%w", c.ID, err)
		}
		existing[c.ID] = id
		seeded = append(seeded, PlaybookValidationSeed{
			ID: id, PlaybookID: c.ID, Title: c.Title, CardKind: kind, TechniqueKey: c.TechniqueKey,
			PrimaryAsset: label, Score: c.Score, Created: created,
		})
	}
	return seeded, nil
}

// playbookValidationSeedSummary 把本次新建的验证意图压成一条可放进触发提示的
// 简述；已存在的意图不重复播报，避免 Planner 误以为又重复派了一次。
func playbookValidationSeedSummary(seeded []PlaybookValidationSeed) (string, int) {
	created := make([]PlaybookValidationSeed, 0, len(seeded))
	for _, s := range seeded {
		if s.Created {
			created = append(created, s)
		}
	}
	if len(created) == 0 {
		return "", 0
	}
	parts := make([]string, 0, 6)
	for i, s := range created {
		if i >= 6 {
			break
		}
		parts = append(parts, fmt.Sprintf("#%d「%s」", s.PlaybookID, clipLine(s.Title, 40)))
	}
	detail := fmt.Sprintf("共 %d 条（%s", len(created), strings.Join(parts, "、"))
	if len(created) > 6 {
		detail += " 等"
	}
	detail += "）"
	return detail, len(created)
}

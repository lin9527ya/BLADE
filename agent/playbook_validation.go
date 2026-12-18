package agent

import (
	"fmt"
	"strings"

	"github.com/lin9527ya/blade/db"
)

const (
	// PlaybookValidationIntentKind 与 db.IntentKindPlaybookValidation 对齐；写入
	// intent payload 供自动触发、去重、worker 定向加载卡片和 UI 查询使用。
	PlaybookValidationIntentKind = db.IntentKindPlaybookValidation
	// PlaybookValidationPriority 是自动验证意图的默认优先级：指纹已确认，属于
	// 直通目标的高价值验证方向（8），但低于人工/漏洞链的 9–10。
	PlaybookValidationPriority = 8
	// PlaybookValidationGoalReason 是自动验证意图的无目标原因声明：它服务任务目标，
	// 但没有单一 goal 关联边；显式声明避免被漂移诊断当成静默偏航，也不占用纯探索配额。
	PlaybookValidationGoalReason = "playbook_validation"
)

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
	if ts == nil || as == nil || taskID <= 0 {
		return nil, nil
	}
	candidates, err := as.MatchPlaybooksForTaskCandidates(taskID, 0)
	if err != nil || len(candidates) == 0 {
		return nil, err
	}
	seeded := make([]PlaybookValidationSeed, 0, len(candidates))
	for _, c := range candidates {
		if c.ID <= 0 || len(c.AssetIDs) == 0 {
			continue
		}
		label := clipLine(strings.TrimSpace(c.PrimaryAsset), 120)
		if label == "" {
			label = fmt.Sprintf("资产 #%d", c.AssetIDs[0])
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
			"asset_ids":            c.AssetIDs,
			"hypothesis": fmt.Sprintf(
				"资产 %s 的已确认指纹命中历史%s #%d（%s）：先核对当前目标与卡片是否为同族（同产品/同版本/同入口或同障碍），再按卡片步骤实际触发验证；历史命中只是先验，不代表当前目标一定有洞，也不要把局部技巧当成完整利用链。",
				label, kindLabel, c.ID, c.TechniqueKey,
			),
			"success_criteria": fmt.Sprintf(
				"实际执行卡片步骤并拿到真实请求/命令与关键回显，然后必须调用 record_playbook_feedback(playbook_id=%d, outcome=\"worked\"|\"failed\"|\"inconclusive\", note=目标差异/失败原因)；验证出漏洞用 report_finding、发现可复用局部技巧用 record_technique 照常上报。",
				c.ID,
			),
			"stop_condition": "拿到明确的 worked / failed / inconclusive 结论并回报 record_playbook_feedback；或确认当前目标指纹/前置条件与卡片不同族后立即停止并说明差异。",
		}
		id, created, err := ts.EnsurePlaybookValidationIntent(c.ID, payload, PlaybookValidationPriority, c.AssetIDs, "playbook_auto")
		if err != nil {
			return seeded, fmt.Errorf("自动创建打法 #%d 验证意图失败：%w", c.ID, err)
		}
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

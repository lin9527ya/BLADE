package server

import (
	"crypto/sha256"
	"encoding/hex"
	"log"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

var builtinToolDescSHA256 = map[string]map[string]bool{
	"record_fact": {
		"8b9446c8c11a2cd45f6f5c45bb541a732c399415a718b44b69479e4619078593": true, // v0.9.22
		"09700ccb55aadbd553e3c38a7275d76a12801fc88f254e72cc0226e502bb14dd": true, // v0.9.26（基线聚合与纯观测 summary 说明前）
	},
	"drop_intent": {
		"52c9b3c897d2a196421be3b5f0a2aa307d310bd405e3da3e32015f5770d36b31": true, // v0.9.26（防误删四维等价红线前）
	},
	"lookup_cves": {
		"b34b81e02bc1f42ba94260ddc3eae74f6355c378f68c4ed5b4f239e83108f0f0": true, // 降权为精确版本受限旁路前
	},
}

func migrateExplorationPrompts(pg *db.DB) {
	if pg == nil {
		return
	}
	if err := pg.BackfillProposalEntries(); err != nil {
		log.Printf("[leads] 历史提案索引补全失败: %v", err)
	}
	migrateBuiltinToolDescriptions(pg, builtinToolDescSHA256)
}

func migrateBuiltinToolDescriptions(pg *db.DB, toolHashes map[string]map[string]bool) {
	for _, seed := range agent.BuiltinToolSeeds() {
		hashes, ok := toolHashes[seed.Key]
		if !ok {
			continue
		}
		cur, err := pg.GetTool(seed.Key)
		if err != nil || cur == nil || !cur.System || cur.Description == seed.Desc {
			continue
		}
		sum := sha256.Sum256([]byte(cur.Description))
		if hashes[hex.EncodeToString(sum[:])] {
			if err := pg.UpdateToolDescriptionIfUnchanged(seed.Key, cur.Description, seed.Desc); err != nil {
				log.Printf("[prompts] 更新 %s 默认说明失败: %v", seed.Key, err)
			}
		}
	}
}

const settingPruneDomainCategoriesV1 = "prune_domain_categories_v1"

// removedDomainTaskCategoryNames lists the 7 legacy built-in planner domain
// categories seeded by earlier releases.
var removedDomainTaskCategoryNames = []string{
	"代码审计",
	"云上渗透",
	"移动端",
	"内网渗透",
	"权限提升",
	"漏洞利用",
	"漏洞挖掘",
}

// pruneRemovedDomainTaskCategories performs a one-time cleanup of unused legacy
// domain template categories on upgraded databases while preserving any category
// still assigned to a live task or task template.
func pruneRemovedDomainTaskCategories(pg *db.DB) {
	if pg == nil {
		return
	}
	if v, ok, err := pg.GetSetting(settingPruneDomainCategoriesV1); err != nil || (ok && v == "true") {
		return
	}
	res, err := pg.Exec(`
DELETE FROM task_categories tc
WHERE tc.nkey = ANY($1::text[])
  AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.category_id = tc.id AND t.deleted_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM task_templates tt WHERE tt.category_id = tc.id)`,
		removedDomainTaskCategoryNames)
	if err != nil {
		log.Printf("[categories] 清理历史领域分类失败: %v", err)
		return
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		log.Printf("[categories] 已清理 %d 个历史内置模板分类", n)
	}
	_ = pg.SetSetting(settingPruneDomainCategoriesV1, "true")
}

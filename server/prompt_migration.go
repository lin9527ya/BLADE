package server

import (
	"crypto/sha256"
	"encoding/hex"
	"log"
	"strings"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

// plannerPromptV1SHA256 是重写前 planner 内置正文的 sha256（见
// docs/prompts/planner/default.body.md）。启动时只迁移"仍等于这份旧内置正文"的库：
// 用户自己编辑过的正文 hash 不同，一律不覆盖。
// plannerBuiltinPromptSHA256 是**历史内置正文**的 sha256 集合（按 TrimSpace 后计算）。
// 单凭最后一个版本不够：老库的 planner 正文是首次安装那一版播种后就不再更新（seedPrompts
// 首插即止），所以 v0.7/v0.8 的库会停在当时的内置正文上。用户自己编辑过的正文 hash 不在
// 集合里，一律不覆盖。
var plannerBuiltinPromptSHA256 = map[string]bool{
	"76bfe3acd0d53701f00e64966f7d3f0efaeb959c4e29cb1dcf61b7cd9720970c": true, // v0.7.0–v0.7.3
	"e11d4585404488bd7123426bb6577a3ade660d89c9c337200ba4e9daf93bd7d0": true, // v0.7.4–v0.8.0
	"572992a24cbc479fcd22b167a815c60ad72aea1b5ce0fd5c7d5317ccb82a75b7": true, // v0.8.1–v0.8.6
	"00602dbb6b504b9a611c9311c22742756c06bf00720f3430b8c3e31f1c414384": true, // v0.8.7–v0.8.9
	"5ca5b8b2147c6aa75ee0b02436b4aa4238e9bc07b03230a0946ee5f41c457f84": true, // v0.9.0–v0.9.2（重写前）
	"7e178641779bc359ba32198ee15d4bfa0fda2d73814f322c85d00576af7dc24d": true, // 重写 v2（首版瘦身，缺态势语义）
	"bf8ad2e280317c2110fcfbd50b342c28bae83e77cc053c2ce2dea50298b84109": true, // v0.9.19–20
	"0ffa97062f5a4d92a2f117150fee63a85acf20ef620ffb81e003afd9a1643eea": true, // v0.9.21
	"3ee238ddd5bf7088e89db620cc46f6e2178ab46d66ab7061077947cf439eb1d6": true, // v0.9.22
	"39ea4382dafe8a2e0b9b02f073ce6dbf9fd39cc7e97e8ff3743350e1f7472594": true, // v0.9.23
	"6a832e1146013f13d6fceaca1d89be85bddc2cf7e5515b9b525d8da8bd4b8430": true, // ARTEX parity v3（扩面/瓶颈提示前）
	"918f3915a866fd650952a65b727cc03e3047ab298263637e07dc947472f36391": true, // v0.9.24–v0.9.25（复探条件化前）
	"07489799b5edcc9ebb5c30228b4941a6a7d960470b22628cd1da5d44770f53a5": true, // v0.9.25（复探条件化，角色对齐前）
	"7a545d7c0f8e61fcfaa768e867ca45cd428aea0558828206de61cb8fb34a26ca": true, // v0.9.26（四维等价防误删与裂变算子前）
	"44086fe39fa2524897ab4cd9bf0e9b3e23b4a33d8e1b2fcce7d2ca5de6009b1c": true, // v0.9.30（Best-First 深挖与队列收敛重构前）
	"8cf10a9e659fdd9fac6d5b95e5acefe29630938a301b5f6f8e096a575f2719e7": true, // v0.9.36（并发算力填满原则前）
	"e814eb4fa05e271efc26af587c3bad7ce17b6c77d9940552db2cc63cbc338fe8": true, // v0.9.36（引入事实驱动有界待领缓冲前）
	"678fb3d9cef4f44b3457ad9ad5f53bce049262c6d25ffbf281e08e9926b3918e": true, // v0.9.38（目标归属强制/候选 finding 低优前）
	"c756b1b2ee29fbd5c2be2e1d875f5106df1b954fe54fa402c6e16c2d5960556f": true, // v0.9.38（b13803d/64c8e07 历史内置模板）
	"effb0f474cbef2c9028d81abfe8b54fa5930ffee7e1e2a002c270b51e22333c5": true, // v0.9.38（1397d09..6ab7f7d 当前迁移前历史模板）
}

const settingPlannerPromptV3 = "planner_prompt_v3"

// 自定义正文与默认正文的区别只能精确识别，不能靠“含某个旧特征词”。
func plannerPromptIsBuiltin(cur string) bool {
	cur = strings.TrimSpace(cur)
	if cur == "" || cur == strings.TrimSpace(agent.PlannerPromptBody()) {
		return true
	}
	sum := sha256.Sum256([]byte(cur))
	return plannerBuiltinPromptSHA256[hex.EncodeToString(sum[:])]
}

// migratePlannerPrompt 把旧版内置 planner 正文升级到 v3（经典瘦身 + 态势语义）。
// 只执行一次（settings 旗标）。
func migratePlannerPrompt(pg *db.DB) {
	if pg == nil {
		return
	}
	if v, ok, err := pg.GetSetting(settingPlannerPromptV3); err != nil || (ok && v == "true") {
		return
	}
	a, err := pg.GetAgentByKey("planner")
	if err != nil || a == nil {
		return
	}
	cur, err := pg.CurrentPrompt(a.ID)
	if err != nil {
		log.Printf("[prompts] 读取 planner 正文失败，跳过 v2 迁移: %v", err)
		return
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(cur)))
	switch {
	case cur != "" && plannerBuiltinPromptSHA256[hex.EncodeToString(sum[:])]:
		appendText, err := pg.CurrentPromptAppend(a.ID)
		if err != nil {
			log.Printf("[prompts] 读取 planner 追加段失败，未迁移: %v", err)
			return
		}
		if _, err := pg.SavePromptWithAppend(a.ID, agent.PlannerPromptBody(), appendText, "重写：经典模式瘦身（v3）", "system"); err != nil {
			log.Printf("[prompts] planner 正文 v3 迁移失败: %v", err)
			return
		}
		log.Printf("[prompts] planner 正文已迁移到 v3（旧正文备份见 docs/prompts/planner）")
	case cur != "":
		log.Printf("[prompts] planner 正文已被编辑，保留现状（旧正文备份见 docs/prompts/planner）")
	}
	_ = pg.SetSetting(settingPlannerPromptV3, "true")
}

// Refresh only byte-identical historical builtins, on every startup rather than
// a once-only flag. A past migration flag does not pin a system default forever.
// User bodies and append text survive; old versions remain in prompt history.
var workerBuiltinPromptSHA256 = map[string]bool{
	"7ba5df1b5c45fd3bfe0f638efc99a441c499a1d767a21961de0b13e1d16b812c": true,
	"dc3878b69229870a0cd8a0cd96cb7c6f2e9007cdf5c3d3d6abc616c6a20e2c3c": true,
	"ecfc6637c257531ebd3e786fad28499f01a9bbaa8afbe844219df235135a5ca4": true, // v0.9.25（意图边界改为研究问题）
	"adce58d0bda08c784cc750cd3619118ae56eda05191453f2b6f91e90a150883a": true, // v0.9.30（就地纵向打穿边界增强前）
}

var reporterBuiltinPromptSHA256 = map[string]bool{
	"1a02c50cb653942f6fd70fa649065c7fb676979125c0bdf47f373ccf7caeef32": true, // v0.9.26（复现步骤前后衔接与原始整包规范前）
}

var mainagentBuiltinPromptSHA256 = map[string]bool{
	"12bb69ee0886c4fb9beb936d882021a91104860f1da69a5e3eda3d9e345cd399": true, // v0.9.33（加入 reset_planner_context 工具前）
}

var srcReporterBuiltinPromptSHA256 = map[string]bool{}

var builtinToolDescSHA256 = map[string]map[string]bool{
	"record_fact": {
		"8b9446c8c11a2cd45f6f5c45bb541a732c399415a718b44b69479e4619078593": true, // v0.9.22
		"09700ccb55aadbd553e3c38a7275d76a12801fc88f254e72cc0226e502bb14dd": true, // v0.9.26（基线聚合与纯观测 summary 说明前）
	},
	"drop_intent": {
		"52c9b3c897d2a196421be3b5f0a2aa307d310bd405e3da3e32015f5770d36b31": true, // v0.9.26（防误删四维等价红线前）
	},
}

func migrateExplorationPrompts(pg *db.DB) {
	if pg == nil {
		return
	}
	migrateBuiltinPrompt(pg, "planner", plannerBuiltinPromptSHA256)
	migrateBuiltinPrompt(pg, "worker", workerBuiltinPromptSHA256)
	migrateBuiltinPrompt(pg, "mainagent", mainagentBuiltinPromptSHA256)
	migratePromptWithHashes(pg, "reporter", agent.ReporterDefaultPrompt, reporterBuiltinPromptSHA256)
	migratePromptWithHashes(pg, db.SrcReportAgentKey, agent.SrcReporterDefaultPrompt, srcReporterBuiltinPromptSHA256)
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

func migrateBuiltinPrompt(pg *db.DB, key string, hashes map[string]bool) {
	migratePromptWithHashes(pg, key, agent.BuiltinPromptSeeds()[key], hashes)
}

func migratePromptWithHashes(pg *db.DB, key, target string, hashes map[string]bool) {
	a, err := pg.GetAgentByKey(key)
	if err != nil || a == nil {
		return
	}
	cur, err := pg.CurrentPrompt(a.ID)
	if err != nil {
		return
	}
	if strings.TrimSpace(target) == "" || strings.TrimSpace(cur) == strings.TrimSpace(target) {
		return
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(cur)))
	if !hashes[hex.EncodeToString(sum[:])] {
		return
	}
	extra, err := pg.CurrentPromptAppend(a.ID)
	if err != nil {
		return
	}
	if _, err := pg.SavePromptWithAppend(a.ID, target, extra, "探索闭环：统一内置协议", "system"); err != nil {
		log.Printf("[prompts] 更新 %s 内置正文失败: %v", key, err)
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

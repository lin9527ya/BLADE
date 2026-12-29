package server

import (
	"log"
	"strconv"

	"github.com/lin9527ya/blade/agent"
)

// seedPlaybookValidationsForTask 在任务指纹已确认/资产变更时立即按全部活跃命中
// 打法创建验证意图（每张卡一条，任务内按 playbook_id 原子去重）。返回本次新建条数。
// 这是「自动触发验证」的服务端入口：新任务启动、关联资产、资产 API/CSV 导入、
// worker insert_assets 与 Planner 每轮开头都会走同一条 SeedPlaybookValidationIntents。
func (s *Server) seedPlaybookValidationsForTask(t *Task) int {
	if s == nil || t == nil || s.m == nil || s.m.Assets() == nil || s.engine.IsDeleting(t.ID) || isTerminalStatus(s.m.TaskStatus(t.ID)) {
		return 0
	}
	taskID := parseIntDefault(t.ID)
	if taskID <= 0 {
		return 0
	}
	seeded, err := agent.SeedPlaybookValidationIntents(t.Store, s.m.Assets(), taskID)
	if err != nil {
		log.Printf("[playbook] task %s 自动触发命中打法验证失败: %v", t.ID, err)
		return 0
	}
	created := 0
	for _, seed := range seeded {
		if seed.Created {
			created++
		}
	}
	if created > 0 {
		log.Printf("[playbook] task %s 按已确认指纹自动创建 %d 条命中打法验证意图", t.ID, created)
	}
	// 0-Token deterministic CVE index pointer source (bounded, cooldown-gated,
	// never creates intents or consumes Planner/Worker slots). Run asynchronously
	// under the task inflight barrier so asset HTTP write requests never stall.
	if s.engine != nil && s.ctx != nil && s.ctx.Err() == nil && s.engine.beginTaskOperation(t.ID) {
		ctx := s.ctx
		task := t
		goSafe("ks/assets-changed", nil, func() {
			defer s.engine.decInflight(task.ID)
			s.engine.runKnowledgeSources(ctx, task, KSEventAssetsChanged)
		})
	}
	return created
}

// seedPlaybookValidationsForTaskID 是给只拿到 task id 的资产写入口用的便捷包装；
// 新建了意图就立即唤醒 worker 调度器，不等下一次 Planner 心跳。
func (s *Server) seedPlaybookValidationsForTaskID(taskID int64) int {
	if s == nil || s.m == nil || taskID <= 0 {
		return 0
	}
	t, ok := s.m.Task(strconv.FormatInt(taskID, 10))
	if !ok || t == nil {
		return 0
	}
	created := s.seedPlaybookValidationsForTask(t)
	if created > 0 {
		t.NotifyWorkers()
	}
	return created
}

// cleanupStalePlaybookValidations 在启动恢复（ResetRunningIntents 之后）对存量
// open/paused/waiting 的自动验证意图做严格指纹复核：旧版宽松匹配生成的错误卡片
// 意图会被软删除并记录原因，防止旧任务继续按错误打法执行、污染实战反馈统计。
// 严格命中的合法意图原样保留；操作幂等，可随每次启动重复执行。
func (s *Server) cleanupStalePlaybookValidations(t *Task) int {
	if s == nil || t == nil || t.Store == nil || s.m == nil || s.m.Assets() == nil {
		return 0
	}
	res, err := t.Store.CleanupInvalidPlaybookValidationIntents(s.m.Assets(),
		"自动验证清理：当前资产指纹不再严格匹配或卡片不可自动验证（误配修复）")
	if err != nil {
		log.Printf("[playbook] task %s 存量自动验证意图清理失败: %v", t.ID, err)
		return 0
	}
	if res.Deleted > 0 {
		log.Printf("[playbook] task %s 清理 %d/%d 条不匹配的存量自动验证意图（保留 %d 条合法）",
			t.ID, res.Deleted, res.Examined, res.Valid)
	}
	return res.Deleted
}

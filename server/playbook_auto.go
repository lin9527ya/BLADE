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
	if s == nil || t == nil || s.m == nil || s.m.Assets() == nil || s.engine.IsDeleting(t.ID) {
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

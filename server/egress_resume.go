package server

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

// 目标连续不可达的退避自动恢复：5m → 15m → 30m → 60m → 120m（封顶）。
// 到点后仅在任务仍是「因 egress 不可达暂停」且非终态时自动恢复，并清空失败窗口；
// 用户手动暂停/继续/任务结束会取消 timer，人工控制优先。

var egressResumeBackoff = []time.Duration{
	5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour,
}

func egressResumeDelay(level int) time.Duration {
	if level < 1 {
		level = 1
	}
	if level > len(egressResumeBackoff) {
		level = len(egressResumeBackoff)
	}
	return egressResumeBackoff[level-1]
}

type egressResumeState struct {
	timer  *time.Timer
	level  int
	firing bool
}

func pausedByEgress(reason string) bool {
	reason = strings.TrimSpace(reason)
	return reason == egressUnreachableReason || reason == agent.AbortPausedEgressUnreachable.Error()
}

// scheduleEgressResume 为任务安排下一次自动恢复，返回等待时长与本次退避级别。
// 同一任务重复暂停只保留一个 timer，级别持续递增。
func (s *Server) scheduleEgressResume(taskID string) (time.Duration, int) {
	if s == nil || taskID == "" {
		return 0, 0
	}
	s.egressMu.Lock()
	if s.egressResume == nil {
		s.egressResume = map[string]*egressResumeState{}
	}
	st := s.egressResume[taskID]
	if st == nil {
		if len(s.egressResume) >= 512 {
			for k, old := range s.egressResume {
				if old.timer != nil {
					old.timer.Stop()
				}
				delete(s.egressResume, k)
				break
			}
		}
		st = &egressResumeState{}
		s.egressResume[taskID] = st
	}
	st.level++
	if st.timer != nil {
		st.timer.Stop()
	}
	delay := egressResumeDelay(st.level)
	level := st.level
	st.firing = false
	st.timer = time.AfterFunc(delay, func() { s.fireEgressResume(taskID, level) })
	s.egressMu.Unlock()
	log.Printf("[egress] task %s 已暂停，%s 后自动恢复（第 %d 次退避）", taskID, delay, level)
	return delay, level
}

// fireEgressResume 到点恢复任务；任务已终态、被人工恢复/暂停或已删除时放弃本次恢复。
func (s *Server) fireEgressResume(taskID string, level int) {
	if s == nil || s.m == nil || s.engine == nil {
		return
	}
	s.egressMu.Lock()
	st := s.egressResume[taskID]
	if st == nil || st.level != level || st.firing {
		s.egressMu.Unlock()
		return
	}
	st.timer = nil
	st.firing = true
	s.egressMu.Unlock()

	t, ok := s.m.Task(taskID)
	if !ok {
		s.cancelEgressResume(taskID)
		return
	}
	lc := t.lifecycleSnapshot()
	if isTerminalStatus(lc.Status) || !lc.Paused || !pausedByEgress(lc.PauseReason) {
		s.cancelEgressResume(taskID)
		return
	}
	s.engine.ForgetEgress(taskID)
	if _, err := s.applyTaskControlWithCause(t, "resume", nil); err != nil {
		log.Printf("[egress] task %s 自动恢复失败（第 %d 次退避）: %v", taskID, level, err)
		s.cancelEgressResume(taskID)
		return
	}
	s.egressMu.Lock()
	if cur := s.egressResume[taskID]; cur == st {
		cur.firing = false
		cur.timer = nil
	}
	s.egressMu.Unlock()
	log.Printf("[egress] task %s 已自动恢复（第 %d 次退避），重新尝试目标", taskID, level)
	s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: "system",
		Summary: fmt.Sprintf("目标连续不可达熔断：已按退避自动恢复并重新尝试（第 %d 次，冷却 %s）。若仍不可达会在下一档退避后再次重试。", level, egressResumeDelay(level).Round(time.Second))})
}

// cancelEgressResume 停止并清空一个任务的自动恢复（用户手动控制/任务结束/关停）。
func (s *Server) cancelEgressResume(taskID string) {
	if s == nil {
		return
	}
	s.egressMu.Lock()
	if st := s.egressResume[taskID]; st != nil {
		if st.timer != nil {
			st.timer.Stop()
		}
		delete(s.egressResume, taskID)
	}
	s.egressMu.Unlock()
}

// cancelEgressResumeIfManual stops the timer unless fireEgressResume is in the
// middle of applying the auto-resume (firing=true keeps the backoff level).
func (s *Server) cancelEgressResumeIfManual(taskID string) {
	if s == nil {
		return
	}
	s.egressMu.Lock()
	st := s.egressResume[taskID]
	if st != nil && !st.firing {
		if st.timer != nil {
			st.timer.Stop()
		}
		delete(s.egressResume, taskID)
	}
	s.egressMu.Unlock()
}

// stopAllEgressResumes 在 Server.Shutdown 时停掉全部退避 timer，避免关库后回调。
func (s *Server) stopAllEgressResumes() {
	if s == nil {
		return
	}
	s.egressMu.Lock()
	for id, st := range s.egressResume {
		if st.timer != nil {
			st.timer.Stop()
		}
		delete(s.egressResume, id)
	}
	s.egressMu.Unlock()
}

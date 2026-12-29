package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/lin9527ya/blade/db"
)

const defaultMaxLiveSubscribers = 256

// liveHub is a small in-process fan-out for snapshot streams. Each topic has at
// most one producer loop shared by all subscribers; the loop is cancelled when
// the last subscriber leaves or parentCtx is cancelled on server shutdown.
type liveHub[T any] struct {
	mu        sync.Mutex
	parentCtx context.Context
	maxSubs   int
	totalSubs int
	subs      map[string]map[chan T]struct{}
	cancels   map[string]context.CancelFunc
	lastHash  map[string][32]byte
	lastValue map[string]T
	hasLast   map[string]bool
}

func newLiveHub[T any]() *liveHub[T] {
	return newLiveHubWithContext[T](context.Background(), defaultMaxLiveSubscribers)
}

func newLiveHubWithContext[T any](parentCtx context.Context, maxSubs int) *liveHub[T] {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if maxSubs <= 0 {
		maxSubs = defaultMaxLiveSubscribers
	}
	return &liveHub[T]{
		parentCtx: parentCtx,
		maxSubs:   maxSubs,
		subs:      map[string]map[chan T]struct{}{},
		cancels:   map[string]context.CancelFunc{},
		lastHash:  map[string][32]byte{},
		lastValue: map[string]T{},
		hasLast:   map[string]bool{},
	}
}

func (h *liveHub[T]) SubscriberCount() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.totalSubs
}

func (h *liveHub[T]) subscribe(key string, build func() T) (<-chan T, func()) {
	ch, unsub, _ := h.trySubscribe(key, build)
	return ch, unsub
}

func (h *liveHub[T]) trySubscribe(key string, build func() T) (<-chan T, func(), bool) {
	ch := make(chan T, 16)
	h.mu.Lock()
	if h.maxSubs > 0 && h.totalSubs >= h.maxSubs {
		h.mu.Unlock()
		return nil, func() {}, false
	}
	if h.subs[key] == nil {
		h.subs[key] = map[chan T]struct{}{}
	}
	h.subs[key][ch] = struct{}{}
	h.totalSubs++
	isFirst := len(h.subs[key]) == 1
	if isFirst {
		parent := h.parentCtx
		if parent == nil {
			parent = context.Background()
		}
		ctx, cancel := context.WithCancel(parent)
		h.cancels[key] = cancel
		delete(h.lastHash, key)
		delete(h.lastValue, key)
		delete(h.hasLast, key)
		goSafe("server/live-hub", nil, func() { h.loop(ctx, key, build) })
	} else if h.hasLast[key] {
		// Replay the cached latest snapshot immediately so late joiners sync
		// without waiting for a change or next tick.
		select {
		case ch <- h.lastValue[key]:
		default:
		}
	}
	h.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			if m := h.subs[key]; m != nil {
				if _, exists := m[ch]; exists {
					delete(m, ch)
					if h.totalSubs > 0 {
						h.totalSubs--
					}
				}
				if len(m) == 0 {
					delete(h.subs, key)
					delete(h.lastHash, key)
					delete(h.lastValue, key)
					delete(h.hasLast, key)
					if cancel := h.cancels[key]; cancel != nil {
						cancel()
						delete(h.cancels, key)
					}
				}
			}
			h.mu.Unlock()
		})
	}, true
}

func snapshotFingerprint(v any) ([32]byte, bool) {
	raw, err := json.Marshal(v)
	if err != nil {
		return [32]byte{}, false
	}
	// Strip volatile "at" timestamp when computing content change fingerprint so
	// idle tasks do not resend identical SSE payloads every 2 seconds.
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil && m != nil {
		if _, hasAt := m["at"]; hasAt {
			delete(m, "at")
			if normalized, nerr := json.Marshal(m); nerr == nil {
				raw = normalized
			}
		}
	}
	return sha256.Sum256(raw), true
}

func (h *liveHub[T]) loop(ctx context.Context, key string, build func() T) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	h.publish(key, build(), true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.publish(key, build(), false)
		}
	}
}

func (h *liveHub[T]) publish(key string, value T, force bool) {
	fp, hasFP := snapshotFingerprint(value)
	h.mu.Lock()
	defer h.mu.Unlock()
	if !force && hasFP {
		if prev, ok := h.lastHash[key]; ok && prev == fp {
			return
		}
	}
	if hasFP {
		h.lastHash[key] = fp
	}
	h.lastValue[key] = value
	h.hasLast[key] = true
	for ch := range h.subs[key] {
		select {
		case ch <- value:
		default:
			// The next snapshot supersedes this one; never block the producer.
		}
	}
}

type TaskLiveStats struct {
	EngineMode        string `json:"engine_mode"`
	InFlight          int    `json:"in_flight"`
	GoalsTotal        int    `json:"goals_total"`
	GoalsMet          int    `json:"goals_met"`
	Paused            bool   `json:"paused"`
	Running           bool   `json:"running"`
	LLMInFlight       int    `json:"llm_in_flight"`
	LastActivity      int64  `json:"last_activity"`
	Stalled           bool   `json:"stalled"`
	PendingIntercepts int    `json:"pending_intercepts"`
	ChatRunning       bool   `json:"chat_running"`
	PlannerRunning    bool   `json:"planner_running"`
}

type TaskLiveEvent struct {
	Task  TaskDTO       `json:"task"`
	Stats TaskLiveStats `json:"stats"`
	At    int64         `json:"at"`
	Error string        `json:"error,omitempty"`
}

type ApprovalLiveEvent struct {
	Pending      []interceptPendingDTO `json:"pending"`
	PendingCount int                   `json:"pending_count"`
	SLA          *db.InterceptSLAStats `json:"sla,omitempty"`
	At           int64                 `json:"at"`
	Error        string                `json:"error,omitempty"`
}

func (s *Server) taskLiveSnapshot(taskID string) TaskLiveEvent {
	t := s.m.ResolveTask(taskID)
	if t == nil {
		return TaskLiveEvent{At: time.Now().Unix(), Error: "task not found"}
	}
	status := s.resolvedTaskStatus(t)
	stats := TaskLiveStats{}
	if states, err := t.Store.CountKindStates(db.KindIntent); err == nil {
		stats.InFlight = states["running"]
	}
	if states, err := t.Store.CountKindStates(db.KindGoal); err == nil {
		stats.GoalsMet = states["met"]
		for _, n := range states {
			stats.GoalsTotal += n
		}
	}
	stats.Paused = s.engine.IsPaused(t.ID)
	stats.LastActivity = s.engine.LastActivity(t.ID)
	stats.LLMInFlight = int(s.engine.ActiveLLMCalls(t.ID))
	stats.Running = s.engine.ReadyFor(t) && s.engine.Started(t.ID) && !stats.Paused
	stats.Stalled = stats.Running && stats.LLMInFlight == 0 && stats.InFlight > 0 &&
		stats.LastActivity > 0 && time.Now().Unix()-stats.LastActivity > 120
	switch {
	case stats.Paused:
		stats.EngineMode = "paused"
	case stats.Stalled:
		stats.EngineMode = "stalled"
	case stats.Running && stats.LLMInFlight > 0:
		stats.EngineMode = "exploring"
	default:
		stats.EngineMode = "idle"
	}
	if n, err := s.m.PG().CountTaskPendingIntercepts(t.ID); err == nil {
		stats.PendingIntercepts = n
	}
	s.chatRuns.mu.Lock()
	stats.ChatRunning = s.chatRuns.busy[t.ID]
	s.chatRuns.mu.Unlock()
	stats.PlannerRunning = s.engine.IsPlannerRunning(t.ID)
	return TaskLiveEvent{Task: taskDTO(t, status), Stats: stats, At: time.Now().Unix()}
}

func (s *Server) approvalLiveSnapshot() ApprovalLiveEvent {
	pg := s.m.PG()
	if pg == nil {
		return ApprovalLiveEvent{At: time.Now().Unix(), Error: "database unavailable"}
	}
	pending, err := pg.ListPendingIntercepts()
	if err != nil {
		return ApprovalLiveEvent{At: time.Now().Unix(), Error: err.Error()}
	}
	out := make([]interceptPendingDTO, 0, len(pending))
	for i := range pending {
		out = append(out, pendingApprovalDTO(&pending[i]))
	}
	sla, _ := pg.InterceptSLAStats(3600)
	return ApprovalLiveEvent{Pending: out, PendingCount: len(out), SLA: sla, At: time.Now().Unix()}
}

func writeSSEJSON(w http.ResponseWriter, flusher http.Flusher, event string, v any) bool {
	body, err := json.Marshal(v)
	if err != nil {
		return false
	}
	return sseWrite(w, flusher, fmt.Sprintf("event: %s\ndata: %s\n\n", event, body))
}

func (s *Server) taskLiveStream(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("id")
	if s.m.ResolveTask(taskID) == nil {
		writeErr(w, 404, "task not found")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming unsupported")
		return
	}
	s.liveInit.Do(func() {
		if s.taskLive == nil {
			s.taskLive = newLiveHubWithContext[TaskLiveEvent](s.ctx, defaultMaxLiveSubscribers)
		}
		if s.approvalLive == nil {
			s.approvalLive = newLiveHubWithContext[ApprovalLiveEvent](s.ctx, defaultMaxLiveSubscribers)
		}
	})
	// Admit subscriber BEFORE writing SSE headers/200 so capacity rejections
	// return a real HTTP 429 JSON error.
	ch, unsub, ok := s.taskLive.trySubscribe(taskID, func() TaskLiveEvent { return s.taskLiveSnapshot(taskID) })
	if !ok {
		writeErr(w, http.StatusTooManyRequests, "SSE 活跃订阅数已达上限，请关闭多余标签页后重试")
		return
	}
	defer unsub()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	if !sseWrite(w, flusher, "retry: 3000\n\n") {
		return
	}
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	var srvDone <-chan struct{}
	if s.ctx != nil {
		srvDone = s.ctx.Done()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-srvDone:
			return
		case ev := <-ch:
			if !writeSSEJSON(w, flusher, "task", ev) {
				return
			}
		case <-ping.C:
			if !sseWrite(w, flusher, ": ping\n\n") {
				return
			}
		}
	}
}

func (s *Server) approvalLiveStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming unsupported")
		return
	}
	s.liveInit.Do(func() {
		if s.taskLive == nil {
			s.taskLive = newLiveHubWithContext[TaskLiveEvent](s.ctx, defaultMaxLiveSubscribers)
		}
		if s.approvalLive == nil {
			s.approvalLive = newLiveHubWithContext[ApprovalLiveEvent](s.ctx, defaultMaxLiveSubscribers)
		}
	})
	ch, unsub, ok := s.approvalLive.trySubscribe("pending", s.approvalLiveSnapshot)
	if !ok {
		writeErr(w, http.StatusTooManyRequests, "SSE 活跃订阅数已达上限，请关闭多余标签页后重试")
		return
	}
	defer unsub()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	if !sseWrite(w, flusher, "retry: 3000\n\n") {
		return
	}
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	var srvDone <-chan struct{}
	if s.ctx != nil {
		srvDone = s.ctx.Done()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-srvDone:
			return
		case ev := <-ch:
			if !writeSSEJSON(w, flusher, "approvals", ev) {
				return
			}
		case <-ping.C:
			if !sseWrite(w, flusher, ": ping\n\n") {
				return
			}
		}
	}
}

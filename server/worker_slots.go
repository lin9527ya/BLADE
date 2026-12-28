package server

import (
	"log"
	"net/http"
	"sort"
	"strconv"

	"github.com/lin9527ya/blade/db"
)

// WorkerSlotDTO is one execution slot of a task shown in the runtime cockpit.
// Legacy work#N workers bind directly to slot N; per-intent worker#<id> runs
// are projected onto free slots in stable intent-ID order so live workers
// never appear falsely idle.
type WorkerSlotDTO struct {
	Slot         int    `json:"slot"`
	Name         string `json:"name"`
	Session      string `json:"session"` // "slot:<n>" for legacy slots or "intent:<id>" for per-intent workers
	State        string `json:"state"`   // running | paused | open | idle
	IntentID     string `json:"intent_id,omitempty"`
	Summary      string `json:"summary,omitempty"`
	StartedAt    string `json:"started_at,omitempty"`
	LastActivity string `json:"last_activity,omitempty"`
}

func assignIntentsToWorkerSlots(items []WorkerSlotDTO, legacyIntents, liveIntents []*db.Node) []WorkerSlotDTO {
	bySlot := make(map[int]*WorkerSlotDTO, len(items))
	for i := range items {
		bySlot[items[i].Slot] = &items[i]
	}
	assigned := make(map[int64]bool, len(legacyIntents)+len(liveIntents))
	for _, node := range legacyIntents {
		if node == nil {
			continue
		}
		if d := bySlot[slotNumber(node.Owner)]; d != nil {
			d.IntentID = i64s(node.ID)
			d.Summary = intentSummaryOf(node)
			d.State = node.State
			d.StartedAt = rfc3339(node.CreatedAt)
			assigned[node.ID] = true
		}
	}
	// Project per-intent workers (owner="worker#<id>" or unslotted running/paused
	// intents) onto idle slots in stable ascending intent-ID order so the cockpit
	// reflects live execution without jitter across polls.
	pending := make([]*db.Node, 0, len(liveIntents))
	for _, node := range liveIntents {
		if node == nil || assigned[node.ID] {
			continue
		}
		pending = append(pending, node)
	}
	sort.Slice(pending, func(i, j int) bool {
		if pending[i].State != pending[j].State {
			return pending[i].State == "running"
		}
		return pending[i].ID < pending[j].ID
	})
	for _, node := range pending {
		placed := false
		for i := range items {
			if items[i].IntentID == "" {
				items[i].IntentID = i64s(node.ID)
				if node.Owner != "" {
					items[i].Name = node.Owner
				}
				items[i].Session = "intent:" + i64s(node.ID)
				items[i].State = node.State
				items[i].Summary = intentSummaryOf(node)
				items[i].StartedAt = rfc3339(node.CreatedAt)
				placed = true
				break
			}
		}
		if !placed && node.State == "running" {
			// Extra concurrent execution (e.g. playbook validation pool) beyond base slots.
			extra := WorkerSlotDTO{
				Slot:      len(items) + 1,
				Name:      node.Owner,
				Session:   "intent:" + i64s(node.ID),
				State:     node.State,
				IntentID:  i64s(node.ID),
				Summary:   intentSummaryOf(node),
				StartedAt: rfc3339(node.CreatedAt),
			}
			if extra.Name == "" {
				extra.Name = "worker#" + i64s(node.ID)
			}
			items = append(items, extra)
		}
	}
	return items
}

// workerSlots returns the task's fixed N worker slots with their current intent.
func (s *Server) workerSlots(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.PathValue("id"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	n := s.m.TaskWorkerSlots(t.ID)
	if n <= 0 {
		n = 1
	}
	names := make([]string, n)
	nums := make([]int, n)
	for i := 0; i < n; i++ {
		nums[i] = i + 1
		names[i] = slotName(i + 1)
	}
	items := make([]WorkerSlotDTO, n)
	for i := range items {
		items[i] = WorkerSlotDTO{Slot: i + 1, Name: names[i], Session: "slot:" + strconv.Itoa(i+1), State: "idle"}
	}
	var legacyIntents []*db.Node
	if intents, err := t.Store.ActiveSlotIntents(names); err != nil {
		log.Printf("[worker-slots] task=%s intents: %v", t.ID, err)
	} else {
		legacyIntents = intents
	}
	var liveIntents []*db.Node
	if running, err := t.Store.ListByKindState(db.KindIntent, "running", n*3); err == nil {
		liveIntents = append(liveIntents, running...)
	}
	if paused, err := t.Store.ListByKindState(db.KindIntent, "paused", n); err == nil {
		liveIntents = append(liveIntents, paused...)
	}
	items = assignIntentsToWorkerSlots(items, legacyIntents, liveIntents)
	if last, err := t.Store.LastActivityBySlot(nums); err == nil {
		for i := range items {
			if items[i].Slot <= len(nums) {
				if ts, ok := last[items[i].Slot]; ok && items[i].LastActivity == "" {
					items[i].LastActivity = rfc3339(ts)
				}
			}
		}
	}
	writeJSON(w, 200, map[string]any{"slots": items, "count": len(items)})
}

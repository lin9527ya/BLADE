package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

var honeypotScanLast sync.Map // taskID -> time.Time (automatic scan throttle)

func (s *Server) honeypotTask(r *http.Request) *Task {
	id := r.PathValue("id")
	if strings.TrimSpace(id) == "" {
		return nil
	}
	t := s.m.ResolveTask(id)
	if t == nil || t.Store == nil {
		return nil
	}
	return t
}

// GET /api/tasks/{id}/honeypot/reviews?status=
func (s *Server) listHoneypotReviews(w http.ResponseWriter, r *http.Request) {
	t := s.honeypotTask(r)
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	rows, err := t.Store.ListHoneypotReviews(r.URL.Query().Get("status"), 200)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": rows, "review_only": true})
}

// POST /api/tasks/{id}/honeypot/scan — run the passive traffic fingerprint
// scanner (read-only over recorded traffic; no active probing) and upsert the
// weak signals into this task's review ledger. Signals are advisory only.
func (s *Server) scanHoneypotSignals(w http.ResponseWriter, r *http.Request) {
	t := s.honeypotTask(r)
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	tr := s.m.Traffic()
	signals := []map[string]any{}
	if tr != nil {
		raw, err := tr.PassiveHoneypotSignals(50)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		for _, sig := range raw {
			evidence := map[string]any{
				"kind": sig.Kind, "host": sig.Host, "hosts": sig.Hosts,
				"exchange_ids": sig.ExchangeIDs, "count": sig.Count,
				"server": sig.Server, "summary": sig.Summary, "review_only": true,
			}
			ev, _ := json.Marshal(evidence)
			_ = ev
			host := sig.Host
			if host == "" && len(sig.Hosts) > 0 {
				host = strings.Join(sig.Hosts, ",")
			}
			if _, err := t.Store.RecordHoneypotReview(0, host, sig.Kind, evidence); err != nil {
				continue
			}
			signals = append(signals, map[string]any{
				"kind": sig.Kind, "host": sig.Host, "hosts": sig.Hosts,
				"count": sig.Count, "summary": sig.Summary, "review_only": true,
			})
		}
	}
	rows, _ := t.Store.ListHoneypotReviews("", 200)
	writeJSON(w, 200, map[string]any{
		"signals": signals, "reviews": rows, "review_only": true,
		"note": "被动流量指纹仅作为疑似诱饵复核信号，不自动停止或降级任务探索",
	})
}

// PATCH /api/tasks/{id}/honeypot/reviews/{rid}  {status, note}
// Review states: suspected | reviewing | confirmed_decoy | dismissed. The
// manual review workflow records an operator decision; it never mutates
// scheduling automatically.
func (s *Server) reviewHoneypotSignal(w http.ResponseWriter, r *http.Request) {
	t := s.honeypotTask(r)
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	rid, err := strconv.ParseInt(r.PathValue("rid"), 10, 64)
	if err != nil || rid <= 0 {
		writeErr(w, 400, "review id 无效")
		return
	}
	var req struct {
		Status string `json:"status"`
		Note   string `json:"note"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	reviewer := "operator"
	row, err := t.Store.ReviewHoneypotReview(rid, req.Status, req.Note, reviewer)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || strings.Contains(err.Error(), "no rows") {
			writeErr(w, 404, "review not found")
			return
		}
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, row)
}

// scanHoneypotPassively runs the passive traffic fingerprint scan for an active
// task at most once every five minutes, upserting advisory review rows.
func (e *Engine) scanHoneypotPassively(t *Task) {
	if e == nil || e.m == nil || t == nil || t.Store == nil {
		return
	}
	if e.IsPaused(t.ID) || e.IsDeleting(t.ID) || isTerminalStatus(e.m.TaskStatus(t.ID)) {
		return
	}
	now := time.Now()
	if prev, ok := honeypotScanLast.Load(t.ID); ok {
		if ts, ok := prev.(time.Time); ok && now.Sub(ts) < 5*time.Minute {
			return
		}
	}
	honeypotScanLast.Store(t.ID, now)
	tr := e.m.Traffic()
	if tr == nil {
		return
	}
	signals, err := tr.PassiveHoneypotSignals(20)
	if err != nil {
		return
	}
	for _, sig := range signals {
		host := sig.Host
		if host == "" && len(sig.Hosts) > 0 {
			host = strings.Join(sig.Hosts, ",")
		}
		_, _ = t.Store.RecordHoneypotReview(0, host, sig.Kind, map[string]any{
			"kind": sig.Kind, "host": sig.Host, "hosts": sig.Hosts,
			"exchange_ids": sig.ExchangeIDs, "count": sig.Count,
			"server": sig.Server, "summary": sig.Summary, "review_only": true,
			"source": "auto_passive_scan",
		})
	}
}

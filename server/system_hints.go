package server

import (
	"fmt"
	"sync/atomic"

	"github.com/lin9527ya/blade/db"
)

var systemHintsEmittedTotal atomic.Int64

// EmitSystemHint persists a typed, deduplicated, expiring system hint onto the
// blackboard and optionally steers targeted running workers.
//
// Autonomy guardrails:
//   - KnowledgeSource hints (source="knowledge_source") NEVER call SteerWork so
//     they cannot interrupt an actively digging worker.
//   - Deduplication prevents repeated identical advisories from spamming either
//     the blackboard or live worker sessions.
func (e *Engine) EmitSystemHint(t *Task, spec db.SystemHintSpec, steerWorkers bool) (int64, bool, error) {
	if e == nil || t == nil || t.Store == nil {
		return 0, false, fmt.Errorf("engine or task store unavailable")
	}
	id, created, err := t.Store.AddSystemHint(spec)
	if err != nil || !created {
		return id, created, err
	}
	systemHintsEmittedTotal.Add(1)

	e.emitActivity(t, db.Activity{
		Worker:  "system",
		Kind:    "text",
		Summary: fmt.Sprintf("[%s] %s", spec.Source, preview(spec.Text, 160)),
	})

	// Never interrupt running workers for low-urgency knowledge_source or midrun_check advisories.
	if !steerWorkers || spec.Source == db.HintSourceKnowledge || spec.Source == db.HintSourceMidRunCheck {
		return id, true, nil
	}

	targetSet := map[int64]bool{}
	for _, iid := range spec.TargetIntentIDs {
		if iid > 0 && e.isWorkRunning(iid) {
			targetSet[iid] = true
		}
	}
	if len(targetSet) == 0 && len(spec.AssetIDs) > 0 {
		if targets, terr := t.Store.RunningIntentsForAssets(spec.AssetIDs, 0); terr == nil {
			for _, iid := range targets {
				if iid > 0 && e.isWorkRunning(iid) {
					targetSet[iid] = true
				}
			}
		}
	}
	isUrgent := spec.Source == db.HintSourceHuman ||
		spec.Source == db.HintSourceHostile ||
		spec.Source == db.HintSourceTMS
	for iid := range targetSet {
		if isUrgent {
			_ = e.SteerWork(iid, spec.Text)
		} else {
			_, _ = e.SteerWorkAdvisory(iid, "hint:"+spec.Source, spec.Text)
		}
	}
	return id, true, nil
}

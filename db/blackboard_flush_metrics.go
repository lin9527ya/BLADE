package db

import (
	"database/sql"
	"log"
	"sync/atomic"
	"time"
)

const (
	blackboardFlushSlowThreshold = 50 * time.Millisecond
	blackboardFlushWarnThreshold = 250 * time.Millisecond
)

// BlackboardFlushMetricsSnapshot captures process-wide blackboard commit/flush
// latency (including deferred blackboard_versions FOR UPDATE lock waits).
type BlackboardFlushMetricsSnapshot struct {
	CommitsTotal     uint64 `json:"commits_total"`
	SlowCommitsTotal uint64 `json:"slow_commits_total"`
	MaxCommitMS      int64  `json:"max_commit_ms"`
	AvgCommitMS      int64  `json:"avg_commit_ms"`
}

var (
	bbFlushCommitsTotal atomic.Uint64
	bbFlushSlowTotal    atomic.Uint64
	bbFlushTotalNS      atomic.Int64
	bbFlushMaxNS        atomic.Int64
)

// ObserveBlackboardFlushDuration records the duration of a blackboard write
// commit (where PostgreSQL's DEFERRABLE trg_blackboard_flush acquires
// blackboard_versions FOR UPDATE and merges outbox events).
func ObserveBlackboardFlushDuration(op string, d time.Duration) {
	if d < 0 {
		d = 0
	}
	ns := d.Nanoseconds()
	bbFlushCommitsTotal.Add(1)
	bbFlushTotalNS.Add(ns)
	if d >= blackboardFlushSlowThreshold {
		bbFlushSlowTotal.Add(1)
	}
	for {
		cur := bbFlushMaxNS.Load()
		if ns <= cur || bbFlushMaxNS.CompareAndSwap(cur, ns) {
			break
		}
	}
	if d >= blackboardFlushWarnThreshold {
		log.Printf("[blackboard-flush] slow commit op=%s dur=%s (possible blackboard_versions lock contention)", op, d.Round(time.Millisecond))
	}
}

func commitBlackboardTx(tx *sql.Tx, op string) error {
	start := time.Now()
	err := tx.Commit()
	if err == nil {
		ObserveBlackboardFlushDuration(op, time.Since(start))
	}
	return err
}

// BlackboardFlushMetrics returns a lock-free point-in-time snapshot of
// blackboard commit/flush latency counters for Prometheus and diagnostics.
func BlackboardFlushMetrics() BlackboardFlushMetricsSnapshot {
	commits := bbFlushCommitsTotal.Load()
	totalNS := bbFlushTotalNS.Load()
	maxNS := bbFlushMaxNS.Load()
	var avgMS int64
	if commits > 0 {
		avgMS = (totalNS / int64(commits)) / int64(time.Millisecond)
	}
	return BlackboardFlushMetricsSnapshot{
		CommitsTotal:     commits,
		SlowCommitsTotal: bbFlushSlowTotal.Load(),
		MaxCommitMS:      maxNS / int64(time.Millisecond),
		AvgCommitMS:      avgMS,
	}
}

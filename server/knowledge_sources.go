package server

import (
	"context"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/traffic"
)

// KnowledgeEventKind identifies blackboard lifecycle events subscribed by
// deterministic 0-Token knowledge sources (Blackboard 2.0 P0.4).
type KnowledgeEventKind string

const (
	KSEventAssetsChanged KnowledgeEventKind = "assets_changed"
	KSEventTrafficWindow KnowledgeEventKind = "traffic_window"
)

var knowledgeSourceLeadsTotal atomic.Int64

// KnowledgeSourceEnv provides strictly scoped read/write handles to a
// deterministic 0-Token knowledge source. Sources NEVER auto-create intents,
// NEVER occupy Planner hardCap/Worker slots, and NEVER interrupt running workers.
type KnowledgeSourceEnv struct {
	Engine  *Engine
	Task    *Task
	TaskID  int64
	Store   *db.ExplorationStore
	Assets  *db.AssetStore
	Traffic *traffic.Traffic
}

// KnowledgeSourceResult summarizes how many deduplicated pointer facts were
// written during one pass.
type KnowledgeSourceResult struct {
	LeadsWritten int
}

// KnowledgeSource is a deterministic 0-Token Go observer that indexes exact
// structured metadata (e.g. local CVE table match, recorded HTTP cross-identity
// metadata) and surfaces lightweight pointers for the LLM to read directly.
type KnowledgeSource interface {
	Name() string
	Handles(kind KnowledgeEventKind) bool
	Cooldown() time.Duration
	Run(ctx context.Context, env KnowledgeSourceEnv) (KnowledgeSourceResult, error)
}

// KnowledgeSourceRunner coordinates cooldowns and safe execution across all
// registered deterministic 0-Token knowledge sources.
type KnowledgeSourceRunner struct {
	sources  []KnowledgeSource
	mu       sync.Mutex
	lastRuns map[string]time.Time
}

func newDefaultKnowledgeSourceRunner() *KnowledgeSourceRunner {
	return &KnowledgeSourceRunner{
		sources: []KnowledgeSource{
			&cveMatcherKnowledgeSource{},
			&trafficDiffKnowledgeSource{},
		},
		lastRuns: map[string]time.Time{},
	}
}

func (r *KnowledgeSourceRunner) ForgetTask(taskID string) {
	if r == nil || taskID == "" {
		return
	}
	prefix := taskID + "|"
	r.mu.Lock()
	for k := range r.lastRuns {
		if strings.HasPrefix(k, prefix) {
			delete(r.lastRuns, k)
		}
	}
	r.mu.Unlock()
}

func (r *KnowledgeSourceRunner) Dispatch(ctx context.Context, kind KnowledgeEventKind, env KnowledgeSourceEnv) int {
	if r == nil || env.Task == nil || env.Store == nil || env.TaskID <= 0 {
		return 0
	}
	total := 0
	now := time.Now()
	for _, src := range r.sources {
		if src == nil || !src.Handles(kind) {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		key := env.Task.ID + "|" + src.Name()
		cd := src.Cooldown()
		r.mu.Lock()
		if prev, ok := r.lastRuns[key]; ok && cd > 0 && now.Sub(prev) < cd {
			r.mu.Unlock()
			continue
		}
		r.lastRuns[key] = now
		r.mu.Unlock()

		res, err := src.Run(ctx, env)
		if err != nil {
			log.Printf("[ks:%s] task %s pass failed: %v", src.Name(), env.Task.ID, err)
			continue
		}
		if res.LeadsWritten > 0 {
			knowledgeSourceLeadsTotal.Add(int64(res.LeadsWritten))
			total += res.LeadsWritten
		}
	}
	return total
}

func (e *Engine) runKnowledgeSources(ctx context.Context, t *Task, kind KnowledgeEventKind) int {
	if e == nil || t == nil || t.Store == nil || e.m == nil {
		return 0
	}
	if e.IsPaused(t.ID) || e.IsDeleting(t.ID) {
		return 0
	}
	taskID := parseIntDefault(t.ID)
	if taskID <= 0 {
		return 0
	}
	e.ksOnce.Do(func() {
		if e.ksRunner == nil {
			e.ksRunner = newDefaultKnowledgeSourceRunner()
		}
	})
	return e.ksRunner.Dispatch(ctx, kind, KnowledgeSourceEnv{
		Engine:  e,
		Task:    t,
		TaskID:  taskID,
		Store:   t.Store,
		Assets:  e.m.Assets(),
		Traffic: e.m.Traffic(),
	})
}

package agent

import (
	"sync"
	"time"
)

// Projection cache: only the graph-derived core is cached by blackboard
// revision. External state (company knowledge, playbooks, CVEs, asset scope,
// coverage, related-task summaries) never enters the cache; it is refreshed on
// every hit so knowledge deprecation or scope changes are visible immediately
// even though they do not advance the blackboard revision.
type projectionCacheEntry struct {
	at    uint64
	until time.Time
	val   map[string]any
}

var (
	projectionCacheMu sync.Mutex
	projectionCache   = map[string]projectionCacheEntry{}
	projectionClock   uint64
)

const (
	projectionCacheMax = 256
	projectionCacheTTL = 60 * time.Second
)

var externalProjectionKeys = []string{
	"company_knowledge", "company_knowledge_note",
	"matching_playbooks", "matching_playbooks_note",
	"matching_cves", "matching_cves_note",
	"coverage", "task", "campaign", "asset_scope",
	"tunnels", "execution_state_unknown", "related_tasks_summary",
}

func stripExternalProjection(out map[string]any) map[string]any {
	core := cloneTopMap(out)
	for _, k := range externalProjectionKeys {
		delete(core, k)
	}
	return core
}

func projectionCacheGet(key string) map[string]any {
	projectionCacheMu.Lock()
	defer projectionCacheMu.Unlock()
	e, ok := projectionCache[key]
	if !ok || time.Now().After(e.until) {
		if ok {
			delete(projectionCache, key)
		}
		return nil
	}
	projectionClock++
	e.at = projectionClock
	projectionCache[key] = e
	return cloneTopMap(e.val)
}

func projectionCachePut(key string, out map[string]any) {
	core := stripExternalProjection(out)
	projectionCacheMu.Lock()
	defer projectionCacheMu.Unlock()
	projectionClock++
	projectionCache[key] = projectionCacheEntry{at: projectionClock, until: time.Now().Add(projectionCacheTTL), val: core}
	if len(projectionCache) <= projectionCacheMax {
		return
	}
	var oldestKey string
	var oldest uint64
	for k, e := range projectionCache {
		if oldestKey == "" || e.at < oldest {
			oldestKey, oldest = k, e.at
		}
	}
	delete(projectionCache, oldestKey)
}

// overlayExternalProjection refreshes the non-graph sections on a cache hit.
func (t *ToolSet) overlayExternalProjection(out map[string]any, deltaOnly bool) {
	if out == nil || t == nil || t.ts == nil {
		return
	}
	if deltaOnly {
		t.populateCoverageSummary(out)
		return
	}
	t.populatePriorKnowledge(out)
	// Full view carries campaign/asset_scope (not task) plus coverage.
	tmp := map[string]any{}
	t.populateTaskAndScope(tmp)
	for _, k := range []string{"task", "campaign", "asset_scope"} {
		if v, ok := tmp[k]; ok {
			out[k] = v
		}
	}
	t.populateCoverageSummary(out)
	rows := t.relatedTaskOverviews()
	summary := make([]map[string]any, 0, 8)
	for _, item := range rows {
		if len(summary) >= 8 {
			break
		}
		brief := map[string]any{}
		for _, field := range []string{"task_id", "name", "description", "findings_total", "footholds_total", "credentials_total", "facts"} {
			if v, exists := item[field]; exists {
				brief[field] = v
			}
		}
		if len(brief) > 0 {
			summary = append(summary, brief)
		}
	}
	if len(summary) > 0 {
		out["related_tasks_summary"] = summary
	}
}

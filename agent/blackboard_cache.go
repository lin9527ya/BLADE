package agent

import (
	"sync"
)

// projectionCache keeps the rendered planner/worker blackboard projection for a
// given (exploration, epoch, revision, view, cursor, limit). Callers treat the
// returned map as read-only; we hand out a shallow top-level copy so adding a
// key in one caller cannot corrupt the cached entry.
type projectionCacheEntry struct {
	at  uint64
	val map[string]any
}

var (
	projectionCacheMu sync.Mutex
	projectionCache   = map[string]projectionCacheEntry{}
	projectionClock   uint64
)

const projectionCacheMax = 256

func projectionCacheGet(key string) map[string]any {
	projectionCacheMu.Lock()
	defer projectionCacheMu.Unlock()
	e, ok := projectionCache[key]
	if !ok {
		return nil
	}
	projectionClock++
	e.at = projectionClock
	projectionCache[key] = e
	return cloneTopMap(e.val)
}

func projectionCachePut(key string, val map[string]any) {
	projectionCacheMu.Lock()
	defer projectionCacheMu.Unlock()
	projectionClock++
	projectionCache[key] = projectionCacheEntry{at: projectionClock, val: cloneTopMap(val)}
	if len(projectionCache) <= projectionCacheMax {
		return
	}
	// Evict the least recently used entry (bounded scan; cache is small).
	var oldestKey string
	var oldest uint64
	for k, e := range projectionCache {
		if oldestKey == "" || e.at < oldest {
			oldestKey, oldest = k, e.at
		}
	}
	delete(projectionCache, oldestKey)
}

func cloneTopMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

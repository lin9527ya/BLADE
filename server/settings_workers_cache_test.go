package server

import (
	"testing"
	"time"
)

func TestManagerSetWorkersCacheRefreshesImmediately(t *testing.T) {
	m := &Manager{
		workersCache: cachedWorkerInt{
			val:       4,
			expiresAt: time.Now().Add(workerCountCacheTTL),
		},
	}

	m.setWorkersCache(7)

	m.workerCountMu.Lock()
	got := m.workersCache
	m.workerCountMu.Unlock()
	if got.val != 7 {
		t.Fatalf("expected workersCache.val=7 after setWorkersCache, got %d", got.val)
	}
	if !got.expiresAt.After(time.Now()) {
		t.Fatalf("expected workersCache.expiresAt in future, got %v", got.expiresAt)
	}

	// Non-positive values must be ignored so invalid input never poisons the cache.
	m.setWorkersCache(0)
	m.setWorkersCache(-3)
	m.workerCountMu.Lock()
	gotAfterInvalid := m.workersCache.val
	m.workerCountMu.Unlock()
	if gotAfterInvalid != 7 {
		t.Fatalf("expected invalid values to keep workersCache.val=7, got %d", gotAfterInvalid)
	}
}

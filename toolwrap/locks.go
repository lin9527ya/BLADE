package toolwrap

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

var reURLInText = regexp.MustCompile(`https?://[^\s"'` + "`" + `<>)\]]+`)

// CanonicalHost extracts a normalized lowercase host[:non-default-port] from a raw
// URL, host string, or command/JSON snippet. Pure deterministic string logic — zero
// DNS lookups or alias expansion overhead.
func CanonicalHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	candidate := raw
	if m := reURLInText.FindString(raw); m != "" {
		candidate = m
	} else if !strings.Contains(candidate, "://") {
		candidate = "http://" + candidate
	}
	u, err := url.Parse(candidate)
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return ""
	}
	port := strings.TrimSpace(u.Port())
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		return net.JoinHostPort(host, port)
	}
	return host
}

type hostLockEntry struct {
	mu      sync.Mutex
	readers int
	writer  bool
	waiters []chan struct{}
}

func (e *hostLockEntry) acquire(ctx context.Context, mutating bool) (func(), error) {
	for {
		e.mu.Lock()
		if mutating {
			if !e.writer && e.readers == 0 {
				e.writer = true
				e.mu.Unlock()
				return e.releaseWriter, nil
			}
		} else {
			if !e.writer {
				e.readers++
				e.mu.Unlock()
				return e.releaseReader, nil
			}
		}
		ch := make(chan struct{})
		e.waiters = append(e.waiters, ch)
		e.mu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (e *hostLockEntry) wakeLocked() {
	for _, ch := range e.waiters {
		close(ch)
	}
	e.waiters = nil
}

func (e *hostLockEntry) releaseWriter() {
	e.mu.Lock()
	e.writer = false
	e.wakeLocked()
	e.mu.Unlock()
}

func (e *hostLockEntry) releaseReader() {
	e.mu.Lock()
	if e.readers > 0 {
		e.readers--
	}
	if e.readers == 0 {
		e.wakeLocked()
	}
	e.mu.Unlock()
}

// HostLockManager provides in-process per-(taskID, host) read/write locks with
// context cancellation support.
type HostLockManager struct {
	mu    sync.Mutex
	locks map[string]*hostLockEntry
}

func NewHostLockManager() *HostLockManager {
	return &HostLockManager{locks: map[string]*hostLockEntry{}}
}

// Acquire takes a shared read lock or exclusive write lock for (taskID, host).
// Empty host is a no-op returning an empty unlock function.
func (m *HostLockManager) Acquire(ctx context.Context, taskID int64, host string, mutating bool) (func(), error) {
	host = CanonicalHost(host)
	if host == "" {
		return func() {}, nil
	}
	key := fmt.Sprintf("%d|%s", taskID, host)
	m.mu.Lock()
	entry := m.locks[key]
	if entry == nil {
		entry = &hostLockEntry{}
		m.locks[key] = entry
	}
	m.mu.Unlock()
	return entry.acquire(ctx, mutating)
}

// ClearTask removes cached lock entries for a deleted/stopped task.
func (m *HostLockManager) ClearTask(taskID int64) {
	if m == nil || taskID <= 0 {
		return
	}
	prefix := fmt.Sprintf("%d|", taskID)
	m.mu.Lock()
	for k := range m.locks {
		if strings.HasPrefix(k, prefix) {
			delete(m.locks, k)
		}
	}
	m.mu.Unlock()
}

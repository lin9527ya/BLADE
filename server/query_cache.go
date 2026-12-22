package server

import (
	"context"
	"sync"
	"time"

	"github.com/lin9527ya/blade/db"
)

// These two aggregates are whole-database scans but change slowly relative to
// list/dashboard polling. A short shared TTL plus singleflight coalescing
// ensures concurrent dashboard/list refreshes on TTL expiry execute at most one
// database scan instead of stampeding PostgreSQL.
const (
	lastActivityCacheTTL = 5 * time.Second
	dashboardTokenTTL    = 15 * time.Second
	dashboardOpsTTL      = 15 * time.Second
)

type flightCall[T any] struct {
	done chan struct{}
	val  T
	err  error
}

type singleFlight[T any] struct {
	mu     sync.Mutex
	active *flightCall[T]
}

// Do coalesces concurrent invocations so only one leader executes fn while
// followers wait for the same result (or respect their own ctx cancellation).
func (g *singleFlight[T]) Do(ctx context.Context, fn func() (T, error)) (T, error) {
	g.mu.Lock()
	if c := g.active; c != nil {
		g.mu.Unlock()
		select {
		case <-c.done:
			return c.val, c.err
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
	}
	c := &flightCall[T]{done: make(chan struct{})}
	g.active = c
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		g.active = nil
		g.mu.Unlock()
		close(c.done)
	}()
	c.val, c.err = fn()
	return c.val, c.err
}

type queryCacheState struct {
	mu sync.Mutex

	lastActivity   map[int64]int64
	lastActivityAt time.Time
	lastActFlight  singleFlight[map[int64]int64]

	dashboardTokens   db.DashboardTaskTokens
	dashboardTokensAt time.Time
	tokensFlight      singleFlight[db.DashboardTaskTokens]

	dashboardOps   db.DashboardOpsSummary
	dashboardOpsAt time.Time
	opsFlight      singleFlight[db.DashboardOpsSummary]
}

func (s *Server) cachedLastActivity(ctx context.Context) map[int64]int64 {
	s.queryCache.mu.Lock()
	if s.queryCache.lastActivity != nil && time.Since(s.queryCache.lastActivityAt) < lastActivityCacheTTL {
		value := s.queryCache.lastActivity
		s.queryCache.mu.Unlock()
		return value
	}
	stale := s.queryCache.lastActivity
	s.queryCache.mu.Unlock()

	if s.m == nil {
		return stale
	}
	pg := s.m.PG()
	if pg == nil {
		return stale
	}
	value, err := s.queryCache.lastActFlight.Do(ctx, func() (map[int64]int64, error) {
		v, err := pg.LastActivityAllContext(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		s.queryCache.mu.Lock()
		s.queryCache.lastActivity = v
		s.queryCache.lastActivityAt = time.Now()
		s.queryCache.mu.Unlock()
		return v, nil
	})
	if err != nil {
		return stale
	}
	return value
}

func (s *Server) cachedDashboardTokens(ctx context.Context) (db.DashboardTaskTokens, error) {
	s.queryCache.mu.Lock()
	if !s.queryCache.dashboardTokensAt.IsZero() && time.Since(s.queryCache.dashboardTokensAt) < dashboardTokenTTL {
		value := s.queryCache.dashboardTokens
		s.queryCache.mu.Unlock()
		return value, nil
	}
	stale := s.queryCache.dashboardTokens
	hadValue := !s.queryCache.dashboardTokensAt.IsZero()
	s.queryCache.mu.Unlock()

	if s.m == nil {
		return stale, nil
	}
	pg := s.m.PG()
	if pg == nil {
		return stale, nil
	}
	value, err := s.queryCache.tokensFlight.Do(ctx, func() (db.DashboardTaskTokens, error) {
		v, err := pg.DashboardTaskTokensContext(context.WithoutCancel(ctx))
		if err != nil {
			return db.DashboardTaskTokens{}, err
		}
		s.queryCache.mu.Lock()
		s.queryCache.dashboardTokens = v
		s.queryCache.dashboardTokensAt = time.Now()
		s.queryCache.mu.Unlock()
		return v, nil
	})
	if err != nil {
		if hadValue {
			return stale, nil
		}
		return db.DashboardTaskTokens{
			ByProfile: []db.DashboardTaskTokenProfile{},
			Daily:     []db.DashboardTaskTokenDay{},
		}, err
	}
	return value, nil
}

func (s *Server) cachedDashboardOps(ctx context.Context) (db.DashboardOpsSummary, error) {
	s.queryCache.mu.Lock()
	if !s.queryCache.dashboardOpsAt.IsZero() && time.Since(s.queryCache.dashboardOpsAt) < dashboardOpsTTL {
		value := s.queryCache.dashboardOps
		s.queryCache.mu.Unlock()
		return value, nil
	}
	stale := s.queryCache.dashboardOps
	hadValue := !s.queryCache.dashboardOpsAt.IsZero()
	s.queryCache.mu.Unlock()

	if s.m == nil {
		return stale, nil
	}
	pg := s.m.PG()
	if pg == nil {
		return stale, nil
	}
	value, err := s.queryCache.opsFlight.Do(ctx, func() (db.DashboardOpsSummary, error) {
		v, err := pg.DashboardOpsSummaryContext(context.WithoutCancel(ctx))
		if err != nil {
			return db.DashboardOpsSummary{}, err
		}
		s.queryCache.mu.Lock()
		s.queryCache.dashboardOps = v
		s.queryCache.dashboardOpsAt = time.Now()
		s.queryCache.mu.Unlock()
		return v, nil
	})
	if err != nil {
		if hadValue {
			return stale, nil
		}
		return db.DashboardOpsSummary{}, err
	}
	return value, nil
}

package llmpool

import "context"

// cacheAffinityKey carries a provider prompt-cache affinity id (e.g. a stable
// worker slot key) that is independent from the per-intent transcript session
// id. Gateways keyed by a session header and the failover pool's sticky routing
// both use it when present so static prefixes stay on the same cache bucket
// across intents without mixing conversation history.
type cacheAffinityKey struct{}

// WithCacheAffinity attaches a cache-affinity id to ctx. Empty clears it.
func WithCacheAffinity(ctx context.Context, id string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, cacheAffinityKey{}, id)
}

// CacheAffinityFrom returns the cache-affinity id attached to ctx, if any.
func CacheAffinityFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(cacheAffinityKey{}).(string)
	return id
}

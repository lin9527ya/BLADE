package agent

import (
	"context"
	"fmt"
	"iter"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lin9527ya/Norma/llm"
)

// defaultStreamIdleTimeout is the longest silence a streaming LLM response may
// have between events. Gateways occasionally keep the connection alive but stop
// sending bytes; the SDK read loop then blocks forever and an all-idle task
// looks "running" until the task-level timeout. The watchdog cancels the
// derived context so the stream returns a retryable error while it is still in
// the pre-commit window. Complete is untouched: it has a whole-request timeout
// and a synchronous return.
const defaultStreamIdleTimeout = 180 * time.Second

// WithStreamIdleWatchdog wraps a provider's Stream path with an idle watchdog.
// idle <= 0 uses the default; BLADE_STREAM_IDLE_TIMEOUT (seconds, 0 disables)
// overrides it, read once per provider construction.
func WithStreamIdleWatchdog(prov llm.Provider, idle time.Duration) llm.Provider {
	if prov == nil {
		return nil
	}
	if v := strings.TrimSpace(os.Getenv("BLADE_STREAM_IDLE_TIMEOUT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			if n <= 0 {
				return prov
			}
			idle = time.Duration(n) * time.Second
		}
	}
	if idle <= 0 {
		idle = defaultStreamIdleTimeout
	}
	return &idleWatchdogProvider{inner: prov, idle: idle}
}

type idleWatchdogProvider struct {
	inner llm.Provider
	idle  time.Duration
}

func (w *idleWatchdogProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		wctx, wcancel := context.WithCancel(ctx)
		defer wcancel()

		var last activityStamp
		last.store(time.Now())
		done := make(chan struct{})
		var closeOnce sync.Once
		defer closeOnce.Do(func() { close(done) })

		go func() {
			ticker := time.NewTicker(max(w.idle/4, 10*time.Millisecond))
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-wctx.Done():
					return
				case <-ticker.C:
					if time.Since(last.load()) >= w.idle {
						wcancel()
						return
					}
				}
			}
		}()

		for ev, err := range w.inner.Stream(wctx, req) {
			last.store(time.Now())
			if err != nil && wctx.Err() != nil && ctx.Err() == nil {
				err = fmt.Errorf("LLM 流空闲超过 %s：已中断并交由重试层处理", w.idle)
			}
			if !yield(ev, err) || err != nil {
				return
			}
		}
	}
}

func (w *idleWatchdogProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return w.inner.Complete(ctx, req)
}

// activityStamp is the concurrency-safe last-activity timestamp shared by the
// watchdog goroutine and the stream consumer.
type activityStamp struct {
	mu sync.Mutex
	t  time.Time
}

func (a *activityStamp) store(t time.Time) {
	a.mu.Lock()
	a.t = t
	a.mu.Unlock()
}

func (a *activityStamp) load() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.t
}

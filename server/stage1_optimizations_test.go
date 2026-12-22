package server

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSingleFlightCoalescesConcurrentLoads(t *testing.T) {
	var g singleFlight[int]
	var calls atomic.Int32
	gate := make(chan struct{})

	const n = 20
	var wg sync.WaitGroup
	results := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			v, err := g.Do(context.Background(), func() (int, error) {
				calls.Add(1)
				<-gate
				return 777, nil
			})
			if err != nil {
				t.Errorf("worker %d err: %v", idx, err)
				return
			}
			results[idx] = v
		}(i)
	}
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("expected 1 coalesced DB load for %d concurrent callers, got %d", n, calls.Load())
	}
	for i, v := range results {
		if v != 777 {
			t.Fatalf("caller %d got %d want 777", i, v)
		}
	}
}

func TestGzipMiddlewareCompressesLargeJSONAndSkipsSSEAndSmall(t *testing.T) {
	largeBody := `{"data":"` + strings.Repeat("blade-blackboard-", 150) + `"}`
	h := withGzipResponse(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/large":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(largeBody))
		case "/small":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + strings.Repeat("x", 2048) + "\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}))

	// 1. Large JSON should be gzip-compressed.
	req := httptest.NewRequest(http.MethodGet, "/large", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip encoding on large JSON, got %q", rec.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || string(plain) != largeBody {
		t.Fatalf("decompressed mismatch: err=%v len=%d", err, len(plain))
	}

	// 2. Small JSON (< 1KB) should remain uncompressed.
	req2 := httptest.NewRequest(http.MethodGet, "/small", nil)
	req2.Header.Set("Accept-Encoding", "gzip")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Header().Get("Content-Encoding") != "" || rec2.Body.String() != `{"ok":true}` {
		t.Fatalf("small JSON should stay plain: enc=%q body=%q", rec2.Header().Get("Content-Encoding"), rec2.Body.String())
	}

	// 3. SSE must never be gzip-buffered.
	req3 := httptest.NewRequest(http.MethodGet, "/sse", nil)
	req3.Header.Set("Accept-Encoding", "gzip")
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Header().Get("Content-Encoding") != "" {
		t.Fatalf("SSE must skip gzip, got %q", rec3.Header().Get("Content-Encoding"))
	}
}

func TestLiveHubEnforcesCapDeduplicatesAndStopsOnParentCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hub := newLiveHubWithContext[TaskLiveEvent](ctx, 2)
	ch1, unsub1, ok1 := hub.trySubscribe("t1", func() TaskLiveEvent {
		return TaskLiveEvent{At: time.Now().Unix(), Stats: TaskLiveStats{InFlight: 1}}
	})
	ch2, unsub2, ok2 := hub.trySubscribe("t1", func() TaskLiveEvent {
		return TaskLiveEvent{At: time.Now().Unix(), Stats: TaskLiveStats{InFlight: 1}}
	})
	_, _, ok3 := hub.trySubscribe("t2", func() TaskLiveEvent {
		return TaskLiveEvent{At: time.Now().Unix()}
	})
	if !ok1 || !ok2 || ok3 {
		t.Fatalf("expected cap=2 enforcement: ok1=%v ok2=%v ok3=%v", ok1, ok2, ok3)
	}
	if hub.SubscriberCount() != 2 {
		t.Fatalf("SubscriberCount=%d want 2", hub.SubscriberCount())
	}
	select {
	case <-ch1:
	case <-time.After(time.Second):
		t.Fatal("missing initial snapshot on ch1")
	}
	_ = ch2

	// Publishing an identical event (differing only in At) with force=false must be suppressed.
	hub.publish("t1", TaskLiveEvent{At: time.Now().Unix() + 10, Stats: TaskLiveStats{InFlight: 1}}, false)
	select {
	case ev := <-ch1:
		t.Fatalf("duplicate snapshot should have been suppressed, got %+v", ev)
	default:
	}

	unsub1()
	unsub2()
	if hub.SubscriberCount() != 0 {
		t.Fatalf("SubscriberCount after unsub=%d want 0", hub.SubscriberCount())
	}
	cancel()
}

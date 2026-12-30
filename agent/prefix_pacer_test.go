package agent

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPrefixPacerLeaderFirstFlushAndConcurrencyBound(t *testing.T) {
	pacer := NewPrefixPacer(PrefixPacerConfig{
		MaxInFlight:    2,
		Stagger:        30 * time.Millisecond,
		WarmFlushDelay: 80 * time.Millisecond,
		WarmTTL:        5 * time.Minute,
	})

	leader, err := pacer.Acquire(context.Background(), "host|model|prefixA")
	if err != nil {
		t.Fatalf("leader acquire: %v", err)
	}
	if !leader.IsLeader() {
		t.Fatal("expected first caller on cold bucket to become leader")
	}

	// Sibling on a DIFFERENT prefix bucket must NOT be blocked by prefixA's cold warm.
	otherStart := time.Now()
	otherLease, err := pacer.Acquire(context.Background(), "host|model|prefixB")
	if err != nil {
		t.Fatalf("other bucket acquire: %v", err)
	}
	if time.Since(otherStart) > 40*time.Millisecond {
		t.Fatalf("different prefix bucket was blocked: %v", time.Since(otherStart))
	}
	otherLease.MarkPrefillDone(true)
	otherLease.Release()

	// Followers on prefixA wait until leader finishes prefill + WarmFlushDelay.
	followerDone := make(chan time.Time, 2)
	for i := 0; i < 2; i++ {
		go func() {
			lease, err := pacer.Acquire(context.Background(), "host|model|prefixA")
			if err != nil {
				return
			}
			followerDone <- time.Now()
			time.Sleep(40 * time.Millisecond)
			lease.Release()
		}()
	}

	// Ensure followers are blocked before leader completes prefill.
	select {
	case <-followerDone:
		t.Fatal("follower acquired before leader finished prefill")
	case <-time.After(30 * time.Millisecond):
	}

	prefillAt := time.Now()
	leader.MarkPrefillDone(true)
	leader.Release()

	firstFollowerAt := <-followerDone
	secondFollowerAt := <-followerDone
	if wait := firstFollowerAt.Sub(prefillAt); wait < 65*time.Millisecond {
		t.Fatalf("follower woke too early before WarmFlushDelay (80ms): %v", wait)
	}
	if gap := secondFollowerAt.Sub(firstFollowerAt); gap < 20*time.Millisecond {
		t.Fatalf("followers did not respect stagger (30ms): %v", gap)
	}
}

func TestPrefixPacerFailedLeaderUnblocksImmediately(t *testing.T) {
	pacer := NewPrefixPacer(PrefixPacerConfig{
		MaxInFlight:    2,
		Stagger:        0,
		WarmFlushDelay: 5 * time.Second, // long delay that MUST NOT apply on failure
	})

	leader, err := pacer.Acquire(context.Background(), "host|model|failPrefix")
	if err != nil || !leader.IsLeader() {
		t.Fatalf("leader acquire failed: %v", err)
	}

	nextCh := make(chan *PrefixLease, 1)
	go func() {
		l, err := pacer.Acquire(context.Background(), "host|model|failPrefix")
		if err == nil {
			nextCh <- l
		}
	}()
	time.Sleep(20 * time.Millisecond)

	failAt := time.Now()
	leader.MarkPrefillDone(false)
	leader.Release()

	next := <-nextCh
	defer next.Release()
	if elapsed := time.Since(failAt); elapsed > 200*time.Millisecond {
		t.Fatalf("failed leader stalled follower for %v", elapsed)
	}
	if !next.IsLeader() {
		t.Fatal("expected next caller after failed warm to become new leader")
	}
}

func TestPrefixPacerSteadyStateMaxInFlightAndContextCancel(t *testing.T) {
	pacer := NewPrefixPacer(PrefixPacerConfig{
		MaxInFlight:    2,
		Stagger:        0,
		WarmFlushDelay: 0,
	})
	// Warm the bucket first.
	warm, _ := pacer.Acquire(context.Background(), "b1")
	warm.MarkPrefillDone(true)
	warm.Release()

	l1, err := pacer.Acquire(context.Background(), "b1")
	if err != nil {
		t.Fatal(err)
	}
	l2, err := pacer.Acquire(context.Background(), "b1")
	if err != nil {
		t.Fatal(err)
	}

	// Third caller must block and exit promptly when its context is cancelled.
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	l3, err := pacer.Acquire(ctx, "b1")
	if !errors.Is(err, context.DeadlineExceeded) || l3 != nil {
		t.Fatalf("expected DeadlineExceeded, got lease=%v err=%v", l3, err)
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("context cancel took too long: %v", elapsed)
	}

	// Verify active concurrency never exceeds MaxInFlight=2 under contention.
	l1.Release()
	l2.Release()

	var cur, peak atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := pacer.Acquire(context.Background(), "b1")
			if err != nil {
				return
			}
			n := cur.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			cur.Add(-1)
			l.Release()
		}()
	}
	wg.Wait()
	if peak.Load() > 2 {
		t.Fatalf("observed peak in-flight %d > maxInFlight 2", peak.Load())
	}
	snap := pacer.Snapshot()
	if snap.WaitsTotal == 0 {
		t.Fatalf("expected waits_total > 0 under contention, got %+v", snap)
	}
}

func TestPrefixPacerAIMDDriftBackoffAndRecovery(t *testing.T) {
	now := time.Now()
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	pacer := NewPrefixPacer(PrefixPacerConfig{
		MaxInFlight:    2,
		Stagger:        200 * time.Millisecond,
		MaxStagger:     600 * time.Millisecond,
		StaggerStep:    150 * time.Millisecond,
		WarmFlushDelay: 0,
		RecoverAfter:   60 * time.Second,
		Now:            clock,
	})

	pacer.OnReplicaDrift("b-aimd")
	snap := pacer.Snapshot()
	if snap.ThrottledBuckets != 1 || snap.DriftThrottlesTotal != 1 {
		t.Fatalf("expected 1 throttled bucket & 1 drift throttle, got %+v", snap)
	}
	if snap.Buckets[0].MaxInFlight != 1 || snap.Buckets[0].StaggerMS != 350 {
		t.Fatalf("unexpected AIMD step 1 state: %+v", snap.Buckets[0])
	}

	// Second drift clamps maxInFlight at 1 and increases stagger further.
	pacer.OnReplicaDrift("b-aimd")
	snap = pacer.Snapshot()
	if snap.Buckets[0].MaxInFlight != 1 || snap.Buckets[0].StaggerMS != 500 {
		t.Fatalf("unexpected AIMD step 2 state: %+v", snap.Buckets[0])
	}

	// Healthy hit BEFORE 60s cooldown must NOT recover yet.
	advance(30 * time.Second)
	pacer.OnHealthyHit("b-aimd")
	snap = pacer.Snapshot()
	if snap.Buckets[0].MaxInFlight != 1 || snap.Buckets[0].StaggerMS != 500 {
		t.Fatalf("recovered too early before cooldown: %+v", snap.Buckets[0])
	}

	// After 60s healthy, step 1 recovery raises maxInFlight 1->2 and drops stagger 500->350.
	advance(31 * time.Second)
	pacer.OnHealthyHit("b-aimd")
	snap = pacer.Snapshot()
	if snap.Buckets[0].MaxInFlight != 2 || snap.Buckets[0].StaggerMS != 350 {
		t.Fatalf("expected partial recovery after 60s, got %+v", snap.Buckets[0])
	}

	// After another 60s healthy, stagger returns to baseline 200ms and bucket is no longer throttled.
	advance(61 * time.Second)
	pacer.OnHealthyHit("b-aimd")
	snap = pacer.Snapshot()
	if snap.ThrottledBuckets != 0 || snap.Buckets[0].StaggerMS != 200 {
		t.Fatalf("expected full recovery after second cooldown, got %+v", snap)
	}
}

func TestPrefixPacerDefaultConfigAllowsFiveConcurrentWorkers(t *testing.T) {
	t.Setenv("BLADE_PREFIX_PACER_MAX_INFLIGHT", "")
	t.Setenv("BLADE_PREFIX_PACER_WARM_DELAY_MS", "")
	cfg := defaultPrefixPacerConfigFromEnv()
	if cfg.MaxInFlight != 5 {
		t.Fatalf("default MaxInFlight = %d, want 5", cfg.MaxInFlight)
	}
	if cfg.WarmFlushDelay != 1500*time.Millisecond {
		t.Fatalf("default WarmFlushDelay = %v, want 1500ms", cfg.WarmFlushDelay)
	}
	pacer := NewPrefixPacer(PrefixPacerConfig{})
	if pacer.cfg.MaxInFlight != 5 {
		t.Fatalf("zero-config NewPrefixPacer MaxInFlight = %d, want 5", pacer.cfg.MaxInFlight)
	}
}

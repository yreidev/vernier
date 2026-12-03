package inflight

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestUpstreamAcquireAndIdempotentRelease(t *testing.T) {
	tr := NewTracker()

	if got := tr.ActiveUpstream("k1"); got != 0 {
		t.Fatalf("initial active = %d, want 0", got)
	}
	if got := tr.TotalActive(); got != 0 {
		t.Fatalf("initial total = %d, want 0", got)
	}

	a1, rel1 := tr.TryAcquireUpstream("k1", 5)
	if a1 != 1 {
		t.Fatalf("first acquire = %d, want 1", a1)
	}
	a2, rel2 := tr.TryAcquireUpstream("k1", 5)
	if a2 != 2 {
		t.Fatalf("second acquire = %d, want 2", a2)
	}
	b1, relB1 := tr.TryAcquireUpstream("k2", 2)
	if b1 != 1 {
		t.Fatalf("k2 acquire = %d, want 1", b1)
	}
	if got := tr.TotalActive(); got != 3 {
		t.Fatalf("total active = %d, want 3", got)
	}

	// Idempotent release: calling multiple times must decrement only once.
	rel1()
	rel1()
	rel1()
	if got := tr.ActiveUpstream("k1"); got != 1 {
		t.Fatalf("k1 after idempotent release = %d, want 1", got)
	}
	if got := tr.TotalActive(); got != 2 {
		t.Fatalf("total after rel1 = %d, want 2", got)
	}

	rel2()
	relB1()
	relB1()
	if got := tr.ActiveUpstream("k1"); got != 0 {
		t.Fatalf("k1 final = %d, want 0", got)
	}
	if got := tr.ActiveUpstream("k2"); got != 0 {
		t.Fatalf("k2 final = %d, want 0", got)
	}
	if got := tr.TotalActive(); got != 0 {
		t.Fatalf("total final = %d, want 0", got)
	}
}

func TestClientHardLimitAndConcurrency(t *testing.T) {
	tr := NewTracker()

	const limit = 4
	const workers = 64

	var (
		wg        sync.WaitGroup
		maxSeen   atomic.Int64
		current   atomic.Int64
		rejected  atomic.Int64
		succeeded atomic.Int64
		startGate = make(chan struct{})
	)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startGate
			ok, release := tr.TryAcquireClient("ck-1", limit)
			if !ok {
				rejected.Add(1)
				// Calling release on rejected acquire must be a safe no-op.
				release()
				return
			}
			succeeded.Add(1)
			c := current.Add(1)
			for {
				prev := maxSeen.Load()
				if c <= prev || maxSeen.CompareAndSwap(prev, c) {
					break
				}
			}
			// Hold briefly via work so goroutines overlap.
			for j := 0; j < 200; j++ {
				_ = tr.ActiveClient("ck-1")
			}
			current.Add(-1)
			release()
			release() // idempotent
		}()
	}

	close(startGate)
	wg.Wait()

	if maxSeen.Load() > limit {
		t.Fatalf("observed concurrent client slots = %d, exceeded hard limit %d", maxSeen.Load(), limit)
	}
	if succeeded.Load()+rejected.Load() != workers {
		t.Fatalf("succeeded(%d) + rejected(%d) != %d", succeeded.Load(), rejected.Load(), workers)
	}
	if got := tr.ActiveClient("ck-1"); got != 0 {
		t.Fatalf("final active client = %d, want 0", got)
	}

	// Unlimited client (limit <= 0) always succeeds.
	var releases []func()
	for i := 0; i < 10; i++ {
		ok, rel := tr.TryAcquireClient("ck-unlimited", 0)
		if !ok {
			t.Fatalf("unlimited client acquire #%d failed", i)
		}
		releases = append(releases, rel)
	}
	if got := tr.ActiveClient("ck-unlimited"); got != 10 {
		t.Fatalf("unlimited active = %d, want 10", got)
	}
	for _, rel := range releases {
		rel()
		rel()
	}
	if got := tr.ActiveClient("ck-unlimited"); got != 0 {
		t.Fatalf("unlimited final active = %d, want 0", got)
	}
}

package inflight

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

func TestQueueFastPathAndRejectPolicy(t *testing.T) {
	tr := NewTracker()
	ctx := context.Background()

	// Unlimited limit <= 0 acquires immediately.
	act, qms, relU, err := tr.AcquireUpstreamWithQueue(ctx, "k-unlim", 0, domain.QueueOptions{
		Policy:  domain.QueuePolicyReject,
		Timeout: 0,
	})
	if err != nil || act != 1 || qms != 0 {
		t.Fatalf("unlimited acquire = (%d, %d, %v), want (1, 0, nil)", act, qms, err)
	}
	relU()

	// Limit = 1: first acquires immediately, second rejected immediately under reject or zero timeout.
	act1, qms1, rel1, err := tr.AcquireUpstreamWithQueue(ctx, "k1", 1, domain.QueueOptions{
		Policy:  domain.QueuePolicyBlock,
		Timeout: time.Second,
	})
	if err != nil || act1 != 1 || qms1 != 0 {
		t.Fatalf("first acquire = (%d, %d, %v), want (1, 0, nil)", act1, qms1, err)
	}
	defer rel1()

	_, _, _, err = tr.AcquireUpstreamWithQueue(ctx, "k1", 1, domain.QueueOptions{
		Policy:  domain.QueuePolicyReject,
		Timeout: time.Second,
	})
	if !errors.Is(err, ErrQueueFull) {
		t.Fatalf("reject policy err = %v, want ErrQueueFull", err)
	}

	_, _, _, err = tr.AcquireUpstreamWithQueue(ctx, "k1", 1, domain.QueueOptions{
		Policy:  domain.QueuePolicyBlock,
		Timeout: 0,
	})
	if !errors.Is(err, ErrQueueFull) {
		t.Fatalf("zero timeout err = %v, want ErrQueueFull", err)
	}
}

func TestQueueFIFOHandoffAndTryAcquireInterop(t *testing.T) {
	tr := NewTracker()
	ctx := context.Background()

	// Hold the single slot via TryAcquireUpstream to verify interop with queued waiters.
	act0, rel0 := tr.TryAcquireUpstream("k-fifo", 1)
	if act0 != 1 {
		t.Fatalf("TryAcquireUpstream active = %d, want 1", act0)
	}

	var (
		mu    sync.Mutex
		order []int
		wg    sync.WaitGroup
	)

	// Enqueue 3 waiters strictly in order 1, 2, 3.
	for id := 1; id <= 3; id++ {
		wg.Add(1)
		go func(myID int) {
			defer wg.Done()
			act, qms, rel, err := tr.AcquireUpstreamWithQueue(ctx, "k-fifo", 1, domain.QueueOptions{
				Policy:  domain.QueuePolicyBlock,
				MaxSize: 8,
				Timeout: 2 * time.Second,
			})
			if err != nil {
				t.Errorf("waiter %d acquire failed: %v", myID, err)
				return
			}
			if act != 1 {
				t.Errorf("waiter %d active = %d, want 1", myID, act)
			}
			_ = qms
			mu.Lock()
			order = append(order, myID)
			mu.Unlock()
			time.Sleep(15 * time.Millisecond)
			rel()
		}(id)

		// Wait until this waiter is registered in the queue before launching the next.
		deadline := time.Now().Add(500 * time.Millisecond)
		for tr.QueuedCount("k-fifo") < id {
			if time.Now().After(deadline) {
				t.Fatalf("waiter %d did not enqueue in time (queued=%d)", id, tr.QueuedCount("k-fifo"))
			}
			time.Sleep(time.Millisecond)
		}
	}

	if got := tr.TotalQueued(); got != 3 {
		t.Fatalf("TotalQueued = %d, want 3", got)
	}

	// Releasing holder 0 must cascade FIFO handoffs 1 -> 2 -> 3.
	rel0()
	wg.Wait()

	if len(order) != 3 || order[0] != 1 || order[1] != 2 || order[2] != 3 {
		t.Fatalf("FIFO handoff order = %v, want [1 2 3]", order)
	}
	if tr.ActiveUpstream("k-fifo") != 0 || tr.TotalActive() != 0 {
		t.Fatalf("active leak: key=%d total=%d", tr.ActiveUpstream("k-fifo"), tr.TotalActive())
	}
	if tr.QueuedCount("k-fifo") != 0 || tr.TotalQueued() != 0 {
		t.Fatalf("queued leak: key=%d total=%d", tr.QueuedCount("k-fifo"), tr.TotalQueued())
	}
}

func TestQueueDropOldestAndBlockFull(t *testing.T) {
	tr := NewTracker()
	ctx := context.Background()

	_, _, relHold, err := tr.AcquireUpstreamWithQueue(ctx, "k-full", 1, domain.QueueOptions{
		Policy:  domain.QueuePolicyBlock,
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("initial acquire failed: %v", err)
	}

	// Enqueue waiter 1 (MaxSize = 1).
	w1Done := make(chan error, 1)
	go func() {
		_, _, rel, err := tr.AcquireUpstreamWithQueue(ctx, "k-full", 1, domain.QueueOptions{
			Policy:  domain.QueuePolicyBlock,
			MaxSize: 1,
			Timeout: 2 * time.Second,
		})
		if err == nil {
			rel()
		}
		w1Done <- err
	}()

	deadline := time.Now().Add(500 * time.Millisecond)
	for tr.QueuedCount("k-full") < 1 {
		if time.Now().After(deadline) {
			t.Fatal("waiter 1 did not enqueue")
		}
		time.Sleep(time.Millisecond)
	}

	// Block policy when full -> immediate ErrQueueFull.
	_, _, _, err = tr.AcquireUpstreamWithQueue(ctx, "k-full", 1, domain.QueueOptions{
		Policy:  domain.QueuePolicyBlock,
		MaxSize: 1,
		Timeout: time.Second,
	})
	if !errors.Is(err, ErrQueueFull) {
		t.Fatalf("block full err = %v, want ErrQueueFull", err)
	}

	// DropOldest policy when full -> evicts waiter 1 with ErrQueueEvicted, enqueues waiter 2.
	w2Done := make(chan error, 1)
	go func() {
		_, _, rel, err := tr.AcquireUpstreamWithQueue(ctx, "k-full", 1, domain.QueueOptions{
			Policy:  domain.QueuePolicyDropOldest,
			MaxSize: 1,
			Timeout: 2 * time.Second,
		})
		if err == nil {
			rel()
		}
		w2Done <- err
	}()

	select {
	case err := <-w1Done:
		if !errors.Is(err, ErrQueueEvicted) {
			t.Fatalf("evicted waiter err = %v, want ErrQueueEvicted", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter 1 was not evicted promptly")
	}

	if got := tr.QueuedCount("k-full"); got != 1 {
		t.Fatalf("QueuedCount after drop_oldest = %d, want 1", got)
	}

	// Release slot -> waiter 2 should succeed cleanly.
	relHold()

	select {
	case err := <-w2Done:
		if err != nil {
			t.Fatalf("waiter 2 expected success, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter 2 did not acquire after release")
	}

	if tr.ActiveUpstream("k-full") != 0 || tr.QueuedCount("k-full") != 0 || tr.TotalQueued() != 0 {
		t.Fatalf("post-test state not clean: active=%d queued=%d totalQueued=%d",
			tr.ActiveUpstream("k-full"), tr.QueuedCount("k-full"), tr.TotalQueued())
	}
}

func TestQueueTimeoutCancelAndStickyWaitZeroLeak(t *testing.T) {
	tr := NewTracker()
	_, _, relHold, err := tr.AcquireUpstreamWithQueue(context.Background(), "k-wait", 1, domain.QueueOptions{
		Policy:  domain.QueuePolicyBlock,
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("initial acquire: %v", err)
	}

	// 1. Timeout returns ErrQueueTimeout and cleans up queue counter.
	_, qms, _, err := tr.AcquireUpstreamWithQueue(context.Background(), "k-wait", 1, domain.QueueOptions{
		Policy:  domain.QueuePolicyBlock,
		MaxSize: 8,
		Timeout: 30 * time.Millisecond,
	})
	if !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("timeout err = %v, want ErrQueueTimeout", err)
	}
	if qms < 20 {
		t.Fatalf("expected queuedMs >= 20ms, got %d", qms)
	}

	// 2. Context cancellation during sticky wait (even with Timeout == 0 & Policy == reject) cleans up cleanly.
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Millisecond)
	defer cancel()
	_, _, _, err = tr.AcquireUpstreamWithQueue(ctx, "k-wait", 1, domain.QueueOptions{
		Policy:       domain.QueuePolicyReject,
		MaxSize:      8,
		Timeout:      0,
		IsStickyWait: true,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("sticky cancel err = %v, want DeadlineExceeded", err)
	}

	if tr.QueuedCount("k-wait") != 0 || tr.TotalQueued() != 0 {
		t.Fatalf("queue counters leaked: key=%d total=%d", tr.QueuedCount("k-wait"), tr.TotalQueued())
	}
	relHold()

	// 3. Concurrent stress test: heavy race between releases, timeouts, and cancellations must never exceed limit or leak.
	const (
		limit   = 3
		workers = 60
	)
	var (
		wg        sync.WaitGroup
		curActive atomic.Int64
		maxActive atomic.Int64
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			wctx := context.Background()
			var wcancel context.CancelFunc
			if idx%5 == 0 {
				wctx, wcancel = context.WithTimeout(wctx, 8*time.Millisecond)
				defer wcancel()
			}
			pol := domain.QueuePolicyBlock
			if idx%7 == 0 {
				pol = domain.QueuePolicyDropOldest
			}
			_, _, rel, err := tr.AcquireUpstreamWithQueue(wctx, "k-stress", limit, domain.QueueOptions{
				Policy:  pol,
				MaxSize: 16,
				Timeout: 15 * time.Millisecond,
			})
			if err != nil {
				return
			}
			c := curActive.Add(1)
			for {
				prev := maxActive.Load()
				if c <= prev || maxActive.CompareAndSwap(prev, c) {
					break
				}
			}
			time.Sleep(2 * time.Millisecond)
			curActive.Add(-1)
			rel()
			rel() // idempotent
		}(i)
	}
	wg.Wait()

	if maxActive.Load() > limit {
		t.Fatalf("observed concurrent active = %d > limit %d", maxActive.Load(), limit)
	}
	if tr.ActiveUpstream("k-stress") != 0 || tr.TotalActive() != 0 || tr.QueuedCount("k-stress") != 0 || tr.TotalQueued() != 0 {
		t.Fatalf("stress leak: active=%d totalActive=%d queued=%d totalQueued=%d",
			tr.ActiveUpstream("k-stress"), tr.TotalActive(), tr.QueuedCount("k-stress"), tr.TotalQueued())
	}
}

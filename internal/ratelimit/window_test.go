package ratelimit

import (
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSlidingWindowRPMAndTPMReservation(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	lim := NewLimiter(WithClock(func() time.Time { return now }))

	// RPM limit = 3, TPM limit = 1000.
	if ok, reason := lim.TryReserve("upstream_key", "k1", 3, 1000, 400); !ok || reason != "" {
		t.Fatalf("reserve #1 = (%v, %q), want (true, \"\")", ok, reason)
	}
	if ok, reason := lim.TryReserve("upstream_key", "k1", 3, 1000, 400); !ok || reason != "" {
		t.Fatalf("reserve #2 = (%v, %q), want (true, \"\")", ok, reason)
	}

	// Third request with 300 tokens exceeds TPM (800 + 300 > 1000) without mutating counters.
	if ok, reason := lim.TryReserve("upstream_key", "k1", 3, 1000, 300); ok || reason != ReasonTPMExceeded {
		t.Fatalf("reserve TPM exceed = (%v, %q), want (false, %q)", ok, reason, ReasonTPMExceeded)
	}

	// Third request with 200 tokens succeeds (RPM=3/3, TPM=1000/1000).
	if ok, reason := lim.TryReserve("upstream_key", "k1", 3, 1000, 200); !ok || reason != "" {
		t.Fatalf("reserve #3 = (%v, %q), want (true, \"\")", ok, reason)
	}

	// Fourth request hits RPM limit first.
	if ok, reason := lim.TryReserve("upstream_key", "k1", 3, 1000, 0); ok || reason != ReasonRPMExceeded {
		t.Fatalf("reserve #4 = (%v, %q), want (false, %q)", ok, reason, ReasonRPMExceeded)
	}

	snap := lim.Snapshot("upstream_key", "k1", 3, 1000)
	if snap.CurrentRPM != 3 || snap.CurrentTPM != 1000 {
		t.Fatalf("snapshot counts = (%d, %d), want (3, 1000)", snap.CurrentRPM, snap.CurrentTPM)
	}
	if math.Abs(snap.RPMRatio-1.0) > 1e-9 || math.Abs(snap.TPMRatio-1.0) > 1e-9 {
		t.Fatalf("snapshot ratios = (%v, %v), want (1.0, 1.0)", snap.RPMRatio, snap.TPMRatio)
	}

	// Scopes are isolated.
	if ok, reason := lim.TryReserve("client_key", "k1", 1, 500, 100); !ok || reason != "" {
		t.Fatalf("different scope should not collide: (%v, %q)", ok, reason)
	}

	// Advance 59 seconds: still within 60-second window.
	now = now.Add(59 * time.Second)
	if ok, reason := lim.TryReserve("upstream_key", "k1", 3, 1000, 10); ok || reason != ReasonRPMExceeded {
		t.Fatalf("at +59s expected still exceeded, got (%v, %q)", ok, reason)
	}

	// Advance 1 more second (+60s total): old buckets expire cleanly!
	now = now.Add(1 * time.Second)
	snapExpired := lim.Snapshot("upstream_key", "k1", 3, 1000)
	if snapExpired.CurrentRPM != 0 || snapExpired.CurrentTPM != 0 || snapExpired.RPMRatio != 0 || snapExpired.TPMRatio != 0 {
		t.Fatalf("at +60s expected empty window, got %+v", snapExpired)
	}
	if ok, reason := lim.TryReserve("upstream_key", "k1", 3, 1000, 500); !ok || reason != "" {
		t.Fatalf("post-expiry reserve failed: (%v, %q)", ok, reason)
	}
}

func TestReconcileTokensPositiveNegativeAndFloorAtZero(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 10, 0, 0, time.UTC)
	lim := NewLimiter(WithClock(func() time.Time { return now }))

	// Reserve 1000 tokens at t=0.
	if ok, _ := lim.TryReserve("upstream_key", "k2", 100, 5000, 1000); !ok {
		t.Fatal("initial reserve failed")
	}

	// Move forward 10 seconds and reconcile +500 (actual 1500 vs est 1000).
	now = now.Add(10 * time.Second)
	lim.ReconcileTokens("upstream_key", "k2", 500)
	if snap := lim.Snapshot("upstream_key", "k2", 100, 5000); snap.CurrentTPM != 1500 {
		t.Fatalf("after +500 reconcile TPM = %d, want 1500", snap.CurrentTPM)
	}

	// Move forward 5 more seconds and refund -800 across previous buckets.
	now = now.Add(5 * time.Second)
	lim.ReconcileTokens("upstream_key", "k2", -800)
	if snap := lim.Snapshot("upstream_key", "k2", 100, 5000); snap.CurrentTPM != 700 {
		t.Fatalf("after -800 reconcile TPM = %d, want 700", snap.CurrentTPM)
	}

	// Massive negative reconcile must clamp cleanly at 0, never negative.
	lim.ReconcileTokens("upstream_key", "k2", -999999)
	if snap := lim.Snapshot("upstream_key", "k2", 100, 5000); snap.CurrentTPM != 0 {
		t.Fatalf("after large negative reconcile TPM = %d, want 0", snap.CurrentTPM)
	}
}

func TestLimiterConcurrencyAtomicity(t *testing.T) {
	lim := NewLimiter()
	const (
		rpmLimit = 25
		workers  = 100
	)
	var (
		wg       sync.WaitGroup
		accepted atomic.Int64
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := lim.TryReserve("upstream_key", "k-conc", rpmLimit, 0, 10); ok {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()

	if accepted.Load() != rpmLimit {
		t.Fatalf("accepted = %d, want exact %d", accepted.Load(), rpmLimit)
	}
	snap := lim.Snapshot("upstream_key", "k-conc", rpmLimit, 0)
	if snap.CurrentRPM != rpmLimit || snap.CurrentTPM != rpmLimit*10 {
		t.Fatalf("final snapshot = %+v, want RPM=%d TPM=%d", snap, rpmLimit, rpmLimit*10)
	}
}

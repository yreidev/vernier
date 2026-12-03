package ratelimit

import (
	"sync"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	windowBuckets = 60

	// ReasonRPMExceeded is returned by TryReserve when the 60-second RPM ceiling is reached.
	ReasonRPMExceeded = "rpm_limit_exceeded"
	// ReasonTPMExceeded is returned by TryReserve when the 60-second TPM ceiling is reached.
	ReasonTPMExceeded = "tpm_limit_exceeded"
)

var _ domain.RateLimiter = (*Limiter)(nil)

// Option configures a Limiter.
type Option func(*Limiter)

// WithClock overrides the time source for deterministic testing.
func WithClock(fn func() time.Time) Option {
	return func(l *Limiter) {
		if fn != nil {
			l.nowFn = fn
		}
	}
}

type bucket struct {
	epochSec int64
	rpmCount int64
	tpmCount int64
}

type keyWindow struct {
	mu      sync.Mutex
	buckets [windowBuckets]bucket
}

// Limiter implements domain.RateLimiter using per-(scope, id) 60-bucket
// one-second sliding windows protected by per-key mutexes.
type Limiter struct {
	windows sync.Map // map[string]*keyWindow
	nowFn   func() time.Time
}

// NewLimiter constructs a 60-bucket sliding-window RPM/TPM limiter.
func NewLimiter(opts ...Option) *Limiter {
	l := &Limiter{
		nowFn: time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(l)
		}
	}
	return l
}

func (l *Limiter) now() time.Time {
	if l != nil && l.nowFn != nil {
		return l.nowFn()
	}
	return time.Now()
}

func windowKey(scope, id string) string {
	return scope + "\x1f" + id
}

func bucketIndex(epochSec int64) int {
	idx := int(epochSec % windowBuckets)
	if idx < 0 {
		idx += windowBuckets
	}
	return idx
}

func (l *Limiter) getOrCreate(scope, id string) *keyWindow {
	k := windowKey(scope, id)
	if v, ok := l.windows.Load(k); ok {
		return v.(*keyWindow)
	}
	fresh := &keyWindow{}
	actual, _ := l.windows.LoadOrStore(k, fresh)
	return actual.(*keyWindow)
}

func (l *Limiter) load(scope, id string) (*keyWindow, bool) {
	v, ok := l.windows.Load(windowKey(scope, id))
	if !ok {
		return nil, false
	}
	return v.(*keyWindow), true
}

func (w *keyWindow) sumLocked(nowSec int64) (rpm int64, tpm int64) {
	cutoff := nowSec - windowBuckets
	for i := range w.buckets {
		b := &w.buckets[i]
		if b.epochSec > cutoff && b.epochSec <= nowSec {
			rpm += b.rpmCount
			tpm += b.tpmCount
		}
	}
	return rpm, tpm
}

// TryReserve checks cumulative RPM and TPM over the past 60 seconds and
// atomically reserves 1 request plus max(0, estTokens) if within limits.
// Even when rpmLimit <= 0 and tpmLimit <= 0, usage is still recorded so
// Snapshot() reflects live RPM/TPM telemetry.
func (l *Limiter) TryReserve(scope, id string, rpmLimit, tpmLimit, estTokens int) (ok bool, reason string) {
	if id == "" {
		return true, ""
	}
	if estTokens < 0 {
		estTokens = 0
	}

	nowSec := l.now().Unix()
	w := l.getOrCreate(scope, id)

	w.mu.Lock()
	defer w.mu.Unlock()

	curRPM, curTPM := w.sumLocked(nowSec)
	if rpmLimit > 0 && curRPM+1 > int64(rpmLimit) {
		return false, ReasonRPMExceeded
	}
	if tpmLimit > 0 && (curTPM >= int64(tpmLimit) || (estTokens > 0 && curTPM+int64(estTokens) > int64(tpmLimit))) {
		return false, ReasonTPMExceeded
	}

	idx := bucketIndex(nowSec)
	b := &w.buckets[idx]
	if b.epochSec != nowSec {
		b.epochSec = nowSec
		b.rpmCount = 0
		b.tpmCount = 0
	}
	b.rpmCount++
	b.tpmCount += int64(estTokens)
	return true, ""
}

// ReconcileTokens adjusts token consumption after a request completes by
// deltaTokens = actualTokens - estimatedTokens. Negative adjustments refund
// from the most recent active buckets first and never allow negative totals.
func (l *Limiter) ReconcileTokens(scope, id string, deltaTokens int) {
	if id == "" || deltaTokens == 0 {
		return
	}

	nowSec := l.now().Unix()
	w := l.getOrCreate(scope, id)

	w.mu.Lock()
	defer w.mu.Unlock()

	if deltaTokens > 0 {
		idx := bucketIndex(nowSec)
		b := &w.buckets[idx]
		if b.epochSec != nowSec {
			b.epochSec = nowSec
			b.rpmCount = 0
			b.tpmCount = 0
		}
		b.tpmCount += int64(deltaTokens)
		return
	}

	refund := int64(-deltaTokens)
	for offset := int64(0); offset < windowBuckets && refund > 0; offset++ {
		sec := nowSec - offset
		b := &w.buckets[bucketIndex(sec)]
		if b.epochSec != sec || b.tpmCount <= 0 {
			continue
		}
		if b.tpmCount >= refund {
			b.tpmCount -= refund
			refund = 0
		} else {
			refund -= b.tpmCount
			b.tpmCount = 0
		}
	}
}

// Snapshot returns current 60-second cumulative RPM/TPM counts and utilization ratios.
func (l *Limiter) Snapshot(scope, id string, rpmLimit, tpmLimit int) domain.RateUsageSnapshot {
	if id == "" {
		return domain.RateUsageSnapshot{}
	}
	w, ok := l.load(scope, id)
	if !ok {
		return domain.RateUsageSnapshot{}
	}

	nowSec := l.now().Unix()
	w.mu.Lock()
	curRPM, curTPM := w.sumLocked(nowSec)
	w.mu.Unlock()

	snap := domain.RateUsageSnapshot{
		CurrentRPM: int(curRPM),
		CurrentTPM: int(curTPM),
	}
	if rpmLimit > 0 {
		snap.RPMRatio = float64(curRPM) / float64(rpmLimit)
	}
	if tpmLimit > 0 {
		snap.TPMRatio = float64(curTPM) / float64(tpmLimit)
	}
	return snap
}

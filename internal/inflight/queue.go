package inflight

import (
	"context"
	"errors"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	// DefaultQueueMaxSize is the default maximum number of waiting requests per upstream key.
	DefaultQueueMaxSize = 128
)

var (
	// ErrQueueFull indicates the upstream key is at capacity and cannot accept more queued requests.
	ErrQueueFull = errors.New("inflight: upstream queue full")
	// ErrQueueTimeout indicates the queued request waited past its configured timeout.
	ErrQueueTimeout = errors.New("inflight: upstream queue timeout")
	// ErrQueueEvicted indicates the queued request was evicted from the head under drop_oldest policy.
	ErrQueueEvicted = errors.New("inflight: upstream queue waiter evicted")
)

type waiterState uint8

const (
	waiterQueued waiterState = iota
	waiterGranted
	waiterEvicted
	waiterCanceled
)

type queueGrant struct {
	active  int
	release func()
	err     error
}

type queueWaiter struct {
	limit int
	state waiterState
	ch    chan queueGrant
	prev  *queueWaiter
	next  *queueWaiter
}

func (s *upstreamSlot) pushTailLocked(w *queueWaiter) {
	w.prev = s.tail
	w.next = nil
	if s.tail != nil {
		s.tail.next = w
	} else {
		s.head = w
	}
	s.tail = w
	s.queued.Add(1)
}

func (s *upstreamSlot) unlinkLocked(w *queueWaiter) {
	if w.prev != nil {
		w.prev.next = w.next
	} else if s.head == w {
		s.head = w.next
	}
	if w.next != nil {
		w.next.prev = w.prev
	} else if s.tail == w {
		s.tail = w.prev
	}
	w.prev = nil
	w.next = nil
	s.queued.Add(-1)
}

func (s *upstreamSlot) popHeadLocked() *queueWaiter {
	if s.head == nil {
		return nil
	}
	w := s.head
	s.unlinkLocked(w)
	return w
}

// popEligibleWaiterLocked pops the earliest FIFO waiter whose concurrency limit
// permits accepting the handed-off slot (curActive <= w.limit, since handing
// off keeps active == curActive rather than curActive-1).
func (s *upstreamSlot) popEligibleWaiterLocked(curActive int64) *queueWaiter {
	for w := s.head; w != nil; w = w.next {
		if w.limit <= 0 || curActive <= int64(w.limit) {
			s.unlinkLocked(w)
			return w
		}
	}
	return nil
}

// AcquireUpstreamWithQueue acquires an upstream concurrency slot for keyID.
//   - If limit <= 0 or current active < limit, it acquires immediately with queuedMs = 0.
//   - If active >= limit, it applies opts.Policy (block / reject / drop_oldest),
//     opts.MaxSize (default 128), opts.Timeout, and opts.IsStickyWait.
//   - Freed slots are handed off directly in FIFO order without busy-polling or
//     thundering herds, and context cancellation or timeout removes the waiter
//     cleanly with zero leaks.
func (t *Tracker) AcquireUpstreamWithQueue(
	ctx context.Context,
	keyID string,
	limit int,
	opts domain.QueueOptions,
) (active int, queuedMs int64, release func(), err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, func() {}, err
	}
	if keyID == "" {
		return 0, 0, func() {}, nil
	}

	slot := t.getOrCreateUpstream(keyID)
	slot.mu.Lock()

	// Fast path: unlimited or spare capacity available immediately.
	if limit <= 0 || slot.active.Load() < int64(limit) {
		cur := slot.active.Add(1)
		t.total.Add(1)
		slot.mu.Unlock()
		return int(cur), 0, t.makeUpstreamRelease(slot), nil
	}

	policy := opts.Policy
	if policy == "" {
		policy = domain.QueuePolicyBlock
	}

	if !opts.IsStickyWait && (policy == domain.QueuePolicyReject || opts.Timeout <= 0) {
		slot.mu.Unlock()
		return 0, 0, func() {}, ErrQueueFull
	}

	maxSize := opts.MaxSize
	if maxSize <= 0 {
		maxSize = DefaultQueueMaxSize
	}

	var evicted *queueWaiter
	if int(slot.queued.Load()) >= maxSize {
		if policy == domain.QueuePolicyDropOldest {
			evicted = slot.popHeadLocked()
			if evicted != nil {
				t.totalQueued.Add(-1)
				evicted.state = waiterEvicted
			}
		} else {
			slot.mu.Unlock()
			return 0, 0, func() {}, ErrQueueFull
		}
	}

	w := &queueWaiter{
		limit: limit,
		state: waiterQueued,
		ch:    make(chan queueGrant, 1),
	}
	slot.pushTailLocked(w)
	t.totalQueued.Add(1)
	slot.mu.Unlock()

	if evicted != nil {
		evicted.ch <- queueGrant{err: ErrQueueEvicted}
	}

	start := time.Now()

	var timer *time.Timer
	var timerCh <-chan time.Time
	if opts.Timeout > 0 {
		timer = time.NewTimer(opts.Timeout)
		defer timer.Stop()
		timerCh = timer.C
	}

	var waitErr error
	select {
	case g := <-w.ch:
		elapsed := time.Since(start).Milliseconds()
		if elapsed < 0 {
			elapsed = 0
		}
		if g.err != nil {
			return 0, elapsed, func() {}, g.err
		}
		if err := ctx.Err(); err != nil {
			if g.release != nil {
				g.release()
			}
			return 0, elapsed, func() {}, err
		}
		return g.active, elapsed, g.release, nil

	case <-ctx.Done():
		waitErr = ctx.Err()

	case <-timerCh:
		waitErr = ErrQueueTimeout
	}

	elapsed := time.Since(start).Milliseconds()
	if elapsed < 0 {
		elapsed = 0
	}

	// Atomically cancel or reconcile a concurrent grant/eviction under slot.mu.
	slot.mu.Lock()
	st := w.state
	if st == waiterQueued {
		slot.unlinkLocked(w)
		t.totalQueued.Add(-1)
		w.state = waiterCanceled
	}
	slot.mu.Unlock()

	switch st {
	case waiterGranted:
		g := <-w.ch
		if g.release != nil {
			g.release()
		}
		return 0, elapsed, func() {}, waitErr
	case waiterEvicted:
		<-w.ch
		if ctx.Err() != nil {
			return 0, elapsed, func() {}, ctx.Err()
		}
		return 0, elapsed, func() {}, ErrQueueEvicted
	default:
		return 0, elapsed, func() {}, waitErr
	}
}

// QueuedCount returns the number of currently queued requests waiting for keyID.
func (t *Tracker) QueuedCount(keyID string) int {
	slot, ok := t.loadUpstream(keyID)
	if !ok {
		return 0
	}
	n := slot.queued.Load()
	if n < 0 {
		return 0
	}
	return int(n)
}

// TotalQueued returns the total number of requests currently waiting across all keys.
func (t *Tracker) TotalQueued() int {
	n := t.totalQueued.Load()
	if n < 0 {
		return 0
	}
	return int(n)
}

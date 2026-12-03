package inflight

import (
	"sync"
	"sync/atomic"

	"github.com/yreidev/vernier/internal/domain"
)

var (
	_ domain.InflightProvider = (*Tracker)(nil)
	_ domain.QueueAcquirer    = (*Tracker)(nil)
)

// upstreamSlot tracks active concurrency and the bounded FIFO wait queue for a
// single upstream key. All mutations to active/queued/waiters occur under mu so
// slot release handoffs and waiter cancellations are strictly linearizable with
// zero lost wakeups or thundering herds.
type upstreamSlot struct {
	active atomic.Int64
	queued atomic.Int64

	mu   sync.Mutex
	head *queueWaiter
	tail *queueWaiter
}

// Tracker tracks real-time in-flight request counts for upstream keys (with
// bounded FIFO queue backpressure) and enforces hard concurrency limits for
// downstream client keys.
type Tracker struct {
	upstreams   sync.Map // map[string]*upstreamSlot
	clients     sync.Map // map[string]*atomic.Int64
	total       atomic.Int64
	totalQueued atomic.Int64
}

// NewTracker creates a new in-flight concurrency tracker.
func NewTracker() *Tracker {
	return &Tracker{}
}

func (t *Tracker) getOrCreateUpstream(keyID string) *upstreamSlot {
	if v, ok := t.upstreams.Load(keyID); ok {
		return v.(*upstreamSlot)
	}
	fresh := &upstreamSlot{}
	actual, _ := t.upstreams.LoadOrStore(keyID, fresh)
	return actual.(*upstreamSlot)
}

func (t *Tracker) loadUpstream(keyID string) (*upstreamSlot, bool) {
	if keyID == "" {
		return nil, false
	}
	v, ok := t.upstreams.Load(keyID)
	if !ok {
		return nil, false
	}
	return v.(*upstreamSlot), true
}

func getOrCreateCounter(m *sync.Map, id string) *atomic.Int64 {
	if v, ok := m.Load(id); ok {
		return v.(*atomic.Int64)
	}
	fresh := &atomic.Int64{}
	actual, _ := m.LoadOrStore(id, fresh)
	return actual.(*atomic.Int64)
}

func loadCounter(m *sync.Map, id string) int {
	if id == "" {
		return 0
	}
	v, ok := m.Load(id)
	if !ok {
		return 0
	}
	n := v.(*atomic.Int64).Load()
	if n < 0 {
		return 0
	}
	return int(n)
}

// TryAcquireUpstream increments the active counter for keyID and total active
// upstream count, returning the post-increment active count and an idempotent
// release callback. When the returned release callback executes, it immediately
// hands off the freed slot to the oldest eligible queued waiter (if any).
func (t *Tracker) TryAcquireUpstream(keyID string, _ int) (active int, release func()) {
	if keyID == "" {
		return 0, func() {}
	}
	slot := t.getOrCreateUpstream(keyID)
	slot.mu.Lock()
	cur := slot.active.Add(1)
	t.total.Add(1)
	slot.mu.Unlock()

	return int(cur), t.makeUpstreamRelease(slot)
}

// makeUpstreamRelease creates an idempotent release function that either hands
// off the freed slot directly to the head queued waiter or decrements active.
func (t *Tracker) makeUpstreamRelease(slot *upstreamSlot) func() {
	var released atomic.Bool
	return func() {
		if !released.CompareAndSwap(false, true) {
			return
		}
		t.releaseUpstreamSlot(slot)
	}
}

func (t *Tracker) releaseUpstreamSlot(slot *upstreamSlot) {
	slot.mu.Lock()
	curActive := slot.active.Load()
	if w := slot.popEligibleWaiterLocked(curActive); w != nil {
		t.totalQueued.Add(-1)
		w.state = waiterGranted
		grant := queueGrant{
			active:  int(curActive),
			release: t.makeUpstreamRelease(slot),
		}
		slot.mu.Unlock()
		// Buffered channel (cap 1) guarantees non-blocking direct handoff.
		w.ch <- grant
		return
	}
	slot.active.Add(-1)
	t.total.Add(-1)
	slot.mu.Unlock()
}

// ActiveUpstream returns the current active in-flight count for keyID.
func (t *Tracker) ActiveUpstream(keyID string) int {
	slot, ok := t.loadUpstream(keyID)
	if !ok {
		return 0
	}
	n := slot.active.Load()
	if n < 0 {
		return 0
	}
	return int(n)
}

// TryAcquireClient enforces a hard concurrency ceiling for clientKeyID when
// limit > 0. When limit <= 0, concurrency is unlimited. The returned release
// function is always non-nil and idempotent.
func (t *Tracker) TryAcquireClient(clientKeyID string, limit int) (ok bool, release func()) {
	if clientKeyID == "" {
		return true, func() {}
	}
	c := getOrCreateCounter(&t.clients, clientKeyID)
	if limit <= 0 {
		c.Add(1)
		var released atomic.Bool
		return true, func() {
			if released.CompareAndSwap(false, true) {
				c.Add(-1)
			}
		}
	}

	lim := int64(limit)
	for {
		cur := c.Load()
		if cur >= lim {
			return false, func() {}
		}
		if c.CompareAndSwap(cur, cur+1) {
			var released atomic.Bool
			return true, func() {
				if released.CompareAndSwap(false, true) {
					c.Add(-1)
				}
			}
		}
	}
}

// ActiveClient returns the current active in-flight count for clientKeyID.
func (t *Tracker) ActiveClient(clientKeyID string) int {
	return loadCounter(&t.clients, clientKeyID)
}

// TotalActive returns the total active in-flight upstream executions.
func (t *Tracker) TotalActive() int {
	n := t.total.Load()
	if n < 0 {
		return 0
	}
	return int(n)
}

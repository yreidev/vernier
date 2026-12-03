package telemetry

import (
	"context"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/inflight"
)

type stubRouting struct {
	groups    []*domain.RouteGroup
	upstreams []*domain.Upstream
}

func (s *stubRouting) Reload(context.Context) error                         { return nil }
func (s *stubRouting) FindGroup(string) (*domain.RouteGroup, bool)          { return nil, false }
func (s *stubRouting) DefaultGroup() (*domain.RouteGroup, bool)             { return nil, false }
func (s *stubRouting) FindClientKeyByHash(string) (*domain.ClientKey, bool) { return nil, false }
func (s *stubRouting) ResolveCandidates(*domain.RouteGroup, string, domain.Protocol) []domain.Candidate {
	return nil
}
func (s *stubRouting) ListModelsForGroups([]string) []string { return nil }
func (s *stubRouting) AllUpstreams() []*domain.Upstream      { return s.upstreams }
func (s *stubRouting) AllGroups() []*domain.RouteGroup       { return s.groups }
func (s *stubRouting) FindUpstreamKey(string) (*domain.Upstream, *domain.UpstreamKey, bool) {
	return nil, nil, false
}
func (s *stubRouting) MatchPrice(string) domain.ModelPrice { return domain.ModelPrice{} }

type stubHealth struct {
	views map[string]domain.HealthView
}

func (h *stubHealth) Evaluate(keyID, _ string, maxConc int, _ time.Time) domain.HealthView {
	if v, ok := h.views[keyID]; ok {
		return v
	}
	return domain.HealthView{Score: 100, Tier: domain.TierHealthy, EffectiveLimit: maxConc}
}
func (h *stubHealth) RecordSuccess(string, string, float64, time.Time) {}
func (h *stubHealth) RecordFailure(string, string, domain.ErrorClass, int, time.Duration, time.Time) {
}
func (h *stubHealth) RecordProbeResult(string, string, bool, float64, time.Time)         {}
func (h *stubHealth) ResetKey(string)                                                    {}
func (h *stubHealth) ApplyOutlierCap([]domain.Candidate, int, time.Time) map[string]bool { return nil }
func (h *stubHealth) SnapshotBytes() ([]byte, error)                                     { return nil, nil }
func (h *stubHealth) RestoreBytes([]byte) error                                          { return nil }

func TestFlowBusRingBuffersAndSystemEvents(t *testing.T) {
	now := time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC)
	bus := NewFlowBus(WithClock(func() time.Time { return now }))

	// Push 150 finished flows -> ring buffer retains newest 120.
	for i := 1; i <= 150; i++ {
		now = now.Add(time.Second)
		id := fmt.Sprintf("req-%03d", i)
		bus.OnRequestStart(domain.LiveRouteFlow{
			RequestID: id,
			GroupID:   "g1",
			KeyID:     "k1",
			State:     "in_flight",
		})
		bus.OnRequestFinish(domain.LiveRouteFlow{
			RequestID:  id,
			StatusCode: 200,
			State:      "completed",
		})
	}

	snap := bus.SnapshotTopology(nil, nil, nil, ":8080", "standalone", false, now)
	if len(snap.RecentFlows) != DefaultRecentFlowsCapacity {
		t.Fatalf("RecentFlows len = %d, want %d", len(snap.RecentFlows), DefaultRecentFlowsCapacity)
	}
	if snap.RecentFlows[0].RequestID != "req-150" || snap.RecentFlows[119].RequestID != "req-031" {
		t.Fatalf("ring buffer order wrong: first=%s last=%s", snap.RecentFlows[0].RequestID, snap.RecentFlows[119].RequestID)
	}
	if snap.TotalSuccess != 120 || snap.TotalInflight != 0 || snap.TotalErrors != 0 {
		t.Fatalf("totals = (%d,%d,%d), want (120,0,0)", snap.TotalSuccess, snap.TotalInflight, snap.TotalErrors)
	}

	// Push 240 system events -> ring buffer retains newest 200.
	for i := 1; i <= 240; i++ {
		bus.RecordSystemEvent(domain.SystemEvent{
			Level:    "info",
			Category: "probe",
			Source:   "health",
			Message:  fmt.Sprintf("event-%03d", i),
		})
	}
	allEv := bus.ListSystemEvents(0)
	if len(allEv) != DefaultSystemEventsCapacity {
		t.Fatalf("ListSystemEvents(0) len = %d, want %d", len(allEv), DefaultSystemEventsCapacity)
	}
	if allEv[0].Message != "event-240" || allEv[199].Message != "event-041" {
		t.Fatalf("system event ring order wrong: first=%s last=%s", allEv[0].Message, allEv[199].Message)
	}
	top5 := bus.ListSystemEvents(5)
	if len(top5) != 5 || top5[0].Message != "event-240" || top5[4].Message != "event-236" {
		t.Fatalf("ListSystemEvents(5) unexpected: %+v", top5)
	}
}

func TestFlowBusSnapshotTopologyStaticAndLiveFusion(t *testing.T) {
	now := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)
	bus := NewFlowBus(WithClock(func() time.Time { return now }))

	w30 := 30
	w70 := 70
	routing := &stubRouting{
		groups: []*domain.RouteGroup{
			{
				ID:               "g-main",
				Slug:             "default",
				Name:             "Default Group",
				RoutingStrategy:  domain.StrategyAutoCost,
				FallbackGroupIDs: []string{"g-backup"},
				Enabled:          true,
				Bindings: []domain.GroupUpstreamBinding{
					{GroupID: "g-main", UpstreamID: "up-1"},
				},
			},
			{
				ID:              "g-idle",
				Slug:            "idle",
				Name:            "Idle Weighted Group",
				RoutingStrategy: domain.StrategyManual,
				Enabled:         true,
				KeyBindings: []domain.GroupKeyBinding{
					{GroupID: "g-idle", UpstreamKeyID: "k-a", WeightOverride: &w70},
					{GroupID: "g-idle", UpstreamKeyID: "k-b", WeightOverride: &w30},
					{GroupID: "g-idle", UpstreamKeyID: "k-off"},
				},
			},
		},
		upstreams: []*domain.Upstream{
			{
				ID:             "up-1",
				Name:           "Anthropic Primary",
				Protocol:       domain.ProtocolAnthropic,
				CostMultiplier: 0.5,
				DefaultWeight:  100,
				Enabled:        true,
				Keys: []domain.UpstreamKey{
					{ID: "k-a", UpstreamID: "up-1", Name: "Key A", GroupMultiplier: 1.5, MaxConcurrency: 5, Enabled: true},
					{ID: "k-b", UpstreamID: "up-1", Name: "Key B", GroupMultiplier: 1.0, MaxConcurrency: 5, Enabled: true},
					{ID: "k-off", UpstreamID: "up-1", Name: "Key Disabled", MaxConcurrency: 5, Enabled: false},
				},
			},
		},
	}

	inf := inflight.NewTracker()
	_, relA := inf.TryAcquireUpstream("k-a", 5)
	defer relA()

	hlth := &stubHealth{
		views: map[string]domain.HealthView{
			"k-a": {Score: 98, Tier: domain.TierHealthy, EffectiveLimit: 5},
			"k-b": {Score: 72, Tier: domain.TierWarm, EffectiveLimit: 3},
		},
	}

	// Record 2 completed on k-a, 1 canceled on k-b, and 1 active in-flight on k-b (same client as one completed).
	bus.OnRequestStart(domain.LiveRouteFlow{
		RequestID:     "r1",
		ClientKeyID:   "ck-1",
		ClientKeyName: "Claude Code",
		ClientAgent:   "claude-code/1.0",
		GroupID:       "g-main",
		KeyID:         "k-a",
		State:         "in_flight",
		StartedAt:     now.Add(-5 * time.Second),
	})
	bus.OnRequestFinish(domain.LiveRouteFlow{
		RequestID:     "r1",
		StatusCode:    200,
		State:         "completed",
		StatusSummary: "200 · 首字 320ms",
		UpdatedAt:     now.Add(-4 * time.Second),
	})

	bus.OnRequestStart(domain.LiveRouteFlow{
		RequestID:     "r2",
		ClientKeyID:   "ck-1",
		ClientKeyName: "Claude Code",
		ClientAgent:   "claude-code/1.0",
		GroupID:       "g-main",
		KeyID:         "k-a",
		State:         "in_flight",
		StartedAt:     now.Add(-3 * time.Second),
	})
	bus.OnRequestFinish(domain.LiveRouteFlow{
		RequestID:  "r2",
		StatusCode: 200,
		State:      "completed",
		UpdatedAt:  now.Add(-2 * time.Second),
	})

	bus.OnRequestStart(domain.LiveRouteFlow{
		RequestID:     "r3",
		ClientKeyID:   "ck-2",
		ClientKeyName: "Codex CLI",
		ClientAgent:   "codex-cli",
		GroupID:       "g-main",
		KeyID:         "k-b",
		State:         "in_flight",
		StartedAt:     now.Add(-2 * time.Second),
	})
	bus.OnRequestFinish(domain.LiveRouteFlow{
		RequestID:     "r3",
		StatusCode:    499,
		State:         "canceled",
		StatusSummary: "499 · 已取消",
		UpdatedAt:     now.Add(-1 * time.Second),
	})

	// Active in-flight request on k-b from ck-1 (updated incrementally via OnRequestUpdate).
	bus.OnRequestStart(domain.LiveRouteFlow{
		RequestID:     "r4",
		ClientKeyID:   "ck-1",
		ClientKeyName: "Claude Code",
		ClientAgent:   "claude-code/1.0",
		GroupID:       "g-main",
		State:         "in_flight",
		StartedAt:     now.Add(-1500 * time.Millisecond),
	})
	bus.OnRequestUpdate(domain.LiveRouteFlow{
		RequestID:     "r4",
		UpstreamID:    "up-1",
		KeyID:         "k-b",
		State:         "in_flight",
		Switched:      true,
		StatusSummary: "生成中 · 1.5s",
		UpdatedAt:     now,
	})

	snap := bus.SnapshotTopology(routing, inf, hlth, "0.0.0.0:8080", "redis", true, now)

	if snap.GatewayAddr != "0.0.0.0:8080" || snap.ClusterMode != "redis" || !snap.RedisHealthy {
		t.Fatalf("topology header mismatch: %+v", snap)
	}
	if snap.TotalSuccess != 2 || snap.TotalInflight != 1 || snap.TotalErrors != 1 {
		t.Fatalf("global totals = (succ=%d, inf=%d, err=%d), want (2, 1, 1)",
			snap.TotalSuccess, snap.TotalInflight, snap.TotalErrors)
	}
	if len(snap.Groups) != 2 {
		t.Fatalf("groups len = %d, want 2", len(snap.Groups))
	}

	// Group 1 (g-main): live traffic exists -> k-a has 2 success, k-b has 1 inflight => TrafficShare = 2/3 and 1/3.
	gMain := snap.Groups[0]
	if gMain.EnabledKeyCount != 2 {
		t.Fatalf("gMain.EnabledKeyCount = %d, want 2", gMain.EnabledKeyCount)
	}
	if gMain.SuccessCount != 2 || gMain.InflightCount != 1 || gMain.ErrorCount != 1 {
		t.Fatalf("gMain counts = (%d,%d,%d), want (2,1,1)", gMain.SuccessCount, gMain.InflightCount, gMain.ErrorCount)
	}
	// ActiveClients must deduplicate ck-1 (keeping active r4) + recent ck-2 (r3) = 2 cards.
	if len(gMain.ActiveClients) != 2 {
		t.Fatalf("gMain.ActiveClients len = %d, want 2: %+v", len(gMain.ActiveClients), gMain.ActiveClients)
	}
	if gMain.ActiveClients[0].RequestID != "r4" || gMain.ActiveClients[1].RequestID != "r3" {
		t.Fatalf("gMain.ActiveClients order = [%s, %s], want [r4, r3]",
			gMain.ActiveClients[0].RequestID, gMain.ActiveClients[1].RequestID)
	}

	laneByID := map[string]domain.TopologyLane{}
	for _, l := range gMain.Lanes {
		laneByID[l.KeyID] = l
	}
	if math.Abs(laneByID["k-a"].TrafficShare-2.0/3.0) > 1e-9 {
		t.Fatalf("k-a TrafficShare = %v, want 2/3", laneByID["k-a"].TrafficShare)
	}
	if math.Abs(laneByID["k-b"].TrafficShare-1.0/3.0) > 1e-9 {
		t.Fatalf("k-b TrafficShare = %v, want 1/3", laneByID["k-b"].TrafficShare)
	}
	if laneByID["k-a"].ActiveInflight != 1 || laneByID["k-b"].Tier != domain.TierWarm {
		t.Fatalf("lane runtime info wrong: k-a=%+v k-b=%+v", laneByID["k-a"], laneByID["k-b"])
	}
	if laneByID["k-b"].LatestFlow == nil || laneByID["k-b"].LatestFlow.RequestID != "r4" || !laneByID["k-b"].LatestFlow.Switched {
		t.Fatalf("k-b LatestFlow should reflect active r4 with Switched=true, got %+v", laneByID["k-b"].LatestFlow)
	}

	// Group 2 (g-idle): zero live traffic -> TrafficShare splits by weight 70/30 across enabled lanes, 0 for disabled.
	gIdle := snap.Groups[1]
	if gIdle.EnabledKeyCount != 2 {
		t.Fatalf("gIdle.EnabledKeyCount = %d, want 2", gIdle.EnabledKeyCount)
	}
	idleLanes := map[string]domain.TopologyLane{}
	for _, l := range gIdle.Lanes {
		idleLanes[l.KeyID] = l
	}
	if math.Abs(idleLanes["k-a"].TrafficShare-0.70) > 1e-9 ||
		math.Abs(idleLanes["k-b"].TrafficShare-0.30) > 1e-9 ||
		idleLanes["k-off"].TrafficShare != 0 {
		t.Fatalf("idle weight shares = (k-a=%v, k-b=%v, k-off=%v), want (0.7, 0.3, 0)",
			idleLanes["k-a"].TrafficShare, idleLanes["k-b"].TrafficShare, idleLanes["k-off"].TrafficShare)
	}
}

func TestFlowBusConcurrentAccess(t *testing.T) {
	bus := NewFlowBus()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				reqID := fmt.Sprintf("g%d-r%d", id, i)
				bus.OnRequestStart(domain.LiveRouteFlow{RequestID: reqID, GroupID: "g1", KeyID: "k1"})
				bus.OnRequestUpdate(domain.LiveRouteFlow{RequestID: reqID, State: "hedging"})
				if i%4 == 0 {
					_ = bus.SnapshotTopology(nil, nil, nil, ":8080", "standalone", false, time.Now())
					bus.RecordSystemEvent(domain.SystemEvent{Category: "queue", Message: "evicted"})
					_ = bus.ListSystemEvents(10)
				}
				bus.OnRequestFinish(domain.LiveRouteFlow{RequestID: reqID, StatusCode: 200, State: "completed"})
			}
		}(g)
	}
	wg.Wait()
}

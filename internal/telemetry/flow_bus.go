package telemetry

import (
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	// DefaultRecentFlowsCapacity is the ring-buffer size for recent finished routing decisions.
	DefaultRecentFlowsCapacity = 120
	// DefaultSystemEventsCapacity is the ring-buffer size for control-plane diagnostic events.
	DefaultSystemEventsCapacity = 200
	maxActiveClientsPerGroup    = 16
)

var _ domain.FlowObserver = (*FlowBus)(nil)

// Option configures a FlowBus.
type Option func(*FlowBus)

// WithClock overrides the time source for deterministic testing.
func WithClock(fn func() time.Time) Option {
	return func(b *FlowBus) {
		if fn != nil {
			b.nowFn = fn
		}
	}
}

// FlowBus is a thread-safe in-process live routing flow and control-plane event bus
// implementing domain.FlowObserver.
type FlowBus struct {
	mu    sync.RWMutex
	nowFn func() time.Time

	active map[string]domain.LiveRouteFlow

	recentCap   int
	recent      []domain.LiveRouteFlow
	recentHead  int
	recentCount int

	eventCap   int
	events     []domain.SystemEvent
	eventHead  int
	eventCount int
}

// NewFlowBus creates a new FlowBus with default capacities (120 recent flows, 200 system events).
func NewFlowBus(opts ...Option) *FlowBus {
	b := &FlowBus{
		nowFn:     time.Now,
		active:    make(map[string]domain.LiveRouteFlow),
		recentCap: DefaultRecentFlowsCapacity,
		recent:    make([]domain.LiveRouteFlow, DefaultRecentFlowsCapacity),
		eventCap:  DefaultSystemEventsCapacity,
		events:    make([]domain.SystemEvent, DefaultSystemEventsCapacity),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}
	return b
}

func (b *FlowBus) now() time.Time {
	if b != nil && b.nowFn != nil {
		return b.nowFn()
	}
	return time.Now()
}

// OnRequestStart registers an in-flight routing flow.
func (b *FlowBus) OnRequestStart(flow domain.LiveRouteFlow) {
	if flow.RequestID == "" {
		return
	}
	now := b.now().UTC()
	if flow.StartedAt.IsZero() {
		flow.StartedAt = now
	}
	if flow.UpdatedAt.IsZero() {
		flow.UpdatedAt = now
	}
	if flow.State == "" {
		flow.State = "in_flight"
	}

	b.mu.Lock()
	b.active[flow.RequestID] = flow
	b.mu.Unlock()
}

// OnRequestUpdate merges incremental routing state updates (e.g. queued, hedging,
// switched key, TTFT update) onto an active in-flight flow.
func (b *FlowBus) OnRequestUpdate(flow domain.LiveRouteFlow) {
	if flow.RequestID == "" {
		return
	}
	now := b.now().UTC()

	b.mu.Lock()
	defer b.mu.Unlock()

	if prev, ok := b.active[flow.RequestID]; ok {
		flow = mergeFlow(prev, flow, now)
	} else {
		if flow.StartedAt.IsZero() {
			flow.StartedAt = now
		}
		if flow.UpdatedAt.IsZero() {
			flow.UpdatedAt = now
		}
		if flow.State == "" {
			flow.State = "in_flight"
		}
	}
	b.active[flow.RequestID] = flow
}

// OnRequestFinish removes a flow from active in-flight tracking and appends its
// terminal decision into the bounded recent ring buffer.
func (b *FlowBus) OnRequestFinish(flow domain.LiveRouteFlow) {
	if flow.RequestID == "" {
		return
	}
	now := b.now().UTC()

	b.mu.Lock()
	defer b.mu.Unlock()

	if prev, ok := b.active[flow.RequestID]; ok {
		flow = mergeFlow(prev, flow, now)
		delete(b.active, flow.RequestID)
	} else {
		if flow.StartedAt.IsZero() {
			flow.StartedAt = now
		}
		if flow.UpdatedAt.IsZero() {
			flow.UpdatedAt = now
		}
	}

	if flow.ElapsedMs <= 0 && !flow.StartedAt.IsZero() {
		if ms := flow.UpdatedAt.Sub(flow.StartedAt).Milliseconds(); ms > 0 {
			flow.ElapsedMs = ms
		}
	}
	if flow.State == "" || flow.State == "in_flight" || flow.State == "queued" || flow.State == "hedging" {
		switch {
		case flow.StatusCode == 499:
			flow.State = "canceled"
		case flow.StatusCode >= 200 && flow.StatusCode < 400:
			flow.State = "completed"
		default:
			flow.State = "error"
		}
	}

	b.pushRecentLocked(flow)
}

func (b *FlowBus) pushRecentLocked(flow domain.LiveRouteFlow) {
	b.recent[b.recentHead] = flow
	b.recentHead = (b.recentHead + 1) % b.recentCap
	if b.recentCount < b.recentCap {
		b.recentCount++
	}
}

// recentNewestFirstLocked returns a copy of recent finished flows ordered newest first.
func (b *FlowBus) recentNewestFirstLocked() []domain.LiveRouteFlow {
	if b.recentCount == 0 {
		return nil
	}
	out := make([]domain.LiveRouteFlow, 0, b.recentCount)
	for i := 0; i < b.recentCount; i++ {
		idx := (b.recentHead - 1 - i + b.recentCap) % b.recentCap
		out = append(out, b.recent[idx])
	}
	return out
}

// RecordSystemEvent appends a control-plane diagnostic event (probe, sync, cluster,
// queue, system) into the 200-entry ring buffer.
func (b *FlowBus) RecordSystemEvent(ev domain.SystemEvent) {
	if ev.ID == "" {
		ev.ID = uuid.NewString()
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = b.now().UTC()
	}
	if ev.Level == "" {
		ev.Level = "info"
	}
	if ev.Category == "" {
		ev.Category = "system"
	}

	b.mu.Lock()
	b.events[b.eventHead] = ev
	b.eventHead = (b.eventHead + 1) % b.eventCap
	if b.eventCount < b.eventCap {
		b.eventCount++
	}
	b.mu.Unlock()
}

// ListSystemEvents returns up to limit recent diagnostic events ordered newest first.
func (b *FlowBus) ListSystemEvents(limit int) []domain.SystemEvent {
	b.mu.RLock()
	defer b.mu.RUnlock()

	n := b.eventCount
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]domain.SystemEvent, 0, n)
	for i := 0; i < n; i++ {
		idx := (b.eventHead - 1 - i + b.eventCap) % b.eventCap
		out = append(out, b.events[idx])
	}
	return out
}

// SnapshotTopology fuses the static routing graph (groups, upstreams, keys) with
// real-time in-flight flows, recent routing decisions, queue depth, and health state.
func (b *FlowBus) SnapshotTopology(
	routing domain.RoutingProvider,
	inflight domain.InflightProvider,
	health domain.HealthProvider,
	gatewayAddr, clusterMode string,
	redisHealthy bool,
	now time.Time,
) domain.RoutingTopologySnapshot {
	if now.IsZero() {
		now = b.now().UTC()
	} else {
		now = now.UTC()
	}
	if gatewayAddr == "" {
		gatewayAddr = ":8080"
	}
	if clusterMode == "" {
		clusterMode = "standalone"
	}

	// Copy active and recent flows under RLock to keep lock hold minimal.
	b.mu.RLock()
	activeList := make([]domain.LiveRouteFlow, 0, len(b.active))
	for _, f := range b.active {
		if !f.StartedAt.IsZero() {
			if ms := now.Sub(f.StartedAt).Milliseconds(); ms > f.ElapsedMs {
				f.ElapsedMs = ms
			}
		}
		activeList = append(activeList, f)
	}
	recentList := b.recentNewestFirstLocked()
	b.mu.RUnlock()

	sort.Slice(activeList, func(i, j int) bool {
		if !activeList[i].UpdatedAt.Equal(activeList[j].UpdatedAt) {
			return activeList[i].UpdatedAt.After(activeList[j].UpdatedAt)
		}
		return activeList[i].RequestID < activeList[j].RequestID
	})

	var (
		allGroups    []*domain.RouteGroup
		allUpstreams []*domain.Upstream
	)
	if routing != nil {
		allGroups = routing.AllGroups()
		allUpstreams = routing.AllUpstreams()
	}

	// Map group slug -> group ID so flows tagged by either ID or slug resolve accurately.
	groupIDByKey := make(map[string]string, len(allGroups)*2)
	for _, g := range allGroups {
		if g == nil {
			continue
		}
		groupIDByKey[g.ID] = g.ID
		if g.Slug != "" {
			groupIDByKey[g.Slug] = g.ID
		}
	}
	resolveGroupID := func(raw string) string {
		if id, ok := groupIDByKey[raw]; ok {
			return id
		}
		return raw
	}

	type laneKey struct {
		groupID string
		keyID   string
	}
	type flowAgg struct {
		success  int64
		inflight int64
		errors   int64
		latest   *domain.LiveRouteFlow
	}

	laneStats := make(map[laneKey]*flowAgg)
	groupStats := make(map[string]*flowAgg)
	groupActiveFlows := make(map[string][]domain.LiveRouteFlow)
	groupRecentFlows := make(map[string][]domain.LiveRouteFlow)

	getAgg := func(m map[laneKey]*flowAgg, k laneKey) *flowAgg {
		a, ok := m[k]
		if !ok {
			a = &flowAgg{}
			m[k] = a
		}
		return a
	}
	getGroupAgg := func(gid string) *flowAgg {
		a, ok := groupStats[gid]
		if !ok {
			a = &flowAgg{}
			groupStats[gid] = a
		}
		return a
	}

	var (
		totalSuccess  int64
		totalInflight int64
		totalErrors   int64
	)

	// Index active flows (already sorted newest-first).
	for i := range activeList {
		f := activeList[i]
		gid := resolveGroupID(f.GroupID)
		totalInflight++

		if gid != "" {
			ga := getGroupAgg(gid)
			ga.inflight++
			groupActiveFlows[gid] = append(groupActiveFlows[gid], f)
			if f.KeyID != "" {
				la := getAgg(laneStats, laneKey{groupID: gid, keyID: f.KeyID})
				la.inflight++
				if la.latest == nil {
					cp := f
					la.latest = &cp
				}
			}
		}
	}

	// Index recent finished flows (already sorted newest-first).
	for i := range recentList {
		f := recentList[i]
		gid := resolveGroupID(f.GroupID)
		isSuccess := isFlowSuccess(f)
		if isSuccess {
			totalSuccess++
		} else {
			totalErrors++
		}

		if gid != "" {
			ga := getGroupAgg(gid)
			if isSuccess {
				ga.success++
			} else {
				ga.errors++
			}
			groupRecentFlows[gid] = append(groupRecentFlows[gid], f)
			if f.KeyID != "" {
				la := getAgg(laneStats, laneKey{groupID: gid, keyID: f.KeyID})
				if isSuccess {
					la.success++
				} else {
					la.errors++
				}
				if la.latest == nil {
					cp := f
					la.latest = &cp
				}
			}
		}
	}

	queueAcq, hasQueueAcq := inflight.(domain.QueueAcquirer)

	groupsOut := make([]domain.TopologyGroup, 0, len(allGroups))
	for _, g := range allGroups {
		if g == nil {
			continue
		}

		explicitKeyBindings := buildExplicitKeyBindings(g)
		upstreamBindings := buildUpstreamBindings(g)
		groupMult := 1.0
		if g.GroupCostMultiplier > 0 {
			groupMult = g.GroupCostMultiplier
		}

		type laneCandidate struct {
			lane   domain.TopologyLane
			weight float64
		}
		var laneCands []laneCandidate
		seenKeys := make(map[string]struct{})
		enabledKeyCount := 0
		groupQueued := 0

		for _, u := range orderedUpstreamsForGroup(g, allUpstreams) {
			if u == nil {
				continue
			}
			upBinding, hasUpBinding := upstreamBindings[u.ID]
			for i := range u.Keys {
				k := &u.Keys[i]
				if _, dup := seenKeys[k.ID]; dup {
					continue
				}
				kb, hasKeyBinding, included := resolveKeyMembership(g.ID, k, explicitKeyBindings, hasUpBinding)
				if !included {
					continue
				}
				seenKeys[k.ID] = struct{}{}

				laneEnabled := u.Enabled && k.Enabled
				if laneEnabled {
					enabledKeyCount++
				}

				hv := domain.HealthView{
					Score:          100,
					Tier:           domain.TierHealthy,
					EffectiveLimit: k.MaxConcurrency,
				}
				if health != nil && k.ID != "" {
					hv = health.Evaluate(k.ID, "", k.MaxConcurrency, now)
				}

				activeInflight := 0
				if inflight != nil && k.ID != "" {
					activeInflight = inflight.ActiveUpstream(k.ID)
				}
				if hasQueueAcq && k.ID != "" {
					groupQueued += queueAcq.QueuedCount(k.ID)
				}

				weight := u.DefaultWeight
				if hasUpBinding && upBinding.WeightOverride != nil {
					weight = *upBinding.WeightOverride
				}
				if k.WeightOverride != nil {
					weight = *k.WeightOverride
				}
				if hasKeyBinding && kb.WeightOverride != nil {
					weight = *kb.WeightOverride
				}
				if weight <= 0 {
					weight = 100
				}

				baseMult := u.DefaultCostMultiplier
				if hasUpBinding && upBinding.CostMultiplierOverride != nil {
					baseMult = *upBinding.CostMultiplierOverride
				}
				if k.CostMultiplierOverride != nil {
					baseMult = *k.CostMultiplierOverride
				}
				if hasKeyBinding && kb.CostMultiplierOverride != nil {
					baseMult = *kb.CostMultiplierOverride
				}
				if baseMult <= 0 {
					baseMult = 1.0
				}
				costMult := baseMult * groupMult

				lane := domain.TopologyLane{
					UpstreamID:     u.ID,
					UpstreamName:   u.Name,
					Protocol:       u.Protocol,
					KeyID:          k.ID,
					KeyName:        k.Name,
					Enabled:        laneEnabled,
					Tier:           hv.Tier,
					HealthScore:    hv.Score,
					ActiveInflight: activeInflight,
					EffectiveLimit: hv.EffectiveLimit,
					CostMultiplier: costMult,
				}
				if la := laneStats[laneKey{groupID: g.ID, keyID: k.ID}]; la != nil {
					lane.SuccessCount = la.success
					lane.InflightCount = la.inflight
					lane.ErrorCount = la.errors
					lane.LatestFlow = la.latest
				}

				laneCands = append(laneCands, laneCandidate{
					lane:   lane,
					weight: float64(weight),
				})
			}
		}

		// Compute TrafficShare per lane: live (success + inflight) proportion when traffic exists,
		// otherwise proportional to weight (or equal split) across enabled lanes.
		var totalTraffic int64
		var totalEnabledWeight float64
		for _, lc := range laneCands {
			totalTraffic += lc.lane.SuccessCount + lc.lane.InflightCount
			if lc.lane.Enabled {
				totalEnabledWeight += lc.weight
			}
		}

		lanesOut := make([]domain.TopologyLane, len(laneCands))
		for i, lc := range laneCands {
			if totalTraffic > 0 {
				lc.lane.TrafficShare = float64(lc.lane.SuccessCount+lc.lane.InflightCount) / float64(totalTraffic)
			} else if lc.lane.Enabled && totalEnabledWeight > 0 {
				lc.lane.TrafficShare = lc.weight / totalEnabledWeight
			}
			lanesOut[i] = lc.lane
		}

		// If QueueAcquirer wasn't available on inflight, count active flows in queued state.
		if !hasQueueAcq {
			for _, f := range groupActiveFlows[g.ID] {
				if f.State == "queued" {
					groupQueued++
				}
			}
		}

		activeClients := deduplicateClientCards(groupActiveFlows[g.ID], groupRecentFlows[g.ID], maxActiveClientsPerGroup)

		fallbacks := make([]string, len(g.FallbackGroupIDs))
		copy(fallbacks, g.FallbackGroupIDs)

		tg := domain.TopologyGroup{
			GroupID:          g.ID,
			GroupSlug:        g.Slug,
			GroupName:        g.Name,
			RoutingStrategy:  g.RoutingStrategy,
			EnabledKeyCount:  enabledKeyCount,
			QueuedCount:      groupQueued,
			FallbackGroupIDs: fallbacks,
			ActiveClients:    activeClients,
			Lanes:            lanesOut,
		}
		if ga := groupStats[g.ID]; ga != nil {
			tg.SuccessCount = ga.success
			tg.InflightCount = ga.inflight
			tg.ErrorCount = ga.errors
		}
		groupsOut = append(groupsOut, tg)
	}

	// Combine active + recent flows (newest-first, bounded by DefaultRecentFlowsCapacity) for RecentFlows.
	combinedRecent := make([]domain.LiveRouteFlow, 0, minInt(len(activeList)+len(recentList), b.recentCap))
	for _, f := range activeList {
		if len(combinedRecent) >= b.recentCap {
			break
		}
		combinedRecent = append(combinedRecent, f)
	}
	for _, f := range recentList {
		if len(combinedRecent) >= b.recentCap {
			break
		}
		combinedRecent = append(combinedRecent, f)
	}

	return domain.RoutingTopologySnapshot{
		GatewayAddr:   gatewayAddr,
		ClusterMode:   clusterMode,
		RedisHealthy:  redisHealthy,
		TotalSuccess:  totalSuccess,
		TotalInflight: totalInflight,
		TotalErrors:   totalErrors,
		Groups:        groupsOut,
		RecentFlows:   combinedRecent,
		GeneratedAt:   now,
	}
}

func mergeFlow(prev, upd domain.LiveRouteFlow, now time.Time) domain.LiveRouteFlow {
	out := prev
	if upd.ClientKeyID != "" {
		out.ClientKeyID = upd.ClientKeyID
	}
	if upd.ClientKeyName != "" {
		out.ClientKeyName = upd.ClientKeyName
	}
	if upd.ClientAgent != "" {
		out.ClientAgent = upd.ClientAgent
	}
	if upd.InboundProtocol != "" {
		out.InboundProtocol = upd.InboundProtocol
	}
	if upd.Operation != "" {
		out.Operation = upd.Operation
	}
	if upd.GroupID != "" {
		out.GroupID = upd.GroupID
	}
	if upd.GroupName != "" {
		out.GroupName = upd.GroupName
	}
	if upd.RequestedModel != "" {
		out.RequestedModel = upd.RequestedModel
	}
	if upd.UpstreamID != "" {
		out.UpstreamID = upd.UpstreamID
	}
	if upd.UpstreamName != "" {
		out.UpstreamName = upd.UpstreamName
	}
	if upd.KeyID != "" {
		out.KeyID = upd.KeyID
	}
	if upd.KeyName != "" {
		out.KeyName = upd.KeyName
	}
	if upd.UpstreamModel != "" {
		out.UpstreamModel = upd.UpstreamModel
	}
	if upd.State != "" {
		out.State = upd.State
	}
	if upd.StatusCode != 0 {
		out.StatusCode = upd.StatusCode
	}
	if upd.ElapsedMs > 0 {
		out.ElapsedMs = upd.ElapsedMs
	}
	if upd.TTFTMs > 0 {
		out.TTFTMs = upd.TTFTMs
	}
	out.StickyHit = prev.StickyHit || upd.StickyHit
	out.Switched = prev.Switched || upd.Switched
	if upd.StatusSummary != "" {
		out.StatusSummary = upd.StatusSummary
	}
	if out.StartedAt.IsZero() {
		if !upd.StartedAt.IsZero() {
			out.StartedAt = upd.StartedAt
		} else {
			out.StartedAt = now
		}
	}
	if !upd.UpdatedAt.IsZero() {
		out.UpdatedAt = upd.UpdatedAt
	} else {
		out.UpdatedAt = now
	}
	if out.ElapsedMs <= 0 && !out.StartedAt.IsZero() {
		if ms := out.UpdatedAt.Sub(out.StartedAt).Milliseconds(); ms > 0 {
			out.ElapsedMs = ms
		}
	}
	return out
}

func isFlowSuccess(f domain.LiveRouteFlow) bool {
	switch f.State {
	case "completed":
		return true
	case "error", "canceled":
		return false
	default:
		return f.StatusCode >= 200 && f.StatusCode < 400
	}
}

func deduplicateClientCards(activeFlows, recentFlows []domain.LiveRouteFlow, maxCards int) []domain.LiveRouteFlow {
	out := make([]domain.LiveRouteFlow, 0)
	seen := make(map[string]struct{})
	add := func(flows []domain.LiveRouteFlow) {
		for _, f := range flows {
			if len(out) >= maxCards {
				return
			}
			key := clientCardKey(f)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, f)
		}
	}
	add(activeFlows)
	add(recentFlows)
	return out
}

func clientCardKey(f domain.LiveRouteFlow) string {
	id := strings.TrimSpace(f.ClientKeyID)
	if id == "" {
		id = strings.TrimSpace(f.ClientKeyName)
	}
	agent := strings.TrimSpace(f.ClientAgent)
	if id == "" && agent == "" {
		return f.RequestID
	}
	return id + "|" + agent
}

func buildExplicitKeyBindings(g *domain.RouteGroup) map[string]domain.GroupKeyBinding {
	if g == nil || len(g.KeyBindings) == 0 {
		return nil
	}
	out := make(map[string]domain.GroupKeyBinding, len(g.KeyBindings))
	for _, kb := range g.KeyBindings {
		kid := strings.TrimSpace(kb.UpstreamKeyID)
		if kid == "" {
			continue
		}
		if _, dup := out[kid]; !dup {
			out[kid] = kb
		}
	}
	return out
}

func buildUpstreamBindings(g *domain.RouteGroup) map[string]domain.GroupUpstreamBinding {
	if g == nil || len(g.Bindings) == 0 {
		return nil
	}
	out := make(map[string]domain.GroupUpstreamBinding, len(g.Bindings))
	for _, b := range g.Bindings {
		uid := strings.TrimSpace(b.UpstreamID)
		if uid == "" {
			continue
		}
		if _, dup := out[uid]; !dup {
			out[uid] = b
		}
	}
	return out
}

func orderedUpstreamsForGroup(g *domain.RouteGroup, allUpstreams []*domain.Upstream) []*domain.Upstream {
	byID := make(map[string]*domain.Upstream, len(allUpstreams))
	for _, u := range allUpstreams {
		if u != nil {
			byID[u.ID] = u
		}
	}
	seen := make(map[string]struct{}, len(allUpstreams))
	out := make([]*domain.Upstream, 0, len(allUpstreams))
	if g != nil {
		for _, b := range g.Bindings {
			uid := strings.TrimSpace(b.UpstreamID)
			if uid == "" {
				continue
			}
			if _, dup := seen[uid]; dup {
				continue
			}
			if u, ok := byID[uid]; ok {
				seen[uid] = struct{}{}
				out = append(out, u)
			}
		}
	}
	for _, u := range allUpstreams {
		if u == nil {
			continue
		}
		if _, dup := seen[u.ID]; dup {
			continue
		}
		seen[u.ID] = struct{}{}
		out = append(out, u)
	}
	return out
}

func resolveKeyMembership(
	groupID string,
	k *domain.UpstreamKey,
	explicitKeyBindings map[string]domain.GroupKeyBinding,
	hasUpBinding bool,
) (kb domain.GroupKeyBinding, hasKeyBinding bool, included bool) {
	if k == nil {
		return domain.GroupKeyBinding{}, false, false
	}
	if b, ok := explicitKeyBindings[k.ID]; ok {
		return b, true, true
	}
	if groupID != "" && containsString(k.GroupIDs, groupID) {
		return domain.GroupKeyBinding{GroupID: groupID, UpstreamKeyID: k.ID}, true, true
	}
	if hasUpBinding && len(k.GroupIDs) == 0 {
		return domain.GroupKeyBinding{}, false, true
	}
	return domain.GroupKeyBinding{}, false, false
}

func containsString(items []string, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	for _, item := range items {
		if strings.TrimSpace(item) == target {
			return true
		}
	}
	return false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

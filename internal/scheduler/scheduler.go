package scheduler

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DataDog/sketches-go/ddsketch"
	"github.com/klauspost/compress/zstd"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/session"
)

var _ domain.SchedulerProvider = (*Scheduler)(nil)

const (
	defaultRebuildEvery    = 32
	defaultRebuildInterval = 5 * time.Second
	quantilesWindow        = 5 * time.Minute
	ddSketchRelAccuracy    = 0.01
	maxTPSSamples          = 4096

	priceSigmaCached   = 0.417
	priceSigmaUncached = 0.2404
)

// Rank-Order Centroid (ROC) weights over criteria [0:reliability, 1:time, 2:cache, 3:money].
var strategyROCWeights = map[domain.RoutingStrategy][4]float64{
	// ["money", "cache", "reliability", "time"] -> [7/48, 3/48, 13/48, 25/48]
	domain.StrategyAutoCost: {7.0 / 48.0, 3.0 / 48.0, 13.0 / 48.0, 25.0 / 48.0},
	// ["reliability", "cache", "time", "money"] -> [25/48, 7/48, 13/48, 3/48]
	domain.StrategyAutoSuccess: {25.0 / 48.0, 7.0 / 48.0, 13.0 / 48.0, 3.0 / 48.0},
	// ["time", "reliability", "cache", "money"] -> [13/48, 25/48, 7/48, 3/48]
	domain.StrategyAutoSpeed: {13.0 / 48.0, 25.0 / 48.0, 7.0 / 48.0, 3.0 / 48.0},
}

type tpsSample struct {
	at  time.Time
	tps float64
}

type liveMetrics struct {
	mu           sync.Mutex
	curSketch    *ddsketch.DDSketch
	prevSketch   *ddsketch.DDSketch
	windowStart  time.Time
	tpsRing      []tpsSample
	tpsHead      int
	tpsCount     int
	lastObserved time.Time
}

func newLiveMetrics() *liveMetrics {
	cur, _ := ddsketch.NewDefaultDDSketch(ddSketchRelAccuracy)
	prev, _ := ddsketch.NewDefaultDDSketch(ddSketchRelAccuracy)
	return &liveMetrics{
		curSketch:   cur,
		prevSketch:  prev,
		windowStart: time.Now(),
		tpsRing:     make([]tpsSample, maxTPSSamples),
	}
}

func (lm *liveMetrics) rotateLocked(now time.Time) {
	if lm.windowStart.IsZero() {
		lm.windowStart = now
		return
	}
	elapsed := now.Sub(lm.windowStart)
	if elapsed >= 2*quantilesWindow {
		lm.curSketch.Clear()
		lm.prevSketch.Clear()
		lm.windowStart = now
	} else if elapsed >= quantilesWindow {
		lm.prevSketch.Clear()
		lm.prevSketch, lm.curSketch = lm.curSketch, lm.prevSketch
		lm.windowStart = now
	}
}

func (lm *liveMetrics) record(obs domain.Observation, now time.Time) {
	if !obs.Success {
		return
	}
	lm.mu.Lock()
	defer lm.mu.Unlock()

	if now.After(lm.lastObserved) {
		lm.lastObserved = now
	}
	lm.rotateLocked(now)

	if obs.TTFTSeconds > 0 && !math.IsNaN(obs.TTFTSeconds) && !math.IsInf(obs.TTFTSeconds, 0) {
		_ = lm.curSketch.Add(obs.TTFTSeconds * 1000.0)
	}
	if obs.OutputTokens > 0 && obs.GenSeconds > 0 && !math.IsNaN(obs.GenSeconds) && !math.IsInf(obs.GenSeconds, 0) {
		tps := float64(obs.OutputTokens) / obs.GenSeconds
		if tps > 0 && !math.IsNaN(tps) && !math.IsInf(tps, 0) {
			lm.tpsRing[lm.tpsHead] = tpsSample{at: now, tps: tps}
			lm.tpsHead = (lm.tpsHead + 1) % maxTPSSamples
			if lm.tpsCount < maxTPSSamples {
				lm.tpsCount++
			}
		}
	}
}

func (lm *liveMetrics) quantiles() (p50, p95, avgTPS float64) {
	lm.mu.Lock()
	defer lm.mu.Unlock()

	now := time.Now()
	if lm.lastObserved.After(now) {
		now = lm.lastObserved
	}
	lm.rotateLocked(now)

	merged := lm.curSketch.Copy()
	if !lm.prevSketch.IsEmpty() {
		_ = merged.MergeWith(lm.prevSketch)
	}
	if !merged.IsEmpty() {
		if v, err := merged.GetValueAtQuantile(0.50); err == nil && !math.IsNaN(v) {
			p50 = v
		}
		if v, err := merged.GetValueAtQuantile(0.95); err == nil && !math.IsNaN(v) {
			p95 = v
		}
	}

	if lm.tpsCount > 0 {
		cutoff := now.Add(-quantilesWindow)
		var sum float64
		var cnt int
		for i := 0; i < lm.tpsCount; i++ {
			s := lm.tpsRing[i]
			if !s.at.Before(cutoff) {
				sum += s.tps
				cnt++
			}
		}
		if cnt > 0 {
			avgTPS = sum / float64(cnt)
		}
	}
	return p50, p95, avgTPS
}

// Scheduler implements domain.SchedulerProvider with hierarchical Empirical
// Bayes estimation, Digamma queueing slowdown, Best-Probability quadrature,
// real-time MVCC overlay visibility, DDSketch telemetry, and Zstd checkpoints.
type Scheduler struct {
	health   domain.HealthProvider
	inflight domain.InflightProvider
	sessions domain.SessionProvider

	snap atomic.Pointer[BayesSnapshot]

	mu                 sync.RWMutex
	cells              map[CellKey]*DecayedCell
	currentOverlay     map[CellKey]Moments
	inflightOverlay    map[CellKey]Moments
	currentPoolOverlay map[PoolKey]Moments
	inflightPool       map[PoolKey]Moments
	dirtyCount         int
	rebuilding         bool
	lastBuildAt        time.Time
	rebuildEvery       int
	rebuildInterval    time.Duration

	metrics *liveMetrics
	seedSeq atomic.Uint64
}

// New constructs a Scheduler with injected health, inflight, and session
// providers. Any provider may be nil (sensible defaults are used).
func New(health domain.HealthProvider, inflight domain.InflightProvider, sessions domain.SessionProvider) *Scheduler {
	s := &Scheduler{
		health:             health,
		inflight:           inflight,
		sessions:           sessions,
		cells:              make(map[CellKey]*DecayedCell),
		currentOverlay:     make(map[CellKey]Moments),
		currentPoolOverlay: make(map[PoolKey]Moments),
		rebuildEvery:       defaultRebuildEvery,
		rebuildInterval:    defaultRebuildInterval,
		metrics:            newLiveMetrics(),
	}
	s.snap.Store(BuildSnapshot(nil, time.Time{}))
	return s
}

// ForceRebuild synchronously compiles a fresh hierarchical BayesSnapshot from
// current DecayedCells. Useful in tests or administrative maintenance.
func (s *Scheduler) ForceRebuild(now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	s.mu.Lock()
	cellsCopy := make(map[CellKey]*DecayedCell, len(s.cells))
	for ck, c := range s.cells {
		if c != nil && !c.Prunable() {
			cellsCopy[ck] = c.Clone()
		}
	}
	s.inflightOverlay = s.currentOverlay
	s.inflightPool = s.currentPoolOverlay
	s.currentOverlay = make(map[CellKey]Moments)
	s.currentPoolOverlay = make(map[PoolKey]Moments)
	s.rebuilding = true
	s.mu.Unlock()

	newSnap := BuildSnapshot(cellsCopy, now)

	s.mu.Lock()
	s.snap.Store(newSnap)
	s.inflightOverlay = nil
	s.inflightPool = nil
	s.rebuilding = false
	s.lastBuildAt = now
	s.dirtyCount = 0
	s.mu.Unlock()
}

// Record ingests a single upstream execution observation. The sample is folded
// into the decayed cell and placed into the MVCC overlay immediately so the
// very next Plan() call observes it with zero background delay (INV-DECAY-02).
func (s *Scheduler) Record(obs domain.Observation) {
	if obs.UpstreamKeyID == "" {
		return
	}
	now := obs.At
	if now.IsZero() {
		now = time.Now()
	}
	op := obs.Operation
	if op == "" {
		op = "default"
	}

	m := MomentsOf(obs)
	ck := CellKey{KeyID: obs.UpstreamKeyID, Model: obs.Model, Operation: op}
	pk := PoolKey{Model: obs.Model, Operation: op}

	var (
		needRebuild bool
		cellsCopy   map[CellKey]*DecayedCell
	)

	s.mu.Lock()
	cell := s.cells[ck]
	if cell == nil {
		cell = &DecayedCell{}
		s.cells[ck] = cell
	}
	var dt time.Duration
	if !cell.LastFoldAt.IsZero() && now.After(cell.LastFoldAt) {
		dt = now.Sub(cell.LastFoldAt)
	}
	cell.Fold(m, dt)
	if cell.LastFoldAt.IsZero() || now.After(cell.LastFoldAt) {
		cell.LastFoldAt = now
	}

	ov := s.currentOverlay[ck]
	ov.Add(m)
	s.currentOverlay[ck] = ov

	pov := s.currentPoolOverlay[pk]
	pov.Add(m)
	s.currentPoolOverlay[pk] = pov

	s.dirtyCount++
	if !s.rebuilding && (s.dirtyCount >= s.rebuildEvery || (!s.lastBuildAt.IsZero() && now.Sub(s.lastBuildAt) >= s.rebuildInterval)) {
		needRebuild = true
		s.rebuilding = true
		cellsCopy = make(map[CellKey]*DecayedCell, len(s.cells))
		for k, c := range s.cells {
			if c != nil && !c.Prunable() {
				cellsCopy[k] = c.Clone()
			} else if c != nil && c.Prunable() {
				delete(s.cells, k)
			}
		}
		s.inflightOverlay = s.currentOverlay
		s.inflightPool = s.currentPoolOverlay
		s.currentOverlay = make(map[CellKey]Moments)
		s.currentPoolOverlay = make(map[PoolKey]Moments)
	}
	s.mu.Unlock()

	s.metrics.record(obs, now)

	if needRebuild {
		newSnap := BuildSnapshot(cellsCopy, now)
		s.mu.Lock()
		s.snap.Store(newSnap)
		s.inflightOverlay = nil
		s.inflightPool = nil
		s.rebuilding = false
		s.lastBuildAt = now
		s.dirtyCount = 0
		s.mu.Unlock()
	}
}

// KeySummary returns the live posterior summary (TTFT ms, failure rate, TPS)
// aggregated across models/operations for keyID, immediately reflecting any
// un-rebuilt overlay observations.
func (s *Scheduler) KeySummary(keyID string) (estTTFTMs float64, estFailRate float64, estTPS float64) {
	if keyID == "" {
		return ColdTTFTSec * 1000.0, ColdFailRate, ColdTPSTokPerSec
	}

	s.mu.RLock()
	snap := s.snap.Load()
	type keyView struct {
		est    Estimate
		weight float64
	}
	var views []keyView
	seen := make(map[CellKey]struct{})

	// Collect from cells (covers both snapshot-baked and overlay-only new keys).
	for ck, c := range s.cells {
		if ck.KeyID != keyID || c == nil {
			continue
		}
		seen[ck] = struct{}{}
		est, _, _ := snap.Lookup(ck.KeyID, ck.Model, ck.Operation)
		delta := s.overlayForKeyLocked(ck)
		est.Observe(delta)
		w := math.Max(1.0, est.Attempts)
		views = append(views, keyView{est: est, weight: w})
	}
	if snap != nil {
		for ck, est := range snap.Keys {
			if ck.KeyID != keyID {
				continue
			}
			if _, ok := seen[ck]; ok {
				continue
			}
			delta := s.overlayForKeyLocked(ck)
			est.Observe(delta)
			w := math.Max(1.0, est.Attempts)
			views = append(views, keyView{est: est, weight: w})
		}
	}
	s.mu.RUnlock()

	if len(views) == 0 {
		return ColdTTFTSec * 1000.0, ColdFailRate, ColdTPSTokPerSec
	}

	var wSum, ttftSum, failSum, tpsSum float64
	for _, v := range views {
		wSum += v.weight
		ttftSum += v.weight * v.est.MedianTTFT() * 1000.0
		failSum += v.weight * v.est.FailRate()
		tpsSum += v.weight * v.est.MedianTPS()
	}
	return ttftSum / wSum, failSum / wSum, tpsSum / wSum
}

// LiveQuantiles returns global live TTFT P50 (ms), TTFT P95 (ms) from DDSketch,
// and sliding-window average TPS.
func (s *Scheduler) LiveQuantiles() (ttftP50Ms, ttftP95Ms, avgTPS float64) {
	return s.metrics.quantiles()
}

func (s *Scheduler) overlayForKeyLocked(ck CellKey) Moments {
	var m Moments
	if s.inflightOverlay != nil {
		if d, ok := s.inflightOverlay[ck]; ok {
			m.Add(d)
		}
	}
	if d, ok := s.currentOverlay[ck]; ok {
		m.Add(d)
	}
	return m
}

func (s *Scheduler) overlayForPoolLocked(pk PoolKey) Moments {
	var m Moments
	if s.inflightPool != nil {
		if d, ok := s.inflightPool[pk]; ok {
			m.Add(d)
		}
	}
	if d, ok := s.currentPoolOverlay[pk]; ok {
		m.Add(d)
	}
	return m
}

type evaluatedCandidate struct {
	idx          int
	cand         domain.Candidate
	health       domain.HealthView
	load         LoadState
	rateSlowdown float64
	est          Estimate
	pool         PoolEstimate
	scales       [4]float64
	excluded     bool
	excludeWhy   string
	lastResort   bool
	stickyBoost  bool
	routeReason  string
	effMult      float64
	effPrice     float64
	effCache     float64
	utilityMean  float64
	utilityVar   float64
	winProb      float64
	manualScore  float64
	raceKey      float64
	partitionKey int
}

// Plan computes the ranked execution order and full CandidateScoreTrace for a
// routing request across all four strategies (auto_cost, auto_success,
// auto_speed, manual).
func (s *Scheduler) Plan(req domain.PlanRequest) domain.PlanResult {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}

	strategy := req.StrategyOverride
	if strategy == "" && req.Group != nil {
		strategy = req.Group.RoutingStrategy
	}
	if strategy == "" {
		strategy = domain.StrategyAutoCost
	}

	result := domain.PlanResult{
		EffectiveStrategy: strategy,
	}
	if len(req.Candidates) == 0 {
		return result
	}

	op := req.Operation
	if op == "" {
		op = string(req.InboundProtocol)
	}
	if op == "" {
		op = "default"
	}

	groupID := ""
	stickyEnabled := true
	outlierMaxPct := 10
	if req.Group != nil {
		groupID = req.Group.ID
		stickyEnabled = req.Group.StickyEnabled
		if req.Group.OutlierMaxEjectionPct > 0 {
			outlierMaxPct = req.Group.OutlierMaxEjectionPct
		}
	}

	seed := req.Seed
	if seed == "" {
		seq := s.seedSeq.Add(1)
		seed = fmt.Sprintf("%d:%d", now.UnixNano(), seq)
	}

	// Step 1: Outlier cap computation (read-only; keyID->true means released from outlier ejection).
	var outlierReleased map[string]bool
	if s.health != nil {
		outlierReleased = s.health.ApplyOutlierCap(req.Candidates, outlierMaxPct, now)
	}

	// Step 2: Acquire consistent (snapshot + MVCC overlay) view under RLock.
	s.mu.RLock()
	snap := s.snap.Load()
	evals := make([]*evaluatedCandidate, len(req.Candidates))
	for i, cand := range req.Candidates {
		keyID := ""
		maxConc := 0
		if cand.Key != nil {
			keyID = cand.Key.ID
			maxConc = cand.Key.MaxConcurrency
		}
		model := cand.UpstreamModel
		if model == "" {
			model = req.RequestedModel
		}
		ck := CellKey{KeyID: keyID, Model: model, Operation: op}
		pk := PoolKey{Model: model, Operation: op}

		est, pool, _ := snap.Lookup(keyID, model, op)
		if pd := s.overlayForPoolLocked(pk); !pd.IsZero() {
			pool.Pool.Observe(pd)
		}
		if kd := s.overlayForKeyLocked(ck); !kd.IsZero() {
			est.Observe(kd)
		}
		if cell := s.cells[ck]; cell != nil {
			if lam := cell.LambdaAttempts(); lam > 0 {
				est.RatePerHour = lam
			}
		}

		evals[i] = &evaluatedCandidate{
			idx:          i,
			cand:         cand,
			rateSlowdown: 1.0,
			est:          est,
			pool:         pool,
			scales:       snap.ScalesFor(op),
			effMult:      effectiveMultiplier(cand.CostMultiplier),
		}
		_ = maxConc
	}
	s.mu.RUnlock()

	// Step 3: Health evaluation, exclusion filtering, and real-time Digamma load.
	var (
		eligible       []*evaluatedCandidate
		lastResortPool []*evaluatedCandidate
	)
	for _, ev := range evals {
		keyID := ""
		maxConc := 0
		if ev.cand.Key != nil {
			keyID = ev.cand.Key.ID
			maxConc = ev.cand.Key.MaxConcurrency
		}

		hv := domain.HealthView{
			Score:          100,
			Tier:           domain.TierHealthy,
			EffectiveLimit: maxConc,
		}
		if s.health != nil && keyID != "" {
			hv = s.health.Evaluate(keyID, ev.cand.UpstreamModel, maxConc, now)
		}
		ev.health = hv

		// Phase D: Capability matrix exclusion (hard incompatibility, never bypassed by LastResort).
		if capName, unsupported := findUnsupportedCapability(req.RequiredCapabilities, ev.cand.Upstream, ev.cand.Key); unsupported {
			ev.excluded = true
			ev.excludeWhy = "capability_unsupported:" + string(capName)
			continue
		}

		// INV-HEALTH-01: Model-level block is strictly un-bypassable (even under LastResort).
		if hv.IsModelBlocked {
			ev.excluded = true
			ev.excludeWhy = "model_blocked"
			continue
		}

		released := outlierReleased[keyID]
		effEjected := hv.OutlierEjected && !released
		if effEjected {
			ev.excluded = true
			ev.excludeWhy = "outlier_ejected"
			lastResortPool = append(lastResortPool, ev)
			continue
		}
		if hv.CooldownRemainingSec > 0 || (hv.Tier == domain.TierBanned && !released) {
			ev.excluded = true
			ev.excludeWhy = "cooldown"
			lastResortPool = append(lastResortPool, ev)
			continue
		}

		// Phase D: 60-second sliding-window RPM/TPM exhaustion & pre-saturation slowdown.
		if len(req.RateUsage) > 0 && keyID != "" {
			if ru, ok := req.RateUsage[keyID]; ok {
				ratio := math.Max(ru.RPMRatio, ru.TPMRatio)
				if ratio >= 1.0 {
					ev.excluded = true
					ev.excludeWhy = "rate_window_exhausted"
					ev.rateSlowdown = ratePreSaturationSlowdown(ratio)
					lastResortPool = append(lastResortPool, ev)
					continue
				}
				if ratio > 0.80 {
					ev.rateSlowdown = ratePreSaturationSlowdown(ratio)
				}
			}
		}

		// If released by outlier cap while EffectiveLimit was 0, restore minimum workable limit.
		effLimit := hv.EffectiveLimit
		if released && effLimit <= 0 && maxConc > 0 {
			effLimit = 1
			ev.health.EffectiveLimit = effLimit
		}
		if released && ev.health.Tier == domain.TierBanned {
			ev.health.Tier = domain.TierRisky
		}

		active := 0
		if s.inflight != nil && keyID != "" {
			active = s.inflight.ActiveUpstream(keyID)
		}
		ev.load = ComputeLoad(active, effLimit)
		if ev.rateSlowdown > 1.0 {
			ev.load.Slowdown *= ev.rateSlowdown
		}
		eligible = append(eligible, ev)
	}

	// INV-HEALTH-04: LastResort releases non-model-blocked keys closest to recovery when pool is empty.
	if len(eligible) == 0 && len(lastResortPool) > 0 {
		sort.SliceStable(lastResortPool, func(i, j int) bool {
			ti := recoveryDeadline(lastResortPool[i].health, now)
			tj := recoveryDeadline(lastResortPool[j].health, now)
			if !ti.Equal(tj) {
				return ti.Before(tj)
			}
			return candidateSortID(lastResortPool[i].cand) < candidateSortID(lastResortPool[j].cand)
		})
		for _, ev := range lastResortPool {
			ev.excluded = false
			ev.excludeWhy = ""
			ev.lastResort = true
			ev.routeReason = "last_resort"
			active := 0
			limit := 0
			if ev.cand.Key != nil {
				limit = ev.cand.Key.MaxConcurrency
				if s.inflight != nil {
					active = s.inflight.ActiveUpstream(ev.cand.Key.ID)
				}
			}
			ev.load = ComputeLoad(active, limit)
			if ev.rateSlowdown > 1.0 {
				ev.load.Slowdown *= ev.rateSlowdown
			}
			eligible = append(eligible, ev)
		}
	}

	// Step 4: Sticky affinity check (INV-AFFIN-02 & INV-AFFIN-03).
	var stickyWinner *evaluatedCandidate
	if stickyEnabled && req.Sticky != nil && req.Sticky.KeyID != "" {
		for _, ev := range eligible {
			if ev.cand.Key == nil || ev.cand.Key.ID != req.Sticky.KeyID {
				continue
			}
			keep := false
			if s.sessions != nil {
				keep = s.sessions.ShouldKeepSticky(*req.Sticky, req.EstimatedInputTokens, ev.health, ev.est.FailRate(), ev.load.Spilled)
			} else {
				keep = session.ShouldKeepSticky(*req.Sticky, req.EstimatedInputTokens, ev.health, ev.est.FailRate(), ev.load.Spilled)
			}
			if keep {
				ev.stickyBoost = true
				if req.Sticky.Kind == "response_pin" {
					ev.routeReason = "response_pin"
				} else {
					ev.routeReason = "session_affinity"
				}
				stickyWinner = ev
				result.StickyUsed = true
				result.StickyRetention = req.Sticky.EstRetention
				break
			}
		}
	}

	// Step 5: Compute per-candidate effective price and Hyperion cache expectations.
	for _, ev := range eligible {
		ev.effCache = computeEffectiveCacheRate(ev, req.Sticky, stickyEnabled)
		ev.effPrice = computeEffectivePricePerM(ev.cand, ev.effMult, ev.effCache)
	}

	// Step 6: Partition eligible candidates respecting INV-LOAD-02 & INV-STRAT-04.
	// Partition precedence (lower key = earlier in Ordered):
	//   0: stickyBoost (if any)
	//   1: !Spilled && IsPassthrough && (Healthy || Warm)
	//   2: !Spilled && !IsPassthrough && (Healthy || Warm)
	//   3: !Spilled && IsPassthrough && Risky/other
	//   4: !Spilled && !IsPassthrough && Risky/other
	//   5: Spilled && IsPassthrough
	//   6: Spilled && !IsPassthrough
	partitions := make(map[int][]*evaluatedCandidate)
	var partKeys []int
	for _, ev := range eligible {
		pk := partitionIndex(ev)
		ev.partitionKey = pk
		if _, exists := partitions[pk]; !exists {
			partKeys = append(partKeys, pk)
		}
		partitions[pk] = append(partitions[pk], ev)
	}
	sort.Ints(partKeys)

	// Step 7: Score and order each partition according to the effective strategy.
	ordered := make([]*evaluatedCandidate, 0, len(eligible))
	for pIdx, pk := range partKeys {
		group := partitions[pk]
		isPrimary := pIdx == 0 && stickyWinner == nil
		if pk == 0 {
			// Sticky boosted candidate: evaluate utilities across eligible set for trace visibility.
			if strategy != domain.StrategyManual {
				scoreAutoGroup(eligible, strategy, seed, groupID)
			}
			for _, ev := range group {
				ev.winProb = 1.0
			}
			ordered = append(ordered, group...)
			continue
		}

		// Preserve soonest-recovery ordering when operating under LastResort.
		if len(group) > 0 && group[0].lastResort {
			if strategy != domain.StrategyManual {
				scoreAutoGroup(group, strategy, seed, groupID)
			}
			sort.SliceStable(group, func(i, j int) bool {
				ti := recoveryDeadline(group[i].health, now)
				tj := recoveryDeadline(group[j].health, now)
				if !ti.Equal(tj) {
					return ti.Before(tj)
				}
				return candidateSortID(group[i].cand) < candidateSortID(group[j].cand)
			})
			for i, ev := range group {
				if isPrimary && i == 0 {
					ev.winProb = 1.0
				} else {
					ev.winProb = 0
				}
			}
			ordered = append(ordered, group...)
			continue
		}

		if strategy == domain.StrategyManual {
			orderManualGroup(group, seed, groupID, isPrimary)
		} else {
			orderAutoGroup(group, strategy, seed, groupID, isPrimary)
		}
		ordered = append(ordered, group...)
	}

	// Step 8: Build PlanResult.Ordered and PlanResult.Traces.
	result.Ordered = make([]domain.Candidate, len(ordered))
	result.Traces = make([]domain.CandidateScoreTrace, 0, len(evals))

	for rankIdx, ev := range ordered {
		result.Ordered[rankIdx] = ev.cand
		reason := ev.routeReason
		if reason == "" {
			if ev.load.Spilled {
				reason = "spilled_fallback"
			} else if !ev.cand.IsPassthrough {
				reason = "cross_protocol_fallback"
			} else {
				reason = string(strategy)
			}
		}
		result.Traces = append(result.Traces, buildTrace(ev, rankIdx+1, reason))
	}

	for _, ev := range evals {
		if !ev.excluded {
			continue
		}
		result.Traces = append(result.Traces, buildTrace(ev, 0, ev.excludeWhy))
	}

	return result
}

func partitionIndex(ev *evaluatedCandidate) int {
	if ev.stickyBoost {
		return 0
	}
	if ev.load.Spilled {
		if ev.cand.IsPassthrough {
			return 5
		}
		return 6
	}
	healthyOrWarm := ev.health.Tier == domain.TierHealthy || ev.health.Tier == domain.TierWarm
	if healthyOrWarm {
		if ev.cand.IsPassthrough {
			return 1
		}
		return 2
	}
	if ev.cand.IsPassthrough {
		return 3
	}
	return 4
}

// scoreAutoGroup populates UtilityMean and UtilityVar for every candidate in
// group (used for observability when a sticky winner overrides the ranking).
func scoreAutoGroup(group []*evaluatedCandidate, strategy domain.RoutingStrategy, seed, groupID string) {
	if len(group) == 0 {
		return
	}
	weights, ok := strategyROCWeights[strategy]
	if !ok {
		weights = strategyROCWeights[domain.StrategyAutoCost]
	}
	computeAutoUtilities(group, weights)
	_ = seed
	_ = groupID
}

func orderAutoGroup(group []*evaluatedCandidate, strategy domain.RoutingStrategy, seed, groupID string, isPrimary bool) {
	n := len(group)
	if n == 0 {
		return
	}
	weights, ok := strategyROCWeights[strategy]
	if !ok {
		weights = strategyROCWeights[domain.StrategyAutoCost]
	}

	computeAutoUtilities(group, weights)

	means := make([]float64, n)
	vars := make([]float64, n)
	var lambdaPool float64
	seenKeys := make(map[string]struct{}, n)
	for i, ev := range group {
		means[i] = ev.utilityMean
		vars[i] = ev.utilityVar
		if ev.cand.Key != nil {
			if _, seen := seenKeys[ev.cand.Key.ID]; !seen {
				seenKeys[ev.cand.Key.ID] = struct{}{}
				lambdaPool += ev.est.RatePerHour
			}
		}
	}

	probs, err := BestProbabilities(means, vars)
	if err != nil || len(probs) != n {
		probs = make([]float64, n)
		for i := range probs {
			probs[i] = 1.0 / float64(n)
		}
	}

	// Mix effective-sample exploration floor once pool has observed arrival rate.
	if n > 1 && lambdaPool > 0 {
		probs, _ = ApplyExplorationFloor(probs, lambdaPool)
	}

	// Deterministic Plackett-Luce exponential race: k_i = -ln(u_i) / p_i.
	for i, ev := range group {
		if isPrimary {
			ev.winProb = probs[i]
		} else {
			ev.winProb = 0
		}
		p := probs[i]
		if p < 1e-12 {
			p = 1e-12
		}
		u := requestUniform("auto", seed, groupID, candidateSortID(ev.cand))
		ev.raceKey = -math.Log(u) / p
	}

	// INV-STRAT-01: Static priority and weight are strictly ignored in auto modes.
	sort.SliceStable(group, func(i, j int) bool {
		if group[i].raceKey != group[j].raceKey {
			return group[i].raceKey < group[j].raceKey
		}
		return candidateSortID(group[i].cand) < candidateSortID(group[j].cand)
	})
}

func computeAutoUtilities(group []*evaluatedCandidate, weights [4]float64) {
	n := len(group)
	if n == 0 {
		return
	}

	// Compute dynamic money criterion scale from candidate set log-price dispersion.
	moneyScale := PriorScaleMoney
	if n >= 2 {
		logPrices := make([]float64, 0, n)
		var meanLP float64
		for _, ev := range group {
			if ev.effPrice > 0 {
				lp := math.Log(ev.effPrice)
				logPrices = append(logPrices, lp)
				meanLP += lp
			}
		}
		if len(logPrices) >= 2 {
			meanLP /= float64(len(logPrices))
			var ss float64
			for _, lp := range logPrices {
				d := lp - meanLP
				ss += d * d
			}
			df := float64(len(logPrices) - 1)
			varMoney := (PriorScaleMoney*PriorScaleMoney + ss) / (1.0 + df)
			if varMoney > 1e-4 {
				moneyScale = math.Sqrt(varMoney)
			}
		}
	}

	// Prepare price-sorted indices for 3-hop failure fallback expected cost.
	priceOrder := make([]int, n)
	for i := range priceOrder {
		priceOrder[i] = i
	}
	sort.Slice(priceOrder, func(a, b int) bool {
		ia, ib := priceOrder[a], priceOrder[b]
		if group[ia].effPrice != group[ib].effPrice {
			return group[ia].effPrice < group[ib].effPrice
		}
		return ia < ib
	})

	for i, ev := range group {
		sc := ev.scales
		sc[3] = moneyScale
		for c := 0; c < 4; c++ {
			if sc[c] < 1e-4 {
				sc[c] = defaultCriterionScales[c]
			}
		}

		alpha0 := weights[0] / sc[0] // reliability
		alpha1 := weights[1] / sc[1] // time
		alpha2 := weights[2] / sc[2] // cache
		alpha3 := weights[3] / sc[3] // money

		p := ev.est.FailRate()
		tTTFT, tGen, tSucc, tRest, tExp := timeParts(ev.est, ev.pool, ev.load.Slowdown)

		// 3-hop failure fallback expected cost: (1 - p_i) P_i + p_i P_rest.
		pEff := ev.effPrice
		if pEff <= 1e-9 {
			pEff = 1.0
		}
		pRest := threeHopFallbackPrice(group, priceOrder, i)
		pExp := (1.0-p)*pEff + p*pRest
		if pExp <= 1e-9 {
			pExp = 1e-9
		}

		critRel := math.Log(p / (1.0 - p))
		critTime := math.Log(tExp)
		critCache := -ev.effCache
		critMoney := math.Log(pExp)

		uMean := -(alpha0*critRel + alpha1*critTime + alpha2*critCache + alpha3*critMoney)

		// First-order Delta method utility variance preserving cross-criterion
		// covariance through failure probability p.
		dUdp := -alpha0/(p*(1.0-p)) -
			alpha1*(ev.est.Waste+tRest-tSucc)/tExp -
			alpha3*(pRest-pEff)/pExp
		dUdT := -alpha1 * ((1.0 - p) * tTTFT) / tExp
		dUdR := alpha1 * ((1.0 - p) * tGen) / tExp
		dUdLogP := -alpha3 * ((1.0 - p) * pEff) / pExp

		sigmaPrice := priceSigmaUncached
		if ev.est.HasCache {
			sigmaPrice = priceSigmaCached
		}
		vCache := sc[2] * sc[2]
		if ev.est.HasCache {
			vCache = 0
		}

		uVar := dUdp*dUdp*ev.est.FailVar() +
			dUdT*dUdT*ev.est.TTFTMuVar +
			dUdR*dUdR*ev.est.TPSMuVar +
			dUdLogP*dUdLogP*sigmaPrice*sigmaPrice +
			alpha2*alpha2*vCache

		if uVar < 0 || math.IsNaN(uVar) || math.IsInf(uVar, 0) {
			uVar = 0
		}

		ev.utilityMean = uMean
		ev.utilityVar = uVar
	}
}

func threeHopFallbackPrice(group []*evaluatedCandidate, priceOrder []int, selfIdx int) float64 {
	var backups []int
	for _, idx := range priceOrder {
		if idx == selfIdx {
			continue
		}
		backups = append(backups, idx)
		if len(backups) == 2 {
			break
		}
	}
	if len(backups) == 0 {
		return group[selfIdx].effPrice
	}
	if len(backups) == 1 {
		return group[backups[0]].effPrice
	}
	b1 := group[backups[0]]
	b2 := group[backups[1]]
	p1 := b1.est.FailRate()
	return (1.0-p1)*b1.effPrice + p1*b2.effPrice
}

func orderManualGroup(group []*evaluatedCandidate, seed, groupID string, isPrimary bool) {
	if len(group) == 0 {
		return
	}

	// Group by Priority descending.
	tierMap := make(map[int][]*evaluatedCandidate)
	var priorities []int
	for _, ev := range group {
		pr := ev.cand.Priority
		if _, ok := tierMap[pr]; !ok {
			priorities = append(priorities, pr)
		}
		tierMap[pr] = append(tierMap[pr], ev)
	}
	sort.Slice(priorities, func(i, j int) bool { return priorities[i] > priorities[j] })

	pos := 0
	for tierIdx, pr := range priorities {
		tier := tierMap[pr]
		var totalScore float64
		for _, ev := range tier {
			w := float64(ev.cand.Weight)
			if w <= 0 {
				w = 1.0
			}
			mHealth := manualHealthMultiplier(ev.health)
			quota := SoftQuotaFactor(ev.load.Active, ev.load.Limit)
			rateDiv := ev.rateSlowdown
			if rateDiv < 1.0 {
				rateDiv = 1.0
			}
			ev.manualScore = (w * mHealth * quota) / rateDiv
			if ev.manualScore < 1e-9 {
				ev.manualScore = 1e-9
			}
			totalScore += ev.manualScore
		}

		for _, ev := range tier {
			if isPrimary && tierIdx == 0 && totalScore > 0 {
				ev.winProb = ev.manualScore / totalScore
			} else {
				ev.winProb = 0
			}
			ev.utilityMean = ev.manualScore
			ev.utilityVar = 0
			u := requestUniform("manual", seed, groupID, candidateSortID(ev.cand))
			ev.raceKey = -math.Log(u) / ev.manualScore
		}

		sort.SliceStable(tier, func(i, j int) bool {
			if tier[i].raceKey != tier[j].raceKey {
				return tier[i].raceKey < tier[j].raceKey
			}
			return candidateSortID(tier[i].cand) < candidateSortID(tier[j].cand)
		})

		for _, ev := range tier {
			group[pos] = ev
			pos++
		}
	}
}

func manualHealthMultiplier(hv domain.HealthView) float64 {
	switch hv.Tier {
	case domain.TierHealthy:
		return 1.0
	case domain.TierWarm:
		return 0.65
	case domain.TierRisky:
		return 0.25
	case domain.TierBanned:
		return 0.05
	default:
		if hv.Score > 0 {
			m := hv.Score / 100.0
			if m > 1.0 {
				return 1.0
			}
			if m < 0.05 {
				return 0.05
			}
			return m
		}
		return 1.0
	}
}

func computeEffectiveCacheRate(ev *evaluatedCandidate, sticky *domain.AffinityMatch, stickyEnabled bool) float64 {
	base := ev.est.CacheMean
	if base < 0 {
		base = 0
	} else if base > 0.98 {
		base = 0.98
	}
	if !stickyEnabled || sticky == nil || sticky.KeyID == "" || sticky.EstRetention < session.StickyMinRetention {
		return base
	}
	if ev.cand.Key != nil && ev.cand.Key.ID == sticky.KeyID {
		warm := base * sticky.EstRetention
		if warm < 0.05 {
			warm = 0.05
		}
		return warm
	}
	// Switching away from a warm incumbent drops this turn's cache hit rate to cold baseline.
	vendor := session.NormalizeVendor(ev.cand.Price.Vendor)
	if vendor == "default" && ev.cand.Upstream != nil {
		vendor = session.VendorFromProtocol(ev.cand.Upstream.Protocol)
	}
	switch vendor {
	case "openai":
		return math.Min(base, 0.16)
	case "anthropic", "gemini":
		return math.Min(base, 0.005)
	default:
		return math.Min(base, 0.05)
	}
}

func computeEffectivePricePerM(cand domain.Candidate, mult, cacheHitRate float64) float64 {
	pIn := cand.Price.InputPerMillion
	pOut := cand.Price.OutputPerMillion
	if pIn <= 0 {
		pIn = 3.0
	}
	if pOut <= 0 {
		pOut = 15.0
	}
	readRatio := cand.Price.CacheReadRatio
	if readRatio <= 0 || readRatio > 1.0 {
		vendor := session.NormalizeVendor(cand.Price.Vendor)
		if vendor == "default" && cand.Upstream != nil {
			vendor = session.VendorFromProtocol(cand.Upstream.Protocol)
		}
		switch vendor {
		case "anthropic":
			readRatio = 0.10
		case "openai":
			readRatio = 0.50
		case "gemini":
			readRatio = 0.25
		default:
			readRatio = 0.25
		}
	}

	if cacheHitRate < 0 {
		cacheHitRate = 0
	} else if cacheHitRate > 1 {
		cacheHitRate = 1
	}

	pInEff := (1.0-cacheHitRate)*pIn + cacheHitRate*(pIn*readRatio)
	blended := (100.0*pInEff + pOut) / 101.0
	return blended * mult
}

func effectiveMultiplier(m float64) float64 {
	if m <= 0 || math.IsNaN(m) || math.IsInf(m, 0) {
		return 1.0
	}
	return m
}

func findUnsupportedCapability(required []domain.Capability, up *domain.Upstream, key *domain.UpstreamKey) (domain.Capability, bool) {
	if len(required) == 0 {
		return "", false
	}
	for _, reqCap := range required {
		normReq := strings.TrimSpace(string(reqCap))
		if normReq == "" {
			continue
		}
		if up != nil {
			for _, dis := range up.DisabledCapabilities {
				if strings.EqualFold(strings.TrimSpace(string(dis)), normReq) {
					return reqCap, true
				}
			}
		}
		if key != nil {
			for _, dis := range key.DisabledCapabilities {
				if strings.EqualFold(strings.TrimSpace(string(dis)), normReq) {
					return reqCap, true
				}
			}
		}
	}
	return "", false
}

// ratePreSaturationSlowdown returns a smooth slowdown multiplier > 1.0 when a
// key's 60-second RPM or TPM utilization ratio exceeds 80%:
//
//	1.0 / max(0.15, 1.0 - 0.9*(ratio-0.80)/0.20)
func ratePreSaturationSlowdown(ratio float64) float64 {
	if ratio <= 0.80 || math.IsNaN(ratio) {
		return 1.0
	}
	denom := 1.0 - 0.9*(ratio-0.80)/0.20
	if denom < 0.15 {
		denom = 0.15
	}
	return 1.0 / denom
}

func candidateSortID(c domain.Candidate) string {
	keyID := ""
	if c.Key != nil {
		keyID = c.Key.ID
	}
	upID := ""
	if c.Upstream != nil {
		upID = c.Upstream.ID
	}
	return upID + "|" + keyID + "|" + c.UpstreamModel
}

func recoveryDeadline(hv domain.HealthView, now time.Time) time.Time {
	var t time.Time
	if !hv.CooldownUntil.IsZero() {
		t = hv.CooldownUntil
	} else if hv.CooldownRemainingSec > 0 {
		t = now.Add(time.Duration(hv.CooldownRemainingSec) * time.Second)
	}
	if !hv.OutlierUntil.IsZero() && (t.IsZero() || hv.OutlierUntil.After(t)) {
		t = hv.OutlierUntil
	}
	if t.IsZero() {
		return now
	}
	return t
}

// requestUniform maps (domainTag, seed, groupID, candidateID) via SHA-256 to a
// deterministic uniform float64 in [2^-53, 1 - 2^-53] for exponential racing.
func requestUniform(tag, seed, groupID, candID string) float64 {
	h := sha256.New()
	h.Write([]byte(tag))
	h.Write([]byte{0})
	h.Write([]byte(seed))
	h.Write([]byte{0})
	h.Write([]byte(groupID))
	h.Write([]byte{0})
	h.Write([]byte(candID))
	var sum [32]byte
	h.Sum(sum[:0])

	// Take top 53 bits for exact IEEE-754 float64 uniform mantissa.
	bits := binary.BigEndian.Uint64(sum[:8]) >> 11
	u := float64(bits) / float64(uint64(1)<<53)
	const eps = 1.0 / float64(uint64(1)<<53)
	if u < eps {
		u = eps
	}
	if u > 1.0-eps {
		u = 1.0 - eps
	}
	return u
}

func buildTrace(ev *evaluatedCandidate, rank int, reason string) domain.CandidateScoreTrace {
	tr := domain.CandidateScoreTrace{
		Rank:                    rank,
		UpstreamModel:           ev.cand.UpstreamModel,
		IsPassthrough:           ev.cand.IsPassthrough,
		Excluded:                ev.excluded,
		ExcludeReason:           ev.excludeWhy,
		Spilled:                 ev.load.Spilled,
		StickyBoosted:           ev.stickyBoost,
		HealthScore:             ev.health.Score,
		Tier:                    ev.health.Tier,
		ActiveInflight:          ev.load.Active,
		EffectiveLimit:          ev.health.EffectiveLimit,
		SlowdownFactor:          ev.load.Slowdown,
		EffectiveCostMultiplier: ev.effMult,
		EstEffectivePricePerM:   ev.effPrice,
		EstFailureRate:          ev.est.FailRate(),
		EstTTFTMs:               ev.est.MedianTTFT() * 1000.0,
		EstTPS:                  ev.est.MedianTPS(),
		UtilityMean:             ev.utilityMean,
		UtilityStd:              math.Sqrt(math.Max(0, ev.utilityVar)),
		WinProbability:          ev.winProb,
		Priority:                ev.cand.Priority,
		Weight:                  ev.cand.Weight,
		RouteReason:             reason,
	}
	if ev.cand.Upstream != nil {
		tr.UpstreamID = ev.cand.Upstream.ID
		tr.UpstreamName = ev.cand.Upstream.Name
		tr.UpstreamProtocol = ev.cand.Upstream.Protocol
	}
	if ev.cand.Key != nil {
		tr.KeyID = ev.cand.Key.ID
		tr.KeyName = ev.cand.Key.Name
	}
	return tr
}

// Checkpoint persistence (Zstd-compressed JSON).

type persistedState struct {
	Version int                   `json:"v"`
	SavedAt time.Time             `json:"saved_at"`
	Cells   []persistedCellRecord `json:"cells"`
}

type persistedCellRecord struct {
	Key  CellKey     `json:"key"`
	Cell DecayedCell `json:"cell"`
}

// SnapshotBytes serializes all active decayed cells into Zstd-compressed JSON
// for warm-state checkpointing across restarts.
func (s *Scheduler) SnapshotBytes() ([]byte, error) {
	s.mu.RLock()
	records := make([]persistedCellRecord, 0, len(s.cells))
	for ck, c := range s.cells {
		if c == nil || c.Prunable() {
			continue
		}
		records = append(records, persistedCellRecord{
			Key:  ck,
			Cell: *c,
		})
	}
	s.mu.RUnlock()

	raw, err := json.Marshal(persistedState{
		Version: 1,
		SavedAt: time.Now().UTC(),
		Cells:   records,
	})
	if err != nil {
		return nil, fmt.Errorf("scheduler: marshal checkpoint: %w", err)
	}

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		return nil, fmt.Errorf("scheduler: init zstd encoder: %w", err)
	}
	defer enc.Close()

	return enc.EncodeAll(raw, make([]byte, 0, len(raw)/2)), nil
}

// RestoreBytes loads a Zstd-compressed JSON checkpoint produced by
// SnapshotBytes and immediately rebuilds the live Bayesian snapshot.
func (s *Scheduler) RestoreBytes(data []byte) error {
	if len(data) == 0 {
		return nil
	}

	dec, err := zstd.NewReader(nil)
	if err != nil {
		return fmt.Errorf("scheduler: init zstd decoder: %w", err)
	}
	defer dec.Close()

	raw, err := dec.DecodeAll(data, nil)
	if err != nil {
		return fmt.Errorf("scheduler: zstd decode checkpoint: %w", err)
	}

	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("scheduler: unmarshal checkpoint: %w", err)
	}
	if st.Version != 0 && st.Version != 1 {
		return errors.New("scheduler: unsupported checkpoint version")
	}

	restored := make(map[CellKey]*DecayedCell, len(st.Cells))
	for _, rec := range st.Cells {
		cp := rec.Cell
		if cp.Prunable() {
			continue
		}
		restored[rec.Key] = &cp
	}

	builtAt := st.SavedAt
	if builtAt.IsZero() {
		builtAt = time.Now().UTC()
	}
	newSnap := BuildSnapshot(restored, builtAt)

	s.mu.Lock()
	s.cells = restored
	s.currentOverlay = make(map[CellKey]Moments)
	s.inflightOverlay = nil
	s.currentPoolOverlay = make(map[PoolKey]Moments)
	s.inflightPool = nil
	s.dirtyCount = 0
	s.rebuilding = false
	s.lastBuildAt = builtAt
	s.snap.Store(newSnap)
	s.mu.Unlock()

	return nil
}

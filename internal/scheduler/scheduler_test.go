package scheduler

import (
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/inflight"
	"github.com/yreidev/vernier/internal/session"
)

// stubHealth is a controllable mock of domain.HealthProvider for deterministic scheduler tests.
type stubHealth struct {
	mu       sync.RWMutex
	views    map[string]domain.HealthView
	released map[string]bool
}

func newStubHealth() *stubHealth {
	return &stubHealth{
		views:    make(map[string]domain.HealthView),
		released: make(map[string]bool),
	}
}

func (h *stubHealth) set(keyID string, v domain.HealthView) {
	h.mu.Lock()
	h.views[keyID] = v
	h.mu.Unlock()
}

func (h *stubHealth) setReleased(keyID string, rel bool) {
	h.mu.Lock()
	h.released[keyID] = rel
	h.mu.Unlock()
}

func (h *stubHealth) Evaluate(keyID, _ string, maxConc int, _ time.Time) domain.HealthView {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if v, ok := h.views[keyID]; ok {
		return v
	}
	return domain.HealthView{
		Score:          100,
		Tier:           domain.TierHealthy,
		EffectiveLimit: maxConc,
	}
}

func (h *stubHealth) RecordSuccess(string, string, float64, time.Time) {}
func (h *stubHealth) RecordFailure(string, string, domain.ErrorClass, int, time.Duration, time.Time) {
}
func (h *stubHealth) RecordProbeResult(string, string, bool, float64, time.Time) {}
func (h *stubHealth) ResetKey(string)                                            {}
func (h *stubHealth) SnapshotBytes() ([]byte, error)                             { return nil, nil }
func (h *stubHealth) RestoreBytes([]byte) error                                  { return nil }
func (h *stubHealth) ApplyOutlierCap(_ []domain.Candidate, _ int, _ time.Time) map[string]bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]bool, len(h.released))
	for k, v := range h.released {
		if v {
			out[k] = true
		}
	}
	return out
}

func makeCandidate(id string, proto domain.Protocol, passthrough bool, priority, weight int, mult float64, maxConc int) domain.Candidate {
	return domain.Candidate{
		GroupID: "grp-1",
		Upstream: &domain.Upstream{
			ID:       "up-" + id,
			Name:     "Upstream " + id,
			Protocol: proto,
		},
		Key: &domain.UpstreamKey{
			ID:             id,
			UpstreamID:     "up-" + id,
			Name:           "Key " + id,
			MaxConcurrency: maxConc,
			Enabled:        true,
		},
		UpstreamModel:  "claude-sonnet-4",
		IsPassthrough:  passthrough,
		Priority:       priority,
		Weight:         weight,
		CostMultiplier: mult,
		Price: domain.ModelPrice{
			ModelPattern:     "claude-sonnet-4*",
			Vendor:           "anthropic",
			InputPerMillion:  3.0,
			OutputPerMillion: 15.0,
			CacheReadRatio:   0.1,
			CacheWriteRatio:  1.25,
		},
	}
}

func findTrace(traces []domain.CandidateScoreTrace, keyID string) (domain.CandidateScoreTrace, bool) {
	for _, tr := range traces {
		if tr.KeyID == keyID {
			return tr, true
		}
	}
	return domain.CandidateScoreTrace{}, false
}

func TestINV_DECAY_01_AdaptiveTimeConstants(t *testing.T) {
	// Verify calibrated constants.
	if CFail != 4.006 || CTTFT != 2.471 || CTPS != 2.945 || TauRate != 14421.6 {
		t.Fatalf("unexpected decay constants: cF=%v cT=%v cR=%v tauRate=%v", CFail, CTTFT, CTPS, TauRate)
	}

	// Verify tau_m(lambda) is in (0, 86400] and strictly non-increasing with lambda.
	lambdas := []float64{0, 1e-6, 0.01, 0.1, 1.0, ExplorationFloorConst, 10.0, 100.0, 1000.0, 100000.0}
	for _, cm := range []float64{CFail, CTTFT, CTPS} {
		prev := math.Inf(1)
		for _, lam := range lambdas {
			tau := AdaptiveTau(cm, lam)
			if tau <= 0 || tau > MaxTau {
				t.Fatalf("AdaptiveTau(%v, %v) = %v out of (0, 86400]", cm, lam, tau)
			}
			if tau > prev+1e-12 {
				t.Fatalf("AdaptiveTau not non-increasing: cm=%v lam=%v tau=%v > prev=%v", cm, lam, tau, prev)
			}
			prev = tau
		}
	}

	// Verify steady-state n_eff = lambda * (tauF/3600) == 3.0 at ExplorationFloorConst = 9/4.006.
	tauAtFloor := AdaptiveTau(CFail, ExplorationFloorConst)
	nEff := ExplorationFloorConst * (tauAtFloor / 3600.0)
	if math.Abs(nEff-3.0) > 1e-9 {
		t.Fatalf("steady-state n_eff at floor lambda = %.12f, want 3.0", nEff)
	}

	// Verify unbiased cold-start ExposureHours converges smoothly toward 4.006h.
	var cell DecayedCell
	m := MomentsOf(domain.Observation{
		UpstreamKeyID: "k1",
		Model:         "claude-sonnet-4",
		Operation:     "messages",
		Success:       true,
		TTFTSeconds:   2.0,
		GenSeconds:    2.0,
		OutputTokens:  60,
	})
	for i := 0; i < 2000; i++ {
		cell.Fold(m, 30*time.Second)
	}
	if cell.ExposureHours < 3.9 || cell.ExposureHours > RateExposureLimit+1e-6 {
		t.Fatalf("ExposureHours after 2000x30s = %v, expected near %v", cell.ExposureHours, RateExposureLimit)
	}
	// Rate is 120 req/h -> lambda should be ~120 req/h.
	lam := cell.LambdaAttempts()
	if math.Abs(lam-120.0) > 5.0 {
		t.Fatalf("unbiased rate estimate = %v req/h, expected ~120", lam)
	}
	// After 30 days of silence, cell becomes prunable.
	cell.Fold(Moments{}, 30*24*time.Hour)
	if !cell.Prunable() {
		t.Fatalf("expected cell to be prunable after 30 days without traffic")
	}
}

func TestINV_DECAY_02_OverlayImmediateVisibilityAndConcurrentReads(t *testing.T) {
	now := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)
	sched := New(nil, nil, nil)
	grp := &domain.RouteGroup{
		ID:              "g1",
		RoutingStrategy: domain.StrategyAutoSuccess,
		StickyEnabled:   false,
	}
	cands := []domain.Candidate{
		makeCandidate("k1", domain.ProtocolAnthropic, true, 100, 100, 1.0, 10),
		makeCandidate("k2", domain.ProtocolAnthropic, true, 100, 100, 1.0, 10),
	}

	before := sched.Plan(domain.PlanRequest{
		Group:           grp,
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "messages",
		Candidates:      cands,
		Seed:            "seed-overlay",
		Now:             now,
	})
	tr1Before, _ := findTrace(before.Traces, "k1")
	tr2Before, _ := findTrace(before.Traces, "k2")
	if math.Abs(tr1Before.EstFailureRate-tr2Before.EstFailureRate) > 1e-9 {
		t.Fatalf("cold candidates should start equal: k1=%v k2=%v", tr1Before.EstFailureRate, tr2Before.EstFailureRate)
	}

	// Record a single failure on k1 (below rebuildEvery=32 so it lives strictly in Overlay).
	sched.Record(domain.Observation{
		UpstreamKeyID: "k1",
		Model:         "claude-sonnet-4",
		Operation:     "messages",
		Success:       false,
		WasteSeconds:  12.0,
		At:            now,
	})

	// Immediate next Plan() must see the failure with zero delay.
	after := sched.Plan(domain.PlanRequest{
		Group:           grp,
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "messages",
		Candidates:      cands,
		Seed:            "seed-overlay",
		Now:             now,
	})
	tr1After, _ := findTrace(after.Traces, "k1")
	tr2After, _ := findTrace(after.Traces, "k2")
	if tr1After.EstFailureRate <= tr1Before.EstFailureRate {
		t.Fatalf("overlay failure not immediately visible: before=%v after=%v", tr1Before.EstFailureRate, tr1After.EstFailureRate)
	}
	if tr1After.WinProbability >= tr2After.WinProbability {
		t.Fatalf("expected k1 winProb (%v) < k2 winProb (%v) immediately after failure", tr1After.WinProbability, tr2After.WinProbability)
	}

	// Concurrent Plan() readers + Record() writers + ForceRebuild() race stress test.
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				if id%2 == 0 {
					sched.Record(domain.Observation{
						UpstreamKeyID: fmt.Sprintf("k%d", (i%2)+1),
						Model:         "claude-sonnet-4",
						Operation:     "messages",
						Success:       i%5 != 0,
						TTFTSeconds:   1.5 + float64(i%3)*0.5,
						GenSeconds:    2.0,
						OutputTokens:  80,
						WasteSeconds:  5.0,
						At:            now.Add(time.Duration(i) * time.Second),
					})
				} else {
					res := sched.Plan(domain.PlanRequest{
						Group:           grp,
						InboundProtocol: domain.ProtocolAnthropic,
						RequestedModel:  "claude-sonnet-4",
						Operation:       "messages",
						Candidates:      cands,
						Seed:            fmt.Sprintf("race-%d-%d", id, i),
						Now:             now.Add(time.Duration(i) * time.Second),
					})
					if len(res.Ordered) != 2 {
						t.Errorf("unexpected ordered count %d", len(res.Ordered))
					}
				}
			}
		}(w)
	}
	wg.Wait()
}

func TestINV_BAYES_01_DerSimonianLairdTau2(t *testing.T) {
	const prior = 0.25

	// k <= 1 falls back to priorTau2 with df = 0.
	if t2, df := DLTau2([]float64{1.0}, []float64{0.1}, prior); t2 != prior || df != 0 {
		t.Fatalf("k=1: got (%v, %v), want (%v, 0)", t2, df, prior)
	}
	if t2, df := DLTau2(nil, nil, prior); t2 != prior || df != 0 {
		t.Fatalf("k=0: got (%v, %v), want (%v, 0)", t2, df, prior)
	}

	// Identical means (Q = 0 < k-1) truncates tau2 to 0 with df = k-1.
	if t2, df := DLTau2([]float64{2.0, 2.0, 2.0}, []float64{0.1, 0.2, 0.3}, prior); t2 != 0 || df != 2 {
		t.Fatalf("homogeneous: got (%v, %v), want (0, 2)", t2, df)
	}

	// Exact analytical verification for heterogeneous observations.
	ys := []float64{1.0, 2.0, 4.0}
	vs := []float64{0.2, 0.25, 0.5}
	w0, w1, w2 := 5.0, 4.0, 2.0
	sumW := w0 + w1 + w2
	sumW2 := w0*w0 + w1*w1 + w2*w2
	yBar := (w0*1.0 + w1*2.0 + w2*4.0) / sumW
	q := w0*(1.0-yBar)*(1.0-yBar) + w1*(2.0-yBar)*(2.0-yBar) + w2*(4.0-yBar)*(4.0-yBar)
	wantTau2 := (q - 2.0) / (sumW - sumW2/sumW)

	gotTau2, gotDF := DLTau2(ys, vs, prior)
	if math.Abs(gotTau2-wantTau2) > 1e-12 || gotDF != 2.0 {
		t.Fatalf("heterogeneous: got (%v, %v), want (%v, 2)", gotTau2, gotDF, wantTau2)
	}
}

func TestINV_BAYES_02_ColdPoolAndMonotonicShrinkage(t *testing.T) {
	// 1. Verify exact ColdPool empirical priors.
	cp := ColdPool()
	if math.Abs(cp.Pool.FailRate()-0.0714) > 1e-9 {
		t.Fatalf("ColdPool p0 = %v, want 0.0714", cp.Pool.FailRate())
	}
	if math.Abs(cp.Pool.Waste-15.6) > 1e-9 {
		t.Fatalf("ColdPool W0 = %v, want 15.6", cp.Pool.Waste)
	}
	if math.Abs(cp.Pool.MedianTTFT()-4.98) > 1e-9 {
		t.Fatalf("ColdPool TTFT0 = %v, want 4.98", cp.Pool.MedianTTFT())
	}
	if math.Abs(cp.Pool.MedianTPS()-28.5) > 1e-9 {
		t.Fatalf("ColdPool TPS0 = %v, want 28.5", cp.Pool.MedianTPS())
	}
	if math.Abs(cp.CacheMean-0.7413) > 1e-9 {
		t.Fatalf("ColdPool Cache0 = %v, want 0.7413", cp.CacheMean)
	}

	// 2. Verify n=0 returns exact pool prior, and increasing n monotonically
	// shrinks mean toward observed y while strictly decreasing posterior variance.
	muPool := math.Log(3.5)
	tau2 := 0.1442
	withinVar := 0.2211
	yObs := math.Log(12.0) // extreme slow observation

	m0, v0 := ShrinkNormal(yObs, math.Inf(1), muPool, tau2)
	if m0 != muPool || v0 != tau2 {
		t.Fatalf("n=0 shrinkage = (%v, %v), want (%v, %v)", m0, v0, muPool, tau2)
	}

	prevMean := m0
	prevVar := v0
	for _, n := range []float64{1, 2, 5, 10, 50, 200, 1000} {
		m, v := ShrinkNormal(yObs, withinVar/n, muPool, tau2)
		if !(m > prevMean && m < yObs) {
			t.Fatalf("n=%v: expected strict monotonic convergence toward yObs (%v): prev=%v cur=%v", n, yObs, prevMean, m)
		}
		if !(v < prevVar && v > 0) {
			t.Fatalf("n=%v: expected strict monotonic variance decrease: prev=%v cur=%v", n, prevVar, v)
		}
		prevMean = m
		prevVar = v
	}

	// 3. Verify hierarchical BuildSnapshot cold-start new key inherits pool mean.
	now := time.Date(2026, 12, 2, 16, 0, 0, 0, time.UTC)
	cells := map[CellKey]*DecayedCell{
		{KeyID: "k-warm", Model: "claude-sonnet-4", Operation: "messages"}: {
			Moments: Moments{
				Attempts: 40,
				Failures: 1,
				TTFTN:    39,
				TTFTSum:  39 * math.Log(2.0),
				TTFTSq:   39 * math.Log(2.0) * math.Log(2.0),
				TPSN:     39,
				TPSSum:   39 * math.Log(60.0),
				TPSSq:    39 * math.Log(60.0) * math.Log(60.0),
			},
			LastFoldAt: now,
		},
	}
	snap := BuildSnapshot(cells, now)
	newKeyEst, poolEst, src := snap.Lookup("k-unseen", "claude-sonnet-4", "messages")
	if src != "new_key" {
		t.Fatalf("unseen key lookup source = %q, want new_key", src)
	}
	if math.Abs(newKeyEst.TTFTMu-poolEst.Pool.TTFTMu) > 1e-12 {
		t.Fatalf("unseen key TTFTMu (%v) != pool TTFTMu (%v)", newKeyEst.TTFTMu, poolEst.Pool.TTFTMu)
	}
	if newKeyEst.TTFTMuVar <= poolEst.Pool.TTFTMuVar {
		t.Fatalf("unseen key should retain higher prior variance (%v) than pool (%v)", newKeyEst.TTFTMuVar, poolEst.Pool.TTFTMuVar)
	}
}

func TestINV_LOAD_01_JeffreysDigammaSlowdown(t *testing.T) {
	// L <= 0 -> Slowdown = 1.0, Spilled = false.
	unbounded := ComputeLoad(50, 0)
	if unbounded.Slowdown != 1.0 || unbounded.Spilled {
		t.Fatalf("unbounded load = %+v, want Slowdown=1.0 Spilled=false", unbounded)
	}
	negLimit := ComputeLoad(5, -1)
	if negLimit.Slowdown != 1.0 || negLimit.Spilled {
		t.Fatalf("negative limit load = %+v, want Slowdown=1.0 Spilled=false", negLimit)
	}

	// L = 10 reference checkpoints: S(0,10) ≈ 1.05, S(9,10) ≈ 10.13, S(10,10) ≈ 74.83.
	const L = 10
	sVals := make([]float64, L+1)
	for a := 0; a <= L; a++ {
		ls := ComputeLoad(a, L)
		sVals[a] = ls.Slowdown
		if ls.Spilled != (a >= L) {
			t.Fatalf("a=%d L=%d: Spilled=%v, want %v", a, L, ls.Spilled, a >= L)
		}
	}
	if math.Abs(sVals[0]-1.0500) > 0.01 {
		t.Fatalf("S(0,10) = %.4f, want ~1.0500", sVals[0])
	}
	if math.Abs(sVals[9]-10.1276) > 0.05 {
		t.Fatalf("S(9,10) = %.4f, want ~10.1276", sVals[9])
	}
	if math.Abs(sVals[10]-74.8333) > 0.1 {
		t.Fatalf("S(10,10) = %.4f, want ~74.8333", sVals[10])
	}

	// Strictly monotonically increasing and strictly convex over a in [0, L].
	for a := 0; a < L; a++ {
		if !(sVals[a+1] > sVals[a]) {
			t.Fatalf("not strictly increasing at a=%d: %v vs %v", a, sVals[a], sVals[a+1])
		}
	}
	for a := 0; a <= L-2; a++ {
		d1 := sVals[a+1] - sVals[a]
		d2 := sVals[a+2] - sVals[a+1]
		if !(d2 > d1) {
			t.Fatalf("not strictly convex at a=%d: d1=%v d2=%v", a, d1, d2)
		}
	}

	// Verify slowdown multiplies directly into T_succ' = T_succ * S.
	cp := ColdPool()
	_, _, tSucc1, _, _ := timeParts(cp.NewKey, cp, 1.0)
	_, _, tSuccS, _, _ := timeParts(cp.NewKey, cp, sVals[5])
	if math.Abs(tSuccS-tSucc1*sVals[5]) > 1e-9 {
		t.Fatalf("T_succ' = %v, want T_succ*S = %v", tSuccS, tSucc1*sVals[5])
	}
}

func TestINV_LOAD_02_SpilledDowngrade(t *testing.T) {
	inf := inflight.NewTracker()
	// Fill k-spilled to its concurrency limit of 2.
	_, rel1 := inf.TryAcquireUpstream("k-spilled", 2)
	_, rel2 := inf.TryAcquireUpstream("k-spilled", 2)
	defer rel1()
	defer rel2()

	sched := New(nil, inf, nil)
	cands := []domain.Candidate{
		// k-spilled is cheaper AND higher priority, yet MUST sort after k-free because Spilled == true.
		makeCandidate("k-spilled", domain.ProtocolAnthropic, true, 500, 500, 0.2, 2),
		makeCandidate("k-free", domain.ProtocolAnthropic, true, 10, 10, 2.0, 10),
	}

	for _, strat := range []domain.RoutingStrategy{
		domain.StrategyAutoCost,
		domain.StrategyAutoSuccess,
		domain.StrategyAutoSpeed,
		domain.StrategyManual,
	} {
		res := sched.Plan(domain.PlanRequest{
			Group:           &domain.RouteGroup{ID: "g1", RoutingStrategy: strat},
			InboundProtocol: domain.ProtocolAnthropic,
			RequestedModel:  "claude-sonnet-4",
			Operation:       "messages",
			Candidates:      cands,
			Seed:            "spill-test",
			Now:             time.Now(),
		})
		if len(res.Ordered) != 2 {
			t.Fatalf("strategy %s: ordered len = %d, want 2", strat, len(res.Ordered))
		}
		if res.Ordered[0].Key.ID != "k-free" || res.Ordered[1].Key.ID != "k-spilled" {
			t.Fatalf("strategy %s: expected [k-free, k-spilled], got [%s, %s]",
				strat, res.Ordered[0].Key.ID, res.Ordered[1].Key.ID)
		}
		trSpilled, _ := findTrace(res.Traces, "k-spilled")
		trFree, _ := findTrace(res.Traces, "k-free")
		if !trSpilled.Spilled || trFree.Spilled {
			t.Fatalf("strategy %s: trace Spilled flags wrong: free=%v spilled=%v", strat, trFree.Spilled, trSpilled.Spilled)
		}
	}
}

func TestINV_BP_01_PhiFastAccuracy(t *testing.T) {
	if PhiFast(-8.5) != 0 || PhiFast(-100) != 0 {
		t.Fatalf("expected PhiFast(<= -8.5) == 0")
	}
	if PhiFast(8.5) != 1 || PhiFast(100) != 1 {
		t.Fatalf("expected PhiFast(>= 8.5) == 1")
	}

	const samples = 200000
	maxErr := 0.0
	worstZ := 0.0
	for i := 0; i <= samples; i++ {
		z := -8.5 + 17.0*float64(i)/float64(samples)
		exact := 0.5 * math.Erfc(-z/math.Sqrt2)
		got := PhiFast(z)
		err := math.Abs(got - exact)
		if err > maxErr {
			maxErr = err
			worstZ = z
		}
	}
	if maxErr >= 1e-9 {
		t.Fatalf("PhiFast max abs error = %.3e at z=%.6f, want < 1e-9", maxErr, worstZ)
	}
}

func TestINV_BP_02_BestProbConservationAndExplorationFloor(t *testing.T) {
	// 1. Three-arm smooth test (exercises trapezoidal quadrature + O(m) prefix/suffix).
	means := []float64{0.50, 0.35, 0.15}
	vars := []float64{0.08 * 0.08, 0.15 * 0.15, 0.45 * 0.45}
	probs, err := BestProbabilities(means, vars)
	if err != nil {
		t.Fatalf("BestProbabilities error: %v", err)
	}
	if math.Abs(probs[0]-0.6380) > 0.002 || math.Abs(probs[1]-0.1513) > 0.002 || math.Abs(probs[2]-0.2107) > 0.002 {
		t.Fatalf("3-arm probs = %v, want ~[0.6380, 0.1513, 0.2107]", probs)
	}
	// Higher-uncertainty arm C (mean 0.15, std 0.45) must get higher exploration prob than mediocre B (mean 0.35, std 0.15).
	if !(probs[2] > probs[1]) {
		t.Fatalf("expected uncertain arm C (%v) > mediocre arm B (%v)", probs[2], probs[1])
	}

	// 2. Mixed point-mass + smooth Gaussian (exercises 10-point Gauss-Legendre branch).
	mixedMeans := []float64{0.50, 0.50, 0.20}
	mixedVars := []float64{0.0, 0.25, 0.16}
	mixedProbs, err := BestProbabilities(mixedMeans, mixedVars)
	if err != nil {
		t.Fatalf("mixed point+smooth error: %v", err)
	}
	sumMixed := mixedProbs[0] + mixedProbs[1] + mixedProbs[2]
	if math.Abs(sumMixed-1.0) > 1e-9 {
		t.Fatalf("mixed probs sum = %.12f, want 1", sumMixed)
	}
	if mixedProbs[0] <= 0 || mixedProbs[1] <= 0 || mixedProbs[2] <= 0 {
		t.Fatalf("expected all mixed probs positive, got %v", mixedProbs)
	}

	// 3. Extreme variance ratio triggering 4096-point collapse guardrail.
	extremeMeans := []float64{0.0, 0.1, 0.2}
	extremeVars := []float64{1e-12, 100.0, 25.0}
	extProbs, err := BestProbabilities(extremeMeans, extremeVars)
	if err != nil {
		t.Fatalf("extreme variance ratio error: %v", err)
	}
	extSum := extProbs[0] + extProbs[1] + extProbs[2]
	if math.Abs(extSum-1.0) > 1e-9 {
		t.Fatalf("extreme probs sum = %.12f, want 1", extSum)
	}

	// 4. Exploration floor mixing conservation & strict positivity across lambdas.
	for _, lam := range []float64{0, 0.5, 5.0, 100.0, 5000.0} {
		mixed, floor := ApplyExplorationFloor(probs, lam)
		wantFloor := math.Min(ExplorationFloorConst/math.Max(lam, MinLambda), 1.0/float64(len(probs)))
		if math.Abs(floor-wantFloor) > 1e-12 {
			t.Fatalf("lam=%v: floor=%v, want %v", lam, floor, wantFloor)
		}
		var sum float64
		for i, p := range mixed {
			if p < floor-1e-12 || p <= 0 {
				t.Fatalf("lam=%v idx=%d: p=%v < floor=%v", lam, i, p, floor)
			}
			sum += p
		}
		if math.Abs(sum-1.0) >= 1e-9 {
			t.Fatalf("lam=%v: |sum - 1| = %.3e >= 1e-9", lam, math.Abs(sum-1.0))
		}
	}
}

func TestINV_STRAT_01_AutoModesIgnoreStaticPriorityAndWeight(t *testing.T) {
	now := time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)
	sched := New(nil, nil, nil)

	// Give keys distinct metrics so utilities & probabilities are non-trivial.
	for i := 0; i < 15; i++ {
		sched.Record(domain.Observation{
			UpstreamKeyID: "kA", Model: "claude-sonnet-4", Operation: "messages",
			Success: true, TTFTSeconds: 1.2, GenSeconds: 2.0, OutputTokens: 100, At: now.Add(time.Duration(i) * time.Second),
		})
		sched.Record(domain.Observation{
			UpstreamKeyID: "kB", Model: "claude-sonnet-4", Operation: "messages",
			Success: i%3 != 0, TTFTSeconds: 4.5, GenSeconds: 3.0, OutputTokens: 60, WasteSeconds: 10.0, At: now.Add(time.Duration(i) * time.Second),
		})
	}

	for _, strat := range []domain.RoutingStrategy{
		domain.StrategyAutoCost,
		domain.StrategyAutoSuccess,
		domain.StrategyAutoSpeed,
	} {
		grp := &domain.RouteGroup{ID: "g1", RoutingStrategy: strat}
		cands1 := []domain.Candidate{
			makeCandidate("kA", domain.ProtocolAnthropic, true, 10, 10, 0.8, 10),
			makeCandidate("kB", domain.ProtocolAnthropic, true, 10, 10, 1.2, 10),
		}
		cands2 := []domain.Candidate{
			makeCandidate("kA", domain.ProtocolAnthropic, true, 1, 1, 0.8, 10),
			makeCandidate("kB", domain.ProtocolAnthropic, true, 9999, 9999, 1.2, 10),
		}

		res1 := sched.Plan(domain.PlanRequest{
			Group: grp, InboundProtocol: domain.ProtocolAnthropic, RequestedModel: "claude-sonnet-4",
			Operation: "messages", Candidates: cands1, Seed: "fixed-seed", Now: now,
		})
		res2 := sched.Plan(domain.PlanRequest{
			Group: grp, InboundProtocol: domain.ProtocolAnthropic, RequestedModel: "claude-sonnet-4",
			Operation: "messages", Candidates: cands2, Seed: "fixed-seed", Now: now,
		})

		for _, kid := range []string{"kA", "kB"} {
			t1, _ := findTrace(res1.Traces, kid)
			t2, _ := findTrace(res2.Traces, kid)
			if t1.UtilityMean != t2.UtilityMean || t1.UtilityStd != t2.UtilityStd || t1.WinProbability != t2.WinProbability {
				t.Fatalf("strategy %s violated INV-STRAT-01 for %s: (%v,%v,%v) vs (%v,%v,%v)",
					strat, kid, t1.UtilityMean, t1.UtilityStd, t1.WinProbability, t2.UtilityMean, t2.UtilityStd, t2.WinProbability)
			}
		}
		if res1.Ordered[0].Key.ID != res2.Ordered[0].Key.ID {
			t.Fatalf("strategy %s changed ordering when priority/weight changed", strat)
		}
	}
}

func TestINV_STRAT_02_AutoCostPriceMonotonicity(t *testing.T) {
	now := time.Date(2026, 12, 2, 17, 10, 0, 0, time.UTC)
	sched := New(nil, nil, nil)
	grp := &domain.RouteGroup{ID: "g-cost", RoutingStrategy: domain.StrategyAutoCost}

	cands := []domain.Candidate{
		makeCandidate("k-cheap", domain.ProtocolAnthropic, true, 100, 100, 0.4, 10),
		makeCandidate("k-expensive", domain.ProtocolAnthropic, true, 100, 100, 1.8, 10),
	}

	// 1. Cold start monotonicity.
	coldRes := sched.Plan(domain.PlanRequest{
		Group: grp, InboundProtocol: domain.ProtocolAnthropic, RequestedModel: "claude-sonnet-4",
		Operation: "messages", Candidates: cands, Seed: "cost-cold", Now: now,
	})
	trCheap, _ := findTrace(coldRes.Traces, "k-cheap")
	trExp, _ := findTrace(coldRes.Traces, "k-expensive")
	if !(trCheap.WinProbability > trExp.WinProbability) {
		t.Fatalf("cold auto_cost: cheap winProb (%v) must strictly exceed expensive (%v)", trCheap.WinProbability, trExp.WinProbability)
	}

	// 2. Warm start with identical reliability & latency observations.
	for i := 0; i < 20; i++ {
		ts := now.Add(time.Duration(i) * 5 * time.Second)
		for _, kid := range []string{"k-cheap", "k-expensive"} {
			sched.Record(domain.Observation{
				UpstreamKeyID: kid, Model: "claude-sonnet-4", Operation: "messages",
				Success: true, TTFTSeconds: 2.0, GenSeconds: 2.0, OutputTokens: 80,
				InputTokens: 1000, CacheReadTokens: 700, At: ts,
			})
		}
	}
	warmRes := sched.Plan(domain.PlanRequest{
		Group: grp, InboundProtocol: domain.ProtocolAnthropic, RequestedModel: "claude-sonnet-4",
		Operation: "messages", Candidates: cands, Seed: "cost-warm", Now: now.Add(2 * time.Minute),
	})
	trCheapW, _ := findTrace(warmRes.Traces, "k-cheap")
	trExpW, _ := findTrace(warmRes.Traces, "k-expensive")
	if !(trCheapW.WinProbability > trExpW.WinProbability) {
		t.Fatalf("warm auto_cost: cheap winProb (%v) must strictly exceed expensive (%v)", trCheapW.WinProbability, trExpW.WinProbability)
	}

	// 3. Also verify auto_speed favors faster TTFT key when costs & reliability match.
	schedSpeed := New(nil, nil, nil)
	for i := 0; i < 20; i++ {
		ts := now.Add(time.Duration(i) * 5 * time.Second)
		schedSpeed.Record(domain.Observation{
			UpstreamKeyID: "k-fast", Model: "claude-sonnet-4", Operation: "messages",
			Success: true, TTFTSeconds: 0.6, GenSeconds: 1.0, OutputTokens: 80, At: ts,
		})
		schedSpeed.Record(domain.Observation{
			UpstreamKeyID: "k-slow", Model: "claude-sonnet-4", Operation: "messages",
			Success: true, TTFTSeconds: 8.0, GenSeconds: 4.0, OutputTokens: 80, At: ts,
		})
	}
	speedRes := schedSpeed.Plan(domain.PlanRequest{
		Group:           &domain.RouteGroup{ID: "g-spd", RoutingStrategy: domain.StrategyAutoSpeed},
		InboundProtocol: domain.ProtocolAnthropic, RequestedModel: "claude-sonnet-4", Operation: "messages",
		Candidates: []domain.Candidate{
			makeCandidate("k-fast", domain.ProtocolAnthropic, true, 100, 100, 1.0, 10),
			makeCandidate("k-slow", domain.ProtocolAnthropic, true, 100, 100, 1.0, 10),
		},
		Seed: "spd", Now: now.Add(2 * time.Minute),
	})
	trFast, _ := findTrace(speedRes.Traces, "k-fast")
	trSlow, _ := findTrace(speedRes.Traces, "k-slow")
	if !(trFast.WinProbability > trSlow.WinProbability) {
		t.Fatalf("auto_speed: fast winProb (%v) must strictly exceed slow (%v)", trFast.WinProbability, trSlow.WinProbability)
	}
}

func TestINV_STRAT_03_ManualStrictPriorityAndProportionalWeight(t *testing.T) {
	sched := New(nil, nil, nil)
	grp := &domain.RouteGroup{ID: "g-man", RoutingStrategy: domain.StrategyManual}
	cands := []domain.Candidate{
		makeCandidate("k-p200-w70", domain.ProtocolAnthropic, true, 200, 70, 1.0, 10),
		makeCandidate("k-p200-w30", domain.ProtocolAnthropic, true, 200, 30, 1.0, 10),
		makeCandidate("k-p100-w999", domain.ProtocolAnthropic, true, 100, 999, 1.0, 10),
	}

	const trials = 10000
	firstWins := map[string]int{}
	now := time.Date(2026, 12, 2, 17, 20, 0, 0, time.UTC)

	for i := 0; i < trials; i++ {
		res := sched.Plan(domain.PlanRequest{
			Group:           grp,
			InboundProtocol: domain.ProtocolAnthropic,
			RequestedModel:  "claude-sonnet-4",
			Operation:       "messages",
			Candidates:      cands,
			Seed:            fmt.Sprintf("manual-seed-%d", i),
			Now:             now,
		})
		if len(res.Ordered) != 3 {
			t.Fatalf("expected 3 ordered candidates, got %d", len(res.Ordered))
		}
		// Lower-priority key must ALWAYS be ranked strictly last (index 2).
		if res.Ordered[2].Key.ID != "k-p100-w999" {
			t.Fatalf("trial %d: lower priority key jumped ahead: %s, %s, %s",
				i, res.Ordered[0].Key.ID, res.Ordered[1].Key.ID, res.Ordered[2].Key.ID)
		}
		firstWins[res.Ordered[0].Key.ID]++
	}

	freq70 := float64(firstWins["k-p200-w70"]) / float64(trials)
	freq30 := float64(firstWins["k-p200-w30"]) / float64(trials)
	if math.Abs(freq70-0.70) > 0.02 || math.Abs(freq30-0.30) > 0.02 {
		t.Fatalf("manual intra-tier empirical frequencies = (%.4f, %.4f), expected ~(0.70, 0.30)", freq70, freq30)
	}
}

func TestINV_STRAT_04_PassthroughProtectionStickyAndHealthGuards(t *testing.T) {
	now := time.Date(2026, 12, 2, 17, 30, 0, 0, time.UTC)
	health := newStubHealth()
	sessMgr := session.NewManager(session.WithClock(func() time.Time { return now }))
	sched := New(health, nil, sessMgr)
	grp := &domain.RouteGroup{ID: "g-pt", RoutingStrategy: domain.StrategyAutoCost, StickyEnabled: true}

	// Cross-protocol candidate is dramatically cheaper, yet healthy passthrough MUST rank ahead without sticky override.
	cands := []domain.Candidate{
		makeCandidate("k-xproto-cheap", domain.ProtocolOpenAIChat, false, 100, 100, 0.1, 10),
		makeCandidate("k-passthrough", domain.ProtocolAnthropic, true, 100, 100, 2.0, 10),
	}

	res := sched.Plan(domain.PlanRequest{
		Group:           grp,
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "messages",
		Candidates:      cands,
		Seed:            "pt-test",
		Now:             now,
	})
	if res.Ordered[0].Key.ID != "k-passthrough" {
		t.Fatalf("expected passthrough ahead of cheaper cross-protocol, got %s first", res.Ordered[0].Key.ID)
	}

	// Sticky override protects hot >12k session when bound key is healthy & q>=0.25.
	resSticky := sched.Plan(domain.PlanRequest{
		Group:                grp,
		InboundProtocol:      domain.ProtocolAnthropic,
		RequestedModel:       "claude-sonnet-4",
		Operation:            "messages",
		Candidates:           cands,
		EstimatedInputTokens: 20000,
		Sticky: &domain.AffinityMatch{
			KeyID:        "k-xproto-cheap",
			Fingerprint:  "fp-hot",
			Kind:         "prefix_affinity",
			IdleSeconds:  60,
			EstRetention: 0.90,
		},
		Seed: "pt-sticky",
		Now:  now,
	})
	if !resSticky.StickyUsed || resSticky.Ordered[0].Key.ID != "k-xproto-cheap" {
		t.Fatalf("expected sticky override to promote bound hot key, got StickyUsed=%v first=%s", resSticky.StickyUsed, resSticky.Ordered[0].Key.ID)
	}
	trSticky, _ := findTrace(resSticky.Traces, "k-xproto-cheap")
	if !trSticky.StickyBoosted || trSticky.RouteReason != "session_affinity" {
		t.Fatalf("expected StickyBoosted=true & RouteReason=session_affinity, got %+v", trSticky)
	}

	// Model-blocked key must NEVER be bypassed by LastResort, whereas cooldown key IS released under LastResort.
	health.set("k-blocked", domain.HealthView{Score: 100, Tier: domain.TierHealthy, IsModelBlocked: true})
	health.set("k-cool-late", domain.HealthView{Score: 40, Tier: domain.TierBanned, CooldownRemainingSec: 120, CooldownUntil: now.Add(120 * time.Second)})
	health.set("k-cool-soon", domain.HealthView{Score: 40, Tier: domain.TierBanned, CooldownRemainingSec: 15, CooldownUntil: now.Add(15 * time.Second)})

	resLR := sched.Plan(domain.PlanRequest{
		Group:           grp,
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "messages",
		Candidates: []domain.Candidate{
			makeCandidate("k-blocked", domain.ProtocolAnthropic, true, 100, 100, 1.0, 10),
			makeCandidate("k-cool-late", domain.ProtocolAnthropic, true, 100, 100, 1.0, 10),
			makeCandidate("k-cool-soon", domain.ProtocolAnthropic, true, 100, 100, 1.0, 10),
		},
		Seed: "lr-test",
		Now:  now,
	})
	if len(resLR.Ordered) != 2 {
		t.Fatalf("LastResort should release 2 cooldown keys and exclude model-blocked key, got %d", len(resLR.Ordered))
	}
	if resLR.Ordered[0].Key.ID != "k-cool-soon" || resLR.Ordered[1].Key.ID != "k-cool-late" {
		t.Fatalf("LastResort must order soonest-recovery first, got [%s, %s]", resLR.Ordered[0].Key.ID, resLR.Ordered[1].Key.ID)
	}
	trBlocked, _ := findTrace(resLR.Traces, "k-blocked")
	if !trBlocked.Excluded || trBlocked.ExcludeReason != "model_blocked" {
		t.Fatalf("model_blocked trace invalid: %+v", trBlocked)
	}

	// Outlier cap release (ApplyOutlierCap returning released[keyID]=true) allows key back in.
	health.set("k-ejected", domain.HealthView{Score: 50, Tier: domain.TierBanned, OutlierEjected: true, EffectiveLimit: 0})
	health.setReleased("k-ejected", true)
	resCap := sched.Plan(domain.PlanRequest{
		Group:           grp,
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "messages",
		Candidates:      []domain.Candidate{makeCandidate("k-ejected", domain.ProtocolAnthropic, true, 100, 100, 1.0, 10)},
		Seed:            "cap-test",
		Now:             now,
	})
	if len(resCap.Ordered) != 1 || resCap.Ordered[0].Key.ID != "k-ejected" {
		t.Fatalf("expected outlier-cap released key to be eligible, got %+v", resCap.Ordered)
	}
}

func TestLiveQuantilesDDSketchAndZstdCheckpointRoundTrip(t *testing.T) {
	now := time.Now().UTC()
	sched := New(nil, nil, nil)

	// Record 100 observations with TTFT spanning 100ms..1000ms and 50 tok/s.
	for i := 1; i <= 100; i++ {
		sched.Record(domain.Observation{
			UpstreamKeyID:   "k-warm",
			Model:           "claude-sonnet-4",
			Operation:       "messages",
			Success:         true,
			TTFTSeconds:     float64(i) * 0.01, // 10ms .. 1000ms
			GenSeconds:      2.0,
			OutputTokens:    100, // 50 tok/s
			InputTokens:     2000,
			CacheReadTokens: 1600,
			At:              now.Add(time.Duration(i) * time.Second),
		})
	}

	p50, p95, avgTPS := sched.LiveQuantiles()
	if p50 < 450 || p50 > 560 {
		t.Fatalf("DDSketch TTFT P50 = %.2f ms, want ~500ms", p50)
	}
	if p95 < 900 || p95 > 1000 {
		t.Fatalf("DDSketch TTFT P95 = %.2f ms, want ~950ms", p95)
	}
	if math.Abs(avgTPS-50.0) > 1.0 {
		t.Fatalf("sliding avgTPS = %.2f, want ~50.0", avgTPS)
	}

	// Verify Zstd-compressed JSON checkpoint round-trip restores warm Bayesian state.
	beforeTTFT, beforeFail, beforeTPS := sched.KeySummary("k-warm")
	blob, err := sched.SnapshotBytes()
	if err != nil {
		t.Fatalf("SnapshotBytes error: %v", err)
	}
	// Zstd frame magic header: 0x28 0xB5 0x2F 0xFD.
	if len(blob) < 4 || blob[0] != 0x28 || blob[1] != 0xB5 || blob[2] != 0x2F || blob[3] != 0xFD {
		t.Fatalf("SnapshotBytes missing Zstd magic header: %x", blob[:min(4, len(blob))])
	}

	restored := New(nil, nil, nil)
	if err := restored.RestoreBytes(blob); err != nil {
		t.Fatalf("RestoreBytes error: %v", err)
	}
	afterTTFT, afterFail, afterTPS := restored.KeySummary("k-warm")
	if math.Abs(afterTTFT-beforeTTFT) > 25.0 || math.Abs(afterFail-beforeFail) > 0.02 || math.Abs(afterTPS-beforeTPS) > 2.0 {
		t.Fatalf("restored KeySummary mismatch: before=(%.2fms, %.4f, %.2f) after=(%.2fms, %.4f, %.2f)",
			beforeTTFT, beforeFail, beforeTPS, afterTTFT, afterFail, afterTPS)
	}
}

func TestPhaseD_CapabilityMatrixFiltering(t *testing.T) {
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	sched := New(nil, nil, nil)
	grp := &domain.RouteGroup{ID: "g-cap", RoutingStrategy: domain.StrategyAutoCost}

	cUpDisabled := makeCandidate("k-no-vision", domain.ProtocolAnthropic, true, 100, 100, 0.5, 10)
	cUpDisabled.Upstream.DisabledCapabilities = []domain.Capability{domain.CapVision}

	cKeyDisabled := makeCandidate("k-no-thinking", domain.ProtocolAnthropic, true, 100, 100, 0.5, 10)
	cKeyDisabled.Key.DisabledCapabilities = []domain.Capability{domain.CapThinking}

	cFull := makeCandidate("k-full", domain.ProtocolAnthropic, true, 100, 100, 1.5, 10)

	res := sched.Plan(domain.PlanRequest{
		Group:                grp,
		InboundProtocol:      domain.ProtocolAnthropic,
		RequestedModel:       "claude-sonnet-4",
		Operation:            "messages",
		Candidates:           []domain.Candidate{cUpDisabled, cKeyDisabled, cFull},
		RequiredCapabilities: []domain.Capability{domain.CapVision, domain.CapThinking},
		Seed:                 "cap-filter",
		Now:                  now,
	})

	if len(res.Ordered) != 1 || res.Ordered[0].Key.ID != "k-full" {
		t.Fatalf("expected only k-full eligible, got %+v", res.Ordered)
	}
	trUp, _ := findTrace(res.Traces, "k-no-vision")
	if !trUp.Excluded || trUp.ExcludeReason != "capability_unsupported:vision" {
		t.Fatalf("upstream disabled capability trace = %+v, want capability_unsupported:vision", trUp)
	}
	trKey, _ := findTrace(res.Traces, "k-no-thinking")
	if !trKey.Excluded || trKey.ExcludeReason != "capability_unsupported:thinking" {
		t.Fatalf("key disabled capability trace = %+v, want capability_unsupported:thinking", trKey)
	}

	// Hard capability incompatibility must NEVER be bypassed by LastResort.
	resNone := sched.Plan(domain.PlanRequest{
		Group:                grp,
		InboundProtocol:      domain.ProtocolAnthropic,
		RequestedModel:       "claude-sonnet-4",
		Operation:            "messages",
		Candidates:           []domain.Candidate{cUpDisabled, cKeyDisabled},
		RequiredCapabilities: []domain.Capability{domain.CapVision, domain.CapThinking},
		Seed:                 "cap-hard",
		Now:                  now,
	})
	if len(resNone.Ordered) != 0 {
		t.Fatalf("expected 0 ordered candidates when all lack required capabilities, got %d", len(resNone.Ordered))
	}
}

func TestPhaseD_RateWindowPreSaturationAndExhaustionLastResort(t *testing.T) {
	now := time.Date(2026, 12, 2, 18, 10, 0, 0, time.UTC)
	sched := New(nil, nil, nil)

	cFresh := makeCandidate("k-fresh", domain.ProtocolAnthropic, true, 100, 100, 1.0, 10)
	cWarm90 := makeCandidate("k-90pct", domain.ProtocolAnthropic, true, 100, 100, 1.0, 10)
	cExhaust := makeCandidate("k-100pct", domain.ProtocolAnthropic, true, 100, 100, 1.0, 10)

	// 1. Pre-saturation slowdown (> 0.80) and >= 1.0 exclusion under auto_speed.
	res := sched.Plan(domain.PlanRequest{
		Group:           &domain.RouteGroup{ID: "g-rate", RoutingStrategy: domain.StrategyAutoSpeed},
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "messages",
		Candidates:      []domain.Candidate{cFresh, cWarm90, cExhaust},
		RateUsage: map[string]domain.RateUsageSnapshot{
			"k-fresh":  {CurrentRPM: 20, RPMRatio: 0.20, TPMRatio: 0.30},
			"k-90pct":  {CurrentRPM: 90, RPMRatio: 0.90, TPMRatio: 0.50},
			"k-100pct": {CurrentRPM: 50, RPMRatio: 0.50, TPMRatio: 1.00},
		},
		Seed: "rate-auto",
		Now:  now,
	})

	if len(res.Ordered) != 2 {
		t.Fatalf("expected 2 eligible keys (1 excluded at 100%%), got %d", len(res.Ordered))
	}
	trExh, _ := findTrace(res.Traces, "k-100pct")
	if !trExh.Excluded || trExh.ExcludeReason != "rate_window_exhausted" {
		t.Fatalf("exhausted key trace = %+v, want Excluded=true rate_window_exhausted", trExh)
	}

	trFresh, _ := findTrace(res.Traces, "k-fresh")
	tr90, _ := findTrace(res.Traces, "k-90pct")
	baseSlow := ComputeLoad(0, 10).Slowdown
	wantMult90 := 1.0 / (1.0 - 0.9*(0.90-0.80)/0.20) // 1 / 0.55
	if math.Abs(trFresh.SlowdownFactor-baseSlow) > 1e-9 {
		t.Fatalf("fresh SlowdownFactor = %v, want %v", trFresh.SlowdownFactor, baseSlow)
	}
	if math.Abs(tr90.SlowdownFactor-baseSlow*wantMult90) > 1e-9 {
		t.Fatalf("90%% SlowdownFactor = %v, want %v", tr90.SlowdownFactor, baseSlow*wantMult90)
	}
	if !(trFresh.WinProbability > tr90.WinProbability) {
		t.Fatalf("expected fresh winProb (%v) > 90%% saturated winProb (%v)", trFresh.WinProbability, tr90.WinProbability)
	}

	// Verify 99% clamp at 1.0 / 0.15.
	if got, want := ratePreSaturationSlowdown(0.99), 1.0/0.15; math.Abs(got-want) > 1e-9 {
		t.Fatalf("ratePreSaturationSlowdown(0.99) = %v, want %v", got, want)
	}

	// 2. Manual mode also smoothly down-weights > 80% saturated sibling.
	resManual := sched.Plan(domain.PlanRequest{
		Group:           &domain.RouteGroup{ID: "g-rate-m", RoutingStrategy: domain.StrategyManual},
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "messages",
		Candidates:      []domain.Candidate{cFresh, cWarm90},
		RateUsage: map[string]domain.RateUsageSnapshot{
			"k-fresh": {RPMRatio: 0.40},
			"k-90pct": {RPMRatio: 0.90},
		},
		Seed: "rate-manual",
		Now:  now,
	})
	trMFresh, _ := findTrace(resManual.Traces, "k-fresh")
	trM90, _ := findTrace(resManual.Traces, "k-90pct")
	if !(trMFresh.WinProbability > trM90.WinProbability) {
		t.Fatalf("manual mode expected fresh winProb (%v) > 90%% winProb (%v)", trMFresh.WinProbability, trM90.WinProbability)
	}

	// 3. When ALL candidates are rate_window_exhausted, LastResort safety net keeps them executable.
	resLR := sched.Plan(domain.PlanRequest{
		Group:           &domain.RouteGroup{ID: "g-rate-lr", RoutingStrategy: domain.StrategyAutoCost},
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "messages",
		Candidates:      []domain.Candidate{cExhaust},
		RateUsage: map[string]domain.RateUsageSnapshot{
			"k-100pct": {RPMRatio: 1.05, TPMRatio: 1.00},
		},
		Seed: "rate-lr",
		Now:  now,
	})
	if len(resLR.Ordered) != 1 || resLR.Ordered[0].Key.ID != "k-100pct" {
		t.Fatalf("LastResort should rescue rate_window_exhausted when pool is empty, got %+v", resLR.Ordered)
	}
	trLR, _ := findTrace(resLR.Traces, "k-100pct")
	if trLR.Excluded || trLR.RouteReason != "last_resort" {
		t.Fatalf("LastResort trace mismatch: %+v", trLR)
	}
}

func TestMomentsOf_ProtocolAwareCacheHitRatio(t *testing.T) {
	// Anthropic: uncached input=600, cache_read=400 -> 400/(600+400) = 0.40 (not 400/600 = 0.667).
	mAnth := MomentsOf(domain.Observation{
		UpstreamKeyID:    "k-anth",
		UpstreamProtocol: domain.ProtocolAnthropic,
		Model:            "claude-sonnet-4",
		Operation:        "messages",
		Success:          true,
		InputTokens:      600,
		CacheReadTokens:  400,
		OutputTokens:     50,
	})
	if mAnth.CacheN != 1 || math.Abs(mAnth.CacheSum-0.4) > 1e-9 {
		t.Fatalf("Anthropic MomentsOf cache = (N=%v, Sum=%v), want (1, 0.4)", mAnth.CacheN, mAnth.CacheSum)
	}

	// Anthropic cold cache creation (input=0, read=0, write=1500) must still record a 0.0 cache hit observation.
	mColdWrite := MomentsOf(domain.Observation{
		UpstreamKeyID:    "k-anth",
		UpstreamProtocol: domain.ProtocolAnthropic,
		Model:            "claude-sonnet-4",
		Operation:        "messages",
		Success:          true,
		CacheWriteTokens: 1500,
		OutputTokens:     50,
	})
	if mColdWrite.CacheN != 1 || mColdWrite.CacheSum != 0 {
		t.Fatalf("Anthropic cold cache-write MomentsOf = (N=%v, Sum=%v), want (1, 0)", mColdWrite.CacheN, mColdWrite.CacheSum)
	}

	// OpenAI Responses: input=1000 already includes cache_read=400 -> 0.40.
	mOAI := MomentsOf(domain.Observation{
		UpstreamKeyID:    "k-oai",
		UpstreamProtocol: domain.ProtocolOpenAIResponses,
		Model:            "gpt-6.1-sol",
		Operation:        "responses",
		Success:          true,
		InputTokens:      1000,
		CacheReadTokens:  400,
		OutputTokens:     50,
	})
	if mOAI.CacheN != 1 || math.Abs(mOAI.CacheSum-0.4) > 1e-9 {
		t.Fatalf("OpenAI MomentsOf cache = (N=%v, Sum=%v), want (1, 0.4)", mOAI.CacheN, mOAI.CacheSum)
	}
}

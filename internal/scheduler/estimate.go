package scheduler

import (
	"math"
	"time"
)

// ColdPool empirical prior constants (INV-BAYES-02).
const (
	ColdFailRate     = 0.0714
	ColdWasteSec     = 15.6
	ColdTTFTSec      = 4.98
	ColdTPSTokPerSec = 28.5
	ColdCacheMean    = 0.7413
	ColdOutputTokens = 455.0

	PriorWithinTTFTVar = 0.448
	PriorWithinTPSVar  = 0.368

	PriorTau2LogitKey = 0.99460729
	PriorTau2TTFTKey  = 0.0943
	PriorTau2TPSKey   = 0.3848

	PriorScaleReliability = 0.9973
	PriorScaleTime        = 0.3287
	PriorScaleCache       = 0.251
	PriorScaleMoney       = 0.4163
)

var defaultCriterionScales = [4]float64{
	PriorScaleReliability,
	PriorScaleTime,
	PriorScaleCache,
	PriorScaleMoney,
}

// HyperParams stores operation-level Empirical Bayes variance components.
type HyperParams struct {
	WithinTTFTVar float64
	WithinTPSVar  float64
	Tau2LogitKey  float64
	Tau2TTFTKey   float64
	Tau2TPSKey    float64
}

func defaultHyper() HyperParams {
	return HyperParams{
		WithinTTFTVar: PriorWithinTTFTVar,
		WithinTPSVar:  PriorWithinTPSVar,
		Tau2LogitKey:  PriorTau2LogitKey,
		Tau2TTFTKey:   PriorTau2TTFTKey,
		Tau2TPSKey:    PriorTau2TPSKey,
	}
}

// Estimate holds the posterior parameter distribution for a single candidate key
// (or pool prior) within a (Model, Operation) pool.
type Estimate struct {
	Alpha         float64
	Beta          float64
	Waste         float64
	Failures      float64
	TTFTMu        float64
	TTFTMuVar     float64
	TTFTWithinVar float64
	TPSMu         float64
	TPSMuVar      float64
	TPSWithinVar  float64
	CacheMean     float64
	HasCache      bool
	CacheN        float64
	Attempts      float64
	RatePerHour   float64
}

// FailRate returns the posterior mean failure probability p = alpha / (alpha + beta).
func (e Estimate) FailRate() float64 {
	denom := e.Alpha + e.Beta
	if denom <= 0 || math.IsNaN(denom) {
		return ColdFailRate
	}
	p := e.Alpha / denom
	if p < 1e-6 {
		return 1e-6
	}
	if p > 1-1e-6 {
		return 1 - 1e-6
	}
	return p
}

// FailVar returns the posterior variance of the Beta(alpha, beta) failure rate.
func (e Estimate) FailVar() float64 {
	s := e.Alpha + e.Beta
	if s <= 0 || math.IsNaN(s) {
		return 0.01
	}
	return (e.Alpha * e.Beta) / (s * s * (s + 1.0))
}

// MedianTTFT returns the geometric median TTFT in seconds: exp(TTFTMu).
func (e Estimate) MedianTTFT() float64 {
	return math.Exp(e.TTFTMu)
}

// ExpectedTTFT returns the log-normal expected TTFT in seconds:
// exp(TTFTMu + 0.5 * TTFTWithinVar).
func (e Estimate) ExpectedTTFT() float64 {
	return math.Exp(e.TTFTMu + 0.5*e.TTFTWithinVar)
}

// MedianTPS returns the geometric median throughput in tokens/sec: exp(TPSMu).
func (e Estimate) MedianTPS() float64 {
	return math.Exp(e.TPSMu)
}

// ExpectedInvTPS returns the log-normal expectation E[1/TPS] in sec/token:
// exp(-TPSMu + 0.5 * TPSWithinVar).
func (e Estimate) ExpectedInvTPS() float64 {
	return math.Exp(-e.TPSMu + 0.5*e.TPSWithinVar)
}

// Observe applies real-time conjugate incremental updates from the overlay delta
// directly onto a copied Estimate so Plan() observes new outcomes immediately
// (INV-DECAY-02).
func (e *Estimate) Observe(delta Moments) {
	if delta.IsZero() {
		return
	}

	if delta.Attempts > 0 {
		succ := delta.Attempts - delta.Failures
		if succ < 0 {
			succ = 0
		}
		e.Alpha += delta.Failures
		e.Beta += succ
		e.Attempts += delta.Attempts
	}

	if delta.Failures > 0 {
		priorF := e.Failures
		if priorF < 1.0 {
			priorF = 1.0
		}
		e.Waste = (e.Waste*priorF + delta.WasteSum) / (priorF + delta.Failures)
		e.Failures += delta.Failures
	}

	if delta.TTFTN > 0 {
		within := e.TTFTWithinVar
		if within <= 0 {
			within = PriorWithinTTFTVar
		}
		y := delta.TTFTSum / delta.TTFTN
		v := within / delta.TTFTN
		e.TTFTMu, e.TTFTMuVar = ShrinkNormal(y, v, e.TTFTMu, e.TTFTMuVar)
	}

	if delta.TPSN > 0 {
		within := e.TPSWithinVar
		if within <= 0 {
			within = PriorWithinTPSVar
		}
		y := delta.TPSSum / delta.TPSN
		v := within / delta.TPSN
		e.TPSMu, e.TPSMuVar = ShrinkNormal(y, v, e.TPSMu, e.TPSMuVar)
	}

	if delta.CacheN > 0 {
		priorN := e.CacheN
		if priorN < 1.0 {
			priorN = 1.0
		}
		e.CacheMean = (e.CacheMean*priorN + delta.CacheSum) / (priorN + delta.CacheN)
		if e.CacheMean < 0 {
			e.CacheMean = 0
		} else if e.CacheMean > 1 {
			e.CacheMean = 1
		}
		e.CacheN += delta.CacheN
		e.HasCache = true
	}
}

// PoolEstimate holds the hierarchical pool-level posterior and the prior for
// unseen keys entering the pool.
type PoolEstimate struct {
	Pool       Estimate
	NewKey     Estimate
	OutputMean float64
	CacheMean  float64
	RatePerHr  float64
}

// ColdPool returns the empirical cold-start prior pool (INV-BAYES-02).
func ColdPool() PoolEstimate {
	h := defaultHyper()
	p0 := ColdFailRate
	mNew := betaStrength(p0, h.Tau2LogitKey)

	poolEst := Estimate{
		Alpha:         p0,
		Beta:          1.0 - p0,
		Waste:         ColdWasteSec,
		TTFTMu:        math.Log(ColdTTFTSec),
		TTFTMuVar:     h.Tau2TTFTKey,
		TTFTWithinVar: h.WithinTTFTVar,
		TPSMu:         math.Log(ColdTPSTokPerSec),
		TPSMuVar:      h.Tau2TPSKey,
		TPSWithinVar:  h.WithinTPSVar,
		CacheMean:     ColdCacheMean,
	}
	newKeyEst := poolEst
	newKeyEst.Alpha = mNew * p0
	newKeyEst.Beta = mNew * (1.0 - p0)

	return PoolEstimate{
		Pool:       poolEst,
		NewKey:     newKeyEst,
		OutputMean: ColdOutputTokens,
		CacheMean:  ColdCacheMean,
	}
}

// DLTau2 implements the DerSimonian-Laird random-effects between-group variance
// estimator (INV-BAYES-01).
//
// Given local subgroup means ys[i] and sampling variances vs[i], weights are
// w_i = 1 / v_i, fixed-effect mean yBar = sum(w_i*y_i)/sum(w_i), Cochran's
// Q = sum(w_i*(y_i - yBar)^2), and:
//
//	tau^2 = max(0, (Q - (k - 1)) / (sum(w_i) - sum(w_i^2)/sum(w_i)))
//
// When valid subgroup count k <= 1 or the denominator <= 0, falls back to
// priorTau2 with df = 0.
func DLTau2(ys, vs []float64, priorTau2 float64) (tau2 float64, df float64) {
	n := len(ys)
	if len(vs) < n {
		n = len(vs)
	}
	var (
		k     int
		sumW  float64
		sumW2 float64
		sumWY float64
	)
	validIdx := make([]int, 0, n)
	for i := 0; i < n; i++ {
		y, v := ys[i], vs[i]
		if math.IsNaN(y) || math.IsInf(y, 0) || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			continue
		}
		w := 1.0 / v
		if math.IsNaN(w) || math.IsInf(w, 0) {
			continue
		}
		k++
		sumW += w
		sumW2 += w * w
		sumWY += w * y
		validIdx = append(validIdx, i)
	}
	if k <= 1 || sumW <= 0 {
		return priorTau2, 0
	}
	denom := sumW - (sumW2 / sumW)
	if denom <= 0 || math.IsNaN(denom) || math.IsInf(denom, 0) {
		return priorTau2, 0
	}
	yBar := sumWY / sumW
	var q float64
	for _, i := range validIdx {
		w := 1.0 / vs[i]
		diff := ys[i] - yBar
		q += w * diff * diff
	}
	tau2 = (q - float64(k-1)) / denom
	if tau2 < 0 || math.IsNaN(tau2) {
		tau2 = 0
	}
	return tau2, float64(k - 1)
}

// ShrinkNormal performs precision-weighted Normal-Normal Empirical Bayes
// shrinkage of an observed subgroup mean (y, v) toward the pool prior
// (muPool, tau2) per INV-BAYES-02:
//
//	mu_hat = (y/v + muPool/tau2) / (1/v + 1/tau2)
//	v_hat  = 1 / (1/v + 1/tau2)
func ShrinkNormal(y, v, muPool, tau2 float64) (postMean, postVar float64) {
	if tau2 <= 0 || math.IsNaN(tau2) {
		return muPool, 0
	}
	if v <= 0 || math.IsNaN(v) || math.IsInf(v, 1) || math.IsNaN(y) || math.IsInf(y, 0) {
		return muPool, tau2
	}
	precObs := 1.0 / v
	precPrior := 1.0 / tau2
	postVar = 1.0 / (precObs + precPrior)
	postMean = postVar * (y*precObs + muPool*precPrior)
	return postMean, postVar
}

func betaStrength(p, tau2Logit float64) float64 {
	if p <= 1e-6 {
		p = 1e-6
	} else if p >= 1-1e-6 {
		p = 1 - 1e-6
	}
	denom := tau2Logit * p * (1.0 - p)
	if denom <= 0 || math.IsNaN(denom) || math.IsInf(denom, 0) {
		return 1.0
	}
	m := (1.0 / denom) - 1.0
	if m < 1.0 || math.IsNaN(m) || math.IsInf(m, 0) {
		return 1.0
	}
	return m
}

func withinVariance(cells []*DecayedCell, priorVar float64, getN, getS1, getS2 func(*DecayedCell) float64) float64 {
	num := priorVar
	den := 1.0
	for _, c := range cells {
		n := getN(c)
		if n <= 1 {
			continue
		}
		s1 := getS1(c)
		s2 := getS2(c)
		ss := s2 - (s1*s1)/n
		if ss < 0 {
			ss = 0
		}
		num += ss
		den += n - 1.0
	}
	if den <= 0 {
		return priorVar
	}
	return num / den
}

func ownVariance(parentVar, n, s1, s2 float64) float64 {
	if n <= 1 {
		return parentVar
	}
	ss := s2 - (s1*s1)/n
	if ss < 0 {
		ss = 0
	}
	return (parentVar + ss) / n
}

func dlFailure(cells []*DecayedCell, priorTau2 float64) (float64, float64) {
	ys := make([]float64, 0, len(cells))
	vs := make([]float64, 0, len(cells))
	for _, c := range cells {
		if c.Attempts < 1 {
			continue
		}
		pHat := (c.Failures + 0.5) / (c.Attempts + 1.0)
		if pHat <= 1e-6 {
			pHat = 1e-6
		} else if pHat >= 1-1e-6 {
			pHat = 1 - 1e-6
		}
		y := math.Log(pHat / (1.0 - pHat))
		v := 1.0 / (c.Attempts * pHat * (1.0 - pHat))
		ys = append(ys, y)
		vs = append(vs, v)
	}
	return DLTau2(ys, vs, priorTau2)
}

func dlMean(cells []*DecayedCell, withinVar, priorTau2 float64, getN, getS1 func(*DecayedCell) float64) (float64, float64) {
	ys := make([]float64, 0, len(cells))
	vs := make([]float64, 0, len(cells))
	for _, c := range cells {
		n := getN(c)
		if n < 1 {
			continue
		}
		ys = append(ys, getS1(c)/n)
		vs = append(vs, withinVar/n)
	}
	return DLTau2(ys, vs, priorTau2)
}

// BayesSnapshot is an immutable compiled hierarchical posterior snapshot
// published via atomic.Pointer for lock-free hot-path planning reads.
type BayesSnapshot struct {
	BuiltAt time.Time
	Pools   map[PoolKey]PoolEstimate
	Keys    map[CellKey]Estimate
	Hyper   map[string]HyperParams
	Scales  map[string][4]float64
}

// BuildSnapshot compiles a hierarchical Empirical Bayes snapshot from a copy of
// active DecayedCells.
func BuildSnapshot(cells map[CellKey]*DecayedCell, builtAt time.Time) *BayesSnapshot {
	snap := &BayesSnapshot{
		BuiltAt: builtAt,
		Pools:   make(map[PoolKey]PoolEstimate),
		Keys:    make(map[CellKey]Estimate),
		Hyper:   make(map[string]HyperParams),
		Scales:  make(map[string][4]float64),
	}
	if len(cells) == 0 {
		return snap
	}

	// Group cells by Operation and by (Model, Operation) pool.
	opCells := make(map[string][]*DecayedCell)
	opPools := make(map[string]map[PoolKey][]*DecayedCell)
	keyLookup := make(map[*DecayedCell]CellKey, len(cells))

	for ck, c := range cells {
		if c == nil || c.Prunable() {
			continue
		}
		keyLookup[c] = ck
		opCells[ck.Operation] = append(opCells[ck.Operation], c)
		pk := PoolKey{Model: ck.Model, Operation: ck.Operation}
		if opPools[ck.Operation] == nil {
			opPools[ck.Operation] = make(map[PoolKey][]*DecayedCell)
		}
		opPools[ck.Operation][pk] = append(opPools[ck.Operation][pk], c)
	}

	// Step 1: Estimate operation-level hyperparameters via DerSimonian-Laird shrinkage.
	for op, allOpCells := range opCells {
		h := defaultHyper()
		h.WithinTTFTVar = withinVariance(allOpCells, PriorWithinTTFTVar,
			func(c *DecayedCell) float64 { return c.TTFTN },
			func(c *DecayedCell) float64 { return c.TTFTSum },
			func(c *DecayedCell) float64 { return c.TTFTSq },
		)
		h.WithinTPSVar = withinVariance(allOpCells, PriorWithinTPSVar,
			func(c *DecayedCell) float64 { return c.TPSN },
			func(c *DecayedCell) float64 { return c.TPSSum },
			func(c *DecayedCell) float64 { return c.TPSSq },
		)

		var (
			failNum, failDF = PriorTau2LogitKey, 1.0
			ttftNum, ttftDF = PriorTau2TTFTKey, 1.0
			tpsNum, tpsDF   = PriorTau2TPSKey, 1.0
		)
		for _, poolGroup := range opPools[op] {
			if t2, df := dlFailure(poolGroup, PriorTau2LogitKey); df > 0 {
				failNum += df * t2
				failDF += df
			}
			if t2, df := dlMean(poolGroup, h.WithinTTFTVar, PriorTau2TTFTKey,
				func(c *DecayedCell) float64 { return c.TTFTN },
				func(c *DecayedCell) float64 { return c.TTFTSum },
			); df > 0 {
				ttftNum += df * t2
				ttftDF += df
			}
			if t2, df := dlMean(poolGroup, h.WithinTPSVar, PriorTau2TPSKey,
				func(c *DecayedCell) float64 { return c.TPSN },
				func(c *DecayedCell) float64 { return c.TPSSum },
			); df > 0 {
				tpsNum += df * t2
				tpsDF += df
			}
		}
		h.Tau2LogitKey = failNum / failDF
		h.Tau2TTFTKey = ttftNum / ttftDF
		h.Tau2TPSKey = tpsNum / tpsDF
		snap.Hyper[op] = h

		// Step 2: Estimate pool-level and key-level posteriors.
		var (
			relNum, relDF     = PriorScaleReliability * PriorScaleReliability, 1.0
			timeNum, timeDF   = PriorScaleTime * PriorScaleTime, 1.0
			cacheNum, cacheDF = PriorScaleCache * PriorScaleCache, 1.0
		)

		for pk, poolGroup := range opPools[op] {
			poolEst := buildPoolEstimate(poolGroup, h)
			snap.Pools[pk] = poolEst

			var (
				timeYs    []float64
				timeVs    []float64
				cacheVals []float64
			)
			for _, c := range poolGroup {
				ck := keyLookup[c]
				ke := buildChildEstimate(poolEst.Pool, c, h)
				snap.Keys[ck] = ke

				if c.Attempts >= 1 {
					tMu, tVar := timeCriterion(ke, poolEst, 1.0)
					if !math.IsNaN(tMu) && !math.IsInf(tMu, 0) && tVar > 0 {
						timeYs = append(timeYs, tMu)
						timeVs = append(timeVs, tVar)
					}
				}
				if c.CacheN > 0 {
					cacheVals = append(cacheVals, c.CacheHitEMA)
				}
			}

			if t2, df := dlFailure(poolGroup, PriorScaleReliability*PriorScaleReliability); df > 0 {
				relNum += df * t2
				relDF += df
			}
			if t2, df := DLTau2(timeYs, timeVs, PriorScaleTime*PriorScaleTime); df > 0 {
				timeNum += df * t2
				timeDF += df
			}
			if len(cacheVals) >= 2 {
				mean := 0.0
				for _, v := range cacheVals {
					mean += v
				}
				mean /= float64(len(cacheVals))
				ss := 0.0
				for _, v := range cacheVals {
					d := v - mean
					ss += d * d
				}
				df := float64(len(cacheVals) - 1)
				cacheNum += ss
				cacheDF += df
			}
		}

		scales := defaultCriterionScales
		scales[0] = math.Sqrt(math.Max(1e-4, relNum/relDF))
		scales[1] = math.Sqrt(math.Max(1e-4, timeNum/timeDF))
		scales[2] = math.Sqrt(math.Max(1e-4, cacheNum/cacheDF))
		snap.Scales[op] = scales
	}

	return snap
}

func buildPoolEstimate(cells []*DecayedCell, h HyperParams) PoolEstimate {
	var agg Moments
	var totalRate float64
	var cacheWeightedSum, cacheWeight float64
	for _, c := range cells {
		agg.Add(c.Moments)
		totalRate += c.LambdaAttempts()
		if c.CacheN > 0 {
			cacheWeightedSum += c.CacheSum
			cacheWeight += c.CacheN
		}
	}

	pPool := (ColdFailRate + agg.Failures) / (1.0 + agg.Attempts)
	if pPool < 1e-6 {
		pPool = 1e-6
	} else if pPool > 1-1e-6 {
		pPool = 1 - 1e-6
	}
	alphaPool := (1.0 + agg.Attempts) * pPool
	betaPool := (1.0 + agg.Attempts) * (1.0 - pPool)
	wastePool := (ColdWasteSec + agg.WasteSum) / (1.0 + agg.Failures)

	ttftMu0 := math.Log(ColdTTFTSec)
	ttftMu, ttftMuVar := ttftMu0, h.Tau2TTFTKey
	if agg.TTFTN > 0 {
		ttftMu, ttftMuVar = ShrinkNormal(agg.TTFTSum/agg.TTFTN, h.WithinTTFTVar/agg.TTFTN, ttftMu0, h.Tau2TTFTKey)
	}

	tpsMu0 := math.Log(ColdTPSTokPerSec)
	tpsMu, tpsMuVar := tpsMu0, h.Tau2TPSKey
	if agg.TPSN > 0 {
		tpsMu, tpsMuVar = ShrinkNormal(agg.TPSSum/agg.TPSN, h.WithinTPSVar/agg.TPSN, tpsMu0, h.Tau2TPSKey)
	}

	outMean := (ColdOutputTokens + agg.OutputSum) / (1.0 + agg.OutputN)
	if outMean < 1 {
		outMean = ColdOutputTokens
	}

	cacheMean := ColdCacheMean
	if cacheWeight > 0 {
		cacheMean = (ColdCacheMean + cacheWeightedSum) / (1.0 + cacheWeight)
	}

	poolEst := Estimate{
		Alpha:         alphaPool,
		Beta:          betaPool,
		Waste:         wastePool,
		Failures:      agg.Failures,
		TTFTMu:        ttftMu,
		TTFTMuVar:     ttftMuVar,
		TTFTWithinVar: h.WithinTTFTVar,
		TPSMu:         tpsMu,
		TPSMuVar:      tpsMuVar,
		TPSWithinVar:  h.WithinTPSVar,
		CacheMean:     cacheMean,
		HasCache:      cacheWeight > 0,
		CacheN:        cacheWeight,
		Attempts:      agg.Attempts,
		RatePerHour:   totalRate,
	}

	mNew := betaStrength(pPool, h.Tau2LogitKey)
	newKeyEst := poolEst
	newKeyEst.Alpha = mNew * pPool
	newKeyEst.Beta = mNew * (1.0 - pPool)
	newKeyEst.TTFTMuVar = h.Tau2TTFTKey
	newKeyEst.TPSMuVar = h.Tau2TPSKey
	newKeyEst.Attempts = 0
	newKeyEst.Failures = 0
	newKeyEst.CacheN = 0
	newKeyEst.HasCache = false
	newKeyEst.RatePerHour = 0

	return PoolEstimate{
		Pool:       poolEst,
		NewKey:     newKeyEst,
		OutputMean: outMean,
		CacheMean:  cacheMean,
		RatePerHr:  totalRate,
	}
}

func buildChildEstimate(parent Estimate, c *DecayedCell, h HyperParams) Estimate {
	pPar := parent.FailRate()
	m := betaStrength(pPar, h.Tau2LogitKey)
	succ := c.Attempts - c.Failures
	if succ < 0 {
		succ = 0
	}
	alpha := m*pPar + c.Failures
	beta := m*(1.0-pPar) + succ
	waste := (parent.Waste + c.WasteSum) / (1.0 + c.Failures)

	ownT := ownVariance(h.WithinTTFTVar, c.TTFTN, c.TTFTSum, c.TTFTSq)
	ttftMu, ttftMuVar := parent.TTFTMu, h.Tau2TTFTKey
	if c.TTFTN > 0 {
		ttftMu, ttftMuVar = ShrinkNormal(c.TTFTSum/c.TTFTN, ownT/c.TTFTN, parent.TTFTMu, h.Tau2TTFTKey)
	}

	ownR := ownVariance(h.WithinTPSVar, c.TPSN, c.TPSSum, c.TPSSq)
	tpsMu, tpsMuVar := parent.TPSMu, h.Tau2TPSKey
	if c.TPSN > 0 {
		tpsMu, tpsMuVar = ShrinkNormal(c.TPSSum/c.TPSN, ownR/c.TPSN, parent.TPSMu, h.Tau2TPSKey)
	}

	cacheMean := parent.CacheMean
	hasCache := false
	if c.CacheN > 0 {
		cacheMean = (parent.CacheMean + c.CacheSum) / (1.0 + c.CacheN)
		if cacheMean < 0 {
			cacheMean = 0
		} else if cacheMean > 1 {
			cacheMean = 1
		}
		hasCache = true
	}

	return Estimate{
		Alpha:         alpha,
		Beta:          beta,
		Waste:         waste,
		Failures:      c.Failures,
		TTFTMu:        ttftMu,
		TTFTMuVar:     ttftMuVar,
		TTFTWithinVar: ownT,
		TPSMu:         tpsMu,
		TPSMuVar:      tpsMuVar,
		TPSWithinVar:  ownR,
		CacheMean:     cacheMean,
		HasCache:      hasCache,
		CacheN:        c.CacheN,
		Attempts:      c.Attempts,
		RatePerHour:   c.LambdaAttempts(),
	}
}

// Lookup performs hierarchical fallback: key -> pool.NewKey -> ColdPool.NewKey.
func (s *BayesSnapshot) Lookup(keyID, model, op string) (Estimate, PoolEstimate, string) {
	if s == nil {
		cp := ColdPool()
		return cp.NewKey, cp, "cold"
	}
	pk := PoolKey{Model: model, Operation: op}
	pool, hasPool := s.Pools[pk]
	if !hasPool {
		cp := ColdPool()
		return cp.NewKey, cp, "cold"
	}
	ck := CellKey{KeyID: keyID, Model: model, Operation: op}
	if ke, ok := s.Keys[ck]; ok {
		return ke, pool, "key"
	}
	return pool.NewKey, pool, "new_key"
}

// ScalesFor returns the 4-criterion normalization scales for op, falling back to
// empirical priors.
func (s *BayesSnapshot) ScalesFor(op string) [4]float64 {
	if s != nil {
		if sc, ok := s.Scales[op]; ok {
			return sc
		}
	}
	return defaultCriterionScales
}

// timeParts computes renewal-process expected completion time components with
// Digamma queueing slowdown factor S applied to success time (INV-LOAD-01).
func timeParts(est Estimate, pool PoolEstimate, slowdown float64) (tTTFT, tGen, tSucc, tRest, tExp float64) {
	if slowdown < 1.0 || math.IsNaN(slowdown) {
		slowdown = 1.0
	}
	nOut := pool.OutputMean
	if nOut <= 0 {
		nOut = ColdOutputTokens
	}

	tTTFT = est.ExpectedTTFT() * slowdown
	tGen = nOut * est.ExpectedInvTPS() * slowdown
	tSucc = tTTFT + tGen

	pPool := pool.Pool.FailRate()
	if pPool > 0.99 {
		pPool = 0.99
	}
	tRest = (pPool/(1.0-pPool))*pool.Pool.Waste +
		pool.Pool.ExpectedTTFT() +
		nOut*pool.Pool.ExpectedInvTPS()

	p := est.FailRate()
	tExp = (1.0-p)*tSucc + p*(est.Waste+tRest)
	if tExp <= 1e-9 {
		tExp = 1e-9
	}
	return tTTFT, tGen, tSucc, tRest, tExp
}

// timeCriterion returns log expected completion time and its first-order Delta
// method variance.
func timeCriterion(est Estimate, pool PoolEstimate, slowdown float64) (mu, variance float64) {
	tTTFT, tGen, tSucc, tRest, tExp := timeParts(est, pool, slowdown)
	p := est.FailRate()
	dP := (est.Waste + tRest - tSucc) / tExp
	dT := ((1.0 - p) * tTTFT) / tExp
	dR := -((1.0 - p) * tGen) / tExp

	mu = math.Log(tExp)
	variance = dP*dP*est.FailVar() + dT*dT*est.TTFTMuVar + dR*dR*est.TPSMuVar
	return mu, variance
}

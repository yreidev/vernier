package scheduler

import (
	"math"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	// Empirically calibrated adaptive decay constants (INV-DECAY-01).
	CFail             = 4.006
	CTTFT             = 2.471
	CTPS              = 2.945
	TauRate           = 14421.6 // 4.006 hours in seconds
	RateExposureLimit = 4.006   // asymptotic exposure window in hours
	MaxTau            = 86400.0 // 24 hours cap in seconds
	MinLambda         = 1e-6    // lower clamp for arrival rate (req/h)
	PruneThreshold    = 0.001

	// TPS gating thresholds to reject noisy short-output observations.
	minTPSOutputTokens = 20
	minTPSGenSeconds   = 0.5
)

// CellKey identifies a per-key statistical cell.
type CellKey struct {
	KeyID     string `json:"k"`
	Model     string `json:"m"`
	Operation string `json:"o"`
}

// PoolKey identifies a model/operation pool across all keys.
type PoolKey struct {
	Model     string `json:"m"`
	Operation string `json:"o"`
}

// Moments stores sufficient statistics for failure rate, wasted latency,
// log-TTFT, log-TPS, output tokens, and prompt cache hit ratio.
type Moments struct {
	Attempts  float64 `json:"n"`
	Failures  float64 `json:"f"`
	WasteSum  float64 `json:"w"`
	TTFTN     float64 `json:"tn"`
	TTFTSum   float64 `json:"t1"`
	TTFTSq    float64 `json:"t2"`
	TPSN      float64 `json:"rn"`
	TPSSum    float64 `json:"r1"`
	TPSSq     float64 `json:"r2"`
	OutputN   float64 `json:"on"`
	OutputSum float64 `json:"o1"`
	CacheN    float64 `json:"cn"`
	CacheSum  float64 `json:"cs"`
}

// MomentsOf converts a single execution Observation into sufficient statistics.
func MomentsOf(obs domain.Observation) Moments {
	m := Moments{Attempts: 1}
	if !obs.Success {
		m.Failures = 1
		waste := obs.WasteSeconds
		if waste <= 0 {
			if obs.TTFTSeconds > 0 {
				waste += obs.TTFTSeconds
			}
			if obs.GenSeconds > 0 {
				waste += obs.GenSeconds
			}
		}
		if waste > 0 && !math.IsNaN(waste) && !math.IsInf(waste, 0) {
			m.WasteSum = waste
		}
		return m
	}

	if obs.TTFTSeconds > 0 && !math.IsNaN(obs.TTFTSeconds) && !math.IsInf(obs.TTFTSeconds, 0) {
		x := math.Log(obs.TTFTSeconds)
		m.TTFTN = 1
		m.TTFTSum = x
		m.TTFTSq = x * x
	}

	if obs.OutputTokens >= 0 {
		m.OutputN = 1
		m.OutputSum = float64(obs.OutputTokens)
	}

	if obs.OutputTokens >= minTPSOutputTokens && obs.GenSeconds >= minTPSGenSeconds &&
		!math.IsNaN(obs.GenSeconds) && !math.IsInf(obs.GenSeconds, 0) {
		tps := float64(obs.OutputTokens) / obs.GenSeconds
		if tps > 0 && !math.IsNaN(tps) && !math.IsInf(tps, 0) {
			y := math.Log(tps)
			m.TPSN = 1
			m.TPSSum = y
			m.TPSSq = y * y
		}
	}

	if obs.InputTokens > 0 || obs.CacheReadTokens > 0 {
		denom := float64(obs.InputTokens)
		if obs.CacheReadTokens > obs.InputTokens {
			denom = float64(obs.InputTokens + obs.CacheReadTokens)
		}
		if denom > 0 {
			ratio := float64(obs.CacheReadTokens) / denom
			if ratio < 0 {
				ratio = 0
			} else if ratio > 1 {
				ratio = 1
			}
			m.CacheN = 1
			m.CacheSum = ratio
		}
	}

	return m
}

// Add accumulates delta moments into m.
func (m *Moments) Add(d Moments) {
	m.Attempts += d.Attempts
	m.Failures += d.Failures
	m.WasteSum += d.WasteSum
	m.TTFTN += d.TTFTN
	m.TTFTSum += d.TTFTSum
	m.TTFTSq += d.TTFTSq
	m.TPSN += d.TPSN
	m.TPSSum += d.TPSSum
	m.TPSSq += d.TPSSq
	m.OutputN += d.OutputN
	m.OutputSum += d.OutputSum
	m.CacheN += d.CacheN
	m.CacheSum += d.CacheSum
}

// IsZero reports whether m contains no accumulated statistics.
func (m Moments) IsZero() bool {
	return m.Attempts == 0 && m.TTFTN == 0 && m.TPSN == 0 && m.CacheN == 0
}

// AdaptiveTau computes the rate-adaptive forgetting time constant (in seconds)
// per INV-DECAY-01:
//
//	tau_m(lambda) = min(86400, 3600 * sqrt(c_m / max(lambda, 1e-6)))
func AdaptiveTau(cm, lambda float64) float64 {
	if cm <= 0 || math.IsNaN(cm) || math.IsInf(cm, 0) {
		return MaxTau
	}
	lam := lambda
	if math.IsNaN(lam) || lam < MinLambda {
		lam = MinLambda
	}
	if math.IsInf(lam, 1) {
		return 0
	}
	tau := 3600.0 * math.Sqrt(cm/lam)
	if tau > MaxTau || math.IsNaN(tau) || math.IsInf(tau, 0) {
		return MaxTau
	}
	return tau
}

// ComputeRate returns the hourly arrival rate lambda = rate / max(exposureHours, 1e-6).
func ComputeRate(rateCount, exposureHours float64) float64 {
	if rateCount <= 0 || math.IsNaN(rateCount) {
		return 0
	}
	exp := exposureHours
	if math.IsNaN(exp) || exp < MinLambda {
		exp = MinLambda
	}
	return rateCount / exp
}

// DecayedCell holds exponentially decayed sufficient statistics and rate-adaptive
// forgetting time constants for a single (UpstreamKeyID, Model, Operation) cell.
type DecayedCell struct {
	Moments
	CacheHitEMA   float64   `json:"cache_ema"`
	RateAttempts  float64   `json:"rate_n"`
	RateTTFT      float64   `json:"rate_t"`
	RateTPS       float64   `json:"rate_r"`
	ExposureHours float64   `json:"exp_h"`
	TauFail       float64   `json:"tau_f"`
	TauTTFT       float64   `json:"tau_t"`
	TauTPS        float64   `json:"tau_r"`
	LastFoldAt    time.Time `json:"last_fold_at"`
}

// Clone returns a deep copy of c.
func (c *DecayedCell) Clone() *DecayedCell {
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

// LambdaAttempts returns the estimated hourly attempt arrival rate.
func (c *DecayedCell) LambdaAttempts() float64 {
	if c == nil || c.ExposureHours <= 0 || c.RateAttempts <= 0 {
		return 0
	}
	return ComputeRate(c.RateAttempts, c.ExposureHours)
}

func (c *DecayedCell) lambdaFor(rateCount float64) float64 {
	if c == nil || c.ExposureHours <= 0 || rateCount <= 0 {
		return 0
	}
	return ComputeRate(rateCount, c.ExposureHours)
}

// Fold decays c over elapsed duration dt using rate-adaptive time constants and
// folds delta moments into the cell.
func (c *DecayedCell) Fold(delta Moments, dt time.Duration) {
	if dt < 0 {
		dt = 0
	}

	c.TauFail = AdaptiveTau(CFail, c.lambdaFor(c.RateAttempts))
	c.TauTTFT = AdaptiveTau(CTTFT, c.lambdaFor(c.RateTTFT))
	c.TauTPS = AdaptiveTau(CTPS, c.lambdaFor(c.RateTPS))

	if dt > 0 {
		dtSec := dt.Seconds()
		dF := math.Exp(-dtSec / c.TauFail)
		dT := math.Exp(-dtSec / c.TauTTFT)
		dR := math.Exp(-dtSec / c.TauTPS)
		dRate := math.Exp(-dtSec / TauRate)

		c.Attempts *= dF
		c.Failures *= dF
		c.WasteSum *= dF
		c.CacheN *= dF
		c.CacheSum *= dF

		c.TTFTN *= dT
		c.TTFTSum *= dT
		c.TTFTSq *= dT
		c.OutputN *= dT
		c.OutputSum *= dT

		c.TPSN *= dR
		c.TPSSum *= dR
		c.TPSSq *= dR

		c.RateAttempts *= dRate
		c.RateTTFT *= dRate
		c.RateTPS *= dRate

		// Cold-start unbiased exposure window converging to RateExposureLimit (4.006h).
		c.ExposureHours = dRate*c.ExposureHours + (1.0-dRate)*RateExposureLimit
	}

	c.Moments.Add(delta)
	c.RateAttempts += delta.Attempts
	c.RateTTFT += delta.TTFTN
	c.RateTPS += delta.TPSN

	if c.CacheN > 0 {
		ema := c.CacheSum / c.CacheN
		if ema < 0 {
			ema = 0
		} else if ema > 1 {
			ema = 1
		}
		c.CacheHitEMA = ema
	}

	// Refresh time constants to reflect post-fold arrival rates.
	c.TauFail = AdaptiveTau(CFail, c.lambdaFor(c.RateAttempts))
	c.TauTTFT = AdaptiveTau(CTTFT, c.lambdaFor(c.RateTTFT))
	c.TauTPS = AdaptiveTau(CTPS, c.lambdaFor(c.RateTPS))
}

// Prunable reports whether all decayed statistics have fallen below PruneThreshold.
func (c *DecayedCell) Prunable() bool {
	return c.Attempts < PruneThreshold &&
		c.TTFTN < PruneThreshold &&
		c.TPSN < PruneThreshold &&
		c.RateAttempts < PruneThreshold
}

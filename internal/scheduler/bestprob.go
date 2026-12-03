package scheduler

import (
	"errors"
	"math"

	"gonum.org/v1/gonum/integrate/quad"
)

const (
	phiBound   = 8.5
	phiStep    = 1.0 / 64.0
	phiInvStep = 64.0
	phiKnots   = 1089 // [-8.5, 8.5] with step 1/64 -> 17*64 + 1 = 1089

	maxQuadPoints = 4096
	glOrder       = 10

	// ExplorationFloorConst = 3^2 / c_F = 9 / 4.006, ensuring a steady-state
	// effective sample floor of n_eff = 3.0 per candidate (INV-BP-02).
	ExplorationFloorConst = 2.2466300549176235

	sqrt2Pi    = 2.5066282746310002
	invSqrt2Pi = 0.3989422804014327
	invSqrt2   = 1.0 / math.Sqrt2
)

var (
	phiTable [phiKnots * 2]float64 // interleaved [Phi(z_k), phi(z_k)]
	glNodes  [glOrder]float64
	glWeight [glOrder]float64
)

func init() {
	for k := 0; k < phiKnots; k++ {
		z := -phiBound + float64(k)*phiStep
		phiTable[2*k] = 0.5 * math.Erfc(-z*invSqrt2)
		phiTable[2*k+1] = invSqrt2Pi * math.Exp(-0.5*z*z)
	}
	quad.Legendre{}.FixedLocations(glNodes[:], glWeight[:], -1.0, 1.0)
}

// PhiFast evaluates the standard normal CDF Phi(z) over [-8.5, 8.5] using a
// 1089-knot lookup table (step 1/64) and a 3rd-order Taylor expansion in Horner
// form, achieving max absolute error < 1e-9 relative to math.Erfc (INV-BP-01).
func PhiFast(z float64) float64 {
	if z <= -phiBound {
		return 0
	}
	if z >= phiBound {
		return 1
	}
	k := int(math.Round((z + phiBound) * phiInvStep))
	if k < 0 {
		k = 0
	} else if k >= phiKnots {
		k = phiKnots - 1
	}
	zk := -phiBound + float64(k)*phiStep
	d := z - zk
	cdf := phiTable[2*k]
	pdf := phiTable[2*k+1]
	v := cdf + pdf*d*(1.0+d*(-0.5*zk+d*(zk*zk-1.0)/6.0))
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// BestProbabilities computes the exact analytical Thompson Sampling win
// probabilities P(X_i = max_j X_j) for independent X_i ~ N(means[i], variances[i])
// using adaptive composite trapezoidal / 10-point Gauss-Legendre quadrature,
// O(m) prefix/suffix products, and a 4096-point collapse guardrail (INV-BP-02).
func BestProbabilities(means, variances []float64) ([]float64, error) {
	n := len(means)
	if n != len(variances) {
		return nil, errors.New("scheduler: means and variances length mismatch")
	}
	if n == 0 {
		return nil, nil
	}

	sigmas := make([]float64, n)
	for i := 0; i < n; i++ {
		m, v := means[i], variances[i]
		if math.IsNaN(m) || math.IsInf(m, 0) {
			return nil, errors.New("scheduler: non-finite utility mean")
		}
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return nil, errors.New("scheduler: invalid utility variance")
		}
		if v > 0 {
			s := math.Sqrt(v)
			absM := math.Abs(m)
			ulp := math.Nextafter(absM, math.Inf(1)) - absM
			if s > ulp {
				sigmas[i] = s
			}
		}
	}

	if n == 1 {
		return []float64{1.0}, nil
	}

	var (
		active   []int
		useGL    bool
		lo, hi   float64
		steps    int
		panels   int
		hasPoint bool
		loPoint  float64
		loSmooth float64
	)

	// Iterative integration planning with 4096-point collapse guardrail.
	for {
		loSmooth = math.Inf(-1)
		hi = math.Inf(-1)
		loPoint = math.Inf(-1)
		hasPoint = false

		for i := 0; i < n; i++ {
			if sigmas[i] > 0 {
				if lb := means[i] - phiBound*sigmas[i]; lb > loSmooth {
					loSmooth = lb
				}
				if ub := means[i] + phiBound*sigmas[i]; ub > hi {
					hi = ub
				}
			} else {
				hasPoint = true
				if means[i] > loPoint {
					loPoint = means[i]
				}
				if means[i] > hi {
					hi = means[i]
				}
			}
		}

		lo = loSmooth
		if hasPoint && loPoint > lo {
			lo = loPoint
		}

		active = active[:0]
		sigmaMin := math.Inf(1)
		minIdx := -1
		for i := 0; i < n; i++ {
			if sigmas[i] > 0 && means[i]+phiBound*sigmas[i] > lo {
				active = append(active, i)
				if sigmas[i] < sigmaMin {
					sigmaMin = sigmas[i]
					minIdx = i
				}
			}
		}

		if len(active) == 0 || hi <= lo {
			break
		}

		useGL = hasPoint && loPoint > loSmooth
		var points int
		if !useGL {
			steps = int(math.Ceil((hi - lo) / (0.5 * sigmaMin)))
			if steps < 2 {
				steps = 2
			}
			points = steps + 1
		} else {
			panels = int(math.Ceil((hi - lo) / sigmaMin))
			if panels < 1 {
				panels = 1
			}
			points = glOrder * panels
		}

		if points <= maxQuadPoints {
			break
		}

		// Exceeded 4096-point budget: collapse the narrowest smooth Gaussian into a point mass.
		sigmas[minIdx] = 0
	}

	raw := make([]float64, n)

	// Smooth quadrature with O(m) prefix/suffix product accumulation.
	if m := len(active); m > 0 && hi > lo {
		cdfs := make([]float64, m)
		pref := make([]float64, m)
		acc := make([]float64, m)

		addPoint := func(u, w float64) {
			for k, idx := range active {
				cdfs[k] = PhiFast((u - means[idx]) / sigmas[idx])
			}
			p := 1.0
			for k := 0; k < m; k++ {
				pref[k] = p
				p *= cdfs[k]
			}
			s := 1.0
			for k := m - 1; k >= 0; k-- {
				idx := active[k]
				prod := pref[k] * s
				if prod > 0 {
					z := (u - means[idx]) / sigmas[idx]
					if math.Abs(z) < 38.0 {
						acc[k] += w * (math.Exp(-0.5*z*z) / sigmas[idx]) * prod
					}
				}
				s *= cdfs[k]
			}
		}

		if !useGL {
			h := (hi - lo) / float64(steps)
			for j := 0; j <= steps; j++ {
				u := lo + float64(j)*h
				w := h
				if j == 0 || j == steps {
					w = 0.5 * h
				}
				addPoint(u, w)
			}
		} else {
			panelW := (hi - lo) / float64(panels)
			halfW := 0.5 * panelW
			for p := 0; p < panels; p++ {
				mid := lo + (float64(p)+0.5)*panelW
				for q := 0; q < glOrder; q++ {
					addPoint(mid+halfW*glNodes[q], halfW*glWeight[q])
				}
			}
		}

		for k, idx := range active {
			raw[idx] = acc[k]
		}
	}

	// Point mass winners achieving loPoint, scaled by sqrt(2*pi) to match the
	// omitted 1/sqrt(2*pi) factor in smooth PDF accumulation.
	if hasPoint {
		ties := 0
		for i := 0; i < n; i++ {
			if sigmas[i] == 0 && means[i] == loPoint {
				ties++
			}
		}
		if ties > 0 {
			prod := 1.0
			for j := 0; j < n; j++ {
				if sigmas[j] > 0 {
					prod *= PhiFast((loPoint - means[j]) / sigmas[j])
				}
			}
			ptWeight := (sqrt2Pi / float64(ties)) * prod
			for i := 0; i < n; i++ {
				if sigmas[i] == 0 && means[i] == loPoint {
					raw[i] = ptWeight
				}
			}
		}
	}

	var sum float64
	for _, v := range raw {
		sum += v
	}
	if sum > 0 && !math.IsNaN(sum) && !math.IsInf(sum, 0) {
		invSum := 1.0 / sum
		for i := range raw {
			raw[i] *= invSum
		}
		return raw, nil
	}

	// Extreme separation fallback: split equally among maximum-mean candidates.
	maxMean := math.Inf(-1)
	for _, m := range means {
		if m > maxMean {
			maxMean = m
		}
	}
	ties := 0
	for _, m := range means {
		if m == maxMean {
			ties++
		}
	}
	if ties > 0 {
		share := 1.0 / float64(ties)
		for i, m := range means {
			if m == maxMean {
				raw[i] = share
			}
		}
	}
	return raw, nil
}

// ApplyExplorationFloor mixes the effective-sample exploration floor into raw
// Best-Prob win probabilities per INV-BP-02:
//
//	floor = min(2.2466300549176235 / max(lambdaPool, 1e-6), 1/N)
//	p_i   = (1 - N*floor)*p_i^best + floor
//
// Guarantees p_i >= floor > 0 and |sum(p_i) - 1| < 1e-9 for all N >= 1.
func ApplyExplorationFloor(probs []float64, lambdaPool float64) (mixed []float64, floor float64) {
	n := len(probs)
	if n == 0 {
		return nil, 0
	}
	lam := lambdaPool
	if math.IsNaN(lam) || lam < MinLambda {
		lam = MinLambda
	}
	invN := 1.0 / float64(n)
	floor = ExplorationFloorConst / lam
	if floor > invN || math.IsNaN(floor) || math.IsInf(floor, 0) {
		floor = invN
	}
	scale := 1.0 - float64(n)*floor
	if scale < 0 {
		scale = 0
	}

	mixed = make([]float64, n)
	var sum float64
	for i, p := range probs {
		v := scale*p + floor
		if v < floor {
			v = floor
		}
		mixed[i] = v
		sum += v
	}
	// Preserve exact conservation to double precision.
	if sum > 0 && math.Abs(sum-1.0) > 1e-15 {
		invSum := 1.0 / sum
		for i := range mixed {
			mixed[i] *= invSum
		}
	}
	return mixed, floor
}

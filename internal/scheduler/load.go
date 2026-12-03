package scheduler

import (
	"math"

	"gonum.org/v1/gonum/mathext"
)

// LoadState represents real-time concurrency load, Digamma queueing slowdown,
// and spill status for a candidate upstream key.
type LoadState struct {
	Active      int
	Limit       int
	Utilization float64
	Slowdown    float64
	Spilled     bool
}

// ComputeLoad evaluates the Jeffreys Beta M/M/1 queueing slowdown factor
// (INV-LOAD-01) and spill flag (INV-LOAD-02):
//
//   - For limit <= 0 (unbounded): Slowdown = 1.0, Spilled = false.
//   - For limit > 0: clamping a' = clamp(active, 0, L),
//     S(a, L) = exp(psi(L + 1) - psi(L - a' + 0.5)),
//     Spilled = (active >= limit).
func ComputeLoad(active, limit int) LoadState {
	if active < 0 {
		active = 0
	}
	if limit <= 0 {
		return LoadState{
			Active:      active,
			Limit:       limit,
			Utilization: 0,
			Slowdown:    1.0,
			Spilled:     false,
		}
	}

	spilled := active >= limit
	clamped := float64(active)
	L := float64(limit)
	if clamped > L {
		clamped = L
	}

	util := (clamped + 0.5) / (L + 1.0)
	slowdown := math.Exp(mathext.Digamma(L+1.0) - mathext.Digamma(L-clamped+0.5))

	return LoadState{
		Active:      active,
		Limit:       limit,
		Utilization: util,
		Slowdown:    slowdown,
		Spilled:     spilled,
	}
}

// SoftQuotaFactor returns a smooth load damping multiplier in [0.05, 1.0] for
// manual-mode intra-tier proportional weighting. Idle keys (active == 0) or
// unbounded keys (limit <= 0) receive factor 1.0.
func SoftQuotaFactor(active, limit int) float64 {
	if limit <= 0 || active <= 0 {
		return 1.0
	}
	if active >= limit {
		return 0.05
	}
	f := float64(limit-active) / float64(limit)
	if f < 0.05 {
		return 0.05
	}
	return f
}

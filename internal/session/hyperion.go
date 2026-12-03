package session

import (
	"math"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	// StickyMinTokens is the minimum estimated input token threshold above
	// which hot prefix caches are protected from exploratory switching.
	StickyMinTokens = 12000

	// StickyMinRetention is the minimum estimated KV cache retention ratio
	// required to preserve prefix stickiness.
	StickyMinRetention = 0.25

	// StickyMaxFailureRate is the upper bound on estimated failure rate p_f
	// above which stickiness is immediately abandoned to prevent tail damage.
	StickyMaxFailureRate = 0.36

	// anthropic1hStretch scales Anthropic's 5-minute cliff curve onto a 1-hour
	// extended prompt cache TTL window (3600s / 300s = 12).
	anthropic1hStretch = 12.0
)

// Empirical 13-bucket KV cache retention decay curves indexed by idle seconds.
var (
	retentionBuckets = [13]float64{
		10, 45, 90, 150, 210, 270, 330, 420, 540, 750, 1350, 2700, 4800,
	}
	anthropicRetention = [13]float64{
		1.00, 0.99, 0.97, 0.94, 0.89, 0.78, 0.45, 0.20, 0.12, 0.08, 0.04, 0.02, 0.01,
	}
	openaiRetention = [13]float64{
		1.00, 0.98, 0.95, 0.92, 0.88, 0.84, 0.80, 0.75, 0.70, 0.62, 0.48, 0.30, 0.15,
	}
	geminiRetention = [13]float64{
		1.00, 0.97, 0.93, 0.88, 0.82, 0.72, 0.55, 0.38, 0.25, 0.15, 0.07, 0.03, 0.01,
	}
)

// NormalizeVendor maps vendor names, model hints, or protocol identifiers to
// one of "anthropic", "openai", "gemini", or "default".
func NormalizeVendor(vendor string) string {
	v := strings.ToLower(strings.TrimSpace(vendor))
	switch {
	case v == "anthropic" || strings.Contains(v, "claude"):
		return "anthropic"
	case v == "openai" || v == "openai_chat" || v == "openai_responses" || strings.HasPrefix(v, "gpt") || strings.HasPrefix(v, "o1") || strings.HasPrefix(v, "o3") || strings.HasPrefix(v, "o4"):
		return "openai"
	case v == "gemini" || v == "google" || strings.Contains(v, "gemini"):
		return "gemini"
	default:
		return "default"
	}
}

// VendorFromProtocol derives the vendor family from a domain.Protocol.
func VendorFromProtocol(p domain.Protocol) string {
	switch p {
	case domain.ProtocolAnthropic:
		return "anthropic"
	case domain.ProtocolOpenAIChat, domain.ProtocolOpenAIResponses:
		return "openai"
	case domain.ProtocolGemini:
		return "gemini"
	default:
		return "default"
	}
}

// Retention computes the estimated vendor KV cache retention probability
// q_vendor(idle) in [0, 1].
//   - Anthropic follows the 5-minute cliff curve (270s=0.78 -> 330s=0.45 -> 420s=0.20),
//     stretched 12x when extended1h is set.
//   - OpenAI exhibits long-tail retention (4800s=0.15).
//   - Gemini follows an intermediate 13-bucket decay curve.
//   - Unknown/default vendors use the power law (1 + (t/1200)^1.35)^-1.
func Retention(vendor string, idle time.Duration, extended1h bool) float64 {
	sec := idle.Seconds()
	if sec <= 0 || math.IsNaN(sec) {
		return 1.0
	}

	switch NormalizeVendor(vendor) {
	case "anthropic":
		if extended1h {
			sec /= anthropic1hStretch
		}
		return interpCurve(sec, &anthropicRetention)
	case "openai":
		return interpCurve(sec, &openaiRetention)
	case "gemini":
		return interpCurve(sec, &geminiRetention)
	default:
		return 1.0 / (1.0 + math.Pow(sec/1200.0, 1.35))
	}
}

func interpCurve(sec float64, vals *[13]float64) float64 {
	if sec <= retentionBuckets[0] {
		return vals[0]
	}
	last := len(retentionBuckets) - 1
	if sec >= retentionBuckets[last] {
		// Beyond 4800s, decay smoothly from the tail bucket value toward 0.
		if sec == retentionBuckets[last] {
			return vals[last]
		}
		return vals[last] * math.Exp(-(sec-retentionBuckets[last])/3600.0)
	}
	for i := 0; i < last; i++ {
		if sec <= retentionBuckets[i+1] {
			t0, t1 := retentionBuckets[i], retentionBuckets[i+1]
			v0, v1 := vals[i], vals[i+1]
			frac := (sec - t0) / (t1 - t0)
			return v0 + frac*(v1-v0)
		}
	}
	return vals[last]
}

// ShouldKeepSticky implements the Hyperion cache sticky vs. switch adjudication
// rule (INV-AFFIN-02 & INV-AFFIN-03):
//   - Immediately abandons stickiness if the bound key is model-blocked, in
//     cooldown, outlier-ejected, in risky/banned tier, spilled, or has
//     estimated failure rate p_f > 0.36.
//   - Preserves OpenAI Responses previous_response_id pins ("response_pin")
//     whenever the bound key passes all health/load/failure checks.
//   - Protects large hot prefix sessions ("prefix_affinity") when
//     estInputTokens > 12000 and EstRetention >= 0.25.
func ShouldKeepSticky(match domain.AffinityMatch, estInputTokens int, keyHealth domain.HealthView, estFailureRate float64, spilled bool) bool {
	if match.KeyID == "" {
		return false
	}

	// Decisive break-sticky loss prevention guards.
	if spilled {
		return false
	}
	if estFailureRate > StickyMaxFailureRate {
		return false
	}
	if keyHealth.IsModelBlocked || keyHealth.OutlierEjected || keyHealth.CooldownRemainingSec > 0 {
		return false
	}
	if keyHealth.Tier != domain.TierHealthy && keyHealth.Tier != domain.TierWarm {
		return false
	}

	// OpenAI Responses previous_response_id strong continuation.
	if match.Kind == "response_pin" {
		return true
	}

	// Prefix cache affinity: protect large warm contexts from exploratory switching.
	return estInputTokens > StickyMinTokens && match.EstRetention >= StickyMinRetention
}

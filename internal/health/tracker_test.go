package health

import (
	"context"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

func TestINV_HEALTH_01_KeyModelIsolation(t *testing.T) {
	tr := NewTrackerWithJitter(func() time.Duration { return 0 })
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	tr.RecordFailure("k1", "claude-opus-4", domain.ErrClassModelUnavailable, 404, 0, t0)

	// Blocked model must be isolated for 1 hour with EffectiveLimit=0.
	hvBlocked := tr.Evaluate("k1", "claude-opus-4", 10, t0.Add(10*time.Minute))
	if !hvBlocked.IsModelBlocked {
		t.Fatalf("expected claude-opus-4 to be model-blocked")
	}
	if hvBlocked.Tier != domain.TierBanned || hvBlocked.EffectiveLimit != 0 {
		t.Fatalf("expected TierBanned/limit=0 for blocked model, got tier=%s limit=%d", hvBlocked.Tier, hvBlocked.EffectiveLimit)
	}
	if len(hvBlocked.BlockedModels) != 1 || hvBlocked.BlockedModels[0] != "claude-opus-4" {
		t.Fatalf("unexpected BlockedModels: %v", hvBlocked.BlockedModels)
	}

	// Same key on another model must remain 100% healthy and unaffected.
	hvOther := tr.Evaluate("k1", "claude-sonnet-4", 10, t0.Add(10*time.Minute))
	if hvOther.IsModelBlocked || hvOther.Tier != domain.TierHealthy || hvOther.Score != 100 || hvOther.EffectiveLimit != 10 {
		t.Fatalf("other model on same key must stay unaffected: %+v", hvOther)
	}

	// LastResort MUST NOT bypass Key×Model isolation.
	candBlocked := domain.Candidate{
		Key:           &domain.UpstreamKey{ID: "k1", MaxConcurrency: 10},
		UpstreamModel: "claude-opus-4",
	}
	if _, ok := tr.SelectLastResort([]domain.Candidate{candBlocked}, t0.Add(10*time.Minute)); ok {
		t.Fatalf("LastResort must never select a model-blocked candidate")
	}

	// If another key k2 is only in global 429 cooldown, LastResort picks k2 and skips k1.
	tr.RecordFailure("k2", "claude-opus-4", domain.ErrClassRateLimit, 429, 0, t0)
	candCooldown := domain.Candidate{
		Key:           &domain.UpstreamKey{ID: "k2", MaxConcurrency: 10},
		UpstreamModel: "claude-opus-4",
	}
	got, ok := tr.SelectLastResort([]domain.Candidate{candBlocked, candCooldown}, t0.Add(5*time.Second))
	if !ok || got.Key.ID != "k2" {
		t.Fatalf("expected LastResort to select cooled-down k2 instead of model-blocked k1, got ok=%v cand=%+v", ok, got)
	}

	// After 1 hour, model block expires automatically.
	hvExpired := tr.Evaluate("k1", "claude-opus-4", 10, t0.Add(time.Hour+time.Second))
	if hvExpired.IsModelBlocked || hvExpired.Tier != domain.TierHealthy || hvExpired.EffectiveLimit != 10 {
		t.Fatalf("expected model block to expire after 1h, got %+v", hvExpired)
	}
}

func TestINV_HEALTH_02_LinearDecayScoringAndFourTiers(t *testing.T) {
	tr := NewTrackerWithJitter(func() time.Duration { return 0 })
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	// Fresh key: 100, healthy, full concurrency L=10.
	hv0 := tr.Evaluate("k1", "gpt-5", 10, t0)
	if hv0.Score != 100 || hv0.Tier != domain.TierHealthy || hv0.EffectiveLimit != 10 {
		t.Fatalf("unexpected initial view: %+v", hv0)
	}

	// client_invalid MUST NOT deduct health score or streak.
	tr.RecordFailure("k1", "gpt-5", domain.ErrClassClientInvalid, 400, 0, t0)
	hvClientErr := tr.Evaluate("k1", "gpt-5", 10, t0)
	if hvClientErr.Score != 100 || hvClientErr.Tier != domain.TierHealthy {
		t.Fatalf("client_invalid must not affect health: %+v", hvClientErr)
	}

	// Single 5xx: -12 (15m) + FailStreak -6 = 82 -> warm, limit max(1, 10/2)=5.
	tr.RecordFailure("k1", "gpt-5", domain.ErrClassServerOrTransport, 502, 0, t0)
	hv5xx := tr.Evaluate("k1", "gpt-5", 10, t0)
	if math.Abs(hv5xx.Score-82.0) > 1e-6 || hv5xx.Tier != domain.TierWarm || hv5xx.EffectiveLimit != 5 {
		t.Fatalf("expected score=82 warm limit=5 after 1x 5xx, got %+v", hv5xx)
	}

	// Halfway through 15m linear recovery (7.5m): -6 (decayed 5xx) - 6 (streak) = 88 -> healthy.
	hvHalf := tr.Evaluate("k1", "gpt-5", 10, t0.Add(7*time.Minute+30*time.Second))
	if math.Abs(hvHalf.Score-88.0) > 1e-6 || hvHalf.Tier != domain.TierHealthy || hvHalf.EffectiveLimit != 10 {
		t.Fatalf("expected score=88 healthy at 7.5m linear decay, got %+v", hvHalf)
	}

	// Two timeouts on k2: 2*(-18) + streak(-12) = -48 -> 52 -> risky (<60), limit=1.
	tr.RecordFailure("k2", "gpt-5", domain.ErrClassServerOrTransport, 504, 0, t0)
	tr.RecordFailure("k2", "gpt-5", domain.ErrClassServerOrTransport, 0, 0, t0)
	hvRisky := tr.Evaluate("k2", "gpt-5", 10, t0)
	if math.Abs(hvRisky.Score-52.0) > 1e-6 || hvRisky.Tier != domain.TierRisky || hvRisky.EffectiveLimit != 1 {
		t.Fatalf("expected score=52 risky limit=1 after 2 timeouts, got %+v", hvRisky)
	}

	// FailStreak cap at -24 verified: 5x 5xx (after 15m decay of all 5xx penalties) -> 100 - 24 = 76.
	for i := 0; i < 6; i++ {
		tr.RecordFailure("k3", "gpt-5", domain.ErrClassServerOrTransport, 500, 0, t0)
	}
	// Evaluate at t0+20m when both 15m penalty and 30s outlier ejection have expired, leaving only capped FailStreak (-24).
	hvCap := tr.Evaluate("k3", "gpt-5", 10, t0.Add(20*time.Minute))
	if math.Abs(hvCap.Score-76.0) > 1e-6 || hvCap.Tier != domain.TierWarm {
		t.Fatalf("expected score=76 (FailStreak capped at -24) after penalty expiry, got %+v", hvCap)
	}

	// 429 during cooldown -> banned, limit=0; after 15s cooldown -> score ~72 (warm), after 30m -> ~83.
	tr.RecordFailure("k4", "gpt-5", domain.ErrClassRateLimit, 429, 0, t0)
	hvBanned := tr.Evaluate("k4", "gpt-5", 10, t0.Add(5*time.Second))
	if hvBanned.Tier != domain.TierBanned || hvBanned.EffectiveLimit != 0 {
		t.Fatalf("expected banned limit=0 during 429 cooldown, got %+v", hvBanned)
	}
	hvAfterCD := tr.Evaluate("k4", "gpt-5", 10, t0.Add(30*time.Minute))
	// 100 - 22*(0.5) - 6 = 83 -> warm
	if math.Abs(hvAfterCD.Score-83.0) > 1e-6 || hvAfterCD.Tier != domain.TierWarm {
		t.Fatalf("expected score=83 warm at 30m after 429, got %+v", hvAfterCD)
	}

	// 401 (-50/24h): at 12h (after 6h cooldown expired), score = 100 - 25 - 6 = 69 (warm).
	tr.RecordFailure("k5", "gpt-5", domain.ErrClassAuth, 401, 0, t0)
	hvAuth12h := tr.Evaluate("k5", "gpt-5", 10, t0.Add(12*time.Hour))
	if math.Abs(hvAuth12h.Score-69.0) > 1e-6 || hvAuth12h.Tier != domain.TierWarm {
		t.Fatalf("expected score=69 warm at 12h after 401, got %+v", hvAuth12h)
	}
}

func TestINV_HEALTH_03_LadderCooldownAndRetryAfter(t *testing.T) {
	tr := NewTrackerWithJitter(func() time.Duration { return 0 })
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	// 401 first offense -> 6h cooldown; repeat within 24h -> 24h cooldown.
	tr.RecordFailure("k-auth", "m", domain.ErrClassAuth, 401, 0, t0)
	hv1 := tr.Evaluate("k-auth", "m", 10, t0)
	if hv1.CooldownUntil.Sub(t0) != 6*time.Hour {
		t.Fatalf("expected 6h first auth cooldown, got %v", hv1.CooldownUntil.Sub(t0))
	}
	tRepeat := t0.Add(7 * time.Hour)
	tr.RecordFailure("k-auth", "m", domain.ErrClassAuth, 403, 0, tRepeat)
	hv2 := tr.Evaluate("k-auth", "m", 10, tRepeat)
	if hv2.CooldownUntil.Sub(tRepeat) != 24*time.Hour {
		t.Fatalf("expected 24h repeat auth cooldown within 24h, got %v", hv2.CooldownUntil.Sub(tRepeat))
	}

	// 402 -> 30m cooldown.
	tr.RecordFailure("k-pay", "m", domain.ErrClassPayment, 402, 0, t0)
	hvPay := tr.Evaluate("k-pay", "m", 10, t0)
	if hvPay.CooldownUntil.Sub(t0) != 30*time.Minute {
		t.Fatalf("expected 30m payment cooldown, got %v", hvPay.CooldownUntil.Sub(t0))
	}

	// 429 exponential ladder: 15s -> 30s -> 60s -> 120s -> 240s -> 300s (cap).
	expected := []time.Duration{
		15 * time.Second,
		30 * time.Second,
		60 * time.Second,
		120 * time.Second,
		240 * time.Second,
		300 * time.Second,
		300 * time.Second,
	}
	cur := t0
	for i, want := range expected {
		tr.RecordFailure("k-rl", "m", domain.ErrClassRateLimit, 429, 0, cur)
		hv := tr.Evaluate("k-rl", "m", 10, cur)
		if got := hv.CooldownUntil.Sub(cur); got != want {
			t.Fatalf("step %d: expected 429 cooldown %v, got %v", i+1, want, got)
		}
		cur = cur.Add(want + time.Second)
	}

	// Single success immediately clears backoff level back to 15s.
	tr.RecordSuccess("k-rl", "m", 120, cur)
	tr.RecordFailure("k-rl", "m", domain.ErrClassRateLimit, 429, 0, cur.Add(time.Second))
	hvReset := tr.Evaluate("k-rl", "m", 10, cur.Add(time.Second))
	if got := hvReset.CooldownUntil.Sub(cur.Add(time.Second)); got != 15*time.Second {
		t.Fatalf("expected 429 cooldown to reset to 15s after success, got %v", got)
	}

	// Retry-After overrides smaller exponential backoff and is capped at 300s.
	tr.RecordFailure("k-ra", "m", domain.ErrClassRateLimit, 429, 45*time.Second, t0)
	if got := tr.Evaluate("k-ra", "m", 10, t0).CooldownUntil.Sub(t0); got != 45*time.Second {
		t.Fatalf("expected Retry-After 45s to be honored, got %v", got)
	}
	tr.RecordFailure("k-ra2", "m", domain.ErrClassRateLimit, 429, 900*time.Second, t0)
	if got := tr.Evaluate("k-ra2", "m", 10, t0).CooldownUntil.Sub(t0); got != 300*time.Second {
		t.Fatalf("expected Retry-After 900s to be capped at 300s, got %v", got)
	}
}

func TestINV_HEALTH_04_OutlierEjectionAndPoolCap(t *testing.T) {
	tr := NewTrackerWithJitter(func() time.Duration { return 500 * time.Millisecond })
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	// 4 consecutive 5xx must NOT eject yet; 5th triggers 30s + 500ms jitter.
	for i := 0; i < 4; i++ {
		tr.RecordFailure("k1", "m", domain.ErrClassServerOrTransport, 502, 0, t0)
	}
	if tr.Evaluate("k1", "m", 10, t0).OutlierEjected {
		t.Fatalf("must not eject after only 4 consecutive 5xx")
	}
	tr.RecordFailure("k1", "m", domain.ErrClassServerOrTransport, 502, 0, t0)
	hv1 := tr.Evaluate("k1", "m", 10, t0)
	if !hv1.OutlierEjected || hv1.OutlierUntil.Sub(t0) != 30*time.Second+500*time.Millisecond {
		t.Fatalf("expected 30.5s first outlier ejection, got %+v", hv1)
	}

	// Second ejection escalates to 60s + jitter.
	tNext := t0.Add(35 * time.Second)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1", "m", domain.ErrClassFake200EmptyStream, 200, 0, tNext)
	}
	hv2 := tr.Evaluate("k1", "m", 10, tNext)
	if !hv2.OutlierEjected || hv2.OutlierUntil.Sub(tNext) != 60*time.Second+500*time.Millisecond {
		t.Fatalf("expected 60.5s second outlier ejection, got %+v", hv2)
	}

	// Pool of 10 keys, maxPct=10 -> maxAllowed = max(1, 10*10/100) = 1.
	// Eject 3 keys with staggered expiry times: p1 (earliest), p2 (middle), p3 (latest).
	trPool := NewTrackerWithJitter(func() time.Duration { return 0 })
	var cands []domain.Candidate
	for i := 1; i <= 10; i++ {
		id := string(rune('a' + i - 1))
		cands = append(cands, domain.Candidate{
			Key:           &domain.UpstreamKey{ID: id, MaxConcurrency: 10},
			UpstreamModel: "m",
		})
	}
	ejectAt := func(id string, at time.Time) {
		for i := 0; i < 5; i++ {
			trPool.RecordFailure(id, "m", domain.ErrClassServerOrTransport, 503, 0, at)
		}
	}
	ejectAt("a", t0)                     // expires t0+30s (earliest)
	ejectAt("b", t0.Add(5*time.Second))  // expires t0+35s (middle)
	ejectAt("c", t0.Add(10*time.Second)) // expires t0+40s (latest)

	checkTime := t0.Add(12 * time.Second)
	released := trPool.ApplyOutlierCap(cands, 10, checkTime)
	if len(released) != 2 || !released["a"] || !released["b"] || released["c"] {
		t.Fatalf("expected earliest 2 keys (a,b) released and latest (c) kept ejected, got %v", released)
	}

	// Verify LastResort chooses soonest recovering when all keys are cooled down.
	trAll := NewTrackerWithJitter(func() time.Duration { return 0 })
	trAll.RecordFailure("k-slow", "m", domain.ErrClassRateLimit, 429, 120*time.Second, t0)
	trAll.RecordFailure("k-fast", "m", domain.ErrClassRateLimit, 429, 20*time.Second, t0)
	best, ok := trAll.SelectLastResort([]domain.Candidate{
		{Key: &domain.UpstreamKey{ID: "k-slow"}, UpstreamModel: "m"},
		{Key: &domain.UpstreamKey{ID: "k-fast"}, UpstreamModel: "m"},
	}, t0.Add(5*time.Second))
	if !ok || best.Key.ID != "k-fast" {
		t.Fatalf("expected LastResort to pick soonest-recovering k-fast, got ok=%v best=%+v", ok, best)
	}
}

func TestINV_HEALTH_05_RealTrafficOverridesProbeAndProber(t *testing.T) {
	tr := NewTrackerWithJitter(func() time.Duration { return 0 })
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	// Case 1: Probe fails at t0 -> banned; real traffic succeeds at t0+5s -> immediately healthy!
	tr.RecordProbeResult("k1", "m", false, 50, t0)
	if tr.Evaluate("k1", "m", 10, t0.Add(1*time.Second)).Tier != domain.TierBanned {
		t.Fatalf("expected k1 banned after probe failure")
	}
	tr.RecordSuccess("k1", "m", 80, t0.Add(5*time.Second))
	hv := tr.Evaluate("k1", "m", 10, t0.Add(5*time.Second))
	if hv.Tier != domain.TierHealthy || hv.Score != 100 || !hv.CooldownUntil.IsZero() {
		t.Fatalf("real traffic success after probe failure must immediately restore healthy state, got %+v", hv)
	}

	// Case 2: Out-of-order stale probe failure (timestamp < real traffic success) must be ignored.
	tr.RecordProbeResult("k1", "m", false, 50, t0.Add(3*time.Second))
	hvAfterStale := tr.Evaluate("k1", "m", 10, t0.Add(6*time.Second))
	if hvAfterStale.Tier != domain.TierHealthy || hvAfterStale.Score != 100 {
		t.Fatalf("stale probe failure older than real traffic success must be ignored, got %+v", hvAfterStale)
	}

	// Case 3: Background Prober.RunOnce probes cooled-down key and clears cooldown on success.
	now := time.Now()
	tr.RecordFailure("k-cooled", "claude-sonnet-4", domain.ErrClassRateLimit, 429, 60*time.Second, now)
	if tr.Evaluate("k-cooled", "claude-sonnet-4", 10, now).Tier != domain.TierBanned {
		t.Fatalf("expected k-cooled banned before probe")
	}

	var probed atomic.Int32
	up := &domain.Upstream{
		ID:         "up1",
		Protocol:   domain.ProtocolAnthropic,
		ProbeModel: "claude-sonnet-4",
		Enabled:    true,
	}
	key := &domain.UpstreamKey{ID: "k-cooled", UpstreamID: "up1", Enabled: true}
	prober := NewProber(
		tr,
		func(keyID string) (*domain.Upstream, *domain.UpstreamKey, bool) {
			if keyID == "k-cooled" {
				return up, key, true
			}
			return nil, nil, false
		},
		func(_ context.Context, _ *domain.Upstream, _ *domain.UpstreamKey, _ string) (bool, float64, error) {
			probed.Add(1)
			return true, 42.0, nil
		},
		DefaultProbeInterval,
	)

	prober.RunOnce(context.Background())
	if probed.Load() != 1 {
		t.Fatalf("expected prober to probe cooled-down key once, got %d", probed.Load())
	}
	hvRecovered := tr.Evaluate("k-cooled", "claude-sonnet-4", 10, time.Now())
	if hvRecovered.Tier != domain.TierHealthy || !hvRecovered.CooldownUntil.IsZero() {
		t.Fatalf("expected successful probe to clear cooldown immediately, got %+v", hvRecovered)
	}

	// Case 4: Failed background probe respects key.ModelAllowlist and must NOT extend CooldownUntil or stack penalties.
	tFail := time.Now()
	tr.RecordFailure("k-fail-probe", "gpt-6-astra", domain.ErrClassRateLimit, 429, 25*time.Second, tFail)
	beforeHV := tr.Evaluate("k-fail-probe", "gpt-6-astra", 10, tFail)
	var chosenModel string
	upAllow := &domain.Upstream{
		ID:              "up2",
		Protocol:        domain.ProtocolOpenAIResponses,
		SupportedModels: []string{"gpt-5.6-sol", "gpt-6-astra"},
		Enabled:         true,
	}
	keyAllow := &domain.UpstreamKey{
		ID:             "k-fail-probe",
		UpstreamID:     "up2",
		ModelAllowlist: []string{"gpt-6-astra"},
		Enabled:        true,
	}
	failProber := NewProber(
		tr,
		func(keyID string) (*domain.Upstream, *domain.UpstreamKey, bool) {
			if keyID == "k-fail-probe" {
				return upAllow, keyAllow, true
			}
			return nil, nil, false
		},
		func(_ context.Context, _ *domain.Upstream, _ *domain.UpstreamKey, m string) (bool, float64, error) {
			chosenModel = m
			return false, 18.0, nil
		},
		DefaultProbeInterval,
	)
	failProber.RunOnce(context.Background())
	if chosenModel != "gpt-6-astra" {
		t.Fatalf("expected prober to choose key allowlist model gpt-6-astra, got %q", chosenModel)
	}
	afterHV := tr.Evaluate("k-fail-probe", "gpt-6-astra", 10, tFail)
	if !afterHV.CooldownUntil.Equal(beforeHV.CooldownUntil) || afterHV.Score != beforeHV.Score {
		t.Fatalf("failed background probe must not extend cooldown or stack extra penalties: before=%+v after=%+v", beforeHV, afterHV)
	}
}

func TestTrackerSnapshotRestoreZstd(t *testing.T) {
	tr := NewTrackerWithJitter(func() time.Duration { return 0 })
	now := time.Now()

	tr.RecordFailure("k-model", "claude-opus-4", domain.ErrClassModelUnavailable, 404, 0, now)
	tr.RecordFailure("k-rl", "gpt-5", domain.ErrClassRateLimit, 429, 120*time.Second, now)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k-out", "gpt-5", domain.ErrClassServerOrTransport, 503, 0, now)
	}

	blob, err := tr.SnapshotBytes()
	if err != nil || len(blob) == 0 {
		t.Fatalf("SnapshotBytes failed: err=%v len=%d", err, len(blob))
	}

	tr2 := NewTrackerWithJitter(func() time.Duration { return 0 })
	if err := tr2.RestoreBytes(blob); err != nil {
		t.Fatalf("RestoreBytes failed: %v", err)
	}

	if !tr2.Evaluate("k-model", "claude-opus-4", 10, now.Add(time.Second)).IsModelBlocked {
		t.Fatalf("expected model block preserved after restore")
	}
	if tr2.Evaluate("k-rl", "gpt-5", 10, now.Add(time.Second)).Tier != domain.TierBanned {
		t.Fatalf("expected rate-limit cooldown preserved after restore")
	}
	if !tr2.Evaluate("k-out", "gpt-5", 10, now.Add(time.Second)).OutlierEjected {
		t.Fatalf("expected outlier ejection preserved after restore")
	}

	tr2.ResetKey("k-rl")
	if tr2.Evaluate("k-rl", "gpt-5", 10, now.Add(time.Second)).Tier != domain.TierHealthy {
		t.Fatalf("expected ResetKey to clear state")
	}
}

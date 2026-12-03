package health

import (
	"encoding/json"
	"math/rand/v2"
	"sort"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	initialHealthScore = 100.0

	penaltyAuthPoints    = 50.0
	penaltyAuthWindowSec = 24 * 3600

	penaltyRateLimitPoints    = 22.0
	penaltyRateLimitWindowSec = 3600

	penaltyPaymentPoints    = 22.0
	penaltyPaymentWindowSec = 3600

	penaltyTimeoutPoints    = 18.0
	penaltyTimeoutWindowSec = 15 * 60

	penaltyServerPoints    = 12.0
	penaltyServerWindowSec = 15 * 60

	penaltyFailStreakPerFail = 6.0
	penaltyFailStreakCap     = 24.0

	tierHealthyMin = 85.0
	tierWarmMin    = 60.0

	modelBlockDuration        = 1 * time.Hour
	authCooldownFirst         = 6 * time.Hour
	authCooldownRepeat        = 24 * time.Hour
	authRepeatWindow          = 24 * time.Hour
	paymentCooldown           = 30 * time.Minute
	rateLimitBaseCooldown     = 15 * time.Second
	rateLimitMaxCooldown      = 300 * time.Second
	outlierConsecutiveThresh  = 5
	outlierBaseDuration       = 30 * time.Second
	outlierMaxDuration        = 300 * time.Second
	outlierMaxJitter          = 1 * time.Second
	probeFailCooldown         = 2 * time.Minute
	defaultOutlierMaxPct      = 10
	maxRetainedPenaltyEntries = 256
)

type penaltyEvent struct {
	Points    float64   `json:"points"`
	WindowSec float64   `json:"window_sec"`
	At        time.Time `json:"at"`
	Source    string    `json:"source"` // "traffic" | "probe"
}

type keyState struct {
	Penalties            []penaltyEvent       `json:"penalties,omitempty"`
	FailStreak           int                  `json:"fail_streak,omitempty"`
	Consecutive5xx       int                  `json:"consecutive_5xx,omitempty"`
	RateLimitLevel       int                  `json:"rate_limit_level,omitempty"`
	OutlierEjectionCount int                  `json:"outlier_ejection_count,omitempty"`
	CooldownUntil        time.Time            `json:"cooldown_until,omitempty"`
	OutlierUntil         time.Time            `json:"outlier_until,omitempty"`
	LastAuthFailAt       time.Time            `json:"last_auth_fail_at,omitempty"`
	LastProbeFailAt      time.Time            `json:"last_probe_fail_at,omitempty"`
	LastRealSuccessAt    time.Time            `json:"last_real_success_at,omitempty"`
	ModelBlockedUntil    map[string]time.Time `json:"model_blocked_until,omitempty"`
}

// Tracker implements domain.HealthProvider with orthogonal Key×Model isolation,
// 100-point linear time-decay scoring, ladder cooldowns, Envoy outlier ejection
// with pool-level anti-avalanche cap, and real-traffic recovery precedence over probes.
type Tracker struct {
	mu       sync.RWMutex
	keys     map[string]*keyState
	jitterFn func() time.Duration
}

var _ domain.HealthProvider = (*Tracker)(nil)

// NewTracker creates a new health state tracker with default [0, 1s) outlier jitter.
func NewTracker() *Tracker {
	return &Tracker{
		keys: make(map[string]*keyState),
		jitterFn: func() time.Duration {
			return time.Duration(rand.Int64N(int64(outlierMaxJitter)))
		},
	}
}

// NewTrackerWithJitter creates a Tracker with a custom jitter generator (useful in tests).
func NewTrackerWithJitter(jitterFn func() time.Duration) *Tracker {
	tr := NewTracker()
	if jitterFn != nil {
		tr.jitterFn = jitterFn
	}
	return tr
}

func (t *Tracker) getOrCreateLocked(keyID string) *keyState {
	st, ok := t.keys[keyID]
	if !ok {
		st = &keyState{}
		t.keys[keyID] = st
	}
	return st
}

// Evaluate computes a point-in-time read-only HealthView for (keyID, model).
func (t *Tracker) Evaluate(keyID, model string, maxConc int, now time.Time) domain.HealthView {
	if now.IsZero() {
		now = time.Now()
	}

	t.mu.RLock()
	st := t.keys[keyID]
	if st == nil {
		t.mu.RUnlock()
		return domain.HealthView{
			Score:          initialHealthScore,
			Tier:           domain.TierHealthy,
			EffectiveLimit: maxConc,
		}
	}

	score := initialHealthScore
	for _, p := range st.Penalties {
		if p.WindowSec <= 0 || p.Points <= 0 {
			continue
		}
		elapsed := now.Sub(p.At).Seconds()
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed < p.WindowSec {
			score -= p.Points * (1.0 - elapsed/p.WindowSec)
		}
	}
	if st.FailStreak > 0 {
		streakPenalty := float64(st.FailStreak) * penaltyFailStreakPerFail
		if streakPenalty > penaltyFailStreakCap {
			streakPenalty = penaltyFailStreakCap
		}
		score -= streakPenalty
	}
	if score < 0 {
		score = 0
	}
	if score > initialHealthScore {
		score = initialHealthScore
	}

	var blockedModels []string
	isModelBlocked := false
	for m, until := range st.ModelBlockedUntil {
		if until.After(now) {
			blockedModels = append(blockedModels, m)
			if model != "" && m == model {
				isModelBlocked = true
			}
		}
	}
	sort.Strings(blockedModels)

	inCooldown := st.CooldownUntil.After(now)
	var cooldownUntil time.Time
	if inCooldown {
		cooldownUntil = st.CooldownUntil
	}

	outlierEjected := st.OutlierUntil.After(now)
	var outlierUntil time.Time
	if outlierEjected {
		outlierUntil = st.OutlierUntil
	}
	t.mu.RUnlock()

	var latestUntil time.Time
	if cooldownUntil.After(latestUntil) {
		latestUntil = cooldownUntil
	}
	if outlierUntil.After(latestUntil) {
		latestUntil = outlierUntil
	}
	cooldownRemSec := 0
	if latestUntil.After(now) {
		rem := latestUntil.Sub(now)
		cooldownRemSec = int((rem + time.Second - 1) / time.Second)
	}

	var tier domain.HealthTier
	var effLimit int
	switch {
	case isModelBlocked || inCooldown || outlierEjected:
		tier = domain.TierBanned
		effLimit = 0
	case score >= tierHealthyMin:
		tier = domain.TierHealthy
		effLimit = maxConc
	case score >= tierWarmMin:
		tier = domain.TierWarm
		if maxConc > 0 {
			effLimit = maxConc / 2
			if effLimit < 1 {
				effLimit = 1
			}
		}
	default:
		tier = domain.TierRisky
		effLimit = 1
	}

	return domain.HealthView{
		Score:                score,
		Tier:                 tier,
		EffectiveLimit:       effLimit,
		CooldownUntil:        cooldownUntil,
		CooldownRemainingSec: cooldownRemSec,
		OutlierEjected:       outlierEjected,
		OutlierUntil:         outlierUntil,
		BlockedModels:        blockedModels,
		IsModelBlocked:       isModelBlocked,
	}
}

// RecordSuccess records a successful real business request for (keyID, model).
// It clears active cooldowns, outlier ejections, fail streaks, and rate-limit backoff.
// Per INV-HEALTH-05, if this real traffic success occurs after a probe failure,
// the key is immediately restored to healthy state.
func (t *Tracker) RecordSuccess(keyID, model string, _ float64, now time.Time) {
	if keyID == "" {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	st := t.getOrCreateLocked(keyID)
	if now.After(st.LastRealSuccessAt) {
		st.LastRealSuccessAt = now
	}
	st.FailStreak = 0
	st.Consecutive5xx = 0
	st.RateLimitLevel = 0
	st.OutlierEjectionCount = 0
	st.CooldownUntil = time.Time{}
	st.OutlierUntil = time.Time{}

	if model != "" && len(st.ModelBlockedUntil) > 0 {
		delete(st.ModelBlockedUntil, model)
	}

	if !st.LastProbeFailAt.IsZero() && !now.Before(st.LastProbeFailAt) {
		st.LastProbeFailAt = time.Time{}
		st.Penalties = nil
	} else {
		pruneExpiredPenaltiesLocked(st, now)
	}
	pruneExpiredModelsLocked(st, now)
}

// RecordFailure records a classified upstream failure for (keyID, model).
func (t *Tracker) RecordFailure(keyID, model string, cls domain.ErrorClass, statusCode int, retryAfter time.Duration, now time.Time) {
	if keyID == "" {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}

	switch cls {
	case domain.ErrClassNone, domain.ErrClassClientInvalid:
		// Client-side invalid payloads never degrade upstream key health.
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	st := t.getOrCreateLocked(keyID)
	pruneExpiredPenaltiesLocked(st, now)
	pruneExpiredModelsLocked(st, now)

	switch cls {
	case domain.ErrClassModelUnavailable:
		// INV-HEALTH-01: isolate only (keyID, model) for 1h without penalizing other models.
		if model != "" {
			if st.ModelBlockedUntil == nil {
				st.ModelBlockedUntil = make(map[string]time.Time)
			}
			st.ModelBlockedUntil[model] = maxTime(st.ModelBlockedUntil[model], now.Add(modelBlockDuration))
		}
		return

	case domain.ErrClassAuth:
		appendPenaltyLocked(st, penaltyEvent{
			Points:    penaltyAuthPoints,
			WindowSec: penaltyAuthWindowSec,
			At:        now,
			Source:    "traffic",
		})
		st.FailStreak++
		st.Consecutive5xx = 0
		cd := authCooldownFirst
		if !st.LastAuthFailAt.IsZero() && now.Sub(st.LastAuthFailAt) <= authRepeatWindow {
			cd = authCooldownRepeat
		}
		st.LastAuthFailAt = now
		st.CooldownUntil = maxTime(st.CooldownUntil, now.Add(cd))

	case domain.ErrClassPayment:
		appendPenaltyLocked(st, penaltyEvent{
			Points:    penaltyPaymentPoints,
			WindowSec: penaltyPaymentWindowSec,
			At:        now,
			Source:    "traffic",
		})
		st.FailStreak++
		st.Consecutive5xx = 0
		st.CooldownUntil = maxTime(st.CooldownUntil, now.Add(paymentCooldown))

	case domain.ErrClassRateLimit:
		appendPenaltyLocked(st, penaltyEvent{
			Points:    penaltyRateLimitPoints,
			WindowSec: penaltyRateLimitWindowSec,
			At:        now,
			Source:    "traffic",
		})
		st.FailStreak++
		st.Consecutive5xx = 0
		st.RateLimitLevel++

		shift := st.RateLimitLevel - 1
		if shift > 6 {
			shift = 6
		}
		backoff := rateLimitBaseCooldown << shift
		if backoff > rateLimitMaxCooldown {
			backoff = rateLimitMaxCooldown
		}
		ra := retryAfter
		if ra > rateLimitMaxCooldown {
			ra = rateLimitMaxCooldown
		}
		cd := backoff
		if ra > cd {
			cd = ra
		}
		if cd > rateLimitMaxCooldown {
			cd = rateLimitMaxCooldown
		}
		st.CooldownUntil = maxTime(st.CooldownUntil, now.Add(cd))

	case domain.ErrClassServerOrTransport, domain.ErrClassFake200EmptyStream:
		if isTimeoutStatus(statusCode) {
			appendPenaltyLocked(st, penaltyEvent{
				Points:    penaltyTimeoutPoints,
				WindowSec: penaltyTimeoutWindowSec,
				At:        now,
				Source:    "traffic",
			})
		} else {
			appendPenaltyLocked(st, penaltyEvent{
				Points:    penaltyServerPoints,
				WindowSec: penaltyServerWindowSec,
				At:        now,
				Source:    "traffic",
			})
		}
		st.FailStreak++
		st.Consecutive5xx++
		if st.Consecutive5xx >= outlierConsecutiveThresh {
			st.OutlierEjectionCount++
			base := time.Duration(st.OutlierEjectionCount) * outlierBaseDuration
			if base > outlierMaxDuration {
				base = outlierMaxDuration
			}
			jitter := t.nextJitter()
			st.OutlierUntil = maxTime(st.OutlierUntil, now.Add(base+jitter))
			st.Consecutive5xx = 0
		}
	}
}

// RecordProbeResult updates health state from a background or on-demand active probe.
// Per INV-HEALTH-05:
//   - A successful probe clears cooldown/outlier/streaks immediately.
//   - A failed probe whose timestamp is older than a recorded real-traffic success is ignored.
func (t *Tracker) RecordProbeResult(keyID, model string, ok bool, _ float64, now time.Time) {
	if keyID == "" {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	st := t.getOrCreateLocked(keyID)
	pruneExpiredPenaltiesLocked(st, now)
	pruneExpiredModelsLocked(st, now)

	if ok {
		st.FailStreak = 0
		st.Consecutive5xx = 0
		st.RateLimitLevel = 0
		st.OutlierEjectionCount = 0
		st.CooldownUntil = time.Time{}
		st.OutlierUntil = time.Time{}
		st.LastProbeFailAt = time.Time{}
		st.Penalties = nil
		if model != "" && len(st.ModelBlockedUntil) > 0 {
			delete(st.ModelBlockedUntil, model)
		}
		return
	}

	// Ignore stale probe failure when real traffic already succeeded later.
	if !st.LastRealSuccessAt.IsZero() && st.LastRealSuccessAt.After(now) {
		return
	}

	st.LastProbeFailAt = now
	appendPenaltyLocked(st, penaltyEvent{
		Points:    penaltyTimeoutPoints,
		WindowSec: penaltyTimeoutWindowSec,
		At:        now,
		Source:    "probe",
	})
	st.FailStreak++
	st.CooldownUntil = maxTime(st.CooldownUntil, now.Add(probeFailCooldown))
}

// ResetKey clears all cooldown, outlier, penalty, and model-block state for keyID.
func (t *Tracker) ResetKey(keyID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.keys, keyID)
}

type ejectedEntry struct {
	keyID string
	until time.Time
}

// ApplyOutlierCap enforces the pool-level anti-avalanche ejection cap (INV-HEALTH-04).
// It is pure read-only and returns released[keyID] = true for outlier-ejected keys
// that exceed max(1, distinctTotal*maxPct/100), chosen in ascending order of OutlierUntil.
// It never overrides Key×Model isolation (INV-HEALTH-01).
func (t *Tracker) ApplyOutlierCap(candidates []domain.Candidate, maxPct int, now time.Time) map[string]bool {
	released := make(map[string]bool)
	if len(candidates) == 0 {
		return released
	}
	if now.IsZero() {
		now = time.Now()
	}
	if maxPct <= 0 {
		maxPct = defaultOutlierMaxPct
	}

	seen := make(map[string]struct{}, len(candidates))
	var ejected []ejectedEntry

	t.mu.RLock()
	for _, c := range candidates {
		if c.Key == nil || c.Key.ID == "" {
			continue
		}
		if _, dup := seen[c.Key.ID]; dup {
			continue
		}
		seen[c.Key.ID] = struct{}{}
		if st := t.keys[c.Key.ID]; st != nil && st.OutlierUntil.After(now) {
			ejected = append(ejected, ejectedEntry{
				keyID: c.Key.ID,
				until: st.OutlierUntil,
			})
		}
	}
	t.mu.RUnlock()

	total := len(seen)
	if total == 0 {
		return released
	}
	maxAllowed := (total * maxPct) / 100
	if maxAllowed < 1 {
		maxAllowed = 1
	}
	if len(ejected) <= maxAllowed {
		return released
	}

	sort.Slice(ejected, func(i, j int) bool {
		if ejected[i].until.Equal(ejected[j].until) {
			return ejected[i].keyID < ejected[j].keyID
		}
		return ejected[i].until.Before(ejected[j].until)
	})

	releaseCount := len(ejected) - maxAllowed
	for i := 0; i < releaseCount; i++ {
		released[ejected[i].keyID] = true
	}
	return released
}

// SelectLastResort picks the soonest-recovering candidate when all candidates in a pool
// are cooled down or outlier-ejected. Per INV-HEALTH-01, candidates blocked for the
// specific requested model (IsModelBlocked) are NEVER returned.
func (t *Tracker) SelectLastResort(candidates []domain.Candidate, now time.Time) (domain.Candidate, bool) {
	if now.IsZero() {
		now = time.Now()
	}

	var best domain.Candidate
	var bestUntil time.Time
	found := false

	for _, c := range candidates {
		if c.Key == nil {
			continue
		}
		hv := t.Evaluate(c.Key.ID, c.UpstreamModel, c.Key.MaxConcurrency, now)
		if hv.IsModelBlocked {
			continue
		}
		until := hv.CooldownUntil
		if hv.OutlierUntil.After(until) {
			until = hv.OutlierUntil
		}
		if !found || until.Before(bestUntil) || (until.Equal(bestUntil) && c.Key.ID < best.Key.ID) {
			best = c
			bestUntil = until
			found = true
		}
	}
	return best, found
}

// KeysNeedingProbe returns sorted keyIDs currently in cooldown or outlier ejection.
func (t *Tracker) KeysNeedingProbe(now time.Time) []string {
	if now.IsZero() {
		now = time.Now()
	}

	t.mu.RLock()
	var ids []string
	for keyID, st := range t.keys {
		if st.CooldownUntil.After(now) || st.OutlierUntil.After(now) {
			ids = append(ids, keyID)
		}
	}
	t.mu.RUnlock()

	sort.Strings(ids)
	return ids
}

type trackerSnapshot struct {
	Version int                  `json:"version"`
	Keys    map[string]*keyState `json:"keys"`
}

// SnapshotBytes serializes health tracker state as Zstd-compressed JSON.
func (t *Tracker) SnapshotBytes() ([]byte, error) {
	now := time.Now()
	t.mu.RLock()
	snap := trackerSnapshot{
		Version: 1,
		Keys:    make(map[string]*keyState, len(t.keys)),
	}
	for k, st := range t.keys {
		cp := cloneKeyState(st, now)
		if cp != nil {
			snap.Keys[k] = cp
		}
	}
	t.mu.RUnlock()

	raw, err := json.Marshal(snap)
	if err != nil {
		return nil, err
	}
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		return nil, err
	}
	defer enc.Close()
	return enc.EncodeAll(raw, make([]byte, 0, len(raw))), nil
}

// RestoreBytes loads Zstd-compressed JSON health state previously returned by SnapshotBytes.
func (t *Tracker) RestoreBytes(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		return err
	}
	defer dec.Close()

	raw, err := dec.DecodeAll(data, nil)
	if err != nil {
		return err
	}

	var snap trackerSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return err
	}

	restored := make(map[string]*keyState, len(snap.Keys))
	for k, st := range snap.Keys {
		if st == nil {
			continue
		}
		restored[k] = st
	}

	t.mu.Lock()
	t.keys = restored
	t.mu.Unlock()
	return nil
}

func (t *Tracker) nextJitter() time.Duration {
	if t.jitterFn == nil {
		return 0
	}
	j := t.jitterFn()
	if j < 0 {
		return 0
	}
	if j >= outlierMaxJitter {
		return outlierMaxJitter - time.Nanosecond
	}
	return j
}

func isTimeoutStatus(statusCode int) bool {
	return statusCode == 0 || statusCode == 408 || statusCode == 504
}

func appendPenaltyLocked(st *keyState, ev penaltyEvent) {
	st.Penalties = append(st.Penalties, ev)
	if len(st.Penalties) > maxRetainedPenaltyEntries {
		st.Penalties = st.Penalties[len(st.Penalties)-maxRetainedPenaltyEntries:]
	}
}

func pruneExpiredPenaltiesLocked(st *keyState, now time.Time) {
	if len(st.Penalties) == 0 {
		return
	}
	n := 0
	for _, p := range st.Penalties {
		if p.WindowSec <= 0 {
			continue
		}
		if now.Sub(p.At).Seconds() < p.WindowSec {
			st.Penalties[n] = p
			n++
		}
	}
	st.Penalties = st.Penalties[:n]
}

func pruneExpiredModelsLocked(st *keyState, now time.Time) {
	for m, until := range st.ModelBlockedUntil {
		if !until.After(now) {
			delete(st.ModelBlockedUntil, m)
		}
	}
}

func cloneKeyState(st *keyState, now time.Time) *keyState {
	if st == nil {
		return nil
	}
	cp := &keyState{
		FailStreak:           st.FailStreak,
		Consecutive5xx:       st.Consecutive5xx,
		RateLimitLevel:       st.RateLimitLevel,
		OutlierEjectionCount: st.OutlierEjectionCount,
		CooldownUntil:        st.CooldownUntil,
		OutlierUntil:         st.OutlierUntil,
		LastAuthFailAt:       st.LastAuthFailAt,
		LastProbeFailAt:      st.LastProbeFailAt,
		LastRealSuccessAt:    st.LastRealSuccessAt,
	}
	for _, p := range st.Penalties {
		if p.WindowSec > 0 && now.Sub(p.At).Seconds() < p.WindowSec {
			cp.Penalties = append(cp.Penalties, p)
		}
	}
	for m, until := range st.ModelBlockedUntil {
		if until.After(now) {
			if cp.ModelBlockedUntil == nil {
				cp.ModelBlockedUntil = make(map[string]time.Time)
			}
			cp.ModelBlockedUntil[m] = until
		}
	}
	return cp
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

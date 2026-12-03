package session

import (
	"sort"
	"sync/atomic"
	"time"

	"github.com/maypok86/otter/v2"

	"github.com/yreidev/vernier/internal/domain"
)

var _ domain.SessionProvider = (*Manager)(nil)

const (
	defaultMaxEntries   = 50_000
	defaultPrefixTTL    = 30 * time.Minute
	extended1hPrefixTTL = 1 * time.Hour
	openaiPrefixTTL     = 90 * time.Minute
	responseOwnerTTL    = 1 * time.Hour
	kindPrefixAffinity  = "prefix_affinity"
	kindResponsePin     = "response_pin"
)

// Option configures a session Manager.
type Option func(*managerConfig)

type managerConfig struct {
	maxEntries int
	clockFn    func() time.Time
}

// WithClock injects a custom time source for deterministic testing.
func WithClock(fn func() time.Time) Option {
	return func(c *managerConfig) {
		c.clockFn = fn
	}
}

// WithMaxEntries overrides the per-cache maximum entry capacity.
func WithMaxEntries(n int) Option {
	return func(c *managerConfig) {
		if n > 0 {
			c.maxEntries = n
		}
	}
}

type funcClock struct {
	fn func() time.Time
}

func (c funcClock) NowNano() int64 {
	return c.fn().UnixNano()
}

func (c funcClock) Tick(_ time.Duration) <-chan time.Time {
	return nil
}

type affinityEntry struct {
	ScopeID         string
	RootFP          string
	Fingerprint     string
	Depth           int
	Vendor          string
	Model           string
	UpstreamID      string
	UpstreamName    string
	KeyID           string
	KeyName         string
	ExtendedCache1h bool
	LastSeenAt      time.Time
	TTL             time.Duration
	hits            atomic.Int64
}

type responseEntry struct {
	ResponseID   string
	Vendor       string
	Model        string
	UpstreamID   string
	UpstreamName string
	KeyID        string
	KeyName      string
	LastSeenAt   time.Time
	TTL          time.Duration
	hits         atomic.Int64
}

// Manager implements domain.SessionProvider using otter/v2 caches for chained
// prefix cache affinity and OpenAI Responses strong key pinning.
type Manager struct {
	prefixCache   *otter.Cache[string, *affinityEntry]
	responseCache *otter.Cache[string, *responseEntry]
	nowFn         func() time.Time
}

// NewManager creates an otter/v2-backed session & cache affinity manager.
func NewManager(opts ...Option) *Manager {
	cfg := managerConfig{
		maxEntries: defaultMaxEntries,
		clockFn:    time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	prefixOpts := &otter.Options[string, *affinityEntry]{
		MaximumSize: cfg.maxEntries,
		ExpiryCalculator: otter.ExpiryWritingFunc[string, *affinityEntry](func(e otter.Entry[string, *affinityEntry]) time.Duration {
			if e.Value != nil && e.Value.TTL > 0 {
				return e.Value.TTL
			}
			return defaultPrefixTTL
		}),
	}
	responseOpts := &otter.Options[string, *responseEntry]{
		MaximumSize:      cfg.maxEntries,
		ExpiryCalculator: otter.ExpiryWriting[string, *responseEntry](responseOwnerTTL),
	}

	if cfg.clockFn != nil {
		clk := funcClock{fn: cfg.clockFn}
		prefixOpts.Clock = clk
		responseOpts.Clock = clk
	}

	return &Manager{
		prefixCache:   otter.Must(prefixOpts),
		responseCache: otter.Must(responseOpts),
		nowFn:         cfg.clockFn,
	}
}

func (m *Manager) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func prefixCacheKey(scopeID, fp string) string {
	return scopeID + unitSep + fp
}

// ResolveAffinity performs hierarchical affinity resolution:
//  1. OpenAI Responses previous_response_id pin (1h TTL)
//  2. Longest-prefix match over ChainFingerprints (deepest -> shallowest)
//  3. ExplicitSessionID fallback
//
// When ContextCompacted is true, stale prefix affinity matches are skipped.
func (m *Manager) ResolveAffinity(req domain.AffinityLookup) (domain.AffinityMatch, bool) {
	now := m.now()

	// 1. OpenAI Responses strong continuation pin.
	if req.PreviousResponseID != "" {
		if entry, ok := m.responseCache.GetIfPresent(req.PreviousResponseID); ok && entry != nil {
			idle := now.Sub(entry.LastSeenAt)
			if idle < 0 {
				idle = 0
			}
			if idle <= entry.TTL {
				entry.hits.Add(1)
				vendor := req.Vendor
				if vendor == "" {
					vendor = entry.Vendor
				}
				return domain.AffinityMatch{
					KeyID:        entry.KeyID,
					Fingerprint:  req.PreviousResponseID,
					Kind:         kindResponsePin,
					IdleSeconds:  int64(idle.Seconds()),
					EstRetention: Retention(vendor, idle, false),
				}, true
			}
		}
	}

	// Context compaction invalidates pre-compaction prefix affinity.
	if req.ContextCompacted {
		return domain.AffinityMatch{}, false
	}

	// 2. Longest-prefix match walking deepest -> shallowest.
	for i := len(req.ChainFingerprints) - 1; i >= 0; i-- {
		fp := req.ChainFingerprints[i]
		if fp == "" {
			continue
		}
		// Avoid falsely linking unrelated conversations that both have empty system+tools at Depth 0.
		if i == 0 && len(req.ChainFingerprints) > 1 && fp == emptyDepth0FP {
			continue
		}
		if entry, ok := m.prefixCache.GetIfPresent(prefixCacheKey(req.ScopeID, fp)); ok && entry != nil {
			idle := now.Sub(entry.LastSeenAt)
			if idle < 0 {
				idle = 0
			}
			if idle > entry.TTL {
				continue
			}
			entry.hits.Add(1)
			vendor := req.Vendor
			if vendor == "" {
				vendor = entry.Vendor
			}
			ext1h := req.ExtendedCache1h || entry.ExtendedCache1h
			return domain.AffinityMatch{
				KeyID:        entry.KeyID,
				Fingerprint:  fp,
				Kind:         kindPrefixAffinity,
				IdleSeconds:  int64(idle.Seconds()),
				EstRetention: Retention(vendor, idle, ext1h),
			}, true
		}
	}

	// 3. ExplicitSessionID fallback.
	if req.ExplicitSessionID != "" {
		for _, candidateFP := range []string{"sid:" + req.ExplicitSessionID, req.ExplicitSessionID} {
			if entry, ok := m.prefixCache.GetIfPresent(prefixCacheKey(req.ScopeID, candidateFP)); ok && entry != nil {
				idle := now.Sub(entry.LastSeenAt)
				if idle < 0 {
					idle = 0
				}
				if idle > entry.TTL {
					continue
				}
				entry.hits.Add(1)
				vendor := req.Vendor
				if vendor == "" {
					vendor = entry.Vendor
				}
				ext1h := req.ExtendedCache1h || entry.ExtendedCache1h
				return domain.AffinityMatch{
					KeyID:        entry.KeyID,
					Fingerprint:  candidateFP,
					Kind:         kindPrefixAffinity,
					IdleSeconds:  int64(idle.Seconds()),
					EstRetention: Retention(vendor, idle, ext1h),
				}, true
			}
		}
	}

	return domain.AffinityMatch{}, false
}

// RecordAffinity records or refreshes every prefix fingerprint in the chain
// for the given upstream key.
func (m *Manager) RecordAffinity(rec domain.AffinityRecord) {
	if rec.KeyID == "" || len(rec.ChainFingerprints) == 0 {
		return
	}

	now := m.now()
	vendor := NormalizeVendor(rec.Vendor)
	ttl := defaultPrefixTTL
	if rec.ExtendedCache1h {
		ttl = extended1hPrefixTTL
	}
	if vendor == "openai" && ttl < openaiPrefixTTL {
		ttl = openaiPrefixTTL
	}

	rootFP := rec.ChainFingerprints[0]
	for i, fp := range rec.ChainFingerprints {
		if fp == "" {
			continue
		}
		if i == 0 && len(rec.ChainFingerprints) > 1 && fp == emptyDepth0FP {
			continue
		}
		k := prefixCacheKey(rec.ScopeID, fp)
		var prevHits int64
		if old, ok := m.prefixCache.GetIfPresent(k); ok && old != nil && old.KeyID == rec.KeyID {
			prevHits = old.hits.Load()
		}
		entry := &affinityEntry{
			ScopeID:         rec.ScopeID,
			RootFP:          rootFP,
			Fingerprint:     fp,
			Depth:           i,
			Vendor:          vendor,
			Model:           rec.Model,
			UpstreamID:      rec.UpstreamID,
			UpstreamName:    rec.UpstreamName,
			KeyID:           rec.KeyID,
			KeyName:         rec.KeyName,
			ExtendedCache1h: rec.ExtendedCache1h,
			LastSeenAt:      now,
			TTL:             ttl,
		}
		entry.hits.Store(prevHits)
		m.prefixCache.Set(k, entry)
	}
}

// LookupResponseOwner returns the upstream key ID that created responseID, if
// still within the 1-hour response ownership TTL.
func (m *Manager) LookupResponseOwner(responseID string) (string, bool) {
	if responseID == "" {
		return "", false
	}
	entry, ok := m.responseCache.GetIfPresent(responseID)
	if !ok || entry == nil {
		return "", false
	}
	idle := m.now().Sub(entry.LastSeenAt)
	if idle > entry.TTL {
		return "", false
	}
	return entry.KeyID, true
}

// BindResponseOwner pins an OpenAI Responses response ID to its owning
// upstream key for 1 hour (INV-AFFIN-03).
func (m *Manager) BindResponseOwner(responseID, upstreamID, upstreamName, keyID, keyName, model string) {
	if responseID == "" || keyID == "" {
		return
	}
	now := m.now()
	var prevHits int64
	if old, ok := m.responseCache.GetIfPresent(responseID); ok && old != nil && old.KeyID == keyID {
		prevHits = old.hits.Load()
	}
	entry := &responseEntry{
		ResponseID:   responseID,
		Vendor:       "openai",
		Model:        model,
		UpstreamID:   upstreamID,
		UpstreamName: upstreamName,
		KeyID:        keyID,
		KeyName:      keyName,
		LastSeenAt:   now,
		TTL:          responseOwnerTTL,
	}
	entry.hits.Store(prevHits)
	m.responseCache.Set(responseID, entry)
}

// ListActive returns a deduplicated view of active prefix affinity tips and
// OpenAI Responses owner pins sorted by most recently seen first.
func (m *Manager) ListActive(now time.Time) []domain.ActiveSession {
	if now.IsZero() {
		now = m.now()
	}

	type tipKey struct {
		scopeID string
		rootFP  string
		keyID   string
	}
	type tipAgg struct {
		entry     *affinityEntry
		totalHits int64
	}

	tips := make(map[tipKey]*tipAgg)
	for _, entry := range m.prefixCache.All() {
		if entry == nil {
			continue
		}
		idle := now.Sub(entry.LastSeenAt)
		if idle > entry.TTL {
			continue
		}
		tk := tipKey{scopeID: entry.ScopeID, rootFP: entry.RootFP, keyID: entry.KeyID}
		h := entry.hits.Load()
		cur, exists := tips[tk]
		if !exists {
			tips[tk] = &tipAgg{entry: entry, totalHits: h}
			continue
		}
		cur.totalHits += h
		if entry.Depth > cur.entry.Depth ||
			(entry.Depth == cur.entry.Depth && entry.LastSeenAt.After(cur.entry.LastSeenAt)) {
			cur.entry = entry
		}
	}

	out := make([]domain.ActiveSession, 0, len(tips))
	for _, agg := range tips {
		e := agg.entry
		idle := now.Sub(e.LastSeenAt)
		if idle < 0 {
			idle = 0
		}
		out = append(out, domain.ActiveSession{
			Fingerprint:  e.Fingerprint,
			Kind:         kindPrefixAffinity,
			Vendor:       e.Vendor,
			Model:        e.Model,
			UpstreamID:   e.UpstreamID,
			UpstreamName: e.UpstreamName,
			KeyID:        e.KeyID,
			KeyName:      e.KeyName,
			Hits:         agg.totalHits,
			IdleSeconds:  int64(idle.Seconds()),
			EstRetention: Retention(e.Vendor, idle, e.ExtendedCache1h),
			LastSeenAt:   e.LastSeenAt,
		})
	}

	for _, entry := range m.responseCache.All() {
		if entry == nil {
			continue
		}
		idle := now.Sub(entry.LastSeenAt)
		if idle > entry.TTL {
			continue
		}
		if idle < 0 {
			idle = 0
		}
		out = append(out, domain.ActiveSession{
			Fingerprint:  entry.ResponseID,
			Kind:         kindResponsePin,
			Vendor:       entry.Vendor,
			Model:        entry.Model,
			UpstreamID:   entry.UpstreamID,
			UpstreamName: entry.UpstreamName,
			KeyID:        entry.KeyID,
			KeyName:      entry.KeyName,
			Hits:         entry.hits.Load(),
			IdleSeconds:  int64(idle.Seconds()),
			EstRetention: Retention(entry.Vendor, idle, false),
			LastSeenAt:   entry.LastSeenAt,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastSeenAt.Equal(out[j].LastSeenAt) {
			return out[i].LastSeenAt.After(out[j].LastSeenAt)
		}
		return out[i].Fingerprint < out[j].Fingerprint
	})

	return out
}

// Clear removes matching session affinity entries:
//   - keyID == "" && fingerprint == "": clears all entries
//   - fingerprint != "": clears the matching response pin or prefix chain
//     (and sibling prefixes sharing the same scope/root/key so unbinding from
//     the console fully breaks stickiness)
//   - keyID != "" && fingerprint == "": clears all bindings for keyID
func (m *Manager) Clear(keyID, fingerprint string) {
	if keyID == "" && fingerprint == "" {
		m.prefixCache.InvalidateAll()
		m.responseCache.InvalidateAll()
		return
	}

	if fingerprint != "" {
		// Check response pin cache.
		if respEntry, ok := m.responseCache.GetIfPresent(fingerprint); ok && respEntry != nil {
			if keyID == "" || respEntry.KeyID == keyID {
				m.responseCache.Invalidate(fingerprint)
			}
		}

		// Collect matching prefix chains to clear cleanly.
		type chainScope struct {
			scopeID string
			rootFP  string
			keyID   string
		}
		matchedChains := make(map[chainScope]struct{})
		var directKeys []string
		for k, entry := range m.prefixCache.All() {
			if entry == nil {
				continue
			}
			if keyID != "" && entry.KeyID != keyID {
				continue
			}
			if entry.Fingerprint == fingerprint {
				directKeys = append(directKeys, k)
				matchedChains[chainScope{
					scopeID: entry.ScopeID,
					rootFP:  entry.RootFP,
					keyID:   entry.KeyID,
				}] = struct{}{}
			}
		}
		for _, k := range directKeys {
			m.prefixCache.Invalidate(k)
		}
		if len(matchedChains) > 0 {
			var siblingKeys []string
			for k, entry := range m.prefixCache.All() {
				if entry == nil {
					continue
				}
				cs := chainScope{scopeID: entry.ScopeID, rootFP: entry.RootFP, keyID: entry.KeyID}
				if _, ok := matchedChains[cs]; ok {
					siblingKeys = append(siblingKeys, k)
				}
			}
			for _, k := range siblingKeys {
				m.prefixCache.Invalidate(k)
			}
		}
		return
	}

	// Clear all entries owned by keyID.
	var pKeys []string
	for k, entry := range m.prefixCache.All() {
		if entry != nil && entry.KeyID == keyID {
			pKeys = append(pKeys, k)
		}
	}
	for _, k := range pKeys {
		m.prefixCache.Invalidate(k)
	}

	var rKeys []string
	for k, entry := range m.responseCache.All() {
		if entry != nil && entry.KeyID == keyID {
			rKeys = append(rKeys, k)
		}
	}
	for _, k := range rKeys {
		m.responseCache.Invalidate(k)
	}
}

// ShouldKeepSticky delegates to the Hyperion sticky adjudication rule.
func (m *Manager) ShouldKeepSticky(match domain.AffinityMatch, estInputTokens int, keyHealth domain.HealthView, estFailureRate float64, spilled bool) bool {
	return ShouldKeepSticky(match, estInputTokens, keyHealth, estFailureRate, spilled)
}

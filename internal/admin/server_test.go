package admin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/admin/gen"
	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/ratelimit"
	"github.com/yreidev/vernier/internal/selfupdate"
	"github.com/yreidev/vernier/internal/telemetry"

	"github.com/alexedwards/argon2id"
	"github.com/go-chi/chi/v5"
)

// --- In-memory test doubles ---

type fakeStore struct {
	mu            sync.Mutex
	upstreams     map[string]domain.Upstream
	upstreamKeys  map[string]domain.UpstreamKey
	groups        map[string]domain.RouteGroup
	prices        map[string]domain.ModelPrice
	clientKeys    map[string]domain.ClientKey
	errorRules    map[string]domain.ErrorRule
	logs          map[string]domain.RequestLog
	scmax         *domain.ServerChanMaxSettings
	priceSync     *domain.ModelPriceSyncSettings
	lastLogFilter LogFilter
	overview      OverviewStats
}

func newFakeStore() *fakeStore {
	now := time.Now().UTC()
	return &fakeStore{
		upstreams:    make(map[string]domain.Upstream),
		upstreamKeys: make(map[string]domain.UpstreamKey),
		groups: map[string]domain.RouteGroup{
			"grp_default": {
				ID:                    "grp_default",
				Slug:                  "default",
				Name:                  "Default",
				RoutingStrategy:       domain.StrategyAutoCost,
				AllowCrossProtocol:    true,
				FirstContentTimeoutMs: 15000,
				MaxSwitches:           3,
				OutlierMaxEjectionPct: 10,
				StickyEnabled:         true,
				QueuePolicy:           domain.QueuePolicyBlock,
				QueueMaxSize:          128,
				QueueTimeoutMs:        2000,
				StickyWaitMs:          1500,
				Enabled:               true,
				CreatedAt:             now,
				UpdatedAt:             now,
			},
		},
		prices:     make(map[string]domain.ModelPrice),
		clientKeys: make(map[string]domain.ClientKey),
		errorRules: make(map[string]domain.ErrorRule),
		logs:       make(map[string]domain.RequestLog),
		overview: OverviewStats{
			TotalRequests: 42,
			SuccessRate:   0.976,
			CacheHitRate:  0.65,
			HedgeRate:     0.12,
			HedgeWinRate:  0.50,
			Series: []OverviewBucket{
				{Timestamp: now.Add(-5 * time.Minute), Requests: 20, Errors: 1, TTFTP50Ms: 320, TTFTP95Ms: 800, CacheHitRate: 0.6},
			},
		},
	}
}

func (f *fakeStore) OverviewStats(_ context.Context, _ int) (OverviewStats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.overview, nil
}

func (f *fakeStore) ListRequestLogs(_ context.Context, filter LogFilter) ([]domain.RequestLog, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastLogFilter = filter
	out := make([]domain.RequestLog, 0, len(f.logs))
	for _, l := range f.logs {
		if filter.Model != "" && !strings.Contains(l.RequestedModel, filter.Model) {
			continue
		}
		if filter.Operation != "" && l.Operation != filter.Operation {
			continue
		}
		if filter.UpstreamID != "" && l.UpstreamID != filter.UpstreamID {
			continue
		}
		if filter.UpstreamKeyID != "" && l.UpstreamKeyID != filter.UpstreamKeyID {
			continue
		}
		if filter.ClientKeyID != "" && l.ClientKeyID != filter.ClientKeyID {
			continue
		}
		if filter.ErrorClass != "" && string(l.ErrorClass) != filter.ErrorClass {
			continue
		}
		if filter.Status == "error" && l.ErrorClass == "" && l.StatusCode < 400 {
			continue
		}
		if filter.Status == "canceled" && l.StatusCode != 499 && l.ErrorClass != domain.ErrClassClientCanceled {
			continue
		}
		if filter.Status == "stream_aborted" && l.ErrorClass != domain.ErrClassStreamAborted {
			continue
		}
		out = append(out, l)
	}
	return out, len(out), nil
}

func (f *fakeStore) GetRequestLog(_ context.Context, id string) (*domain.RequestLog, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l, ok := f.logs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &l, nil
}

func (f *fakeStore) ListUpstreams(_ context.Context) ([]domain.Upstream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domain.Upstream, 0, len(f.upstreams))
	for _, u := range f.upstreams {
		u.Keys = nil
		for _, k := range f.upstreamKeys {
			if k.UpstreamID == u.ID {
				u.Keys = append(u.Keys, k)
			}
		}
		out = append(out, u)
	}
	return out, nil
}

func (f *fakeStore) GetUpstream(_ context.Context, id string) (*domain.Upstream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.upstreams[id]
	if !ok {
		return nil, ErrNotFound
	}
	u.Keys = nil
	for _, k := range f.upstreamKeys {
		if k.UpstreamID == u.ID {
			u.Keys = append(u.Keys, k)
		}
	}
	return &u, nil
}

func (f *fakeStore) CreateUpstream(_ context.Context, u *domain.Upstream) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upstreams[u.ID] = *u
	return nil
}

func (f *fakeStore) UpdateUpstream(_ context.Context, u *domain.Upstream) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	prev, ok := f.upstreams[u.ID]
	if !ok {
		return ErrNotFound
	}
	cp := *u
	if !cp.ClearMgmtToken && strings.TrimSpace(cp.MgmtTokenPlain) == "" {
		cp.MgmtTokenPlain = prev.MgmtTokenPlain
		cp.MgmtTokenHint = prev.MgmtTokenHint
	}
	f.upstreams[u.ID] = cp
	*u = cp
	return nil
}

func (f *fakeStore) DeleteUpstream(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.upstreams[id]; !ok {
		return ErrNotFound
	}
	delete(f.upstreams, id)
	return nil
}

func (f *fakeStore) GetUpstreamKey(_ context.Context, keyID string) (*domain.UpstreamKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, ok := f.upstreamKeys[keyID]
	if !ok {
		return nil, ErrNotFound
	}
	return &k, nil
}

func (f *fakeStore) CreateUpstreamKey(_ context.Context, k *domain.UpstreamKey) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upstreamKeys[k.ID] = *k
	return nil
}

func (f *fakeStore) UpdateUpstreamKey(_ context.Context, k *domain.UpstreamKey) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	prev, ok := f.upstreamKeys[k.ID]
	if !ok {
		return ErrNotFound
	}
	cp := *k
	if cp.SecretPlain == "" {
		cp.SecretPlain = prev.SecretPlain
		cp.SecretHint = prev.SecretHint
	}
	if !cp.GroupIDsSet {
		cp.GroupIDs = append([]string{}, prev.GroupIDs...)
	}
	f.upstreamKeys[k.ID] = cp
	*k = cp
	return nil
}

func (f *fakeStore) DeleteUpstreamKey(_ context.Context, keyID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.upstreamKeys[keyID]; !ok {
		return ErrNotFound
	}
	delete(f.upstreamKeys, keyID)
	return nil
}

func (f *fakeStore) ReplaceKeyGroups(_ context.Context, keyID string, groupIDs []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, ok := f.upstreamKeys[keyID]
	if !ok {
		return ErrNotFound
	}
	k.GroupIDs = dedupStrings(groupIDs)
	f.upstreamKeys[keyID] = k
	return nil
}

func (f *fakeStore) UpdateUpstreamMgmtAuthAndSync(
	_ context.Context,
	upstreamID string,
	mgmtUserID string,
	mgmtTokenPlain string,
	syncCfg *domain.UpstreamSyncConfig,
) (*domain.Upstream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.upstreams[upstreamID]
	if !ok {
		return nil, ErrNotFound
	}
	if mgmtUserID != "" {
		u.MgmtUserID = mgmtUserID
	}
	if mgmtTokenPlain != "" {
		u.MgmtTokenPlain = mgmtTokenPlain
		u.MgmtTokenHint = domain.MaskSecret(mgmtTokenPlain)
		if u.UpstreamType == "" || u.UpstreamType == domain.UpstreamTypeAuto {
			u.UpstreamType = domain.UpstreamTypeNewAPI
		}
	}
	if syncCfg != nil {
		u.SyncConfig = *syncCfg
	}
	f.upstreams[upstreamID] = u
	cp := u
	return &cp, nil
}

func (f *fakeStore) UpdateUpstreamKeyRatio(
	_ context.Context,
	keyID string,
	multiplier float64,
	upstreamGroup string,
	ratioSource string,
	syncedAt time.Time,
) (*domain.UpstreamKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, ok := f.upstreamKeys[keyID]
	if !ok {
		return nil, ErrNotFound
	}
	if multiplier > 0 {
		k.GroupMultiplier = multiplier
	} else if k.GroupMultiplier <= 0 {
		k.GroupMultiplier = 1.0
	}
	if upstreamGroup != "" {
		k.UpstreamGroup = upstreamGroup
	}
	k.RatioSource = ratioSource
	ts := syncedAt
	k.RatioSyncedAt = &ts
	f.upstreamKeys[keyID] = k
	cp := k
	return &cp, nil
}

func (f *fakeStore) UpdateUpstreamBalanceSnapshot(_ context.Context, upstreamID string, snap *domain.BalanceSnapshot) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.upstreams[upstreamID]
	if !ok {
		return ErrNotFound
	}
	if snap != nil {
		cp := *snap
		u.BalanceSnapshot = &cp
	} else {
		u.BalanceSnapshot = nil
	}
	f.upstreams[upstreamID] = u
	return nil
}

func (f *fakeStore) UpdateUpstreamKeyBalanceSnapshot(_ context.Context, keyID string, snap *domain.BalanceSnapshot) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, ok := f.upstreamKeys[keyID]
	if !ok {
		return ErrNotFound
	}
	if snap != nil {
		cp := *snap
		k.BalanceSnapshot = &cp
	} else {
		k.BalanceSnapshot = nil
	}
	f.upstreamKeys[keyID] = k
	return nil
}

func (f *fakeStore) SetUpstreamKeyEnabled(_ context.Context, keyID string, enabled bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, ok := f.upstreamKeys[keyID]
	if !ok {
		return ErrNotFound
	}
	k.Enabled = enabled
	f.upstreamKeys[keyID] = k
	return nil
}

func (f *fakeStore) GetServerChanMaxSettings(_ context.Context, envFallbackSendKey string) (*domain.ServerChanMaxSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.scmax == nil {
		d := domain.DefaultServerChanMaxSettings()
		f.scmax = &d
	}
	cp := *f.scmax
	cp.Tags = append([]string(nil), f.scmax.Tags...)
	if cp.SendKeyPlain == "" && strings.TrimSpace(envFallbackSendKey) != "" {
		envKey := strings.TrimSpace(envFallbackSendKey)
		cp.SendKeyPlain = envKey
		cp.HasSendKey = true
		cp.SendKeyHint = domain.MaskSecret(envKey)
		cp.SendKeySource = "env"
	} else if cp.SendKeyPlain != "" {
		cp.HasSendKey = true
		cp.SendKeySource = "db"
	}
	if cp.Endpoint != "" {
		cp.ResolvedEndpoint = cp.Endpoint
	} else if cp.SendKeyPlain != "" {
		if _, base, err := domain.ParseServerChanSendKey(cp.SendKeyPlain); err == nil {
			cp.ResolvedEndpoint = base
		}
	}
	return &cp, nil
}

func (f *fakeStore) SaveServerChanMaxSettings(_ context.Context, in *domain.ServerChanMaxSettings) (*domain.ServerChanMaxSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.scmax == nil {
		d := domain.DefaultServerChanMaxSettings()
		f.scmax = &d
	}
	cur := *f.scmax
	if in.ClearSendKey {
		cur.SendKeyPlain = ""
		cur.SendKeyHint = ""
		cur.HasSendKey = false
		cur.SendKeySource = ""
	} else if strings.TrimSpace(in.SendKeyPlain) != "" {
		sk := strings.TrimSpace(in.SendKeyPlain)
		if _, _, err := domain.ParseServerChanSendKey(sk); err != nil {
			return nil, ErrInvalidInput
		}
		cur.SendKeyPlain = sk
		cur.SendKeyHint = domain.MaskSecret(sk)
		cur.HasSendKey = true
		cur.SendKeySource = "db"
	}
	tags, err := domain.NormalizeNotificationTags(in.Tags)
	if err != nil {
		return nil, ErrInvalidInput
	}
	cur.Enabled = in.Enabled
	cur.Endpoint = strings.TrimRight(strings.TrimSpace(in.Endpoint), "/")
	if cur.Endpoint != "" {
		cur.ResolvedEndpoint = cur.Endpoint
	} else if cur.SendKeyPlain != "" {
		if _, base, err := domain.ParseServerChanSendKey(cur.SendKeyPlain); err == nil {
			cur.ResolvedEndpoint = base
		}
	}
	cur.Tags = tags
	cur.ConsoleURL = strings.TrimRight(strings.TrimSpace(in.ConsoleURL), "/")
	cur.ActionMotionEnabled = cur.ConsoleURL != ""
	cur.RepeatCooldownMinutes = in.RepeatCooldownMinutes
	if cur.RepeatCooldownMinutes <= 0 {
		cur.RepeatCooldownMinutes = 360
	}
	cur.NotifyOnBalanceLow = in.NotifyOnBalanceLow
	cur.NotifyOnBalanceEmpty = in.NotifyOnBalanceEmpty
	cur.NotifyOnBalanceError = in.NotifyOnBalanceError
	cur.NotifyOnBalanceRecovered = in.NotifyOnBalanceRecovered
	cur.UpdatedAt = time.Now().UTC()
	f.scmax = &cur
	cp := cur
	return &cp, nil
}

func (f *fakeStore) UpdateServerChanMaxDeliveryState(_ context.Context, pushID string, pushedAt time.Time, errMsg string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.scmax == nil {
		d := domain.DefaultServerChanMaxSettings()
		f.scmax = &d
	}
	if !pushedAt.IsZero() {
		ts := pushedAt.UTC()
		f.scmax.LastPushAt = &ts
	}
	if pushID != "" {
		f.scmax.LastPushID = pushID
	}
	f.scmax.LastError = errMsg
	return nil
}

func (f *fakeStore) ListRouteGroups(_ context.Context) ([]domain.RouteGroup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domain.RouteGroup, 0, len(f.groups))
	for _, g := range f.groups {
		out = append(out, g)
	}
	return out, nil
}

func (f *fakeStore) GetRouteGroup(_ context.Context, id string) (*domain.RouteGroup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.groups[id]; ok {
		return &g, nil
	}
	for _, g := range f.groups {
		if g.Slug == id {
			cp := g
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (f *fakeStore) CreateRouteGroup(_ context.Context, g *domain.RouteGroup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groups[g.ID] = *g
	return nil
}

func (f *fakeStore) UpdateRouteGroup(_ context.Context, g *domain.RouteGroup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	prev, ok := f.groups[g.ID]
	if !ok {
		return ErrNotFound
	}
	cp := *g
	if !cp.KeyBindingsSet {
		cp.KeyBindings = append([]domain.GroupKeyBinding{}, prev.KeyBindings...)
	}
	f.groups[g.ID] = cp
	*g = cp
	return nil
}

func (f *fakeStore) DeleteRouteGroup(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.groups[id]; !ok {
		return ErrNotFound
	}
	delete(f.groups, id)
	return nil
}

func (f *fakeStore) ListModelPrices(_ context.Context) ([]domain.ModelPrice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domain.ModelPrice, 0, len(f.prices))
	for _, p := range f.prices {
		out = append(out, p)
	}
	return out, nil
}

func (f *fakeStore) UpsertModelPrice(_ context.Context, p *domain.ModelPrice) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prices[p.ID] = *p
	return nil
}

func (f *fakeStore) DeleteModelPrice(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.prices, id)
	return nil
}

func (f *fakeStore) GetModelPriceSyncSettings(_ context.Context) (*domain.ModelPriceSyncSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.priceSync == nil {
		def := domain.DefaultModelPriceSyncSettings()
		def.AutoSyncEnabled = false
		return &def, nil
	}
	cp := *f.priceSync
	return &cp, nil
}

func (f *fakeStore) SaveModelPriceSyncSettings(_ context.Context, in *domain.ModelPriceSyncSettings) (*domain.ModelPriceSyncSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur := domain.DefaultModelPriceSyncSettings()
	if f.priceSync != nil {
		cur = *f.priceSync
	}
	cur.CatalogURL = in.CatalogURL
	cur.AutoSyncEnabled = in.AutoSyncEnabled
	cur.IntervalMinutes = in.IntervalMinutes
	f.priceSync = &cur
	cp := cur
	return &cp, nil
}

func (f *fakeStore) UpdateModelPriceSyncState(_ context.Context, state *domain.ModelPriceSyncSettings) (*domain.ModelPriceSyncSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur := domain.DefaultModelPriceSyncSettings()
	if f.priceSync != nil {
		cur = *f.priceSync
	}
	if state.LastSyncedAt != nil {
		t := state.LastSyncedAt.UTC()
		cur.LastSyncedAt = &t
	}
	cur.LastSyncStatus = state.LastSyncStatus
	cur.LastSyncMessage = state.LastSyncMessage
	if state.CatalogVersion != "" {
		cur.CatalogVersion = state.CatalogVersion
	}
	if state.CatalogRefreshedAt != "" {
		cur.CatalogRefreshedAt = state.CatalogRefreshedAt
	}
	if state.SyncedCount > 0 || state.LastSyncStatus == "ok" {
		cur.SyncedCount = state.SyncedCount
	}
	f.priceSync = &cur
	cp := cur
	return &cp, nil
}

func (f *fakeStore) SyncCatalogModelPrices(_ context.Context, items []domain.ModelPrice) (int, int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	byLower := make(map[string]domain.ModelPrice, len(f.prices))
	for _, p := range f.prices {
		byLower[strings.ToLower(p.ModelPattern)] = p
	}
	seen := make(map[string]bool, len(items))
	var upserted, removed, skippedManual int
	for _, it := range items {
		lower := strings.ToLower(strings.TrimSpace(it.ModelPattern))
		if lower == "" || seen[lower] {
			continue
		}
		seen[lower] = true
		if cur, ok := byLower[lower]; ok && cur.Source == domain.ModelPriceSourceManual {
			skippedManual++
			continue
		}
		id := domain.NewID("mp")
		if cur, ok := byLower[lower]; ok && cur.ID != "" {
			id = cur.ID
		}
		cp := it
		cp.ID = id
		cp.Source = domain.ModelPriceSourceCatalog
		cp.UpdatedAt = time.Now().UTC()
		f.prices[id] = cp
		upserted++
	}
	for id, cur := range f.prices {
		lower := strings.ToLower(cur.ModelPattern)
		if cur.Source == domain.ModelPriceSourceCatalog && !seen[lower] {
			delete(f.prices, id)
			removed++
		}
	}
	return upserted, removed, skippedManual, nil
}

func (f *fakeStore) ListClientKeys(_ context.Context) ([]domain.ClientKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domain.ClientKey, 0, len(f.clientKeys))
	for _, k := range f.clientKeys {
		out = append(out, k)
	}
	return out, nil
}

func (f *fakeStore) GetClientKey(_ context.Context, id string) (*domain.ClientKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, ok := f.clientKeys[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &k, nil
}

func (f *fakeStore) CreateClientKey(_ context.Context, ck *domain.ClientKey) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clientKeys[ck.ID] = *ck
	return nil
}

func (f *fakeStore) UpdateClientKey(_ context.Context, ck *domain.ClientKey) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.clientKeys[ck.ID]; !ok {
		return ErrNotFound
	}
	f.clientKeys[ck.ID] = *ck
	return nil
}

func (f *fakeStore) DeleteClientKey(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.clientKeys, id)
	return nil
}

func (f *fakeStore) ListErrorRules(_ context.Context) ([]domain.ErrorRule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domain.ErrorRule, 0, len(f.errorRules))
	for _, r := range f.errorRules {
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeStore) GetErrorRule(_ context.Context, id string) (*domain.ErrorRule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.errorRules[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &r, nil
}

func (f *fakeStore) CreateErrorRule(_ context.Context, r *domain.ErrorRule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errorRules[r.ID] = *r
	return nil
}

func (f *fakeStore) UpdateErrorRule(_ context.Context, r *domain.ErrorRule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.errorRules[r.ID]; !ok {
		return ErrNotFound
	}
	f.errorRules[r.ID] = *r
	return nil
}

func (f *fakeStore) DeleteErrorRule(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.errorRules[id]; !ok {
		return ErrNotFound
	}
	delete(f.errorRules, id)
	return nil
}

type fakeRouting struct {
	store      *fakeStore
	reloads    int
	candidates []domain.Candidate
}

func (r *fakeRouting) Reload(_ context.Context) error {
	r.reloads++
	return nil
}

func (r *fakeRouting) FindGroup(idOrSlug string) (*domain.RouteGroup, bool) {
	g, err := r.store.GetRouteGroup(context.Background(), idOrSlug)
	if err != nil {
		return nil, false
	}
	return g, true
}

func (r *fakeRouting) DefaultGroup() (*domain.RouteGroup, bool) {
	return r.FindGroup("default")
}

func (r *fakeRouting) FindClientKeyByHash(hash string) (*domain.ClientKey, bool) {
	keys, _ := r.store.ListClientKeys(context.Background())
	for i := range keys {
		if keys[i].TokenHash == hash {
			return &keys[i], true
		}
	}
	return nil, false
}

func (r *fakeRouting) ResolveCandidates(_ *domain.RouteGroup, _ string, _ domain.Protocol) []domain.Candidate {
	return r.candidates
}

func (r *fakeRouting) ListModelsForGroups(_ []string) []string { return nil }
func (r *fakeRouting) AllUpstreams() []*domain.Upstream        { return nil }
func (r *fakeRouting) AllGroups() []*domain.RouteGroup         { return nil }
func (r *fakeRouting) FindUpstreamKey(keyID string) (*domain.Upstream, *domain.UpstreamKey, bool) {
	k, err := r.store.GetUpstreamKey(context.Background(), keyID)
	if err != nil {
		return nil, nil, false
	}
	u, err := r.store.GetUpstream(context.Background(), k.UpstreamID)
	if err != nil {
		return nil, nil, false
	}
	return u, k, true
}
func (r *fakeRouting) MatchPrice(_ string) domain.ModelPrice {
	return domain.ModelPrice{Vendor: "anthropic", InputPerMillion: 3.0, OutputPerMillion: 15.0}
}

type fakeScheduler struct {
	lastReq domain.PlanRequest
}

func (s *fakeScheduler) Plan(req domain.PlanRequest) domain.PlanResult {
	s.lastReq = req
	eff := req.Group.RoutingStrategy
	if req.StrategyOverride != "" {
		eff = req.StrategyOverride
	}
	traces := make([]domain.CandidateScoreTrace, 0, len(req.Candidates))
	for idx, c := range req.Candidates {
		stickyBoost := req.Sticky != nil && c.Key != nil && req.Sticky.KeyID == c.Key.ID
		traces = append(traces, domain.CandidateScoreTrace{
			Rank:                    idx + 1,
			UpstreamID:              c.Upstream.ID,
			UpstreamName:            c.Upstream.Name,
			KeyID:                   c.Key.ID,
			KeyName:                 c.Key.Name,
			UpstreamProtocol:        c.Upstream.Protocol,
			UpstreamModel:           c.UpstreamModel,
			IsPassthrough:           c.IsPassthrough,
			HealthScore:             98.5,
			Tier:                    domain.TierHealthy,
			EffectiveLimit:          c.Key.MaxConcurrency,
			SlowdownFactor:          1.05,
			EffectiveCostMultiplier: c.CostMultiplier,
			EstEffectivePricePerM:   3.0 * c.CostMultiplier,
			EstFailureRate:          0.02,
			EstTTFTMs:               410,
			EstTPS:                  48,
			WinProbability:          1.0 / float64(len(req.Candidates)),
			Priority:                c.Priority,
			Weight:                  c.Weight,
			StickyBoosted:           stickyBoost,
			RouteReason:             "best_prob",
		})
	}
	stickyUsed := req.Sticky != nil
	ret := 0.0
	if req.Sticky != nil {
		ret = req.Sticky.EstRetention
	}
	return domain.PlanResult{
		EffectiveStrategy: eff,
		Ordered:           req.Candidates,
		Traces:            traces,
		StickyUsed:        stickyUsed,
		StickyRetention:   ret,
	}
}
func (s *fakeScheduler) Record(_ domain.Observation)                     {}
func (s *fakeScheduler) KeySummary(_ string) (float64, float64, float64) { return 420, 0.03, 55 }
func (s *fakeScheduler) LiveQuantiles() (float64, float64, float64)      { return 310, 890, 52.5 }
func (s *fakeScheduler) SnapshotBytes() ([]byte, error)                  { return nil, nil }
func (s *fakeScheduler) RestoreBytes([]byte) error                       { return nil }

type fakeHealth struct {
	resetCalled  []string
	probedCalled []string
	scoreByKey   map[string]float64
}

func (h *fakeHealth) Evaluate(keyID, _ string, maxConc int, _ time.Time) domain.HealthView {
	score := 100.0
	if v, ok := h.scoreByKey[keyID]; ok {
		score = v
	}
	return domain.HealthView{
		Score:          score,
		Tier:           domain.TierHealthy,
		EffectiveLimit: maxConc,
		BlockedModels:  []string{},
	}
}
func (h *fakeHealth) RecordSuccess(_, _ string, _ float64, _ time.Time) {}
func (h *fakeHealth) RecordFailure(_, _ string, _ domain.ErrorClass, _ int, _ time.Duration, _ time.Time) {
}
func (h *fakeHealth) RecordProbeResult(keyID, _ string, _ bool, _ float64, _ time.Time) {
	h.probedCalled = append(h.probedCalled, keyID)
}
func (h *fakeHealth) ResetKey(keyID string) {
	h.resetCalled = append(h.resetCalled, keyID)
	if h.scoreByKey != nil {
		h.scoreByKey[keyID] = 100
	}
}
func (h *fakeHealth) ApplyOutlierCap(_ []domain.Candidate, _ int, _ time.Time) map[string]bool {
	return nil
}
func (h *fakeHealth) SnapshotBytes() ([]byte, error) { return nil, nil }
func (h *fakeHealth) RestoreBytes([]byte) error      { return nil }

type fakeInflight struct {
	total int
}

func (i *fakeInflight) TryAcquireUpstream(_ string, _ int) (int, func()) { return 1, func() {} }
func (i *fakeInflight) ActiveUpstream(_ string) int                      { return 2 }
func (i *fakeInflight) TryAcquireClient(_ string, _ int) (bool, func())  { return true, func() {} }
func (i *fakeInflight) TotalActive() int                                 { return i.total }

type fakeSessions struct {
	stickyKey string
	cleared   int
	active    []domain.ActiveSession
}

func (s *fakeSessions) ResolveAffinity(_ domain.AffinityLookup) (domain.AffinityMatch, bool) {
	if s.stickyKey == "" {
		return domain.AffinityMatch{}, false
	}
	return domain.AffinityMatch{
		KeyID:        s.stickyKey,
		Fingerprint:  "fp_abc",
		Kind:         "prefix_affinity",
		IdleSeconds:  12,
		EstRetention: 0.82,
	}, true
}
func (s *fakeSessions) RecordAffinity(_ domain.AffinityRecord)        {}
func (s *fakeSessions) LookupResponseOwner(_ string) (string, bool)   { return "", false }
func (s *fakeSessions) BindResponseOwner(_, _, _, _, _, _ string)     {}
func (s *fakeSessions) ListActive(_ time.Time) []domain.ActiveSession { return s.active }
func (s *fakeSessions) Clear(_, _ string)                             { s.cleared++ }
func (s *fakeSessions) ShouldKeepSticky(_ domain.AffinityMatch, _ int, _ domain.HealthView, _ float64, _ bool) bool {
	return true
}

type fakeOps struct {
	syncModels []string
	syncErr    error
	probeRes   ProbeResult
}

func (o *fakeOps) SyncModels(_ context.Context, _ *domain.Upstream, _ string) ([]string, error) {
	if o.syncErr != nil {
		return nil, o.syncErr
	}
	return o.syncModels, nil
}
func (o *fakeOps) ProbeKey(_ context.Context, _ *domain.Upstream, _ *domain.UpstreamKey, model string) ProbeResult {
	res := o.probeRes
	if res.Model == "" {
		res.Model = model
	}
	return res
}
func (o *fakeOps) RetryBudgetActiveRatio() float64 { return 0.04 }

// --- Test Harness ---

func setupAdminTest(t *testing.T) (http.Handler, *fakeStore, *fakeRouting, *fakeScheduler, *fakeHealth, *fakeSessions, *fakeOps, *http.Cookie) {
	t.Helper()

	fastParams := &argon2id.Params{
		Memory:      4 * 1024,
		Iterations:  1,
		Parallelism: 1,
		SaltLength:  16,
		KeyLength:   32,
	}
	authMgr, err := NewAuthManagerWithParams("super-secret-pass", []byte("0123456789abcdef0123456789abcdef"), time.Hour, fastParams)
	if err != nil {
		t.Fatalf("NewAuthManager: %v", err)
	}

	st := newFakeStore()
	rt := &fakeRouting{store: st}
	sc := &fakeScheduler{}
	hl := &fakeHealth{scoreByKey: map[string]float64{}}
	inf := &fakeInflight{total: 5}
	ses := &fakeSessions{}
	ops := &fakeOps{
		syncModels: []string{"claude-sonnet-4-20250514", "claude-opus-4-20250514"},
		probeRes:   ProbeResult{Ok: true, StatusCode: 200, LatencyMs: 120},
	}

	srv := NewServer(Dependencies{
		Version:     "1.0.0-test",
		Auth:        authMgr,
		Store:       st,
		Routing:     rt,
		Scheduler:   sc,
		Health:      hl,
		Inflight:    inf,
		Sessions:    ses,
		UpstreamOps: ops,
		SSEInterval: 30 * time.Millisecond,
	})

	root := chi.NewRouter()
	root.Mount("/api/admin", srv.Handler())

	// Perform login to grab a valid cookie for authenticated tests.
	loginReq := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", strings.NewReader(`{"password":"super-secret-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	root.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected login 200, got %d: %s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected session cookie after login")
	}

	return root, st, rt, sc, hl, ses, ops, cookies[0]
}

// --- Tests ---

func TestAdminAuth_CookieFlowAndProtection(t *testing.T) {
	handler, _, _, _, _, _, _, validCookie := setupAdminTest(t)

	// 1. Public /auth/status unauthenticated -> 200 authenticated: false
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/auth/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /auth/status, got %d", rec.Code)
	}
	var stResp gen.AuthStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &stResp); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if stResp.Authenticated || stResp.Version != "1.0.0-test" {
		t.Fatalf("unexpected unauthenticated status: %+v", stResp)
	}

	// 2. Protected route without cookie -> 401
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/overview", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without cookie, got %d", rec.Code)
	}

	// 3. SSE route without cookie -> 401
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/events", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on /events without cookie, got %d", rec.Code)
	}

	// 4. Wrong password -> 401 and no session cookie
	badLogin := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", strings.NewReader(`{"password":"wrong"}`))
	badLogin.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, badLogin)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong password, got %d", rec.Code)
	}

	// 5. Verify cookie attributes (HttpOnly, SameSite=Lax)
	if !validCookie.HttpOnly || validCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected HttpOnly SameSite=Lax cookie, got HttpOnly=%v SameSite=%v", validCookie.HttpOnly, validCookie.SameSite)
	}

	// 6. Tampered cookie -> 401
	tampered := &http.Cookie{Name: SessionCookieName, Value: validCookie.Value + "x"}
	req := httptest.NewRequest(http.MethodGet, "/api/admin/overview", nil)
	req.AddCookie(tampered)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for tampered cookie, got %d", rec.Code)
	}

	// 7. Valid cookie on /auth/status -> authenticated: true
	req = httptest.NewRequest(http.MethodGet, "/api/admin/auth/status", nil)
	req.AddCookie(validCookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	_ = json.Unmarshal(rec.Body.Bytes(), &stResp)
	if !stResp.Authenticated {
		t.Fatalf("expected authenticated: true with valid cookie")
	}

	// 8. Logout clears cookie -> 204 + MaxAge < 0
	req = httptest.NewRequest(http.MethodPost, "/api/admin/auth/logout", nil)
	req.AddCookie(validCookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on logout, got %d", rec.Code)
	}
	cleared := rec.Result().Cookies()
	if len(cleared) == 0 || cleared[0].MaxAge >= 0 {
		t.Fatalf("expected logout to clear session cookie, got %+v", cleared)
	}
}

func TestAdmin_UpstreamsKeysSyncProbeResetAndClientKeys(t *testing.T) {
	handler, _, rt, _, hl, _, ops, cookie := setupAdminTest(t)

	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Create upstream
	rec := doJSON(http.MethodPost, "/api/admin/upstreams", `{
		"name":"Anthropic Main",
		"protocol":"anthropic",
		"baseUrl":"https://api.anthropic.com/"
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create upstream expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var upView gen.UpstreamView
	if err := json.Unmarshal(rec.Body.Bytes(), &upView); err != nil {
		t.Fatalf("decode upstream: %v", err)
	}
	if upView.BaseUrl != "https://api.anthropic.com" {
		t.Fatalf("expected trimmed trailing slash on baseUrl, got %q", upView.BaseUrl)
	}

	// Create upstream key
	rec = doJSON(http.MethodPost, "/api/admin/upstreams/"+upView.Id+"/keys", `{
		"name":"Key #1",
		"secret":"sk-ant-api03-secret-value-1234567890",
		"maxConcurrency":8
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create key expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var keyView gen.UpstreamKeyView
	_ = json.Unmarshal(rec.Body.Bytes(), &keyView)
	if strings.Contains(keyView.SecretHint, "secret-value") {
		t.Fatalf("secret hint leaked plaintext: %q", keyView.SecretHint)
	}

	// Sync models
	rec = doJSON(http.MethodPost, "/api/admin/upstreams/"+upView.Id+"/sync-models", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sync-models expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var syncResp gen.SyncModelsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &syncResp)
	if syncResp.SyncedCount != 2 {
		t.Fatalf("expected 2 synced models, got %d", syncResp.SyncedCount)
	}

	// Sync models error -> 502
	ops.syncErr = errors.New("upstream 503")
	rec = doJSON(http.MethodPost, "/api/admin/upstreams/"+upView.Id+"/sync-models", "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on sync error, got %d", rec.Code)
	}
	ops.syncErr = nil

	// Probe key
	rec = doJSON(http.MethodPost, "/api/admin/upstream-keys/"+keyView.Id+"/probe", `{"model":"claude-sonnet-4-20250514"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("probe expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var probeResp gen.ProbeKeyResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &probeResp)
	if !probeResp.Ok || probeResp.LatencyMs != 120 || len(hl.probedCalled) != 1 {
		t.Fatalf("unexpected probe result: %+v, probedCalled=%v", probeResp, hl.probedCalled)
	}

	// Probe key when UpstreamOps already recorded health (e.g. real executor.Engine) -> must not double-record
	ops.probeRes.HealthRecorded = true
	rec = doJSON(http.MethodPost, "/api/admin/upstream-keys/"+keyView.Id+"/probe", `{"model":"claude-sonnet-4-20250514"}`)
	if rec.Code != http.StatusOK || len(hl.probedCalled) != 1 {
		t.Fatalf("expected admin handler not to duplicate RecordProbeResult when HealthRecorded=true, code=%d probedCalled=%v", rec.Code, hl.probedCalled)
	}
	ops.probeRes.HealthRecorded = false

	// Reset health
	rec = doJSON(http.MethodPost, "/api/admin/upstream-keys/"+keyView.Id+"/reset-health", "")
	if rec.Code != http.StatusOK || len(hl.resetCalled) != 1 {
		t.Fatalf("reset health failed: code=%d resetCalled=%v", rec.Code, hl.resetCalled)
	}

	// Create ClientKey -> returns plaintext token sk-vrn-... once
	rec = doJSON(http.MethodPost, "/api/admin/client-keys", `{"name":"laptop-cli","maxConcurrency":4}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create client key expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var ckResp gen.ClientKeyCreateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &ckResp)
	if !strings.HasPrefix(ckResp.PlaintextToken, "sk-vrn-") {
		t.Fatalf("expected sk-vrn- token prefix, got %q", ckResp.PlaintextToken)
	}
	if ckResp.Key.TokenPrefix == ckResp.PlaintextToken {
		t.Fatalf("tokenPrefix must be masked, not plaintext")
	}

	// Cannot delete default group -> 400
	rec = doJSON(http.MethodDelete, "/api/admin/groups/grp_default", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when deleting default group, got %d", rec.Code)
	}

	if rt.reloads < 4 {
		t.Fatalf("expected routing reloads after mutations, got %d", rt.reloads)
	}
}

func TestAdmin_SimulateRouteGroupAndLogs(t *testing.T) {
	handler, st, rt, sc, _, ses, _, cookie := setupAdminTest(t)

	up := &domain.Upstream{ID: "up_1", Name: "Primary", Protocol: domain.ProtocolAnthropic}
	k1 := &domain.UpstreamKey{ID: "uk_1", UpstreamID: "up_1", Name: "K1", MaxConcurrency: 10}
	k2 := &domain.UpstreamKey{ID: "uk_2", UpstreamID: "up_1", Name: "K2", MaxConcurrency: 10}
	rt.candidates = []domain.Candidate{
		{GroupID: "grp_default", Upstream: up, Key: k1, UpstreamModel: "claude-sonnet-4", IsPassthrough: true, CostMultiplier: 0.5, Priority: 100, Weight: 100},
		{GroupID: "grp_default", Upstream: up, Key: k2, UpstreamModel: "claude-sonnet-4", IsPassthrough: true, CostMultiplier: 1.0, Priority: 90, Weight: 100},
	}
	ses.stickyKey = "uk_1"

	simBody := `{
		"model":"claude-sonnet-4",
		"inboundProtocol":"anthropic",
		"strategyOverride":"auto_speed",
		"estimatedInputTokens":24000,
		"sessionKey":"sess-123",
		"seed":"fixed-seed"
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/admin/groups/grp_default/simulate", strings.NewReader(simBody))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("simulate expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var simResp gen.SimulateRouteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &simResp); err != nil {
		t.Fatalf("decode simulate response: %v", err)
	}
	if simResp.EffectiveStrategy != gen.RoutingStrategyAutoSpeed {
		t.Fatalf("expected auto_speed override, got %q", simResp.EffectiveStrategy)
	}
	if len(simResp.Candidates) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(simResp.Candidates))
	}
	if simResp.StickyCandidateKeyId == nil || *simResp.StickyCandidateKeyId != "uk_1" {
		t.Fatalf("expected sticky candidate uk_1, got %v", simResp.StickyCandidateKeyId)
	}
	if sc.lastReq.Seed != "fixed-seed" || sc.lastReq.EstimatedInputTokens != 24000 {
		t.Fatalf("unexpected plan request passed to scheduler: %+v", sc.lastReq)
	}

	// Request logs detail with AttemptTrail & ScoreTrace
	st.logs["req_1"] = domain.RequestLog{
		ID:               "req_1",
		CreatedAt:        time.Now().UTC(),
		ClientKeyID:      "ck_1",
		GroupID:          "grp_default",
		RoutingStrategy:  domain.StrategyAutoCost,
		InboundProtocol:  domain.ProtocolAnthropic,
		UpstreamProtocol: domain.ProtocolAnthropic,
		IsPassthrough:    true,
		RequestedModel:   "claude-sonnet-4",
		UpstreamModel:    "claude-sonnet-4",
		StatusCode:       200,
		Attempts:         2,
		AttemptTrail: []domain.AttemptRecord{
			{Attempt: 1, UpstreamID: "up_1", KeyID: "uk_2", StatusCode: 200, GateVerdict: "empty_stream", ErrorClass: domain.ErrClassFake200EmptyStream},
			{Attempt: 2, UpstreamID: "up_1", KeyID: "uk_1", StatusCode: 200, GateVerdict: "valid", Won: true},
		},
		ScoreTrace: []domain.CandidateScoreTrace{
			{Rank: 1, UpstreamID: "up_1", KeyID: "uk_1", UpstreamProtocol: domain.ProtocolAnthropic, Tier: domain.TierHealthy, WinProbability: 0.72},
		},
	}

	detailReq := httptest.NewRequest(http.MethodGet, "/api/admin/logs/req_1", nil)
	detailReq.AddCookie(cookie)
	detailRec := httptest.NewRecorder()
	handler.ServeHTTP(detailRec, detailReq)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("log detail expected 200, got %d: %s", detailRec.Code, detailRec.Body.String())
	}
	var detail gen.RequestLogDetailResponse
	_ = json.Unmarshal(detailRec.Body.Bytes(), &detail)
	if len(detail.AttemptTrail) != 2 || len(detail.ScoreTrace) != 1 {
		t.Fatalf("expected 2 attempts and 1 score trace, got %d / %d", len(detail.AttemptTrail), len(detail.ScoreTrace))
	}

	// Missing log detail -> 404
	notFoundReq := httptest.NewRequest(http.MethodGet, "/api/admin/logs/req_missing", nil)
	notFoundReq.AddCookie(cookie)
	notFoundRec := httptest.NewRecorder()
	handler.ServeHTTP(notFoundRec, notFoundReq)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("missing log expected 404, got %d", notFoundRec.Code)
	}
}

func TestAdmin_GroupsPricesSessionsAndKeyUpdates(t *testing.T) {
	handler, st, _, _, _, ses, _, cookie := setupAdminTest(t)

	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Create custom route group with manual strategy & bindings
	rec := doJSON(http.MethodPost, "/api/admin/groups", `{
		"slug":"claude-manual",
		"name":"Claude Manual",
		"routingStrategy":"manual",
		"hedgeEnabled":true,
		"firstContentTimeoutMs":12000,
		"maxSwitches":4,
		"outlierMaxEjectionPct":15,
		"bindings":[{"upstreamId":"up_1","priorityOverride":200,"weightOverride":80,"modelRewrites":{"sonnet":"claude-sonnet-4"}}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create group expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var grp gen.RouteGroupView
	_ = json.Unmarshal(rec.Body.Bytes(), &grp)
	if grp.RoutingStrategy != gen.RoutingStrategyManual || len(grp.Bindings) != 1 {
		t.Fatalf("unexpected group view: %+v", grp)
	}

	// Update group
	rec = doJSON(http.MethodPut, "/api/admin/groups/"+grp.Id, `{
		"slug":"claude-manual",
		"name":"Claude Manual Updated",
		"routingStrategy":"auto_success"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update group expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Delete custom group -> 204
	rec = doJSON(http.MethodDelete, "/api/admin/groups/"+grp.Id, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete custom group expected 204, got %d", rec.Code)
	}

	// Model prices upsert + list + delete
	rec = doJSON(http.MethodPost, "/api/admin/model-prices", `{
		"modelPattern":"claude-sonnet-4*",
		"vendor":"anthropic",
		"inputPerMillion":3.0,
		"outputPerMillion":15.0
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("upsert price expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var mp gen.ModelPriceView
	_ = json.Unmarshal(rec.Body.Bytes(), &mp)
	if mp.CacheReadRatio != 0.1 || mp.CacheWriteRatio != 1.25 || mp.Source != gen.ModelPriceViewSourceManual {
		t.Fatalf("expected default cache ratios 0.1 / 1.25 and manual source, got %+v", mp)
	}

	rec = doJSON(http.MethodGet, "/api/admin/model-prices/sync-settings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get price sync settings expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schema":"cchp.pricing-table/v1","version":"vtest1","models":[{"model_name":"gpt-6.2-sol","vendor":"openai","pricing":[{"provider":"openai","official":true,"charges":{"prompt":{"unit":"per_M_tokens","price":"2"},"completion":{"unit":"per_M_tokens","price":"10"},"cache_read":{"unit":"per_M_tokens","price":"0.1"},"cache_write":{"unit":"per_M_tokens","price":"2.5"}}}]}]}`))
	}))
	defer catalogSrv.Close()

	rec = doJSON(http.MethodPut, "/api/admin/model-prices/sync-settings", `{"catalogUrl":"`+catalogSrv.URL+`","autoSyncEnabled":true,"intervalMinutes":180}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("put price sync settings expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(http.MethodPost, "/api/admin/model-prices/sync", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sync prices expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var syncRes gen.ModelPriceSyncResultResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &syncRes)
	if syncRes.UpsertedCount != 1 || syncRes.Settings.CatalogVersion == nil || *syncRes.Settings.CatalogVersion != "vtest1" {
		t.Fatalf("unexpected sync response: %+v", syncRes)
	}

	rec = doJSON(http.MethodGet, "/api/admin/model-prices", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list prices expected 200, got %d", rec.Code)
	}

	rec = doJSON(http.MethodDelete, "/api/admin/model-prices/"+mp.Id, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete price expected 204, got %d", rec.Code)
	}

	// Active sessions list & clear
	ses.active = []domain.ActiveSession{
		{
			Fingerprint:  "fp_deadbeef",
			Kind:         "prefix_affinity",
			Vendor:       "anthropic",
			Model:        "claude-sonnet-4",
			UpstreamID:   "up_1",
			UpstreamName: "Anthropic",
			KeyID:        "uk_1",
			KeyName:      "Key #1",
			Hits:         7,
			IdleSeconds:  18,
			EstRetention: 0.78,
			LastSeenAt:   time.Now().UTC(),
		},
	}
	rec = doJSON(http.MethodGet, "/api/admin/sessions", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list sessions expected 200, got %d", rec.Code)
	}
	var sessResp gen.SessionListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &sessResp)
	if len(sessResp.Items) != 1 || sessResp.Items[0].Fingerprint != "fp_deadbeef" {
		t.Fatalf("unexpected sessions response: %+v", sessResp)
	}
	rec = doJSON(http.MethodDelete, "/api/admin/sessions?keyId=uk_1", "")
	if rec.Code != http.StatusNoContent || ses.cleared != 1 {
		t.Fatalf("clear sessions failed: code=%d cleared=%d", rec.Code, ses.cleared)
	}

	// Update upstream key without secret preserves existing secret
	st.upstreams["up_x"] = domain.Upstream{ID: "up_x", Name: "X", Protocol: domain.ProtocolOpenAIChat, BaseURL: "https://api.openai.com"}
	st.upstreamKeys["uk_x"] = domain.UpstreamKey{ID: "uk_x", UpstreamID: "up_x", Name: "Old", SecretPlain: "sk-keep-me", SecretHint: "sk-kee...p-me", MaxConcurrency: 5, Enabled: true}
	rec = doJSON(http.MethodPut, "/api/admin/upstream-keys/uk_x", `{"name":"Renamed","maxConcurrency":12}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update key expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if st.upstreamKeys["uk_x"].SecretPlain != "sk-keep-me" || st.upstreamKeys["uk_x"].Name != "Renamed" {
		t.Fatalf("expected secret preserved on omit, got %+v", st.upstreamKeys["uk_x"])
	}
}

func TestAdmin_SSEOverviewStream(t *testing.T) {
	handler, _, _, _, _, _, _, cookie := setupAdminTest(t)

	ts := httptest.NewServer(handler)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/admin/events", nil)
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect SSE: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 SSE, got %d", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", resp.Header.Get("Content-Type"))
	}

	scanner := bufio.NewScanner(resp.Body)
	var dataLine string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			dataLine = strings.TrimPrefix(line, "data: ")
			break
		}
	}
	if dataLine == "" {
		t.Fatalf("expected SSE data line, got empty")
	}
	var ov gen.OverviewResponse
	if err := json.Unmarshal([]byte(dataLine), &ov); err != nil {
		t.Fatalf("decode overview SSE JSON: %v (raw=%q)", err, dataLine)
	}
	if ov.TotalRequests != 42 || ov.ActiveInflight != 5 {
		t.Fatalf("unexpected overview payload: %+v", ov)
	}
}

func TestAdmin_FetchModelsRatioSyncNewApiGroupsAndBatchKeys(t *testing.T) {
	handler, st, _, _, hl, _, _, cookie := setupAdminTest(t)

	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Mock New-API + OpenAI models upstream server
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"claude-sonnet-4-20250514"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/self":
			_, _ = w.Write([]byte(`{"success":true,"data":{"group":"default"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/self/groups":
			_, _ = w.Write([]byte(`{"success":true,"data":{"default":{"desc":"Default","ratio":1.0},"svip":{"desc":"SVIP","ratio":0.6}}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/pricing":
			_, _ = w.Write([]byte(`{
				"success":true,
				"group_ratio":{"default":1.0,"svip":0.6},
				"data":[
					{"model_name":"gpt-4o","enable_groups":["default","svip"],"supported_endpoint_types":["openai"]},
					{"model_name":"claude-sonnet-4-20250514","enable_groups":["svip"],"supported_endpoint_types":["anthropic"]}
				]
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/token/":
			_, _ = w.Write([]byte(`{"success":true,"data":[{"id":55,"name":"svip-tok","key":"sviptokensecret1234","status":1,"group":"svip"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/token/55/key":
			_, _ = w.Write([]byte(`{"success":true,"data":{"key":"sviptokensecret1234"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstreamSrv.Close()

	// 1. POST /upstreams/fetch-models (unsaved preview)
	rec := doJSON(http.MethodPost, "/api/admin/upstreams/fetch-models", `{
		"protocol":"openai_chat",
		"baseUrl":"`+upstreamSrv.URL+`",
		"secret":"sk-temp-preview"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("fetch-models expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var fmResp gen.FetchModelsPreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &fmResp)
	if len(fmResp.Models) != 2 || fmResp.Source != "v1/models" {
		t.Fatalf("unexpected fetch-models response: %+v", fmResp)
	}

	// 2. Create New-API upstream with channel discount 0.5 without mgmt token first, create manual key with explicit groupIds
	rec = doJSON(http.MethodPost, "/api/admin/upstreams", `{
		"name":"NewAPI Relay",
		"protocol":"openai_chat",
		"baseUrl":"`+upstreamSrv.URL+`",
		"costMultiplier":0.5,
		"upstreamType":"new_api"
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create upstream expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var upView gen.UpstreamView
	_ = json.Unmarshal(rec.Body.Bytes(), &upView)
	if upView.UpstreamType != gen.NewApi || upView.CostMultiplier != 0.5 {
		t.Fatalf("expected upstreamType new_api and costMultiplier 0.5, got type=%q cost=%v", upView.UpstreamType, upView.CostMultiplier)
	}

	rec = doJSON(http.MethodPost, "/api/admin/upstreams/"+upView.Id+"/keys", `{
		"name":"Manual Key",
		"secret":"sk-manual-only-999",
		"groupIds":["grp_default"],
		"modelSyncExclusions":["gpt-3.5-turbo"]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create key expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var keyView gen.UpstreamKeyView
	_ = json.Unmarshal(rec.Body.Bytes(), &keyView)
	if len(keyView.GroupIds) != 1 || keyView.GroupIds[0] != "grp_default" {
		t.Fatalf("expected groupIds [grp_default], got %v", keyView.GroupIds)
	}
	if keyView.GroupMultiplier != 1.0 || keyView.EffectiveCostMultiplier != 0.5 {
		t.Fatalf("expected default groupMultiplier=1.0 and effectiveCostMultiplier=0.5, got group=%v eff=%v", keyView.GroupMultiplier, keyView.EffectiveCostMultiplier)
	}

	// Verify UpdateUpstreamKey omitting groupIds keeps existing GroupIds intact!
	rec = doJSON(http.MethodPut, "/api/admin/upstream-keys/"+keyView.Id, `{"name":"Manual Key Renamed"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update key expected 200, got %d", rec.Code)
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &keyView)
	if len(keyView.GroupIds) != 1 || keyView.GroupIds[0] != "grp_default" {
		t.Fatalf("omitting groupIds on PUT must preserve existing groupIds, got %v", keyView.GroupIds)
	}

	// 3. POST /upstream-keys/{keyId}/sync-ratio without mgmt token -> needs_group_selection, then confirm with {"upstreamGroup":"svip"}
	rec = doJSON(http.MethodPost, "/api/admin/upstream-keys/"+keyView.Id+"/sync-ratio", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("sync-ratio expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var srResp gen.SyncKeyRatioResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &srResp)
	if srResp.Status != gen.SyncKeyRatioResponseStatusNeedsGroupSelection || srResp.CandidateGroups == nil || len(*srResp.CandidateGroups) != 2 {
		t.Fatalf("expected needs_group_selection with 2 candidates, got %+v", srResp)
	}

	rec = doJSON(http.MethodPost, "/api/admin/upstream-keys/"+keyView.Id+"/sync-ratio", `{"upstreamGroup":"svip"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("sync-ratio confirm expected 200, got %d", rec.Code)
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &srResp)
	if srResp.Status != gen.SyncKeyRatioResponseStatusSynced || srResp.Multiplier == nil || *srResp.Multiplier != 0.6 {
		t.Fatalf("expected synced 0.6, got %+v", srResp)
	}
	if srResp.Key == nil || srResp.Key.GroupMultiplier != 0.6 || srResp.Key.EffectiveCostMultiplier < 0.2999 || srResp.Key.EffectiveCostMultiplier > 0.3001 {
		t.Fatalf("expected synced key groupMultiplier=0.6 and effectiveCostMultiplier=0.3 (0.5*0.6), got %+v", srResp.Key)
	}

	// 4. POST /upstreams/{upstreamId}/sync-ratios
	rec = doJSON(http.MethodPost, "/api/admin/upstreams/"+upView.Id+"/sync-ratios", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sync-ratios expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var allRatios gen.SyncUpstreamRatiosResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &allRatios)
	if allRatios.SyncedCount != 1 || allRatios.TotalKeys != 1 {
		t.Fatalf("expected 1/1 synced key, got %+v", allRatios)
	}

	// 5. POST /upstreams/{upstreamId}/newapi/preview & /newapi/sync
	rec = doJSON(http.MethodPost, "/api/admin/upstreams/"+upView.Id+"/newapi/preview", `{
		"mgmtUserId":"1",
		"mgmtToken":"sys-tok-admin",
		"saveCredentials":true
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("newapi preview expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var prevResp gen.NewApiPreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prevResp)
	if len(prevResp.Groups) != 2 {
		t.Fatalf("expected 2 preview groups, got %+v", prevResp)
	}

	rec = doJSON(http.MethodPost, "/api/admin/upstreams/"+upView.Id+"/newapi/sync", `{
		"adoptExistingTokens":true,
		"groups":[{"upstreamGroup":"svip","bindMode":"auto_same_name"}]
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("newapi sync expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var syncGrpResp gen.NewApiSyncResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &syncGrpResp)
	if syncGrpResp.AdoptedKeys != 1 || syncGrpResp.CreatedGroups != 1 || len(syncGrpResp.Items) != 1 {
		t.Fatalf("expected 1 adopted key and 1 created group, got %+v", syncGrpResp)
	}
	adoptedKeyID := syncGrpResp.Items[0].KeyId
	createdGroupID := *syncGrpResp.Items[0].BoundGroupId

	// Verify RouteGroup Update omitting keyBindings preserves KeyBindingsSet=false and reports EffectiveKeyCount
	rec = doJSON(http.MethodPut, "/api/admin/groups/"+createdGroupID, `{
		"slug":"svip",
		"name":"SVIP",
		"routingStrategy":"auto_cost",
		"modelAllowlist":["claude-*","gpt-*"]
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update svip group expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var updatedGroupView gen.RouteGroupView
	_ = json.Unmarshal(rec.Body.Bytes(), &updatedGroupView)
	if updatedGroupView.EffectiveKeyCount != 1 || len(updatedGroupView.ModelAllowlist) != 2 {
		t.Fatalf("unexpected updated svip group view: %+v", updatedGroupView)
	}

	// 6. POST /upstream-keys/batch (add_groups, reset_health, sync_ratios, disable)
	rec = doJSON(http.MethodPost, "/api/admin/upstream-keys/batch", `{
		"keyIds":["`+keyView.Id+`","`+adoptedKeyID+`"],
		"action":"add_groups",
		"groupIds":["grp_default"]
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch add_groups expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(st.upstreamKeys[adoptedKeyID].GroupIDs) != 2 {
		t.Fatalf("expected adopted key to now belong to 2 groups, got %v", st.upstreamKeys[adoptedKeyID].GroupIDs)
	}

	rec = doJSON(http.MethodPost, "/api/admin/upstream-keys/batch", `{
		"keyIds":["`+keyView.Id+`","`+adoptedKeyID+`"],
		"action":"reset_health"
	}`)
	if rec.Code != http.StatusOK || len(hl.resetCalled) < 2 {
		t.Fatalf("batch reset_health failed: code=%d resetCalled=%v", rec.Code, hl.resetCalled)
	}

	rec = doJSON(http.MethodPost, "/api/admin/upstream-keys/batch", `{
		"keyIds":["`+adoptedKeyID+`"],
		"action":"sync_ratios"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch sync_ratios expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var batchResp gen.UpstreamKeysBatchResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &batchResp)
	if batchResp.AffectedCount != 1 || batchResp.SyncedCount == nil || *batchResp.SyncedCount != 1 {
		t.Fatalf("unexpected batch sync_ratios response: %+v", batchResp)
	}
}

type fakeCluster struct {
	mode      string
	healthy   bool
	publishes int
}

func (c *fakeCluster) ClusterMode() string                        { return c.mode }
func (c *fakeCluster) RedisHealthy() bool                         { return c.healthy }
func (c *fakeCluster) PublishRoutingReload(context.Context) error { c.publishes++; return nil }

type fakeQueue struct {
	byKey map[string]int
	total int
}

func (q *fakeQueue) AcquireUpstreamWithQueue(context.Context, string, int, domain.QueueOptions) (int, int64, func(), error) {
	return 1, 0, func() {}, nil
}
func (q *fakeQueue) QueuedCount(keyID string) int { return q.byKey[keyID] }
func (q *fakeQueue) TotalQueued() int             { return q.total }

func TestAdmin_PhaseDCookiesErrorRulesTopologyEventsSSEAndFilters(t *testing.T) {
	fastParams := &argon2id.Params{
		Memory:      4 * 1024,
		Iterations:  1,
		Parallelism: 1,
		SaltLength:  16,
		KeyLength:   32,
	}
	authMgr, err := NewAuthManagerWithParams("vernier-pass", []byte("0123456789abcdef0123456789abcdef"), time.Hour, fastParams)
	if err != nil {
		t.Fatalf("NewAuthManager: %v", err)
	}

	st := newFakeStore()
	rt := &fakeRouting{store: st}
	sc := &fakeScheduler{}
	hl := &fakeHealth{scoreByKey: map[string]float64{}}
	inf := &fakeInflight{total: 2}
	ses := &fakeSessions{}
	rl := ratelimit.NewLimiter()
	q := &fakeQueue{byKey: map[string]int{}, total: 3}
	cl := &fakeCluster{mode: "redis", healthy: true}
	fb := telemetry.NewFlowBus()
	fb.RecordSystemEvent(domain.SystemEvent{
		Level:    "warn",
		Category: "cluster",
		Source:   "redis",
		Message:  "Redis fail-open test",
		Detail:   "timeout",
	})
	fb.OnRequestStart(domain.LiveRouteFlow{
		RequestID:       "req_live_1",
		ClientKeyID:     "ck_1",
		ClientKeyName:   "cli",
		ClientAgent:     "Claude Code",
		InboundProtocol: domain.ProtocolAnthropic,
		Operation:       "messages",
		GroupID:         "grp_default",
		GroupName:       "Default",
		RequestedModel:  "claude-sonnet-4",
		State:           "in_flight",
	})

	srv := NewServer(Dependencies{
		Version:      "2.0.0-vernier",
		Auth:         authMgr,
		Store:        st,
		Routing:      rt,
		Scheduler:    sc,
		Health:       hl,
		Inflight:     inf,
		Sessions:     ses,
		RateLimiter:  rl,
		Queue:        q,
		FlowObserver: fb,
		Cluster:      cl,
		GatewayAddr:  ":8088",
		SSEInterval:  25 * time.Millisecond,
	})

	root := chi.NewRouter()
	root.Mount("/api/admin", srv.Handler())

	// 1. Login issues vernier_session cookie; logout clears it cleanly.
	loginReq := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", strings.NewReader(`{"password":"vernier-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	root.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d", loginRec.Code)
	}
	cookie := loginRec.Result().Cookies()[0]
	if cookie.Name != "vernier_session" {
		t.Fatalf("expected vernier_session cookie, got %q", cookie.Name)
	}

	reqEvents := httptest.NewRequest(http.MethodGet, "/api/admin/system-events?limit=10", nil)
	reqEvents.AddCookie(cookie)
	recEvents := httptest.NewRecorder()
	root.ServeHTTP(recEvents, reqEvents)
	if recEvents.Code != http.StatusOK {
		t.Fatalf("expected vernier_session cookie to authenticate, got %d", recEvents.Code)
	}
	var evResp gen.SystemEventsResponse
	_ = json.Unmarshal(recEvents.Body.Bytes(), &evResp)
	if len(evResp.Items) != 1 || evResp.Items[0].Category != "cluster" || evResp.Items[0].Detail == nil || *evResp.Items[0].Detail != "timeout" {
		t.Fatalf("unexpected system events: %+v", evResp)
	}

	logoutReq := httptest.NewRequest(http.MethodPost, "/api/admin/auth/logout", nil)
	logoutReq.AddCookie(cookie)
	logoutRec := httptest.NewRecorder()
	root.ServeHTTP(logoutRec, logoutReq)
	clearedNames := map[string]bool{}
	for _, c := range logoutRec.Result().Cookies() {
		if c.MaxAge < 0 {
			clearedNames[c.Name] = true
		}
	}
	if !clearedNames["vernier_session"] {
		t.Fatalf("logout must clear vernier_session cookie, got %+v", clearedNames)
	}

	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		return rec
	}

	// 2. ErrorRules CRUD + Cluster reload broadcast + invalid regex 400
	rec := doJSON(http.MethodPost, "/api/admin/error-rules", `{"name":"Bad Regex","action":"passthrough_stop","keywordPattern":"/[unclosed/"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid regex error rule, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(http.MethodPost, "/api/admin/error-rules", `{
		"name":"Safety Passthrough",
		"priority":200,
		"enabled":true,
		"scopeProtocol":"anthropic",
		"statusCodes":[400,422],
		"keywordPattern":"content_policy",
		"action":"passthrough_stop",
		"overrideStatusCode":400,
		"cooldownSeconds":0
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create error rule expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var ruleView gen.ErrorRuleView
	_ = json.Unmarshal(rec.Body.Bytes(), &ruleView)
	if ruleView.Priority != 200 || ruleView.Action != gen.PassthroughStop || len(ruleView.StatusCodes) != 2 {
		t.Fatalf("unexpected error rule view: %+v", ruleView)
	}

	rec = doJSON(http.MethodGet, "/api/admin/error-rules", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list error rules expected 200, got %d", rec.Code)
	}
	var ruleList gen.ErrorRuleListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &ruleList)
	if len(ruleList.Items) != 1 {
		t.Fatalf("expected 1 error rule, got %d", len(ruleList.Items))
	}

	rec = doJSON(http.MethodPut, "/api/admin/error-rules/"+ruleView.Id, `{
		"name":"Safety Passthrough Updated",
		"action":"cooldown_key",
		"cooldownSeconds":60
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update error rule expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &ruleView)
	if ruleView.Action != gen.CooldownKey || ruleView.CooldownSeconds != 60 {
		t.Fatalf("unexpected updated error rule: %+v", ruleView)
	}

	rec = doJSON(http.MethodDelete, "/api/admin/error-rules/"+ruleView.Id, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete error rule expected 204, got %d", rec.Code)
	}
	if cl.publishes < 3 {
		t.Fatalf("expected cluster routing reload broadcast on mutations, got %d", cl.publishes)
	}

	// 3. Upstream / UpstreamKey / RouteGroup / ClientKey Phase D field round-trips + Overview metrics
	rec = doJSON(http.MethodPost, "/api/admin/upstreams", `{
		"name":"PhaseD Up",
		"protocol":"anthropic",
		"baseUrl":"https://api.anthropic.com",
		"paramOverrides":{"?temperature":0.7},
		"paramDeletes":["user"],
		"headerOverrides":{"X-Custom":"1"},
		"headerDeletes":["x-stainless-*"],
		"disabledCapabilities":["web_search"]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create upstream expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var upView gen.UpstreamView
	_ = json.Unmarshal(rec.Body.Bytes(), &upView)
	if len(upView.DisabledCapabilities) != 1 || upView.DisabledCapabilities[0] != gen.WebSearch || upView.ParamOverrides["?temperature"] != 0.7 {
		t.Fatalf("unexpected Phase D upstream fields: %+v", upView)
	}

	rec = doJSON(http.MethodPost, "/api/admin/upstreams/"+upView.Id+"/keys", `{
		"name":"RateKey",
		"secret":"sk-ant-rate-test",
		"maxConcurrency":10,
		"rpmLimit":60,
		"tpmLimit":100000,
		"disabledCapabilities":["vision"]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create key expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var keyView gen.UpstreamKeyView
	_ = json.Unmarshal(rec.Body.Bytes(), &keyView)
	rl.TryReserve("upstream_key", keyView.Id, 60, 100000, 1500)
	q.byKey[keyView.Id] = 2

	rec = doJSON(http.MethodGet, "/api/admin/overview", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("overview expected 200, got %d", rec.Code)
	}
	var ov gen.OverviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &ov)
	if ov.ClusterMode != gen.OverviewResponseClusterModeRedis || !ov.RedisHealthy || ov.QueuedRequests != 3 {
		t.Fatalf("unexpected overview cluster/queue fields: %+v", ov)
	}
	if len(ov.KeyMatrix) != 1 || ov.KeyMatrix[0].CurrentRpm == nil || *ov.KeyMatrix[0].CurrentRpm != 1 ||
		ov.KeyMatrix[0].CurrentTpm == nil || *ov.KeyMatrix[0].CurrentTpm != 1500 ||
		ov.KeyMatrix[0].QueuedWaiters == nil || *ov.KeyMatrix[0].QueuedWaiters != 2 ||
		ov.KeyMatrix[0].RpmLimit == nil || *ov.KeyMatrix[0].RpmLimit != 60 {
		t.Fatalf("unexpected overview keyMatrix rate/queue telemetry: %+v", ov.KeyMatrix)
	}

	// RouteGroup Phase D fields
	rec = doJSON(http.MethodPost, "/api/admin/groups", `{
		"slug":"prod-fallback",
		"name":"Prod Fallback",
		"routingStrategy":"auto_cost",
		"fallbackGroupIds":["grp_default"],
		"modelFallbacks":{"claude-opus-*":["claude-sonnet-4"]},
		"contextFallbacks":{"claude-sonnet-4":"gemini-2.5-pro"},
		"queuePolicy":"drop_oldest",
		"queueMaxSize":64,
		"queueTimeoutMs":3000,
		"stickyWaitMs":800,
		"bindings":[{"upstreamId":"`+upView.Id+`","paramOverrides":{"?max_tokens":4096},"headerDeletes":["x-debug"]}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create group expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var grpView gen.RouteGroupView
	_ = json.Unmarshal(rec.Body.Bytes(), &grpView)
	if grpView.QueuePolicy != gen.DropOldest || grpView.QueueMaxSize != 64 || grpView.StickyWaitMs != 800 ||
		len(grpView.FallbackGroupIds) != 1 || grpView.ContextFallbacks["claude-sonnet-4"] != "gemini-2.5-pro" {
		t.Fatalf("unexpected Phase D route group view: %+v", grpView)
	}

	// Simulate passes RequiredCapabilities and RateUsage to scheduler
	rt.candidates = []domain.Candidate{
		{
			GroupID:       "grp_default",
			Upstream:      &domain.Upstream{ID: upView.Id, Name: upView.Name, Protocol: domain.ProtocolAnthropic},
			Key:           &domain.UpstreamKey{ID: keyView.Id, UpstreamID: upView.Id, Name: keyView.Name, MaxConcurrency: 10, RPMLimit: 60, TPMLimit: 100000},
			UpstreamModel: "claude-sonnet-4",
			IsPassthrough: true,
		},
	}
	rec = doJSON(http.MethodPost, "/api/admin/groups/grp_default/simulate", `{
		"model":"claude-sonnet-4",
		"inboundProtocol":"anthropic",
		"requiredCapabilities":["vision","thinking"]
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("simulate expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(sc.lastReq.RequiredCapabilities) != 2 || sc.lastReq.RateUsage[keyView.Id].CurrentTPM != 1500 {
		t.Fatalf("expected simulate to pass RequiredCapabilities and RateUsage, got caps=%v rate=%+v", sc.lastReq.RequiredCapabilities, sc.lastReq.RateUsage)
	}

	// ClientKey Phase D fields
	rec = doJSON(http.MethodPost, "/api/admin/client-keys", `{"name":"rate-client","rpmLimit":30,"tpmLimit":50000}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create client key expected 201, got %d", rec.Code)
	}
	var ckCreated gen.ClientKeyCreateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &ckCreated)
	if ckCreated.Key.RpmLimit != 30 || ckCreated.Key.TpmLimit != 50000 {
		t.Fatalf("unexpected client key rate limits: %+v", ckCreated.Key)
	}

	// 4. GET /routing-flows & SSE event: topology
	rec = doJSON(http.MethodGet, "/api/admin/routing-flows", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("routing-flows expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var topoResp gen.RoutingTopologyResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &topoResp)
	if topoResp.GatewayAddr != ":8088" || topoResp.ClusterMode != gen.RoutingTopologyResponseClusterModeRedis || topoResp.TotalInflight != 1 {
		t.Fatalf("unexpected routing topology response: %+v", topoResp)
	}

	ts := httptest.NewServer(root)
	defer ts.Close()
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/admin/events", nil)
	sseReq.AddCookie(cookie)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("connect SSE: %v", err)
	}
	defer sseResp.Body.Close()

	scanner := bufio.NewScanner(sseResp.Body)
	var sawOverview, sawTopology bool
	nextIsTopology := false
	for scanner.Scan() {
		line := scanner.Text()
		if line == "event: topology" {
			nextIsTopology = true
			continue
		}
		if strings.HasPrefix(line, "data: ") {
			raw := strings.TrimPrefix(line, "data: ")
			if nextIsTopology {
				var tEvent gen.RoutingTopologyResponse
				if err := json.Unmarshal([]byte(raw), &tEvent); err != nil {
					t.Fatalf("decode topology SSE JSON: %v", err)
				}
				if tEvent.GatewayAddr == ":8088" && tEvent.TotalInflight == 1 {
					sawTopology = true
				}
				nextIsTopology = false
			} else {
				var oEvent gen.OverviewResponse
				if err := json.Unmarshal([]byte(raw), &oEvent); err != nil {
					t.Fatalf("decode overview SSE JSON: %v", err)
				}
				if oEvent.ClusterMode == gen.OverviewResponseClusterModeRedis {
					sawOverview = true
				}
			}
			if sawOverview && sawTopology {
				break
			}
		}
	}
	if !sawOverview || !sawTopology {
		t.Fatalf("expected both overview and topology SSE events, sawOverview=%v sawTopology=%v", sawOverview, sawTopology)
	}

	// 5. ListRequestLogs new filter params & GetRequestLogDetail RequestShape + Forensics
	st.logs["req_forensics"] = domain.RequestLog{
		ID:              "req_forensics",
		CreatedAt:       time.Now().UTC(),
		ClientKeyID:     "ck_1",
		ClientAgent:     "Claude Code",
		Operation:       "messages",
		RejectStage:     "",
		GroupID:         "grp_default",
		RoutingStrategy: domain.StrategyAutoCost,
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		UpstreamID:      upView.Id,
		UpstreamKeyID:   keyView.Id,
		StatusCode:      499,
		ErrorClass:      domain.ErrClassClientCanceled,
		RequestShape: &domain.RequestShapeSummary{
			BodyBytes:    512,
			MessageCount: 2,
			TopLevelKeys: []string{"messages", "model"},
			Capabilities: []domain.Capability{domain.CapThinking},
			Stream:       true,
		},
		AttemptTrail: []domain.AttemptRecord{
			{
				Attempt:            1,
				GroupID:            "grp_default",
				UpstreamID:         upView.Id,
				KeyID:              keyView.Id,
				StatusCode:         400,
				QueuedMs:           45,
				SanitizedSignature: true,
				FallbackReason:     "group_spillover",
				MatchedErrorRule:   "Safety Passthrough",
				GateVerdict:        "http_error",
				Forensics: &domain.AttemptForensics{
					TargetURL:       "https://api.anthropic.com/v1/messages",
					RequestHeaders:  map[string]string{"x-api-key": "[REDACTED]"},
					ResponseHeaders: map[string]string{"request-id": "req_up_123"},
					RawErrorBody:    `{"error":"content_policy"}`,
				},
			},
		},
	}

	rec = doJSON(http.MethodGet, "/api/admin/logs?status=canceled&operation=messages&upstreamId="+upView.Id+"&keyId="+keyView.Id+"&clientKeyId=ck_1&errorClass=client_canceled&q=claude", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list logs with filters expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if st.lastLogFilter.Status != "canceled" || st.lastLogFilter.Operation != "messages" ||
		st.lastLogFilter.UpstreamID != upView.Id || st.lastLogFilter.UpstreamKeyID != keyView.Id ||
		st.lastLogFilter.ClientKeyID != "ck_1" || st.lastLogFilter.ErrorClass != "client_canceled" || st.lastLogFilter.Query != "claude" {
		t.Fatalf("log filter fields not forwarded completely: %+v", st.lastLogFilter)
	}

	rec = doJSON(http.MethodGet, "/api/admin/logs/req_forensics", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get log detail expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var detail gen.RequestLogDetailResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &detail)
	if detail.Summary.ClientAgent == nil || *detail.Summary.ClientAgent != "Claude Code" ||
		detail.Summary.Operation == nil || *detail.Summary.Operation != "messages" ||
		detail.RequestShape == nil || detail.RequestShape.BodyBytes != 512 ||
		len(detail.AttemptTrail) != 1 || detail.AttemptTrail[0].Forensics == nil ||
		detail.AttemptTrail[0].MatchedErrorRule == nil || *detail.AttemptTrail[0].MatchedErrorRule != "Safety Passthrough" ||
		detail.AttemptTrail[0].QueuedMs == nil || *detail.AttemptTrail[0].QueuedMs != 45 ||
		detail.AttemptTrail[0].SanitizedSignature == nil || !*detail.AttemptTrail[0].SanitizedSignature {
		t.Fatalf("unexpected Phase D log detail payload: %+v", detail)
	}
}

type fakeUpdater struct {
	info            selfupdate.VersionInfo
	checkErr        error
	startErr        error
	startedVersion  string
	rollbackErr     error
	rollbackRes     selfupdate.RollbackActionResult
	lastRollbackReq selfupdate.RollbackRequest
}

func (f *fakeUpdater) GetVersionInfo(_ string) selfupdate.VersionInfo {
	return f.info
}

func (f *fakeUpdater) CheckNow(_ context.Context) (selfupdate.VersionInfo, error) {
	return f.info, f.checkErr
}

func (f *fakeUpdater) UpdatePreferences(checkEnabled *bool, channel *string) (selfupdate.VersionInfo, error) {
	if checkEnabled != nil {
		f.info.UpdateCheckEnabled = *checkEnabled
	}
	if channel != nil {
		f.info.UpdateChannel = *channel
	}
	return f.info, nil
}

func (f *fakeUpdater) StartUpdate(version string) error {
	f.startedVersion = version
	return f.startErr
}

func (f *fakeUpdater) Rollback(req selfupdate.RollbackRequest) (selfupdate.RollbackActionResult, error) {
	f.lastRollbackReq = req
	return f.rollbackRes, f.rollbackErr
}

func TestAdmin_SystemVersionWithoutUpdater(t *testing.T) {
	handler, _, _, _, _, _, _, cookie := setupAdminTest(t)

	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// GET /system/version returns safe default with supported: false
	rec := doJSON(http.MethodGet, "/api/admin/system/version", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /system/version expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp gen.SystemVersionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode SystemVersionResponse: %v", err)
	}
	if resp.Version != "1.0.0-test" || resp.SelfUpdate.Supported {
		t.Fatalf("unexpected default SystemVersionResponse: %+v", resp)
	}
	if resp.SelfUpdate.UnsupportedReason == nil || *resp.SelfUpdate.UnsupportedReason != updaterUnavailableReason {
		t.Fatalf("expected unsupportedReason %q, got %v", updaterUnavailableReason, resp.SelfUpdate.UnsupportedReason)
	}

	// Mutating endpoints must return 400 when updater is nil
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/admin/system/version/check", ""},
		{http.MethodPut, "/api/admin/system/version/preferences", `{"updateChannel":"prerelease"}`},
		{http.MethodPost, "/api/admin/system/update", `{"version":"2.0.0"}`},
		{http.MethodPost, "/api/admin/system/update/rollback", `{"dismissNoticeOnly":true}`},
	} {
		r := doJSON(tc.method, tc.path, tc.body)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("%s %s expected 400 without updater, got %d: %s", tc.method, tc.path, r.Code, r.Body.String())
		}
	}
}

func TestAdmin_SystemVersionPreferencesCheckAndRollback(t *testing.T) {
	const embeddedChangelog = `# Changelog

## [0.1.0] - 2026-12-02

Initial Vernier release.

### Features
- Unified LLM router

## [0.0.9] - 2026-11-20

Pre-release baseline.
`
	const remoteChangelog = `# Changelog

## [0.2.0-rc.1] - 2026-12-10

Release candidate for v0.2.0.

### Features
- Experimental fast lane

## [0.1.5] - 2026-12-08

Stable maintenance release.

### Fixes
- Improved retry budget accounting

## [0.1.0] - 2026-12-02

Initial Vernier release.
`

	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = w.Write([]byte(remoteChangelog))
	}))
	defer remoteSrv.Close()

	dataDir := t.TempDir()

	// Seed a previous stable slot and an auto-rollback notice + backup file in manifest.json.
	prevSlotBin := selfupdate.SlotBinaryPath(dataDir, "0.0.9")
	if err := os.MkdirAll(filepath.Dir(prevSlotBin), 0o755); err != nil {
		t.Fatalf("mkdir slot: %v", err)
	}
	if err := os.WriteFile(prevSlotBin, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatalf("write prev slot: %v", err)
	}
	prevSHA, err := selfupdate.FileSHA256(prevSlotBin)
	if err != nil {
		t.Fatalf("hash prev slot: %v", err)
	}
	backupFile := filepath.Join(selfupdate.BackupsDir(dataDir), "pre-v0.1.0-from-v0.0.9-20261202.db")
	if err := os.MkdirAll(filepath.Dir(backupFile), 0o755); err != nil {
		t.Fatalf("mkdir backups: %v", err)
	}
	if err := os.WriteFile(backupFile, []byte("sqlite-backup-bytes"), 0o600); err != nil {
		t.Fatalf("write backup: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	seedManifest := &selfupdate.Manifest{
		ActiveVersion:         "0.1.0",
		PreviousStableVersion: "0.0.9",
		Slots: map[string]selfupdate.SlotMeta{
			"0.0.9": {
				Version:     "0.0.9",
				SHA256:      prevSHA,
				InstalledAt: now.Add(-24 * time.Hour),
				Stable:      true,
			},
			"0.1.0": {
				Version:              "0.1.0",
				InstalledAt:          now.Add(-time.Hour),
				Stable:               true,
				PreUpgradeBackup:     backupFile,
				PreUpgradeBackupSize: 19,
				PreUpgradeBackupAt:   now.Add(-time.Hour),
			},
		},
		RolledBack: &selfupdate.RolledBackNotice{
			FailedVersion:    "0.1.1",
			RestoredVersion:  "0.1.0",
			Reason:           "healthz timeout",
			CrashLogTail:     "panic: boom",
			DatabaseRestored: false,
			OccurredAt:       now,
		},
	}
	if err := selfupdate.SaveManifest(dataDir, seedManifest); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	restartCh := make(chan int, 1)
	supervised := true
	mgr := selfupdate.NewManager(selfupdate.ManagerConfig{
		DataDir:             dataDir,
		CurrentVersion:      "0.1.0",
		BaseVersion:         "0.0.8",
		Supervised:          &supervised,
		RepoSlug:            "acme/vernier",
		EmbeddedChangelog:   embeddedChangelog,
		DefaultCheckEnabled: true,
		DefaultChannel:      selfupdate.ChannelStable,
		ChangelogURL:        remoteSrv.URL + "/CHANGELOG.md",
		HTTPClient:          remoteSrv.Client(),
		GraceSec:            15,
		TriggerRestart: func(code int) {
			select {
			case restartCh <- code:
			default:
			}
		},
	})

	fastParams := &argon2id.Params{Memory: 4 * 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}
	authMgr, err := NewAuthManagerWithParams("ver-pass", []byte("0123456789abcdef0123456789abcdef"), time.Hour, fastParams)
	if err != nil {
		t.Fatalf("NewAuthManager: %v", err)
	}
	srv := NewServer(Dependencies{
		Version: "0.1.0",
		Auth:    authMgr,
		Store:   newFakeStore(),
		Updater: mgr,
	})
	root := chi.NewRouter()
	root.Mount("/api/admin", srv.Handler())

	loginReq := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", strings.NewReader(`{"password":"ver-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	root.ServeHTTP(loginRec, loginReq)
	cookie := loginRec.Result().Cookies()[0]

	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		return rec
	}

	// 1. GET /system/version?since=0.0.9 returns offline whatsNew + rolledBack + rollbackTargets
	rec := doJSON(http.MethodGet, "/api/admin/system/version?since=0.0.9", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /system/version expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var verResp gen.SystemVersionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &verResp); err != nil {
		t.Fatalf("decode GET /system/version: %v", err)
	}
	if verResp.Version != "0.1.0" || verResp.UpdateChannel != gen.Stable || !verResp.UpdateCheckEnabled {
		t.Fatalf("unexpected version header fields: %+v", verResp)
	}
	if len(verResp.WhatsNew) != 1 || verResp.WhatsNew[0].Version != "0.1.0" {
		t.Fatalf("expected 1 offline whatsNew entry (0.1.0), got %+v", verResp.WhatsNew)
	}
	if verResp.SelfUpdate.RolledBack == nil || verResp.SelfUpdate.RolledBack.FailedVersion != "0.1.1" ||
		verResp.SelfUpdate.RolledBack.CrashLogTail == nil || *verResp.SelfUpdate.RolledBack.CrashLogTail != "panic: boom" {
		t.Fatalf("expected rolledBack notice, got %+v", verResp.SelfUpdate.RolledBack)
	}
	if len(verResp.SelfUpdate.RollbackTargets) < 2 || verResp.SelfUpdate.RollbackTargets[0].Id != "previous" ||
		!verResp.SelfUpdate.RollbackTargets[0].HasDatabaseBackup ||
		verResp.SelfUpdate.RollbackTargets[0].BackupSizeBytes == nil || *verResp.SelfUpdate.RollbackTargets[0].BackupSizeBytes != 19 {
		t.Fatalf("unexpected rollbackTargets: %+v", verResp.SelfUpdate.RollbackTargets)
	}

	// 2. POST /system/version/check fetches remote changelog on stable channel -> 0.1.5 (not 0.2.0-rc.1)
	rec = doJSON(http.MethodPost, "/api/admin/system/version/check", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /system/version/check expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var checkResp gen.SystemVersionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &checkResp)
	if !checkResp.UpdateAvailable || checkResp.LatestVersion == nil || *checkResp.LatestVersion != "0.1.5" {
		t.Fatalf("expected stable latestVersion=0.1.5, got %+v", checkResp)
	}
	if len(checkResp.Updates) != 1 || checkResp.Updates[0].Prerelease {
		t.Fatalf("stable channel must exclude prereleases, got %+v", checkResp.Updates)
	}

	// 3. PUT /system/version/preferences -> switch to prerelease -> exposes 0.2.0-rc.1
	rec = doJSON(http.MethodPut, "/api/admin/system/version/preferences", `{"updateChannel":"prerelease"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT preferences prerelease expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var preResp gen.SystemVersionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &preResp)
	if preResp.UpdateChannel != gen.Prerelease || preResp.LatestVersion == nil || *preResp.LatestVersion != "0.2.0-rc.1" {
		t.Fatalf("expected prerelease latestVersion=0.2.0-rc.1, got %+v", preResp)
	}
	if len(preResp.Updates) != 2 || !preResp.Updates[0].Prerelease {
		t.Fatalf("expected 2 updates with prerelease first, got %+v", preResp.Updates)
	}

	// Switch back to stable
	rec = doJSON(http.MethodPut, "/api/admin/system/version/preferences", `{"updateChannel":"stable"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT preferences stable expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var backStable gen.SystemVersionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &backStable)
	if backStable.UpdateChannel != gen.Stable || backStable.LatestVersion == nil || *backStable.LatestVersion != "0.1.5" {
		t.Fatalf("expected stable channel restored with 0.1.5, got %+v", backStable)
	}

	// Invalid channel -> 400
	rec = doJSON(http.MethodPut, "/api/admin/system/version/preferences", `{"updateChannel":"nightly"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid channel expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// Disable updateCheckEnabled -> POST /system/version/check returns 400
	rec = doJSON(http.MethodPut, "/api/admin/system/version/preferences", `{"updateCheckEnabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable check expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(http.MethodPost, "/api/admin/system/version/check", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("check while disabled expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. StartSystemUpdate validation: invalid and not-newer versions return 400
	rec = doJSON(http.MethodPost, "/api/admin/system/update", `{"version":"not-semver"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid version expected 400, got %d", rec.Code)
	}
	rec = doJSON(http.MethodPost, "/api/admin/system/update", `{"version":"0.1.0"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("same version expected 400, got %d", rec.Code)
	}
	rec = doJSON(http.MethodPost, "/api/admin/system/update", `{"version":"0.0.9"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("older version expected 400, got %d", rec.Code)
	}

	// 5. POST /system/update/rollback dismissNoticeOnly clears rolledBack without restarting
	rec = doJSON(http.MethodPost, "/api/admin/system/update/rollback", `{"dismissNoticeOnly":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss notice expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var dismissResp gen.SystemUpdateActionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &dismissResp)
	if !dismissResp.Ok || dismissResp.Restarting {
		t.Fatalf("unexpected dismiss response: %+v", dismissResp)
	}

	// Invalid rollback target -> 400
	rec = doJSON(http.MethodPost, "/api/admin/system/update/rollback", `{"target":"9.9.9"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid rollback target expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// Manual rollback to previous with restoreDatabase -> 200, restarting: true, triggers exit code 42
	rec = doJSON(http.MethodPost, "/api/admin/system/update/rollback", `{"target":"previous","restoreDatabase":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("rollback previous expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var rbResp gen.SystemUpdateActionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &rbResp)
	if !rbResp.Ok || !rbResp.Restarting || rbResp.TargetVersion == nil || *rbResp.TargetVersion != "0.0.9" {
		t.Fatalf("unexpected rollback response: %+v", rbResp)
	}
	select {
	case code := <-restartCh:
		if code != selfupdate.ExitCodeSwitchVersion {
			t.Fatalf("expected restart exit code %d, got %d", selfupdate.ExitCodeSwitchVersion, code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TriggerRestart callback")
	}

	// While phase is restarting (busy), subsequent update or rollback returns 409
	rec = doJSON(http.MethodPost, "/api/admin/system/update", `{"version":"0.2.0"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("busy start update expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(http.MethodPost, "/api/admin/system/update/rollback", `{"target":"base"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("busy rollback expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAdmin_StartSystemUpdate202AndRepoUnbound(t *testing.T) {
	fu := &fakeUpdater{
		info: selfupdate.VersionInfo{
			Version:            "0.1.0",
			UpdateCheckEnabled: true,
			UpdateChannel:      selfupdate.ChannelStable,
			SelfUpdate: selfupdate.SelfUpdateStatus{
				Supported:      true,
				BaseVersion:    "0.1.0",
				RunningVersion: "0.1.0",
				Phase:          selfupdate.PhaseIdle,
				GraceSec:       15,
			},
		},
		checkErr: selfupdate.ErrRepoUnbound,
	}

	fastParams := &argon2id.Params{Memory: 4 * 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}
	authMgr, err := NewAuthManagerWithParams("ver-pass", []byte("0123456789abcdef0123456789abcdef"), time.Hour, fastParams)
	if err != nil {
		t.Fatalf("NewAuthManager: %v", err)
	}
	srv := NewServer(Dependencies{
		Version: "0.1.0",
		Auth:    authMgr,
		Store:   newFakeStore(),
		Updater: fu,
	})
	root := chi.NewRouter()
	root.Mount("/api/admin", srv.Handler())

	loginReq := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", strings.NewReader(`{"password":"ver-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	root.ServeHTTP(loginRec, loginReq)
	cookie := loginRec.Result().Cookies()[0]

	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		return rec
	}

	// CheckNow returning ErrRepoUnbound -> 400
	rec := doJSON(http.MethodPost, "/api/admin/system/version/check", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("repo unbound check expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// StartSystemUpdate success -> 202
	rec = doJSON(http.MethodPost, "/api/admin/system/update", `{"version":"0.2.0"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start update expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var actionResp gen.SystemUpdateActionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &actionResp)
	if !actionResp.Ok || actionResp.Restarting || actionResp.TargetVersion == nil || *actionResp.TargetVersion != "0.2.0" || fu.startedVersion != "0.2.0" {
		t.Fatalf("unexpected 202 update response: %+v startedVersion=%q", actionResp, fu.startedVersion)
	}
}

func TestAdmin_BalanceChecksAndServerChanMaxSettings(t *testing.T) {
	t.Parallel()

	var scmaxPayloads [][]byte
	scmaxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		scmaxPayloads = append(scmaxPayloads, buf.Bytes())
		w.Header().Set("X-Request-ID", "req_test_1")
		_, _ = w.Write([]byte(`{"pushid":"push_test_1","message_id":"msg_test_1"}`))
	}))
	defer scmaxSrv.Close()

	balSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/usage" {
			_, _ = w.Write([]byte(`{"isValid":true,"balance":12.34,"unit":"USD"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer balSrv.Close()

	fs := newFakeStore()
	now := time.Now().UTC()
	fs.upstreams["up_bal"] = domain.Upstream{
		ID:            "up_bal",
		Name:          "sub2-bal",
		Protocol:      domain.ProtocolOpenAIResponses,
		BaseURL:       balSrv.URL,
		UpstreamType:  domain.UpstreamTypeSub2API,
		BalanceConfig: domain.DefaultUpstreamBalanceConfig(),
		Enabled:       true,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	fs.upstreamKeys["uk_bal"] = domain.UpstreamKey{
		ID:          "uk_bal",
		UpstreamID:  "up_bal",
		Name:        "k-bal",
		SecretPlain: "sk-bal-test",
		SecretHint:  "sk-bal...",
		Enabled:     true,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	fastParams := &argon2id.Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}
	authMgr, err := NewAuthManagerWithParams("ver-pass", []byte("0123456789abcdef0123456789abcdef"), time.Hour, fastParams)
	if err != nil {
		t.Fatalf("NewAuthManager: %v", err)
	}

	envKey := "scx-99-abcdef1234567890"
	srv := NewServer(Dependencies{
		Version:              "0.1.0",
		Auth:                 authMgr,
		Store:                fs,
		EnvServerChanSendKey: envKey,
	})
	root := chi.NewRouter()
	root.Mount("/api/admin", srv.Handler())

	loginReq := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", strings.NewReader(`{"password":"ver-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	root.ServeHTTP(loginRec, loginReq)
	cookie := loginRec.Result().Cookies()[0]

	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		return rec
	}

	// 1. Check key balance -> 200
	rec := doJSON(http.MethodPost, "/api/admin/upstream-keys/uk_bal/check-balance", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("check key balance expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var keyResp gen.KeyBalanceCheckResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &keyResp)
	if keyResp.Snapshot == nil || keyResp.Snapshot.Amount == nil || *keyResp.Snapshot.Amount != 12.34 {
		t.Fatalf("unexpected key balance snapshot: %+v", keyResp.Snapshot)
	}

	// 2. Check upstream balance & global sweep
	rec = doJSON(http.MethodPost, "/api/admin/upstreams/up_bal/check-balance", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("check upstream balance expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(http.MethodPost, "/api/admin/upstreams/check-balances", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("check all balances expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Unknown upstream -> 404
	if nf := doJSON(http.MethodPost, "/api/admin/upstreams/up_missing/check-balance", ""); nf.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing upstream, got %d", nf.Code)
	}

	// 4. GET ServerChan Max reflects env fallback & redacts plaintext
	rec = doJSON(http.MethodGet, "/api/admin/notifications/serverchan-max", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get scmax expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), envKey) {
		t.Fatal("ServerChan Max settings response MUST NOT leak plaintext SendKey")
	}
	var scView gen.ServerChanMaxSettingsView
	_ = json.Unmarshal(rec.Body.Bytes(), &scView)
	if scView.SendKeySource != gen.ServerChanMaxSendKeySourceEnv || scView.Uid != "99" || !scView.HasSendKey || scView.ResolvedBaseUrl != "https://99.max.ft07.com" {
		t.Fatalf("unexpected env fallback view: %+v", scView)
	}

	// 5. Validation rejects invalid sendKey & localhost actionBaseUrl
	badSK := `{"enabled":true,"sendKey":"bad-key","notifyOnLow":true,"notifyOnEmpty":true,"notifyOnError":false,"notifyOnRecovered":false,"cooldownMinutes":60}`
	if r := doJSON(http.MethodPut, "/api/admin/notifications/serverchan-max", badSK); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid sendKey, got %d", r.Code)
	}
	badURL := `{"enabled":true,"actionBaseUrl":"http://localhost:8080","notifyOnLow":true,"notifyOnEmpty":true,"notifyOnError":false,"notifyOnRecovered":false,"cooldownMinutes":60}`
	if r := doJSON(http.MethodPut, "/api/admin/notifications/serverchan-max", badURL); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on non-public actionBaseUrl, got %d", r.Code)
	}

	// 6. Save valid DB settings pointing baseUrl to mock server & trigger test push
	goodBody := `{"enabled":true,"sendKey":"scx-123-0123456789abcdef","baseUrl":"` + scmaxSrv.URL + `","tags":["prod","alert"],"actionBaseUrl":"https://vernier.example.com","notifyOnLow":true,"notifyOnEmpty":true,"notifyOnError":true,"notifyOnRecovered":true,"cooldownMinutes":30}`
	rec = doJSON(http.MethodPut, "/api/admin/notifications/serverchan-max", goodBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("put scmax expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "0123456789abcdef") {
		t.Fatal("PUT response MUST NOT leak plaintext SendKey")
	}

	rec = doJSON(http.MethodPost, "/api/admin/notifications/serverchan-max/test", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("test scmax push expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(scmaxPayloads) != 1 {
		t.Fatalf("expected 1 test HTTP delivery, got %d", len(scmaxPayloads))
	}
}

func TestHandleSSE_ExitsImmediatelyOnServerShutdown(t *testing.T) {
	fastParams := &argon2id.Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}
	authMgr, err := NewAuthManagerWithParams("sse-pass", []byte("0123456789abcdef0123456789abcdef"), time.Hour, fastParams)
	if err != nil {
		t.Fatalf("NewAuthManager: %v", err)
	}

	srv := NewServer(Dependencies{
		Version:     "0.1.0",
		Auth:        authMgr,
		Store:       newFakeStore(),
		SSEInterval: 10 * time.Second,
	})
	root := chi.NewRouter()
	root.Mount("/api/admin", srv.Handler())

	ts := httptest.NewUnstartedServer(root)
	ts.Config.RegisterOnShutdown(srv.Shutdown)
	ts.Start()
	defer ts.Close()

	loginReq, err := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/auth/login", strings.NewReader(`{"password":"sse-pass"}`))
	if err != nil {
		t.Fatalf("new login req: %v", err)
	}
	loginReq.Header.Set("Content-Type", "application/json")
	loginResp, err := ts.Client().Do(loginReq)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	cookies := loginResp.Cookies()
	_ = loginResp.Body.Close()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie from login")
	}

	sseReq, err := http.NewRequest(http.MethodGet, ts.URL+"/api/admin/events", nil)
	if err != nil {
		t.Fatalf("new sse req: %v", err)
	}
	sseReq.AddCookie(cookies[0])
	sseResp, err := ts.Client().Do(sseReq)
	if err != nil {
		t.Fatalf("open sse: %v", err)
	}
	defer sseResp.Body.Close()

	reader := bufio.NewReader(sseResp.Body)
	firstLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read first SSE line: %v", err)
	}
	if !strings.HasPrefix(firstLine, "data: ") {
		t.Fatalf("expected initial SSE data frame, got %q", firstLine)
	}

	// Trigger graceful HTTP shutdown with a tight 1s budget (well under the 15s grace period);
	// HandleSSE must return immediately via srv.Shutdown() without hitting context.DeadlineExceeded.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if err := ts.Config.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("expected clean graceful HTTP shutdown with open SSE client, got err=%v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("expected instant SSE shutdown (<500ms), took %s", elapsed)
	}
}

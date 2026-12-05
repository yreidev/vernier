package upstreamsync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

// --- In-memory Store & Routing test doubles ---

type memSyncStore struct {
	mu        sync.Mutex
	upstreams map[string]domain.Upstream
	keys      map[string]domain.UpstreamKey
	groups    map[string]domain.RouteGroup
	prices    map[string]domain.ModelPrice
	priceSync domain.ModelPriceSyncSettings
}

func newMemSyncStore() *memSyncStore {
	now := time.Now().UTC()
	return &memSyncStore{
		upstreams: make(map[string]domain.Upstream),
		keys:      make(map[string]domain.UpstreamKey),
		prices:    make(map[string]domain.ModelPrice),
		priceSync: domain.ModelPriceSyncSettings{
			CatalogURL:      domain.DefaultPricingCatalogURL,
			AutoSyncEnabled: false,
			IntervalMinutes: domain.DefaultPricingCatalogIntervalMinutes,
		},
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
				Enabled:               true,
				CreatedAt:             now,
				UpdatedAt:             now,
			},
		},
	}
}

func (m *memSyncStore) ListUpstreams(_ context.Context) ([]domain.Upstream, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.Upstream, 0, len(m.upstreams))
	for _, u := range m.upstreams {
		cp := u
		cp.Keys = m.keysForUpstreamLocked(u.ID)
		out = append(out, cp)
	}
	return out, nil
}

func (m *memSyncStore) GetUpstream(_ context.Context, id string) (*domain.Upstream, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.upstreams[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := u
	cp.Keys = m.keysForUpstreamLocked(u.ID)
	return &cp, nil
}

func (m *memSyncStore) keysForUpstreamLocked(upstreamID string) []domain.UpstreamKey {
	var list []domain.UpstreamKey
	for _, k := range m.keys {
		if k.UpstreamID == upstreamID {
			cp := k
			cp.ModelAllowlist = slices.Clone(k.ModelAllowlist)
			cp.ModelSyncExclusions = slices.Clone(k.ModelSyncExclusions)
			cp.GroupIDs = slices.Clone(k.GroupIDs)
			list = append(list, cp)
		}
	}
	slices.SortFunc(list, func(a, b domain.UpstreamKey) int {
		return strings.Compare(a.ID, b.ID)
	})
	return list
}

func (m *memSyncStore) UpdateUpstream(_ context.Context, u *domain.Upstream) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.upstreams[u.ID]
	if !ok {
		return ErrNotFound
	}
	cp := *u
	if !cp.ClearMgmtToken && strings.TrimSpace(cp.MgmtTokenPlain) == "" {
		cp.MgmtTokenPlain = existing.MgmtTokenPlain
		cp.MgmtTokenHint = existing.MgmtTokenHint
	}
	cp.SupportedModels = slices.Clone(u.SupportedModels)
	m.upstreams[u.ID] = cp
	return nil
}

func (m *memSyncStore) GetUpstreamKey(_ context.Context, keyID string) (*domain.UpstreamKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[keyID]
	if !ok {
		return nil, ErrNotFound
	}
	cp := k
	cp.ModelAllowlist = slices.Clone(k.ModelAllowlist)
	cp.ModelSyncExclusions = slices.Clone(k.ModelSyncExclusions)
	cp.GroupIDs = slices.Clone(k.GroupIDs)
	return &cp, nil
}

func (m *memSyncStore) CreateUpstreamKey(_ context.Context, k *domain.UpstreamKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *k
	cp.ModelAllowlist = slices.Clone(k.ModelAllowlist)
	cp.ModelSyncExclusions = slices.Clone(k.ModelSyncExclusions)
	cp.GroupIDs = slices.Clone(k.GroupIDs)
	m.keys[k.ID] = cp
	return nil
}

func (m *memSyncStore) UpdateUpstreamKey(_ context.Context, k *domain.UpstreamKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.keys[k.ID]
	if !ok {
		return ErrNotFound
	}
	cp := *k
	if cp.SecretPlain == "" {
		cp.SecretPlain = existing.SecretPlain
		cp.SecretHint = existing.SecretHint
	}
	if !cp.GroupIDsSet {
		cp.GroupIDs = slices.Clone(existing.GroupIDs)
	} else {
		cp.GroupIDs = slices.Clone(k.GroupIDs)
	}
	cp.ModelAllowlist = slices.Clone(k.ModelAllowlist)
	cp.ModelSyncExclusions = slices.Clone(k.ModelSyncExclusions)
	m.keys[k.ID] = cp
	*k = cp
	return nil
}

func (m *memSyncStore) ListRouteGroups(_ context.Context) ([]domain.RouteGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.RouteGroup, 0, len(m.groups))
	for _, g := range m.groups {
		out = append(out, g)
	}
	return out, nil
}

func (m *memSyncStore) CreateRouteGroup(_ context.Context, g *domain.RouteGroup) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.groups[g.ID] = *g
	return nil
}

func (m *memSyncStore) ReplaceKeyGroups(_ context.Context, keyID string, groupIDs []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[keyID]
	if !ok {
		return ErrNotFound
	}
	k.GroupIDs = dedupAndSortStrings(groupIDs)
	m.keys[keyID] = k
	return nil
}

func (m *memSyncStore) UpdateUpstreamMgmtAuthAndSync(
	_ context.Context,
	upstreamID string,
	mgmtUserID string,
	mgmtTokenPlain string,
	syncCfg *domain.UpstreamSyncConfig,
) (*domain.Upstream, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.upstreams[upstreamID]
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
	m.upstreams[upstreamID] = u
	cp := u
	return &cp, nil
}

func (m *memSyncStore) UpdateUpstreamKeyRatio(
	_ context.Context,
	keyID string,
	multiplier float64,
	upstreamGroup string,
	ratioSource string,
	syncedAt time.Time,
) (*domain.UpstreamKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[keyID]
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
	m.keys[keyID] = k
	cp := k
	return &cp, nil
}

func (m *memSyncStore) UpdateUpstreamBalanceSnapshot(_ context.Context, upstreamID string, snap *domain.BalanceSnapshot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.upstreams[upstreamID]
	if !ok {
		return ErrNotFound
	}
	if snap != nil {
		cp := *snap
		u.BalanceSnapshot = &cp
	} else {
		u.BalanceSnapshot = nil
	}
	m.upstreams[upstreamID] = u
	return nil
}

func (m *memSyncStore) UpdateUpstreamKeyBalanceSnapshot(_ context.Context, keyID string, snap *domain.BalanceSnapshot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[keyID]
	if !ok {
		return ErrNotFound
	}
	if snap != nil {
		cp := *snap
		k.BalanceSnapshot = &cp
	} else {
		k.BalanceSnapshot = nil
	}
	m.keys[keyID] = k
	return nil
}

func (m *memSyncStore) SetUpstreamKeyEnabled(_ context.Context, keyID string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[keyID]
	if !ok {
		return ErrNotFound
	}
	k.Enabled = enabled
	m.keys[keyID] = k
	return nil
}

func (m *memSyncStore) GetModelPriceSyncSettings(_ context.Context) (*domain.ModelPriceSyncSettings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.priceSync
	return &cp, nil
}

func (m *memSyncStore) UpdateModelPriceSyncState(_ context.Context, state *domain.ModelPriceSyncSettings) (*domain.ModelPriceSyncSettings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if state.LastSyncedAt != nil {
		t := state.LastSyncedAt.UTC()
		m.priceSync.LastSyncedAt = &t
	}
	m.priceSync.LastSyncStatus = state.LastSyncStatus
	m.priceSync.LastSyncMessage = state.LastSyncMessage
	if state.CatalogVersion != "" {
		m.priceSync.CatalogVersion = state.CatalogVersion
	}
	if state.CatalogRefreshedAt != "" {
		m.priceSync.CatalogRefreshedAt = state.CatalogRefreshedAt
	}
	if state.SyncedCount > 0 || state.LastSyncStatus == "ok" {
		m.priceSync.SyncedCount = state.SyncedCount
	}
	cp := m.priceSync
	return &cp, nil
}

func (m *memSyncStore) SyncCatalogModelPrices(_ context.Context, items []domain.ModelPrice) (int, int, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := make(map[string]bool, len(items))
	var upserted, removed, skippedManual int
	for _, it := range items {
		lower := strings.ToLower(strings.TrimSpace(it.ModelPattern))
		if lower == "" || seen[lower] {
			continue
		}
		seen[lower] = true
		if cur, ok := m.prices[lower]; ok && cur.Source == domain.ModelPriceSourceManual {
			skippedManual++
			continue
		}
		cp := it
		cp.Source = domain.ModelPriceSourceCatalog
		m.prices[lower] = cp
		upserted++
	}
	for lower, cur := range m.prices {
		if cur.Source == domain.ModelPriceSourceCatalog && !seen[lower] {
			delete(m.prices, lower)
			removed++
		}
	}
	return upserted, removed, skippedManual, nil
}

type noopRouting struct {
	mu      sync.Mutex
	reloads int
}

func (r *noopRouting) Reload(_ context.Context) error {
	r.mu.Lock()
	r.reloads++
	r.mu.Unlock()
	return nil
}
func (r *noopRouting) ReloadCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reloads
}
func (r *noopRouting) FindGroup(string) (*domain.RouteGroup, bool)          { return nil, false }
func (r *noopRouting) DefaultGroup() (*domain.RouteGroup, bool)             { return nil, false }
func (r *noopRouting) FindClientKeyByHash(string) (*domain.ClientKey, bool) { return nil, false }
func (r *noopRouting) ResolveCandidates(*domain.RouteGroup, string, domain.Protocol) []domain.Candidate {
	return nil
}
func (r *noopRouting) ListModelsForGroups([]string) []string { return nil }
func (r *noopRouting) AllUpstreams() []*domain.Upstream      { return nil }
func (r *noopRouting) AllGroups() []*domain.RouteGroup       { return nil }
func (r *noopRouting) FindUpstreamKey(string) (*domain.Upstream, *domain.UpstreamKey, bool) {
	return nil, nil, false
}
func (r *noopRouting) MatchPrice(string) domain.ModelPrice { return domain.ModelPrice{} }

// --- Tests ---

func TestProbeRatio_CCHPAndSub2APIAndAutoOrder(t *testing.T) {
	ctx := context.Background()
	st := newMemSyncStore()
	rt := &noopRouting{}
	fixedNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	svc := NewService(st, rt, WithNowFn(func() time.Time { return fixedNow }))

	// 1. CCHP upstream (testing data.ratio wrapper + valuePpm = 750000 -> 0.75 + groupName = "vip")
	cchpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/cchp/account" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-cchp-123" && r.Header.Get("x-api-key") != "sk-cchp-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"ratio":{"disclosed":true,"valuePpm":750000,"groupName":"vip"}}}`))
	}))
	defer cchpSrv.Close()

	st.upstreams["up_cchp"] = domain.Upstream{
		ID:           "up_cchp",
		Name:         "CCHP Relay",
		Protocol:     domain.ProtocolAnthropic,
		BaseURL:      cchpSrv.URL + "/v1",
		UpstreamType: domain.UpstreamTypeAuto,
		Enabled:      true,
	}
	st.keys["uk_cchp"] = domain.UpstreamKey{
		ID:          "uk_cchp",
		UpstreamID:  "up_cchp",
		Name:        "CCHP Key",
		SecretPlain: "sk-cchp-123",
		Enabled:     true,
	}

	res, err := svc.SyncKeyRatio(ctx, "uk_cchp", "")
	if err != nil {
		t.Fatalf("SyncKeyRatio CCHP: %v", err)
	}
	if res.Status != StatusSynced || res.Source != "cchp" || res.Multiplier == nil || *res.Multiplier != 0.75 || res.UpstreamGroup != "vip" {
		t.Fatalf("unexpected CCHP sync result: %+v", res)
	}

	// 2. Sub2API upstream in auto mode (CCHP 404 -> Sub2API 200 with resolved_rate_multiplier fallback)
	sub2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/cchp/account":
			w.WriteHeader(http.StatusNotFound)
		case "/v1/sub2api/billing":
			if !strings.Contains(r.Header.Get("Authorization"), "sk-sub2-abc") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"object": "sub2api.key_billing",
				"group_name": "pro-tier",
				"resolved_rate_multiplier": 0.35,
				"group_rate_multiplier": 0.50
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer sub2Srv.Close()

	st.upstreams["up_sub2"] = domain.Upstream{
		ID:           "up_sub2",
		Name:         "Sub2 Station",
		Protocol:     domain.ProtocolOpenAIChat,
		BaseURL:      sub2Srv.URL,
		UpstreamType: domain.UpstreamTypeAuto,
		Enabled:      true,
	}
	st.keys["uk_sub2"] = domain.UpstreamKey{
		ID:          "uk_sub2",
		UpstreamID:  "up_sub2",
		Name:        "Sub2 Key",
		SecretPlain: "sk-sub2-abc",
		Enabled:     true,
	}

	res2, err := svc.SyncKeyRatio(ctx, "uk_sub2", "")
	if err != nil {
		t.Fatalf("SyncKeyRatio Sub2API: %v", err)
	}
	if res2.Status != StatusSynced || res2.Source != "sub2api" || res2.Multiplier == nil || *res2.Multiplier != 0.35 || res2.UpstreamGroup != "pro-tier" {
		t.Fatalf("unexpected Sub2API sync result: %+v", res2)
	}
}

func TestProbeRatio_NewAPINoMgmtToken_MultiGroupSelectionAndConfirmation(t *testing.T) {
	ctx := context.Background()
	st := newMemSyncStore()
	rt := &noopRouting{}
	svc := NewService(st, rt)

	newAPISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/pricing" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"success": true,
				"group_ratio": {"default": 1.0, "svip": 0.55, "auto": "auto"},
				"usable_group": {"default": "默认分组", "svip": "超级VIP", "auto": "自动降级"},
				"data": [
					{"model_name": "claude-sonnet-4-20250514", "enable_groups": ["default", "svip"]},
					{"model_name": "claude-opus-4-20250514", "enable_groups": ["svip"]}
				]
			}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer newAPISrv.Close()

	origMult := 1.25
	st.upstreams["up_na"] = domain.Upstream{
		ID:             "up_na",
		Name:           "Public NewAPI",
		Protocol:       domain.ProtocolOpenAIChat,
		BaseURL:        newAPISrv.URL,
		CostMultiplier: 0.5,
		UpstreamType:   domain.UpstreamTypeNewAPI,
		Enabled:        true,
	}
	st.keys["uk_na"] = domain.UpstreamKey{
		ID:              "uk_na",
		UpstreamID:      "up_na",
		Name:            "Single SK",
		SecretPlain:     "sk-only-one-key",
		GroupMultiplier: origMult,
		Enabled:         true,
	}

	// Step 1: Without group hint -> returns needs_group_selection, preserving original GroupMultiplier 1.25!
	first, err := svc.SyncKeyRatio(ctx, "uk_na", "")
	if err != nil {
		t.Fatalf("SyncKeyRatio step 1: %v", err)
	}
	if first.Status != StatusNeedsGroupSelection || first.Source != "new_api" || len(first.CandidateGroups) != 3 {
		t.Fatalf("expected needs_group_selection with 3 candidates, got %+v", first)
	}
	savedKey, _ := st.GetUpstreamKey(ctx, "uk_na")
	if savedKey.GroupMultiplier != 1.25 {
		t.Fatalf("expected existing GroupMultiplier 1.25 untouched on needs_group_selection, got %v", savedKey.GroupMultiplier)
	}

	// Step 2: User selects "svip" -> persists GroupMultiplier=0.55 and UpstreamGroup="svip", leaving Upstream.CostMultiplier=0.5 untouched!
	second, err := svc.SyncKeyRatio(ctx, "uk_na", "svip")
	if err != nil {
		t.Fatalf("SyncKeyRatio step 2: %v", err)
	}
	if second.Status != StatusSynced || second.Multiplier == nil || *second.Multiplier != 0.55 || second.UpstreamGroup != "svip" {
		t.Fatalf("expected synced 0.55 for svip, got %+v", second)
	}
	savedKey, _ = st.GetUpstreamKey(ctx, "uk_na")
	if savedKey.GroupMultiplier != 0.55 || savedKey.UpstreamGroup != "svip" {
		t.Fatalf("expected persisted 0.55 / svip, got %+v", savedKey)
	}
	upNA := st.upstreams["up_na"]
	if upNA.CostMultiplier != 0.5 {
		t.Fatalf("expected upstream CostMultiplier=0.5 untouched by SyncKeyRatio, got %v", upNA.CostMultiplier)
	}
	if eff := domain.EffectiveKeyCostMultiplier(&upNA, savedKey); eff < 0.2749 || eff > 0.2751 {
		t.Fatalf("expected effective cost multiplier 0.5 * 0.55 = 0.275, got %v", eff)
	}
}

func TestNewAPISync_PreviewAdoptCreateManualKeySafetyAndExclusionsMemory(t *testing.T) {
	ctx := context.Background()
	st := newMemSyncStore()
	rt := &noopRouting{}
	now := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)
	svc := NewService(st, rt, WithNowFn(func() time.Time { return now }))

	var mu sync.Mutex
	tokens := []map[string]any{
		// Token 101: already added manually by user -> must NOT be adopted or altered!
		{"id": 101, "name": "my-manual-key", "key": "manualsecret11112222", "status": 1, "group": "default"},
		// Token 102: unclaimed enabled token in "default" group (masked in list, POST /key returns 404, GET /key returns plaintext without sk-)
		{"id": 102, "name": "existing-default-tok", "key": "defa************9999", "status": 1, "group": "default"},
		// Token 103: masked token for testing single-key mgmt ratio probe with empty group -> fallback /api/user/self
		{"id": 103, "name": "empty-group-tok", "key": "empt************7777", "status": 1, "group": ""},
	}
	plainSecretsByID := map[int]string{
		101: "manualsecret11112222",
		102: "defaultadoptedsecret9999",
		103: "emptygroupsecret7777",
	}
	nextTokenID := 200
	svipRatio := 0.65

	mockNewAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify management headers when /api/user or /api/token is accessed.
		if strings.HasPrefix(r.URL.Path, "/api/user") || strings.HasPrefix(r.URL.Path, "/api/token") {
			if r.Header.Get("Authorization") != "Bearer sys-mgmt-token-xyz" ||
				r.Header.Get("New-Api-User") != "88" ||
				r.Header.Get("Veloera-User") != "88" ||
				r.Header.Get("VoApi-User") != "88" ||
				r.Header.Get("Rix-Api-User") != "88" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"success":false,"message":"unauthorized mgmt headers"}`))
				return
			}
		}

		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/self":
			_, _ = w.Write([]byte(`{"success":true,"data":{"id":88,"group":"svip"}}`))

		case r.Method == http.MethodGet && r.URL.Path == "/api/user/self/groups":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"default": map[string]any{"desc": "默认分组", "ratio": 1.0},
					"svip":    map[string]any{"desc": "SVIP 专线", "ratio": svipRatio},
					"auto":    map[string]any{"desc": "动态分组", "ratio": "auto"},
				},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/pricing":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success":     true,
				"group_ratio": map[string]any{"default": 1.0, "svip": svipRatio},
				"data": []map[string]any{
					{
						"model_name":               "gpt-4o-mini",
						"enable_groups":            []string{"default", "svip"},
						"supported_endpoint_types": []string{"openai"},
					},
					{
						"model_name":               "claude-sonnet-4-20250514",
						"enable_groups":            []string{"svip"},
						"supported_endpoint_types": []string{"anthropic", "openai"},
					},
					{
						"model_name":               "o3-pro",
						"enable_groups":            []string{"svip"},
						"supported_endpoint_types": []string{"openai-response"},
					},
				},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/token/":
			// Return paginated data.items format to verify compatibility!
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"items": tokens,
					"total": len(tokens),
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/api/token/":
			var reqBody struct {
				Name  string `json:"name"`
				Group string `json:"group"`
			}
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			nextTokenID++
			id := nextTokenID
			rawSecret := "createdsvipsecret" + strconv.Itoa(id)
			plainSecretsByID[id] = rawSecret
			tokens = append(tokens, map[string]any{
				"id":     id,
				"name":   reqBody.Name,
				"key":    "crea************" + strconv.Itoa(id),
				"status": 1,
				"group":  reqBody.Group,
			})
			_, _ = w.Write([]byte(`{"success":true,"message":""}`))

		case strings.HasPrefix(r.URL.Path, "/api/token/") && strings.HasSuffix(r.URL.Path, "/key"):
			trimmed := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/token/"), "/key")
			id, _ := strconv.Atoi(trimmed)
			// Token 102 simulates older fork where POST /key is 404 and GET /key works.
			if id == 102 && r.Method == http.MethodPost {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			sec, ok := plainSecretsByID[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"key": sec},
			})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockNewAPI.Close()

	manualMult := 0.99
	st.upstreams["up_1"] = domain.Upstream{
		ID:             "up_1",
		Name:           "NewAPI Hub",
		Protocol:       domain.ProtocolOpenAIChat,
		BaseURL:        mockNewAPI.URL,
		CostMultiplier: 0.5,
		UpstreamType:   domain.UpstreamTypeAuto,
		SyncConfig: domain.UpstreamSyncConfig{
			AutoSyncEnabled:     true,
			IntervalMinutes:     30,
			ExcludeAutoGroup:    true,
			AutoCreateGroups:    true,
			AdoptExistingTokens: true,
		},
		Enabled: true,
	}
	// Pre-existing manual key (matches token 101) + another manual key matching masked token 103
	st.keys["uk_manual_1"] = domain.UpstreamKey{
		ID:              "uk_manual_1",
		UpstreamID:      "up_1",
		Name:            "Handcrafted Key",
		SecretPlain:     "sk-manualsecret11112222",
		GroupMultiplier: manualMult,
		ModelAllowlist:  []string{"custom-private-model"},
		GroupIDs:        []string{"grp_default"},
		ManagedSource:   "", // Manual!
		Enabled:         true,
	}
	st.keys["uk_manual_empty_grp"] = domain.UpstreamKey{
		ID:            "uk_manual_empty_grp",
		UpstreamID:    "up_1",
		Name:          "Empty Group Key",
		SecretPlain:   "sk-emptygroupsecret7777",
		ManagedSource: "",
		Enabled:       true,
	}

	// 1. Preview without credentials when none saved -> 400 ErrInvalidInput
	if _, err := svc.PreviewNewAPIGroups(ctx, "up_1", NewAPIPreviewInput{}); err == nil {
		t.Fatalf("expected error when previewing without mgmt token")
	}

	// 2. Preview with credentials + SaveCredentials=true:
	//    - "default" should detect adopt_existing for token 102 (NOT token 101 which is already claimed by manual key!)
	//    - "svip" should detect create
	//    - "auto" should have IsAuto=true
	prev, err := svc.PreviewNewAPIGroups(ctx, "up_1", NewAPIPreviewInput{
		MgmtUserID:      "88",
		MgmtToken:       "sys-mgmt-token-xyz",
		SaveCredentials: true,
	})
	if err != nil {
		t.Fatalf("PreviewNewAPIGroups: %v", err)
	}
	if prev.DefaultUserGroup != "svip" || len(prev.Groups) != 3 {
		t.Fatalf("unexpected preview response: %+v", prev)
	}
	byName := map[string]NewAPIGroupPreviewItem{}
	for _, g := range prev.Groups {
		byName[g.Name] = g
	}
	if byName["default"].Action != ActionAdoptExisting || byName["default"].AdoptableTokenID == nil || *byName["default"].AdoptableTokenID != 102 {
		t.Fatalf("expected default group to adopt token 102 (skipping manual token 101), got %+v", byName["default"])
	}
	if byName["svip"].Action != ActionCreate || byName["svip"].Ratio != 0.65 || byName["svip"].ModelCount != 3 {
		t.Fatalf("expected svip group action=create ratio=0.65 models=3, got %+v", byName["svip"])
	}
	if !slices.Contains(byName["svip"].DetectedProtocols, domain.ProtocolAnthropic) ||
		!slices.Contains(byName["svip"].DetectedProtocols, domain.ProtocolOpenAIResponses) {
		t.Fatalf("expected detected protocols anthropic & openai_responses on svip, got %v", byName["svip"].DetectedProtocols)
	}
	if !byName["auto"].IsAuto {
		t.Fatalf("expected auto group IsAuto=true")
	}

	// Verify single-key ratio probe with saved mgmt token resolves empty token group -> /api/user/self ("svip" = 0.65)
	emptyGrpProbe, err := svc.SyncKeyRatio(ctx, "uk_manual_empty_grp", "")
	if err != nil {
		t.Fatalf("SyncKeyRatio with mgmt token: %v", err)
	}
	if emptyGrpProbe.Status != StatusSynced || emptyGrpProbe.UpstreamGroup != "svip" || *emptyGrpProbe.Multiplier != 0.65 {
		t.Fatalf("expected empty-group token to fallback to user self group svip (0.65), got %+v", emptyGrpProbe)
	}

	// 3. Execute SyncNewAPIGroups for "default" (adopt_existing + hit default RouteGroup) and "svip" (create + auto-create svip RouteGroup)
	syncRes, err := svc.SyncNewAPIGroups(ctx, "up_1", NewAPISyncInput{
		SaveCredentials:       true,
		AdoptExistingTokens:   true,
		DefaultMaxConcurrency: 12,
		Groups: []NewAPISyncSelection{
			{UpstreamGroup: "default", BindMode: BindAutoSameName},
			{UpstreamGroup: "svip", BindMode: BindAutoSameName},
		},
	})
	if err != nil {
		t.Fatalf("SyncNewAPIGroups: %v", err)
	}
	if syncRes.AdoptedKeys != 1 || syncRes.CreatedKeys != 1 || syncRes.CreatedGroups != 1 {
		t.Fatalf("expected 1 adopted, 1 created key, 1 created group; got %+v", syncRes)
	}

	// Verify manual key uk_manual_1 was 100% untouched!
	manualAfter, _ := st.GetUpstreamKey(ctx, "uk_manual_1")
	if manualAfter.SecretPlain != "sk-manualsecret11112222" ||
		manualAfter.GroupMultiplier != 0.99 ||
		!reflect.DeepEqual(manualAfter.ModelAllowlist, []string{"custom-private-model"}) ||
		manualAfter.ManagedSource != "" {
		t.Fatalf("SAFETY RED LINE VIOLATED: manual key mutated: %+v", manualAfter)
	}

	// Locate created svip managed key and verify sk- prefix, models, multiplier, and group binding.
	var svipKeyID string
	for _, it := range syncRes.Items {
		if it.UpstreamGroup == "svip" {
			svipKeyID = it.KeyID
			if it.BoundGroupName != "svip" || it.BoundGroupID == "" {
				t.Fatalf("expected svip key bound to auto-created svip group, got %+v", it)
			}
		}
		if it.UpstreamGroup == "default" && it.BoundGroupID != "grp_default" {
			t.Fatalf("expected default group to bind to existing grp_default, got %+v", it)
		}
	}
	svipKey, _ := st.GetUpstreamKey(ctx, svipKeyID)
	if !strings.HasPrefix(svipKey.SecretPlain, "sk-createdsvipsecret") || svipKey.ManagedSource != "new_api" {
		t.Fatalf("unexpected svip managed key secret/source: %+v", svipKey)
	}

	// 4. Add ModelSyncExclusions ("gpt-4o-mini") to svip managed key, bump upstream svip ratio to 0.50,
	//    and advance clock past IntervalMinutes (30m) so Scheduler.RunOnce refreshes it!
	svipKey.ModelSyncExclusions = []string{"gpt-4o-mini"}
	svipKey.ModelAllowlist = []string{"claude-sonnet-4-20250514", "o3-pro"}
	_ = st.UpdateUpstreamKey(ctx, svipKey)

	mu.Lock()
	svipRatio = 0.50
	mu.Unlock()

	later := now.Add(35 * time.Minute)
	svc.nowFn = func() time.Time { return later }
	sched := NewScheduler(svc, time.Minute)
	sched.RunOnce(ctx)

	svipRefreshed, _ := st.GetUpstreamKey(ctx, svipKeyID)
	if svipRefreshed.GroupMultiplier != 0.50 {
		t.Fatalf("expected scheduler refresh to update svip ratio to 0.50, got %v", svipRefreshed.GroupMultiplier)
	}
	if upAfter := st.upstreams["up_1"]; upAfter.CostMultiplier != 0.5 {
		t.Fatalf("expected upstream CostMultiplier=0.5 preserved across SyncNewAPIGroups/Scheduler, got %v", upAfter.CostMultiplier)
	} else if eff := domain.EffectiveKeyCostMultiplier(&upAfter, svipRefreshed); eff < 0.2499 || eff > 0.2501 {
		t.Fatalf("expected effective cost multiplier 0.5 * 0.50 = 0.25, got %v", eff)
	}
	if slices.Contains(svipRefreshed.ModelAllowlist, "gpt-4o-mini") {
		t.Fatalf("ModelSyncExclusions violated: excluded model gpt-4o-mini bounced back into ModelAllowlist: %v", svipRefreshed.ModelAllowlist)
	}
	expectedAllowlist := []string{"claude-sonnet-4-20250514", "o3-pro"}
	if !reflect.DeepEqual(svipRefreshed.ModelAllowlist, expectedAllowlist) {
		t.Fatalf("expected allowlist %v, got %v", expectedAllowlist, svipRefreshed.ModelAllowlist)
	}
	if len(svipRefreshed.GroupIDs) != 1 {
		t.Fatalf("expected scheduler BindNone to preserve existing GroupIDs, got %v", svipRefreshed.GroupIDs)
	}
}

func TestFetchModelsPreview_ProtocolsAndNewAPIFallback(t *testing.T) {
	ctx := context.Background()
	st := newMemSyncStore()
	svc := NewService(st, &noopRouting{})

	// 1. Anthropic /v1/models (verifies x-api-key + anthropic-version: 2023-06-01)
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" && r.Header.Get("x-api-key") == "sk-ant-test" && r.Header.Get("anthropic-version") == "2023-06-01" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-opus-4-20250514"},{"id":"claude-sonnet-4-20250514"}]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer anthSrv.Close()

	res, err := svc.FetchModelsPreview(ctx, FetchModelsPreviewInput{
		Protocol: domain.ProtocolAnthropic,
		BaseURL:  anthSrv.URL,
		Secret:   "sk-ant-test",
	})
	if err != nil || res.Source != "v1/models" || len(res.Models) != 2 {
		t.Fatalf("FetchModelsPreview Anthropic failed: res=%+v err=%v", res, err)
	}

	// 2. Gemini /v1beta/models?key=...
	gemSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1beta/models" && r.URL.Query().Get("key") == "AIza-gem-key" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro"},{"name":"models/gemini-2.5-flash"}]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer gemSrv.Close()

	gemRes, err := svc.FetchModelsPreview(ctx, FetchModelsPreviewInput{
		Protocol: domain.ProtocolGemini,
		BaseURL:  gemSrv.URL,
		Secret:   "AIza-gem-key",
	})
	if err != nil || gemRes.Source != "v1beta/models" || !reflect.DeepEqual(gemRes.Models, []string{"gemini-2.5-flash", "gemini-2.5-pro"}) {
		t.Fatalf("FetchModelsPreview Gemini failed: res=%+v err=%v", gemRes, err)
	}

	// 3. New-API fallback via /api/user/models when no sk- secret exists yet on saved upstream
	naModelsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/user/models" && r.Header.Get("Authorization") == "Bearer mgmt-tok" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"data":["deepseek-r1","gpt-4.1","deepseek-r1"]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer naModelsSrv.Close()

	st.upstreams["up_na_models"] = domain.Upstream{
		ID:             "up_na_models",
		Name:           "NA Models",
		Protocol:       domain.ProtocolOpenAIChat,
		BaseURL:        naModelsSrv.URL,
		UpstreamType:   domain.UpstreamTypeNewAPI,
		MgmtUserID:     "1",
		MgmtTokenPlain: "mgmt-tok",
		Enabled:        true,
	}

	naRes, err := svc.FetchModelsPreview(ctx, FetchModelsPreviewInput{UpstreamID: "up_na_models"})
	if err != nil || naRes.Source != "new_api:user_models" || !reflect.DeepEqual(naRes.Models, []string{"deepseek-r1", "gpt-4.1"}) {
		t.Fatalf("FetchModelsPreview New-API fallback failed: res=%+v err=%v", naRes, err)
	}
}

func TestSyncPricingCatalog_CCHPFormatsAndManualOverride(t *testing.T) {
	ctx := context.Background()
	st := newMemSyncStore()
	st.prices["gpt-5.6-sol"] = domain.ModelPrice{
		ID:               "mp_manual_sol",
		ModelPattern:     "gpt-5.6-sol",
		Vendor:           "openai",
		InputPerMillion:  5.0,
		OutputPerMillion: 30.0,
		CacheReadRatio:   0.1,
		CacheWriteRatio:  1.25,
		Source:           domain.ModelPriceSourceManual,
	}

	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"schema": "cchp.pricing-table/v1",
			"version": "5b8aa7b33c5cc1dd",
			"refreshed_at": "2026-11-27T09:05:30.660Z",
			"providers": {"openai": {"name": "OpenAI"}},
			"models": [
				{
					"slug": "openai/gpt-6.2-sol",
					"model_name": "gpt-6.2-sol",
					"vendor": "openai",
					"pricing": [
						{"provider": "openrouter", "official": false, "variant_kind": "regional", "region": "eu", "charges": {"prompt": {"unit": "per_M_tokens", "price": "3"}, "completion": {"unit": "per_M_tokens", "price": "15"}}},
						{"provider": "openai", "official": true, "variant_kind": "standard", "charges": {"prompt": {"unit": "per_M_tokens", "price": "2"}, "completion": {"unit": "per_M_tokens", "price": "10"}, "cache_read": {"unit": "per_M_tokens", "price": "0.1"}, "cache_write": {"unit": "per_M_tokens", "price": "2.5"}}}
					]
				},
				{
					"slug": "openai/gpt-5.6-sol",
					"model_name": "gpt-5.6-sol",
					"vendor": "openai",
					"pricing": [
						{"provider": "openai", "official": true, "variant_kind": "standard", "charges": {"prompt": {"unit": "per_M_tokens", "price": "4"}, "completion": {"unit": "per_M_tokens", "price": "20"}, "cache_read": {"unit": "per_M_tokens", "price": "0.4"}, "cache_write": {"unit": "per_M_tokens", "price": "5"}}}
					]
				},
				{
					"modelName": "claude-fable-5-1",
					"charges": {"prompt": {"unit": "per_M_tokens", "price": 10}, "completion": {"unit": "per_M_tokens", "price": 50}, "cache_read": {"unit": "per_M_tokens", "price": 0.25}, "cache_write": {"unit": "per_M_tokens", "price": 12.5}}
				},
				{
					"model_name": "gpt-image-2",
					"vendor": "openai",
					"pricing": [{"provider": "openai", "charges": {"image_output": {"unit": "per_image", "price": "0.08"}}}]
				}
			]
		}`))
	}))
	defer catalogSrv.Close()

	st.priceSync.CatalogURL = catalogSrv.URL
	st.priceSync.AutoSyncEnabled = true
	rt := &noopRouting{}
	fixedNow := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)
	svc := NewService(st, rt, WithNowFn(func() time.Time { return fixedNow }))

	res, err := svc.SyncPricingCatalog(ctx)
	if err != nil {
		t.Fatalf("SyncPricingCatalog failed: %v", err)
	}
	if res.UpsertedCount != 2 || res.SkippedManualCount != 1 || res.RemovedCount != 0 {
		t.Fatalf("unexpected sync counts: %+v", res)
	}
	if res.Settings.CatalogVersion != "5b8aa7b33c5cc1dd" || res.Settings.LastSyncStatus != "ok" {
		t.Fatalf("unexpected sync settings state: %+v", res.Settings)
	}
	if rt.ReloadCount() != 1 {
		t.Fatalf("expected routing reload 1, got %d", rt.ReloadCount())
	}

	gpt62 := st.prices["gpt-6.2-sol"]
	if gpt62.InputPerMillion != 2 || gpt62.OutputPerMillion != 10 || gpt62.CacheReadRatio != 0.05 || gpt62.CacheWriteRatio != 1.25 {
		t.Fatalf("gpt-6.2-sol parsed improperly: %+v", gpt62)
	}
	fable := st.prices["claude-fable-5-1"]
	if fable.Vendor != "anthropic" || fable.InputPerMillion != 10 || fable.CacheReadRatio != 0.025 {
		t.Fatalf("claude-fable-5-1 parsed improperly: %+v", fable)
	}
	manualSol := st.prices["gpt-5.6-sol"]
	if manualSol.InputPerMillion != 5.0 || manualSol.Source != domain.ModelPriceSourceManual {
		t.Fatalf("manual gpt-5.6-sol override was clobbered: %+v", manualSol)
	}
	if _, hasImg := st.prices["gpt-image-2"]; hasImg {
		t.Fatalf("non-token per_image model should not enter token model_prices")
	}
}

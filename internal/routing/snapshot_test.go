package routing

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

type memLoader struct {
	mu         sync.RWMutex
	groups     []domain.RouteGroup
	upstreams  []domain.Upstream
	prices     []domain.ModelPrice
	clientKeys []domain.ClientKey
}

func (l *memLoader) ListRouteGroups(context.Context) ([]domain.RouteGroup, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return append([]domain.RouteGroup(nil), l.groups...), nil
}

func (l *memLoader) ListUpstreams(context.Context) ([]domain.Upstream, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return append([]domain.Upstream(nil), l.upstreams...), nil
}

func (l *memLoader) ListModelPrices(context.Context) ([]domain.ModelPrice, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return append([]domain.ModelPrice(nil), l.prices...), nil
}

func (l *memLoader) ListClientKeys(context.Context) ([]domain.ClientKey, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return append([]domain.ClientKey(nil), l.clientKeys...), nil
}

func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }

func TestSnapshot_ModelWildcardAliasAndExactPrecedence(t *testing.T) {
	loader := &memLoader{
		prices: []domain.ModelPrice{
			{ID: "mp_broad", ModelPattern: "claude-*", Vendor: "anthropic", InputPerMillion: 5.0, OutputPerMillion: 25.0, CacheReadRatio: 0.1, CacheWriteRatio: 1.25},
			{ID: "mp_sonnet", ModelPattern: "claude-sonnet-4*", Vendor: "anthropic", InputPerMillion: 3.0, OutputPerMillion: 15.0, CacheReadRatio: 0.1, CacheWriteRatio: 1.25},
			{ID: "mp_exact", ModelPattern: "claude-sonnet-4-exact", Vendor: "anthropic", InputPerMillion: 2.5, OutputPerMillion: 12.5, CacheReadRatio: 0.1, CacheWriteRatio: 1.25},
			{ID: "mp_haiku_seed", ModelPattern: "claude-haiku-4*", Vendor: "anthropic", InputPerMillion: 0.8, OutputPerMillion: 4.0, CacheReadRatio: 0.1, CacheWriteRatio: 1.25},
			{ID: "mp_haiku_45", ModelPattern: "claude-haiku-4-5", Vendor: "anthropic", InputPerMillion: 1.0, OutputPerMillion: 5.0, CacheReadRatio: 0.1, CacheWriteRatio: 1.25},
		},
		upstreams: []domain.Upstream{
			{
				ID:              "up_1",
				Name:            "Anthropic Relay",
				Protocol:        domain.ProtocolAnthropic,
				BaseURL:         "https://relay.example.com",
				CostMultiplier:  0.8,
				DefaultPriority: 100,
				DefaultWeight:   100,
				SupportedModels: []string{"claude-sonnet-4*", "claude-opus-4*"},
				ModelAliases: map[string]string{
					"claude-*":             "claude-sonnet-4-from-broad",
					"claude-sonnet-*":      "claude-sonnet-4-from-specific",
					"claude-sonnet-4-fast": "claude-sonnet-4-exact",
				},
				Enabled: true,
				Keys: []domain.UpstreamKey{
					{
						ID:             "uk_all",
						UpstreamID:     "up_1",
						Name:           "All Models Key",
						SecretPlain:    "sk-ant-all",
						SecretHint:     "sk-ant...all",
						MaxConcurrency: 10,
						Enabled:        true,
					},
					{
						ID:             "uk_opus_only",
						UpstreamID:     "up_1",
						Name:           "Opus Only Key",
						SecretPlain:    "sk-ant-opus",
						SecretHint:     "sk-ant...opus",
						ModelAllowlist: []string{"claude-opus-4*"},
						MaxConcurrency: 10,
						Enabled:        true,
					},
				},
			},
		},
		groups: []domain.RouteGroup{
			{
				ID:                 "grp_default",
				Slug:               "default",
				Name:               "Default",
				RoutingStrategy:    domain.StrategyAutoCost,
				AllowCrossProtocol: true,
				Enabled:            true,
				Bindings: []domain.GroupUpstreamBinding{
					{
						GroupID:    "grp_default",
						UpstreamID: "up_1",
						ModelRewrites: map[string]string{
							"alias-group-exact": "claude-opus-4-20250514",
						},
					},
				},
			},
		},
	}

	mgr, err := NewLoadedManager(context.Background(), loader)
	if err != nil {
		t.Fatalf("NewLoadedManager: %v", err)
	}

	grp, ok := mgr.FindGroup("default")
	if !ok {
		t.Fatal("default group not found")
	}

	// 1. Exact alias takes precedence over wildcard alias + exact price takes precedence over wildcard price.
	cands := mgr.ResolveCandidates(grp, "claude-sonnet-4-fast", domain.ProtocolAnthropic)
	if len(cands) != 1 {
		t.Fatalf("got %d candidates, want 1 (uk_opus_only filtered out)", len(cands))
	}
	if cands[0].Key.ID != "uk_all" {
		t.Fatalf("candidate key = %s, want uk_all", cands[0].Key.ID)
	}
	if cands[0].UpstreamModel != "claude-sonnet-4-exact" {
		t.Fatalf("UpstreamModel = %q, want claude-sonnet-4-exact", cands[0].UpstreamModel)
	}
	if cands[0].Price.ID != "mp_exact" || cands[0].Price.InputPerMillion != 2.5 {
		t.Fatalf("Price = %+v, want mp_exact (2.5)", cands[0].Price)
	}

	// 1b. Dated snapshot IDs (-YYYYMMDD / -YYYY-MM-DD) resolve to canonical exact model before wildcard seed.
	haikuDated := mgr.MatchPrice("claude-haiku-4-5-20251001")
	if haikuDated.ID != "mp_haiku_45" || haikuDated.InputPerMillion != 1.0 {
		t.Fatalf("MatchPrice(claude-haiku-4-5-20251001) = %+v, want mp_haiku_45 (1.0)", haikuDated)
	}
	haikuDashed := mgr.MatchPrice("claude-haiku-4-5-2025-10-01")
	if haikuDashed.ID != "mp_haiku_45" {
		t.Fatalf("MatchPrice(claude-haiku-4-5-2025-10-01) = %+v, want mp_haiku_45", haikuDashed)
	}

	// 2. More specific wildcard alias ("claude-sonnet-*") beats broader wildcard ("claude-*").
	cands = mgr.ResolveCandidates(grp, "claude-sonnet-3.7", domain.ProtocolAnthropic)
	if len(cands) != 1 {
		t.Fatalf("got %d candidates, want 1", len(cands))
	}
	if cands[0].UpstreamModel != "claude-sonnet-4-from-specific" {
		t.Fatalf("UpstreamModel = %q, want claude-sonnet-4-from-specific", cands[0].UpstreamModel)
	}
	if cands[0].Price.ID != "mp_sonnet" {
		t.Fatalf("Price.ID = %q, want mp_sonnet", cands[0].Price.ID)
	}

	// 3. Group binding rewrite beats upstream alias and matches key allowlist for opus.
	cands = mgr.ResolveCandidates(grp, "alias-group-exact", domain.ProtocolAnthropic)
	if len(cands) != 2 {
		t.Fatalf("got %d candidates, want 2 (both uk_all and uk_opus_only)", len(cands))
	}
	for _, c := range cands {
		if c.UpstreamModel != "claude-opus-4-20250514" {
			t.Fatalf("UpstreamModel = %q, want claude-opus-4-20250514", c.UpstreamModel)
		}
	}

	// 4. Unsupported model returns empty candidates.
	if cands := mgr.ResolveCandidates(grp, "gpt-5-preview", domain.ProtocolAnthropic); len(cands) != 0 {
		t.Fatalf("got %d candidates for unsupported model, want 0", len(cands))
	}

	// 5. Provider-prefixed model matches bare price pattern; unknown model gets inferred fallback.
	if p := mgr.MatchPrice("anthropic/claude-sonnet-4-20250514"); p.ID != "mp_sonnet" {
		t.Fatalf("MatchPrice prefixed = %+v, want mp_sonnet", p)
	}
	if p := mgr.MatchPrice("gemini-2.5-ultra-custom"); p.Vendor != "gemini" || p.CacheReadRatio != 0.25 {
		t.Fatalf("MatchPrice fallback = %+v, want gemini/0.25", p)
	}
}

func TestSnapshot_CrossProtocolSwitchAndOverridePrecedence(t *testing.T) {
	loader := &memLoader{
		upstreams: []domain.Upstream{
			{
				ID:              "up_anth",
				Name:            "Native Anthropic",
				Protocol:        domain.ProtocolAnthropic,
				BaseURL:         "https://api.anthropic.com",
				CostMultiplier:  0.5,
				DefaultPriority: 100,
				DefaultWeight:   100,
				Enabled:         true,
				Keys: []domain.UpstreamKey{
					{
						ID:              "uk_default_inherited",
						UpstreamID:      "up_anth",
						Name:            "Inherit Binding",
						GroupMultiplier: 1.5,
						Enabled:         true,
						MaxConcurrency:  10,
					},
					{
						ID:               "uk_key_override",
						UpstreamID:       "up_anth",
						Name:             "Key Override",
						PriorityOverride: intPtr(300),
						WeightOverride:   intPtr(50),
						GroupMultiplier:  0.8,
						Enabled:          true,
						MaxConcurrency:   10,
					},
					{
						ID:         "uk_disabled",
						UpstreamID: "up_anth",
						Name:       "Disabled Key",
						Enabled:    false,
					},
				},
			},
			{
				ID:              "up_openai",
				Name:            "OpenAI Cross-Proto",
				Protocol:        domain.ProtocolOpenAIChat,
				BaseURL:         "https://api.openai.com",
				CostMultiplier:  0.5,
				DefaultPriority: 80,
				DefaultWeight:   60,
				Enabled:         true,
				Keys: []domain.UpstreamKey{
					{
						ID:         "uk_oai_1",
						UpstreamID: "up_openai",
						Name:       "OpenAI Key",
						Enabled:    true,
					},
				},
			},
			{
				ID:       "up_disabled",
				Name:     "Disabled Upstream",
				Protocol: domain.ProtocolAnthropic,
				BaseURL:  "https://disabled.example.com",
				Enabled:  false,
				Keys: []domain.UpstreamKey{
					{ID: "uk_from_disabled_up", UpstreamID: "up_disabled", Enabled: true},
				},
			},
		},
		groups: []domain.RouteGroup{
			{
				ID:                 "grp_strict",
				Slug:               "strict-native",
				Name:               "Strict Native",
				RoutingStrategy:    domain.StrategyManual,
				AllowCrossProtocol: false,
				Enabled:            true,
				Bindings: []domain.GroupUpstreamBinding{
					{
						GroupID:          "grp_strict",
						UpstreamID:       "up_anth",
						PriorityOverride: intPtr(200),
						WeightOverride:   intPtr(75),
					},
					{
						GroupID:    "grp_strict",
						UpstreamID: "up_openai",
					},
					{
						GroupID:    "grp_strict",
						UpstreamID: "up_disabled",
					},
				},
			},
			{
				ID:                 "grp_cross",
				Slug:               "allow-cross",
				Name:               "Allow Cross",
				RoutingStrategy:    domain.StrategyAutoCost,
				AllowCrossProtocol: true,
				Enabled:            true,
				Bindings: []domain.GroupUpstreamBinding{
					{GroupID: "grp_cross", UpstreamID: "up_openai"},
					{GroupID: "grp_cross", UpstreamID: "up_anth"},
				},
			},
		},
	}

	mgr, err := NewLoadedManager(context.Background(), loader)
	if err != nil {
		t.Fatalf("NewLoadedManager: %v", err)
	}

	// Cross-protocol disabled: only native Anthropic enabled keys are returned, and precedence holds.
	strictGrp, _ := mgr.FindGroup("strict-native")
	cands := mgr.ResolveCandidates(strictGrp, "claude-sonnet-4", domain.ProtocolAnthropic)
	if len(cands) != 2 {
		t.Fatalf("strict-native got %d candidates, want 2", len(cands))
	}

	byKey := map[string]domain.Candidate{}
	for _, c := range cands {
		if !c.IsPassthrough {
			t.Fatalf("unexpected cross-protocol candidate %s when AllowCrossProtocol=false", c.Key.ID)
		}
		byKey[c.Key.ID] = c
	}

	// Binding override > Upstream default
	cBind := byKey["uk_default_inherited"]
	if cBind.Priority != 200 || cBind.Weight != 75 || cBind.CostMultiplier != 0.75 {
		t.Fatalf("binding override failed: got prio=%d weight=%d cost=%v, want 200/75/0.75",
			cBind.Priority, cBind.Weight, cBind.CostMultiplier)
	}
	// Key override > Binding override > Upstream default
	cKey := byKey["uk_key_override"]
	if cKey.Priority != 300 || cKey.Weight != 50 || cKey.CostMultiplier != 0.4 {
		t.Fatalf("key override failed: got prio=%d weight=%d cost=%v, want 300/50/0.4",
			cKey.Priority, cKey.Weight, cKey.CostMultiplier)
	}

	// Cross-protocol enabled: passthrough candidates placed before cross-protocol candidates, Upstream defaults used when no override.
	crossGrp, _ := mgr.FindGroup("allow-cross")
	cands = mgr.ResolveCandidates(crossGrp, "claude-sonnet-4", domain.ProtocolAnthropic)
	if len(cands) != 3 {
		t.Fatalf("allow-cross got %d candidates, want 3", len(cands))
	}
	if !cands[0].IsPassthrough || !cands[1].IsPassthrough || cands[2].IsPassthrough {
		t.Fatalf("expected passthrough candidates first, got [%v, %v, %v]",
			cands[0].IsPassthrough, cands[1].IsPassthrough, cands[2].IsPassthrough)
	}
	oai := cands[2]
	if oai.Key.ID != "uk_oai_1" || oai.Priority != 80 || oai.Weight != 60 || oai.CostMultiplier != 0.5 {
		t.Fatalf("upstream default fallback failed: %+v", oai)
	}
}

func TestSnapshot_ListModelsForGroups(t *testing.T) {
	loader := &memLoader{
		upstreams: []domain.Upstream{
			{
				ID:              "up_a",
				Name:            "A",
				Protocol:        domain.ProtocolAnthropic,
				SupportedModels: []string{"claude-sonnet-4", "claude-opus-4", "claude-*"},
				ModelAliases:    map[string]string{"my-claude": "claude-sonnet-4", "wild-*": "claude-opus-4"},
				Enabled:         true,
				Keys:            []domain.UpstreamKey{{ID: "uk_a1", UpstreamID: "up_a", Enabled: true}},
			},
			{
				ID:              "up_b",
				Name:            "B",
				Protocol:        domain.ProtocolOpenAIChat,
				SupportedModels: []string{"gpt-5", "claude-sonnet-4"},
				Enabled:         true,
				Keys:            []domain.UpstreamKey{{ID: "uk_b1", UpstreamID: "up_b", Enabled: true}},
			},
			{
				ID:              "up_all_keys_disabled",
				Name:            "Offline",
				Protocol:        domain.ProtocolGemini,
				SupportedModels: []string{"gemini-2.5-pro"},
				Enabled:         true,
				Keys:            []domain.UpstreamKey{{ID: "uk_off", UpstreamID: "up_all_keys_disabled", Enabled: false}},
			},
		},
		groups: []domain.RouteGroup{
			{
				ID:      "grp_1",
				Slug:    "g1",
				Name:    "G1",
				Enabled: true,
				Bindings: []domain.GroupUpstreamBinding{
					{GroupID: "grp_1", UpstreamID: "up_a", ModelRewrites: map[string]string{"group-alias": "claude-opus-4"}},
					{GroupID: "grp_1", UpstreamID: "up_all_keys_disabled"},
				},
			},
			{
				ID:      "grp_2",
				Slug:    "g2",
				Name:    "G2",
				Enabled: true,
				Bindings: []domain.GroupUpstreamBinding{
					{GroupID: "grp_2", UpstreamID: "up_b"},
				},
			},
		},
	}

	mgr, err := NewLoadedManager(context.Background(), loader)
	if err != nil {
		t.Fatalf("NewLoadedManager: %v", err)
	}

	gotAll := mgr.ListModelsForGroups(nil)
	wantAll := []string{"claude-opus-4", "claude-sonnet-4", "gpt-5", "group-alias", "my-claude"}
	if !reflect.DeepEqual(gotAll, wantAll) {
		t.Fatalf("ListModelsForGroups(nil) = %v, want %v", gotAll, wantAll)
	}

	gotG2 := mgr.ListModelsForGroups([]string{"g2"})
	wantG2 := []string{"claude-sonnet-4", "gpt-5"}
	if !reflect.DeepEqual(gotG2, wantG2) {
		t.Fatalf("ListModelsForGroups([g2]) = %v, want %v", gotG2, wantG2)
	}
}

func TestSnapshot_ConcurrentReloadAndReads(t *testing.T) {
	loader := &memLoader{
		prices: []domain.ModelPrice{
			{ID: "mp1", ModelPattern: "claude-sonnet-4*", Vendor: "anthropic", InputPerMillion: 3, OutputPerMillion: 15, CacheReadRatio: 0.1, CacheWriteRatio: 1.25},
		},
		clientKeys: []domain.ClientKey{
			{ID: "ck_1", Name: "Client 1", TokenHash: "hash-1", Enabled: true},
		},
		upstreams: []domain.Upstream{
			{
				ID:              "up_1",
				Name:            "U1",
				Protocol:        domain.ProtocolAnthropic,
				CostMultiplier:  1.0,
				DefaultPriority: 100,
				DefaultWeight:   100,
				SupportedModels: []string{"claude-sonnet-4"},
				Enabled:         true,
				Keys:            []domain.UpstreamKey{{ID: "uk_1", UpstreamID: "up_1", Enabled: true}},
			},
		},
		groups: []domain.RouteGroup{
			{
				ID:                 "grp_default",
				Slug:               "default",
				Name:               "Default",
				RoutingStrategy:    domain.StrategyAutoCost,
				AllowCrossProtocol: true,
				Enabled:            true,
				Bindings:           []domain.GroupUpstreamBinding{{GroupID: "grp_default", UpstreamID: "up_1"}},
			},
		},
	}

	mgr, err := NewLoadedManager(context.Background(), loader)
	if err != nil {
		t.Fatalf("NewLoadedManager: %v", err)
	}

	var stop atomic.Bool
	var wg sync.WaitGroup

	// 12 concurrent lock-free readers.
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				g, ok := mgr.DefaultGroup()
				if !ok || g == nil {
					t.Errorf("DefaultGroup missing during concurrent reload")
					return
				}
				cands := mgr.ResolveCandidates(g, "claude-sonnet-4", domain.ProtocolAnthropic)
				if len(cands) == 0 {
					t.Errorf("expected >= 1 candidate during concurrent reload")
					return
				}
				if _, ok := mgr.FindClientKeyByHash("hash-1"); !ok {
					t.Errorf("FindClientKeyByHash failed")
					return
				}
				if _, _, ok := mgr.FindUpstreamKey("uk_1"); !ok {
					t.Errorf("FindUpstreamKey failed")
					return
				}
				_ = mgr.ListModelsForGroups([]string{"default"})
				_ = mgr.MatchPrice("claude-sonnet-4-20250514")
				_ = mgr.AllGroups()
				_ = mgr.AllUpstreams()
			}
		}()
	}

	// Writer continuously mutating loader and swapping snapshots atomically.
	for iter := 0; iter < 60; iter++ {
		loader.mu.Lock()
		loader.upstreams[0].DefaultPriority = 100 + iter
		loader.upstreams[0].SupportedModels = []string{"claude-sonnet-4", fmt.Sprintf("model-%d", iter)}
		loader.mu.Unlock()
		if err := mgr.Reload(context.Background()); err != nil {
			t.Fatalf("Reload iter %d failed: %v", iter, err)
		}
	}

	stop.Store(true)
	wg.Wait()

	if mgr.Snapshot().Version < 61 {
		t.Fatalf("snapshot version = %d, want >= 61", mgr.Snapshot().Version)
	}
}

func TestSnapshot_KeyLevelGroupIsolationOverridesAndGroupMultiplier(t *testing.T) {
	loader := &memLoader{
		upstreams: []domain.Upstream{
			{
				ID:              "up_shared",
				Name:            "Shared Relay",
				Protocol:        domain.ProtocolAnthropic,
				BaseURL:         "https://shared.example.com",
				CostMultiplier:  0.5,
				DefaultPriority: 100,
				DefaultWeight:   100,
				SupportedModels: []string{"claude-sonnet-4", "claude-opus-4", "gpt-5"},
				ModelAliases:    map[string]string{"alias-up": "claude-sonnet-4"},
				Enabled:         true,
				Keys: []domain.UpstreamKey{
					{
						ID:              "uk_inherit",
						UpstreamID:      "up_shared",
						Name:            "Channel Inherited Key",
						GroupMultiplier: 0, // <= 0 falls back to 1.0
						ModelAllowlist:  []string{"claude-sonnet-4", "gpt-5"},
						Enabled:         true,
					},
					{
						ID:               "uk_vip_isolated",
						UpstreamID:       "up_shared",
						Name:             "VIP Isolated Key",
						GroupIDs:         []string{"grp_vip"},
						PriorityOverride: intPtr(250),
						WeightOverride:   intPtr(60),
						GroupMultiplier:  2.5,
						ModelAllowlist:   []string{"claude-opus-4", "claude-sonnet-4"},
						Enabled:          true,
					},
					{
						ID:         "uk_disabled_vip",
						UpstreamID: "up_shared",
						Name:       "Disabled VIP Key",
						GroupIDs:   []string{"grp_vip"},
						Enabled:    false,
					},
				},
			},
			{
				ID:              "up_direct",
				Name:            "Direct Key-Only Upstream",
				Protocol:        domain.ProtocolAnthropic,
				BaseURL:         "https://direct.example.com",
				CostMultiplier:  0.14,
				DefaultPriority: 90,
				DefaultWeight:   80,
				SupportedModels: []string{"claude-sonnet-4-20250514"},
				ModelAliases:    map[string]string{"claude-sonnet-4": "claude-sonnet-4-20250514"},
				Enabled:         true,
				Keys: []domain.UpstreamKey{
					{
						ID:               "uk_direct_1",
						UpstreamID:       "up_direct",
						Name:             "Direct Bound Key",
						PriorityOverride: intPtr(180),
						WeightOverride:   intPtr(40),
						GroupMultiplier:  1.70,
						Enabled:          true,
					},
					{
						ID:         "uk_direct_untagged",
						UpstreamID: "up_direct",
						Name:       "Untagged On Unbound Upstream",
						Enabled:    true,
					},
				},
			},
		},
		groups: []domain.RouteGroup{
			{
				ID:                 "grp_default",
				Slug:               "default",
				Name:               "Default",
				RoutingStrategy:    domain.StrategyAutoCost,
				AllowCrossProtocol: true,
				ModelAllowlist:     []string{"claude-*"},
				Enabled:            true,
				Bindings: []domain.GroupUpstreamBinding{
					{
						GroupID:          "grp_default",
						UpstreamID:       "up_shared",
						PriorityOverride: intPtr(150),
						WeightOverride:   intPtr(120),
					},
				},
			},
			{
				ID:                 "grp_vip",
				Slug:               "vip",
				Name:               "VIP",
				RoutingStrategy:    domain.StrategyManual,
				AllowCrossProtocol: true,
				Enabled:            true,
				Bindings: []domain.GroupUpstreamBinding{
					{
						GroupID:          "grp_vip",
						UpstreamID:       "up_shared",
						PriorityOverride: intPtr(140),
						WeightOverride:   intPtr(110),
						ModelRewrites:    map[string]string{"vip-opus": "claude-opus-4"},
					},
				},
				KeyBindings: []domain.GroupKeyBinding{
					{
						GroupID:          "grp_vip",
						UpstreamKeyID:    "uk_direct_1",
						PriorityOverride: intPtr(400),
						WeightOverride:   intPtr(95),
					},
				},
			},
		},
	}

	mgr, err := NewLoadedManager(context.Background(), loader)
	if err != nil {
		t.Fatalf("NewLoadedManager: %v", err)
	}

	// 1. Default group:
	// - uk_vip_isolated has GroupIDs=["grp_vip"], so it MUST NOT leak into grp_default via channel binding!
	// - uk_inherit has empty GroupIDs, so it inherits up_shared binding in grp_default.
	// - gpt-5 is blocked by grp_default.ModelAllowlist=["claude-*"].
	defGrp, _ := mgr.FindGroup("default")
	if got := mgr.CountEffectiveGroupKeys("default"); got != 1 {
		t.Fatalf("CountEffectiveGroupKeys(default) = %d, want 1", got)
	}
	if blocked := mgr.ResolveCandidates(defGrp, "gpt-5", domain.ProtocolAnthropic); len(blocked) != 0 {
		t.Fatalf("expected grp_default ModelAllowlist to block gpt-5, got %d candidates", len(blocked))
	}
	defCands := mgr.ResolveCandidates(defGrp, "Claude-Sonnet-4", domain.ProtocolAnthropic)
	if len(defCands) != 1 || defCands[0].Key.ID != "uk_inherit" {
		t.Fatalf("grp_default candidates = %+v, want only [uk_inherit]", defCands)
	}
	// GroupMultiplier <= 0 falls back to 1.0 -> 0.5 * 1.0 = 0.5
	if defCands[0].Priority != 150 || defCands[0].Weight != 120 || defCands[0].CostMultiplier != 0.5 {
		t.Fatalf("grp_default override mismatch: prio=%d weight=%d cost=%v",
			defCands[0].Priority, defCands[0].Weight, defCands[0].CostMultiplier)
	}

	// 2. VIP group (route group never alters cost multiplier; CostMultiplier = Upstream.CostMultiplier * Key.GroupMultiplier):
	// - uk_inherit -> 0.5 * 1.0 = 0.5
	// - uk_vip_isolated -> 0.5 * 2.5 = 1.25
	// - uk_direct_1 (KeyBindings Priority/Weight override beats Key override; up_direct not in Bindings; Upstream ModelAliases still apply!) -> prio=400, weight=95, cost=0.14*1.70=0.238
	// - uk_direct_untagged MUST NOT be included because up_direct is not in grp_vip.Bindings.
	vipGrp, _ := mgr.FindGroup("vip")
	if got := mgr.CountEffectiveGroupKeys("grp_vip"); got != 3 {
		t.Fatalf("CountEffectiveGroupKeys(grp_vip) = %d, want 3", got)
	}
	vipCands := mgr.ResolveCandidates(vipGrp, "claude-sonnet-4", domain.ProtocolAnthropic)
	if len(vipCands) != 3 {
		t.Fatalf("grp_vip candidates = %d, want 3", len(vipCands))
	}
	byKey := make(map[string]domain.Candidate, len(vipCands))
	for _, c := range vipCands {
		byKey[c.Key.ID] = c
	}

	cInherit := byKey["uk_inherit"]
	if cInherit.Priority != 140 || cInherit.Weight != 110 || cInherit.CostMultiplier < 0.499 || cInherit.CostMultiplier > 0.501 {
		t.Fatalf("uk_inherit in vip mismatch: prio=%d weight=%d cost=%v", cInherit.Priority, cInherit.Weight, cInherit.CostMultiplier)
	}

	cIsolated := byKey["uk_vip_isolated"]
	if cIsolated.Priority != 250 || cIsolated.Weight != 60 || cIsolated.CostMultiplier < 1.249 || cIsolated.CostMultiplier > 1.251 {
		t.Fatalf("uk_vip_isolated in vip mismatch: prio=%d weight=%d cost=%v", cIsolated.Priority, cIsolated.Weight, cIsolated.CostMultiplier)
	}

	cDirect := byKey["uk_direct_1"]
	if cDirect.Priority != 400 || cDirect.Weight != 95 || cDirect.CostMultiplier < 0.2379 || cDirect.CostMultiplier > 0.2381 {
		t.Fatalf("uk_direct_1 in vip mismatch: prio=%d weight=%d cost=%v", cDirect.Priority, cDirect.Weight, cDirect.CostMultiplier)
	}
	if cDirect.UpstreamModel != "claude-sonnet-4-20250514" {
		t.Fatalf("uk_direct_1 UpstreamModel = %q, want claude-sonnet-4-20250514 via Upstream.ModelAliases", cDirect.UpstreamModel)
	}

	// GroupUpstreamBinding.ModelRewrites still works alongside key-isolated candidates.
	opusCands := mgr.ResolveCandidates(vipGrp, "vip-opus", domain.ProtocolAnthropic)
	if len(opusCands) != 1 || opusCands[0].Key.ID != "uk_vip_isolated" || opusCands[0].UpstreamModel != "claude-opus-4" {
		t.Fatalf("vip-opus candidates = %+v, want only uk_vip_isolated -> claude-opus-4", opusCands)
	}

	// 3. ListModelsForGroups honors both key-level isolation/allowlists and group.ModelAllowlist:
	// - default group only has uk_inherit (allows claude-sonnet-4, gpt-5) + group ModelAllowlist=["claude-*"] + alias-up blocked by "claude-*" -> ["claude-sonnet-4"]
	gotDefModels := mgr.ListModelsForGroups([]string{"default"})
	wantDefModels := []string{"claude-sonnet-4"}
	if !reflect.DeepEqual(gotDefModels, wantDefModels) {
		t.Fatalf("ListModelsForGroups([default]) = %v, want %v", gotDefModels, wantDefModels)
	}

	// - vip group has uk_inherit + uk_vip_isolated + uk_direct_1 -> exposes claude-opus-4, claude-sonnet-4, claude-sonnet-4-20250514, gpt-5, alias-up, vip-opus
	gotVIPModels := mgr.ListModelsForGroups([]string{"vip"})
	wantVIPModels := []string{"alias-up", "claude-opus-4", "claude-sonnet-4", "claude-sonnet-4-20250514", "gpt-5", "vip-opus"}
	if !reflect.DeepEqual(gotVIPModels, wantVIPModels) {
		t.Fatalf("ListModelsForGroups([vip]) = %v, want %v", gotVIPModels, wantVIPModels)
	}
}

type memLoaderWithRules struct {
	*memLoader
	rules []domain.ErrorRule
}

func (l *memLoaderWithRules) ListErrorRules(context.Context) ([]domain.ErrorRule, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return append([]domain.ErrorRule(nil), l.rules...), nil
}

func TestSnapshot_ExtendedRoutingProvider_OverridesErrorRulesAndFallbacks(t *testing.T) {
	base := &memLoader{
		upstreams: []domain.Upstream{
			{
				ID:       "up_1",
				Name:     "Anthropic",
				Protocol: domain.ProtocolAnthropic,
				BaseURL:  "https://api.anthropic.com",
				ParamOverrides: map[string]any{
					"temperature": 0.7,
					"?max_tokens": 4096,
					"top_p":       0.9,
					"nested":      map[string]any{"mode": "base"},
				},
				ParamDeletes: []string{"user", "seed"},
				HeaderOverrides: map[string]string{
					"X-Trace":          "from-upstream",
					"X-Keep":           "yes",
					"X-Stainless-Lang": "go",
				},
				HeaderDeletes:        []string{"X-Internal"},
				DisabledCapabilities: []domain.Capability{domain.CapWebSearch},
				Enabled:              true,
				Keys: []domain.UpstreamKey{
					{
						ID:                   "uk_1",
						UpstreamID:           "up_1",
						Name:                 "Key 1",
						RPMLimit:             60,
						TPMLimit:             120000,
						DisabledCapabilities: []domain.Capability{domain.CapVision},
						Enabled:              true,
					},
				},
			},
		},
		clientKeys: []domain.ClientKey{
			{
				ID:        "ck_1",
				Name:      "Client 1",
				TokenHash: "hash_ck1",
				RPMLimit:  30,
				TPMLimit:  50000,
				Enabled:   true,
			},
		},
		groups: []domain.RouteGroup{
			{
				ID:               "grp_a",
				Slug:             "alpha",
				Name:             "Alpha",
				RoutingStrategy:  domain.StrategyAutoCost,
				FallbackGroupIDs: []string{"grp_disabled", "grp_b", "beta", "missing_grp"},
				ModelFallbacks: map[string][]string{
					"claude-opus-4-exact": {"claude-sonnet-4", "gpt-5", "CLAUDE-SONNET-4", "claude-opus-4-exact"},
					"claude-opus-*":       {"claude-sonnet-4", "claude-haiku-4"},
					"claude-*":            {"gpt-5"},
				},
				ContextFallbacks: map[string]string{
					"claude-sonnet-4-exact": "gemini-2.5-pro",
					"claude-*":              "gemini-2.5-flash",
					"gemini-*":              "gemini-2.5-pro",
				},
				QueuePolicy:    domain.QueuePolicyDropOldest,
				QueueMaxSize:   64,
				QueueTimeoutMs: 1200,
				StickyWaitMs:   800,
				Enabled:        true,
				Bindings: []domain.GroupUpstreamBinding{
					{
						GroupID:    "grp_a",
						UpstreamID: "up_1",
						ParamOverrides: map[string]any{
							"temperature": 0.2,
							"max_tokens":  8192, // overrides "?max_tokens" from upstream
							"extra":       true,
						},
						ParamDeletes: []string{"top_p", "seed"}, // top_p deletes upstream's ParamOverrides["top_p"]; seed dedups
						HeaderOverrides: map[string]string{
							"x-trace":  "from-binding", // case-insensitively replaces "X-Trace"
							"X-Custom": "1",
						},
						HeaderDeletes: []string{"x-stainless-*", "x-internal"},
					},
				},
			},
			{
				ID:               "grp_b",
				Slug:             "beta",
				Name:             "Beta",
				FallbackGroupIDs: []string{"grp_c", "grp_a"}, // cycle back to grp_a
				Enabled:          true,
			},
			{
				ID:               "grp_c",
				Slug:             "gamma",
				Name:             "Gamma",
				FallbackGroupIDs: []string{"grp_c", "alpha"}, // self-loop + slug cycle back to grp_a
				Enabled:          true,
			},
			{
				ID:               "grp_disabled",
				Slug:             "disabled",
				Name:             "Disabled",
				FallbackGroupIDs: []string{"grp_unreachable"},
				Enabled:          false,
			},
			{
				ID:      "grp_unreachable",
				Slug:    "unreachable",
				Name:    "Unreachable Via Disabled",
				Enabled: true,
			},
		},
	}

	// 1. Verify plain SnapshotLoader (without ListErrorRules) works with zero breaking change.
	plainMgr, err := NewLoadedManager(context.Background(), base)
	if err != nil {
		t.Fatalf("NewLoadedManager(plain): %v", err)
	}
	var ext domain.ExtendedRoutingProvider = plainMgr
	if len(ext.ErrorRules()) != 0 {
		t.Fatalf("plain SnapshotLoader expected 0 error rules, got %d", len(ext.ErrorRules()))
	}

	// 2. Verify optional errorRulesLoader filters disabled rules and sorts by Priority DESC, UpdatedAt DESC.
	t1 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	loader := &memLoaderWithRules{
		memLoader: base,
		rules: []domain.ErrorRule{
			{ID: "er_low", Name: "Low", Priority: 50, Enabled: true, StatusCodes: []int{500}, Action: domain.ErrorActionRetrySwitch, UpdatedAt: t2},
			{ID: "er_disabled", Name: "Disabled", Priority: 999, Enabled: false, StatusCodes: []int{400}, Action: domain.ErrorActionPassthroughStop, UpdatedAt: t2},
			{ID: "er_high_old", Name: "High Old", Priority: 200, Enabled: true, StatusCodes: []int{400}, Action: domain.ErrorActionPassthroughStop, UpdatedAt: t1},
			{ID: "er_high_new", Name: "High New", Priority: 200, Enabled: true, StatusCodes: []int{400}, Action: domain.ErrorActionContextExceeded, UpdatedAt: t2},
		},
	}
	mgr, err := NewLoadedManager(context.Background(), loader)
	if err != nil {
		t.Fatalf("NewLoadedManager(withRules): %v", err)
	}

	rules := mgr.ErrorRules()
	if len(rules) != 3 {
		t.Fatalf("ErrorRules len = %d, want 3 enabled rules: %+v", len(rules), rules)
	}
	if rules[0].ID != "er_high_new" || rules[1].ID != "er_high_old" || rules[2].ID != "er_low" {
		t.Fatalf("ErrorRules ordering mismatch: [%s, %s, %s]", rules[0].ID, rules[1].ID, rules[2].ID)
	}
	// Mutating returned slice must not affect snapshot.
	rules[0].StatusCodes[0] = 999
	if mgr.ErrorRules()[0].StatusCodes[0] != 400 {
		t.Fatal("ErrorRules did not return defensive copy")
	}

	// 3. Verify deep-copy of RPM/TPM, DisabledCapabilities, and Candidate override merging.
	ck, ok := mgr.FindClientKeyByHash("hash_ck1")
	if !ok || ck.RPMLimit != 30 || ck.TPMLimit != 50000 {
		t.Fatalf("ClientKey RPM/TPM not preserved in snapshot: %+v", ck)
	}
	grpA, _ := mgr.FindGroup("alpha")
	cands := mgr.ResolveCandidates(grpA, "claude-sonnet-4", domain.ProtocolAnthropic)
	if len(cands) != 1 {
		t.Fatalf("ResolveCandidates len = %d, want 1", len(cands))
	}
	cand := cands[0]
	if cand.Key.RPMLimit != 60 || cand.Key.TPMLimit != 120000 ||
		!reflect.DeepEqual(cand.Key.DisabledCapabilities, []domain.Capability{domain.CapVision}) ||
		!reflect.DeepEqual(cand.Upstream.DisabledCapabilities, []domain.Capability{domain.CapWebSearch}) {
		t.Fatalf("Candidate Upstream/Key new fields mismatch: up=%+v key=%+v", cand.Upstream, cand.Key)
	}

	// ParamOverrides: temperature=0.2 (binding), max_tokens=8192 (replaced ?max_tokens), extra=true, nested preserved, top_p deleted by binding ParamDeletes.
	if cand.ParamOverrides["temperature"] != 0.2 || cand.ParamOverrides["max_tokens"] != 8192 || cand.ParamOverrides["extra"] != true {
		t.Fatalf("merged ParamOverrides mismatch: %+v", cand.ParamOverrides)
	}
	if _, hasTopP := cand.ParamOverrides["top_p"]; hasTopP {
		t.Fatalf("expected binding ParamDeletes to remove inherited top_p override: %+v", cand.ParamOverrides)
	}
	if _, hasDefaultMax := cand.ParamOverrides["?max_tokens"]; hasDefaultMax {
		t.Fatalf("expected binding forced max_tokens to replace inherited ?max_tokens: %+v", cand.ParamOverrides)
	}
	if !reflect.DeepEqual(cand.ParamDeletes, []string{"user", "seed", "top_p"}) {
		t.Fatalf("merged ParamDeletes = %v, want [user seed top_p]", cand.ParamDeletes)
	}

	// HeaderOverrides: x-trace="from-binding" (replaced X-Trace), X-Keep="yes", X-Custom="1", X-Stainless-Lang deleted by x-stainless-*.
	if cand.HeaderOverrides["x-trace"] != "from-binding" || cand.HeaderOverrides["X-Keep"] != "yes" || cand.HeaderOverrides["X-Custom"] != "1" {
		t.Fatalf("merged HeaderOverrides mismatch: %+v", cand.HeaderOverrides)
	}
	if _, dupTrace := cand.HeaderOverrides["X-Trace"]; dupTrace {
		t.Fatalf("expected case-insensitive header override to remove X-Trace: %+v", cand.HeaderOverrides)
	}
	if _, hasStainless := cand.HeaderOverrides["X-Stainless-Lang"]; hasStainless {
		t.Fatalf("expected binding HeaderDeletes x-stainless-* to strip X-Stainless-Lang: %+v", cand.HeaderOverrides)
	}
	if !reflect.DeepEqual(cand.HeaderDeletes, []string{"X-Internal", "x-stainless-*"}) {
		t.Fatalf("merged HeaderDeletes = %v, want [X-Internal x-stainless-*]", cand.HeaderDeletes)
	}

	// Mutating nested map on candidate must NOT mutate snapshot's upstream ParamOverrides.
	cand.ParamOverrides["nested"].(map[string]any)["mode"] = "mutated"
	candsAgain := mgr.ResolveCandidates(grpA, "claude-sonnet-4", domain.ProtocolAnthropic)
	if candsAgain[0].ParamOverrides["nested"].(map[string]any)["mode"] != "base" {
		t.Fatal("mutating Candidate.ParamOverrides nested map leaked into Snapshot")
	}

	// 4. ResolveFallbackModels: exact > specific wildcard > broad wildcard, dedup, excludes self.
	if got := mgr.ResolveFallbackModels(grpA, "claude-opus-4-exact"); !reflect.DeepEqual(got, []string{"claude-sonnet-4", "gpt-5"}) {
		t.Fatalf("ResolveFallbackModels(exact) = %v, want [claude-sonnet-4 gpt-5]", got)
	}
	if got := mgr.ResolveFallbackModels(grpA, "claude-opus-4-20250514"); !reflect.DeepEqual(got, []string{"claude-sonnet-4", "claude-haiku-4"}) {
		t.Fatalf("ResolveFallbackModels(specific wildcard) = %v, want [claude-sonnet-4 claude-haiku-4]", got)
	}
	if got := mgr.ResolveFallbackModels(grpA, "claude-haiku-4"); !reflect.DeepEqual(got, []string{"gpt-5"}) {
		t.Fatalf("ResolveFallbackModels(broad wildcard) = %v, want [gpt-5]", got)
	}
	if got := mgr.ResolveFallbackModels(grpA, "unknown-model"); len(got) != 0 {
		t.Fatalf("ResolveFallbackModels(unknown) = %v, want empty", got)
	}

	// 5. ResolveContextFallbackModel: exact & wildcard + self-loop guard.
	if target, ok := mgr.ResolveContextFallbackModel(grpA, "claude-sonnet-4-exact"); !ok || target != "gemini-2.5-pro" {
		t.Fatalf("ResolveContextFallbackModel(exact) = (%q, %v), want (gemini-2.5-pro, true)", target, ok)
	}
	if target, ok := mgr.ResolveContextFallbackModel(grpA, "claude-opus-4"); !ok || target != "gemini-2.5-flash" {
		t.Fatalf("ResolveContextFallbackModel(wildcard) = (%q, %v), want (gemini-2.5-flash, true)", target, ok)
	}
	if target, ok := mgr.ResolveContextFallbackModel(grpA, "gemini-2.5-pro"); ok || target != "" {
		t.Fatalf("ResolveContextFallbackModel(self) = (%q, %v), want ('', false)", target, ok)
	}

	// 6. ResolveFallbackGroupChain: cycle-safe, deduplicated by canonical ID, skips disabled/missing groups.
	chain := mgr.ResolveFallbackGroupChain(grpA)
	chainIDs := make([]string, 0, len(chain))
	for _, g := range chain {
		chainIDs = append(chainIDs, g.ID)
	}
	wantChainIDs := []string{"grp_a", "grp_b", "grp_c"}
	if !reflect.DeepEqual(chainIDs, wantChainIDs) {
		t.Fatalf("ResolveFallbackGroupChain(grp_a) = %v, want %v", chainIDs, wantChainIDs)
	}

	grpDisabled, _ := mgr.FindGroup("grp_disabled")
	if disabledChain := mgr.ResolveFallbackGroupChain(grpDisabled); len(disabledChain) != 0 {
		t.Fatalf("ResolveFallbackGroupChain(disabled) = %v, want empty", disabledChain)
	}
}

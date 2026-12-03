package routing_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/routing"
	"github.com/yreidev/vernier/internal/store"
)

func TestManager_ReloadFromSQLiteStore(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Options{
		DatabaseURL: ":memory:",
		MasterKey:   bytes.Repeat([]byte{0x21}, 32),
	})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	up, err := st.CreateUpstream(ctx, &domain.Upstream{
		Name:                  "Anthropic Native",
		Protocol:              domain.ProtocolAnthropic,
		BaseURL:               "https://api.anthropic.com",
		DefaultCostMultiplier: 0.9,
		DefaultPriority:       100,
		DefaultWeight:         100,
		SupportedModels:       []string{"claude-sonnet-4-20250514", "claude-opus-4-20250514"},
		ModelAliases:          map[string]string{"claude-sonnet-4": "claude-sonnet-4-20250514"},
		Enabled:               true,
	})
	if err != nil {
		t.Fatalf("CreateUpstream: %v", err)
	}
	uk, err := st.CreateUpstreamKey(ctx, &domain.UpstreamKey{
		UpstreamID:     up.ID,
		Name:           "Key A",
		SecretPlain:    "sk-ant-live-secret-1234",
		MaxConcurrency: 8,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("CreateUpstreamKey: %v", err)
	}

	defGrp, err := st.GetRouteGroup(ctx, "default")
	if err != nil {
		t.Fatalf("GetRouteGroup(default): %v", err)
	}
	defGrp.Bindings = []domain.GroupUpstreamBinding{
		{GroupID: defGrp.ID, UpstreamID: up.ID},
	}
	if _, err := st.UpdateRouteGroup(ctx, defGrp); err != nil {
		t.Fatalf("UpdateRouteGroup: %v", err)
	}

	ck, plainToken, err := st.CreateClientKey(ctx, &domain.ClientKey{
		Name:           "cli-user",
		DefaultGroupID: defGrp.ID,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("CreateClientKey: %v", err)
	}

	mgr, err := routing.NewLoadedManager(ctx, st)
	if err != nil {
		t.Fatalf("NewLoadedManager: %v", err)
	}

	gotCK, ok := mgr.FindClientKeyByHash(store.HashToken(plainToken))
	if !ok || gotCK.ID != ck.ID {
		t.Fatalf("FindClientKeyByHash failed: ok=%v ck=%+v", ok, gotCK)
	}

	gotGrp, ok := mgr.DefaultGroup()
	if !ok || gotGrp.ID != defGrp.ID {
		t.Fatalf("DefaultGroup failed: ok=%v grp=%+v", ok, gotGrp)
	}

	cands := mgr.ResolveCandidates(gotGrp, "claude-sonnet-4", domain.ProtocolAnthropic)
	if len(cands) != 1 {
		t.Fatalf("ResolveCandidates len = %d, want 1", len(cands))
	}
	c := cands[0]
	if c.Key.ID != uk.ID || c.Key.SecretPlain != "sk-ant-live-secret-1234" {
		t.Fatalf("unexpected resolved key: id=%s plain=%q", c.Key.ID, c.Key.SecretPlain)
	}
	if c.UpstreamModel != "claude-sonnet-4-20250514" || !c.IsPassthrough {
		t.Fatalf("unexpected resolved model/passthrough: model=%q passthrough=%v", c.UpstreamModel, c.IsPassthrough)
	}
	if c.Price.Vendor != "anthropic" || c.Price.InputPerMillion != 3.0 {
		t.Fatalf("seeded model price not matched: %+v", c.Price)
	}

	// Verify key-level group isolation, preserved key_bindings across UpdateRouteGroup(KeyBindingsSet=false),
	// GroupCostMultiplier, and CountEffectiveGroupKeys end-to-end with SQLite.
	vipGrp, err := st.CreateRouteGroup(ctx, &domain.RouteGroup{
		Slug:                "svip",
		Name:                "SVIP",
		RoutingStrategy:     domain.StrategyAutoCost,
		AllowCrossProtocol:  true,
		GroupCostMultiplier: 1.2,
		ModelAllowlist:      []string{"claude-opus-*"},
		Enabled:             true,
	})
	if err != nil {
		t.Fatalf("CreateRouteGroup(svip): %v", err)
	}

	svipRatio := 0.5
	ukSVIP, err := st.CreateUpstreamKey(ctx, &domain.UpstreamKey{
		UpstreamID:             up.ID,
		Name:                   "Key SVIP",
		SecretPlain:            "sk-ant-svip-secret-5678",
		CostMultiplierOverride: &svipRatio,
		GroupIDs:               []string{vipGrp.ID},
		Enabled:                true,
	})
	if err != nil {
		t.Fatalf("CreateUpstreamKey(svip): %v", err)
	}

	// Editing SVIP group policy without setting KeyBindingsSet must NOT wipe ukSVIP from group_keys.
	vipGrp.Name = "SVIP Updated"
	vipGrp.KeyBindings = nil
	vipGrp.KeyBindingsSet = false
	if _, err := st.UpdateRouteGroup(ctx, vipGrp); err != nil {
		t.Fatalf("UpdateRouteGroup(svip): %v", err)
	}

	if err := mgr.Reload(ctx); err != nil {
		t.Fatalf("mgr.Reload: %v", err)
	}

	// Default group binds up.ID at channel level, so it gets uk (untagged), NOT ukSVIP (isolated to svip).
	if got := mgr.CountEffectiveGroupKeys(defGrp.ID); got != 1 {
		t.Fatalf("CountEffectiveGroupKeys(default) = %d, want 1", got)
	}
	// SVIP group has no channel Bindings, only ukSVIP via group_keys.
	if got := mgr.CountEffectiveGroupKeys(vipGrp.ID); got != 1 {
		t.Fatalf("CountEffectiveGroupKeys(svip) = %d, want 1", got)
	}

	reloadedSVIP, _ := mgr.FindGroup("svip")
	if blocked := mgr.ResolveCandidates(reloadedSVIP, "claude-sonnet-4", domain.ProtocolAnthropic); len(blocked) != 0 {
		t.Fatalf("expected svip ModelAllowlist to filter claude-sonnet-4, got %d", len(blocked))
	}
	svipCands := mgr.ResolveCandidates(reloadedSVIP, "claude-opus-4-20250514", domain.ProtocolAnthropic)
	if len(svipCands) != 1 || svipCands[0].Key.ID != ukSVIP.ID {
		t.Fatalf("svip candidates = %+v, want [ukSVIP]", svipCands)
	}
	// CostMultiplier = 0.5 * 1.2 = 0.6
	if svipCands[0].CostMultiplier < 0.599 || svipCands[0].CostMultiplier > 0.601 {
		t.Fatalf("svip CostMultiplier = %v, want 0.6", svipCands[0].CostMultiplier)
	}

	// Verify Phase D store -> routing snapshot integration: ErrorRules, FallbackGroupChain, ModelFallbacks, ContextFallbacks, and Candidate overrides.
	if rules := mgr.ErrorRules(); len(rules) != 2 {
		t.Fatalf("expected 2 seeded error rules loaded from SQLite, got %d", len(rules))
	}
	customRule, err := st.CreateErrorRule(ctx, &domain.ErrorRule{
		Name:           "High Priority Block",
		Priority:       500,
		Enabled:        true,
		StatusCodes:    []int{404},
		KeywordPattern: "model_not_found",
		Action:         domain.ErrorActionBlockModel,
	})
	if err != nil {
		t.Fatalf("CreateErrorRule: %v", err)
	}
	if _, err := st.CreateErrorRule(ctx, &domain.ErrorRule{
		Name:           "Disabled Rule",
		Priority:       999,
		Enabled:        false,
		StatusCodes:    []int{500},
		KeywordPattern: "ignored",
		Action:         domain.ErrorActionRetrySwitch,
	}); err != nil {
		t.Fatalf("CreateErrorRule(disabled): %v", err)
	}

	up.ParamOverrides = map[string]any{"temperature": 0.6, "max_tokens": 2048}
	up.HeaderOverrides = map[string]string{"X-Origin": "up"}
	if _, err := st.UpdateUpstream(ctx, up); err != nil {
		t.Fatalf("UpdateUpstream(overrides): %v", err)
	}

	vipGrp.FallbackGroupIDs = []string{defGrp.ID}
	vipGrp.ModelFallbacks = map[string][]string{"claude-opus-*": {"claude-sonnet-4"}}
	vipGrp.ContextFallbacks = map[string]string{"claude-*": "gemini-2.5-pro"}
	vipGrp.Bindings = []domain.GroupUpstreamBinding{
		{
			GroupID:         vipGrp.ID,
			UpstreamID:      up.ID,
			ParamOverrides:  map[string]any{"temperature": 0.3},
			HeaderOverrides: map[string]string{"X-Origin": "vip-binding"},
		},
	}
	if _, err := st.UpdateRouteGroup(ctx, vipGrp); err != nil {
		t.Fatalf("UpdateRouteGroup(phase D): %v", err)
	}

	if err := mgr.Reload(ctx); err != nil {
		t.Fatalf("mgr.Reload(phase D): %v", err)
	}

	rulesAfter := mgr.ErrorRules()
	if len(rulesAfter) != 3 || rulesAfter[0].ID != customRule.ID {
		t.Fatalf("expected 3 enabled error rules with customRule first, got %+v", rulesAfter)
	}

	svip2, _ := mgr.FindGroup("svip")
	chain := mgr.ResolveFallbackGroupChain(svip2)
	if len(chain) != 2 || chain[0].ID != vipGrp.ID || chain[1].ID != defGrp.ID {
		t.Fatalf("ResolveFallbackGroupChain(svip) mismatch: %+v", chain)
	}
	if fbs := mgr.ResolveFallbackModels(svip2, "claude-opus-4-20250514"); len(fbs) != 1 || fbs[0] != "claude-sonnet-4" {
		t.Fatalf("ResolveFallbackModels(svip) = %v, want [claude-sonnet-4]", fbs)
	}
	if ctxFb, ok := mgr.ResolveContextFallbackModel(svip2, "claude-opus-4-20250514"); !ok || ctxFb != "gemini-2.5-pro" {
		t.Fatalf("ResolveContextFallbackModel(svip) = (%q, %v), want (gemini-2.5-pro, true)", ctxFb, ok)
	}

	svipCands2 := mgr.ResolveCandidates(svip2, "claude-opus-4-20250514", domain.ProtocolAnthropic)
	if len(svipCands2) == 0 {
		t.Fatal("expected svip candidates after reload")
	}
	if svipCands2[0].ParamOverrides["temperature"] != 0.3 ||
		svipCands2[0].ParamOverrides["max_tokens"] != float64(2048) ||
		svipCands2[0].HeaderOverrides["X-Origin"] != "vip-binding" {
		t.Fatalf("SQLite -> Candidate merged overrides mismatch: param=%+v header=%+v",
			svipCands2[0].ParamOverrides, svipCands2[0].HeaderOverrides)
	}
}

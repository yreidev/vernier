package admin

import (
	"context"
	"errors"
	"fmt"
	"github.com/yreidev/vernier/internal/admin/gen"
	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/upstreamsync"
	"regexp"
	"strings"
	"time"
)

func (s *Server) reloadRouting(ctx context.Context) {
	if s.routing != nil {
		_ = s.routing.Reload(ctx)
	}
	if s.cluster != nil {
		_ = s.cluster.PublishRoutingReload(ctx)
	}
}

func (s *Server) clusterStatus() (string, bool) {
	if s.cluster == nil {
		return "standalone", false
	}
	mode := s.cluster.ClusterMode()
	if mode == "" {
		mode = "standalone"
	}
	return mode, s.cluster.RedisHealthy()
}

func (s *Server) rateSnapshot(scope, id string, rpmLimit, tpmLimit int) (int, int) {
	if s.rateLimiter == nil || id == "" {
		return 0, 0
	}
	snap := s.rateLimiter.Snapshot(scope, id, rpmLimit, tpmLimit)
	return snap.CurrentRPM, snap.CurrentTPM
}

func (s *Server) queuedCount(keyID string) int {
	if s.queue == nil || keyID == "" {
		return 0
	}
	return s.queue.QueuedCount(keyID)
}

func (s *Server) evalHealth(keyID, model string, maxConc int, now time.Time) domain.HealthView {
	if s.health == nil {
		return domain.HealthView{
			Score:          100,
			Tier:           domain.TierHealthy,
			EffectiveLimit: maxConc,
			BlockedModels:  []string{},
		}
	}
	hv := s.health.Evaluate(keyID, model, maxConc, now)
	if hv.Tier == "" {
		hv.Tier = domain.TierHealthy
	}
	return hv
}

func (s *Server) keySummary(keyID string) (estTTFTMs, estFailRate, estTPS float64) {
	if s.scheduler == nil {
		return 0, 0, 0
	}
	return s.scheduler.KeySummary(keyID)
}

func (s *Server) activeUpstream(keyID string) int {
	if s.inflight == nil {
		return 0
	}
	return s.inflight.ActiveUpstream(keyID)
}

func (s *Server) lookupUpstreamForKey(ctx context.Context, k *domain.UpstreamKey) *domain.Upstream {
	if k == nil || k.UpstreamID == "" {
		return nil
	}
	if u, err := s.store.GetUpstream(ctx, k.UpstreamID); err == nil && u != nil {
		return u
	}
	if s.routing != nil {
		if u, _, _ := s.routing.FindUpstreamKey(k.ID); u != nil {
			return u
		}
	}
	return nil
}

func (s *Server) toUpstreamView(u *domain.Upstream, now time.Time) gen.UpstreamView {
	keys := make([]gen.UpstreamKeyView, 0, len(u.Keys))
	for i := range u.Keys {
		keys = append(keys, s.toUpstreamKeyView(u, &u.Keys[i], now))
	}
	uType := gen.UpstreamType(u.UpstreamType)
	if uType == "" {
		uType = gen.Auto
	}
	costMult := u.CostMultiplier
	if costMult <= 0 {
		costMult = 1.0
	}
	return gen.UpstreamView{
		Id:                   u.ID,
		Name:                 u.Name,
		Protocol:             gen.Protocol(u.Protocol),
		BaseUrl:              u.BaseURL,
		ProxyUrl:             u.ProxyURL,
		AuthHeader:           u.AuthHeader,
		ExtraHeaders:         nonNilStringMap(u.ExtraHeaders),
		CostMultiplier:       costMult,
		DefaultPriority:      u.DefaultPriority,
		DefaultWeight:        u.DefaultWeight,
		SupportedModels:      nonNilStrings(u.SupportedModels),
		ModelAliases:         nonNilStringMap(u.ModelAliases),
		ProbeModel:           u.ProbeModel,
		ParamOverrides:       nonNilAnyMap(u.ParamOverrides),
		ParamDeletes:         nonNilStrings(u.ParamDeletes),
		HeaderOverrides:      nonNilStringMap(u.HeaderOverrides),
		HeaderDeletes:        nonNilStrings(u.HeaderDeletes),
		DisabledCapabilities: toGenCapabilities(u.DisabledCapabilities),
		UpstreamType:         uType,
		MgmtUserId:           u.MgmtUserID,
		HasMgmtToken:         u.MgmtTokenPlain != "" || u.MgmtTokenHint != "",
		MgmtTokenHint:        u.MgmtTokenHint,
		SyncConfig:           toUpstreamSyncConfigView(u.SyncConfig),
		BalanceConfig:        toUpstreamBalanceConfigView(u.BalanceConfig),
		BalanceSnapshot:      toBalanceSnapshotView(u.BalanceSnapshot),
		Enabled:              u.Enabled,
		Keys:                 keys,
		CreatedAt:            u.CreatedAt,
		UpdatedAt:            u.UpdatedAt,
	}
}

func (s *Server) toUpstreamKeyView(u *domain.Upstream, k *domain.UpstreamKey, now time.Time) gen.UpstreamKeyView {
	hv := s.evalHealth(k.ID, "", k.MaxConcurrency, now)
	estTTFT, estFail, _ := s.keySummary(k.ID)
	active := s.activeUpstream(k.ID)
	curRPM, curTPM := s.rateSnapshot("upstream_key", k.ID, k.RPMLimit, k.TPMLimit)
	queuedWaiters := s.queuedCount(k.ID)
	groupMult := k.GroupMultiplier
	if groupMult <= 0 {
		groupMult = 1.0
	}
	effMult := domain.EffectiveKeyCostMultiplier(u, k)
	view := gen.UpstreamKeyView{
		Id:                      k.ID,
		UpstreamId:              k.UpstreamID,
		Name:                    k.Name,
		SecretHint:              k.SecretHint,
		MaxConcurrency:          k.MaxConcurrency,
		RpmLimit:                k.RPMLimit,
		TpmLimit:                k.TPMLimit,
		CurrentRpm:              &curRPM,
		CurrentTpm:              &curTPM,
		QueuedWaiters:           &queuedWaiters,
		PriorityOverride:        k.PriorityOverride,
		WeightOverride:          k.WeightOverride,
		GroupMultiplier:         groupMult,
		EffectiveCostMultiplier: effMult,
		ModelAllowlist:          nonNilStrings(k.ModelAllowlist),
		ModelSyncExclusions:     nonNilStrings(k.ModelSyncExclusions),
		DisabledCapabilities:    toGenCapabilities(k.DisabledCapabilities),
		GroupIds:                nonNilStrings(k.GroupIDs),
		UpstreamGroup:           k.UpstreamGroup,
		ManagedSource:           k.ManagedSource,
		RatioSource:             k.RatioSource,
		RatioSyncedAt:           k.RatioSyncedAt,
		BalanceSnapshot:         toBalanceSnapshotView(k.BalanceSnapshot),
		Enabled:                 k.Enabled,
		HealthScore:             hv.Score,
		Tier:                    gen.HealthTier(hv.Tier),
		ActiveInflight:          active,
		EffectiveLimit:          hv.EffectiveLimit,
		CooldownRemainingSec:    hv.CooldownRemainingSec,
		OutlierEjected:          hv.OutlierEjected,
		BlockedModels:           nonNilStrings(hv.BlockedModels),
		EstTtftMs:               estTTFT,
		EstFailureRate:          estFail,
		CreatedAt:               k.CreatedAt,
	}
	if k.ManagedTokenID > 0 {
		id := int(k.ManagedTokenID)
		view.ManagedTokenId = &id
	}
	return view
}

func (s *Server) toSyncKeyRatioResponse(ctx context.Context, r *upstreamsync.KeyRatioSyncResult, now time.Time) gen.SyncKeyRatioResponse {
	out := gen.SyncKeyRatioResponse{
		KeyId:      r.KeyID,
		Status:     gen.SyncKeyRatioResponseStatus(r.Status),
		Source:     r.Source,
		Multiplier: r.Multiplier,
	}
	if r.UpstreamGroup != "" {
		ug := r.UpstreamGroup
		out.UpstreamGroup = &ug
	}
	if r.Message != "" {
		msg := r.Message
		out.Message = &msg
	}
	if len(r.CandidateGroups) > 0 {
		cands := make([]gen.UpstreamCandidateGroup, 0, len(r.CandidateGroups))
		for _, c := range r.CandidateGroups {
			cands = append(cands, gen.UpstreamCandidateGroup{
				Name:        c.Name,
				Description: c.Description,
				Ratio:       c.Ratio,
				IsAuto:      c.IsAuto,
				ModelCount:  c.ModelCount,
			})
		}
		out.CandidateGroups = &cands
	}
	if r.UpdatedKey != nil {
		kv := s.toUpstreamKeyView(s.lookupUpstreamForKey(ctx, r.UpdatedKey), r.UpdatedKey, now)
		out.Key = &kv
	}
	return out
}

func toUpstreamSyncConfigView(cfg domain.UpstreamSyncConfig) gen.UpstreamSyncConfigView {
	interval := cfg.IntervalMinutes
	if interval <= 0 {
		interval = 60
	}
	view := gen.UpstreamSyncConfigView{
		AutoSyncEnabled:     cfg.AutoSyncEnabled,
		IntervalMinutes:     interval,
		ExcludeAutoGroup:    cfg.ExcludeAutoGroup,
		AutoCreateGroups:    cfg.AutoCreateGroups,
		AdoptExistingTokens: cfg.AdoptExistingTokens,
		LastSyncedAt:        cfg.LastSyncedAt,
	}
	if cfg.LastSyncStatus != "" {
		st := cfg.LastSyncStatus
		view.LastSyncStatus = &st
	}
	if cfg.LastSyncMessage != "" {
		msg := cfg.LastSyncMessage
		view.LastSyncMessage = &msg
	}
	return view
}

func applySyncConfigInput(base domain.UpstreamSyncConfig, in *gen.UpstreamSyncConfigInput) domain.UpstreamSyncConfig {
	out := base
	if out.IntervalMinutes <= 0 {
		out.IntervalMinutes = 60
	}
	if in == nil {
		return out
	}
	if in.AutoSyncEnabled != nil {
		out.AutoSyncEnabled = *in.AutoSyncEnabled
	}
	if in.IntervalMinutes != nil && *in.IntervalMinutes >= 5 && *in.IntervalMinutes <= 1440 {
		out.IntervalMinutes = *in.IntervalMinutes
	}
	if in.ExcludeAutoGroup != nil {
		out.ExcludeAutoGroup = *in.ExcludeAutoGroup
	}
	if in.AutoCreateGroups != nil {
		out.AutoCreateGroups = *in.AutoCreateGroups
	}
	if in.AdoptExistingTokens != nil {
		out.AdoptExistingTokens = *in.AdoptExistingTokens
	}
	return out
}

type effectiveGroupKeyCounter interface {
	CountEffectiveGroupKeys(groupID string) int
}

func (s *Server) countEffectiveGroupKeys(g *domain.RouteGroup, upstreams []domain.Upstream) int {
	if g == nil {
		return 0
	}
	if s.routing != nil {
		if counter, ok := s.routing.(effectiveGroupKeyCounter); ok && len(s.routing.AllUpstreams()) > 0 {
			return counter.CountEffectiveGroupKeys(g.ID)
		}
	}
	explicitKeys := make(map[string]bool, len(g.KeyBindings))
	for _, kb := range g.KeyBindings {
		if kb.UpstreamKeyID != "" {
			explicitKeys[kb.UpstreamKeyID] = true
		}
	}
	boundUpstreams := make(map[string]bool, len(g.Bindings))
	for _, b := range g.Bindings {
		if b.UpstreamID != "" {
			boundUpstreams[b.UpstreamID] = true
		}
	}

	count := 0
	for i := range upstreams {
		u := &upstreams[i]
		if !u.Enabled {
			continue
		}
		hasUpBinding := boundUpstreams[u.ID]
		for j := range u.Keys {
			k := &u.Keys[j]
			if !k.Enabled {
				continue
			}
			inGroupIDs := false
			for _, gid := range k.GroupIDs {
				if gid == g.ID {
					inGroupIDs = true
					break
				}
			}
			if explicitKeys[k.ID] || inGroupIDs {
				count++
			} else if hasUpBinding && len(k.GroupIDs) == 0 {
				count++
			}
		}
	}
	return count
}

func (s *Server) toRouteGroupView(g *domain.RouteGroup, upstreams []domain.Upstream) gen.RouteGroupView {
	bindings := make([]gen.GroupUpstreamBindingInput, 0, len(g.Bindings))
	for _, b := range g.Bindings {
		rw := nonNilStringMap(b.ModelRewrites)
		po := nonNilAnyMap(b.ParamOverrides)
		pd := nonNilStrings(b.ParamDeletes)
		ho := nonNilStringMap(b.HeaderOverrides)
		hd := nonNilStrings(b.HeaderDeletes)
		bindings = append(bindings, gen.GroupUpstreamBindingInput{
			UpstreamId:       b.UpstreamID,
			PriorityOverride: b.PriorityOverride,
			WeightOverride:   b.WeightOverride,
			ModelRewrites:    &rw,
			ParamOverrides:   &po,
			ParamDeletes:     &pd,
			HeaderOverrides:  &ho,
			HeaderDeletes:    &hd,
		})
	}
	keyBindings := make([]gen.GroupKeyBindingInput, 0, len(g.KeyBindings))
	for _, kb := range g.KeyBindings {
		keyBindings = append(keyBindings, gen.GroupKeyBindingInput{
			UpstreamKeyId:    kb.UpstreamKeyID,
			PriorityOverride: kb.PriorityOverride,
			WeightOverride:   kb.WeightOverride,
		})
	}
	qPolicy := gen.QueuePolicy(g.QueuePolicy)
	if !qPolicy.Valid() {
		qPolicy = gen.Block
	}
	return gen.RouteGroupView{
		Id:                    g.ID,
		Slug:                  g.Slug,
		Name:                  g.Name,
		Description:           g.Description,
		RoutingStrategy:       gen.RoutingStrategy(g.RoutingStrategy),
		AllowCrossProtocol:    g.AllowCrossProtocol,
		HedgeEnabled:          g.HedgeEnabled,
		FirstContentTimeoutMs: g.FirstContentTimeoutMs,
		MaxSwitches:           g.MaxSwitches,
		OutlierMaxEjectionPct: g.OutlierMaxEjectionPct,
		StickyEnabled:         g.StickyEnabled,
		ModelAllowlist:        nonNilStrings(g.ModelAllowlist),
		FallbackGroupIds:      nonNilStrings(g.FallbackGroupIDs),
		ModelFallbacks:        nonNilStringSliceMap(g.ModelFallbacks),
		ContextFallbacks:      nonNilStringMap(g.ContextFallbacks),
		QueuePolicy:           qPolicy,
		QueueMaxSize:          g.QueueMaxSize,
		QueueTimeoutMs:        g.QueueTimeoutMs,
		StickyWaitMs:          g.StickyWaitMs,
		EffectiveKeyCount:     s.countEffectiveGroupKeys(g, upstreams),
		Enabled:               g.Enabled,
		Bindings:              bindings,
		KeyBindings:           keyBindings,
		UpdatedAt:             g.UpdatedAt,
	}
}

func fromBindingInputs(groupID string, inputs *[]gen.GroupUpstreamBindingInput) []domain.GroupUpstreamBinding {
	if inputs == nil {
		return []domain.GroupUpstreamBinding{}
	}
	out := make([]domain.GroupUpstreamBinding, 0, len(*inputs))
	for _, in := range *inputs {
		if strings.TrimSpace(in.UpstreamId) == "" {
			continue
		}
		out = append(out, domain.GroupUpstreamBinding{
			GroupID:          groupID,
			UpstreamID:       strings.TrimSpace(in.UpstreamId),
			PriorityOverride: in.PriorityOverride,
			WeightOverride:   in.WeightOverride,
			ModelRewrites:    nonNilStringMap(derefMap(in.ModelRewrites)),
			ParamOverrides:   nonNilAnyMap(derefAnyMap(in.ParamOverrides)),
			ParamDeletes:     nonNilStrings(derefStrings(in.ParamDeletes)),
			HeaderOverrides:  nonNilStringMap(derefMap(in.HeaderOverrides)),
			HeaderDeletes:    nonNilStrings(derefStrings(in.HeaderDeletes)),
		})
	}
	return out
}

func fromKeyBindingInputs(groupID string, inputs *[]gen.GroupKeyBindingInput) []domain.GroupKeyBinding {
	if inputs == nil {
		return []domain.GroupKeyBinding{}
	}
	out := make([]domain.GroupKeyBinding, 0, len(*inputs))
	seen := make(map[string]bool, len(*inputs))
	for _, in := range *inputs {
		kid := strings.TrimSpace(in.UpstreamKeyId)
		if kid == "" || seen[kid] {
			continue
		}
		seen[kid] = true
		out = append(out, domain.GroupKeyBinding{
			GroupID:          groupID,
			UpstreamKeyID:    kid,
			PriorityOverride: in.PriorityOverride,
			WeightOverride:   in.WeightOverride,
		})
	}
	return out
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		trimmed := strings.TrimSpace(s)
		if trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			out = append(out, trimmed)
		}
	}
	return out
}

func toModelPriceView(p *domain.ModelPrice) gen.ModelPriceView {
	src := gen.ModelPriceViewSource(strings.TrimSpace(p.Source))
	if !src.Valid() {
		src = gen.ModelPriceViewSourceManual
	}
	return gen.ModelPriceView{
		Id:               p.ID,
		ModelPattern:     p.ModelPattern,
		Vendor:           p.Vendor,
		InputPerMillion:  p.InputPerMillion,
		OutputPerMillion: p.OutputPerMillion,
		CacheReadRatio:   p.CacheReadRatio,
		CacheWriteRatio:  p.CacheWriteRatio,
		Source:           src,
		UpdatedAt:        p.UpdatedAt,
	}
}

func toModelPriceSyncSettingsView(cfg *domain.ModelPriceSyncSettings) gen.ModelPriceSyncSettingsView {
	if cfg == nil {
		def := domain.DefaultModelPriceSyncSettings()
		cfg = &def
	}
	urlStr := strings.TrimSpace(cfg.CatalogURL)
	if urlStr == "" {
		urlStr = domain.DefaultPricingCatalogURL
	}
	interval := cfg.IntervalMinutes
	if interval < 15 {
		interval = domain.DefaultPricingCatalogIntervalMinutes
	}
	out := gen.ModelPriceSyncSettingsView{
		CatalogUrl:      urlStr,
		AutoSyncEnabled: cfg.AutoSyncEnabled,
		IntervalMinutes: interval,
		LastSyncedAt:    cfg.LastSyncedAt,
	}
	if v := strings.TrimSpace(cfg.CatalogVersion); v != "" {
		out.CatalogVersion = &v
	}
	if r := strings.TrimSpace(cfg.CatalogRefreshedAt); r != "" {
		out.CatalogRefreshedAt = &r
	}
	if cfg.SyncedCount > 0 || cfg.LastSyncStatus == "ok" {
		cnt := cfg.SyncedCount
		out.SyncedCount = &cnt
	}
	st := gen.ModelPriceSyncSettingsViewLastSyncStatus(strings.TrimSpace(cfg.LastSyncStatus))
	if !st.Valid() {
		st = gen.ModelPriceSyncSettingsViewLastSyncStatusEmpty
	}
	if st != gen.ModelPriceSyncSettingsViewLastSyncStatusEmpty {
		out.LastSyncStatus = &st
	}
	if msg := strings.TrimSpace(cfg.LastSyncMessage); msg != "" {
		out.LastSyncMessage = &msg
	}
	return out
}

func (s *Server) toClientKeyView(ck *domain.ClientKey) gen.ClientKeyView {
	curRPM, curTPM := s.rateSnapshot("client_key", ck.ID, ck.RPMLimit, ck.TPMLimit)
	return gen.ClientKeyView{
		Id:                   ck.ID,
		Name:                 ck.Name,
		TokenPrefix:          ck.TokenPrefix,
		AllowedGroupIds:      nonNilStrings(ck.AllowedGroupIDs),
		DefaultGroupId:       ck.DefaultGroupID,
		ModelAllowlist:       nonNilStrings(ck.ModelAllowlist),
		MaxConcurrency:       ck.MaxConcurrency,
		RpmLimit:             ck.RPMLimit,
		TpmLimit:             ck.TPMLimit,
		CurrentRpm:           &curRPM,
		CurrentTpm:           &curTPM,
		Enabled:              ck.Enabled,
		TotalRequests:        int(ck.TotalRequests),
		TotalInputTokens:     int(ck.TotalInputTokens),
		TotalOutputTokens:    int(ck.TotalOutputTokens),
		TotalCacheReadTokens: int(ck.TotalCacheReadTokens),
		LastUsedAt:           ck.LastUsedAt,
		CreatedAt:            ck.CreatedAt,
	}
}

func toErrorRuleView(r *domain.ErrorRule) gen.ErrorRuleView {
	return gen.ErrorRuleView{
		Id:                 r.ID,
		Name:               r.Name,
		Priority:           r.Priority,
		Enabled:            r.Enabled,
		ScopeProtocol:      string(r.ScopeProtocol),
		ScopeUpstreamId:    r.ScopeUpstreamID,
		StatusCodes:        nonNilInts(r.StatusCodes),
		KeywordPattern:     r.KeywordPattern,
		Action:             gen.ErrorRuleAction(r.Action),
		OverrideStatusCode: r.OverrideStatusCode,
		CooldownSeconds:    r.CooldownSeconds,
		UpdatedAt:          r.UpdatedAt,
	}
}

func toRoutingTopologyResponse(snap domain.RoutingTopologySnapshot) gen.RoutingTopologyResponse {
	cm := gen.RoutingTopologyResponseClusterMode(snap.ClusterMode)
	if !cm.Valid() {
		cm = gen.RoutingTopologyResponseClusterModeStandalone
	}
	groups := make([]gen.TopologyGroup, 0, len(snap.Groups))
	for _, g := range snap.Groups {
		activeClients := make([]gen.LiveRouteFlow, 0, len(g.ActiveClients))
		for _, f := range g.ActiveClients {
			activeClients = append(activeClients, toLiveRouteFlowView(f))
		}
		lanes := make([]gen.TopologyLane, 0, len(g.Lanes))
		for _, l := range g.Lanes {
			tier := gen.HealthTier(l.Tier)
			if !tier.Valid() {
				tier = gen.Healthy
			}
			lane := gen.TopologyLane{
				UpstreamId:     l.UpstreamID,
				UpstreamName:   l.UpstreamName,
				Protocol:       gen.Protocol(l.Protocol),
				KeyId:          l.KeyID,
				KeyName:        l.KeyName,
				Enabled:        l.Enabled,
				Tier:           tier,
				HealthScore:    l.HealthScore,
				ActiveInflight: l.ActiveInflight,
				EffectiveLimit: l.EffectiveLimit,
				CostMultiplier: l.CostMultiplier,
				TrafficShare:   l.TrafficShare,
				SuccessCount:   int(l.SuccessCount),
				InflightCount:  int(l.InflightCount),
				ErrorCount:     int(l.ErrorCount),
			}
			if l.LatestFlow != nil {
				lf := toLiveRouteFlowView(*l.LatestFlow)
				lane.LatestFlow = &lf
			}
			lanes = append(lanes, lane)
		}
		groups = append(groups, gen.TopologyGroup{
			GroupId:          g.GroupID,
			GroupSlug:        g.GroupSlug,
			GroupName:        g.GroupName,
			RoutingStrategy:  gen.RoutingStrategy(g.RoutingStrategy),
			EnabledKeyCount:  g.EnabledKeyCount,
			SuccessCount:     int(g.SuccessCount),
			InflightCount:    int(g.InflightCount),
			ErrorCount:       int(g.ErrorCount),
			QueuedCount:      g.QueuedCount,
			FallbackGroupIds: nonNilStrings(g.FallbackGroupIDs),
			ActiveClients:    activeClients,
			Lanes:            lanes,
		})
	}
	recent := make([]gen.LiveRouteFlow, 0, len(snap.RecentFlows))
	for _, f := range snap.RecentFlows {
		recent = append(recent, toLiveRouteFlowView(f))
	}
	return gen.RoutingTopologyResponse{
		GatewayAddr:   snap.GatewayAddr,
		ClusterMode:   cm,
		RedisHealthy:  snap.RedisHealthy,
		TotalSuccess:  int(snap.TotalSuccess),
		TotalInflight: int(snap.TotalInflight),
		TotalErrors:   int(snap.TotalErrors),
		Groups:        groups,
		RecentFlows:   recent,
		GeneratedAt:   snap.GeneratedAt,
	}
}

func toLiveRouteFlowView(f domain.LiveRouteFlow) gen.LiveRouteFlow {
	proto := gen.Protocol(f.InboundProtocol)
	if !proto.Valid() {
		proto = gen.ProtocolOpenaiChat
	}
	st := gen.LiveRouteFlowState(f.State)
	if !st.Valid() {
		st = gen.LiveRouteFlowStateInFlight
	}
	return gen.LiveRouteFlow{
		RequestId:       f.RequestID,
		ClientKeyId:     f.ClientKeyID,
		ClientKeyName:   f.ClientKeyName,
		ClientAgent:     f.ClientAgent,
		InboundProtocol: proto,
		Operation:       f.Operation,
		GroupId:         f.GroupID,
		GroupName:       f.GroupName,
		RequestedModel:  f.RequestedModel,
		UpstreamId:      f.UpstreamID,
		UpstreamName:    f.UpstreamName,
		KeyId:           f.KeyID,
		KeyName:         f.KeyName,
		UpstreamModel:   f.UpstreamModel,
		State:           st,
		StatusCode:      f.StatusCode,
		ElapsedMs:       int(f.ElapsedMs),
		TtftMs:          int(f.TTFTMs),
		StickyHit:       f.StickyHit,
		Switched:        f.Switched,
		StatusSummary:   f.StatusSummary,
		StartedAt:       f.StartedAt,
		UpdatedAt:       f.UpdatedAt,
	}
}

func toRequestLogSummary(l *domain.RequestLog) gen.RequestLogSummary {
	out := gen.RequestLogSummary{
		Id:               l.ID,
		CreatedAt:        l.CreatedAt,
		ClientKeyId:      l.ClientKeyID,
		GroupId:          l.GroupID,
		RoutingStrategy:  gen.RoutingStrategy(l.RoutingStrategy),
		InboundProtocol:  string(l.InboundProtocol),
		UpstreamProtocol: string(l.UpstreamProtocol),
		IsPassthrough:    l.IsPassthrough,
		RequestedModel:   l.RequestedModel,
		UpstreamModel:    l.UpstreamModel,
		UpstreamId:       l.UpstreamID,
		UpstreamKeyId:    l.UpstreamKeyID,
		StatusCode:       l.StatusCode,
		ErrorClass:       string(l.ErrorClass),
		ErrorMessage:     l.ErrorMessage,
		Attempts:         l.Attempts,
		Hedged:           l.Hedged,
		HedgeWon:         l.HedgeWon,
		CacheAffinityHit: l.CacheAffinityHit,
		TtftMs:           int(l.TTFTMs),
		TotalMs:          int(l.TotalMs),
		InputTokens:      int(l.InputTokens),
		OutputTokens:     int(l.OutputTokens),
		CacheReadTokens:  int(l.CacheReadTokens),
		CacheWriteTokens: int(l.CacheWriteTokens),
		EstimatedCostUsd: l.EstimatedCostUSD,
	}
	if l.ClientAgent != "" {
		ca := l.ClientAgent
		out.ClientAgent = &ca
	}
	if l.Operation != "" {
		op := l.Operation
		out.Operation = &op
	}
	if l.RejectStage != "" {
		rs := l.RejectStage
		out.RejectStage = &rs
	}
	return out
}

func toRequestShapeSummary(s *domain.RequestShapeSummary) *gen.RequestShapeSummary {
	if s == nil {
		return nil
	}
	out := &gen.RequestShapeSummary{
		BodyBytes:    s.BodyBytes,
		MessageCount: s.MessageCount,
		Stream:       s.Stream,
	}
	if len(s.TopLevelKeys) > 0 {
		keys := nonNilStrings(s.TopLevelKeys)
		out.TopLevelKeys = &keys
	}
	if len(s.Capabilities) > 0 {
		caps := toGenCapabilities(s.Capabilities)
		out.Capabilities = &caps
	}
	return out
}

func toAttemptRecordSlice(in []domain.AttemptRecord) []gen.AttemptRecord {
	out := make([]gen.AttemptRecord, 0, len(in))
	for _, a := range in {
		rec := gen.AttemptRecord{
			Attempt:       a.Attempt,
			UpstreamId:    a.UpstreamID,
			UpstreamName:  a.UpstreamName,
			KeyId:         a.KeyID,
			KeyName:       a.KeyName,
			UpstreamModel: a.UpstreamModel,
			StatusCode:    a.StatusCode,
			LatencyMs:     int(a.LatencyMs),
			TtftMs:        int(a.TTFTMs),
			HedgedBranch:  a.HedgedBranch,
			Won:           a.Won,
			GateVerdict:   a.GateVerdict,
		}
		if a.GroupID != "" {
			gid := a.GroupID
			rec.GroupId = &gid
		}
		if a.QueuedMs > 0 {
			qm := int(a.QueuedMs)
			rec.QueuedMs = &qm
		}
		if a.SanitizedSignature {
			ss := true
			rec.SanitizedSignature = &ss
		}
		if a.FallbackReason != "" {
			fr := a.FallbackReason
			rec.FallbackReason = &fr
		}
		if a.MatchedErrorRule != "" {
			mr := a.MatchedErrorRule
			rec.MatchedErrorRule = &mr
		}
		if a.ErrorClass != "" {
			ec := string(a.ErrorClass)
			rec.ErrorClass = &ec
		}
		if a.ErrorMessage != "" {
			em := a.ErrorMessage
			rec.ErrorMessage = &em
		}
		if a.Forensics != nil {
			f := &gen.AttemptForensics{}
			if a.Forensics.TargetURL != "" {
				tu := a.Forensics.TargetURL
				f.TargetUrl = &tu
			}
			if len(a.Forensics.RequestHeaders) > 0 {
				rh := nonNilStringMap(a.Forensics.RequestHeaders)
				f.RequestHeaders = &rh
			}
			if len(a.Forensics.ResponseHeaders) > 0 {
				rsh := nonNilStringMap(a.Forensics.ResponseHeaders)
				f.ResponseHeaders = &rsh
			}
			if a.Forensics.RawErrorBody != "" {
				rb := a.Forensics.RawErrorBody
				f.RawErrorBody = &rb
			}
			rec.Forensics = f
		}
		out = append(out, rec)
	}
	return out
}

func toScoreTraceSlice(in []domain.CandidateScoreTrace) []gen.CandidateScoreTrace {
	out := make([]gen.CandidateScoreTrace, 0, len(in))
	for _, t := range in {
		tier := gen.HealthTier(t.Tier)
		if tier == "" {
			tier = gen.Healthy
		}
		item := gen.CandidateScoreTrace{
			Rank:                    t.Rank,
			UpstreamId:              t.UpstreamID,
			UpstreamName:            t.UpstreamName,
			KeyId:                   t.KeyID,
			KeyName:                 t.KeyName,
			UpstreamProtocol:        gen.Protocol(t.UpstreamProtocol),
			UpstreamModel:           t.UpstreamModel,
			IsPassthrough:           t.IsPassthrough,
			Excluded:                t.Excluded,
			Spilled:                 t.Spilled,
			StickyBoosted:           t.StickyBoosted,
			HealthScore:             t.HealthScore,
			Tier:                    tier,
			ActiveInflight:          t.ActiveInflight,
			EffectiveLimit:          t.EffectiveLimit,
			SlowdownFactor:          t.SlowdownFactor,
			EffectiveCostMultiplier: t.EffectiveCostMultiplier,
			EstEffectivePricePerM:   t.EstEffectivePricePerM,
			EstFailureRate:          t.EstFailureRate,
			EstTtftMs:               t.EstTTFTMs,
			EstTps:                  t.EstTPS,
			UtilityMean:             t.UtilityMean,
			UtilityStd:              t.UtilityStd,
			WinProbability:          t.WinProbability,
			Priority:                t.Priority,
			Weight:                  t.Weight,
		}
		if t.ExcludeReason != "" {
			er := t.ExcludeReason
			item.ExcludeReason = &er
		}
		if t.RouteReason != "" {
			rr := t.RouteReason
			item.RouteReason = &rr
		}
		out = append(out, item)
	}
	return out
}

func validateGroupLimits(firstContentTimeoutMs, maxSwitches, outlierMaxEjectionPct int) error {
	if firstContentTimeoutMs < 1000 || firstContentTimeoutMs > 180000 {
		return errors.New("firstContentTimeoutMs must be between 1000 and 180000")
	}
	if maxSwitches < 0 || maxSwitches > 10 {
		return errors.New("maxSwitches must be between 0 and 10")
	}
	if outlierMaxEjectionPct < 1 || outlierMaxEjectionPct > 50 {
		return errors.New("outlierMaxEjectionPct must be between 1 and 50")
	}
	return nil
}

func defaultProbeModel(u *domain.Upstream, k *domain.UpstreamKey) string {
	if u != nil && strings.TrimSpace(u.ProbeModel) != "" {
		return strings.TrimSpace(u.ProbeModel)
	}
	if k != nil {
		for _, m := range k.ModelAllowlist {
			if m != "" && !strings.ContainsAny(m, "*?[") {
				return m
			}
		}
	}
	if u != nil {
		for _, m := range u.SupportedModels {
			if m != "" && !strings.ContainsAny(m, "*?[") {
				return m
			}
		}
		switch u.Protocol {
		case domain.ProtocolAnthropic:
			return "claude-3-5-haiku-latest"
		case domain.ProtocolGemini:
			return "gemini-2.5-flash"
		default:
			return "gpt-4o-mini"
		}
	}
	return "gpt-4o-mini"
}

func operationFromProtocol(p domain.Protocol) string {
	switch p {
	case domain.ProtocolAnthropic:
		return "messages"
	case domain.ProtocolOpenAIChat:
		return "chat"
	case domain.ProtocolOpenAIResponses:
		return "responses"
	case domain.ProtocolGemini:
		return "generate"
	default:
		return "chat"
	}
}

func apiErr(code, message string) gen.ErrorResponseJSONResponse {
	return gen.ErrorResponseJSONResponse{
		Code:    code,
		Message: message,
	}
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
}

func nonNilStringMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefStrings(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

func derefMap(p *map[string]string) map[string]string {
	if p == nil {
		return nil
	}
	return *p
}

func derefBoolDefault(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func derefIntDefault(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

func derefPositiveIntDefault(p *int, def int) int {
	if p == nil || *p <= 0 {
		return def
	}
	return *p
}

func defaultPositiveFloat(p *float64, def float64) float64 {
	if p == nil || *p <= 0 {
		return def
	}
	return *p
}

func derefFloatDefault(p *float64, def float64) float64 {
	if p == nil {
		return def
	}
	return *p
}

func clampNonNegativeInt(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

func derefInts(p *[]int) []int {
	if p == nil {
		return nil
	}
	return *p
}

func nonNilInts(s []int) []int {
	if s == nil {
		return []int{}
	}
	out := make([]int, len(s))
	copy(out, s)
	return out
}

func derefAnyMap(p *map[string]any) map[string]any {
	if p == nil {
		return nil
	}
	return *p
}

func nonNilAnyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func derefStringSliceMap(p *map[string][]string) map[string][]string {
	if p == nil {
		return nil
	}
	return *p
}

func nonNilStringSliceMap(m map[string][]string) map[string][]string {
	out := make(map[string][]string, len(m))
	for k, vals := range m {
		out[k] = nonNilStrings(vals)
	}
	return out
}

func fromGenCapabilities(in *[]gen.Capability) ([]domain.Capability, error) {
	if in == nil || len(*in) == 0 {
		return []domain.Capability{}, nil
	}
	seen := make(map[domain.Capability]bool, len(*in))
	out := make([]domain.Capability, 0, len(*in))
	for _, c := range *in {
		if !c.Valid() {
			return nil, fmt.Errorf("invalid capability %q", c)
		}
		dc := domain.Capability(c)
		if !seen[dc] {
			seen[dc] = true
			out = append(out, dc)
		}
	}
	return out, nil
}

func toGenCapabilities(in []domain.Capability) []gen.Capability {
	if len(in) == 0 {
		return []gen.Capability{}
	}
	out := make([]gen.Capability, 0, len(in))
	for _, c := range in {
		gc := gen.Capability(c)
		if gc.Valid() {
			out = append(out, gc)
		}
	}
	return out
}

func validateKeywordPattern(pattern string) error {
	if len(pattern) >= 2 && strings.HasPrefix(pattern, "/") && strings.HasSuffix(pattern, "/") {
		expr := pattern[1 : len(pattern)-1]
		if _, err := regexp.Compile(expr); err != nil {
			return fmt.Errorf("invalid regex keywordPattern: %w", err)
		}
	}
	return nil
}

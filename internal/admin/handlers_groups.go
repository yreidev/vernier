package admin

import (
	"context"
	"errors"
	"fmt"
	"github.com/yreidev/vernier/internal/admin/gen"
	"github.com/yreidev/vernier/internal/domain"
	"strings"
)

func (s *Server) ListRouteGroups(ctx context.Context, _ gen.ListRouteGroupsRequestObject) (gen.ListRouteGroupsResponseObject, error) {
	groups, err := s.store.ListRouteGroups(ctx)
	if err != nil {
		return nil, err
	}
	upstreams, _ := s.store.ListUpstreams(ctx)
	items := make([]gen.RouteGroupView, 0, len(groups))
	for i := range groups {
		items = append(items, s.toRouteGroupView(&groups[i], upstreams))
	}
	return gen.ListRouteGroups200JSONResponse{Items: items}, nil
}

func (s *Server) CreateRouteGroup(ctx context.Context, request gen.CreateRouteGroupRequestObject) (gen.CreateRouteGroupResponseObject, error) {
	if request.Body == nil {
		return gen.CreateRouteGroup400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "request body is required")}, nil
	}
	b := request.Body
	slug := strings.TrimSpace(b.Slug)
	name := strings.TrimSpace(b.Name)
	if slug == "" || name == "" || !b.RoutingStrategy.Valid() {
		return gen.CreateRouteGroup400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "slug, name, and valid routingStrategy are required")}, nil
	}

	firstContentTimeoutMs := derefIntDefault(b.FirstContentTimeoutMs, 15000)
	maxSwitches := derefIntDefault(b.MaxSwitches, 3)
	outlierMaxEjectionPct := derefIntDefault(b.OutlierMaxEjectionPct, 10)
	if err := validateGroupLimits(firstContentTimeoutMs, maxSwitches, outlierMaxEjectionPct); err != nil {
		return gen.CreateRouteGroup400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
	}

	queuePolicy := domain.QueuePolicyBlock
	if b.QueuePolicy != nil {
		if !b.QueuePolicy.Valid() {
			return gen.CreateRouteGroup400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "invalid queuePolicy")}, nil
		}
		queuePolicy = domain.QueuePolicy(*b.QueuePolicy)
	}

	now := s.nowFn().UTC()
	groupID := domain.NewID("grp")
	g := &domain.RouteGroup{
		ID:                    groupID,
		Slug:                  slug,
		Name:                  name,
		Description:           strings.TrimSpace(derefString(b.Description)),
		RoutingStrategy:       domain.RoutingStrategy(b.RoutingStrategy),
		AllowCrossProtocol:    derefBoolDefault(b.AllowCrossProtocol, true),
		HedgeEnabled:          derefBoolDefault(b.HedgeEnabled, false),
		FirstContentTimeoutMs: firstContentTimeoutMs,
		MaxSwitches:           maxSwitches,
		OutlierMaxEjectionPct: outlierMaxEjectionPct,
		StickyEnabled:         derefBoolDefault(b.StickyEnabled, true),
		ModelAllowlist:        nonNilStrings(derefStrings(b.ModelAllowlist)),
		FallbackGroupIDs:      nonNilStrings(derefStrings(b.FallbackGroupIds)),
		ModelFallbacks:        nonNilStringSliceMap(derefStringSliceMap(b.ModelFallbacks)),
		ContextFallbacks:      nonNilStringMap(derefMap(b.ContextFallbacks)),
		QueuePolicy:           queuePolicy,
		QueueMaxSize:          clampNonNegativeInt(derefIntDefault(b.QueueMaxSize, 128)),
		QueueTimeoutMs:        clampNonNegativeInt(derefIntDefault(b.QueueTimeoutMs, 2000)),
		StickyWaitMs:          clampNonNegativeInt(derefIntDefault(b.StickyWaitMs, 1500)),
		Enabled:               derefBoolDefault(b.Enabled, true),
		Bindings:              fromBindingInputs(groupID, b.Bindings),
		KeyBindings:           fromKeyBindingInputs(groupID, b.KeyBindings),
		KeyBindingsSet:        b.KeyBindings != nil,
		CreatedAt:             now,
		UpdatedAt:             now,
	}

	if err := s.store.CreateRouteGroup(ctx, g); err != nil {
		if errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalidInput) {
			return gen.CreateRouteGroup400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
		}
		return nil, err
	}
	s.reloadRouting(ctx)
	upstreams, _ := s.store.ListUpstreams(ctx)
	return gen.CreateRouteGroup201JSONResponse(s.toRouteGroupView(g, upstreams)), nil
}

func (s *Server) UpdateRouteGroup(ctx context.Context, request gen.UpdateRouteGroupRequestObject) (gen.UpdateRouteGroupResponseObject, error) {
	if request.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", ErrInvalidInput)
	}
	existing, err := s.store.GetRouteGroup(ctx, request.GroupId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.UpdateRouteGroup404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "route group not found")}, nil
		}
		return nil, err
	}

	b := request.Body
	slug := strings.TrimSpace(b.Slug)
	name := strings.TrimSpace(b.Name)
	if slug == "" || name == "" || !b.RoutingStrategy.Valid() {
		return nil, fmt.Errorf("%w: slug, name, and valid routingStrategy are required", ErrInvalidInput)
	}

	firstContentTimeoutMs := existing.FirstContentTimeoutMs
	if b.FirstContentTimeoutMs != nil {
		firstContentTimeoutMs = *b.FirstContentTimeoutMs
	}
	maxSwitches := existing.MaxSwitches
	if b.MaxSwitches != nil {
		maxSwitches = *b.MaxSwitches
	}
	outlierMaxEjectionPct := existing.OutlierMaxEjectionPct
	if b.OutlierMaxEjectionPct != nil {
		outlierMaxEjectionPct = *b.OutlierMaxEjectionPct
	}
	if err := validateGroupLimits(firstContentTimeoutMs, maxSwitches, outlierMaxEjectionPct); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidInput, err.Error())
	}

	now := s.nowFn().UTC()
	existing.Slug = slug
	existing.Name = name
	if b.Description != nil {
		existing.Description = strings.TrimSpace(*b.Description)
	}
	existing.RoutingStrategy = domain.RoutingStrategy(b.RoutingStrategy)
	if b.AllowCrossProtocol != nil {
		existing.AllowCrossProtocol = *b.AllowCrossProtocol
	}
	if b.HedgeEnabled != nil {
		existing.HedgeEnabled = *b.HedgeEnabled
	}
	existing.FirstContentTimeoutMs = firstContentTimeoutMs
	existing.MaxSwitches = maxSwitches
	existing.OutlierMaxEjectionPct = outlierMaxEjectionPct
	if b.StickyEnabled != nil {
		existing.StickyEnabled = *b.StickyEnabled
	}
	if b.ModelAllowlist != nil {
		existing.ModelAllowlist = nonNilStrings(*b.ModelAllowlist)
	}
	if b.FallbackGroupIds != nil {
		existing.FallbackGroupIDs = nonNilStrings(*b.FallbackGroupIds)
	}
	if b.ModelFallbacks != nil {
		existing.ModelFallbacks = nonNilStringSliceMap(*b.ModelFallbacks)
	}
	if b.ContextFallbacks != nil {
		existing.ContextFallbacks = nonNilStringMap(*b.ContextFallbacks)
	}
	if b.QueuePolicy != nil {
		if !b.QueuePolicy.Valid() {
			return nil, fmt.Errorf("%w: invalid queuePolicy", ErrInvalidInput)
		}
		existing.QueuePolicy = domain.QueuePolicy(*b.QueuePolicy)
	} else if existing.QueuePolicy == "" {
		existing.QueuePolicy = domain.QueuePolicyBlock
	}
	if b.QueueMaxSize != nil {
		existing.QueueMaxSize = clampNonNegativeInt(*b.QueueMaxSize)
	}
	if b.QueueTimeoutMs != nil {
		existing.QueueTimeoutMs = clampNonNegativeInt(*b.QueueTimeoutMs)
	}
	if b.StickyWaitMs != nil {
		existing.StickyWaitMs = clampNonNegativeInt(*b.StickyWaitMs)
	}
	if b.Enabled != nil {
		existing.Enabled = *b.Enabled
	}
	if b.Bindings != nil {
		existing.Bindings = fromBindingInputs(existing.ID, b.Bindings)
	}
	if b.KeyBindings != nil {
		existing.KeyBindings = fromKeyBindingInputs(existing.ID, b.KeyBindings)
		existing.KeyBindingsSet = true
	} else {
		existing.KeyBindingsSet = false
	}
	existing.UpdatedAt = now

	if err := s.store.UpdateRouteGroup(ctx, existing); err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.UpdateRouteGroup404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "route group not found")}, nil
		}
		return nil, err
	}
	s.reloadRouting(ctx)
	upstreams, _ := s.store.ListUpstreams(ctx)
	return gen.UpdateRouteGroup200JSONResponse(s.toRouteGroupView(existing, upstreams)), nil
}

func (s *Server) DeleteRouteGroup(ctx context.Context, request gen.DeleteRouteGroupRequestObject) (gen.DeleteRouteGroupResponseObject, error) {
	existing, err := s.store.GetRouteGroup(ctx, request.GroupId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.DeleteRouteGroup400JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "route group not found")}, nil
		}
		return nil, err
	}
	if existing.Slug == "default" {
		return gen.DeleteRouteGroup400JSONResponse{ErrorResponseJSONResponse: apiErr("cannot_delete_default", "the default route group cannot be deleted")}, nil
	}
	if err := s.store.DeleteRouteGroup(ctx, existing.ID); err != nil {
		return gen.DeleteRouteGroup400JSONResponse{ErrorResponseJSONResponse: apiErr("delete_failed", err.Error())}, nil
	}
	s.reloadRouting(ctx)
	return gen.DeleteRouteGroup204Response{}, nil
}

func (s *Server) SimulateRouteGroup(ctx context.Context, request gen.SimulateRouteGroupRequestObject) (gen.SimulateRouteGroupResponseObject, error) {
	if request.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", ErrInvalidInput)
	}
	b := request.Body
	model := strings.TrimSpace(b.Model)
	if model == "" || !b.InboundProtocol.Valid() {
		return nil, fmt.Errorf("%w: model and valid inboundProtocol are required", ErrInvalidInput)
	}

	var group *domain.RouteGroup
	if s.routing != nil {
		if g, ok := s.routing.FindGroup(request.GroupId); ok {
			group = g
		}
	}
	if group == nil && s.store != nil {
		g, err := s.store.GetRouteGroup(ctx, request.GroupId)
		if err != nil {
			return nil, err
		}
		group = g
	}
	if group == nil {
		return nil, fmt.Errorf("%w: route group %s", ErrNotFound, request.GroupId)
	}

	var strategyOverride domain.RoutingStrategy
	if b.StrategyOverride != nil {
		if !b.StrategyOverride.Valid() {
			return nil, fmt.Errorf("%w: invalid strategyOverride", ErrInvalidInput)
		}
		strategyOverride = domain.RoutingStrategy(*b.StrategyOverride)
	}

	estTokens := 2000
	if b.EstimatedInputTokens != nil && *b.EstimatedInputTokens > 0 {
		estTokens = *b.EstimatedInputTokens
	}

	seed := strings.TrimSpace(derefString(b.Seed))
	if seed == "" {
		seed = "sim-" + domain.NewID("seed")
	}

	inbound := domain.Protocol(b.InboundProtocol)
	var candidates []domain.Candidate
	if s.routing != nil {
		candidates = s.routing.ResolveCandidates(group, model, inbound)
	}

	var sticky *domain.AffinityMatch
	if group.StickyEnabled && s.sessions != nil && b.SessionKey != nil && strings.TrimSpace(*b.SessionKey) != "" {
		sk := strings.TrimSpace(*b.SessionKey)
		vendor := domain.VendorFromProtocol(inbound)
		if s.routing != nil {
			if price := s.routing.MatchPrice(model); price.Vendor != "" {
				vendor = price.Vendor
			}
		}
		lookup := domain.AffinityLookup{
			ScopeID:              group.ID + ":" + model,
			ExplicitSessionID:    sk,
			Vendor:               vendor,
			Model:                model,
			ChainFingerprints:    []string{sk},
			EstimatedInputTokens: estTokens,
		}
		if strings.HasPrefix(sk, "resp_") {
			lookup.PreviousResponseID = sk
		}
		if m, ok := s.sessions.ResolveAffinity(lookup); ok {
			sticky = &m
		}
	}

	reqCaps, capErr := fromGenCapabilities(b.RequiredCapabilities)
	if capErr != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidInput, capErr.Error())
	}

	var rateUsage map[string]domain.RateUsageSnapshot
	if s.rateLimiter != nil && len(candidates) > 0 {
		rateUsage = make(map[string]domain.RateUsageSnapshot, len(candidates))
		for _, c := range candidates {
			if c.Key == nil {
				continue
			}
			if _, exists := rateUsage[c.Key.ID]; !exists {
				rateUsage[c.Key.ID] = s.rateLimiter.Snapshot("upstream_key", c.Key.ID, c.Key.RPMLimit, c.Key.TPMLimit)
			}
		}
	}

	var planRes domain.PlanResult
	if s.scheduler != nil {
		planRes = s.scheduler.Plan(domain.PlanRequest{
			Group:                group,
			StrategyOverride:     strategyOverride,
			InboundProtocol:      inbound,
			RequestedModel:       model,
			Operation:            operationFromProtocol(inbound),
			Candidates:           candidates,
			Sticky:               sticky,
			EstimatedInputTokens: estTokens,
			RequiredCapabilities: reqCaps,
			RateUsage:            rateUsage,
			Seed:                 seed,
			Now:                  s.nowFn(),
		})
	} else {
		eff := group.RoutingStrategy
		if strategyOverride != "" {
			eff = strategyOverride
		}
		planRes = domain.PlanResult{EffectiveStrategy: eff}
	}

	resp := gen.SimulateRouteResponse{
		GroupId:           group.ID,
		EffectiveStrategy: gen.RoutingStrategy(planRes.EffectiveStrategy),
		Candidates:        toScoreTraceSlice(planRes.Traces),
	}
	if planRes.StickyUsed && sticky != nil && sticky.KeyID != "" {
		keyID := sticky.KeyID
		ret := planRes.StickyRetention
		if ret == 0 {
			ret = sticky.EstRetention
		}
		resp.StickyCandidateKeyId = &keyID
		resp.StickyRetention = &ret
	}

	return gen.SimulateRouteGroup200JSONResponse(resp), nil
}

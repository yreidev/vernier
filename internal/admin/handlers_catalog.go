package admin

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/yreidev/vernier/internal/admin/gen"
	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/upstreamsync"
)

func (s *Server) ListErrorRules(ctx context.Context, _ gen.ListErrorRulesRequestObject) (gen.ListErrorRulesResponseObject, error) {
	rules, err := s.store.ListErrorRules(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]gen.ErrorRuleView, 0, len(rules))
	for i := range rules {
		items = append(items, toErrorRuleView(&rules[i]))
	}
	return gen.ListErrorRules200JSONResponse{Items: items}, nil
}

func (s *Server) CreateErrorRule(ctx context.Context, request gen.CreateErrorRuleRequestObject) (gen.CreateErrorRuleResponseObject, error) {
	if request.Body == nil {
		return gen.CreateErrorRule400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "request body is required")}, nil
	}
	b := request.Body
	name := strings.TrimSpace(b.Name)
	if name == "" || !b.Action.Valid() {
		return gen.CreateErrorRule400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "name and valid action are required")}, nil
	}
	scopeProto := strings.TrimSpace(derefString(b.ScopeProtocol))
	if scopeProto != "" && !gen.Protocol(scopeProto).Valid() {
		return gen.CreateErrorRule400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "invalid scopeProtocol")}, nil
	}
	kwPattern := strings.TrimSpace(derefString(b.KeywordPattern))
	if err := validateKeywordPattern(kwPattern); err != nil {
		return gen.CreateErrorRule400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
	}

	now := s.nowFn().UTC()
	rule := &domain.ErrorRule{
		ID:                 domain.NewID("er"),
		Name:               name,
		Priority:           derefIntDefault(b.Priority, 100),
		Enabled:            derefBoolDefault(b.Enabled, true),
		ScopeProtocol:      domain.Protocol(scopeProto),
		ScopeUpstreamID:    strings.TrimSpace(derefString(b.ScopeUpstreamId)),
		StatusCodes:        nonNilInts(derefInts(b.StatusCodes)),
		KeywordPattern:     kwPattern,
		Action:             domain.ErrorRuleAction(b.Action),
		OverrideStatusCode: clampNonNegativeInt(derefIntDefault(b.OverrideStatusCode, 0)),
		CooldownSeconds:    clampNonNegativeInt(derefIntDefault(b.CooldownSeconds, 0)),
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	if err := s.store.CreateErrorRule(ctx, rule); err != nil {
		if errors.Is(err, ErrInvalidInput) || errors.Is(err, ErrConflict) {
			return gen.CreateErrorRule400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
		}
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.CreateErrorRule201JSONResponse(toErrorRuleView(rule)), nil
}

func (s *Server) UpdateErrorRule(ctx context.Context, request gen.UpdateErrorRuleRequestObject) (gen.UpdateErrorRuleResponseObject, error) {
	if request.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", ErrInvalidInput)
	}
	existing, err := s.store.GetErrorRule(ctx, request.RuleId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.UpdateErrorRule404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "error rule not found")}, nil
		}
		return nil, err
	}

	b := request.Body
	name := strings.TrimSpace(b.Name)
	if name == "" || !b.Action.Valid() {
		return nil, fmt.Errorf("%w: name and valid action are required", ErrInvalidInput)
	}
	if b.ScopeProtocol != nil {
		sp := strings.TrimSpace(*b.ScopeProtocol)
		if sp != "" && !gen.Protocol(sp).Valid() {
			return nil, fmt.Errorf("%w: invalid scopeProtocol", ErrInvalidInput)
		}
		existing.ScopeProtocol = domain.Protocol(sp)
	}
	if b.KeywordPattern != nil {
		kw := strings.TrimSpace(*b.KeywordPattern)
		if err := validateKeywordPattern(kw); err != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidInput, err.Error())
		}
		existing.KeywordPattern = kw
	}

	existing.Name = name
	existing.Action = domain.ErrorRuleAction(b.Action)
	if b.Priority != nil {
		existing.Priority = *b.Priority
	}
	if b.Enabled != nil {
		existing.Enabled = *b.Enabled
	}
	if b.ScopeUpstreamId != nil {
		existing.ScopeUpstreamID = strings.TrimSpace(*b.ScopeUpstreamId)
	}
	if b.StatusCodes != nil {
		existing.StatusCodes = nonNilInts(*b.StatusCodes)
	}
	if b.OverrideStatusCode != nil {
		existing.OverrideStatusCode = clampNonNegativeInt(*b.OverrideStatusCode)
	}
	if b.CooldownSeconds != nil {
		existing.CooldownSeconds = clampNonNegativeInt(*b.CooldownSeconds)
	}
	existing.UpdatedAt = s.nowFn().UTC()

	if err := s.store.UpdateErrorRule(ctx, existing); err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.UpdateErrorRule404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "error rule not found")}, nil
		}
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.UpdateErrorRule200JSONResponse(toErrorRuleView(existing)), nil
}

func (s *Server) DeleteErrorRule(ctx context.Context, request gen.DeleteErrorRuleRequestObject) (gen.DeleteErrorRuleResponseObject, error) {
	if err := s.store.DeleteErrorRule(ctx, request.RuleId); err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.DeleteErrorRule404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "error rule not found")}, nil
		}
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.DeleteErrorRule204Response{}, nil
}

func (s *Server) ListModelPrices(ctx context.Context, _ gen.ListModelPricesRequestObject) (gen.ListModelPricesResponseObject, error) {
	prices, err := s.store.ListModelPrices(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]gen.ModelPriceView, 0, len(prices))
	for i := range prices {
		items = append(items, toModelPriceView(&prices[i]))
	}
	return gen.ListModelPrices200JSONResponse{Items: items}, nil
}

func (s *Server) UpsertModelPrice(ctx context.Context, request gen.UpsertModelPriceRequestObject) (gen.UpsertModelPriceResponseObject, error) {
	if request.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", ErrInvalidInput)
	}
	b := request.Body
	pattern := strings.TrimSpace(b.ModelPattern)
	if pattern == "" || !b.Vendor.Valid() {
		return nil, fmt.Errorf("%w: modelPattern and valid vendor are required", ErrInvalidInput)
	}
	if b.InputPerMillion < 0 || b.OutputPerMillion < 0 {
		return nil, fmt.Errorf("%w: prices must be non-negative", ErrInvalidInput)
	}

	p := &domain.ModelPrice{
		ID:               domain.NewID("mp"),
		ModelPattern:     pattern,
		Vendor:           string(b.Vendor),
		InputPerMillion:  b.InputPerMillion,
		OutputPerMillion: b.OutputPerMillion,
		CacheReadRatio:   derefFloatDefault(b.CacheReadRatio, 0.1),
		CacheWriteRatio:  derefFloatDefault(b.CacheWriteRatio, 1.25),
		Source:           domain.ModelPriceSourceManual,
		UpdatedAt:        s.nowFn().UTC(),
	}
	if err := s.store.UpsertModelPrice(ctx, p); err != nil {
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.UpsertModelPrice200JSONResponse(toModelPriceView(p)), nil
}

func (s *Server) DeleteModelPrice(ctx context.Context, request gen.DeleteModelPriceRequestObject) (gen.DeleteModelPriceResponseObject, error) {
	if err := s.store.DeleteModelPrice(ctx, request.PriceId); err != nil {
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.DeleteModelPrice204Response{}, nil
}

func (s *Server) GetModelPriceSyncSettings(ctx context.Context, _ gen.GetModelPriceSyncSettingsRequestObject) (gen.GetModelPriceSyncSettingsResponseObject, error) {
	cfg, err := s.store.GetModelPriceSyncSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetModelPriceSyncSettings200JSONResponse(toModelPriceSyncSettingsView(cfg)), nil
}

func (s *Server) UpdateModelPriceSyncSettings(ctx context.Context, request gen.UpdateModelPriceSyncSettingsRequestObject) (gen.UpdateModelPriceSyncSettingsResponseObject, error) {
	if request.Body == nil {
		return gen.UpdateModelPriceSyncSettings400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "request body is required")}, nil
	}
	b := request.Body
	catalogURL := strings.TrimSpace(b.CatalogUrl)
	if catalogURL == "" {
		catalogURL = domain.DefaultPricingCatalogURL
	}
	parsed, err := url.Parse(catalogURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return gen.UpdateModelPriceSyncSettings400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "catalogUrl 必须是有效的 http/https 地址")}, nil
	}
	interval := b.IntervalMinutes
	if interval <= 0 {
		interval = domain.DefaultPricingCatalogIntervalMinutes
	}
	if interval < 15 || interval > 10080 {
		return gen.UpdateModelPriceSyncSettings400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "intervalMinutes 必须在 15 到 10080 之间")}, nil
	}

	saved, saveErr := s.store.SaveModelPriceSyncSettings(ctx, &domain.ModelPriceSyncSettings{
		CatalogURL:      catalogURL,
		AutoSyncEnabled: b.AutoSyncEnabled,
		IntervalMinutes: interval,
	})
	if saveErr != nil {
		if errors.Is(saveErr, ErrInvalidInput) {
			return gen.UpdateModelPriceSyncSettings400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", saveErr.Error())}, nil
		}
		return nil, saveErr
	}
	return gen.UpdateModelPriceSyncSettings200JSONResponse(toModelPriceSyncSettingsView(saved)), nil
}

func (s *Server) SyncModelPricesNow(ctx context.Context, _ gen.SyncModelPricesNowRequestObject) (gen.SyncModelPricesNowResponseObject, error) {
	if s.sync == nil {
		return gen.SyncModelPricesNow502JSONResponse(gen.ApiError{
			Code:    "sync_unavailable",
			Message: "pricing catalog sync service not configured",
		}), nil
	}
	res, err := s.sync.SyncPricingCatalog(ctx)
	if err != nil {
		if errors.Is(err, upstreamsync.ErrInvalidInput) || errors.Is(err, ErrInvalidInput) {
			return gen.SyncModelPricesNow400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
		}
		return gen.SyncModelPricesNow502JSONResponse(gen.ApiError{
			Code:    "catalog_sync_failed",
			Message: err.Error(),
		}), nil
	}
	return gen.SyncModelPricesNow200JSONResponse{
		UpsertedCount:      res.UpsertedCount,
		RemovedCount:       res.RemovedCount,
		SkippedManualCount: res.SkippedManualCount,
		Settings:           toModelPriceSyncSettingsView(&res.Settings),
	}, nil
}

// --- Client Keys ---

func (s *Server) ListClientKeys(ctx context.Context, _ gen.ListClientKeysRequestObject) (gen.ListClientKeysResponseObject, error) {
	keys, err := s.store.ListClientKeys(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]gen.ClientKeyView, 0, len(keys))
	for i := range keys {
		items = append(items, s.toClientKeyView(&keys[i]))
	}
	return gen.ListClientKeys200JSONResponse{Items: items}, nil
}

func (s *Server) CreateClientKey(ctx context.Context, request gen.CreateClientKeyRequestObject) (gen.CreateClientKeyResponseObject, error) {
	if request.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", ErrInvalidInput)
	}
	b := request.Body
	name := strings.TrimSpace(b.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}

	plaintext, tokPrefix, tokHash, err := domain.GenerateClientToken()
	if err != nil {
		return nil, err
	}

	now := s.nowFn().UTC()
	ck := &domain.ClientKey{
		ID:              domain.NewID("ck"),
		Name:            name,
		TokenHash:       tokHash,
		TokenPrefix:     tokPrefix,
		AllowedGroupIDs: nonNilStrings(derefStrings(b.AllowedGroupIds)),
		DefaultGroupID:  strings.TrimSpace(derefString(b.DefaultGroupId)),
		ModelAllowlist:  nonNilStrings(derefStrings(b.ModelAllowlist)),
		MaxConcurrency:  derefIntDefault(b.MaxConcurrency, 0),
		RPMLimit:        clampNonNegativeInt(derefIntDefault(b.RpmLimit, 0)),
		TPMLimit:        clampNonNegativeInt(derefIntDefault(b.TpmLimit, 0)),
		Enabled:         derefBoolDefault(b.Enabled, true),
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	if err := s.store.CreateClientKey(ctx, ck); err != nil {
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.CreateClientKey201JSONResponse{
		Key:            s.toClientKeyView(ck),
		PlaintextToken: plaintext,
	}, nil
}

func (s *Server) UpdateClientKey(ctx context.Context, request gen.UpdateClientKeyRequestObject) (gen.UpdateClientKeyResponseObject, error) {
	if request.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", ErrInvalidInput)
	}
	existing, err := s.store.GetClientKey(ctx, request.ClientKeyId)
	if err != nil {
		return nil, err
	}

	b := request.Body
	name := strings.TrimSpace(b.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}

	existing.Name = name
	if b.AllowedGroupIds != nil {
		existing.AllowedGroupIDs = nonNilStrings(*b.AllowedGroupIds)
	}
	if b.DefaultGroupId != nil {
		existing.DefaultGroupID = strings.TrimSpace(*b.DefaultGroupId)
	}
	if b.ModelAllowlist != nil {
		existing.ModelAllowlist = nonNilStrings(*b.ModelAllowlist)
	}
	if b.MaxConcurrency != nil {
		existing.MaxConcurrency = *b.MaxConcurrency
	}
	if b.RpmLimit != nil {
		existing.RPMLimit = clampNonNegativeInt(*b.RpmLimit)
	}
	if b.TpmLimit != nil {
		existing.TPMLimit = clampNonNegativeInt(*b.TpmLimit)
	}
	if b.Enabled != nil {
		existing.Enabled = *b.Enabled
	}
	existing.UpdatedAt = s.nowFn().UTC()

	if err := s.store.UpdateClientKey(ctx, existing); err != nil {
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.UpdateClientKey200JSONResponse(s.toClientKeyView(existing)), nil
}

func (s *Server) DeleteClientKey(ctx context.Context, request gen.DeleteClientKeyRequestObject) (gen.DeleteClientKeyResponseObject, error) {
	if err := s.store.DeleteClientKey(ctx, request.ClientKeyId); err != nil {
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.DeleteClientKey204Response{}, nil
}

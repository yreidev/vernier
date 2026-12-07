package admin

import (
	"context"
	"errors"
	"fmt"
	"github.com/yreidev/vernier/internal/admin/gen"
	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/upstreamsync"
	"strings"
)

func (s *Server) ListUpstreams(ctx context.Context, _ gen.ListUpstreamsRequestObject) (gen.ListUpstreamsResponseObject, error) {
	upstreams, err := s.store.ListUpstreams(ctx)
	if err != nil {
		return nil, err
	}
	now := s.nowFn()
	items := make([]gen.UpstreamView, 0, len(upstreams))
	for i := range upstreams {
		items = append(items, s.toUpstreamView(&upstreams[i], now))
	}
	return gen.ListUpstreams200JSONResponse{Items: items}, nil
}

func (s *Server) CreateUpstream(ctx context.Context, request gen.CreateUpstreamRequestObject) (gen.CreateUpstreamResponseObject, error) {
	if request.Body == nil {
		return gen.CreateUpstream400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "request body is required")}, nil
	}
	b := request.Body
	name := strings.TrimSpace(b.Name)
	baseURL := strings.TrimRight(strings.TrimSpace(b.BaseUrl), "/")
	if name == "" || baseURL == "" || !b.Protocol.Valid() {
		return gen.CreateUpstream400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "name, valid protocol, and baseUrl are required")}, nil
	}

	upstreamType := domain.UpstreamTypeAuto
	if b.UpstreamType != nil {
		if !b.UpstreamType.Valid() {
			return gen.CreateUpstream400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "invalid upstreamType")}, nil
		}
		upstreamType = domain.UpstreamType(*b.UpstreamType)
	}

	mgmtToken := strings.TrimSpace(derefString(b.MgmtToken))
	mgmtHint := ""
	if mgmtToken != "" {
		mgmtHint = domain.MaskSecret(mgmtToken)
	}
	syncCfg := applySyncConfigInput(domain.DefaultUpstreamSyncConfig(), b.SyncConfig)
	balCfg := applyBalanceConfigInput(domain.DefaultUpstreamBalanceConfig(), b.BalanceConfig)

	disabledCaps, err := fromGenCapabilities(b.DisabledCapabilities)
	if err != nil {
		return gen.CreateUpstream400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
	}

	now := s.nowFn().UTC()
	u := &domain.Upstream{
		ID:                   domain.NewID("up"),
		Name:                 name,
		Protocol:             domain.Protocol(b.Protocol),
		BaseURL:              baseURL,
		ProxyURL:             strings.TrimSpace(derefString(b.ProxyUrl)),
		AuthHeader:           strings.TrimSpace(derefString(b.AuthHeader)),
		ExtraHeaders:         nonNilStringMap(derefMap(b.ExtraHeaders)),
		CostMultiplier:       defaultPositiveFloat(b.CostMultiplier, 1.0),
		DefaultPriority:      derefIntDefault(b.DefaultPriority, 100),
		DefaultWeight:        derefPositiveIntDefault(b.DefaultWeight, 100),
		SupportedModels:      nonNilStrings(derefStrings(b.SupportedModels)),
		ModelAliases:         nonNilStringMap(derefMap(b.ModelAliases)),
		ProbeModel:           strings.TrimSpace(derefString(b.ProbeModel)),
		ParamOverrides:       nonNilAnyMap(derefAnyMap(b.ParamOverrides)),
		ParamDeletes:         nonNilStrings(derefStrings(b.ParamDeletes)),
		HeaderOverrides:      nonNilStringMap(derefMap(b.HeaderOverrides)),
		HeaderDeletes:        nonNilStrings(derefStrings(b.HeaderDeletes)),
		DisabledCapabilities: disabledCaps,
		UpstreamType:         upstreamType,
		MgmtUserID:           strings.TrimSpace(derefString(b.MgmtUserId)),
		MgmtTokenPlain:       mgmtToken,
		MgmtTokenHint:        mgmtHint,
		SyncConfig:           syncCfg,
		BalanceConfig:        balCfg,
		BalanceConfigSet:     true,
		Enabled:              derefBoolDefault(b.Enabled, true),
		CreatedAt:            now,
		UpdatedAt:            now,
	}

	if err := s.store.CreateUpstream(ctx, u); err != nil {
		if errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalidInput) {
			return gen.CreateUpstream400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
		}
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.CreateUpstream201JSONResponse(s.toUpstreamView(u, now)), nil
}

func (s *Server) UpdateUpstream(ctx context.Context, request gen.UpdateUpstreamRequestObject) (gen.UpdateUpstreamResponseObject, error) {
	if request.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", ErrInvalidInput)
	}
	existing, err := s.store.GetUpstream(ctx, request.UpstreamId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.UpdateUpstream404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "upstream not found")}, nil
		}
		return nil, err
	}

	b := request.Body
	name := strings.TrimSpace(b.Name)
	baseURL := strings.TrimRight(strings.TrimSpace(b.BaseUrl), "/")
	if name == "" || baseURL == "" || !b.Protocol.Valid() {
		return nil, fmt.Errorf("%w: name, valid protocol, and baseUrl are required", ErrInvalidInput)
	}
	if b.UpstreamType != nil && !b.UpstreamType.Valid() {
		return nil, fmt.Errorf("%w: invalid upstreamType", ErrInvalidInput)
	}

	now := s.nowFn().UTC()
	existing.Name = name
	existing.Protocol = domain.Protocol(b.Protocol)
	existing.BaseURL = baseURL
	if b.ProxyUrl != nil {
		existing.ProxyURL = strings.TrimSpace(*b.ProxyUrl)
	}
	if b.AuthHeader != nil {
		existing.AuthHeader = strings.TrimSpace(*b.AuthHeader)
	}
	if b.ExtraHeaders != nil {
		existing.ExtraHeaders = nonNilStringMap(*b.ExtraHeaders)
	}
	if b.CostMultiplier != nil && *b.CostMultiplier > 0 {
		existing.CostMultiplier = *b.CostMultiplier
	} else if existing.CostMultiplier <= 0 {
		existing.CostMultiplier = 1.0
	}
	if b.DefaultPriority != nil {
		existing.DefaultPriority = *b.DefaultPriority
	}
	if b.DefaultWeight != nil && *b.DefaultWeight > 0 {
		existing.DefaultWeight = *b.DefaultWeight
	}
	if b.SupportedModels != nil {
		existing.SupportedModels = nonNilStrings(*b.SupportedModels)
	}
	if b.ModelAliases != nil {
		existing.ModelAliases = nonNilStringMap(*b.ModelAliases)
	}
	if b.ProbeModel != nil {
		existing.ProbeModel = strings.TrimSpace(*b.ProbeModel)
	}
	if b.ParamOverrides != nil {
		existing.ParamOverrides = nonNilAnyMap(*b.ParamOverrides)
	}
	if b.ParamDeletes != nil {
		existing.ParamDeletes = nonNilStrings(*b.ParamDeletes)
	}
	if b.HeaderOverrides != nil {
		existing.HeaderOverrides = nonNilStringMap(*b.HeaderOverrides)
	}
	if b.HeaderDeletes != nil {
		existing.HeaderDeletes = nonNilStrings(*b.HeaderDeletes)
	}
	if b.DisabledCapabilities != nil {
		caps, capErr := fromGenCapabilities(b.DisabledCapabilities)
		if capErr != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidInput, capErr.Error())
		}
		existing.DisabledCapabilities = caps
	}
	if b.UpstreamType != nil {
		existing.UpstreamType = domain.UpstreamType(*b.UpstreamType)
	} else if existing.UpstreamType == "" {
		existing.UpstreamType = domain.UpstreamTypeAuto
	}
	if b.MgmtUserId != nil {
		existing.MgmtUserID = strings.TrimSpace(*b.MgmtUserId)
	}
	if b.ClearMgmtToken != nil && *b.ClearMgmtToken {
		existing.ClearMgmtToken = true
		existing.MgmtTokenPlain = ""
		existing.MgmtTokenHint = ""
	} else if b.MgmtToken != nil && strings.TrimSpace(*b.MgmtToken) != "" {
		tok := strings.TrimSpace(*b.MgmtToken)
		existing.ClearMgmtToken = false
		existing.MgmtTokenPlain = tok
		existing.MgmtTokenHint = domain.MaskSecret(tok)
	} else {
		existing.ClearMgmtToken = false
		existing.MgmtTokenPlain = ""
	}
	existing.SyncConfig = applySyncConfigInput(existing.SyncConfig, b.SyncConfig)
	if b.BalanceConfig != nil {
		existing.BalanceConfig = applyBalanceConfigInput(existing.BalanceConfig, b.BalanceConfig)
		existing.BalanceConfigSet = true
	}
	if b.Enabled != nil {
		existing.Enabled = *b.Enabled
	}
	existing.UpdatedAt = now

	if err := s.store.UpdateUpstream(ctx, existing); err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.UpdateUpstream404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "upstream not found")}, nil
		}
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.UpdateUpstream200JSONResponse(s.toUpstreamView(existing, now)), nil
}

func (s *Server) DeleteUpstream(ctx context.Context, request gen.DeleteUpstreamRequestObject) (gen.DeleteUpstreamResponseObject, error) {
	if err := s.store.DeleteUpstream(ctx, request.UpstreamId); err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.DeleteUpstream404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "upstream not found")}, nil
		}
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.DeleteUpstream204Response{}, nil
}

func (s *Server) FetchModelsPreview(ctx context.Context, request gen.FetchModelsPreviewRequestObject) (gen.FetchModelsPreviewResponseObject, error) {
	if request.Body == nil {
		return gen.FetchModelsPreview400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "request body is required")}, nil
	}
	if s.sync == nil {
		return gen.FetchModelsPreview502JSONResponse(gen.ApiError{Code: "upstream_unavailable", Message: "upstream sync service not configured"}), nil
	}

	b := request.Body
	var proto domain.Protocol
	if b.Protocol != nil {
		if !b.Protocol.Valid() {
			return gen.FetchModelsPreview400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "invalid protocol")}, nil
		}
		proto = domain.Protocol(*b.Protocol)
	}

	res, err := s.sync.FetchModelsPreview(ctx, upstreamsync.FetchModelsPreviewInput{
		UpstreamID:   derefString(b.UpstreamId),
		KeyID:        derefString(b.KeyId),
		Protocol:     proto,
		BaseURL:      derefString(b.BaseUrl),
		ProxyURL:     derefString(b.ProxyUrl),
		AuthHeader:   derefString(b.AuthHeader),
		ExtraHeaders: derefMap(b.ExtraHeaders),
		Secret:       derefString(b.Secret),
	})
	if err != nil {
		if errors.Is(err, upstreamsync.ErrInvalidInput) || errors.Is(err, ErrInvalidInput) {
			return gen.FetchModelsPreview400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
		}
		return gen.FetchModelsPreview502JSONResponse(gen.ApiError{Code: "fetch_models_failed", Message: err.Error()}), nil
	}

	return gen.FetchModelsPreview200JSONResponse{
		Models: nonNilStrings(res.Models),
		Source: res.Source,
	}, nil
}

func (s *Server) SyncUpstreamModels(ctx context.Context, request gen.SyncUpstreamModelsRequestObject) (gen.SyncUpstreamModelsResponseObject, error) {
	if s.ops == nil {
		return gen.SyncUpstreamModels502JSONResponse{ErrorResponseJSONResponse: apiErr("upstream_unavailable", "model sync service not configured")}, nil
	}

	upstream, err := s.store.GetUpstream(ctx, request.UpstreamId)
	if err != nil {
		return gen.SyncUpstreamModels502JSONResponse{ErrorResponseJSONResponse: apiErr("upstream_not_found", "upstream not found")}, nil
	}

	secret := ""
	for _, k := range upstream.Keys {
		if k.Enabled && k.SecretPlain != "" {
			secret = k.SecretPlain
			break
		}
	}
	if secret == "" {
		for _, k := range upstream.Keys {
			if k.SecretPlain != "" {
				secret = k.SecretPlain
				break
			}
		}
	}
	if secret == "" && s.routing != nil {
		for _, k := range upstream.Keys {
			if _, rk, ok := s.routing.FindUpstreamKey(k.ID); ok && rk != nil && rk.SecretPlain != "" {
				secret = rk.SecretPlain
				break
			}
		}
	}
	if secret == "" {
		return gen.SyncUpstreamModels502JSONResponse{ErrorResponseJSONResponse: apiErr("no_upstream_key", "no upstream API key configured to query /v1/models")}, nil
	}

	models, err := s.ops.SyncModels(ctx, upstream, secret)
	if err != nil {
		return gen.SyncUpstreamModels502JSONResponse{ErrorResponseJSONResponse: apiErr("sync_failed", err.Error())}, nil
	}
	models = nonNilStrings(models)
	upstream.SupportedModels = models
	upstream.ClearMgmtToken = false
	upstream.MgmtTokenPlain = ""
	upstream.UpdatedAt = s.nowFn().UTC()
	if err := s.store.UpdateUpstream(ctx, upstream); err != nil {
		return nil, err
	}
	s.reloadRouting(ctx)

	return gen.SyncUpstreamModels200JSONResponse{
		UpstreamId:  upstream.ID,
		Models:      models,
		SyncedCount: len(models),
	}, nil
}

func (s *Server) SyncUpstreamAllRatios(ctx context.Context, request gen.SyncUpstreamAllRatiosRequestObject) (gen.SyncUpstreamAllRatiosResponseObject, error) {
	if s.sync == nil {
		return nil, errors.New("upstream sync service not configured")
	}
	res, err := s.sync.ProbeAndSyncUpstreamRatios(ctx, request.UpstreamId)
	if err != nil {
		if errors.Is(err, upstreamsync.ErrNotFound) || errors.Is(err, ErrNotFound) {
			return gen.SyncUpstreamAllRatios404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "upstream not found")}, nil
		}
		return nil, err
	}

	now := s.nowFn()
	results := make([]gen.SyncKeyRatioResponse, 0, len(res.Results))
	for i := range res.Results {
		results = append(results, s.toSyncKeyRatioResponse(ctx, &res.Results[i], now))
	}
	if res.SyncedCount > 0 {
		s.reloadRouting(ctx)
	}

	return gen.SyncUpstreamAllRatios200JSONResponse{
		UpstreamId:   res.UpstreamID,
		TotalKeys:    res.TotalKeys,
		SyncedCount:  res.SyncedCount,
		SkippedCount: res.SkippedCount,
		Results:      results,
	}, nil
}

func (s *Server) PreviewNewApiGroups(ctx context.Context, request gen.PreviewNewApiGroupsRequestObject) (gen.PreviewNewApiGroupsResponseObject, error) {
	if s.sync == nil {
		return gen.PreviewNewApiGroups502JSONResponse(gen.ApiError{Code: "upstream_unavailable", Message: "upstream sync service not configured"}), nil
	}

	var in upstreamsync.NewAPIPreviewInput
	if request.Body != nil {
		in.MgmtUserID = derefString(request.Body.MgmtUserId)
		in.MgmtToken = derefString(request.Body.MgmtToken)
		in.SaveCredentials = derefBoolDefault(request.Body.SaveCredentials, false)
	}

	res, err := s.sync.PreviewNewAPIGroups(ctx, request.UpstreamId, in)
	if err != nil {
		switch {
		case errors.Is(err, upstreamsync.ErrNotFound) || errors.Is(err, ErrNotFound):
			return nil, ErrNotFound
		case errors.Is(err, upstreamsync.ErrInvalidInput) || errors.Is(err, ErrInvalidInput):
			return gen.PreviewNewApiGroups400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
		default:
			return gen.PreviewNewApiGroups502JSONResponse(gen.ApiError{Code: "newapi_preview_failed", Message: err.Error()}), nil
		}
	}

	groups := make([]gen.NewApiGroupPreviewItem, 0, len(res.Groups))
	for _, g := range res.Groups {
		protos := make([]gen.Protocol, 0, len(g.DetectedProtocols))
		for _, p := range g.DetectedProtocols {
			protos = append(protos, gen.Protocol(p))
		}
		item := gen.NewApiGroupPreviewItem{
			Name:              g.Name,
			Description:       g.Description,
			Ratio:             g.Ratio,
			IsAuto:            g.IsAuto,
			ModelCount:        g.ModelCount,
			Models:            nonNilStrings(g.Models),
			DetectedProtocols: protos,
			Action:            gen.NewApiGroupPreviewItemAction(g.Action),
		}
		if g.ManagedKeyID != "" {
			mk := g.ManagedKeyID
			item.ManagedKeyId = &mk
		}
		if g.AdoptableTokenID != nil {
			tid := int(*g.AdoptableTokenID)
			item.AdoptableTokenId = &tid
		}
		if g.AdoptableTokenName != "" {
			tn := g.AdoptableTokenName
			item.AdoptableTokenName = &tn
		}
		groups = append(groups, item)
	}

	resp := gen.NewApiPreviewResponse{
		UpstreamId: res.UpstreamID,
		Groups:     groups,
	}
	if res.DefaultUserGroup != "" {
		dg := res.DefaultUserGroup
		resp.DefaultUserGroup = &dg
	}
	return gen.PreviewNewApiGroups200JSONResponse(resp), nil
}

func (s *Server) SyncNewApiGroups(ctx context.Context, request gen.SyncNewApiGroupsRequestObject) (gen.SyncNewApiGroupsResponseObject, error) {
	if request.Body == nil || len(request.Body.Groups) == 0 {
		return gen.SyncNewApiGroups400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "groups selection is required")}, nil
	}
	if s.sync == nil {
		return gen.SyncNewApiGroups502JSONResponse(gen.ApiError{Code: "upstream_unavailable", Message: "upstream sync service not configured"}), nil
	}

	b := request.Body
	selections := make([]upstreamsync.NewAPISyncSelection, 0, len(b.Groups))
	for _, sel := range b.Groups {
		if !sel.BindMode.Valid() {
			return gen.SyncNewApiGroups400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "invalid bindMode")}, nil
		}
		selections = append(selections, upstreamsync.NewAPISyncSelection{
			UpstreamGroup:  sel.UpstreamGroup,
			BindMode:       upstreamsync.GroupBindMode(sel.BindMode),
			TargetGroupID:  derefString(sel.TargetGroupId),
			SelectedModels: derefStrings(sel.SelectedModels),
		})
	}

	res, err := s.sync.SyncNewAPIGroups(ctx, request.UpstreamId, upstreamsync.NewAPISyncInput{
		MgmtUserID:            derefString(b.MgmtUserId),
		MgmtToken:             derefString(b.MgmtToken),
		SaveCredentials:       derefBoolDefault(b.SaveCredentials, true),
		AdoptExistingTokens:   derefBoolDefault(b.AdoptExistingTokens, true),
		DefaultMaxConcurrency: derefPositiveIntDefault(b.DefaultMaxConcurrency, 10),
		Groups:                selections,
	})
	if err != nil {
		switch {
		case errors.Is(err, upstreamsync.ErrNotFound) || errors.Is(err, ErrNotFound):
			return nil, ErrNotFound
		case errors.Is(err, upstreamsync.ErrInvalidInput) || errors.Is(err, ErrInvalidInput):
			return gen.SyncNewApiGroups400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
		default:
			return gen.SyncNewApiGroups502JSONResponse(gen.ApiError{Code: "newapi_sync_failed", Message: err.Error()}), nil
		}
	}

	s.reloadRouting(ctx)

	items := make([]gen.NewApiSyncItemResult, 0, len(res.Items))
	for _, it := range res.Items {
		view := gen.NewApiSyncItemResult{
			UpstreamGroup: it.UpstreamGroup,
			KeyId:         it.KeyID,
			KeyName:       it.KeyName,
			Action:        it.Action,
			Multiplier:    it.Multiplier,
			ModelCount:    it.ModelCount,
		}
		if it.BoundGroupID != "" {
			bg := it.BoundGroupID
			view.BoundGroupId = &bg
		}
		if it.BoundGroupName != "" {
			bn := it.BoundGroupName
			view.BoundGroupName = &bn
		}
		if it.Error != "" {
			er := it.Error
			view.Error = &er
		}
		items = append(items, view)
	}

	return gen.SyncNewApiGroups200JSONResponse{
		UpstreamId:    res.UpstreamID,
		CreatedKeys:   res.CreatedKeys,
		UpdatedKeys:   res.UpdatedKeys,
		AdoptedKeys:   res.AdoptedKeys,
		CreatedGroups: res.CreatedGroups,
		Items:         items,
	}, nil
}

// --- Upstream Keys ---

func (s *Server) CreateUpstreamKey(ctx context.Context, request gen.CreateUpstreamKeyRequestObject) (gen.CreateUpstreamKeyResponseObject, error) {
	if request.Body == nil {
		return gen.CreateUpstreamKey400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "request body is required")}, nil
	}
	b := request.Body
	name := strings.TrimSpace(b.Name)
	secret := strings.TrimSpace(b.Secret)
	if name == "" || secret == "" {
		return gen.CreateUpstreamKey400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "name and secret are required")}, nil
	}
	upstream, err := s.store.GetUpstream(ctx, request.UpstreamId)
	if err != nil {
		return gen.CreateUpstreamKey400JSONResponse{ErrorResponseJSONResponse: apiErr("upstream_not_found", "upstream not found")}, nil
	}

	disabledCaps, err := fromGenCapabilities(b.DisabledCapabilities)
	if err != nil {
		return gen.CreateUpstreamKey400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
	}

	now := s.nowFn().UTC()
	ratioSource := ""
	if b.GroupMultiplier != nil && *b.GroupMultiplier > 0 {
		ratioSource = "manual"
	}
	k := &domain.UpstreamKey{
		ID:                   domain.NewID("uk"),
		UpstreamID:           request.UpstreamId,
		Name:                 name,
		SecretPlain:          secret,
		SecretHint:           domain.MaskSecret(secret),
		MaxConcurrency:       derefIntDefault(b.MaxConcurrency, 10),
		RPMLimit:             clampNonNegativeInt(derefIntDefault(b.RpmLimit, 0)),
		TPMLimit:             clampNonNegativeInt(derefIntDefault(b.TpmLimit, 0)),
		PriorityOverride:     b.PriorityOverride,
		WeightOverride:       b.WeightOverride,
		GroupMultiplier:      defaultPositiveFloat(b.GroupMultiplier, 1.0),
		ModelAllowlist:       nonNilStrings(derefStrings(b.ModelAllowlist)),
		ModelSyncExclusions:  nonNilStrings(derefStrings(b.ModelSyncExclusions)),
		DisabledCapabilities: disabledCaps,
		GroupIDs:             nonNilStrings(derefStrings(b.GroupIds)),
		GroupIDsSet:          b.GroupIds != nil,
		UpstreamGroup:        strings.TrimSpace(derefString(b.UpstreamGroup)),
		RatioSource:          ratioSource,
		Enabled:              derefBoolDefault(b.Enabled, true),
		CreatedAt:            now,
		UpdatedAt:            now,
	}

	if err := s.store.CreateUpstreamKey(ctx, k); err != nil {
		if errors.Is(err, ErrInvalidInput) || errors.Is(err, ErrConflict) {
			return gen.CreateUpstreamKey400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
		}
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.CreateUpstreamKey201JSONResponse(s.toUpstreamKeyView(upstream, k, now)), nil
}

func (s *Server) UpdateUpstreamKey(ctx context.Context, request gen.UpdateUpstreamKeyRequestObject) (gen.UpdateUpstreamKeyResponseObject, error) {
	if request.Body == nil {
		return nil, fmt.Errorf("%w: request body is required", ErrInvalidInput)
	}
	existing, err := s.store.GetUpstreamKey(ctx, request.KeyId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.UpdateUpstreamKey404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "upstream key not found")}, nil
		}
		return nil, err
	}

	b := request.Body
	name := strings.TrimSpace(b.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}

	now := s.nowFn().UTC()
	existing.Name = name
	if b.Secret != nil && strings.TrimSpace(*b.Secret) != "" {
		sec := strings.TrimSpace(*b.Secret)
		existing.SecretPlain = sec
		existing.SecretHint = domain.MaskSecret(sec)
	} else {
		existing.SecretPlain = ""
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
	existing.PriorityOverride = b.PriorityOverride
	existing.WeightOverride = b.WeightOverride
	if b.GroupMultiplier != nil && *b.GroupMultiplier > 0 {
		if existing.GroupMultiplier != *b.GroupMultiplier {
			existing.RatioSource = "manual"
		}
		existing.GroupMultiplier = *b.GroupMultiplier
	} else if existing.GroupMultiplier <= 0 {
		existing.GroupMultiplier = 1.0
	}
	if b.ModelAllowlist != nil {
		existing.ModelAllowlist = nonNilStrings(*b.ModelAllowlist)
	}
	if b.ModelSyncExclusions != nil {
		existing.ModelSyncExclusions = nonNilStrings(*b.ModelSyncExclusions)
	}
	if b.DisabledCapabilities != nil {
		caps, capErr := fromGenCapabilities(b.DisabledCapabilities)
		if capErr != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidInput, capErr.Error())
		}
		existing.DisabledCapabilities = caps
	}
	if b.GroupIds != nil {
		existing.GroupIDs = nonNilStrings(*b.GroupIds)
		existing.GroupIDsSet = true
	} else {
		existing.GroupIDsSet = false
	}
	if b.UpstreamGroup != nil {
		existing.UpstreamGroup = strings.TrimSpace(*b.UpstreamGroup)
	}
	if b.Enabled != nil {
		existing.Enabled = *b.Enabled
	}
	existing.UpdatedAt = now

	if err := s.store.UpdateUpstreamKey(ctx, existing); err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.UpdateUpstreamKey404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "upstream key not found")}, nil
		}
		return nil, err
	}
	s.reloadRouting(ctx)
	return gen.UpdateUpstreamKey200JSONResponse(s.toUpstreamKeyView(s.lookupUpstreamForKey(ctx, existing), existing, now)), nil
}

func (s *Server) DeleteUpstreamKey(ctx context.Context, request gen.DeleteUpstreamKeyRequestObject) (gen.DeleteUpstreamKeyResponseObject, error) {
	if err := s.store.DeleteUpstreamKey(ctx, request.KeyId); err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.DeleteUpstreamKey404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "upstream key not found")}, nil
		}
		return nil, err
	}
	if s.health != nil {
		s.health.ResetKey(request.KeyId)
	}
	if s.sessions != nil {
		s.sessions.Clear(request.KeyId, "")
	}
	s.reloadRouting(ctx)
	return gen.DeleteUpstreamKey204Response{}, nil
}

func (s *Server) ResetUpstreamKeyHealth(ctx context.Context, request gen.ResetUpstreamKeyHealthRequestObject) (gen.ResetUpstreamKeyHealthResponseObject, error) {
	key, err := s.store.GetUpstreamKey(ctx, request.KeyId)
	if err != nil {
		return nil, err
	}
	if s.health != nil {
		s.health.ResetKey(key.ID)
	}
	return gen.ResetUpstreamKeyHealth200JSONResponse(s.toUpstreamKeyView(s.lookupUpstreamForKey(ctx, key), key, s.nowFn())), nil
}

func (s *Server) SyncUpstreamKeyRatio(ctx context.Context, request gen.SyncUpstreamKeyRatioRequestObject) (gen.SyncUpstreamKeyRatioResponseObject, error) {
	if s.sync == nil {
		return nil, errors.New("upstream sync service not configured")
	}
	overrideGroup := ""
	if request.Body != nil && request.Body.UpstreamGroup != nil {
		overrideGroup = strings.TrimSpace(*request.Body.UpstreamGroup)
	}
	res, err := s.sync.SyncKeyRatio(ctx, request.KeyId, overrideGroup)
	if err != nil {
		if errors.Is(err, upstreamsync.ErrNotFound) || errors.Is(err, ErrNotFound) {
			return gen.SyncUpstreamKeyRatio404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "upstream key not found")}, nil
		}
		return nil, err
	}
	if res.Status == upstreamsync.StatusSynced {
		s.reloadRouting(ctx)
	}
	return gen.SyncUpstreamKeyRatio200JSONResponse(s.toSyncKeyRatioResponse(ctx, res, s.nowFn())), nil
}

func (s *Server) BatchUpdateUpstreamKeys(ctx context.Context, request gen.BatchUpdateUpstreamKeysRequestObject) (gen.BatchUpdateUpstreamKeysResponseObject, error) {
	if request.Body == nil || len(request.Body.KeyIds) == 0 || !request.Body.Action.Valid() {
		return gen.BatchUpdateUpstreamKeys400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "keyIds and valid action are required")}, nil
	}
	b := request.Body
	targetGroups := dedupStrings(derefStrings(b.GroupIds))

	affected := 0
	synced := 0
	now := s.nowFn().UTC()

	for _, rawID := range b.KeyIds {
		kid := strings.TrimSpace(rawID)
		if kid == "" {
			continue
		}
		k, err := s.store.GetUpstreamKey(ctx, kid)
		if err != nil {
			continue
		}

		switch b.Action {
		case gen.Enable:
			k.Enabled = true
			k.SecretPlain = ""
			k.GroupIDsSet = false
			k.UpdatedAt = now
			if s.store.UpdateUpstreamKey(ctx, k) == nil {
				affected++
			}
		case gen.Disable:
			k.Enabled = false
			k.SecretPlain = ""
			k.GroupIDsSet = false
			k.UpdatedAt = now
			if s.store.UpdateUpstreamKey(ctx, k) == nil {
				affected++
			}
		case gen.ResetHealth:
			if s.health != nil {
				s.health.ResetKey(k.ID)
			}
			affected++
		case gen.SetGroups:
			if s.store.ReplaceKeyGroups(ctx, k.ID, targetGroups) == nil {
				affected++
			}
		case gen.AddGroups:
			merged := dedupStrings(append(append([]string{}, k.GroupIDs...), targetGroups...))
			if s.store.ReplaceKeyGroups(ctx, k.ID, merged) == nil {
				affected++
			}
		case gen.RemoveGroups:
			removeSet := make(map[string]bool, len(targetGroups))
			for _, g := range targetGroups {
				removeSet[g] = true
			}
			remaining := make([]string, 0, len(k.GroupIDs))
			for _, g := range k.GroupIDs {
				if !removeSet[g] {
					remaining = append(remaining, g)
				}
			}
			if s.store.ReplaceKeyGroups(ctx, k.ID, remaining) == nil {
				affected++
			}
		case gen.SyncRatios:
			if s.sync != nil {
				affected++
				if r, err := s.sync.SyncKeyRatio(ctx, k.ID, ""); err == nil && r != nil && r.Status == upstreamsync.StatusSynced {
					synced++
				}
			}
		}
	}

	if b.Action != gen.ResetHealth && affected > 0 {
		s.reloadRouting(ctx)
	}

	resp := gen.UpstreamKeysBatchResponse{
		AffectedCount: affected,
		Message:       fmt.Sprintf("applied %s to %d keys", b.Action, affected),
	}
	if b.Action == gen.SyncRatios {
		resp.SyncedCount = &synced
	}
	return gen.BatchUpdateUpstreamKeys200JSONResponse(resp), nil
}

func (s *Server) ProbeUpstreamKey(ctx context.Context, request gen.ProbeUpstreamKeyRequestObject) (gen.ProbeUpstreamKeyResponseObject, error) {
	key, err := s.store.GetUpstreamKey(ctx, request.KeyId)
	if err != nil {
		return nil, err
	}
	upstream, err := s.store.GetUpstream(ctx, key.UpstreamID)
	if err != nil {
		return nil, err
	}

	model := ""
	if request.Body != nil && request.Body.Model != nil {
		model = strings.TrimSpace(*request.Body.Model)
	}
	if model == "" {
		model = defaultProbeModel(upstream, key)
	}

	if s.ops == nil {
		errStr := "probe service not configured"
		return gen.ProbeUpstreamKey200JSONResponse{
			KeyId:      key.ID,
			Ok:         false,
			StatusCode: 0,
			LatencyMs:  0,
			Model:      model,
			Error:      &errStr,
		}, nil
	}

	res := s.ops.ProbeKey(ctx, upstream, key, model)
	if res.Model == "" {
		res.Model = model
	}
	if s.health != nil && !res.HealthRecorded {
		s.health.RecordProbeResult(key.ID, res.Model, res.Ok, float64(res.LatencyMs), s.nowFn())
	}

	resp := gen.ProbeKeyResponse{
		KeyId:      key.ID,
		Ok:         res.Ok,
		StatusCode: res.StatusCode,
		LatencyMs:  res.LatencyMs,
		Model:      res.Model,
	}
	if res.Error != "" {
		errStr := res.Error
		resp.Error = &errStr
	}
	return gen.ProbeUpstreamKey200JSONResponse(resp), nil
}

package upstreamsync

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/protocol"

	"github.com/tidwall/gjson"
)

// RatioSyncStatus enumerates the outcome of a single-key upstream ratio probe.
type RatioSyncStatus string

const (
	StatusSynced              RatioSyncStatus = "synced"
	StatusNeedsGroupSelection RatioSyncStatus = "needs_group_selection"
	StatusUnsupported         RatioSyncStatus = "unsupported"
)

// FetchModelsPreviewInput specifies parameters for side-effect-free model catalog discovery.
type FetchModelsPreviewInput struct {
	UpstreamID   string
	KeyID        string
	Protocol     domain.Protocol
	BaseURL      string
	ProxyURL     string
	AuthHeader   string
	ExtraHeaders map[string]string
	Secret       string
}

// FetchModelsPreviewResult contains discovered models and the endpoint source used.
type FetchModelsPreviewResult struct {
	Models []string
	Source string
}

// CandidateGroup describes a selectable upstream group when a single sk- key cannot disambiguate groups.
type CandidateGroup struct {
	Name        string
	Description string
	Ratio       float64
	IsAuto      bool
	ModelCount  int
}

// KeyRatioSyncResult captures the outcome of probing and (when unambiguous) persisting a key's cost multiplier.
type KeyRatioSyncResult struct {
	KeyID           string
	Status          RatioSyncStatus
	Source          string
	Multiplier      *float64
	UpstreamGroup   string
	Message         string
	CandidateGroups []CandidateGroup
	UpdatedKey      *domain.UpstreamKey
}

// UpstreamRatiosSyncResult summarizes a batch ratio probe across all keys of an upstream.
type UpstreamRatiosSyncResult struct {
	UpstreamID   string
	TotalKeys    int
	SyncedCount  int
	SkippedCount int
	Results      []KeyRatioSyncResult
}

// FetchModelsPreview discovers upstream models without mutating database state.
func (s *Service) FetchModelsPreview(ctx context.Context, in FetchModelsPreviewInput) (*FetchModelsPreviewResult, error) {
	eff := &domain.Upstream{
		Protocol:     domain.ProtocolOpenAIChat,
		UpstreamType: domain.UpstreamTypeAuto,
		ExtraHeaders: map[string]string{},
	}

	if strings.TrimSpace(in.UpstreamID) != "" {
		if s.store == nil {
			return nil, fmt.Errorf("%w: store is not configured", ErrInvalidInput)
		}
		saved, err := s.store.GetUpstream(ctx, strings.TrimSpace(in.UpstreamID))
		if err != nil {
			return nil, fmt.Errorf("%w: upstream not found", ErrInvalidInput)
		}
		cp := *saved
		eff = &cp
	}

	if in.Protocol != "" {
		eff.Protocol = in.Protocol
	}
	if strings.TrimSpace(in.BaseURL) != "" {
		eff.BaseURL = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	}
	if in.ProxyURL != "" {
		eff.ProxyURL = strings.TrimSpace(in.ProxyURL)
	}
	if in.AuthHeader != "" {
		eff.AuthHeader = strings.TrimSpace(in.AuthHeader)
	}
	if in.ExtraHeaders != nil {
		merged := make(map[string]string, len(eff.ExtraHeaders)+len(in.ExtraHeaders))
		for k, v := range eff.ExtraHeaders {
			merged[k] = v
		}
		for k, v := range in.ExtraHeaders {
			merged[k] = v
		}
		eff.ExtraHeaders = merged
	}

	if strings.TrimSpace(eff.BaseURL) == "" {
		return nil, fmt.Errorf("%w: baseUrl is required", ErrInvalidInput)
	}

	// Secret priority: request secret -> specified keyId -> first enabled key -> any key on upstream.
	secret := strings.TrimSpace(in.Secret)
	if secret == "" && strings.TrimSpace(in.KeyID) != "" {
		kid := strings.TrimSpace(in.KeyID)
		for i := range eff.Keys {
			if eff.Keys[i].ID == kid && eff.Keys[i].SecretPlain != "" {
				secret = eff.Keys[i].SecretPlain
				break
			}
		}
		if secret == "" && s.store != nil {
			if k, err := s.store.GetUpstreamKey(ctx, kid); err == nil && k != nil && k.SecretPlain != "" {
				secret = k.SecretPlain
			}
		}
		if secret == "" && s.routing != nil {
			if _, rk, ok := s.routing.FindUpstreamKey(kid); ok && rk != nil && rk.SecretPlain != "" {
				secret = rk.SecretPlain
			}
		}
	}
	if secret == "" && len(eff.Keys) > 0 {
		for i := range eff.Keys {
			if eff.Keys[i].Enabled && eff.Keys[i].SecretPlain != "" {
				secret = eff.Keys[i].SecretPlain
				break
			}
		}
		if secret == "" {
			for i := range eff.Keys {
				if eff.Keys[i].SecretPlain != "" {
					secret = eff.Keys[i].SecretPlain
					break
				}
			}
		}
		if secret == "" && s.routing != nil {
			for i := range eff.Keys {
				if _, rk, ok := s.routing.FindUpstreamKey(eff.Keys[i].ID); ok && rk != nil && rk.SecretPlain != "" {
					secret = rk.SecretPlain
					break
				}
			}
		}
	}

	var firstErr error

	// 1. Standard protocol models discovery.
	if eff.Protocol == domain.ProtocolGemini {
		modelsURL := protocol.BuildModelsURL(eff)
		if secret != "" && strings.TrimSpace(eff.AuthHeader) == "" {
			sep := "?"
			if strings.Contains(modelsURL, "?") {
				sep = "&"
			}
			modelsURL += sep + "key=" + url.QueryEscape(secret)
		}
		hdr := protocol.BuildUpstreamHeaders(eff, secret, nil)
		models, err := s.fetchStandardModelsEndpoint(ctx, modelsURL, eff.ProxyURL, hdr)
		if err == nil && len(models) > 0 {
			return &FetchModelsPreviewResult{Models: models, Source: "v1beta/models"}, nil
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}

		// Gemini OpenAI-compatible /v1/models fallback.
		oaiUpstream := *eff
		oaiUpstream.Protocol = domain.ProtocolOpenAIChat
		oaiHdr := protocol.BuildUpstreamHeaders(&oaiUpstream, secret, nil)
		v1ModelsURL := normalizeV1Base(eff.BaseURL) + "/models"
		models, err = s.fetchStandardModelsEndpoint(ctx, v1ModelsURL, eff.ProxyURL, oaiHdr)
		if err == nil && len(models) > 0 {
			return &FetchModelsPreviewResult{Models: models, Source: "v1/models"}, nil
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	} else {
		modelsURL := protocol.BuildModelsURL(eff)
		hdr := protocol.BuildUpstreamHeaders(eff, secret, nil)
		models, err := s.fetchStandardModelsEndpoint(ctx, modelsURL, eff.ProxyURL, hdr)
		if err == nil && len(models) > 0 {
			return &FetchModelsPreviewResult{Models: models, Source: "v1/models"}, nil
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	// 2. New-API / Veloera fallback (/api/user/models and /api/pricing) when applicable.
	isNewAPICandidate := eff.UpstreamType == domain.UpstreamTypeNewAPI ||
		eff.UpstreamType == domain.UpstreamTypeAuto ||
		eff.UpstreamType == ""
	if isNewAPICandidate {
		if strings.TrimSpace(eff.MgmtTokenPlain) != "" {
			if models, err := s.fetchNewAPIUserModels(ctx, eff.BaseURL, eff.ProxyURL, eff.MgmtTokenPlain, eff.MgmtUserID, eff.ExtraHeaders, ""); err == nil && len(models) > 0 {
				return &FetchModelsPreviewResult{Models: models, Source: "new_api:user_models"}, nil
			}
		}
		if strings.TrimSpace(eff.MgmtTokenPlain) != "" || eff.UpstreamType == domain.UpstreamTypeNewAPI {
			if pricing, err := s.fetchNewAPIPricing(ctx, eff.BaseURL, eff.ProxyURL, eff.MgmtTokenPlain, eff.MgmtUserID, eff.ExtraHeaders); err == nil && len(pricing.Models) > 0 {
				raw := make([]string, 0, len(pricing.Models))
				for _, m := range pricing.Models {
					raw = append(raw, m.ModelName)
				}
				models := dedupAndSortStrings(raw)
				if len(models) > 0 {
					return &FetchModelsPreviewResult{Models: models, Source: "new_api:pricing"}, nil
				}
			}
		}
	}

	if secret == "" && strings.TrimSpace(eff.MgmtTokenPlain) == "" {
		return nil, fmt.Errorf("%w: 请先提供 API 密钥或系统访问令牌以拉取模型列表", ErrInvalidInput)
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return &FetchModelsPreviewResult{Models: []string{}, Source: "v1/models"}, nil
}

func (s *Service) fetchStandardModelsEndpoint(ctx context.Context, targetURL, proxyURL string, headers http.Header) ([]string, error) {
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, targetURL, proxyURL, headers, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("%w: models endpoint returned HTTP %d: %s", ErrUpstreamHTTP, code, extractUpstreamErrMsg(body))
	}
	if !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("%w: models endpoint returned invalid JSON", ErrUpstreamHTTP)
	}

	root := gjson.ParseBytes(body)
	var collected []string
	addModel := func(id string) {
		id = strings.TrimPrefix(strings.TrimSpace(id), "models/")
		if id != "" {
			collected = append(collected, id)
		}
	}

	if data := root.Get("data"); data.IsArray() {
		data.ForEach(func(_, item gjson.Result) bool {
			if id := item.Get("id").String(); id != "" {
				addModel(id)
			} else if item.Type == gjson.String {
				addModel(item.String())
			}
			return true
		})
	}
	if models := root.Get("models"); models.IsArray() {
		models.ForEach(func(_, item gjson.Result) bool {
			if name := item.Get("name").String(); name != "" {
				addModel(name)
			} else if id := item.Get("id").String(); id != "" {
				addModel(id)
			} else if item.Type == gjson.String {
				addModel(item.String())
			}
			return true
		})
	}
	if len(collected) == 0 && root.IsArray() {
		root.ForEach(func(_, item gjson.Result) bool {
			if item.Type == gjson.String {
				addModel(item.String())
			} else if id := item.Get("id").String(); id != "" {
				addModel(id)
			} else if name := item.Get("name").String(); name != "" {
				addModel(name)
			}
			return true
		})
	}

	return dedupAndSortStrings(collected), nil
}

// --- Layer 1: Single-Key & All-Keys Ratio Probing ---

type newAPIProbeCache struct {
	tokensLoaded     bool
	tokens           []newAPITokenItem
	tokensErr        error
	userGroupLoaded  bool
	userGroup        string
	selfGroupsLoaded bool
	selfGroups       map[string]newAPIGroupMeta
	pricingLoaded    bool
	pricing          *newAPIPricingData
	pricingErr       error
}

// SyncKeyRatio probes and syncs the billing multiplier for a single upstream key.
func (s *Service) SyncKeyRatio(ctx context.Context, keyID string, overrideGroup string) (*KeyRatioSyncResult, error) {
	if s.store == nil {
		return nil, fmt.Errorf("%w: store is not configured", ErrInvalidInput)
	}
	key, err := s.store.GetUpstreamKey(ctx, strings.TrimSpace(keyID))
	if err != nil {
		return nil, ErrNotFound
	}
	upstream, err := s.store.GetUpstream(ctx, key.UpstreamID)
	if err != nil {
		return nil, ErrNotFound
	}
	cache := &newAPIProbeCache{}
	return s.probeAndPersistKeyRatio(ctx, upstream, key, strings.TrimSpace(overrideGroup), cache)
}

// ProbeAndSyncUpstreamRatios probes and syncs billing multipliers for every key under an upstream.
func (s *Service) ProbeAndSyncUpstreamRatios(ctx context.Context, upstreamID string) (*UpstreamRatiosSyncResult, error) {
	if s.store == nil {
		return nil, fmt.Errorf("%w: store is not configured", ErrInvalidInput)
	}
	upstream, err := s.store.GetUpstream(ctx, strings.TrimSpace(upstreamID))
	if err != nil {
		return nil, ErrNotFound
	}

	cache := &newAPIProbeCache{}
	out := &UpstreamRatiosSyncResult{
		UpstreamID: upstream.ID,
		TotalKeys:  len(upstream.Keys),
		Results:    make([]KeyRatioSyncResult, 0, len(upstream.Keys)),
	}

	for i := range upstream.Keys {
		k := upstream.Keys[i]
		res, err := s.probeAndPersistKeyRatio(ctx, upstream, &k, "", cache)
		if err != nil {
			out.SkippedCount++
			out.Results = append(out.Results, KeyRatioSyncResult{
				KeyID:   k.ID,
				Status:  StatusUnsupported,
				Source:  string(upstream.UpstreamType),
				Message: err.Error(),
			})
			continue
		}
		if res.Status == StatusSynced {
			out.SyncedCount++
		} else {
			out.SkippedCount++
		}
		out.Results = append(out.Results, *res)
	}

	if out.SyncedCount > 0 {
		s.reloadRouting(ctx)
	}
	return out, nil
}

func (s *Service) probeAndPersistKeyRatio(
	ctx context.Context,
	upstream *domain.Upstream,
	key *domain.UpstreamKey,
	overrideGroup string,
	cache *newAPIProbeCache,
) (*KeyRatioSyncResult, error) {
	uType := upstream.UpstreamType
	if uType == "" {
		uType = domain.UpstreamTypeAuto
	}

	// Ensure key secret is populated (fallback to routing snapshot if store redacted it in any test stub).
	if key.SecretPlain == "" && s.routing != nil {
		if _, rk, ok := s.routing.FindUpstreamKey(key.ID); ok && rk != nil && rk.SecretPlain != "" {
			cp := *key
			cp.SecretPlain = rk.SecretPlain
			key = &cp
		}
	}

	switch uType {
	case domain.UpstreamTypeStandard:
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Status:  StatusUnsupported,
			Source:  "standard",
			Message: "标准官方或兼容站点未提供倍率披露接口，请手动配置成本倍率",
		}, nil

	case domain.UpstreamTypeCCHP:
		res, matched := s.tryProbeCCHP(ctx, upstream, key)
		if matched {
			return res, nil
		}
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Status:  StatusUnsupported,
			Source:  "cchp",
			Message: res.Message,
		}, nil

	case domain.UpstreamTypeSub2API:
		res, matched := s.tryProbeSub2API(ctx, upstream, key)
		if matched {
			return res, nil
		}
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Status:  StatusUnsupported,
			Source:  "sub2api",
			Message: res.Message,
		}, nil

	case domain.UpstreamTypeNewAPI:
		res, matched := s.tryProbeNewAPI(ctx, upstream, key, overrideGroup, cache)
		if matched {
			return res, nil
		}
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Status:  StatusUnsupported,
			Source:  "new_api",
			Message: res.Message,
		}, nil

	case domain.UpstreamTypeCCH:
		res, matched := s.tryProbeCCH(ctx, upstream, key)
		if matched {
			return res, nil
		}
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Status:  StatusUnsupported,
			Source:  "cch",
			Message: res.Message,
		}, nil

	default: // UpstreamTypeAuto: probe in order cchp -> sub2api -> new_api -> cch
		// If caller explicitly selected a New-API upstreamGroup in confirmation modal, jump straight to New-API.
		if overrideGroup != "" {
			if res, matched := s.tryProbeNewAPI(ctx, upstream, key, overrideGroup, cache); matched {
				return res, nil
			}
		}
		if res, matched := s.tryProbeCCHP(ctx, upstream, key); matched {
			return res, nil
		}
		if res, matched := s.tryProbeSub2API(ctx, upstream, key); matched {
			return res, nil
		}
		if res, matched := s.tryProbeNewAPI(ctx, upstream, key, overrideGroup, cache); matched {
			return res, nil
		}
		if !knownUnsupportedBalanceHost(upstream.BaseURL) {
			if res, matched := s.tryProbeCCH(ctx, upstream, key); matched {
				return res, nil
			}
		}
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Status:  StatusUnsupported,
			Source:  "auto",
			Message: "未检测到 CCHP / Sub2API / New-API / CCH 倍率接口，请手动填写倍率或配置系统访问令牌",
		}, nil
	}
}

func buildKeyProbeHeaders(upstream *domain.Upstream, secret string) http.Header {
	hdr := protocol.BuildUpstreamHeaders(upstream, secret, nil)
	hdr.Set("Accept", "application/json")
	if secret != "" && strings.TrimSpace(upstream.AuthHeader) == "" {
		if hdr.Get("Authorization") == "" {
			tok := secret
			if !strings.HasPrefix(strings.ToLower(tok), "bearer ") {
				tok = "Bearer " + tok
			}
			hdr.Set("Authorization", tok)
		}
		if hdr.Get("x-api-key") == "" {
			hdr.Set("x-api-key", secret)
		}
	}
	return hdr
}

func (s *Service) tryProbeCCHP(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey) (*KeyRatioSyncResult, bool) {
	v1Base := normalizeV1Base(upstream.BaseURL)
	if v1Base == "" || key.SecretPlain == "" {
		return &KeyRatioSyncResult{KeyID: key.ID, Message: "缺少 BaseURL 或密钥明文"}, false
	}
	hdr := buildKeyProbeHeaders(upstream, key.SecretPlain)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, v1Base+"/cchp/account", upstream.ProxyURL, hdr, nil)
	if err != nil {
		return &KeyRatioSyncResult{KeyID: key.ID, Message: err.Error()}, false
	}
	if code != http.StatusOK || !gjson.ValidBytes(body) {
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Message: fmt.Sprintf("GET /v1/cchp/account HTTP %d", code),
		}, false
	}

	parsed := gjson.ParseBytes(body)
	ratioObj := parsed.Get("ratio")
	if !ratioObj.IsObject() {
		ratioObj = parsed.Get("data.ratio")
	}
	if !ratioObj.IsObject() || !ratioObj.Get("disclosed").Exists() {
		return &KeyRatioSyncResult{KeyID: key.ID, Message: "响应不包含 CCHP ratio 字段"}, false
	}

	disclosed := ratioObj.Get("disclosed").Bool()
	valPpm := ratioObj.Get("valuePpm")
	groupName := strings.TrimSpace(ratioObj.Get("groupName").String())
	if !disclosed || !valPpm.Exists() || valPpm.Type != gjson.Number {
		return &KeyRatioSyncResult{
			KeyID:         key.ID,
			Status:        StatusUnsupported,
			Source:        "cchp",
			UpstreamGroup: groupName,
			Message:       "上游 CCHP 账户未公开计费倍率 (disclosed=false)",
		}, true
	}

	mult := valPpm.Float() / 1e6
	now := s.now()
	updatedKey, err := s.store.UpdateUpstreamKeyRatio(ctx, key.ID, mult, groupName, "cchp", now)
	if err != nil {
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Status:  StatusUnsupported,
			Source:  "cchp",
			Message: err.Error(),
		}, true
	}
	effGroup := groupName
	if effGroup == "" && updatedKey != nil {
		effGroup = updatedKey.UpstreamGroup
	}
	return &KeyRatioSyncResult{
		KeyID:         key.ID,
		Status:        StatusSynced,
		Source:        "cchp",
		Multiplier:    &mult,
		UpstreamGroup: effGroup,
		UpdatedKey:    updatedKey,
	}, true
}

func (s *Service) tryProbeSub2API(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey) (*KeyRatioSyncResult, bool) {
	v1Base := normalizeV1Base(upstream.BaseURL)
	if v1Base == "" || key.SecretPlain == "" {
		return &KeyRatioSyncResult{KeyID: key.ID, Message: "缺少 BaseURL 或密钥明文"}, false
	}
	hdr := buildKeyProbeHeaders(upstream, key.SecretPlain)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, v1Base+"/sub2api/billing", upstream.ProxyURL, hdr, nil)
	if err != nil {
		return &KeyRatioSyncResult{KeyID: key.ID, Message: err.Error()}, false
	}
	if code != http.StatusOK || !gjson.ValidBytes(body) {
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Message: fmt.Sprintf("GET /v1/sub2api/billing HTTP %d", code),
		}, false
	}

	parsed := gjson.ParseBytes(body)
	payload := parsed
	if payload.Get("object").String() != "sub2api.key_billing" && parsed.Get("data.object").String() == "sub2api.key_billing" {
		payload = parsed.Get("data")
	}
	if payload.Get("object").String() != "sub2api.key_billing" {
		return &KeyRatioSyncResult{KeyID: key.ID, Message: "响应非 sub2api.key_billing 对象"}, false
	}

	var mult *float64
	if r := payload.Get("resolved_rate_multiplier"); r.Exists() && r.Type == gjson.Number {
		v := r.Float()
		mult = &v
	} else if g := payload.Get("group_rate_multiplier"); g.Exists() && g.Type == gjson.Number {
		v := g.Float()
		mult = &v
	}
	if mult == nil {
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Status:  StatusUnsupported,
			Source:  "sub2api",
			Message: "Sub2API 响应未返回可用倍率字段",
		}, true
	}

	groupName := strings.TrimSpace(payload.Get("group_name").String())
	if groupName == "" {
		groupName = strings.TrimSpace(payload.Get("group").String())
	}
	now := s.now()
	updatedKey, err := s.store.UpdateUpstreamKeyRatio(ctx, key.ID, *mult, groupName, "sub2api", now)
	if err != nil {
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Status:  StatusUnsupported,
			Source:  "sub2api",
			Message: err.Error(),
		}, true
	}
	effGroup := groupName
	if effGroup == "" && updatedKey != nil {
		effGroup = updatedKey.UpstreamGroup
	}
	return &KeyRatioSyncResult{
		KeyID:         key.ID,
		Status:        StatusSynced,
		Source:        "sub2api",
		Multiplier:    mult,
		UpstreamGroup: effGroup,
		UpdatedKey:    updatedKey,
	}, true
}

func (s *Service) tryProbeNewAPI(
	ctx context.Context,
	upstream *domain.Upstream,
	key *domain.UpstreamKey,
	overrideGroup string,
	cache *newAPIProbeCache,
) (*KeyRatioSyncResult, bool) {
	if cache == nil {
		cache = &newAPIProbeCache{}
	}

	loadPricing := func() (*newAPIPricingData, error) {
		if !cache.pricingLoaded {
			cache.pricingLoaded = true
			cache.pricing, cache.pricingErr = s.fetchNewAPIPricing(
				ctx,
				upstream.BaseURL,
				upstream.ProxyURL,
				upstream.MgmtTokenPlain,
				upstream.MgmtUserID,
				upstream.ExtraHeaders,
			)
		}
		return cache.pricing, cache.pricingErr
	}

	loadSelfGroups := func() map[string]newAPIGroupMeta {
		if !cache.selfGroupsLoaded {
			cache.selfGroupsLoaded = true
			if g, err := s.fetchNewAPISelfGroups(
				ctx,
				upstream.BaseURL,
				upstream.ProxyURL,
				upstream.MgmtTokenPlain,
				upstream.MgmtUserID,
				upstream.ExtraHeaders,
			); err == nil {
				cache.selfGroups = g
			}
		}
		return cache.selfGroups
	}

	// Branch A: Upstream has New-API system management token.
	if strings.TrimSpace(upstream.MgmtTokenPlain) != "" {
		resolvedGroup := strings.TrimSpace(overrideGroup)
		if resolvedGroup == "" {
			if !cache.tokensLoaded {
				cache.tokensLoaded = true
				cache.tokens, cache.tokensErr = s.fetchNewAPITokens(
					ctx,
					upstream.BaseURL,
					upstream.ProxyURL,
					upstream.MgmtTokenPlain,
					upstream.MgmtUserID,
					upstream.ExtraHeaders,
				)
			}
			if cache.tokensErr == nil {
				if tok := findMatchingNewAPIToken(key, cache.tokens); tok != nil {
					resolvedGroup = strings.TrimSpace(tok.Group)
					if resolvedGroup == "" {
						if !cache.userGroupLoaded {
							cache.userGroupLoaded = true
							ug, _ := s.fetchNewAPIUserSelf(
								ctx,
								upstream.BaseURL,
								upstream.ProxyURL,
								upstream.MgmtTokenPlain,
								upstream.MgmtUserID,
								upstream.ExtraHeaders,
							)
							cache.userGroup = ug
						}
						resolvedGroup = cache.userGroup
						if resolvedGroup == "" {
							resolvedGroup = "default"
						}
					}
				}
			}
		}

		if resolvedGroup != "" {
			if strings.EqualFold(resolvedGroup, "auto") {
				return &KeyRatioSyncResult{
					KeyID:         key.ID,
					Status:        StatusUnsupported,
					Source:        "new_api",
					UpstreamGroup: "auto",
					Message:       "New-API auto 动态分组在运行时浮动计费，不支持固定倍率覆盖",
				}, true
			}

			selfGroups := loadSelfGroups()
			if meta, ok := lookupGroupMeta(selfGroups, resolvedGroup); ok {
				if meta.IsAuto {
					return &KeyRatioSyncResult{
						KeyID:         key.ID,
						Status:        StatusUnsupported,
						Source:        "new_api",
						UpstreamGroup: meta.Name,
						Message:       "New-API 动态分组不支持固定倍率覆盖",
					}, true
				}
				return s.persistNewAPIRatio(ctx, key.ID, meta.Ratio, meta.Name), true
			}

			if pricing, err := loadPricing(); err == nil && pricing != nil {
				if meta, ok := lookupGroupMeta(pricing.GroupRatios, resolvedGroup); ok {
					if meta.IsAuto {
						return &KeyRatioSyncResult{
							KeyID:         key.ID,
							Status:        StatusUnsupported,
							Source:        "new_api",
							UpstreamGroup: meta.Name,
							Message:       "New-API 动态分组不支持固定倍率覆盖",
						}, true
					}
					return s.persistNewAPIRatio(ctx, key.ID, meta.Ratio, meta.Name), true
				}
			}
		}
	}

	// Branch B: Public /api/pricing discovery (when no mgmt token or token not matched in Branch A).
	pricing, err := loadPricing()
	if err != nil || pricing == nil || len(pricing.GroupRatios) == 0 {
		msg := "无法读取 New-API /api/pricing 分组倍率"
		if err != nil {
			msg = err.Error()
		}
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Message: msg,
		}, false
	}

	modelCounts := computeGroupModelCounts(pricing)

	// 1. Check explicit overrideGroup or key's existing UpstreamGroup.
	targetGroup := strings.TrimSpace(overrideGroup)
	if targetGroup == "" {
		targetGroup = strings.TrimSpace(key.UpstreamGroup)
	}
	if targetGroup != "" {
		if strings.EqualFold(targetGroup, "auto") {
			return &KeyRatioSyncResult{
				KeyID:         key.ID,
				Status:        StatusUnsupported,
				Source:        "new_api",
				UpstreamGroup: "auto",
				Message:       "New-API auto 动态分组在运行时浮动计费，不支持固定倍率覆盖",
			}, true
		}
		if meta, ok := lookupGroupMeta(pricing.GroupRatios, targetGroup); ok {
			if meta.IsAuto {
				return &KeyRatioSyncResult{
					KeyID:         key.ID,
					Status:        StatusUnsupported,
					Source:        "new_api",
					UpstreamGroup: meta.Name,
					Message:       "New-API 动态分组不支持固定倍率覆盖",
				}, true
			}
			return s.persistNewAPIRatio(ctx, key.ID, meta.Ratio, meta.Name), true
		}
	}

	// 2. Check if there is only a single non-auto group in group_ratio.
	var nonAuto []newAPIGroupMeta
	for _, meta := range pricing.GroupRatios {
		if !meta.IsAuto && !strings.EqualFold(meta.Name, "auto") {
			nonAuto = append(nonAuto, meta)
		}
	}
	if len(nonAuto) == 1 {
		sole := nonAuto[0]
		return s.persistNewAPIRatio(ctx, key.ID, sole.Ratio, sole.Name), true
	}
	if len(nonAuto) == 0 {
		return &KeyRatioSyncResult{
			KeyID:   key.ID,
			Status:  StatusUnsupported,
			Source:  "new_api",
			Message: "上游仅存在动态分组，无固定静态倍率可同步",
		}, true
	}

	// 3. Multiple groups exist and cannot be uniquely determined from sk- alone -> needs_group_selection.
	candidates := make([]CandidateGroup, 0, len(pricing.GroupRatios))
	for _, meta := range pricing.GroupRatios {
		candidates = append(candidates, CandidateGroup{
			Name:        meta.Name,
			Description: meta.Description,
			Ratio:       meta.Ratio,
			IsAuto:      meta.IsAuto,
			ModelCount:  modelCounts[meta.Name],
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].IsAuto != candidates[j].IsAuto {
			return !candidates[i].IsAuto
		}
		if candidates[i].Name == "default" || candidates[j].Name == "default" {
			return candidates[i].Name == "default"
		}
		return candidates[i].Name < candidates[j].Name
	})

	return &KeyRatioSyncResult{
		KeyID:           key.ID,
		Status:          StatusNeedsGroupSelection,
		Source:          "new_api",
		Message:         "检测到上游存在多个计费分组，请选择该密钥所属的上游分组以完成倍率确认",
		CandidateGroups: candidates,
	}, true
}

func (s *Service) persistNewAPIRatio(ctx context.Context, keyID string, ratio float64, groupName string) *KeyRatioSyncResult {
	now := s.now()
	updatedKey, err := s.store.UpdateUpstreamKeyRatio(ctx, keyID, ratio, groupName, "new_api", now)
	if err != nil {
		return &KeyRatioSyncResult{
			KeyID:   keyID,
			Status:  StatusUnsupported,
			Source:  "new_api",
			Message: err.Error(),
		}
	}
	r := ratio
	return &KeyRatioSyncResult{
		KeyID:         keyID,
		Status:        StatusSynced,
		Source:        "new_api",
		Multiplier:    &r,
		UpstreamGroup: groupName,
		UpdatedKey:    updatedKey,
	}
}

func findMatchingNewAPIToken(key *domain.UpstreamKey, tokens []newAPITokenItem) *newAPITokenItem {
	if key == nil || len(tokens) == 0 {
		return nil
	}
	if key.ManagedTokenID > 0 {
		for i := range tokens {
			if tokens[i].ID == key.ManagedTokenID {
				return &tokens[i]
			}
		}
	}

	var maskedMatch *newAPITokenItem
	for i := range tokens {
		exact, masked := matchTokenSecret(key.SecretPlain, tokens[i].Key)
		if exact {
			return &tokens[i]
		}
		if masked {
			if maskedMatch == nil || (maskedMatch.Status != 1 && tokens[i].Status == 1) {
				maskedMatch = &tokens[i]
			}
		}
	}
	return maskedMatch
}

func lookupGroupMeta(groups map[string]newAPIGroupMeta, target string) (newAPIGroupMeta, bool) {
	if len(groups) == 0 || target == "" {
		return newAPIGroupMeta{}, false
	}
	if m, ok := groups[target]; ok {
		return m, true
	}
	for k, m := range groups {
		if strings.EqualFold(k, target) {
			return m, true
		}
	}
	return newAPIGroupMeta{}, false
}

func computeGroupModelCounts(pricing *newAPIPricingData) map[string]int {
	counts := make(map[string]int)
	if pricing == nil {
		return counts
	}
	seenPerGroup := make(map[string]map[string]struct{})
	ensureSet := func(g string) map[string]struct{} {
		m, ok := seenPerGroup[g]
		if !ok {
			m = make(map[string]struct{})
			seenPerGroup[g] = m
		}
		return m
	}

	for _, pm := range pricing.Models {
		if pm.ModelName == "" {
			continue
		}
		if len(pm.EnableGroups) == 0 {
			for g := range pricing.GroupRatios {
				ensureSet(g)[pm.ModelName] = struct{}{}
			}
		} else {
			for _, g := range pm.EnableGroups {
				ensureSet(g)[pm.ModelName] = struct{}{}
			}
		}
	}
	for g, set := range seenPerGroup {
		counts[g] = len(set)
	}
	return counts
}

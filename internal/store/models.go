package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/uptrace/bun"
	"github.com/yreidev/vernier/internal/domain"
	"sort"
	"strings"
	"time"
)

const (
	maxErrorMessageBytes = 512
)

// -----------------------------------------------------------------------------
// Bun ORM table models
// -----------------------------------------------------------------------------

type routeGroupRow struct {
	bun.BaseModel `bun:"table:route_groups,alias:rg"`

	ID                    string    `bun:"id,pk"`
	Slug                  string    `bun:"slug,notnull,unique"`
	Name                  string    `bun:"name,notnull"`
	Description           string    `bun:"description,notnull"`
	RoutingStrategy       string    `bun:"routing_strategy,notnull"`
	AllowCrossProtocol    bool      `bun:"allow_cross_protocol,notnull"`
	HedgeEnabled          bool      `bun:"hedge_enabled,notnull"`
	FirstContentTimeoutMs int       `bun:"first_content_timeout_ms,notnull"`
	MaxSwitches           int       `bun:"max_switches,notnull"`
	OutlierMaxEjectionPct int       `bun:"outlier_max_ejection_pct,notnull"`
	StickyEnabled         bool      `bun:"sticky_enabled,notnull"`
	ModelAllowlistJSON    string    `bun:"model_allowlist_json,notnull,default:'[]'"`
	FallbackGroupIDsJSON  string    `bun:"fallback_group_ids_json,notnull"`
	ModelFallbacksJSON    string    `bun:"model_fallbacks_json,notnull"`
	ContextFallbacksJSON  string    `bun:"context_fallbacks_json,notnull"`
	QueuePolicy           string    `bun:"queue_policy,notnull"`
	QueueMaxSize          int       `bun:"queue_max_size,notnull"`
	QueueTimeoutMs        int       `bun:"queue_timeout_ms,notnull"`
	StickyWaitMs          int       `bun:"sticky_wait_ms,notnull"`
	Enabled               bool      `bun:"enabled,notnull"`
	CreatedAt             time.Time `bun:"created_at,notnull"`
	UpdatedAt             time.Time `bun:"updated_at,notnull"`
}

type groupUpstreamRow struct {
	bun.BaseModel `bun:"table:group_upstreams,alias:gu"`

	GroupID             string `bun:"group_id,pk"`
	UpstreamID          string `bun:"upstream_id,pk"`
	PriorityOverride    *int   `bun:"priority_override"`
	WeightOverride      *int   `bun:"weight_override"`
	ModelRewritesJSON   string `bun:"model_rewrites_json,notnull"`
	ParamOverridesJSON  string `bun:"param_overrides_json,notnull"`
	ParamDeletesJSON    string `bun:"param_deletes_json,notnull"`
	HeaderOverridesJSON string `bun:"header_overrides_json,notnull"`
	HeaderDeletesJSON   string `bun:"header_deletes_json,notnull"`
}

type groupKeyRow struct {
	bun.BaseModel `bun:"table:group_keys,alias:gk"`

	GroupID          string `bun:"group_id,pk"`
	UpstreamKeyID    string `bun:"upstream_key_id,pk"`
	PriorityOverride *int   `bun:"priority_override"`
	WeightOverride   *int   `bun:"weight_override"`
}

type upstreamRow struct {
	bun.BaseModel `bun:"table:upstreams,alias:u"`

	ID                       string    `bun:"id,pk"`
	Name                     string    `bun:"name,notnull,unique"`
	Protocol                 string    `bun:"protocol,notnull"`
	BaseURL                  string    `bun:"base_url,notnull"`
	ProxyURL                 string    `bun:"proxy_url,notnull"`
	ExtraHeadersJSON         string    `bun:"extra_headers_json,notnull"`
	AuthHeader               string    `bun:"auth_header,notnull"`
	CostMultiplier           float64   `bun:"cost_multiplier,notnull,default:1.0"`
	DefaultPriority          int       `bun:"default_priority,notnull"`
	DefaultWeight            int       `bun:"default_weight,notnull"`
	SupportedModelsJSON      string    `bun:"supported_models_json,notnull"`
	ModelAliasesJSON         string    `bun:"model_aliases_json,notnull"`
	ProbeModel               string    `bun:"probe_model,notnull"`
	ParamOverridesJSON       string    `bun:"param_overrides_json,notnull"`
	ParamDeletesJSON         string    `bun:"param_deletes_json,notnull"`
	HeaderOverridesJSON      string    `bun:"header_overrides_json,notnull"`
	HeaderDeletesJSON        string    `bun:"header_deletes_json,notnull"`
	DisabledCapabilitiesJSON string    `bun:"disabled_capabilities_json,notnull"`
	UpstreamType             string    `bun:"upstream_type,notnull,default:'auto'"`
	MgmtUserID               string    `bun:"mgmt_user_id,notnull,default:''"`
	MgmtTokenCiphertext      string    `bun:"mgmt_token_ciphertext,notnull,default:''"`
	MgmtTokenHint            string    `bun:"mgmt_token_hint,notnull,default:''"`
	SyncConfigJSON           string    `bun:"sync_config_json,notnull,default:'{}'"`
	BalanceConfigJSON        string    `bun:"balance_config_json,notnull,default:'{}'"`
	BalanceSnapshotJSON      string    `bun:"balance_snapshot_json,notnull,default:''"`
	Enabled                  bool      `bun:"enabled,notnull"`
	CreatedAt                time.Time `bun:"created_at,notnull"`
	UpdatedAt                time.Time `bun:"updated_at,notnull"`
}

type upstreamKeyRow struct {
	bun.BaseModel `bun:"table:upstream_keys,alias:uk"`

	ID                       string     `bun:"id,pk"`
	UpstreamID               string     `bun:"upstream_id,notnull"`
	Name                     string     `bun:"name,notnull"`
	SecretCiphertext         string     `bun:"secret_ciphertext,notnull"`
	SecretHint               string     `bun:"secret_hint,notnull"`
	MaxConcurrency           int        `bun:"max_concurrency,notnull"`
	RPMLimit                 int        `bun:"rpm_limit,notnull"`
	TPMLimit                 int        `bun:"tpm_limit,notnull"`
	PriorityOverride         *int       `bun:"priority_override"`
	WeightOverride           *int       `bun:"weight_override"`
	GroupMultiplier          float64    `bun:"group_multiplier,notnull,default:1.0"`
	ModelAllowlistJSON       string     `bun:"model_allowlist_json,notnull"`
	ModelSyncExclusionsJSON  string     `bun:"model_sync_exclusions_json,notnull,default:'[]'"`
	DisabledCapabilitiesJSON string     `bun:"disabled_capabilities_json,notnull"`
	UpstreamGroup            string     `bun:"upstream_group,notnull,default:''"`
	ManagedSource            string     `bun:"managed_source,notnull,default:''"`
	ManagedTokenID           int64      `bun:"managed_token_id,notnull,default:0"`
	RatioSource              string     `bun:"ratio_source,notnull,default:''"`
	RatioSyncedAt            *time.Time `bun:"ratio_synced_at"`
	BalanceSnapshotJSON      string     `bun:"balance_snapshot_json,notnull,default:''"`
	Enabled                  bool       `bun:"enabled,notnull"`
	CreatedAt                time.Time  `bun:"created_at,notnull"`
	UpdatedAt                time.Time  `bun:"updated_at,notnull"`
}

type appSettingRow struct {
	bun.BaseModel `bun:"table:app_settings,alias:as"`

	Key       string    `bun:"key,pk"`
	ValueJSON string    `bun:"value_json,notnull,default:'{}'"`
	UpdatedAt time.Time `bun:"updated_at,notnull"`
}

type modelPriceRow struct {
	bun.BaseModel `bun:"table:model_prices,alias:mp"`

	ID               string    `bun:"id,pk"`
	ModelPattern     string    `bun:"model_pattern,notnull,unique"`
	Vendor           string    `bun:"vendor,notnull"`
	InputPerMillion  float64   `bun:"input_per_million,notnull"`
	OutputPerMillion float64   `bun:"output_per_million,notnull"`
	CacheReadRatio   float64   `bun:"cache_read_ratio,notnull"`
	CacheWriteRatio  float64   `bun:"cache_write_ratio,notnull"`
	Source           string    `bun:"source,notnull,default:'manual'"`
	UpdatedAt        time.Time `bun:"updated_at,notnull"`
}

type clientKeyRow struct {
	bun.BaseModel `bun:"table:client_keys,alias:ck"`

	ID                   string     `bun:"id,pk"`
	Name                 string     `bun:"name,notnull"`
	TokenHash            string     `bun:"token_hash,notnull,unique"`
	TokenPrefix          string     `bun:"token_prefix,notnull"`
	AllowedGroupIDsJSON  string     `bun:"allowed_group_ids_json,notnull"`
	DefaultGroupID       string     `bun:"default_group_id,notnull"`
	ModelAllowlistJSON   string     `bun:"model_allowlist_json,notnull"`
	MaxConcurrency       int        `bun:"max_concurrency,notnull"`
	RPMLimit             int        `bun:"rpm_limit,notnull"`
	TPMLimit             int        `bun:"tpm_limit,notnull"`
	Enabled              bool       `bun:"enabled,notnull"`
	TotalRequests        int64      `bun:"total_requests,notnull"`
	TotalInputTokens     int64      `bun:"total_input_tokens,notnull"`
	TotalOutputTokens    int64      `bun:"total_output_tokens,notnull"`
	TotalCacheReadTokens int64      `bun:"total_cache_read_tokens,notnull"`
	LastUsedAt           *time.Time `bun:"last_used_at"`
	CreatedAt            time.Time  `bun:"created_at,notnull"`
	UpdatedAt            time.Time  `bun:"updated_at,notnull"`
}

type requestLogRow struct {
	bun.BaseModel `bun:"table:request_logs,alias:rl"`

	ID               string    `bun:"id,pk"`
	CreatedAt        time.Time `bun:"created_at,notnull"`
	ClientKeyID      string    `bun:"client_key_id,notnull"`
	ClientAgent      string    `bun:"client_agent,notnull"`
	Operation        string    `bun:"operation,notnull"`
	RejectStage      string    `bun:"reject_stage,notnull"`
	GroupID          string    `bun:"group_id,notnull"`
	RoutingStrategy  string    `bun:"routing_strategy,notnull"`
	InboundProtocol  string    `bun:"inbound_protocol,notnull"`
	UpstreamProtocol string    `bun:"upstream_protocol,notnull"`
	IsPassthrough    bool      `bun:"is_passthrough,notnull"`
	RequestedModel   string    `bun:"requested_model,notnull"`
	UpstreamModel    string    `bun:"upstream_model,notnull"`
	UpstreamID       string    `bun:"upstream_id,notnull"`
	UpstreamKeyID    string    `bun:"upstream_key_id,notnull"`
	StatusCode       int       `bun:"status_code,notnull"`
	ErrorClass       string    `bun:"error_class,notnull"`
	ErrorMessage     string    `bun:"error_message,notnull"`
	Attempts         int       `bun:"attempts,notnull"`
	Hedged           bool      `bun:"hedged,notnull"`
	HedgeWon         bool      `bun:"hedge_won,notnull"`
	CacheAffinityHit bool      `bun:"cache_affinity_hit,notnull"`
	TTFTMs           int64     `bun:"ttft_ms,notnull"`
	TotalMs          int64     `bun:"total_ms,notnull"`
	InputTokens      int64     `bun:"input_tokens,notnull"`
	OutputTokens     int64     `bun:"output_tokens,notnull"`
	CacheReadTokens  int64     `bun:"cache_read_tokens,notnull"`
	CacheWriteTokens int64     `bun:"cache_write_tokens,notnull"`
	EstimatedCostUSD float64   `bun:"estimated_cost_usd,notnull"`
	RequestShapeJSON string    `bun:"request_shape_json,notnull"`
	ScoreTraceJSON   string    `bun:"score_trace_json,notnull"`
	AttemptTrailJSON string    `bun:"attempt_trail_json,notnull"`
}

type errorRuleRow struct {
	bun.BaseModel `bun:"table:error_rules,alias:er"`

	ID                 string    `bun:"id,pk"`
	Name               string    `bun:"name,notnull"`
	Priority           int       `bun:"priority,notnull"`
	Enabled            bool      `bun:"enabled,notnull"`
	ScopeProtocol      string    `bun:"scope_protocol,notnull"`
	ScopeUpstreamID    string    `bun:"scope_upstream_id,notnull"`
	StatusCodesJSON    string    `bun:"status_codes_json,notnull"`
	KeywordPattern     string    `bun:"keyword_pattern,notnull"`
	Action             string    `bun:"action,notnull"`
	OverrideStatusCode int       `bun:"override_status_code,notnull"`
	CooldownSeconds    int       `bun:"cooldown_seconds,notnull"`
	CreatedAt          time.Time `bun:"created_at,notnull"`
	UpdatedAt          time.Time `bun:"updated_at,notnull"`
}

type runtimeCheckpointRow struct {
	bun.BaseModel `bun:"table:runtime_checkpoints,alias:rc"`

	Key         string    `bun:"key,pk"`
	PayloadZstd []byte    `bun:"payload_zstd,notnull"`
	UpdatedAt   time.Time `bun:"updated_at,notnull"`
}

// -----------------------------------------------------------------------------
// Query & stats DTOs
// -----------------------------------------------------------------------------

// RequestLogFilter defines pagination and filter criteria for ListRequestLogs.
type RequestLogFilter struct {
	Page          int
	PageSize      int
	Status        string // "", "all", "success", "error", "hedged", "cache_hit", "canceled", "stream_aborted"
	Protocol      string
	Operation     string
	Model         string
	GroupID       string
	UpstreamID    string
	UpstreamKeyID string
	ClientKeyID   string
	ErrorClass    string
	Query         string
}

// RequestLogPage holds a paginated slice of RequestLog summaries.
type RequestLogPage struct {
	Items    []domain.RequestLog `json:"items"`
	Total    int64               `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"pageSize"`
}

// TelemetryBucket is one aggregated time-series point for the Overview dashboard.
type TelemetryBucket struct {
	Timestamp    time.Time `json:"timestamp"`
	Requests     int64     `json:"requests"`
	Errors       int64     `json:"errors"`
	TTFTP50Ms    float64   `json:"ttftP50Ms"`
	TTFTP95Ms    float64   `json:"ttftP95Ms"`
	CacheHitRate float64   `json:"cacheHitRate"`
}

// OverviewStats aggregates request log telemetry over a trailing time window.
type OverviewStats struct {
	WindowMinutes int               `json:"windowMinutes"`
	TotalRequests int64             `json:"totalRequests"`
	SuccessCount  int64             `json:"successCount"`
	ErrorCount    int64             `json:"errorCount"`
	SuccessRate   float64           `json:"successRate"`
	TTFTP50Ms     float64           `json:"ttftP50Ms"`
	TTFTP95Ms     float64           `json:"ttftP95Ms"`
	AvgTPS        float64           `json:"avgTps"`
	CacheHitRate  float64           `json:"cacheHitRate"`
	HedgeRate     float64           `json:"hedgeRate"`
	HedgeWinRate  float64           `json:"hedgeWinRate"`
	Series        []TelemetryBucket `json:"series"`
}

// -----------------------------------------------------------------------------
// RouteGroups, GroupUpstreamBindings & GroupKeyBindings CRUD

func routeGroupRowFromDomain(g domain.RouteGroup, id, slug, name string, isCreate bool, createdAt, updatedAt time.Time) routeGroupRow {
	strategy := g.RoutingStrategy
	if strategy == "" {
		strategy = domain.StrategyAutoCost
	}
	firstTimeout := g.FirstContentTimeoutMs
	if firstTimeout <= 0 {
		firstTimeout = 15000
	}
	maxSwitches := g.MaxSwitches
	if maxSwitches < 0 {
		maxSwitches = 0
	}
	outlierPct := g.OutlierMaxEjectionPct
	if outlierPct <= 0 {
		outlierPct = 10
	}
	if outlierPct > 50 {
		outlierPct = 50
	}
	rawQueuePolicy := strings.TrimSpace(string(g.QueuePolicy))
	queuePolicy := normalizeQueuePolicy(g.QueuePolicy)
	queueMaxSize := g.QueueMaxSize
	queueTimeoutMs := g.QueueTimeoutMs
	stickyWaitMs := g.StickyWaitMs
	if isCreate && rawQueuePolicy == "" && queueMaxSize == 0 && queueTimeoutMs == 0 && stickyWaitMs == 0 {
		queueMaxSize = 128
		queueTimeoutMs = 2000
		stickyWaitMs = 1500
	} else {
		if queueMaxSize < 0 {
			queueMaxSize = 128
		}
		if queueTimeoutMs < 0 {
			queueTimeoutMs = 2000
		}
		if stickyWaitMs < 0 {
			stickyWaitMs = 1500
		}
	}
	return routeGroupRow{
		ID:                    id,
		Slug:                  slug,
		Name:                  name,
		Description:           g.Description,
		RoutingStrategy:       string(strategy),
		AllowCrossProtocol:    g.AllowCrossProtocol,
		HedgeEnabled:          g.HedgeEnabled,
		FirstContentTimeoutMs: firstTimeout,
		MaxSwitches:           maxSwitches,
		OutlierMaxEjectionPct: outlierPct,
		StickyEnabled:         g.StickyEnabled,
		ModelAllowlistJSON:    marshalJSONSlice(g.ModelAllowlist),
		FallbackGroupIDsJSON:  marshalJSONSlice(normalizeOrderedStrings(g.FallbackGroupIDs)),
		ModelFallbacksJSON:    marshalJSONStringSliceMap(g.ModelFallbacks),
		ContextFallbacksJSON:  marshalJSONMap(g.ContextFallbacks),
		QueuePolicy:           string(queuePolicy),
		QueueMaxSize:          queueMaxSize,
		QueueTimeoutMs:        queueTimeoutMs,
		StickyWaitMs:          stickyWaitMs,
		Enabled:               g.Enabled,
		CreatedAt:             createdAt.UTC(),
		UpdatedAt:             updatedAt.UTC(),
	}
}

func (r routeGroupRow) toDomain(bindings []domain.GroupUpstreamBinding, keyBindings []domain.GroupKeyBinding) domain.RouteGroup {
	if bindings == nil {
		bindings = []domain.GroupUpstreamBinding{}
	}
	if keyBindings == nil {
		keyBindings = []domain.GroupKeyBinding{}
	}
	return domain.RouteGroup{
		ID:                    r.ID,
		Slug:                  r.Slug,
		Name:                  r.Name,
		Description:           r.Description,
		RoutingStrategy:       domain.RoutingStrategy(r.RoutingStrategy),
		AllowCrossProtocol:    r.AllowCrossProtocol,
		HedgeEnabled:          r.HedgeEnabled,
		FirstContentTimeoutMs: r.FirstContentTimeoutMs,
		MaxSwitches:           r.MaxSwitches,
		OutlierMaxEjectionPct: r.OutlierMaxEjectionPct,
		StickyEnabled:         r.StickyEnabled,
		ModelAllowlist:        unmarshalJSONSlice(r.ModelAllowlistJSON),
		FallbackGroupIDs:      unmarshalJSONSlice(r.FallbackGroupIDsJSON),
		ModelFallbacks:        unmarshalJSONStringSliceMap(r.ModelFallbacksJSON),
		ContextFallbacks:      unmarshalJSONMap(r.ContextFallbacksJSON),
		QueuePolicy:           normalizeQueuePolicy(domain.QueuePolicy(r.QueuePolicy)),
		QueueMaxSize:          r.QueueMaxSize,
		QueueTimeoutMs:        r.QueueTimeoutMs,
		StickyWaitMs:          r.StickyWaitMs,
		Enabled:               r.Enabled,
		Bindings:              bindings,
		KeyBindings:           keyBindings,
		CreatedAt:             r.CreatedAt.UTC(),
		UpdatedAt:             r.UpdatedAt.UTC(),
	}
}

func (r groupUpstreamRow) toDomain() domain.GroupUpstreamBinding {
	return domain.GroupUpstreamBinding{
		GroupID:          r.GroupID,
		UpstreamID:       r.UpstreamID,
		PriorityOverride: cloneIntPtr(r.PriorityOverride),
		WeightOverride:   cloneIntPtr(r.WeightOverride),
		ModelRewrites:    unmarshalJSONMap(r.ModelRewritesJSON),
		ParamOverrides:   unmarshalJSONAnyMap(r.ParamOverridesJSON),
		ParamDeletes:     unmarshalJSONSlice(r.ParamDeletesJSON),
		HeaderOverrides:  unmarshalJSONMap(r.HeaderOverridesJSON),
		HeaderDeletes:    unmarshalJSONSlice(r.HeaderDeletesJSON),
	}
}

func (r groupKeyRow) toDomain() domain.GroupKeyBinding {
	return domain.GroupKeyBinding{
		GroupID:          r.GroupID,
		UpstreamKeyID:    r.UpstreamKeyID,
		PriorityOverride: cloneIntPtr(r.PriorityOverride),
		WeightOverride:   cloneIntPtr(r.WeightOverride),
	}
}

func upstreamRowFromDomain(c *Cipher, u domain.Upstream, id, name, baseURL string, isCreate bool, createdAt, updatedAt time.Time) (upstreamRow, error) {
	costMult := u.CostMultiplier
	if costMult <= 0 {
		costMult = 1.0
	}
	weight := u.DefaultWeight
	if weight <= 0 {
		weight = 100
	}
	upType := domain.UpstreamType(strings.TrimSpace(string(u.UpstreamType)))
	if upType == "" {
		upType = domain.UpstreamTypeAuto
	}

	var mgmtCiphertext, mgmtHint string
	if !u.ClearMgmtToken {
		if mgmtPlain := strings.TrimSpace(u.MgmtTokenPlain); mgmtPlain != "" {
			var err error
			mgmtCiphertext, err = c.Encrypt(mgmtPlain)
			if err != nil {
				return upstreamRow{}, err
			}
			mgmtHint = domain.MaskSecret(mgmtPlain)
		}
	}

	return upstreamRow{
		ID:                       id,
		Name:                     name,
		Protocol:                 string(u.Protocol),
		BaseURL:                  baseURL,
		ProxyURL:                 strings.TrimSpace(u.ProxyURL),
		ExtraHeadersJSON:         marshalJSONMap(u.ExtraHeaders),
		AuthHeader:               strings.TrimSpace(u.AuthHeader),
		CostMultiplier:           costMult,
		DefaultPriority:          u.DefaultPriority,
		DefaultWeight:            weight,
		SupportedModelsJSON:      marshalJSONSlice(u.SupportedModels),
		ModelAliasesJSON:         marshalJSONMap(u.ModelAliases),
		ProbeModel:               strings.TrimSpace(u.ProbeModel),
		ParamOverridesJSON:       marshalJSONAnyMap(u.ParamOverrides),
		ParamDeletesJSON:         marshalJSONSlice(normalizeOrderedStrings(u.ParamDeletes)),
		HeaderOverridesJSON:      marshalJSONMap(u.HeaderOverrides),
		HeaderDeletesJSON:        marshalJSONSlice(normalizeOrderedStrings(u.HeaderDeletes)),
		DisabledCapabilitiesJSON: marshalCapabilities(u.DisabledCapabilities),
		UpstreamType:             string(upType),
		MgmtUserID:               strings.TrimSpace(u.MgmtUserID),
		MgmtTokenCiphertext:      mgmtCiphertext,
		MgmtTokenHint:            mgmtHint,
		SyncConfigJSON:           marshalSyncConfig(u.SyncConfig, isCreate),
		BalanceConfigJSON:        marshalBalanceConfig(u.BalanceConfig, isCreate),
		BalanceSnapshotJSON:      marshalBalanceSnapshot(u.BalanceSnapshot),
		Enabled:                  u.Enabled,
		CreatedAt:                createdAt.UTC(),
		UpdatedAt:                updatedAt.UTC(),
	}, nil
}

func (r upstreamRow) toDomain(c *Cipher, keys []domain.UpstreamKey) (domain.Upstream, error) {
	if keys == nil {
		keys = []domain.UpstreamKey{}
	}
	upType := domain.UpstreamType(strings.TrimSpace(r.UpstreamType))
	if upType == "" {
		upType = domain.UpstreamTypeAuto
	}

	var mgmtPlain string
	if strings.TrimSpace(r.MgmtTokenCiphertext) != "" {
		var err error
		mgmtPlain, err = c.Decrypt(r.MgmtTokenCiphertext)
		if err != nil {
			return domain.Upstream{}, err
		}
	}
	costMult := r.CostMultiplier
	if costMult <= 0 {
		costMult = 1.0
	}

	return domain.Upstream{
		ID:                   r.ID,
		Name:                 r.Name,
		Protocol:             domain.Protocol(r.Protocol),
		BaseURL:              r.BaseURL,
		ProxyURL:             r.ProxyURL,
		AuthHeader:           r.AuthHeader,
		ExtraHeaders:         unmarshalJSONMap(r.ExtraHeadersJSON),
		CostMultiplier:       costMult,
		DefaultPriority:      r.DefaultPriority,
		DefaultWeight:        r.DefaultWeight,
		SupportedModels:      unmarshalJSONSlice(r.SupportedModelsJSON),
		ModelAliases:         unmarshalJSONMap(r.ModelAliasesJSON),
		ProbeModel:           r.ProbeModel,
		ParamOverrides:       unmarshalJSONAnyMap(r.ParamOverridesJSON),
		ParamDeletes:         unmarshalJSONSlice(r.ParamDeletesJSON),
		HeaderOverrides:      unmarshalJSONMap(r.HeaderOverridesJSON),
		HeaderDeletes:        unmarshalJSONSlice(r.HeaderDeletesJSON),
		DisabledCapabilities: unmarshalCapabilities(r.DisabledCapabilitiesJSON),
		UpstreamType:         upType,
		MgmtUserID:           r.MgmtUserID,
		MgmtTokenPlain:       mgmtPlain,
		MgmtTokenHint:        r.MgmtTokenHint,
		SyncConfig:           unmarshalSyncConfig(r.SyncConfigJSON),
		BalanceConfig:        unmarshalBalanceConfig(r.BalanceConfigJSON),
		BalanceSnapshot:      unmarshalBalanceSnapshot(r.BalanceSnapshotJSON),
		Enabled:              r.Enabled,
		Keys:                 keys,
		CreatedAt:            r.CreatedAt.UTC(),
		UpdatedAt:            r.UpdatedAt.UTC(),
	}, nil
}

func (r upstreamKeyRow) toDomain(c *Cipher, groupIDs []string) (domain.UpstreamKey, error) {
	plain, err := c.Decrypt(r.SecretCiphertext)
	if err != nil {
		return domain.UpstreamKey{}, err
	}
	groupMult := r.GroupMultiplier
	if groupMult <= 0 {
		groupMult = 1.0
	}
	return domain.UpstreamKey{
		ID:                   r.ID,
		UpstreamID:           r.UpstreamID,
		Name:                 r.Name,
		SecretPlain:          plain,
		SecretHint:           r.SecretHint,
		MaxConcurrency:       r.MaxConcurrency,
		RPMLimit:             r.RPMLimit,
		TPMLimit:             r.TPMLimit,
		PriorityOverride:     cloneIntPtr(r.PriorityOverride),
		WeightOverride:       cloneIntPtr(r.WeightOverride),
		GroupMultiplier:      groupMult,
		ModelAllowlist:       unmarshalJSONSlice(r.ModelAllowlistJSON),
		ModelSyncExclusions:  unmarshalJSONSlice(r.ModelSyncExclusionsJSON),
		DisabledCapabilities: unmarshalCapabilities(r.DisabledCapabilitiesJSON),
		GroupIDs:             normalizeGroupIDs(groupIDs),
		UpstreamGroup:        r.UpstreamGroup,
		ManagedSource:        r.ManagedSource,
		ManagedTokenID:       r.ManagedTokenID,
		RatioSource:          r.RatioSource,
		RatioSyncedAt:        cloneTimePtr(r.RatioSyncedAt),
		BalanceSnapshot:      unmarshalBalanceSnapshot(r.BalanceSnapshotJSON),
		Enabled:              r.Enabled,
		CreatedAt:            r.CreatedAt.UTC(),
		UpdatedAt:            r.UpdatedAt.UTC(),
	}, nil
}

func isZeroBalanceConfig(cfg domain.UpstreamBalanceConfig) bool {
	return !cfg.AutoCheckEnabled &&
		cfg.IntervalMinutes == 0 &&
		cfg.LowThreshold == 0 &&
		!cfg.AutoDisableOnEmpty &&
		(cfg.Custom == nil || (!cfg.Custom.Enabled && cfg.Custom.URL == "" && cfg.Custom.JSONPath == ""))
}

func marshalBalanceConfig(cfg domain.UpstreamBalanceConfig, isCreate bool) string {
	if isCreate && isZeroBalanceConfig(cfg) {
		cfg = domain.DefaultUpstreamBalanceConfig()
	} else if cfg.IntervalMinutes <= 0 {
		cfg.IntervalMinutes = 60
	}
	if cfg.LowThreshold < 0 {
		cfg.LowThreshold = 0
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalBalanceConfig(raw string) domain.UpstreamBalanceConfig {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" || raw == "null" {
		return domain.DefaultUpstreamBalanceConfig()
	}
	var cfg domain.UpstreamBalanceConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return domain.DefaultUpstreamBalanceConfig()
	}
	if cfg.IntervalMinutes <= 0 {
		cfg.IntervalMinutes = 60
	}
	if cfg.LowThreshold < 0 {
		cfg.LowThreshold = 0
	}
	return cfg
}

func marshalBalanceSnapshot(snap *domain.BalanceSnapshot) string {
	if snap == nil {
		return ""
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return ""
	}
	return string(b)
}

func unmarshalBalanceSnapshot(raw string) *domain.BalanceSnapshot {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "{}" {
		return nil
	}
	var snap domain.BalanceSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return nil
	}
	snap.CheckedAt = cloneTimePtr(snap.CheckedAt)
	snap.LastSuccessAt = cloneTimePtr(snap.LastSuccessAt)
	return &snap
}

func isZeroSyncConfig(cfg domain.UpstreamSyncConfig) bool {
	return !cfg.AutoSyncEnabled &&
		cfg.IntervalMinutes == 0 &&
		!cfg.ExcludeAutoGroup &&
		!cfg.AutoCreateGroups &&
		!cfg.AdoptExistingTokens &&
		cfg.LastSyncedAt == nil &&
		cfg.LastSyncStatus == "" &&
		cfg.LastSyncMessage == ""
}

func marshalSyncConfig(cfg domain.UpstreamSyncConfig, isCreate bool) string {
	if isCreate && isZeroSyncConfig(cfg) {
		cfg = domain.DefaultUpstreamSyncConfig()
	} else if cfg.IntervalMinutes <= 0 {
		cfg.IntervalMinutes = 60
	}
	cfg.LastSyncedAt = cloneTimePtr(cfg.LastSyncedAt)
	b, err := json.Marshal(cfg)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalSyncConfig(raw string) domain.UpstreamSyncConfig {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" || raw == "null" {
		return domain.DefaultUpstreamSyncConfig()
	}
	var cfg domain.UpstreamSyncConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return domain.DefaultUpstreamSyncConfig()
	}
	if cfg.IntervalMinutes <= 0 {
		cfg.IntervalMinutes = 60
	}
	cfg.LastSyncedAt = cloneTimePtr(cfg.LastSyncedAt)
	return cfg
}

func normalizeGroupIDs(groupIDs []string) []string {
	if len(groupIDs) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(groupIDs))
	out := make([]string, 0, len(groupIDs))
	for _, gid := range groupIDs {
		trimmed := strings.TrimSpace(gid)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	sort.Strings(out)
	return out
}

func (r modelPriceRow) toDomain() domain.ModelPrice {
	src := strings.TrimSpace(r.Source)
	if src == "" {
		src = domain.ModelPriceSourceManual
	}
	return domain.ModelPrice{
		ID:               r.ID,
		ModelPattern:     r.ModelPattern,
		Vendor:           r.Vendor,
		InputPerMillion:  r.InputPerMillion,
		OutputPerMillion: r.OutputPerMillion,
		CacheReadRatio:   r.CacheReadRatio,
		CacheWriteRatio:  r.CacheWriteRatio,
		Source:           src,
		UpdatedAt:        r.UpdatedAt.UTC(),
	}
}

func (r clientKeyRow) toDomain() domain.ClientKey {
	var lastUsed *time.Time
	if r.LastUsedAt != nil {
		t := r.LastUsedAt.UTC()
		lastUsed = &t
	}
	return domain.ClientKey{
		ID:                   r.ID,
		Name:                 r.Name,
		TokenHash:            r.TokenHash,
		TokenPrefix:          r.TokenPrefix,
		AllowedGroupIDs:      unmarshalJSONSlice(r.AllowedGroupIDsJSON),
		DefaultGroupID:       r.DefaultGroupID,
		ModelAllowlist:       unmarshalJSONSlice(r.ModelAllowlistJSON),
		MaxConcurrency:       r.MaxConcurrency,
		RPMLimit:             r.RPMLimit,
		TPMLimit:             r.TPMLimit,
		Enabled:              r.Enabled,
		TotalRequests:        r.TotalRequests,
		TotalInputTokens:     r.TotalInputTokens,
		TotalOutputTokens:    r.TotalOutputTokens,
		TotalCacheReadTokens: r.TotalCacheReadTokens,
		LastUsedAt:           lastUsed,
		CreatedAt:            r.CreatedAt.UTC(),
		UpdatedAt:            r.UpdatedAt.UTC(),
	}
}

func (r errorRuleRow) toDomain() domain.ErrorRule {
	return domain.ErrorRule{
		ID:                 r.ID,
		Name:               r.Name,
		Priority:           r.Priority,
		Enabled:            r.Enabled,
		ScopeProtocol:      domain.Protocol(r.ScopeProtocol),
		ScopeUpstreamID:    r.ScopeUpstreamID,
		StatusCodes:        unmarshalIntSlice(r.StatusCodesJSON),
		KeywordPattern:     r.KeywordPattern,
		Action:             domain.ErrorRuleAction(r.Action),
		OverrideStatusCode: r.OverrideStatusCode,
		CooldownSeconds:    r.CooldownSeconds,
		CreatedAt:          r.CreatedAt.UTC(),
		UpdatedAt:          r.UpdatedAt.UTC(),
	}
}

func requestLogRowFromDomain(l domain.RequestLog) requestLogRow {
	id := strings.TrimSpace(l.ID)
	if id == "" {
		id = domain.NewID("req")
	}
	createdAt := l.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	} else {
		createdAt = createdAt.UTC()
	}
	attempts := l.Attempts
	if attempts < 0 {
		attempts = 0
	}

	scoreTraceJSON := "[]"
	if len(l.ScoreTrace) > 0 {
		if b, err := json.Marshal(l.ScoreTrace); err == nil {
			scoreTraceJSON = string(b)
		}
	}
	attemptTrailJSON := "[]"
	if len(l.AttemptTrail) > 0 {
		if b, err := json.Marshal(l.AttemptTrail); err == nil {
			attemptTrailJSON = string(b)
		}
	}

	return requestLogRow{
		ID:               id,
		CreatedAt:        createdAt,
		ClientKeyID:      l.ClientKeyID,
		ClientAgent:      strings.TrimSpace(l.ClientAgent),
		Operation:        strings.TrimSpace(l.Operation),
		RejectStage:      strings.TrimSpace(l.RejectStage),
		GroupID:          l.GroupID,
		RoutingStrategy:  string(l.RoutingStrategy),
		InboundProtocol:  string(l.InboundProtocol),
		UpstreamProtocol: string(l.UpstreamProtocol),
		IsPassthrough:    l.IsPassthrough,
		RequestedModel:   l.RequestedModel,
		UpstreamModel:    l.UpstreamModel,
		UpstreamID:       l.UpstreamID,
		UpstreamKeyID:    l.UpstreamKeyID,
		StatusCode:       l.StatusCode,
		ErrorClass:       string(l.ErrorClass),
		ErrorMessage:     domain.TruncateUTF8Bytes(l.ErrorMessage, maxErrorMessageBytes),
		Attempts:         attempts,
		Hedged:           l.Hedged,
		HedgeWon:         l.HedgeWon,
		CacheAffinityHit: l.CacheAffinityHit,
		TTFTMs:           l.TTFTMs,
		TotalMs:          l.TotalMs,
		InputTokens:      l.InputTokens,
		OutputTokens:     l.OutputTokens,
		CacheReadTokens:  l.CacheReadTokens,
		CacheWriteTokens: l.CacheWriteTokens,
		EstimatedCostUSD: l.EstimatedCostUSD,
		RequestShapeJSON: marshalRequestShape(l.RequestShape),
		ScoreTraceJSON:   scoreTraceJSON,
		AttemptTrailJSON: attemptTrailJSON,
	}
}

func (r requestLogRow) toDomain(includeDetail bool) domain.RequestLog {
	l := domain.RequestLog{
		ID:               r.ID,
		CreatedAt:        r.CreatedAt.UTC(),
		ClientKeyID:      r.ClientKeyID,
		ClientAgent:      r.ClientAgent,
		Operation:        r.Operation,
		RejectStage:      r.RejectStage,
		GroupID:          r.GroupID,
		RoutingStrategy:  domain.RoutingStrategy(r.RoutingStrategy),
		InboundProtocol:  domain.Protocol(r.InboundProtocol),
		UpstreamProtocol: domain.Protocol(r.UpstreamProtocol),
		IsPassthrough:    r.IsPassthrough,
		RequestedModel:   r.RequestedModel,
		UpstreamModel:    r.UpstreamModel,
		UpstreamID:       r.UpstreamID,
		UpstreamKeyID:    r.UpstreamKeyID,
		StatusCode:       r.StatusCode,
		ErrorClass:       domain.ErrorClass(r.ErrorClass),
		ErrorMessage:     r.ErrorMessage,
		Attempts:         r.Attempts,
		Hedged:           r.Hedged,
		HedgeWon:         r.HedgeWon,
		CacheAffinityHit: r.CacheAffinityHit,
		TTFTMs:           r.TTFTMs,
		TotalMs:          r.TotalMs,
		InputTokens:      r.InputTokens,
		OutputTokens:     r.OutputTokens,
		CacheReadTokens:  r.CacheReadTokens,
		CacheWriteTokens: r.CacheWriteTokens,
		EstimatedCostUSD: r.EstimatedCostUSD,
		RequestShape:     unmarshalRequestShape(r.RequestShapeJSON),
	}
	if includeDetail {
		if raw := strings.TrimSpace(r.ScoreTraceJSON); raw != "" && raw != "{}" && raw != "null" {
			var trace []domain.CandidateScoreTrace
			if err := json.Unmarshal([]byte(raw), &trace); err == nil {
				l.ScoreTrace = trace
			}
		}
		if raw := strings.TrimSpace(r.AttemptTrailJSON); raw != "" && raw != "{}" && raw != "null" {
			var trail []domain.AttemptRecord
			if err := json.Unmarshal([]byte(raw), &trail); err == nil {
				l.AttemptTrail = trail
			}
		}
	}
	return l
}

func marshalJSONSlice(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func unmarshalJSONSlice(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []string{}
	}
	return out
}

func marshalJSONMap(m map[string]string) string {
	if len(m) == 0 {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalJSONMap(raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return map[string]string{}
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return map[string]string{}
	}
	return out
}

func clampNonNegative(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

func normalizeQueuePolicy(p domain.QueuePolicy) domain.QueuePolicy {
	switch domain.QueuePolicy(strings.TrimSpace(string(p))) {
	case domain.QueuePolicyBlock:
		return domain.QueuePolicyBlock
	case domain.QueuePolicyReject:
		return domain.QueuePolicyReject
	case domain.QueuePolicyDropOldest:
		return domain.QueuePolicyDropOldest
	default:
		return domain.QueuePolicyBlock
	}
}

func isValidErrorRuleAction(a domain.ErrorRuleAction) bool {
	switch a {
	case domain.ErrorActionPassthroughStop,
		domain.ErrorActionRetrySwitch,
		domain.ErrorActionCooldownKey,
		domain.ErrorActionBlockModel,
		domain.ErrorActionContextExceeded:
		return true
	default:
		return false
	}
}

func normalizeOrderedStrings(items []string) []string {
	if len(items) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func marshalJSONStringSliceMap(m map[string][]string) string {
	if len(m) == 0 {
		return "{}"
	}
	cleaned := make(map[string][]string, len(m))
	for k, vals := range m {
		tk := strings.TrimSpace(k)
		if tk == "" {
			continue
		}
		cleaned[tk] = normalizeOrderedStrings(vals)
	}
	if len(cleaned) == 0 {
		return "{}"
	}
	b, err := json.Marshal(cleaned)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalJSONStringSliceMap(raw string) map[string][]string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return map[string][]string{}
	}
	var out map[string][]string
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return map[string][]string{}
	}
	for k, vals := range out {
		if vals == nil {
			out[k] = []string{}
		}
	}
	return out
}

func marshalJSONAnyMap(m map[string]any) string {
	if len(m) == 0 {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalJSONAnyMap(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func marshalCapabilities(caps []domain.Capability) string {
	if len(caps) == 0 {
		return "[]"
	}
	seen := make(map[domain.Capability]struct{}, len(caps))
	out := make([]domain.Capability, 0, len(caps))
	for _, c := range caps {
		trimmed := domain.Capability(strings.TrimSpace(string(c)))
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return "[]"
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func unmarshalCapabilities(raw string) []domain.Capability {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return []domain.Capability{}
	}
	var out []domain.Capability
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []domain.Capability{}
	}
	return out
}

func marshalIntSlice(items []int) string {
	if len(items) == 0 {
		return "[]"
	}
	seen := make(map[int]struct{}, len(items))
	out := make([]int, 0, len(items))
	for _, v := range items {
		if v <= 0 {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	if len(out) == 0 {
		return "[]"
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func unmarshalIntSlice(raw string) []int {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return []int{}
	}
	var out []int
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []int{}
	}
	return out
}

func marshalRequestShape(shape *domain.RequestShapeSummary) string {
	if shape == nil {
		return "{}"
	}
	b, err := json.Marshal(shape)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalRequestShape(raw string) *domain.RequestShapeSummary {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" || raw == "null" {
		return nil
	}
	var shape domain.RequestShapeSummary
	if err := json.Unmarshal([]byte(raw), &shape); err != nil {
		return nil
	}
	return &shape
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneTimePtr(p *time.Time) *time.Time {
	if p == nil {
		return nil
	}
	v := p.UTC()
	return &v
}

func mapDBError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	msg := err.Error()
	if strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "duplicate key value violates unique constraint") ||
		strings.Contains(msg, "SQLSTATE 23505") {
		return fmt.Errorf("%w: %v", ErrConflict, err)
	}
	return err
}

type storedServerChanMaxSettings struct {
	Enabled                  bool       `json:"enabled"`
	SendKeyCiphertext        string     `json:"sendKeyCiphertext,omitempty"`
	SendKeyHint              string     `json:"sendKeyHint,omitempty"`
	Endpoint                 string     `json:"endpoint,omitempty"`
	Tags                     []string   `json:"tags,omitempty"`
	ConsoleURL               string     `json:"consoleUrl,omitempty"`
	ActionMotionEnabled      *bool      `json:"actionMotionEnabled,omitempty"`
	RepeatCooldownMinutes    int        `json:"repeatCooldownMinutes,omitempty"`
	NotifyOnBalanceLow       *bool      `json:"notifyOnBalanceLow,omitempty"`
	NotifyOnBalanceEmpty     *bool      `json:"notifyOnBalanceEmpty,omitempty"`
	NotifyOnBalanceError     *bool      `json:"notifyOnBalanceError,omitempty"`
	NotifyOnBalanceRecovered *bool      `json:"notifyOnBalanceRecovered,omitempty"`
	LastPushAt               *time.Time `json:"lastPushAt,omitempty"`
	LastPushID               string     `json:"lastPushId,omitempty"`
	LastError                string     `json:"lastError,omitempty"`
}

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/notify"
)

const (
	maxErrorMessageBytes     = 512
	vernierClientTokenPrefix = "sk-vrn-"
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
// -----------------------------------------------------------------------------

func (s *Store) ListRouteGroups(ctx context.Context) ([]domain.RouteGroup, error) {
	var rows []routeGroupRow
	if err := s.db.NewSelect().Model(&rows).OrderExpr("created_at ASC, id ASC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	var bindingRows []groupUpstreamRow
	if err := s.db.NewSelect().Model(&bindingRows).OrderExpr("group_id ASC, upstream_id ASC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	var keyBindingRows []groupKeyRow
	if err := s.db.NewSelect().Model(&keyBindingRows).OrderExpr("group_id ASC, upstream_key_id ASC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	bindingsByGroup := make(map[string][]domain.GroupUpstreamBinding, len(rows))
	for _, b := range bindingRows {
		bindingsByGroup[b.GroupID] = append(bindingsByGroup[b.GroupID], b.toDomain())
	}

	keyBindingsByGroup := make(map[string][]domain.GroupKeyBinding, len(rows))
	for _, kb := range keyBindingRows {
		keyBindingsByGroup[kb.GroupID] = append(keyBindingsByGroup[kb.GroupID], kb.toDomain())
	}

	out := make([]domain.RouteGroup, 0, len(rows))
	for _, r := range rows {
		g := r.toDomain(bindingsByGroup[r.ID], keyBindingsByGroup[r.ID])
		out = append(out, g)
	}
	return out, nil
}

func (s *Store) GetRouteGroup(ctx context.Context, idOrSlug string) (*domain.RouteGroup, error) {
	idOrSlug = strings.TrimSpace(idOrSlug)
	if idOrSlug == "" {
		return nil, ErrNotFound
	}
	var row routeGroupRow
	err := s.db.NewSelect().
		Model(&row).
		Where("id = ? OR slug = ?", idOrSlug, idOrSlug).
		Limit(1).
		Scan(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}

	var bindingRows []groupUpstreamRow
	if err := s.db.NewSelect().
		Model(&bindingRows).
		Where("group_id = ?", row.ID).
		OrderExpr("upstream_id ASC").
		Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	bindings := make([]domain.GroupUpstreamBinding, 0, len(bindingRows))
	for _, b := range bindingRows {
		bindings = append(bindings, b.toDomain())
	}

	var keyBindingRows []groupKeyRow
	if err := s.db.NewSelect().
		Model(&keyBindingRows).
		Where("group_id = ?", row.ID).
		OrderExpr("upstream_key_id ASC").
		Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	keyBindings := make([]domain.GroupKeyBinding, 0, len(keyBindingRows))
	for _, kb := range keyBindingRows {
		keyBindings = append(keyBindings, kb.toDomain())
	}

	g := row.toDomain(bindings, keyBindings)
	return &g, nil
}

func (s *Store) CreateRouteGroup(ctx context.Context, g *domain.RouteGroup) (*domain.RouteGroup, error) {
	if g == nil {
		return nil, fmt.Errorf("%w: nil route group", ErrInvalidArgument)
	}
	slug := strings.TrimSpace(g.Slug)
	name := strings.TrimSpace(g.Name)
	if slug == "" || name == "" {
		return nil, fmt.Errorf("%w: slug and name are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	id := strings.TrimSpace(g.ID)
	if id == "" {
		id = NewID("grp")
	}
	row := routeGroupRowFromDomain(*g, id, slug, name, true, now, now)

	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewInsert().Model(&row).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		if err := insertGroupBindingsTx(ctx, tx, row.ID, g.Bindings); err != nil {
			return err
		}
		if len(g.KeyBindings) > 0 {
			if err := insertGroupKeyBindingsTx(ctx, tx, row.ID, g.KeyBindings); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetRouteGroup(ctx, row.ID)
}

func (s *Store) UpdateRouteGroup(ctx context.Context, g *domain.RouteGroup) (*domain.RouteGroup, error) {
	if g == nil || strings.TrimSpace(g.ID) == "" {
		return nil, fmt.Errorf("%w: route group id is required", ErrInvalidArgument)
	}
	slug := strings.TrimSpace(g.Slug)
	name := strings.TrimSpace(g.Name)
	if slug == "" || name == "" {
		return nil, fmt.Errorf("%w: slug and name are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	row := routeGroupRowFromDomain(*g, strings.TrimSpace(g.ID), slug, name, false, g.CreatedAt, now)

	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.NewUpdate().
			Model(&row).
			ExcludeColumn("created_at").
			WherePK().
			Exec(ctx)
		if err != nil {
			return mapDBError(err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		if _, err := tx.NewDelete().Model((*groupUpstreamRow)(nil)).Where("group_id = ?", row.ID).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		if err := insertGroupBindingsTx(ctx, tx, row.ID, g.Bindings); err != nil {
			return err
		}
		if g.KeyBindingsSet {
			if _, err := tx.NewDelete().Model((*groupKeyRow)(nil)).Where("group_id = ?", row.ID).Exec(ctx); err != nil {
				return mapDBError(err)
			}
			if err := insertGroupKeyBindingsTx(ctx, tx, row.ID, g.KeyBindings); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetRouteGroup(ctx, row.ID)
}

func (s *Store) ReplaceGroupBindings(ctx context.Context, groupID string, bindings []domain.GroupUpstreamBinding) error {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return fmt.Errorf("%w: group id is required", ErrInvalidArgument)
	}
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		exists, err := tx.NewSelect().Model((*routeGroupRow)(nil)).Where("id = ?", groupID).Exists(ctx)
		if err != nil {
			return mapDBError(err)
		}
		if !exists {
			return ErrNotFound
		}
		if _, err := tx.NewDelete().Model((*groupUpstreamRow)(nil)).Where("group_id = ?", groupID).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		return insertGroupBindingsTx(ctx, tx, groupID, bindings)
	})
}

func (s *Store) ReplaceGroupKeyBindings(ctx context.Context, groupID string, bindings []domain.GroupKeyBinding) error {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return fmt.Errorf("%w: group id is required", ErrInvalidArgument)
	}
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		exists, err := tx.NewSelect().Model((*routeGroupRow)(nil)).Where("id = ?", groupID).Exists(ctx)
		if err != nil {
			return mapDBError(err)
		}
		if !exists {
			return ErrNotFound
		}
		if _, err := tx.NewDelete().Model((*groupKeyRow)(nil)).Where("group_id = ?", groupID).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		return insertGroupKeyBindingsTx(ctx, tx, groupID, bindings)
	})
}

func (s *Store) DeleteRouteGroup(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	var row routeGroupRow
	err := s.db.NewSelect().Model(&row).Column("id", "slug").Where("id = ?", id).Scan(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if row.Slug == "default" {
		return ErrCannotDeleteDefaultGroup
	}
	res, err := s.db.NewDelete().Model((*routeGroupRow)(nil)).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func insertGroupBindingsTx(ctx context.Context, tx bun.Tx, groupID string, bindings []domain.GroupUpstreamBinding) error {
	if len(bindings) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(bindings))
	rows := make([]groupUpstreamRow, 0, len(bindings))
	for _, b := range bindings {
		uid := strings.TrimSpace(b.UpstreamID)
		if uid == "" {
			continue
		}
		if _, dup := seen[uid]; dup {
			continue
		}
		seen[uid] = struct{}{}
		rows = append(rows, groupUpstreamRow{
			GroupID:             groupID,
			UpstreamID:          uid,
			PriorityOverride:    cloneIntPtr(b.PriorityOverride),
			WeightOverride:      cloneIntPtr(b.WeightOverride),
			ModelRewritesJSON:   marshalJSONMap(b.ModelRewrites),
			ParamOverridesJSON:  marshalJSONAnyMap(b.ParamOverrides),
			ParamDeletesJSON:    marshalJSONSlice(normalizeOrderedStrings(b.ParamDeletes)),
			HeaderOverridesJSON: marshalJSONMap(b.HeaderOverrides),
			HeaderDeletesJSON:   marshalJSONSlice(normalizeOrderedStrings(b.HeaderDeletes)),
		})
	}
	if len(rows) == 0 {
		return nil
	}
	if _, err := tx.NewInsert().Model(&rows).Exec(ctx); err != nil {
		return mapDBError(err)
	}
	return nil
}

func insertGroupKeyBindingsTx(ctx context.Context, tx bun.Tx, groupID string, bindings []domain.GroupKeyBinding) error {
	if len(bindings) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(bindings))
	rows := make([]groupKeyRow, 0, len(bindings))
	for _, kb := range bindings {
		kid := strings.TrimSpace(kb.UpstreamKeyID)
		if kid == "" {
			continue
		}
		if _, dup := seen[kid]; dup {
			continue
		}
		seen[kid] = struct{}{}
		rows = append(rows, groupKeyRow{
			GroupID:          groupID,
			UpstreamKeyID:    kid,
			PriorityOverride: cloneIntPtr(kb.PriorityOverride),
			WeightOverride:   cloneIntPtr(kb.WeightOverride),
		})
	}
	if len(rows) == 0 {
		return nil
	}
	if _, err := tx.NewInsert().Model(&rows).Exec(ctx); err != nil {
		return mapDBError(err)
	}
	return nil
}

// -----------------------------------------------------------------------------
// Upstreams CRUD
// -----------------------------------------------------------------------------

func (s *Store) ListUpstreams(ctx context.Context) ([]domain.Upstream, error) {
	var rows []upstreamRow
	if err := s.db.NewSelect().Model(&rows).OrderExpr("created_at ASC, id ASC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	keys, err := s.ListUpstreamKeys(ctx, "")
	if err != nil {
		return nil, err
	}
	keysByUpstream := make(map[string][]domain.UpstreamKey, len(rows))
	for _, k := range keys {
		keysByUpstream[k.UpstreamID] = append(keysByUpstream[k.UpstreamID], k)
	}

	out := make([]domain.Upstream, 0, len(rows))
	for _, r := range rows {
		u, err := r.toDomain(s.cipher, keysByUpstream[r.ID])
		if err != nil {
			return nil, fmt.Errorf("store: decrypt upstream %s: %w", r.ID, err)
		}
		out = append(out, u)
	}
	return out, nil
}

func (s *Store) GetUpstream(ctx context.Context, id string) (*domain.Upstream, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	var row upstreamRow
	if err := s.db.NewSelect().Model(&row).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	keys, err := s.ListUpstreamKeys(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	u, err := row.toDomain(s.cipher, keys)
	if err != nil {
		return nil, fmt.Errorf("store: decrypt upstream %s: %w", row.ID, err)
	}
	return &u, nil
}

func (s *Store) CreateUpstream(ctx context.Context, u *domain.Upstream) (*domain.Upstream, error) {
	if u == nil {
		return nil, fmt.Errorf("%w: nil upstream", ErrInvalidArgument)
	}
	name := strings.TrimSpace(u.Name)
	baseURL := strings.TrimRight(strings.TrimSpace(u.BaseURL), "/")
	if name == "" || baseURL == "" || strings.TrimSpace(string(u.Protocol)) == "" {
		return nil, fmt.Errorf("%w: name, protocol, and base_url are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	id := strings.TrimSpace(u.ID)
	if id == "" {
		id = NewID("up")
	}
	row, err := upstreamRowFromDomain(s.cipher, *u, id, name, baseURL, true, now, now)
	if err != nil {
		return nil, err
	}
	if _, err := s.db.NewInsert().Model(&row).Exec(ctx); err != nil {
		return nil, mapDBError(err)
	}
	created, err := row.toDomain(s.cipher, nil)
	if err != nil {
		return nil, err
	}
	return &created, nil
}

func (s *Store) UpdateUpstream(ctx context.Context, u *domain.Upstream) (*domain.Upstream, error) {
	if u == nil || strings.TrimSpace(u.ID) == "" {
		return nil, fmt.Errorf("%w: upstream id is required", ErrInvalidArgument)
	}
	name := strings.TrimSpace(u.Name)
	baseURL := strings.TrimRight(strings.TrimSpace(u.BaseURL), "/")
	if name == "" || baseURL == "" || strings.TrimSpace(string(u.Protocol)) == "" {
		return nil, fmt.Errorf("%w: name, protocol, and base_url are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	row, err := upstreamRowFromDomain(s.cipher, *u, strings.TrimSpace(u.ID), name, baseURL, false, u.CreatedAt, now)
	if err != nil {
		return nil, err
	}

	exclude := []string{"created_at", "balance_snapshot_json"}
	if u.ClearMgmtToken {
		row.MgmtTokenCiphertext = ""
		row.MgmtTokenHint = ""
	} else if strings.TrimSpace(u.MgmtTokenPlain) == "" {
		exclude = append(exclude, "mgmt_token_ciphertext", "mgmt_token_hint")
	}
	if isZeroSyncConfig(u.SyncConfig) {
		exclude = append(exclude, "sync_config_json")
	}
	if !u.BalanceConfigSet && isZeroBalanceConfig(u.BalanceConfig) {
		exclude = append(exclude, "balance_config_json")
	}

	res, err := s.db.NewUpdate().
		Model(&row).
		ExcludeColumn(exclude...).
		WherePK().
		Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetUpstream(ctx, row.ID)
}

func (s *Store) UpdateUpstreamMgmtAuthAndSync(ctx context.Context, upstreamID string, mgmtUserID string, mgmtTokenPlain string, syncCfg *domain.UpstreamSyncConfig) (*domain.Upstream, error) {
	upstreamID = strings.TrimSpace(upstreamID)
	if upstreamID == "" {
		return nil, ErrNotFound
	}

	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		var row upstreamRow
		if err := tx.NewSelect().Model(&row).Where("id = ?", upstreamID).Scan(ctx); err != nil {
			return mapDBError(err)
		}

		q := tx.NewUpdate().
			Model((*upstreamRow)(nil)).
			Set("updated_at = ?", time.Now().UTC()).
			Where("id = ?", upstreamID)

		if trimmedUser := strings.TrimSpace(mgmtUserID); trimmedUser != "" {
			q = q.Set("mgmt_user_id = ?", trimmedUser)
		}
		if trimmedToken := strings.TrimSpace(mgmtTokenPlain); trimmedToken != "" {
			ciphertext, err := s.cipher.Encrypt(trimmedToken)
			if err != nil {
				return err
			}
			hint := MaskSecret(trimmedToken)
			q = q.Set("mgmt_token_ciphertext = ?", ciphertext).
				Set("mgmt_token_hint = ?", hint)
			curType := strings.TrimSpace(row.UpstreamType)
			if curType == "" || curType == string(domain.UpstreamTypeAuto) {
				q = q.Set("upstream_type = ?", string(domain.UpstreamTypeNewAPI))
			}
		}
		if syncCfg != nil {
			q = q.Set("sync_config_json = ?", marshalSyncConfig(*syncCfg, false))
		}

		if _, err := q.Exec(ctx); err != nil {
			return mapDBError(err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetUpstream(ctx, upstreamID)
}

func (s *Store) UpdateUpstreamSupportedModels(ctx context.Context, id string, models []string) (*domain.Upstream, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	res, err := s.db.NewUpdate().
		Model((*upstreamRow)(nil)).
		Set("supported_models_json = ?", marshalJSONSlice(models)).
		Set("updated_at = ?", now).
		Where("id = ?", id).
		Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetUpstream(ctx, id)
}

func (s *Store) DeleteUpstream(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	res, err := s.db.NewDelete().Model((*upstreamRow)(nil)).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// -----------------------------------------------------------------------------
// UpstreamKeys CRUD (AES-256-GCM encrypted at rest, INV-STORE-01)
// -----------------------------------------------------------------------------

func (s *Store) ListUpstreamKeys(ctx context.Context, upstreamID string) ([]domain.UpstreamKey, error) {
	var rows []upstreamKeyRow
	trimmedUpstreamID := strings.TrimSpace(upstreamID)
	q := s.db.NewSelect().Model(&rows).OrderExpr("created_at ASC, id ASC")
	if trimmedUpstreamID != "" {
		q = q.Where("upstream_id = ?", trimmedUpstreamID)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	if len(rows) == 0 {
		return []domain.UpstreamKey{}, nil
	}

	var gkRows []groupKeyRow
	gkQuery := s.db.NewSelect().Model(&gkRows).OrderExpr("upstream_key_id ASC, group_id ASC")
	if trimmedUpstreamID != "" {
		keyIDs := make([]string, 0, len(rows))
		for _, r := range rows {
			keyIDs = append(keyIDs, r.ID)
		}
		gkQuery = gkQuery.Where("upstream_key_id IN (?)", bun.In(keyIDs))
	}
	if err := gkQuery.Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	groupsByKey := make(map[string][]string, len(rows))
	for _, gk := range gkRows {
		groupsByKey[gk.UpstreamKeyID] = append(groupsByKey[gk.UpstreamKeyID], gk.GroupID)
	}

	out := make([]domain.UpstreamKey, 0, len(rows))
	for _, r := range rows {
		k, err := r.toDomain(s.cipher, groupsByKey[r.ID])
		if err != nil {
			return nil, fmt.Errorf("store: decrypt upstream key %s: %w", r.ID, err)
		}
		out = append(out, k)
	}
	return out, nil
}

func (s *Store) GetUpstreamKey(ctx context.Context, keyID string) (*domain.UpstreamKey, error) {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return nil, ErrNotFound
	}
	var row upstreamKeyRow
	if err := s.db.NewSelect().Model(&row).Where("id = ?", keyID).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	var gkRows []groupKeyRow
	if err := s.db.NewSelect().
		Model(&gkRows).
		Where("upstream_key_id = ?", row.ID).
		OrderExpr("group_id ASC").
		Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	groupIDs := make([]string, 0, len(gkRows))
	for _, gk := range gkRows {
		groupIDs = append(groupIDs, gk.GroupID)
	}

	k, err := row.toDomain(s.cipher, groupIDs)
	if err != nil {
		return nil, fmt.Errorf("store: decrypt upstream key %s: %w", row.ID, err)
	}
	return &k, nil
}

func (s *Store) CreateUpstreamKey(ctx context.Context, k *domain.UpstreamKey) (*domain.UpstreamKey, error) {
	if k == nil {
		return nil, fmt.Errorf("%w: nil upstream key", ErrInvalidArgument)
	}
	upstreamID := strings.TrimSpace(k.UpstreamID)
	name := strings.TrimSpace(k.Name)
	secret := k.SecretPlain
	if upstreamID == "" || name == "" || secret == "" {
		return nil, fmt.Errorf("%w: upstream_id, name, and secret are required", ErrInvalidArgument)
	}

	ciphertext, err := s.cipher.Encrypt(secret)
	if err != nil {
		return nil, err
	}
	hint := MaskSecret(secret)

	now := time.Now().UTC()
	id := strings.TrimSpace(k.ID)
	if id == "" {
		id = NewID("uk")
	}
	groupMult := k.GroupMultiplier
	if groupMult <= 0 {
		groupMult = 1.0
	}
	row := upstreamKeyRow{
		ID:                       id,
		UpstreamID:               upstreamID,
		Name:                     name,
		SecretCiphertext:         ciphertext,
		SecretHint:               hint,
		MaxConcurrency:           k.MaxConcurrency,
		RPMLimit:                 clampNonNegative(k.RPMLimit),
		TPMLimit:                 clampNonNegative(k.TPMLimit),
		PriorityOverride:         cloneIntPtr(k.PriorityOverride),
		WeightOverride:           cloneIntPtr(k.WeightOverride),
		GroupMultiplier:          groupMult,
		ModelAllowlistJSON:       marshalJSONSlice(k.ModelAllowlist),
		ModelSyncExclusionsJSON:  marshalJSONSlice(k.ModelSyncExclusions),
		DisabledCapabilitiesJSON: marshalCapabilities(k.DisabledCapabilities),
		UpstreamGroup:            strings.TrimSpace(k.UpstreamGroup),
		ManagedSource:            strings.TrimSpace(k.ManagedSource),
		ManagedTokenID:           k.ManagedTokenID,
		RatioSource:              strings.TrimSpace(k.RatioSource),
		RatioSyncedAt:            cloneTimePtr(k.RatioSyncedAt),
		Enabled:                  k.Enabled,
		CreatedAt:                now,
		UpdatedAt:                now,
	}

	groupIDs := normalizeGroupIDs(k.GroupIDs)
	err = s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewInsert().Model(&row).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		if len(groupIDs) > 0 {
			if err := replaceKeyGroupsTx(ctx, tx, row.ID, groupIDs); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetUpstreamKey(ctx, row.ID)
}

func (s *Store) UpdateUpstreamKey(ctx context.Context, k *domain.UpstreamKey) (*domain.UpstreamKey, error) {
	if k == nil || strings.TrimSpace(k.ID) == "" {
		return nil, fmt.Errorf("%w: upstream key id is required", ErrInvalidArgument)
	}
	name := strings.TrimSpace(k.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	groupMult := k.GroupMultiplier
	if groupMult <= 0 {
		groupMult = 1.0
	}
	row := upstreamKeyRow{
		ID:                       strings.TrimSpace(k.ID),
		Name:                     name,
		MaxConcurrency:           k.MaxConcurrency,
		RPMLimit:                 clampNonNegative(k.RPMLimit),
		TPMLimit:                 clampNonNegative(k.TPMLimit),
		PriorityOverride:         cloneIntPtr(k.PriorityOverride),
		WeightOverride:           cloneIntPtr(k.WeightOverride),
		GroupMultiplier:          groupMult,
		ModelAllowlistJSON:       marshalJSONSlice(k.ModelAllowlist),
		ModelSyncExclusionsJSON:  marshalJSONSlice(k.ModelSyncExclusions),
		DisabledCapabilitiesJSON: marshalCapabilities(k.DisabledCapabilities),
		UpstreamGroup:            strings.TrimSpace(k.UpstreamGroup),
		ManagedSource:            strings.TrimSpace(k.ManagedSource),
		ManagedTokenID:           k.ManagedTokenID,
		RatioSource:              strings.TrimSpace(k.RatioSource),
		RatioSyncedAt:            cloneTimePtr(k.RatioSyncedAt),
		Enabled:                  k.Enabled,
		UpdatedAt:                now,
	}

	exclude := []string{"upstream_id", "created_at", "balance_snapshot_json"}
	if k.SecretPlain != "" {
		ciphertext, err := s.cipher.Encrypt(k.SecretPlain)
		if err != nil {
			return nil, err
		}
		row.SecretCiphertext = ciphertext
		row.SecretHint = MaskSecret(k.SecretPlain)
	} else {
		exclude = append(exclude, "secret_ciphertext", "secret_hint")
	}

	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.NewUpdate().
			Model(&row).
			ExcludeColumn(exclude...).
			WherePK().
			Exec(ctx)
		if err != nil {
			return mapDBError(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if k.GroupIDsSet {
			if err := replaceKeyGroupsTx(ctx, tx, row.ID, k.GroupIDs); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetUpstreamKey(ctx, row.ID)
}

func (s *Store) ReplaceKeyGroups(ctx context.Context, keyID string, groupIDs []string) error {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return fmt.Errorf("%w: upstream key id is required", ErrInvalidArgument)
	}
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		exists, err := tx.NewSelect().Model((*upstreamKeyRow)(nil)).Where("id = ?", keyID).Exists(ctx)
		if err != nil {
			return mapDBError(err)
		}
		if !exists {
			return ErrNotFound
		}
		if err := replaceKeyGroupsTx(ctx, tx, keyID, groupIDs); err != nil {
			return err
		}
		if _, err := tx.NewUpdate().
			Model((*upstreamKeyRow)(nil)).
			Set("updated_at = ?", time.Now().UTC()).
			Where("id = ?", keyID).
			Exec(ctx); err != nil {
			return mapDBError(err)
		}
		return nil
	})
}

func (s *Store) UpdateUpstreamKeyRatio(ctx context.Context, keyID string, multiplier float64, upstreamGroup string, ratioSource string, syncedAt time.Time) (*domain.UpstreamKey, error) {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return nil, ErrNotFound
	}
	if syncedAt.IsZero() {
		syncedAt = time.Now().UTC()
	} else {
		syncedAt = syncedAt.UTC()
	}
	now := time.Now().UTC()

	if multiplier <= 0 {
		multiplier = 1.0
	}
	q := s.db.NewUpdate().
		Model((*upstreamKeyRow)(nil)).
		Set("group_multiplier = ?", multiplier).
		Set("ratio_source = ?", strings.TrimSpace(ratioSource)).
		Set("ratio_synced_at = ?", syncedAt).
		Set("updated_at = ?", now).
		Where("id = ?", keyID)
	if trimmedGroup := strings.TrimSpace(upstreamGroup); trimmedGroup != "" {
		q = q.Set("upstream_group = ?", trimmedGroup)
	}

	res, err := q.Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetUpstreamKey(ctx, keyID)
}

func replaceKeyGroupsTx(ctx context.Context, tx bun.Tx, keyID string, groupIDs []string) error {
	targetIDs := normalizeGroupIDs(groupIDs)
	if len(targetIDs) == 0 {
		if _, err := tx.NewDelete().Model((*groupKeyRow)(nil)).Where("upstream_key_id = ?", keyID).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		return nil
	}

	var existing []groupKeyRow
	if err := tx.NewSelect().Model(&existing).Where("upstream_key_id = ?", keyID).Scan(ctx); err != nil {
		return mapDBError(err)
	}

	existingSet := make(map[string]struct{}, len(existing))
	for _, r := range existing {
		existingSet[r.GroupID] = struct{}{}
	}
	targetSet := make(map[string]struct{}, len(targetIDs))
	for _, gid := range targetIDs {
		targetSet[gid] = struct{}{}
	}

	var toRemove []string
	for _, r := range existing {
		if _, keep := targetSet[r.GroupID]; !keep {
			toRemove = append(toRemove, r.GroupID)
		}
	}
	if len(toRemove) > 0 {
		if _, err := tx.NewDelete().
			Model((*groupKeyRow)(nil)).
			Where("upstream_key_id = ?", keyID).
			Where("group_id IN (?)", bun.In(toRemove)).
			Exec(ctx); err != nil {
			return mapDBError(err)
		}
	}

	var toInsert []groupKeyRow
	for _, gid := range targetIDs {
		if _, exists := existingSet[gid]; !exists {
			toInsert = append(toInsert, groupKeyRow{
				GroupID:       gid,
				UpstreamKeyID: keyID,
			})
		}
	}
	if len(toInsert) > 0 {
		if _, err := tx.NewInsert().Model(&toInsert).Exec(ctx); err != nil {
			return mapDBError(err)
		}
	}
	return nil
}

func (s *Store) DeleteUpstreamKey(ctx context.Context, keyID string) error {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return ErrNotFound
	}
	res, err := s.db.NewDelete().Model((*upstreamKeyRow)(nil)).Where("id = ?", keyID).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// -----------------------------------------------------------------------------
// ModelPrices CRUD
// -----------------------------------------------------------------------------

func (s *Store) ListModelPrices(ctx context.Context) ([]domain.ModelPrice, error) {
	var rows []modelPriceRow
	if err := s.db.NewSelect().Model(&rows).OrderExpr("model_pattern ASC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := make([]domain.ModelPrice, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toDomain())
	}
	return out, nil
}

func (s *Store) UpsertModelPrice(ctx context.Context, p *domain.ModelPrice) (*domain.ModelPrice, error) {
	if p == nil {
		return nil, fmt.Errorf("%w: nil model price", ErrInvalidArgument)
	}
	pattern := strings.TrimSpace(p.ModelPattern)
	if pattern == "" {
		return nil, fmt.Errorf("%w: model_pattern is required", ErrInvalidArgument)
	}
	vendor := strings.TrimSpace(p.Vendor)
	if vendor == "" {
		vendor = "default"
	}
	now := time.Now().UTC()
	id := strings.TrimSpace(p.ID)
	if id == "" {
		id = NewID("mp")
	}
	row := modelPriceRow{
		ID:               id,
		ModelPattern:     pattern,
		Vendor:           vendor,
		InputPerMillion:  p.InputPerMillion,
		OutputPerMillion: p.OutputPerMillion,
		CacheReadRatio:   p.CacheReadRatio,
		CacheWriteRatio:  p.CacheWriteRatio,
		UpdatedAt:        now,
	}

	_, err := s.db.NewInsert().
		Model(&row).
		On("CONFLICT (model_pattern) DO UPDATE").
		Set("vendor = EXCLUDED.vendor").
		Set("input_per_million = EXCLUDED.input_per_million").
		Set("output_per_million = EXCLUDED.output_per_million").
		Set("cache_read_ratio = EXCLUDED.cache_read_ratio").
		Set("cache_write_ratio = EXCLUDED.cache_write_ratio").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}

	var saved modelPriceRow
	if err := s.db.NewSelect().Model(&saved).Where("model_pattern = ?", pattern).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := saved.toDomain()
	return &out, nil
}

func (s *Store) DeleteModelPrice(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	res, err := s.db.NewDelete().Model((*modelPriceRow)(nil)).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// -----------------------------------------------------------------------------
// ClientKeys CRUD
// -----------------------------------------------------------------------------

func (s *Store) ListClientKeys(ctx context.Context) ([]domain.ClientKey, error) {
	var rows []clientKeyRow
	if err := s.db.NewSelect().Model(&rows).OrderExpr("created_at DESC, id DESC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := make([]domain.ClientKey, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toDomain())
	}
	return out, nil
}

func (s *Store) GetClientKey(ctx context.Context, id string) (*domain.ClientKey, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	var row clientKeyRow
	if err := s.db.NewSelect().Model(&row).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := row.toDomain()
	return &out, nil
}

func (s *Store) GetClientKeyByHash(ctx context.Context, tokenHash string) (*domain.ClientKey, error) {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash == "" {
		return nil, ErrNotFound
	}
	var row clientKeyRow
	if err := s.db.NewSelect().Model(&row).Where("token_hash = ?", tokenHash).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := row.toDomain()
	return &out, nil
}

// CreateClientKey generates a new downstream access key, persists only its SHA-256 hash and display prefix,
// and returns the created entity plus the one-time plaintext token.
func (s *Store) CreateClientKey(ctx context.Context, k *domain.ClientKey) (*domain.ClientKey, string, error) {
	if k == nil {
		return nil, "", fmt.Errorf("%w: nil client key", ErrInvalidArgument)
	}
	name := strings.TrimSpace(k.Name)
	if name == "" {
		return nil, "", fmt.Errorf("%w: name is required", ErrInvalidArgument)
	}

	var plaintext, prefix, hash string
	if strings.TrimSpace(k.TokenHash) == "" {
		var err error
		plaintext, prefix, hash, err = generateVernierClientToken()
		if err != nil {
			return nil, "", err
		}
	} else {
		hash = strings.TrimSpace(k.TokenHash)
		prefix = strings.TrimSpace(k.TokenPrefix)
		if prefix == "" {
			prefix = vernierClientTokenPrefix + "..."
		}
	}

	now := time.Now().UTC()
	id := strings.TrimSpace(k.ID)
	if id == "" {
		id = NewID("ck")
	}
	row := clientKeyRow{
		ID:                   id,
		Name:                 name,
		TokenHash:            hash,
		TokenPrefix:          prefix,
		AllowedGroupIDsJSON:  marshalJSONSlice(k.AllowedGroupIDs),
		DefaultGroupID:       strings.TrimSpace(k.DefaultGroupID),
		ModelAllowlistJSON:   marshalJSONSlice(k.ModelAllowlist),
		MaxConcurrency:       k.MaxConcurrency,
		RPMLimit:             clampNonNegative(k.RPMLimit),
		TPMLimit:             clampNonNegative(k.TPMLimit),
		Enabled:              k.Enabled,
		TotalRequests:        k.TotalRequests,
		TotalInputTokens:     k.TotalInputTokens,
		TotalOutputTokens:    k.TotalOutputTokens,
		TotalCacheReadTokens: k.TotalCacheReadTokens,
		LastUsedAt:           cloneTimePtr(k.LastUsedAt),
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if _, err := s.db.NewInsert().Model(&row).Exec(ctx); err != nil {
		return nil, "", mapDBError(err)
	}
	created := row.toDomain()
	return &created, plaintext, nil
}

func (s *Store) UpdateClientKey(ctx context.Context, k *domain.ClientKey) (*domain.ClientKey, error) {
	if k == nil || strings.TrimSpace(k.ID) == "" {
		return nil, fmt.Errorf("%w: client key id is required", ErrInvalidArgument)
	}
	name := strings.TrimSpace(k.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	row := clientKeyRow{
		ID:                  strings.TrimSpace(k.ID),
		Name:                name,
		AllowedGroupIDsJSON: marshalJSONSlice(k.AllowedGroupIDs),
		DefaultGroupID:      strings.TrimSpace(k.DefaultGroupID),
		ModelAllowlistJSON:  marshalJSONSlice(k.ModelAllowlist),
		MaxConcurrency:      k.MaxConcurrency,
		RPMLimit:            clampNonNegative(k.RPMLimit),
		TPMLimit:            clampNonNegative(k.TPMLimit),
		Enabled:             k.Enabled,
		UpdatedAt:           now,
	}
	res, err := s.db.NewUpdate().
		Model(&row).
		ExcludeColumn(
			"token_hash",
			"token_prefix",
			"total_requests",
			"total_input_tokens",
			"total_output_tokens",
			"total_cache_read_tokens",
			"last_used_at",
			"created_at",
		).
		WherePK().
		Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetClientKey(ctx, row.ID)
}

func (s *Store) DeleteClientKey(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	res, err := s.db.NewDelete().Model((*clientKeyRow)(nil)).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// IncrementClientKeyUsage atomically accumulates usage counters and last_used_at on a client key.
func (s *Store) IncrementClientKeyUsage(ctx context.Context, clientKeyID string, requests, inputTokens, outputTokens, cacheReadTokens int64, usedAt time.Time) error {
	clientKeyID = strings.TrimSpace(clientKeyID)
	if clientKeyID == "" {
		return nil
	}
	if usedAt.IsZero() {
		usedAt = time.Now().UTC()
	} else {
		usedAt = usedAt.UTC()
	}
	_, err := s.db.NewUpdate().
		Model((*clientKeyRow)(nil)).
		Set("total_requests = total_requests + ?", requests).
		Set("total_input_tokens = total_input_tokens + ?", inputTokens).
		Set("total_output_tokens = total_output_tokens + ?", outputTokens).
		Set("total_cache_read_tokens = total_cache_read_tokens + ?", cacheReadTokens).
		Set("last_used_at = ?", usedAt).
		Set("updated_at = ?", usedAt).
		Where("id = ?", clientKeyID).
		Exec(ctx)
	return mapDBError(err)
}

// -----------------------------------------------------------------------------
// RequestLogs CRUD, pagination, ring pruning (INV-STORE-02), and OverviewStats
// -----------------------------------------------------------------------------

func (s *Store) InsertRequestLogs(ctx context.Context, logs []domain.RequestLog) error {
	if len(logs) == 0 {
		return nil
	}
	rows := make([]requestLogRow, 0, len(logs))
	for _, l := range logs {
		rows = append(rows, requestLogRowFromDomain(l))
	}
	_, err := s.db.NewInsert().Model(&rows).Exec(ctx)
	return mapDBError(err)
}

// InsertRequestLogsWithUsage inserts a batch of request logs and synchronously accumulates
// per-client_key usage counters in a single atomic transaction.
func (s *Store) InsertRequestLogsWithUsage(ctx context.Context, logs []domain.RequestLog) error {
	if len(logs) == 0 {
		return nil
	}

	type usageDelta struct {
		requests        int64
		inputTokens     int64
		outputTokens    int64
		cacheReadTokens int64
		lastUsedAt      time.Time
	}

	rows := make([]requestLogRow, 0, len(logs))
	deltas := make(map[string]*usageDelta)
	for _, l := range logs {
		row := requestLogRowFromDomain(l)
		rows = append(rows, row)
		if row.ClientKeyID == "" {
			continue
		}
		d, ok := deltas[row.ClientKeyID]
		if !ok {
			d = &usageDelta{}
			deltas[row.ClientKeyID] = d
		}
		d.requests++
		d.inputTokens += row.InputTokens
		d.outputTokens += row.OutputTokens
		d.cacheReadTokens += row.CacheReadTokens
		if row.CreatedAt.After(d.lastUsedAt) {
			d.lastUsedAt = row.CreatedAt
		}
	}

	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewInsert().Model(&rows).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		for clientKeyID, d := range deltas {
			if _, err := tx.NewUpdate().
				Model((*clientKeyRow)(nil)).
				Set("total_requests = total_requests + ?", d.requests).
				Set("total_input_tokens = total_input_tokens + ?", d.inputTokens).
				Set("total_output_tokens = total_output_tokens + ?", d.outputTokens).
				Set("total_cache_read_tokens = total_cache_read_tokens + ?", d.cacheReadTokens).
				Set("last_used_at = ?", d.lastUsedAt).
				Set("updated_at = ?", d.lastUsedAt).
				Where("id = ?", clientKeyID).
				Exec(ctx); err != nil {
				return mapDBError(err)
			}
		}
		return nil
	})
}

func (s *Store) ListRequestLogs(ctx context.Context, filter RequestLogFilter) (*RequestLogPage, error) {
	page := filter.Page
	if page < 1 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize < 1 {
		pageSize = 30
	}
	if pageSize > 200 {
		pageSize = 200
	}

	applyFilters := func(q *bun.SelectQuery) *bun.SelectQuery {
		switch strings.ToLower(strings.TrimSpace(filter.Status)) {
		case "success":
			q = q.Where("status_code >= 200 AND status_code < 400 AND error_class = ''")
		case "error":
			q = q.Where("(status_code >= 400 OR error_class != '')")
		case "hedged":
			q = q.Where("hedged = ?", true)
		case "cache_hit":
			q = q.Where("(cache_affinity_hit = ? OR cache_read_tokens > 0)", true)
		case "canceled":
			q = q.Where("(status_code = 499 OR error_class = ?)", string(domain.ErrClassClientCanceled))
		case "stream_aborted":
			q = q.Where("error_class = ?", string(domain.ErrClassStreamAborted))
		}
		if proto := strings.TrimSpace(filter.Protocol); proto != "" {
			q = q.Where("(inbound_protocol = ? OR upstream_protocol = ?)", proto, proto)
		}
		if op := strings.ToLower(strings.TrimSpace(filter.Operation)); op != "" {
			q = q.Where("LOWER(operation) = ?", op)
		}
		if model := strings.ToLower(strings.TrimSpace(filter.Model)); model != "" {
			like := "%" + model + "%"
			q = q.Where("(LOWER(requested_model) LIKE ? OR LOWER(upstream_model) LIKE ?)", like, like)
		}
		if groupID := strings.TrimSpace(filter.GroupID); groupID != "" {
			q = q.Where("group_id = ?", groupID)
		}
		if upstreamID := strings.TrimSpace(filter.UpstreamID); upstreamID != "" {
			q = q.Where("upstream_id = ?", upstreamID)
		}
		if upstreamKeyID := strings.TrimSpace(filter.UpstreamKeyID); upstreamKeyID != "" {
			q = q.Where("upstream_key_id = ?", upstreamKeyID)
		}
		if clientKeyID := strings.TrimSpace(filter.ClientKeyID); clientKeyID != "" {
			q = q.Where("client_key_id = ?", clientKeyID)
		}
		if errClass := strings.TrimSpace(filter.ErrorClass); errClass != "" {
			q = q.Where("error_class = ?", errClass)
		}
		if query := strings.ToLower(strings.TrimSpace(filter.Query)); query != "" {
			like := "%" + query + "%"
			q = q.Where("(LOWER(id) LIKE ? OR LOWER(error_message) LIKE ?)", like, like)
		}
		return q
	}

	total, err := applyFilters(s.db.NewSelect().Model((*requestLogRow)(nil))).Count(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}

	var rows []requestLogRow
	err = applyFilters(s.db.NewSelect().Model(&rows)).
		ExcludeColumn("score_trace_json", "attempt_trail_json").
		OrderExpr("created_at DESC, id DESC").
		Limit(int64(pageSize)).
		Offset(int64((page - 1) * pageSize)).
		Scan(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}

	items := make([]domain.RequestLog, 0, len(rows))
	for _, r := range rows {
		items = append(items, r.toDomain(false))
	}

	return &RequestLogPage{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

func (s *Store) GetRequestLog(ctx context.Context, id string) (*domain.RequestLog, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	var row requestLogRow
	if err := s.db.NewSelect().Model(&row).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := row.toDomain(true)
	return &out, nil
}

// PruneRequestLogs enforces INV-STORE-02: deletes records older than retentionDays
// and trims oldest rows beyond maxRows using SQLite & PostgreSQL compatible SQL.
func (s *Store) PruneRequestLogs(ctx context.Context, retentionDays int, maxRows int) (int64, error) {
	return s.PruneRequestLogsAt(ctx, retentionDays, maxRows, time.Now().UTC())
}

// PruneRequestLogsAt performs INV-STORE-02 pruning relative to a supplied reference timestamp.
func (s *Store) PruneRequestLogsAt(ctx context.Context, retentionDays int, maxRows int, now time.Time) (int64, error) {
	var totalDeleted int64

	if retentionDays > 0 {
		cutoff := now.UTC().Add(-time.Duration(retentionDays) * 24 * time.Hour)
		res, err := s.db.NewDelete().
			Model((*requestLogRow)(nil)).
			Where("created_at < ?", cutoff).
			Exec(ctx)
		if err != nil {
			return totalDeleted, mapDBError(err)
		}
		if n, err := res.RowsAffected(); err == nil {
			totalDeleted += n
		}
	}

	if maxRows > 0 {
		const chunkSize int64 = 5000
		for {
			var deleted int64
			err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
				subq := tx.NewSelect().
					Model((*requestLogRow)(nil)).
					Column("id").
					OrderExpr("created_at DESC, id DESC").
					Limit(chunkSize).
					Offset(int64(maxRows))
				res, err := tx.NewDelete().
					Model((*requestLogRow)(nil)).
					Where("id IN (?)", subq).
					Exec(ctx)
				if err != nil {
					return mapDBError(err)
				}
				n, _ := res.RowsAffected()
				deleted = n
				return nil
			})
			if err != nil {
				return totalDeleted, err
			}
			totalDeleted += deleted
			if deleted < chunkSize {
				break
			}
		}
	}

	return totalDeleted, nil
}

// OverviewStats aggregates KPI metrics and time-series buckets over the last windowMinutes.
func (s *Store) OverviewStats(ctx context.Context, windowMinutes int) (*OverviewStats, error) {
	return s.OverviewStatsAt(ctx, windowMinutes, time.Now().UTC())
}

// OverviewStatsAt aggregates KPI metrics and time-series buckets ending at now.
func (s *Store) OverviewStatsAt(ctx context.Context, windowMinutes int, now time.Time) (*OverviewStats, error) {
	if windowMinutes <= 0 {
		windowMinutes = 60
	}
	if windowMinutes < 5 {
		windowMinutes = 5
	}
	if windowMinutes > 1440 {
		windowMinutes = 1440
	}

	now = now.UTC()
	windowStart := now.Add(-time.Duration(windowMinutes) * time.Minute)
	bucketDur := chooseBucketDuration(windowMinutes)

	type logMetricRow struct {
		bun.BaseModel `bun:"table:request_logs,alias:rl"`

		CreatedAt        time.Time `bun:"created_at"`
		StatusCode       int       `bun:"status_code"`
		ErrorClass       string    `bun:"error_class"`
		Hedged           bool      `bun:"hedged"`
		HedgeWon         bool      `bun:"hedge_won"`
		CacheAffinityHit bool      `bun:"cache_affinity_hit"`
		TTFTMs           int64     `bun:"ttft_ms"`
		TotalMs          int64     `bun:"total_ms"`
		OutputTokens     int64     `bun:"output_tokens"`
		CacheReadTokens  int64     `bun:"cache_read_tokens"`
	}

	var rows []logMetricRow
	err := s.db.NewSelect().
		Model(&rows).
		Where("created_at >= ? AND created_at <= ?", windowStart, now).
		OrderExpr("created_at ASC").
		Scan(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}

	type bucketAcc struct {
		ts        time.Time
		requests  int64
		errors    int64
		cacheHits int64
		ttfts     []float64
	}

	firstBucket := windowStart.Truncate(bucketDur)
	lastBucket := now.Truncate(bucketDur)
	var bucketKeys []time.Time
	buckets := make(map[time.Time]*bucketAcc)
	for ts := firstBucket; !ts.After(lastBucket); ts = ts.Add(bucketDur) {
		bucketKeys = append(bucketKeys, ts)
		buckets[ts] = &bucketAcc{ts: ts}
	}

	stats := &OverviewStats{
		WindowMinutes: windowMinutes,
		TotalRequests: int64(len(rows)),
	}

	var (
		allTTFTs      []float64
		totalOutTok   int64
		totalGenSec   float64
		cacheHitCount int64
		hedgedCount   int64
		hedgeWonCount int64
	)

	for _, r := range rows {
		isErr := r.StatusCode >= 400 || r.ErrorClass != ""
		if isErr {
			stats.ErrorCount++
		} else {
			stats.SuccessCount++
		}

		isCacheHit := r.CacheAffinityHit || r.CacheReadTokens > 0
		if isCacheHit {
			cacheHitCount++
		}
		if r.Hedged {
			hedgedCount++
			if r.HedgeWon {
				hedgeWonCount++
			}
		}
		if r.TTFTMs > 0 {
			allTTFTs = append(allTTFTs, float64(r.TTFTMs))
		}
		if !isErr && r.OutputTokens > 0 && r.TotalMs > r.TTFTMs {
			totalOutTok += r.OutputTokens
			totalGenSec += float64(r.TotalMs-r.TTFTMs) / 1000.0
		}

		bts := r.CreatedAt.UTC().Truncate(bucketDur)
		acc, ok := buckets[bts]
		if !ok {
			acc = &bucketAcc{ts: bts}
			buckets[bts] = acc
			bucketKeys = append(bucketKeys, bts)
		}
		acc.requests++
		if isErr {
			acc.errors++
		}
		if isCacheHit {
			acc.cacheHits++
		}
		if r.TTFTMs > 0 {
			acc.ttfts = append(acc.ttfts, float64(r.TTFTMs))
		}
	}

	if stats.TotalRequests > 0 {
		stats.SuccessRate = float64(stats.SuccessCount) / float64(stats.TotalRequests)
		stats.CacheHitRate = float64(cacheHitCount) / float64(stats.TotalRequests)
		stats.HedgeRate = float64(hedgedCount) / float64(stats.TotalRequests)
	}
	if hedgedCount > 0 {
		stats.HedgeWinRate = float64(hedgeWonCount) / float64(hedgedCount)
	}
	if totalGenSec > 0 {
		stats.AvgTPS = float64(totalOutTok) / totalGenSec
	}

	sort.Float64s(allTTFTs)
	stats.TTFTP50Ms = sortedPercentile(allTTFTs, 0.50)
	stats.TTFTP95Ms = sortedPercentile(allTTFTs, 0.95)

	sort.Slice(bucketKeys, func(i, j int) bool { return bucketKeys[i].Before(bucketKeys[j]) })
	stats.Series = make([]TelemetryBucket, 0, len(bucketKeys))
	for _, ts := range bucketKeys {
		acc := buckets[ts]
		sort.Float64s(acc.ttfts)
		var bCacheRate float64
		if acc.requests > 0 {
			bCacheRate = float64(acc.cacheHits) / float64(acc.requests)
		}
		stats.Series = append(stats.Series, TelemetryBucket{
			Timestamp:    acc.ts,
			Requests:     acc.requests,
			Errors:       acc.errors,
			TTFTP50Ms:    sortedPercentile(acc.ttfts, 0.50),
			TTFTP95Ms:    sortedPercentile(acc.ttfts, 0.95),
			CacheHitRate: bCacheRate,
		})
	}

	return stats, nil
}

// -----------------------------------------------------------------------------
// ErrorRules CRUD
// -----------------------------------------------------------------------------

func (s *Store) ListErrorRules(ctx context.Context) ([]domain.ErrorRule, error) {
	var rows []errorRuleRow
	if err := s.db.NewSelect().
		Model(&rows).
		OrderExpr("priority DESC, updated_at DESC, id ASC").
		Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := make([]domain.ErrorRule, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toDomain())
	}
	return out, nil
}

func (s *Store) GetErrorRule(ctx context.Context, id string) (*domain.ErrorRule, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	var row errorRuleRow
	if err := s.db.NewSelect().Model(&row).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := row.toDomain()
	return &out, nil
}

func (s *Store) CreateErrorRule(ctx context.Context, r *domain.ErrorRule) (*domain.ErrorRule, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil error rule", ErrInvalidArgument)
	}
	name := strings.TrimSpace(r.Name)
	action := domain.ErrorRuleAction(strings.TrimSpace(string(r.Action)))
	if name == "" || !isValidErrorRuleAction(action) {
		return nil, fmt.Errorf("%w: name and valid action are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	id := strings.TrimSpace(r.ID)
	if id == "" {
		id = NewID("er")
	}
	row := errorRuleRow{
		ID:                 id,
		Name:               name,
		Priority:           r.Priority,
		Enabled:            r.Enabled,
		ScopeProtocol:      strings.TrimSpace(string(r.ScopeProtocol)),
		ScopeUpstreamID:    strings.TrimSpace(r.ScopeUpstreamID),
		StatusCodesJSON:    marshalIntSlice(r.StatusCodes),
		KeywordPattern:     strings.TrimSpace(r.KeywordPattern),
		Action:             string(action),
		OverrideStatusCode: clampNonNegative(r.OverrideStatusCode),
		CooldownSeconds:    clampNonNegative(r.CooldownSeconds),
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if _, err := s.db.NewInsert().Model(&row).Exec(ctx); err != nil {
		return nil, mapDBError(err)
	}
	return s.GetErrorRule(ctx, row.ID)
}

func (s *Store) UpdateErrorRule(ctx context.Context, r *domain.ErrorRule) (*domain.ErrorRule, error) {
	if r == nil || strings.TrimSpace(r.ID) == "" {
		return nil, fmt.Errorf("%w: error rule id is required", ErrInvalidArgument)
	}
	name := strings.TrimSpace(r.Name)
	action := domain.ErrorRuleAction(strings.TrimSpace(string(r.Action)))
	if name == "" || !isValidErrorRuleAction(action) {
		return nil, fmt.Errorf("%w: name and valid action are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	row := errorRuleRow{
		ID:                 strings.TrimSpace(r.ID),
		Name:               name,
		Priority:           r.Priority,
		Enabled:            r.Enabled,
		ScopeProtocol:      strings.TrimSpace(string(r.ScopeProtocol)),
		ScopeUpstreamID:    strings.TrimSpace(r.ScopeUpstreamID),
		StatusCodesJSON:    marshalIntSlice(r.StatusCodes),
		KeywordPattern:     strings.TrimSpace(r.KeywordPattern),
		Action:             string(action),
		OverrideStatusCode: clampNonNegative(r.OverrideStatusCode),
		CooldownSeconds:    clampNonNegative(r.CooldownSeconds),
		UpdatedAt:          now,
	}
	res, err := s.db.NewUpdate().
		Model(&row).
		ExcludeColumn("created_at").
		WherePK().
		Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetErrorRule(ctx, row.ID)
}

func (s *Store) DeleteErrorRule(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	res, err := s.db.NewDelete().Model((*errorRuleRow)(nil)).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// -----------------------------------------------------------------------------
// Runtime Checkpoints (Zstd compressed)
// -----------------------------------------------------------------------------

// SaveCheckpoint Zstd-compresses payload and atomically upserts it under key.
func (s *Store) SaveCheckpoint(ctx context.Context, key string, payload []byte) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("%w: checkpoint key is required", ErrInvalidArgument)
	}
	compressed := s.zstdEnc.EncodeAll(payload, make([]byte, 0, len(payload)))
	row := runtimeCheckpointRow{
		Key:         key,
		PayloadZstd: compressed,
		UpdatedAt:   time.Now().UTC(),
	}
	_, err := s.db.NewInsert().
		Model(&row).
		On("CONFLICT (key) DO UPDATE").
		Set("payload_zstd = EXCLUDED.payload_zstd").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return mapDBError(err)
}

// LoadCheckpoint loads and Zstd-decompresses the checkpoint stored under key.
func (s *Store) LoadCheckpoint(ctx context.Context, key string) ([]byte, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, ErrNotFound
	}
	var row runtimeCheckpointRow
	if err := s.db.NewSelect().Model(&row).Where("key = ?", key).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	plain, err := s.zstdDec.DecodeAll(row.PayloadZstd, nil)
	if err != nil {
		return nil, fmt.Errorf("store: decompress checkpoint %q: %w", key, err)
	}
	return plain, nil
}

// -----------------------------------------------------------------------------
// Conversion & utility helpers
// -----------------------------------------------------------------------------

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
			mgmtHint = MaskSecret(mgmtPlain)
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
	return domain.ModelPrice{
		ID:               r.ID,
		ModelPattern:     r.ModelPattern,
		Vendor:           r.Vendor,
		InputPerMillion:  r.InputPerMillion,
		OutputPerMillion: r.OutputPerMillion,
		CacheReadRatio:   r.CacheReadRatio,
		CacheWriteRatio:  r.CacheWriteRatio,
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
		id = NewID("req")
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
		ErrorMessage:     truncateUTF8Bytes(l.ErrorMessage, maxErrorMessageBytes),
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

func chooseBucketDuration(windowMinutes int) time.Duration {
	switch {
	case windowMinutes <= 15:
		return time.Minute
	case windowMinutes <= 60:
		return 5 * time.Minute
	case windowMinutes <= 360:
		return 15 * time.Minute
	default:
		return 60 * time.Minute
	}
}

func sortedPercentile(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 || p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[n-1]
	}
	pos := p * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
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

func generateVernierClientToken() (plaintext, prefix, hash string, err error) {
	buf := make([]byte, 24)
	if _, err = io.ReadFull(rand.Reader, buf); err != nil {
		return "", "", "", fmt.Errorf("store: generate client token: %w", err)
	}
	plaintext = vernierClientTokenPrefix + hex.EncodeToString(buf)
	prefix = TokenPrefix(plaintext)
	hash = HashToken(plaintext)
	return plaintext, prefix, hash, nil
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

const serverChanMaxSettingKey = "notify:serverchan_max"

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

func (s *Store) UpdateUpstreamBalanceSnapshot(ctx context.Context, upstreamID string, snap *domain.BalanceSnapshot) error {
	upstreamID = strings.TrimSpace(upstreamID)
	if upstreamID == "" {
		return ErrNotFound
	}
	res, err := s.db.NewUpdate().
		Model((*upstreamRow)(nil)).
		Set("balance_snapshot_json = ?", marshalBalanceSnapshot(snap)).
		Where("id = ?", upstreamID).
		Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateUpstreamKeyBalanceSnapshot(ctx context.Context, keyID string, snap *domain.BalanceSnapshot) error {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return ErrNotFound
	}
	res, err := s.db.NewUpdate().
		Model((*upstreamKeyRow)(nil)).
		Set("balance_snapshot_json = ?", marshalBalanceSnapshot(snap)).
		Where("id = ?", keyID).
		Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SetUpstreamKeyEnabled(ctx context.Context, keyID string, enabled bool) error {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return ErrNotFound
	}
	res, err := s.db.NewUpdate().
		Model((*upstreamKeyRow)(nil)).
		Set("enabled = ?", enabled).
		Set("updated_at = ?", time.Now().UTC()).
		Where("id = ?", keyID).
		Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) loadStoredServerChanMax(ctx context.Context) (storedServerChanMaxSettings, time.Time, bool, error) {
	var row appSettingRow
	err := s.db.NewSelect().Model(&row).Where("key = ?", serverChanMaxSettingKey).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return storedServerChanMaxSettings{}, time.Time{}, false, nil
		}
		return storedServerChanMaxSettings{}, time.Time{}, false, mapDBError(err)
	}
	var raw storedServerChanMaxSettings
	if strings.TrimSpace(row.ValueJSON) != "" && row.ValueJSON != "{}" {
		if jErr := json.Unmarshal([]byte(row.ValueJSON), &raw); jErr != nil {
			return storedServerChanMaxSettings{}, time.Time{}, false, fmt.Errorf("store: decode serverchan_max settings: %w", jErr)
		}
	}
	return raw, row.UpdatedAt.UTC(), true, nil
}

func (s *Store) saveStoredServerChanMax(ctx context.Context, raw storedServerChanMaxSettings, now time.Time) error {
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	row := appSettingRow{
		Key:       serverChanMaxSettingKey,
		ValueJSON: string(b),
		UpdatedAt: now.UTC(),
	}
	_, err = s.db.NewInsert().
		Model(&row).
		On("CONFLICT (key) DO UPDATE").
		Set("value_json = EXCLUDED.value_json").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return mapDBError(err)
}

func (s *Store) toServerChanMaxDomain(raw storedServerChanMaxSettings, updatedAt time.Time, envFallbackSendKey string) (domain.ServerChanMaxSettings, error) {
	out := domain.DefaultServerChanMaxSettings()
	out.Enabled = raw.Enabled
	out.Endpoint = strings.TrimRight(strings.TrimSpace(raw.Endpoint), "/")
	if raw.Tags != nil {
		out.Tags = append([]string(nil), raw.Tags...)
	}
	out.ConsoleURL = strings.TrimSpace(raw.ConsoleURL)
	if raw.ActionMotionEnabled != nil {
		out.ActionMotionEnabled = *raw.ActionMotionEnabled
	}
	if raw.RepeatCooldownMinutes > 0 {
		out.RepeatCooldownMinutes = raw.RepeatCooldownMinutes
	}
	if raw.NotifyOnBalanceLow != nil {
		out.NotifyOnBalanceLow = *raw.NotifyOnBalanceLow
	}
	if raw.NotifyOnBalanceEmpty != nil {
		out.NotifyOnBalanceEmpty = *raw.NotifyOnBalanceEmpty
	}
	if raw.NotifyOnBalanceError != nil {
		out.NotifyOnBalanceError = *raw.NotifyOnBalanceError
	}
	if raw.NotifyOnBalanceRecovered != nil {
		out.NotifyOnBalanceRecovered = *raw.NotifyOnBalanceRecovered
	}
	out.LastPushAt = cloneTimePtr(raw.LastPushAt)
	out.LastPushID = strings.TrimSpace(raw.LastPushID)
	out.LastError = strings.TrimSpace(raw.LastError)
	if !updatedAt.IsZero() {
		out.UpdatedAt = updatedAt.UTC()
	}

	if strings.TrimSpace(raw.SendKeyCiphertext) != "" {
		plain, err := s.cipher.Decrypt(raw.SendKeyCiphertext)
		if err != nil {
			return domain.ServerChanMaxSettings{}, err
		}
		out.SendKeyPlain = plain
		out.HasSendKey = true
		out.SendKeyHint = raw.SendKeyHint
		if out.SendKeyHint == "" {
			out.SendKeyHint = MaskSecret(plain)
		}
		out.SendKeySource = "db"
	} else if fb := strings.TrimSpace(envFallbackSendKey); fb != "" {
		out.SendKeyPlain = fb
		out.HasSendKey = true
		out.SendKeyHint = MaskSecret(fb)
		out.SendKeySource = "env"
	}

	if out.Endpoint != "" {
		out.ResolvedEndpoint = out.Endpoint
	} else if out.SendKeyPlain != "" {
		if _, base, err := notify.ParseSendKey(out.SendKeyPlain); err == nil {
			out.ResolvedEndpoint = base
		}
	}
	return out, nil
}

func (s *Store) GetServerChanMaxSettings(ctx context.Context, envFallbackSendKey string) (*domain.ServerChanMaxSettings, error) {
	raw, updatedAt, _, err := s.loadStoredServerChanMax(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.toServerChanMaxDomain(raw, updatedAt, envFallbackSendKey)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) SaveServerChanMaxSettings(ctx context.Context, in *domain.ServerChanMaxSettings) (*domain.ServerChanMaxSettings, error) {
	if in == nil {
		return nil, fmt.Errorf("%w: nil settings", ErrInvalidArgument)
	}
	raw, _, _, err := s.loadStoredServerChanMax(ctx)
	if err != nil {
		return nil, err
	}

	if in.ClearSendKey {
		raw.SendKeyCiphertext = ""
		raw.SendKeyHint = ""
	} else if sk := strings.TrimSpace(in.SendKeyPlain); sk != "" {
		if _, _, err := notify.ParseSendKey(sk); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
		}
		cipherText, err := s.cipher.Encrypt(sk)
		if err != nil {
			return nil, err
		}
		raw.SendKeyCiphertext = cipherText
		raw.SendKeyHint = MaskSecret(sk)
	}

	tags, err := notify.NormalizeTags(in.Tags)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	consoleURL := strings.TrimRight(strings.TrimSpace(in.ConsoleURL), "/")
	if consoleURL != "" {
		if _, ok := notify.IsPublicHTTPSURL(consoleURL); !ok {
			return nil, fmt.Errorf("%w: 控制台外网地址必须使用公网 HTTPS（不允许 localhost 或私网 IP）", ErrInvalidArgument)
		}
	}

	cooldown := in.RepeatCooldownMinutes
	if cooldown <= 0 {
		cooldown = 360
	}
	actionEnabled := in.ActionMotionEnabled
	onLow := in.NotifyOnBalanceLow
	onEmpty := in.NotifyOnBalanceEmpty
	onError := in.NotifyOnBalanceError
	onRecovered := in.NotifyOnBalanceRecovered

	raw.Enabled = in.Enabled
	raw.Endpoint = strings.TrimRight(strings.TrimSpace(in.Endpoint), "/")
	raw.Tags = tags
	raw.ConsoleURL = consoleURL
	raw.ActionMotionEnabled = &actionEnabled
	raw.RepeatCooldownMinutes = cooldown
	raw.NotifyOnBalanceLow = &onLow
	raw.NotifyOnBalanceEmpty = &onEmpty
	raw.NotifyOnBalanceError = &onError
	raw.NotifyOnBalanceRecovered = &onRecovered

	now := time.Now().UTC()
	if err := s.saveStoredServerChanMax(ctx, raw, now); err != nil {
		return nil, err
	}
	out, err := s.toServerChanMaxDomain(raw, now, "")
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) UpdateServerChanMaxDeliveryState(ctx context.Context, pushID string, pushedAt time.Time, errMsg string) error {
	raw, _, _, err := s.loadStoredServerChanMax(ctx)
	if err != nil {
		return err
	}
	if pushedAt.IsZero() {
		pushedAt = time.Now().UTC()
	} else {
		pushedAt = pushedAt.UTC()
	}
	raw.LastPushAt = &pushedAt
	if id := strings.TrimSpace(pushID); id != "" {
		raw.LastPushID = id
	}
	raw.LastError = strings.TrimSpace(errMsg)
	return s.saveStoredServerChanMax(ctx, raw, time.Now().UTC())
}

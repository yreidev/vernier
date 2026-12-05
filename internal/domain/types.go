package domain

import "time"

type Protocol string

const (
	ProtocolAnthropic       Protocol = "anthropic"
	ProtocolOpenAIChat      Protocol = "openai_chat"
	ProtocolOpenAIResponses Protocol = "openai_responses"
	ProtocolGemini          Protocol = "gemini"
)

type RoutingStrategy string

const (
	StrategyAutoCost    RoutingStrategy = "auto_cost"
	StrategyAutoSuccess RoutingStrategy = "auto_success"
	StrategyAutoSpeed   RoutingStrategy = "auto_speed"
	StrategyManual      RoutingStrategy = "manual"
)

type HealthTier string

const (
	TierHealthy HealthTier = "healthy"
	TierWarm    HealthTier = "warm"
	TierRisky   HealthTier = "risky"
	TierBanned  HealthTier = "banned"
)

type UpstreamType string

const (
	UpstreamTypeAuto     UpstreamType = "auto"
	UpstreamTypeStandard UpstreamType = "standard"
	UpstreamTypeNewAPI   UpstreamType = "new_api"
	UpstreamTypeSub2API  UpstreamType = "sub2api"
	UpstreamTypeCCHP     UpstreamType = "cchp"
	UpstreamTypeCCH      UpstreamType = "cch"
	UpstreamTypeLiteLLM  UpstreamType = "litellm"
	UpstreamTypeCRS      UpstreamType = "crs"
)

type BalanceStatus string

const (
	BalanceStatusUnchecked   BalanceStatus = ""
	BalanceStatusOK          BalanceStatus = "ok"
	BalanceStatusUnlimited   BalanceStatus = "unlimited"
	BalanceStatusLow         BalanceStatus = "low"
	BalanceStatusEmpty       BalanceStatus = "empty"
	BalanceStatusUnsupported BalanceStatus = "unsupported"
	BalanceStatusError       BalanceStatus = "error"
)

type BalanceWindow struct {
	Name      string  `json:"name"`
	Used      float64 `json:"used"`
	Limit     float64 `json:"limit"`
	Remaining float64 `json:"remaining"`
	Unit      string  `json:"unit,omitempty"`
	ResetAt   *int64  `json:"resetAt,omitempty"`
}

type BalanceSnapshot struct {
	Status        BalanceStatus   `json:"status"`
	Source        string          `json:"source,omitempty"`
	Scope         string          `json:"scope,omitempty"` // "account" | "key"
	Amount        *float64        `json:"amount,omitempty"`
	Currency      string          `json:"currency,omitempty"`
	Unlimited     bool            `json:"unlimited,omitempty"`
	Used          *float64        `json:"used,omitempty"`
	PlanName      string          `json:"planName,omitempty"`
	Windows       []BalanceWindow `json:"windows,omitempty"`
	Note          string          `json:"note,omitempty"`
	Error         string          `json:"error,omitempty"`
	CheckedAt     *time.Time      `json:"checkedAt,omitempty"`
	LastSuccessAt *time.Time      `json:"lastSuccessAt,omitempty"`
}

type CustomBalanceConfig struct {
	Enabled       bool              `json:"enabled"`
	URL           string            `json:"url,omitempty"`
	Method        string            `json:"method,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"`
	Body          string            `json:"body,omitempty"`
	JSONPath      string            `json:"jsonPath,omitempty"`
	UsedJSONPath  string            `json:"usedJsonPath,omitempty"`
	LimitJSONPath string            `json:"limitJsonPath,omitempty"`
	Divisor       float64           `json:"divisor,omitempty"`
	Currency      string            `json:"currency,omitempty"`
}

type UpstreamBalanceConfig struct {
	AutoCheckEnabled   bool                 `json:"autoCheckEnabled"`
	IntervalMinutes    int                  `json:"intervalMinutes"`
	LowThreshold       float64              `json:"lowThreshold"`
	AutoDisableOnEmpty bool                 `json:"autoDisableOnEmpty"`
	Custom             *CustomBalanceConfig `json:"custom,omitempty"`
}

func DefaultUpstreamBalanceConfig() UpstreamBalanceConfig {
	return UpstreamBalanceConfig{
		AutoCheckEnabled:   false,
		IntervalMinutes:    60,
		LowThreshold:       0,
		AutoDisableOnEmpty: false,
	}
}

type ServerChanMaxSettings struct {
	Enabled                  bool       `json:"enabled"`
	SendKeyPlain             string     `json:"-"`
	HasSendKey               bool       `json:"hasSendKey"`
	SendKeyHint              string     `json:"sendKeyHint"`
	SendKeySource            string     `json:"sendKeySource"` // "db" | "env" | ""
	ClearSendKey             bool       `json:"-"`
	Endpoint                 string     `json:"endpoint"`
	ResolvedEndpoint         string     `json:"resolvedEndpoint"`
	Tags                     []string   `json:"tags"`
	ConsoleURL               string     `json:"consoleUrl"`
	ActionMotionEnabled      bool       `json:"actionMotionEnabled"`
	RepeatCooldownMinutes    int        `json:"repeatCooldownMinutes"`
	NotifyOnBalanceLow       bool       `json:"notifyOnBalanceLow"`
	NotifyOnBalanceEmpty     bool       `json:"notifyOnBalanceEmpty"`
	NotifyOnBalanceError     bool       `json:"notifyOnBalanceError"`
	NotifyOnBalanceRecovered bool       `json:"notifyOnBalanceRecovered"`
	LastPushAt               *time.Time `json:"lastPushAt,omitempty"`
	LastPushID               string     `json:"lastPushId,omitempty"`
	LastError                string     `json:"lastError,omitempty"`
	UpdatedAt                time.Time  `json:"updatedAt"`
}

func DefaultServerChanMaxSettings() ServerChanMaxSettings {
	return ServerChanMaxSettings{
		Enabled:                  false,
		Tags:                     []string{},
		ActionMotionEnabled:      true,
		RepeatCooldownMinutes:    360,
		NotifyOnBalanceLow:       true,
		NotifyOnBalanceEmpty:     true,
		NotifyOnBalanceError:     false,
		NotifyOnBalanceRecovered: true,
	}
}

type UpstreamSyncConfig struct {
	AutoSyncEnabled     bool       `json:"autoSyncEnabled"`
	IntervalMinutes     int        `json:"intervalMinutes"`
	ExcludeAutoGroup    bool       `json:"excludeAutoGroup"`
	AutoCreateGroups    bool       `json:"autoCreateGroups"`
	AdoptExistingTokens bool       `json:"adoptExistingTokens"`
	LastSyncedAt        *time.Time `json:"lastSyncedAt,omitempty"`
	LastSyncStatus      string     `json:"lastSyncStatus,omitempty"`
	LastSyncMessage     string     `json:"lastSyncMessage,omitempty"`
}

func DefaultUpstreamSyncConfig() UpstreamSyncConfig {
	return UpstreamSyncConfig{
		AutoSyncEnabled:     false,
		IntervalMinutes:     60,
		ExcludeAutoGroup:    true,
		AutoCreateGroups:    true,
		AdoptExistingTokens: true,
	}
}

type ErrorClass string

const (
	ErrClassNone               ErrorClass = ""
	ErrClassClientInvalid      ErrorClass = "client_invalid"
	ErrClassAuth               ErrorClass = "auth_error"
	ErrClassPayment            ErrorClass = "payment_error"
	ErrClassRateLimit          ErrorClass = "rate_limit"
	ErrClassModelUnavailable   ErrorClass = "model_unavailable"
	ErrClassContextExceeded    ErrorClass = "context_exceeded"
	ErrClassServerOrTransport  ErrorClass = "server_or_transport"
	ErrClassFake200EmptyStream ErrorClass = "fake_200_empty_stream"
	ErrClassClientCanceled     ErrorClass = "client_canceled"
	ErrClassStreamAborted      ErrorClass = "stream_aborted"
)

type Capability string

const (
	CapVision      Capability = "vision"
	CapTools       Capability = "tools"
	CapThinking    Capability = "thinking"
	CapWebSearch   Capability = "web_search"
	CapJSONSchema  Capability = "json_schema"
	CapLongContext Capability = "long_context"
)

type QueuePolicy string

const (
	QueuePolicyBlock      QueuePolicy = "block"
	QueuePolicyReject     QueuePolicy = "reject"
	QueuePolicyDropOldest QueuePolicy = "drop_oldest"
)

type ErrorRuleAction string

const (
	ErrorActionPassthroughStop ErrorRuleAction = "passthrough_stop"
	ErrorActionRetrySwitch     ErrorRuleAction = "retry_switch"
	ErrorActionCooldownKey     ErrorRuleAction = "cooldown_key"
	ErrorActionBlockModel      ErrorRuleAction = "block_model"
	ErrorActionContextExceeded ErrorRuleAction = "context_exceeded"
)

type ErrorRule struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Priority           int             `json:"priority"`
	Enabled            bool            `json:"enabled"`
	ScopeProtocol      Protocol        `json:"scope_protocol"`
	ScopeUpstreamID    string          `json:"scope_upstream_id"`
	StatusCodes        []int           `json:"status_codes"`
	KeywordPattern     string          `json:"keyword_pattern"`
	Action             ErrorRuleAction `json:"action"`
	OverrideStatusCode int             `json:"override_status_code"`
	CooldownSeconds    int             `json:"cooldown_seconds"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

type RouteGroup struct {
	ID                    string                 `json:"id"`
	Slug                  string                 `json:"slug"`
	Name                  string                 `json:"name"`
	Description           string                 `json:"description"`
	RoutingStrategy       RoutingStrategy        `json:"routing_strategy"`
	AllowCrossProtocol    bool                   `json:"allow_cross_protocol"`
	HedgeEnabled          bool                   `json:"hedge_enabled"`
	FirstContentTimeoutMs int                    `json:"first_content_timeout_ms"`
	MaxSwitches           int                    `json:"max_switches"`
	OutlierMaxEjectionPct int                    `json:"outlier_max_ejection_pct"`
	StickyEnabled         bool                   `json:"sticky_enabled"`
	ModelAllowlist        []string               `json:"model_allowlist"`
	FallbackGroupIDs      []string               `json:"fallback_group_ids"`
	ModelFallbacks        map[string][]string    `json:"model_fallbacks"`
	ContextFallbacks      map[string]string      `json:"context_fallbacks"`
	QueuePolicy           QueuePolicy            `json:"queue_policy"`
	QueueMaxSize          int                    `json:"queue_max_size"`
	QueueTimeoutMs        int                    `json:"queue_timeout_ms"`
	StickyWaitMs          int                    `json:"sticky_wait_ms"`
	Enabled               bool                   `json:"enabled"`
	Bindings              []GroupUpstreamBinding `json:"bindings"`
	KeyBindings           []GroupKeyBinding      `json:"key_bindings"`
	KeyBindingsSet        bool                   `json:"-"`
	CreatedAt             time.Time              `json:"created_at"`
	UpdatedAt             time.Time              `json:"updated_at"`
}

type GroupUpstreamBinding struct {
	GroupID          string            `json:"group_id"`
	UpstreamID       string            `json:"upstream_id"`
	PriorityOverride *int              `json:"priority_override,omitempty"`
	WeightOverride   *int              `json:"weight_override,omitempty"`
	ModelRewrites    map[string]string `json:"model_rewrites,omitempty"`
	ParamOverrides   map[string]any    `json:"param_overrides,omitempty"`
	ParamDeletes     []string          `json:"param_deletes,omitempty"`
	HeaderOverrides  map[string]string `json:"header_overrides,omitempty"`
	HeaderDeletes    []string          `json:"header_deletes,omitempty"`
}

type GroupKeyBinding struct {
	GroupID          string `json:"group_id"`
	UpstreamKeyID    string `json:"upstream_key_id"`
	PriorityOverride *int   `json:"priority_override,omitempty"`
	WeightOverride   *int   `json:"weight_override,omitempty"`
}

type Upstream struct {
	ID                   string                `json:"id"`
	Name                 string                `json:"name"`
	Protocol             Protocol              `json:"protocol"`
	BaseURL              string                `json:"base_url"`
	ProxyURL             string                `json:"proxy_url"`
	AuthHeader           string                `json:"auth_header"`
	ExtraHeaders         map[string]string     `json:"extra_headers"`
	CostMultiplier       float64               `json:"cost_multiplier"`
	DefaultPriority      int                   `json:"default_priority"`
	DefaultWeight        int                   `json:"default_weight"`
	SupportedModels      []string              `json:"supported_models"`
	ModelAliases         map[string]string     `json:"model_aliases"`
	ProbeModel           string                `json:"probe_model"`
	ParamOverrides       map[string]any        `json:"param_overrides"`
	ParamDeletes         []string              `json:"param_deletes"`
	HeaderOverrides      map[string]string     `json:"header_overrides"`
	HeaderDeletes        []string              `json:"header_deletes"`
	DisabledCapabilities []Capability          `json:"disabled_capabilities"`
	UpstreamType         UpstreamType          `json:"upstream_type"`
	MgmtUserID           string                `json:"mgmt_user_id"`
	MgmtTokenPlain       string                `json:"-"`
	MgmtTokenHint        string                `json:"mgmt_token_hint"`
	ClearMgmtToken       bool                  `json:"-"`
	SyncConfig           UpstreamSyncConfig    `json:"sync_config"`
	BalanceConfig        UpstreamBalanceConfig `json:"balance_config"`
	BalanceConfigSet     bool                  `json:"-"`
	BalanceSnapshot      *BalanceSnapshot      `json:"balance_snapshot,omitempty"`
	Enabled              bool                  `json:"enabled"`
	Keys                 []UpstreamKey         `json:"keys,omitempty"`
	CreatedAt            time.Time             `json:"created_at"`
	UpdatedAt            time.Time             `json:"updated_at"`
}

type UpstreamKey struct {
	ID                   string           `json:"id"`
	UpstreamID           string           `json:"upstream_id"`
	Name                 string           `json:"name"`
	SecretPlain          string           `json:"-"`
	SecretHint           string           `json:"secret_hint"`
	MaxConcurrency       int              `json:"max_concurrency"`
	RPMLimit             int              `json:"rpm_limit"`
	TPMLimit             int              `json:"tpm_limit"`
	PriorityOverride     *int             `json:"priority_override,omitempty"`
	WeightOverride       *int             `json:"weight_override,omitempty"`
	GroupMultiplier      float64          `json:"group_multiplier"`
	ModelAllowlist       []string         `json:"model_allowlist"`
	ModelSyncExclusions  []string         `json:"model_sync_exclusions"`
	DisabledCapabilities []Capability     `json:"disabled_capabilities"`
	GroupIDs             []string         `json:"group_ids"`
	GroupIDsSet          bool             `json:"-"`
	UpstreamGroup        string           `json:"upstream_group"`
	ManagedSource        string           `json:"managed_source"`
	ManagedTokenID       int64            `json:"managed_token_id"`
	RatioSource          string           `json:"ratio_source"`
	RatioSyncedAt        *time.Time       `json:"ratio_synced_at,omitempty"`
	BalanceSnapshot      *BalanceSnapshot `json:"balance_snapshot,omitempty"`
	Enabled              bool             `json:"enabled"`
	CreatedAt            time.Time        `json:"created_at"`
	UpdatedAt            time.Time        `json:"updated_at"`
}

// EffectiveKeyCostMultiplier computes the real supplier cost multiplier:
// Upstream.CostMultiplier (channel recharge/exchange factor) * UpstreamKey.GroupMultiplier (upstream group ratio).
func EffectiveKeyCostMultiplier(u *Upstream, k *UpstreamKey) float64 {
	upMult := 1.0
	if u != nil && u.CostMultiplier > 0 {
		upMult = u.CostMultiplier
	}
	keyMult := 1.0
	if k != nil && k.GroupMultiplier > 0 {
		keyMult = k.GroupMultiplier
	}
	return upMult * keyMult
}

const (
	DefaultPricingCatalogURL             = "https://cch-plus.com/pricing/v1/models.json"
	DefaultPricingCatalogIntervalMinutes = 360

	ModelPriceSourceManual  = "manual"
	ModelPriceSourceCatalog = "catalog"
	ModelPriceSourceSeed    = "seed"
)

type ModelPrice struct {
	ID               string    `json:"id"`
	ModelPattern     string    `json:"model_pattern"`
	Vendor           string    `json:"vendor"`
	InputPerMillion  float64   `json:"input_per_million"`
	OutputPerMillion float64   `json:"output_per_million"`
	CacheReadRatio   float64   `json:"cache_read_ratio"`
	CacheWriteRatio  float64   `json:"cache_write_ratio"`
	Source           string    `json:"source"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type ModelPriceSyncSettings struct {
	CatalogURL         string     `json:"catalog_url"`
	AutoSyncEnabled    bool       `json:"auto_sync_enabled"`
	IntervalMinutes    int        `json:"interval_minutes"`
	CatalogVersion     string     `json:"catalog_version,omitempty"`
	CatalogRefreshedAt string     `json:"catalog_refreshed_at,omitempty"`
	SyncedCount        int        `json:"synced_count,omitempty"`
	LastSyncedAt       *time.Time `json:"last_synced_at,omitempty"`
	LastSyncStatus     string     `json:"last_sync_status,omitempty"`
	LastSyncMessage    string     `json:"last_sync_message,omitempty"`
}

func DefaultModelPriceSyncSettings() ModelPriceSyncSettings {
	return ModelPriceSyncSettings{
		CatalogURL:      DefaultPricingCatalogURL,
		AutoSyncEnabled: true,
		IntervalMinutes: DefaultPricingCatalogIntervalMinutes,
	}
}

type ModelPriceSyncResult struct {
	UpsertedCount      int                    `json:"upserted_count"`
	RemovedCount       int                    `json:"removed_count"`
	SkippedManualCount int                    `json:"skipped_manual_count"`
	Settings           ModelPriceSyncSettings `json:"settings"`
}

type ClientKey struct {
	ID                   string     `json:"id"`
	Name                 string     `json:"name"`
	TokenHash            string     `json:"-"`
	TokenPrefix          string     `json:"token_prefix"`
	AllowedGroupIDs      []string   `json:"allowed_group_ids"`
	DefaultGroupID       string     `json:"default_group_id"`
	ModelAllowlist       []string   `json:"model_allowlist"`
	MaxConcurrency       int        `json:"max_concurrency"`
	RPMLimit             int        `json:"rpm_limit"`
	TPMLimit             int        `json:"tpm_limit"`
	Enabled              bool       `json:"enabled"`
	TotalRequests        int64      `json:"total_requests"`
	TotalInputTokens     int64      `json:"total_input_tokens"`
	TotalOutputTokens    int64      `json:"total_output_tokens"`
	TotalCacheReadTokens int64      `json:"total_cache_read_tokens"`
	LastUsedAt           *time.Time `json:"last_used_at,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

// Candidate represents a resolved, executable (Upstream, Key, UpstreamModel) tuple from the routing graph.
type Candidate struct {
	GroupID         string
	Upstream        *Upstream
	Key             *UpstreamKey
	UpstreamModel   string
	IsPassthrough   bool
	Priority        int
	Weight          int
	CostMultiplier  float64
	Price           ModelPrice
	ParamOverrides  map[string]any
	ParamDeletes    []string
	HeaderOverrides map[string]string
	HeaderDeletes   []string
	IsFallbackModel bool
	FallbackReason  string
}

// HealthView is a read-only point-in-time snapshot of an UpstreamKey's health state.
type HealthView struct {
	Score                float64
	Tier                 HealthTier
	EffectiveLimit       int
	CooldownUntil        time.Time
	CooldownRemainingSec int
	OutlierEjected       bool
	OutlierUntil         time.Time
	BlockedModels        []string
	IsModelBlocked       bool
}

// CandidateScoreTrace records why a candidate was ranked or filtered for observability & route simulation.
type CandidateScoreTrace struct {
	Rank                    int        `json:"rank"`
	UpstreamID              string     `json:"upstreamId"`
	UpstreamName            string     `json:"upstreamName"`
	KeyID                   string     `json:"keyId"`
	KeyName                 string     `json:"keyName"`
	UpstreamProtocol        Protocol   `json:"upstreamProtocol"`
	UpstreamModel           string     `json:"upstreamModel"`
	IsPassthrough           bool       `json:"isPassthrough"`
	Excluded                bool       `json:"excluded"`
	ExcludeReason           string     `json:"excludeReason,omitempty"`
	Spilled                 bool       `json:"spilled"`
	StickyBoosted           bool       `json:"stickyBoosted"`
	HealthScore             float64    `json:"healthScore"`
	Tier                    HealthTier `json:"tier"`
	ActiveInflight          int        `json:"activeInflight"`
	EffectiveLimit          int        `json:"effectiveLimit"`
	SlowdownFactor          float64    `json:"slowdownFactor"`
	EffectiveCostMultiplier float64    `json:"effectiveCostMultiplier"`
	EstEffectivePricePerM   float64    `json:"estEffectivePricePerM"`
	EstFailureRate          float64    `json:"estFailureRate"`
	EstTTFTMs               float64    `json:"estTtftMs"`
	EstTPS                  float64    `json:"estTps"`
	UtilityMean             float64    `json:"utilityMean"`
	UtilityStd              float64    `json:"utilityStd"`
	WinProbability          float64    `json:"winProbability"`
	Priority                int        `json:"priority"`
	Weight                  int        `json:"weight"`
	RouteReason             string     `json:"routeReason,omitempty"`
}

type AttemptForensics struct {
	TargetURL       string            `json:"targetUrl,omitempty"`
	RequestHeaders  map[string]string `json:"requestHeaders,omitempty"`
	ResponseHeaders map[string]string `json:"responseHeaders,omitempty"`
	RawErrorBody    string            `json:"rawErrorBody,omitempty"`
}

type RequestShapeSummary struct {
	BodyBytes    int          `json:"bodyBytes"`
	MessageCount int          `json:"messageCount"`
	TopLevelKeys []string     `json:"topLevelKeys,omitempty"`
	Capabilities []Capability `json:"capabilities,omitempty"`
	Stream       bool         `json:"stream"`
}

type AttemptRecord struct {
	Attempt            int               `json:"attempt"`
	GroupID            string            `json:"groupId,omitempty"`
	UpstreamID         string            `json:"upstreamId"`
	UpstreamName       string            `json:"upstreamName"`
	KeyID              string            `json:"keyId"`
	KeyName            string            `json:"keyName"`
	UpstreamModel      string            `json:"upstreamModel"`
	StatusCode         int               `json:"statusCode"`
	LatencyMs          int64             `json:"latencyMs"`
	TTFTMs             int64             `json:"ttftMs"`
	QueuedMs           int64             `json:"queuedMs,omitempty"`
	HedgedBranch       bool              `json:"hedgedBranch"`
	Won                bool              `json:"won"`
	SanitizedSignature bool              `json:"sanitizedSignature,omitempty"`
	FallbackReason     string            `json:"fallbackReason,omitempty"`
	MatchedErrorRule   string            `json:"matchedErrorRule,omitempty"`
	GateVerdict        string            `json:"gateVerdict"`
	ErrorClass         ErrorClass        `json:"errorClass,omitempty"`
	ErrorMessage       string            `json:"errorMessage,omitempty"`
	Forensics          *AttemptForensics `json:"forensics,omitempty"`
}

type RequestLog struct {
	ID               string                `json:"id"`
	CreatedAt        time.Time             `json:"created_at"`
	ClientKeyID      string                `json:"client_key_id"`
	ClientAgent      string                `json:"client_agent"`
	Operation        string                `json:"operation"`
	RejectStage      string                `json:"reject_stage"`
	GroupID          string                `json:"group_id"`
	RoutingStrategy  RoutingStrategy       `json:"routing_strategy"`
	InboundProtocol  Protocol              `json:"inbound_protocol"`
	UpstreamProtocol Protocol              `json:"upstream_protocol"`
	IsPassthrough    bool                  `json:"is_passthrough"`
	RequestedModel   string                `json:"requested_model"`
	UpstreamModel    string                `json:"upstream_model"`
	UpstreamID       string                `json:"upstream_id"`
	UpstreamKeyID    string                `json:"upstream_key_id"`
	StatusCode       int                   `json:"status_code"`
	ErrorClass       ErrorClass            `json:"error_class"`
	ErrorMessage     string                `json:"error_message"`
	Attempts         int                   `json:"attempts"`
	Hedged           bool                  `json:"hedged"`
	HedgeWon         bool                  `json:"hedge_won"`
	CacheAffinityHit bool                  `json:"cache_affinity_hit"`
	TTFTMs           int64                 `json:"ttft_ms"`
	TotalMs          int64                 `json:"total_ms"`
	InputTokens      int64                 `json:"input_tokens"`
	OutputTokens     int64                 `json:"output_tokens"`
	CacheReadTokens  int64                 `json:"cache_read_tokens"`
	CacheWriteTokens int64                 `json:"cache_write_tokens"`
	EstimatedCostUSD float64               `json:"estimated_cost_usd"`
	RequestShape     *RequestShapeSummary  `json:"request_shape,omitempty"`
	ScoreTrace       []CandidateScoreTrace `json:"score_trace,omitempty"`
	AttemptTrail     []AttemptRecord       `json:"attempt_trail,omitempty"`
}

type LiveRouteFlow struct {
	RequestID       string    `json:"requestId"`
	ClientKeyID     string    `json:"clientKeyId"`
	ClientKeyName   string    `json:"clientKeyName"`
	ClientAgent     string    `json:"clientAgent"`
	InboundProtocol Protocol  `json:"inboundProtocol"`
	Operation       string    `json:"operation"`
	GroupID         string    `json:"groupId"`
	GroupName       string    `json:"groupName"`
	RequestedModel  string    `json:"requestedModel"`
	UpstreamID      string    `json:"upstreamId"`
	UpstreamName    string    `json:"upstreamName"`
	KeyID           string    `json:"keyId"`
	KeyName         string    `json:"keyName"`
	UpstreamModel   string    `json:"upstreamModel"`
	State           string    `json:"state"` // in_flight | queued | hedging | completed | canceled | error | switched
	StatusCode      int       `json:"statusCode"`
	ElapsedMs       int64     `json:"elapsedMs"`
	TTFTMs          int64     `json:"ttftMs"`
	StickyHit       bool      `json:"stickyHit"`
	Switched        bool      `json:"switched"`
	StatusSummary   string    `json:"statusSummary"`
	StartedAt       time.Time `json:"startedAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

type TopologyLane struct {
	UpstreamID     string         `json:"upstreamId"`
	UpstreamName   string         `json:"upstreamName"`
	Protocol       Protocol       `json:"protocol"`
	KeyID          string         `json:"keyId"`
	KeyName        string         `json:"keyName"`
	Enabled        bool           `json:"enabled"`
	Tier           HealthTier     `json:"tier"`
	HealthScore    float64        `json:"healthScore"`
	ActiveInflight int            `json:"activeInflight"`
	EffectiveLimit int            `json:"effectiveLimit"`
	CostMultiplier float64        `json:"costMultiplier"`
	TrafficShare   float64        `json:"trafficShare"`
	SuccessCount   int64          `json:"successCount"`
	InflightCount  int64          `json:"inflightCount"`
	ErrorCount     int64          `json:"errorCount"`
	LatestFlow     *LiveRouteFlow `json:"latestFlow,omitempty"`
}

type TopologyGroup struct {
	GroupID          string          `json:"groupId"`
	GroupSlug        string          `json:"groupSlug"`
	GroupName        string          `json:"groupName"`
	RoutingStrategy  RoutingStrategy `json:"routingStrategy"`
	EnabledKeyCount  int             `json:"enabledKeyCount"`
	SuccessCount     int64           `json:"successCount"`
	InflightCount    int64           `json:"inflightCount"`
	ErrorCount       int64           `json:"errorCount"`
	QueuedCount      int             `json:"queuedCount"`
	FallbackGroupIDs []string        `json:"fallbackGroupIds"`
	ActiveClients    []LiveRouteFlow `json:"activeClients"`
	Lanes            []TopologyLane  `json:"lanes"`
}

type RoutingTopologySnapshot struct {
	GatewayAddr   string          `json:"gatewayAddr"`
	ClusterMode   string          `json:"clusterMode"`
	RedisHealthy  bool            `json:"redisHealthy"`
	TotalSuccess  int64           `json:"totalSuccess"`
	TotalInflight int64           `json:"totalInflight"`
	TotalErrors   int64           `json:"totalErrors"`
	Groups        []TopologyGroup `json:"groups"`
	RecentFlows   []LiveRouteFlow `json:"recentFlows"`
	GeneratedAt   time.Time       `json:"generatedAt"`
}

type SystemEvent struct {
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Level     string    `json:"level"`    // info | warn | error
	Category  string    `json:"category"` // probe | sync | cluster | queue | system
	Source    string    `json:"source"`
	Message   string    `json:"message"`
	Detail    string    `json:"detail,omitempty"`
}

type Observation struct {
	UpstreamKeyID    string
	UpstreamProtocol Protocol
	Model            string
	Operation        string
	Success          bool
	TTFTSeconds      float64
	GenSeconds       float64
	OutputTokens     int64
	InputTokens      int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	WasteSeconds     float64
	At               time.Time
}

type ActiveSession struct {
	Fingerprint  string    `json:"fingerprint"`
	Kind         string    `json:"kind"` // prefix_affinity | response_pin
	Vendor       string    `json:"vendor"`
	Model        string    `json:"model"`
	UpstreamID   string    `json:"upstreamId"`
	UpstreamName string    `json:"upstreamName"`
	KeyID        string    `json:"keyId"`
	KeyName      string    `json:"keyName"`
	Hits         int64     `json:"hits"`
	IdleSeconds  int64     `json:"idleSeconds"`
	EstRetention float64   `json:"estRetention"`
	LastSeenAt   time.Time `json:"lastSeenAt"`
}

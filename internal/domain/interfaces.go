package domain

import (
	"context"
	"time"
)

type AffinityLookup struct {
	ScopeID              string // e.g. clientKeyID + ":" + groupID + ":" + model
	ExplicitSessionID    string
	PreviousResponseID   string
	Vendor               string
	Model                string
	ChainFingerprints    []string // ordered shallow->deep (Depth 0..N)
	EstimatedInputTokens int
	ExtendedCache1h      bool
	ContextCompacted     bool
}

type AffinityMatch struct {
	KeyID        string
	Fingerprint  string
	Kind         string // prefix_affinity | response_pin
	IdleSeconds  int64
	EstRetention float64
}

type AffinityRecord struct {
	ScopeID           string
	Vendor            string
	Model             string
	UpstreamID        string
	UpstreamName      string
	KeyID             string
	KeyName           string
	ChainFingerprints []string
	ExtendedCache1h   bool
}

type RateUsageSnapshot struct {
	CurrentRPM int     `json:"currentRpm"`
	CurrentTPM int     `json:"currentTpm"`
	RPMRatio   float64 `json:"rpmRatio"`
	TPMRatio   float64 `json:"tpmRatio"`
}

type QueueOptions struct {
	Policy       QueuePolicy
	MaxSize      int
	Timeout      time.Duration
	IsStickyWait bool
}

type PlanRequest struct {
	Group                *RouteGroup
	StrategyOverride     RoutingStrategy
	InboundProtocol      Protocol
	RequestedModel       string
	Operation            string // e.g. messages | chat | responses | generate | embeddings | rerank | images | audio | realtime
	Candidates           []Candidate
	Sticky               *AffinityMatch
	EstimatedInputTokens int
	RequiredCapabilities []Capability
	RateUsage            map[string]RateUsageSnapshot
	Seed                 string
	Now                  time.Time
}

type PlanResult struct {
	EffectiveStrategy RoutingStrategy
	Ordered           []Candidate
	Traces            []CandidateScoreTrace
	StickyUsed        bool
	StickyRetention   float64
}

type HealthProvider interface {
	Evaluate(keyID, model string, maxConc int, now time.Time) HealthView
	RecordSuccess(keyID, model string, latencyMs float64, now time.Time)
	RecordFailure(keyID, model string, cls ErrorClass, statusCode int, retryAfter time.Duration, now time.Time)
	RecordProbeResult(keyID, model string, ok bool, latencyMs float64, now time.Time)
	ResetKey(keyID string)
	ApplyOutlierCap(candidates []Candidate, maxPct int, now time.Time) map[string]bool
	SnapshotBytes() ([]byte, error)
	RestoreBytes([]byte) error
}

type InflightProvider interface {
	TryAcquireUpstream(keyID string, limit int) (active int, release func())
	ActiveUpstream(keyID string) int
	TryAcquireClient(clientKeyID string, limit int) (ok bool, release func())
	TotalActive() int
}

type SessionProvider interface {
	ResolveAffinity(req AffinityLookup) (AffinityMatch, bool)
	RecordAffinity(rec AffinityRecord)
	LookupResponseOwner(responseID string) (string, bool)
	BindResponseOwner(responseID, upstreamID, upstreamName, keyID, keyName, model string)
	ListActive(now time.Time) []ActiveSession
	Clear(keyID, fingerprint string)
	ShouldKeepSticky(match AffinityMatch, estInputTokens int, keyHealth HealthView, estFailureRate float64, spilled bool) bool
}

type SchedulerProvider interface {
	Plan(req PlanRequest) PlanResult
	Record(obs Observation)
	KeySummary(keyID string) (estTTFTMs float64, estFailRate float64, estTPS float64)
	LiveQuantiles() (ttftP50Ms, ttftP95Ms, avgTPS float64)
	SnapshotBytes() ([]byte, error)
	RestoreBytes([]byte) error
}

type RoutingProvider interface {
	Reload(ctx context.Context) error
	FindGroup(idOrSlug string) (*RouteGroup, bool)
	DefaultGroup() (*RouteGroup, bool)
	FindClientKeyByHash(hash string) (*ClientKey, bool)
	ResolveCandidates(group *RouteGroup, requestedModel string, inbound Protocol) []Candidate
	ListModelsForGroups(groupIDs []string) []string
	AllUpstreams() []*Upstream
	AllGroups() []*RouteGroup
	FindUpstreamKey(keyID string) (*Upstream, *UpstreamKey, bool)
	MatchPrice(model string) ModelPrice
}

// ExtendedRoutingProvider adds Phase D capability filtering, error rules, and fallback resolution
// without breaking existing RoutingProvider mock implementations.
type ExtendedRoutingProvider interface {
	RoutingProvider
	ErrorRules() []ErrorRule
	ResolveFallbackModels(group *RouteGroup, requestedModel string) []string
	ResolveContextFallbackModel(group *RouteGroup, requestedModel string) (string, bool)
	ResolveFallbackGroupChain(primary *RouteGroup) []*RouteGroup
	CountEffectiveGroupKeys(groupID string) int
}

// RateLimiter tracks 60-second sliding-window RPM/TPM limits for upstream and client keys.
type RateLimiter interface {
	TryReserve(scope, id string, rpmLimit, tpmLimit, estTokens int) (ok bool, reason string)
	ReconcileTokens(scope, id string, deltaTokens int)
	Snapshot(scope, id string, rpmLimit, tpmLimit int) RateUsageSnapshot
}

// QueueAcquirer provides bounded waiting queue acquisition (block / reject / drop_oldest)
// and sticky-key slot wait on top of InflightProvider.
type QueueAcquirer interface {
	AcquireUpstreamWithQueue(ctx context.Context, keyID string, limit int, opts QueueOptions) (active int, queuedMs int64, release func(), err error)
	QueuedCount(keyID string) int
	TotalQueued() int
}

// ClusterStatusProvider reports standalone vs Redis/Dragonfly distributed hot-state mode.
type ClusterStatusProvider interface {
	ClusterMode() string // "standalone" | "redis"
	RedisHealthy() bool
	PublishRoutingReload(ctx context.Context) error
}

// FlowObserver tracks live in-flight & recent routing decisions and control-plane diagnostics.
type FlowObserver interface {
	OnRequestStart(flow LiveRouteFlow)
	OnRequestUpdate(flow LiveRouteFlow)
	OnRequestFinish(flow LiveRouteFlow)
	RecordSystemEvent(ev SystemEvent)
	ListSystemEvents(limit int) []SystemEvent
	SnapshotTopology(routing RoutingProvider, inflight InflightProvider, health HealthProvider, gatewayAddr, clusterMode string, redisHealthy bool, now time.Time) RoutingTopologySnapshot
}

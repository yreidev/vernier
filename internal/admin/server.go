package admin

import (
	"context"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/yreidev/vernier/internal/admin/gen"
	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/notify"
	"github.com/yreidev/vernier/internal/selfupdate"
	"github.com/yreidev/vernier/internal/upstreamsync"
	"net/http"
	"strings"
	"sync"
	"time"
)

var (
	ErrNotFound     = errors.New("resource not found")
	ErrConflict     = errors.New("resource conflict")
	ErrInvalidInput = errors.New("invalid input")
)

// OverviewBucket represents a single time-series bucket returned by the persistence layer.
type OverviewBucket struct {
	Timestamp    time.Time
	Requests     int
	Errors       int
	TTFTP50Ms    float64
	TTFTP95Ms    float64
	CacheHitRate float64
}

// OverviewStats aggregates request telemetry over a trailing window.
type OverviewStats struct {
	TotalRequests int
	SuccessRate   float64
	CacheHitRate  float64
	HedgeRate     float64
	HedgeWinRate  float64
	TTFTP50Ms     float64
	TTFTP95Ms     float64
	AvgTPS        float64
	Series        []OverviewBucket
}

// LogFilter specifies query filters for paginated request log listings.
type LogFilter struct {
	Page          int
	PageSize      int
	Status        string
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

// Store defines the persistence port required by the admin API server.
type Store interface {
	OverviewStats(ctx context.Context, windowMinutes int) (OverviewStats, error)
	ListRequestLogs(ctx context.Context, filter LogFilter) ([]domain.RequestLog, int, error)
	GetRequestLog(ctx context.Context, id string) (*domain.RequestLog, error)

	ListUpstreams(ctx context.Context) ([]domain.Upstream, error)
	GetUpstream(ctx context.Context, id string) (*domain.Upstream, error)
	CreateUpstream(ctx context.Context, u *domain.Upstream) error
	UpdateUpstream(ctx context.Context, u *domain.Upstream) error
	DeleteUpstream(ctx context.Context, id string) error

	GetUpstreamKey(ctx context.Context, keyID string) (*domain.UpstreamKey, error)
	CreateUpstreamKey(ctx context.Context, k *domain.UpstreamKey) error
	UpdateUpstreamKey(ctx context.Context, k *domain.UpstreamKey) error
	DeleteUpstreamKey(ctx context.Context, keyID string) error

	ReplaceKeyGroups(ctx context.Context, keyID string, groupIDs []string) error
	UpdateUpstreamMgmtAuthAndSync(ctx context.Context, upstreamID string, mgmtUserID string, mgmtTokenPlain string, syncCfg *domain.UpstreamSyncConfig) (*domain.Upstream, error)
	UpdateUpstreamKeyRatio(ctx context.Context, keyID string, multiplier float64, upstreamGroup string, ratioSource string, syncedAt time.Time) (*domain.UpstreamKey, error)

	UpdateUpstreamBalanceSnapshot(ctx context.Context, upstreamID string, snap *domain.BalanceSnapshot) error
	UpdateUpstreamKeyBalanceSnapshot(ctx context.Context, keyID string, snap *domain.BalanceSnapshot) error
	SetUpstreamKeyEnabled(ctx context.Context, keyID string, enabled bool) error
	GetServerChanMaxSettings(ctx context.Context, envFallbackSendKey string) (*domain.ServerChanMaxSettings, error)
	SaveServerChanMaxSettings(ctx context.Context, in *domain.ServerChanMaxSettings) (*domain.ServerChanMaxSettings, error)
	UpdateServerChanMaxDeliveryState(ctx context.Context, pushID string, pushedAt time.Time, errMsg string) error

	ListRouteGroups(ctx context.Context) ([]domain.RouteGroup, error)
	GetRouteGroup(ctx context.Context, id string) (*domain.RouteGroup, error)
	CreateRouteGroup(ctx context.Context, g *domain.RouteGroup) error
	UpdateRouteGroup(ctx context.Context, g *domain.RouteGroup) error
	DeleteRouteGroup(ctx context.Context, id string) error

	ListModelPrices(ctx context.Context) ([]domain.ModelPrice, error)
	UpsertModelPrice(ctx context.Context, p *domain.ModelPrice) error
	DeleteModelPrice(ctx context.Context, id string) error
	GetModelPriceSyncSettings(ctx context.Context) (*domain.ModelPriceSyncSettings, error)
	SaveModelPriceSyncSettings(ctx context.Context, in *domain.ModelPriceSyncSettings) (*domain.ModelPriceSyncSettings, error)
	UpdateModelPriceSyncState(ctx context.Context, state *domain.ModelPriceSyncSettings) (*domain.ModelPriceSyncSettings, error)
	SyncCatalogModelPrices(ctx context.Context, items []domain.ModelPrice) (upserted int, removed int, skippedManual int, err error)

	ListClientKeys(ctx context.Context) ([]domain.ClientKey, error)
	GetClientKey(ctx context.Context, id string) (*domain.ClientKey, error)
	CreateClientKey(ctx context.Context, ck *domain.ClientKey) error
	UpdateClientKey(ctx context.Context, ck *domain.ClientKey) error
	DeleteClientKey(ctx context.Context, id string) error

	ListErrorRules(ctx context.Context) ([]domain.ErrorRule, error)
	GetErrorRule(ctx context.Context, id string) (*domain.ErrorRule, error)
	CreateErrorRule(ctx context.Context, r *domain.ErrorRule) error
	UpdateErrorRule(ctx context.Context, r *domain.ErrorRule) error
	DeleteErrorRule(ctx context.Context, id string) error
}

// ProbeResult captures the outcome of an active single-key upstream probe.
type ProbeResult struct {
	Ok             bool
	StatusCode     int
	LatencyMs      int
	Model          string
	Error          string
	HealthRecorded bool
}

// UpstreamOps defines executor-side operations invoked from the admin API.
type UpstreamOps interface {
	SyncModels(ctx context.Context, upstream *domain.Upstream, secretPlain string) ([]string, error)
	ProbeKey(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, model string) ProbeResult
	RetryBudgetActiveRatio() float64
}

// UpdaterService defines version-checking, channel preference, self-update,
// and rollback operations wired into the admin API server.
type UpdaterService interface {
	GetVersionInfo(since string) selfupdate.VersionInfo
	CheckNow(ctx context.Context) (selfupdate.VersionInfo, error)
	UpdatePreferences(checkEnabled *bool, channel *string) (selfupdate.VersionInfo, error)
	StartUpdate(version string) error
	Rollback(req selfupdate.RollbackRequest) (selfupdate.RollbackActionResult, error)
}

var _ UpdaterService = (*selfupdate.Manager)(nil)

// Dependencies collects all collaborators needed to run the admin HTTP server.
// RateLimiter, Queue, FlowObserver, Cluster, GatewayAddr, and Updater are optional and nil-safe.
type Dependencies struct {
	Version              string
	Auth                 *AuthManager
	Store                Store
	Routing              domain.RoutingProvider
	Scheduler            domain.SchedulerProvider
	Health               domain.HealthProvider
	Inflight             domain.InflightProvider
	Sessions             domain.SessionProvider
	RateLimiter          domain.RateLimiter
	Queue                domain.QueueAcquirer
	FlowObserver         domain.FlowObserver
	Cluster              domain.ClusterStatusProvider
	GatewayAddr          string
	UpstreamOps          UpstreamOps
	UpstreamSync         *upstreamsync.Service
	Notifier             *notify.Dispatcher
	EnvServerChanSendKey string
	Updater              UpdaterService
	SSEInterval          time.Duration
	NowFn                func() time.Time
}

// Server implements gen.StrictServerInterface for the Vernier admin console.
type Server struct {
	version              string
	auth                 *AuthManager
	store                Store
	routing              domain.RoutingProvider
	scheduler            domain.SchedulerProvider
	health               domain.HealthProvider
	inflight             domain.InflightProvider
	sessions             domain.SessionProvider
	rateLimiter          domain.RateLimiter
	queue                domain.QueueAcquirer
	flow                 domain.FlowObserver
	cluster              domain.ClusterStatusProvider
	gatewayAddr          string
	ops                  UpstreamOps
	sync                 *upstreamsync.Service
	notifier             *notify.Dispatcher
	envServerChanSendKey string
	updater              UpdaterService
	sseInterval          time.Duration
	nowFn                func() time.Time
	shutdownCh           chan struct{}
	shutdownOnce         sync.Once
}

var _ gen.StrictServerInterface = (*Server)(nil)

// NewServer constructs an admin StrictServerInterface implementation.
func NewServer(deps Dependencies) *Server {
	version := deps.Version
	if version == "" {
		version = "dev"
	}
	nowFn := deps.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	sseInterval := deps.SSEInterval
	if sseInterval <= 0 {
		sseInterval = DefaultSSEInterval
	}
	notifier := deps.Notifier
	if notifier == nil && deps.Store != nil {
		var eventSink func(domain.SystemEvent)
		if deps.FlowObserver != nil {
			eventSink = deps.FlowObserver.RecordSystemEvent
		}
		notifier = notify.NewDispatcher(deps.Store, deps.EnvServerChanSendKey, nil, eventSink)
	}
	syncSvc := deps.UpstreamSync
	if syncSvc == nil && deps.Store != nil {
		var opts []upstreamsync.Option
		opts = append(opts, upstreamsync.WithNowFn(nowFn))
		if deps.FlowObserver != nil {
			opts = append(opts, upstreamsync.WithEventSink(deps.FlowObserver.RecordSystemEvent))
		}
		if notifier != nil {
			opts = append(opts, upstreamsync.WithBalanceAlertSink(notifier.NotifyBalanceEvents))
		}
		syncSvc = upstreamsync.NewService(deps.Store, deps.Routing, opts...)
	}
	queue := deps.Queue
	if queue == nil && deps.Inflight != nil {
		if q, ok := deps.Inflight.(domain.QueueAcquirer); ok {
			queue = q
		}
	}
	gatewayAddr := strings.TrimSpace(deps.GatewayAddr)
	if gatewayAddr == "" {
		gatewayAddr = ":8080"
	}
	return &Server{
		version:              version,
		auth:                 deps.Auth,
		store:                deps.Store,
		routing:              deps.Routing,
		scheduler:            deps.Scheduler,
		health:               deps.Health,
		inflight:             deps.Inflight,
		sessions:             deps.Sessions,
		rateLimiter:          deps.RateLimiter,
		queue:                queue,
		flow:                 deps.FlowObserver,
		cluster:              deps.Cluster,
		gatewayAddr:          gatewayAddr,
		ops:                  deps.UpstreamOps,
		sync:                 syncSvc,
		notifier:             notifier,
		envServerChanSendKey: strings.TrimSpace(deps.EnvServerChanSendKey),
		updater:              deps.Updater,
		sseInterval:          sseInterval,
		nowFn:                nowFn,
		shutdownCh:           make(chan struct{}),
	}
}

// Shutdown signals long-lived admin streams (such as GET /api/admin/events SSE)
// to exit cleanly so http.Server.Shutdown does not stall until its grace deadline.
func (s *Server) Shutdown() {
	if s == nil {
		return
	}
	s.shutdownOnce.Do(func() {
		if s.shutdownCh != nil {
			close(s.shutdownCh)
		}
	})
}

// Handler builds a chi.Router serving all /api/admin endpoints (OpenAPI + SSE) with session auth protection.
// Mount it on a root router via root.Mount("/api/admin", srv.Handler()).
func (s *Server) Handler() chi.Router {
	r := chi.NewRouter()
	if s.auth != nil {
		r.Use(s.auth.Middleware)
	}

	var middlewares []gen.StrictMiddlewareFunc
	if s.auth != nil {
		middlewares = append(middlewares, s.auth.StrictCookieMiddleware())
	}

	strict := gen.NewStrictHandlerWithOptions(s, middlewares, gen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			writeAPIError(w, http.StatusBadRequest, "bad_request", err.Error(), "")
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			switch {
			case errors.Is(err, ErrNotFound):
				writeAPIError(w, http.StatusNotFound, "not_found", err.Error(), "")
			case errors.Is(err, ErrConflict):
				writeAPIError(w, http.StatusConflict, "conflict", err.Error(), "")
			case errors.Is(err, ErrInvalidInput):
				writeAPIError(w, http.StatusBadRequest, "invalid_input", err.Error(), "")
			default:
				writeAPIError(w, http.StatusInternalServerError, "internal_error", err.Error(), "")
			}
		},
	})

	r.Get("/events", s.HandleSSE)

	gen.HandlerWithOptions(strict, gen.ChiServerOptions{
		BaseRouter: r,
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			writeAPIError(w, http.StatusBadRequest, "invalid_param", err.Error(), "")
		},
	})

	return r
}

package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/admin/gen"
	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/notify"
	"github.com/yreidev/vernier/internal/release"
	"github.com/yreidev/vernier/internal/selfupdate"
	"github.com/yreidev/vernier/internal/upstreamsync"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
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
	Ok         bool
	StatusCode int
	LatencyMs  int
	Model      string
	Error      string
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
	}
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

// --- Auth ---

func (s *Server) GetAuthStatus(ctx context.Context, _ gen.GetAuthStatusRequestObject) (gen.GetAuthStatusResponseObject, error) {
	return gen.GetAuthStatus200JSONResponse{
		Authenticated: IsAuthenticated(ctx),
		Version:       s.version,
	}, nil
}

func (s *Server) LoginAdmin(_ context.Context, request gen.LoginAdminRequestObject) (gen.LoginAdminResponseObject, error) {
	if s.auth == nil || request.Body == nil || !s.auth.VerifyPassword(request.Body.Password) {
		return gen.LoginAdmin401JSONResponse{
			ErrorResponseJSONResponse: gen.ErrorResponseJSONResponse{
				Code:    "invalid_credentials",
				Message: "invalid admin password",
			},
		}, nil
	}
	return gen.LoginAdmin200JSONResponse{
		Authenticated: true,
		Version:       s.version,
	}, nil
}

func (s *Server) LogoutAdmin(_ context.Context, _ gen.LogoutAdminRequestObject) (gen.LogoutAdminResponseObject, error) {
	return gen.LogoutAdmin204Response{}, nil
}

// --- Overview ---

func (s *Server) GetOverview(ctx context.Context, request gen.GetOverviewRequestObject) (gen.GetOverviewResponseObject, error) {
	windowMinutes := 60
	if request.Params.WindowMinutes != nil {
		windowMinutes = *request.Params.WindowMinutes
	}
	overview, err := s.buildOverview(ctx, windowMinutes)
	if err != nil {
		return nil, err
	}
	return gen.GetOverview200JSONResponse(overview), nil
}

func (s *Server) buildOverview(ctx context.Context, windowMinutes int) (gen.OverviewResponse, error) {
	if windowMinutes < 5 {
		windowMinutes = 5
	}
	if windowMinutes > 1440 {
		windowMinutes = 1440
	}

	var stats OverviewStats
	if s.store != nil {
		var err error
		stats, err = s.store.OverviewStats(ctx, windowMinutes)
		if err != nil {
			return gen.OverviewResponse{}, fmt.Errorf("load overview stats: %w", err)
		}
	}

	activeInflight := 0
	if s.inflight != nil {
		activeInflight = s.inflight.TotalActive()
	}

	ttftP50, ttftP95, avgTPS := stats.TTFTP50Ms, stats.TTFTP95Ms, stats.AvgTPS
	if s.scheduler != nil {
		liveP50, liveP95, liveTPS := s.scheduler.LiveQuantiles()
		if liveP50 > 0 {
			ttftP50 = liveP50
		}
		if liveP95 > 0 {
			ttftP95 = liveP95
		}
		if liveTPS > 0 {
			avgTPS = liveTPS
		}
	}

	retryBudgetRatio := 0.0
	if s.ops != nil {
		retryBudgetRatio = s.ops.RetryBudgetActiveRatio()
	}

	series := make([]gen.TelemetryBucket, 0, len(stats.Series))
	for _, b := range stats.Series {
		series = append(series, gen.TelemetryBucket{
			Timestamp:    b.Timestamp,
			Requests:     b.Requests,
			Errors:       b.Errors,
			TtftP50Ms:    b.TTFTP50Ms,
			TtftP95Ms:    b.TTFTP95Ms,
			CacheHitRate: b.CacheHitRate,
		})
	}

	keyMatrix := make([]gen.KeyHealthMatrixItem, 0)
	now := s.nowFn()
	if s.store != nil {
		upstreams, err := s.store.ListUpstreams(ctx)
		if err == nil {
			for i := range upstreams {
				u := &upstreams[i]
				for j := range u.Keys {
					k := &u.Keys[j]
					hv := s.evalHealth(k.ID, "", k.MaxConcurrency, now)
					estTTFT, estFail, _ := s.keySummary(k.ID)
					active := s.activeUpstream(k.ID)
					curRPM, curTPM := s.rateSnapshot("upstream_key", k.ID, k.RPMLimit, k.TPMLimit)
					rpmLimit, tpmLimit := k.RPMLimit, k.TPMLimit
					queuedWaiters := s.queuedCount(k.ID)
					keyMatrix = append(keyMatrix, gen.KeyHealthMatrixItem{
						KeyId:                k.ID,
						KeyName:              k.Name,
						UpstreamId:           u.ID,
						UpstreamName:         u.Name,
						Protocol:             gen.Protocol(u.Protocol),
						Enabled:              u.Enabled && k.Enabled,
						HealthScore:          hv.Score,
						Tier:                 gen.HealthTier(hv.Tier),
						ActiveInflight:       active,
						MaxConcurrency:       k.MaxConcurrency,
						EffectiveLimit:       hv.EffectiveLimit,
						RpmLimit:             &rpmLimit,
						TpmLimit:             &tpmLimit,
						CurrentRpm:           &curRPM,
						CurrentTpm:           &curTPM,
						QueuedWaiters:        &queuedWaiters,
						EstTtftMs:            estTTFT,
						EstFailureRate:       estFail,
						CooldownRemainingSec: hv.CooldownRemainingSec,
						OutlierEjected:       hv.OutlierEjected,
						BlockedModels:        nonNilStrings(hv.BlockedModels),
					})
				}
			}
		}
	}

	clusterModeStr, redisHealthy := s.clusterStatus()
	clusterMode := gen.OverviewResponseClusterModeStandalone
	if clusterModeStr == string(gen.OverviewResponseClusterModeRedis) {
		clusterMode = gen.OverviewResponseClusterModeRedis
	}
	queuedRequests := 0
	if s.queue != nil {
		queuedRequests = s.queue.TotalQueued()
	}

	return gen.OverviewResponse{
		WindowMinutes:          windowMinutes,
		TotalRequests:          stats.TotalRequests,
		SuccessRate:            stats.SuccessRate,
		ActiveInflight:         activeInflight,
		QueuedRequests:         queuedRequests,
		ClusterMode:            clusterMode,
		RedisHealthy:           redisHealthy,
		TtftP50Ms:              ttftP50,
		TtftP95Ms:              ttftP95,
		AvgTps:                 avgTPS,
		CacheHitRate:           stats.CacheHitRate,
		HedgeRate:              stats.HedgeRate,
		HedgeWinRate:           stats.HedgeWinRate,
		RetryBudgetActiveRatio: retryBudgetRatio,
		Series:                 series,
		KeyMatrix:              keyMatrix,
	}, nil
}

// --- Routing Topology & System Events ---

func (s *Server) GetRoutingTopology(_ context.Context, _ gen.GetRoutingTopologyRequestObject) (gen.GetRoutingTopologyResponseObject, error) {
	return gen.GetRoutingTopology200JSONResponse(s.buildRoutingTopology()), nil
}

func (s *Server) buildRoutingTopology() gen.RoutingTopologyResponse {
	clusterModeStr, redisHealthy := s.clusterStatus()
	now := s.nowFn().UTC()

	if s.flow != nil {
		snap := s.flow.SnapshotTopology(s.routing, s.inflight, s.health, s.gatewayAddr, clusterModeStr, redisHealthy, now)
		return toRoutingTopologyResponse(snap)
	}

	cm := gen.RoutingTopologyResponseClusterModeStandalone
	if clusterModeStr == string(gen.RoutingTopologyResponseClusterModeRedis) {
		cm = gen.RoutingTopologyResponseClusterModeRedis
	}
	return gen.RoutingTopologyResponse{
		GatewayAddr:  s.gatewayAddr,
		ClusterMode:  cm,
		RedisHealthy: redisHealthy,
		Groups:       []gen.TopologyGroup{},
		RecentFlows:  []gen.LiveRouteFlow{},
		GeneratedAt:  now,
	}
}

func (s *Server) ListSystemEvents(_ context.Context, request gen.ListSystemEventsRequestObject) (gen.ListSystemEventsResponseObject, error) {
	limit := 100
	if request.Params.Limit != nil {
		limit = *request.Params.Limit
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}

	items := make([]gen.SystemEventView, 0)
	if s.flow != nil {
		evs := s.flow.ListSystemEvents(limit)
		items = make([]gen.SystemEventView, 0, len(evs))
		for _, ev := range evs {
			lvl := gen.SystemEventViewLevel(ev.Level)
			if !lvl.Valid() {
				lvl = gen.SystemEventViewLevelInfo
			}
			view := gen.SystemEventView{
				Id:        ev.ID,
				Timestamp: ev.Timestamp,
				Level:     lvl,
				Category:  ev.Category,
				Source:    ev.Source,
				Message:   ev.Message,
			}
			if ev.Detail != "" {
				d := ev.Detail
				view.Detail = &d
			}
			items = append(items, view)
		}
	}
	return gen.ListSystemEvents200JSONResponse{Items: items}, nil
}

// --- System Version & Self-Update ---

const updaterUnavailableReason = "当前运行模式未接入自更新服务"

func (s *Server) GetSystemVersion(_ context.Context, request gen.GetSystemVersionRequestObject) (gen.GetSystemVersionResponseObject, error) {
	if s.updater == nil {
		return gen.GetSystemVersion200JSONResponse(s.defaultSystemVersionResponse()), nil
	}
	since := strings.TrimSpace(derefString(request.Params.Since))
	info := s.updater.GetVersionInfo(since)
	return gen.GetSystemVersion200JSONResponse(toSystemVersionResponse(info)), nil
}

func (s *Server) CheckSystemVersion(ctx context.Context, _ gen.CheckSystemVersionRequestObject) (gen.CheckSystemVersionResponseObject, error) {
	if s.updater == nil {
		return gen.CheckSystemVersion400JSONResponse{
			ErrorResponseJSONResponse: apiErr("updater_unavailable", updaterUnavailableReason),
		}, nil
	}
	current := s.updater.GetVersionInfo("")
	if !current.UpdateCheckEnabled {
		return gen.CheckSystemVersion400JSONResponse{
			ErrorResponseJSONResponse: apiErr("update_check_disabled", "update checking is disabled"),
		}, nil
	}
	checked, err := s.updater.CheckNow(ctx)
	if err != nil {
		switch {
		case errors.Is(err, selfupdate.ErrRepoUnbound):
			return gen.CheckSystemVersion400JSONResponse{
				ErrorResponseJSONResponse: apiErr("repo_unbound", err.Error()),
			}, nil
		case errors.Is(err, selfupdate.ErrUnsupported):
			return gen.CheckSystemVersion400JSONResponse{
				ErrorResponseJSONResponse: apiErr("unsupported", err.Error()),
			}, nil
		}
		// Remote network/parse errors are surfaced via CheckError in a 200 payload
		// so the console can refresh checkedAt and render the warning cleanly.
		if checked.Version == "" {
			checked = s.updater.GetVersionInfo("")
		}
		if checked.CheckError == "" {
			checked.CheckError = err.Error()
		}
	}
	return gen.CheckSystemVersion200JSONResponse(toSystemVersionResponse(checked)), nil
}

func (s *Server) UpdateVersionPreferences(_ context.Context, request gen.UpdateVersionPreferencesRequestObject) (gen.UpdateVersionPreferencesResponseObject, error) {
	if s.updater == nil {
		return gen.UpdateVersionPreferences400JSONResponse{
			ErrorResponseJSONResponse: apiErr("updater_unavailable", updaterUnavailableReason),
		}, nil
	}
	if request.Body == nil {
		return gen.UpdateVersionPreferences400JSONResponse{
			ErrorResponseJSONResponse: apiErr("invalid_input", "request body is required"),
		}, nil
	}
	if request.Body.UpdateCheckEnabled == nil && request.Body.UpdateChannel == nil {
		return gen.UpdateVersionPreferences400JSONResponse{
			ErrorResponseJSONResponse: apiErr("invalid_input", "at least one of updateCheckEnabled or updateChannel is required"),
		}, nil
	}

	var channelPtr *string
	if request.Body.UpdateChannel != nil {
		ch := gen.UpdateChannel(strings.ToLower(strings.TrimSpace(string(*request.Body.UpdateChannel))))
		if !ch.Valid() {
			return gen.UpdateVersionPreferences400JSONResponse{
				ErrorResponseJSONResponse: apiErr("invalid_channel", fmt.Sprintf("invalid updateChannel %q (expected stable or prerelease)", *request.Body.UpdateChannel)),
			}, nil
		}
		chStr := string(ch)
		channelPtr = &chStr
	}

	info, err := s.updater.UpdatePreferences(request.Body.UpdateCheckEnabled, channelPtr)
	if err != nil {
		if errors.Is(err, selfupdate.ErrInvalidChannel) {
			return gen.UpdateVersionPreferences400JSONResponse{
				ErrorResponseJSONResponse: apiErr("invalid_channel", err.Error()),
			}, nil
		}
		return nil, err
	}
	return gen.UpdateVersionPreferences200JSONResponse(toSystemVersionResponse(info)), nil
}

func (s *Server) StartSystemUpdate(_ context.Context, request gen.StartSystemUpdateRequestObject) (gen.StartSystemUpdateResponseObject, error) {
	if s.updater == nil {
		return gen.StartSystemUpdate400JSONResponse{
			ErrorResponseJSONResponse: apiErr("updater_unavailable", updaterUnavailableReason),
		}, nil
	}
	if request.Body == nil {
		return gen.StartSystemUpdate400JSONResponse{
			ErrorResponseJSONResponse: apiErr("invalid_input", "request body is required"),
		}, nil
	}
	targetVer := strings.TrimSpace(request.Body.Version)
	if !release.Valid(targetVer) {
		return gen.StartSystemUpdate400JSONResponse{
			ErrorResponseJSONResponse: apiErr("invalid_version", fmt.Sprintf("invalid semantic version %q", request.Body.Version)),
		}, nil
	}

	curInfo := s.updater.GetVersionInfo("")
	runningVer := strings.TrimSpace(curInfo.Version)
	if runningVer == "" {
		runningVer = s.version
	}
	if release.Valid(runningVer) && release.Compare(targetVer, runningVer) <= 0 {
		return gen.StartSystemUpdate400JSONResponse{
			ErrorResponseJSONResponse: apiErr("version_not_newer", fmt.Sprintf("target version %s must be newer than current version %s", targetVer, runningVer)),
		}, nil
	}

	if err := s.updater.StartUpdate(targetVer); err != nil {
		switch {
		case errors.Is(err, selfupdate.ErrUpdateInProgress):
			return gen.StartSystemUpdate409JSONResponse{
				Code:    "update_in_progress",
				Message: err.Error(),
			}, nil
		case errors.Is(err, selfupdate.ErrInvalidVersion):
			return gen.StartSystemUpdate400JSONResponse{
				ErrorResponseJSONResponse: apiErr("invalid_version", err.Error()),
			}, nil
		case errors.Is(err, selfupdate.ErrUnsupported), errors.Is(err, selfupdate.ErrRepoUnbound):
			return gen.StartSystemUpdate400JSONResponse{
				ErrorResponseJSONResponse: apiErr("unsupported", err.Error()),
			}, nil
		default:
			return nil, err
		}
	}

	msg := fmt.Sprintf("update to v%s started", targetVer)
	return gen.StartSystemUpdate202JSONResponse{
		Ok:            true,
		Restarting:    false,
		TargetVersion: &targetVer,
		Message:       &msg,
	}, nil
}

func (s *Server) RollbackSystemUpdate(_ context.Context, request gen.RollbackSystemUpdateRequestObject) (gen.RollbackSystemUpdateResponseObject, error) {
	if s.updater == nil {
		return gen.RollbackSystemUpdate400JSONResponse{
			ErrorResponseJSONResponse: apiErr("updater_unavailable", updaterUnavailableReason),
		}, nil
	}

	req := selfupdate.RollbackRequest{}
	if request.Body != nil {
		req.Target = strings.TrimSpace(derefString(request.Body.Target))
		req.RestoreDatabase = derefBoolDefault(request.Body.RestoreDatabase, false)
		req.DismissNoticeOnly = derefBoolDefault(request.Body.DismissNoticeOnly, false)
	}

	res, err := s.updater.Rollback(req)
	if err != nil {
		switch {
		case errors.Is(err, selfupdate.ErrUpdateInProgress):
			return gen.RollbackSystemUpdate409JSONResponse{
				Code:    "update_in_progress",
				Message: err.Error(),
			}, nil
		case errors.Is(err, selfupdate.ErrInvalidTarget),
			errors.Is(err, selfupdate.ErrInvalidVersion),
			errors.Is(err, selfupdate.ErrUnsupported):
			return gen.RollbackSystemUpdate400JSONResponse{
				ErrorResponseJSONResponse: apiErr("invalid_target", err.Error()),
			}, nil
		case strings.Contains(err.Error(), "no pre-upgrade SQLite backup"):
			return gen.RollbackSystemUpdate400JSONResponse{
				ErrorResponseJSONResponse: apiErr("backup_unavailable", err.Error()),
			}, nil
		default:
			return nil, err
		}
	}

	return gen.RollbackSystemUpdate200JSONResponse{
		Ok:            res.OK,
		Restarting:    res.Restarting,
		TargetVersion: optStrPtr(res.TargetVersion),
		Message:       optStrPtr(res.Message),
	}, nil
}

func (s *Server) defaultSystemVersionResponse() gen.SystemVersionResponse {
	reason := updaterUnavailableReason
	return gen.SystemVersionResponse{
		Version:            s.version,
		UpdateCheckEnabled: false,
		UpdateChannel:      gen.Stable,
		UpdateAvailable:    false,
		Updates:            []gen.ReleaseEntry{},
		WhatsNew:           []gen.ReleaseEntry{},
		SelfUpdate: gen.SelfUpdateStatus{
			Supported:         false,
			UnsupportedReason: &reason,
			Supervised:        false,
			BaseVersion:       s.version,
			RunningVersion:    s.version,
			OverrideActive:    false,
			Phase:             gen.Idle,
			DoneBytes:         0,
			TotalBytes:        0,
			GraceSec:          selfupdate.DefaultGraceSec,
			RollbackTargets:   []gen.RollbackTarget{},
		},
	}
}

func toSystemVersionResponse(info selfupdate.VersionInfo) gen.SystemVersionResponse {
	ch := gen.UpdateChannel(info.UpdateChannel)
	if !ch.Valid() {
		ch = gen.Stable
	}
	return gen.SystemVersionResponse{
		Version:            info.Version,
		RepoSlug:           optStrPtr(info.RepoSlug),
		ReleaseBaseUrl:     optStrPtr(info.ReleaseBaseURL),
		UpdateCheckEnabled: info.UpdateCheckEnabled,
		UpdateChannel:      ch,
		LatestVersion:      optStrPtr(info.LatestVersion),
		UpdateAvailable:    info.UpdateAvailable,
		Updates:            toGenReleaseEntries(info.Updates),
		WhatsNew:           toGenReleaseEntries(info.WhatsNew),
		ReleaseUrl:         optStrPtr(info.ReleaseURL),
		CheckedAt:          copyTimePtr(info.CheckedAt),
		CheckError:         optStrPtr(info.CheckError),
		SelfUpdate:         toGenSelfUpdateStatus(info.SelfUpdate),
	}
}

func toGenReleaseEntries(in []release.Release) []gen.ReleaseEntry {
	out := make([]gen.ReleaseEntry, 0, len(in))
	for _, r := range in {
		groups := make([]gen.ChangelogGroup, 0, len(r.Groups))
		for _, g := range r.Groups {
			groups = append(groups, gen.ChangelogGroup{
				Title: g.Title,
				Items: nonNilStrings(g.Items),
			})
		}
		out = append(out, gen.ReleaseEntry{
			Version:    r.Version,
			Date:       optStrPtr(r.Date),
			Summary:    optStrPtr(r.Summary),
			Prerelease: r.Prerelease,
			Groups:     groups,
		})
	}
	return out
}

func toGenSelfUpdateStatus(su selfupdate.SelfUpdateStatus) gen.SelfUpdateStatus {
	phase := gen.SelfUpdatePhase(su.Phase)
	if !phase.Valid() {
		phase = gen.Idle
	}
	var rolledBack *gen.RolledBackNotice
	if su.RolledBack != nil {
		rb := su.RolledBack
		rolledBack = &gen.RolledBackNotice{
			FailedVersion:    rb.FailedVersion,
			RestoredVersion:  rb.RestoredVersion,
			Reason:           rb.Reason,
			CrashLogTail:     optStrPtr(rb.CrashLogTail),
			DatabaseRestored: rb.DatabaseRestored,
			OccurredAt:       rb.OccurredAt,
		}
	}
	targets := make([]gen.RollbackTarget, 0, len(su.RollbackTargets))
	for _, t := range su.RollbackTargets {
		kind := gen.RollbackTargetKind(t.Kind)
		if !kind.Valid() {
			kind = gen.Slot
		}
		var backupSize *int64
		if t.HasDatabaseBackup || t.BackupSizeBytes > 0 {
			sz := t.BackupSizeBytes
			backupSize = &sz
		}
		targets = append(targets, gen.RollbackTarget{
			Id:                t.ID,
			Version:           t.Version,
			Kind:              kind,
			InstalledAt:       copyTimePtr(t.InstalledAt),
			HasDatabaseBackup: t.HasDatabaseBackup,
			BackupFileName:    optStrPtr(t.BackupFileName),
			BackupSizeBytes:   backupSize,
			BackupCreatedAt:   copyTimePtr(t.BackupCreatedAt),
		})
	}
	return gen.SelfUpdateStatus{
		Supported:             su.Supported,
		UnsupportedReason:     optStrPtr(su.UnsupportedReason),
		Supervised:            su.Supervised,
		BaseVersion:           su.BaseVersion,
		RunningVersion:        su.RunningVersion,
		OverrideActive:        su.OverrideActive,
		PreviousStableVersion: optStrPtr(su.PreviousStableVersion),
		Phase:                 phase,
		TargetVersion:         optStrPtr(su.TargetVersion),
		DoneBytes:             su.DoneBytes,
		TotalBytes:            su.TotalBytes,
		Error:                 optStrPtr(su.Error),
		GraceSec:              su.GraceSec,
		RolledBack:            rolledBack,
		RollbackTargets:       targets,
	}
}

func optStrPtr(s string) *string {
	if s == "" {
		return nil
	}
	cp := s
	return &cp
}

func copyTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

// --- Error Rules ---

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
		ID:                 newID("er"),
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

// --- Upstreams ---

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
		mgmtHint = maskSecret(mgmtToken)
	}
	syncCfg := applySyncConfigInput(domain.DefaultUpstreamSyncConfig(), b.SyncConfig)
	balCfg := applyBalanceConfigInput(domain.DefaultUpstreamBalanceConfig(), b.BalanceConfig)

	disabledCaps, err := fromGenCapabilities(b.DisabledCapabilities)
	if err != nil {
		return gen.CreateUpstream400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
	}

	now := s.nowFn().UTC()
	u := &domain.Upstream{
		ID:                   newID("up"),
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
		existing.MgmtTokenHint = maskSecret(tok)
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
		ID:                   newID("uk"),
		UpstreamID:           request.UpstreamId,
		Name:                 name,
		SecretPlain:          secret,
		SecretHint:           maskSecret(secret),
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
		existing.SecretHint = maskSecret(sec)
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
	if s.health != nil {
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

// --- Route Groups & Route Simulator ---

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
	groupID := newID("grp")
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
		seed = "sim-" + newID("seed")
	}

	inbound := domain.Protocol(b.InboundProtocol)
	var candidates []domain.Candidate
	if s.routing != nil {
		candidates = s.routing.ResolveCandidates(group, model, inbound)
	}

	var sticky *domain.AffinityMatch
	if group.StickyEnabled && s.sessions != nil && b.SessionKey != nil && strings.TrimSpace(*b.SessionKey) != "" {
		sk := strings.TrimSpace(*b.SessionKey)
		vendor := vendorFromProtocol(inbound)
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

// --- Model Prices ---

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
		ID:               newID("mp"),
		ModelPattern:     pattern,
		Vendor:           string(b.Vendor),
		InputPerMillion:  b.InputPerMillion,
		OutputPerMillion: b.OutputPerMillion,
		CacheReadRatio:   derefFloatDefault(b.CacheReadRatio, 0.1),
		CacheWriteRatio:  derefFloatDefault(b.CacheWriteRatio, 1.25),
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

	plaintext, err := generateClientToken()
	if err != nil {
		return nil, err
	}

	now := s.nowFn().UTC()
	ck := &domain.ClientKey{
		ID:              newID("ck"),
		Name:            name,
		TokenHash:       hashTokenSHA256(plaintext),
		TokenPrefix:     tokenPrefix(plaintext),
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

// --- Active Sessions ---

func (s *Server) ListActiveSessions(_ context.Context, _ gen.ListActiveSessionsRequestObject) (gen.ListActiveSessionsResponseObject, error) {
	items := make([]gen.ActiveSessionView, 0)
	if s.sessions != nil {
		sessions := s.sessions.ListActive(s.nowFn())
		items = make([]gen.ActiveSessionView, 0, len(sessions))
		for _, sess := range sessions {
			kind := gen.PrefixAffinity
			if sess.Kind == string(gen.ResponsePin) {
				kind = gen.ResponsePin
			}
			items = append(items, gen.ActiveSessionView{
				Fingerprint:  sess.Fingerprint,
				Kind:         kind,
				Vendor:       sess.Vendor,
				Model:        sess.Model,
				UpstreamId:   sess.UpstreamID,
				UpstreamName: sess.UpstreamName,
				KeyId:        sess.KeyID,
				KeyName:      sess.KeyName,
				Hits:         int(sess.Hits),
				IdleSeconds:  int(sess.IdleSeconds),
				EstRetention: sess.EstRetention,
				LastSeenAt:   sess.LastSeenAt,
			})
		}
	}
	return gen.ListActiveSessions200JSONResponse{Items: items}, nil
}

func (s *Server) ClearActiveSessions(_ context.Context, request gen.ClearActiveSessionsRequestObject) (gen.ClearActiveSessionsResponseObject, error) {
	if s.sessions != nil {
		s.sessions.Clear(
			strings.TrimSpace(derefString(request.Params.KeyId)),
			strings.TrimSpace(derefString(request.Params.Fingerprint)),
		)
	}
	return gen.ClearActiveSessions204Response{}, nil
}

// --- Request Logs ---

func (s *Server) ListRequestLogs(ctx context.Context, request gen.ListRequestLogsRequestObject) (gen.ListRequestLogsResponseObject, error) {
	page := 1
	if request.Params.Page != nil && *request.Params.Page > 0 {
		page = *request.Params.Page
	}
	pageSize := 30
	if request.Params.PageSize != nil && *request.Params.PageSize > 0 {
		pageSize = *request.Params.PageSize
	}
	if pageSize > 200 {
		pageSize = 200
	}

	status := ""
	if request.Params.Status != nil {
		status = string(*request.Params.Status)
	}

	filter := LogFilter{
		Page:          page,
		PageSize:      pageSize,
		Status:        status,
		Protocol:      strings.TrimSpace(derefString(request.Params.Protocol)),
		Operation:     strings.TrimSpace(derefString(request.Params.Operation)),
		Model:         strings.TrimSpace(derefString(request.Params.Model)),
		GroupID:       strings.TrimSpace(derefString(request.Params.GroupId)),
		UpstreamID:    strings.TrimSpace(derefString(request.Params.UpstreamId)),
		UpstreamKeyID: strings.TrimSpace(derefString(request.Params.KeyId)),
		ClientKeyID:   strings.TrimSpace(derefString(request.Params.ClientKeyId)),
		ErrorClass:    strings.TrimSpace(derefString(request.Params.ErrorClass)),
		Query:         strings.TrimSpace(derefString(request.Params.Q)),
	}

	logs, total, err := s.store.ListRequestLogs(ctx, filter)
	if err != nil {
		return nil, err
	}
	items := make([]gen.RequestLogSummary, 0, len(logs))
	for i := range logs {
		items = append(items, toRequestLogSummary(&logs[i]))
	}
	return gen.ListRequestLogs200JSONResponse{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

func (s *Server) GetRequestLogDetail(ctx context.Context, request gen.GetRequestLogDetailRequestObject) (gen.GetRequestLogDetailResponseObject, error) {
	logRec, err := s.store.GetRequestLog(ctx, request.LogId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.GetRequestLogDetail404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "request log not found")}, nil
		}
		return nil, err
	}

	return gen.GetRequestLogDetail200JSONResponse{
		Summary:      toRequestLogSummary(logRec),
		RequestShape: toRequestShapeSummary(logRec.RequestShape),
		AttemptTrail: toAttemptRecordSlice(logRec.AttemptTrail),
		ScoreTrace:   toScoreTraceSlice(logRec.ScoreTrace),
	}, nil
}

// --- Helpers & Mappers ---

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
	return gen.ModelPriceView{
		Id:               p.ID,
		ModelPattern:     p.ModelPattern,
		Vendor:           p.Vendor,
		InputPerMillion:  p.InputPerMillion,
		OutputPerMillion: p.OutputPerMillion,
		CacheReadRatio:   p.CacheReadRatio,
		CacheWriteRatio:  p.CacheWriteRatio,
		UpdatedAt:        p.UpdatedAt,
	}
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

func vendorFromProtocol(p domain.Protocol) string {
	switch p {
	case domain.ProtocolAnthropic:
		return "anthropic"
	case domain.ProtocolOpenAIChat, domain.ProtocolOpenAIResponses:
		return "openai"
	case domain.ProtocolGemini:
		return "gemini"
	default:
		return "default"
	}
}

func newID(prefix string) string {
	id, err := uuid.NewV7()
	if err != nil {
		id = uuid.New()
	}
	return prefix + "_" + strings.ReplaceAll(id.String(), "-", "")
}

func generateClientToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate client token: %w", err)
	}
	return "sk-vrn-" + hex.EncodeToString(buf), nil
}

func hashTokenSHA256(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func tokenPrefix(plaintext string) string {
	if len(plaintext) <= 14 {
		return plaintext
	}
	return plaintext[:14] + "..."
}

func maskSecret(plain string) string {
	n := len(plain)
	if n <= 8 {
		if n <= 2 {
			return "***"
		}
		return plain[:2] + "..."
	}
	if n <= 12 {
		return plain[:4] + "..." + plain[n-3:]
	}
	return plain[:6] + "..." + plain[n-4:]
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

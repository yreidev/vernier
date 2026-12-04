package admin

import (
	"context"
	"errors"
	"fmt"
	"github.com/yreidev/vernier/internal/admin/gen"
	"github.com/yreidev/vernier/internal/release"
	"github.com/yreidev/vernier/internal/selfupdate"
	"strings"
	"time"
)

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

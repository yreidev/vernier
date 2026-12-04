package admin

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/admin/gen"
	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/upstreamsync"
)

func (s *Server) CheckAllUpstreamBalances(ctx context.Context, _ gen.CheckAllUpstreamBalancesRequestObject) (gen.CheckAllUpstreamBalancesResponseObject, error) {
	if s.sync == nil {
		return nil, errors.New("upstream sync service not configured")
	}
	res, err := s.sync.CheckAllUpstreamsBalance(ctx)
	if err != nil {
		return nil, err
	}
	now := s.nowFn().UTC()
	out := gen.AllBalancesCheckResponse{
		CheckedUpstreams: res.CheckedUpstreams,
		CheckedKeys:      res.CheckedKeys,
		Errors:           res.Errors,
		Results:          make([]gen.UpstreamBalanceCheckResponse, 0, len(res.Results)),
	}
	for i := range res.Results {
		out.Results = append(out.Results, s.toUpstreamBalanceCheckResponse(ctx, &res.Results[i], false, now))
	}
	return gen.CheckAllUpstreamBalances200JSONResponse(out), nil
}

func (s *Server) CheckUpstreamBalance(ctx context.Context, request gen.CheckUpstreamBalanceRequestObject) (gen.CheckUpstreamBalanceResponseObject, error) {
	if s.sync == nil {
		return nil, errors.New("upstream sync service not configured")
	}
	res, err := s.sync.CheckUpstreamBalance(ctx, request.UpstreamId)
	if err != nil {
		if errors.Is(err, upstreamsync.ErrNotFound) || errors.Is(err, ErrNotFound) {
			return gen.CheckUpstreamBalance404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "upstream not found")}, nil
		}
		return nil, err
	}
	now := s.nowFn().UTC()
	return gen.CheckUpstreamBalance200JSONResponse(s.toUpstreamBalanceCheckResponse(ctx, res, true, now)), nil
}

func (s *Server) CheckUpstreamKeyBalance(ctx context.Context, request gen.CheckUpstreamKeyBalanceRequestObject) (gen.CheckUpstreamKeyBalanceResponseObject, error) {
	if s.sync == nil {
		return nil, errors.New("upstream sync service not configured")
	}
	res, err := s.sync.CheckKeyBalance(ctx, request.KeyId)
	if err != nil {
		if errors.Is(err, upstreamsync.ErrNotFound) || errors.Is(err, ErrNotFound) {
			return gen.CheckUpstreamKeyBalance404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "upstream key not found")}, nil
		}
		return nil, err
	}
	now := s.nowFn().UTC()
	out := gen.KeyBalanceCheckResponse{
		KeyId:        res.KeyID,
		KeyName:      res.KeyName,
		Snapshot:     toBalanceSnapshotView(res.Snapshot),
		AutoDisabled: res.AutoDisabled,
	}
	if s.store != nil {
		if k, kErr := s.store.GetUpstreamKey(ctx, res.KeyID); kErr == nil && k != nil {
			kv := s.toUpstreamKeyView(s.lookupUpstreamForKey(ctx, k), k, now)
			out.Key = &kv
		}
	}
	return gen.CheckUpstreamKeyBalance200JSONResponse(out), nil
}

func (s *Server) GetServerChanMaxSettings(ctx context.Context, _ gen.GetServerChanMaxSettingsRequestObject) (gen.GetServerChanMaxSettingsResponseObject, error) {
	if s.store == nil {
		return nil, errors.New("store not configured")
	}
	st, err := s.store.GetServerChanMaxSettings(ctx, s.envServerChanSendKey)
	if err != nil {
		return nil, err
	}
	return gen.GetServerChanMaxSettings200JSONResponse(toServerChanMaxSettingsView(st)), nil
}

func (s *Server) UpdateServerChanMaxSettings(ctx context.Context, request gen.UpdateServerChanMaxSettingsRequestObject) (gen.UpdateServerChanMaxSettingsResponseObject, error) {
	if s.store == nil {
		return nil, errors.New("store not configured")
	}
	if request.Body == nil {
		return gen.UpdateServerChanMaxSettings400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "request body is required")}, nil
	}
	b := request.Body

	if sk := strings.TrimSpace(derefString(b.SendKey)); sk != "" {
		if _, _, err := domain.ParseServerChanSendKey(sk); err != nil {
			return gen.UpdateServerChanMaxSettings400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
		}
	}
	var tags []string
	if b.Tags != nil {
		normTags, err := domain.NormalizeNotificationTags(*b.Tags)
		if err != nil {
			return gen.UpdateServerChanMaxSettings400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
		}
		tags = normTags
	}
	endpoint := strings.TrimRight(strings.TrimSpace(derefString(b.BaseUrl)), "/")
	if endpoint != "" {
		parsed, err := url.Parse(endpoint)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return gen.UpdateServerChanMaxSettings400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "baseUrl 必须是有效的 http/https 地址")}, nil
		}
	}
	consoleURL := strings.TrimRight(strings.TrimSpace(derefString(b.ActionBaseUrl)), "/")
	if consoleURL != "" {
		if _, ok := domain.IsPublicHTTPSURL(consoleURL); !ok {
			return gen.UpdateServerChanMaxSettings400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "actionBaseUrl 必须使用公网 HTTPS 地址（禁止 localhost 或私网 IP）")}, nil
		}
	}
	cooldown := b.CooldownMinutes
	if cooldown <= 0 {
		cooldown = 360
	}
	if cooldown < 1 || cooldown > 1440 {
		return gen.UpdateServerChanMaxSettings400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "cooldownMinutes 必须在 1 到 1440 之间")}, nil
	}

	in := &domain.ServerChanMaxSettings{
		Enabled:                  b.Enabled,
		SendKeyPlain:             strings.TrimSpace(derefString(b.SendKey)),
		ClearSendKey:             derefBoolDefault(b.ClearSendKey, false),
		Endpoint:                 endpoint,
		Tags:                     tags,
		ConsoleURL:               consoleURL,
		ActionMotionEnabled:      consoleURL != "",
		RepeatCooldownMinutes:    cooldown,
		NotifyOnBalanceLow:       b.NotifyOnLow,
		NotifyOnBalanceEmpty:     b.NotifyOnEmpty,
		NotifyOnBalanceError:     b.NotifyOnError,
		NotifyOnBalanceRecovered: b.NotifyOnRecovered,
	}

	if _, err := s.store.SaveServerChanMaxSettings(ctx, in); err != nil {
		if errors.Is(err, ErrInvalidInput) {
			return gen.UpdateServerChanMaxSettings400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", err.Error())}, nil
		}
		return nil, err
	}
	fresh, err := s.store.GetServerChanMaxSettings(ctx, s.envServerChanSendKey)
	if err != nil {
		return nil, err
	}
	return gen.UpdateServerChanMaxSettings200JSONResponse(toServerChanMaxSettingsView(fresh)), nil
}

func (s *Server) TestServerChanMaxNotification(ctx context.Context, _ gen.TestServerChanMaxNotificationRequestObject) (gen.TestServerChanMaxNotificationResponseObject, error) {
	if s.notifier == nil || s.store == nil {
		return gen.TestServerChanMaxNotification400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "Server酱 Max 通知未配置")}, nil
	}
	st, err := s.store.GetServerChanMaxSettings(ctx, s.envServerChanSendKey)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(st.SendKeyPlain) == "" {
		return gen.TestServerChanMaxNotification400JSONResponse{ErrorResponseJSONResponse: apiErr("invalid_input", "请先配置有效的 Server酱 Max SendKey")}, nil
	}
	res, err := s.notifier.SendTest(ctx)
	if err != nil {
		return gen.TestServerChanMaxNotification502JSONResponse(gen.ApiError{
			Code:    "scmax_push_failed",
			Message: err.Error(),
		}), nil
	}
	return gen.TestServerChanMaxNotification200JSONResponse{
		Ok:        true,
		PushId:    res.PushID,
		MessageId: res.MessageID,
		RequestId: res.RequestID,
		Message:   "测试推送已发送至 Server酱 Max",
	}, nil
}

func (s *Server) toUpstreamBalanceCheckResponse(ctx context.Context, res *upstreamsync.UpstreamBalanceCheckResult, includeUpstream bool, now time.Time) gen.UpstreamBalanceCheckResponse {
	out := gen.UpstreamBalanceCheckResponse{
		UpstreamId:   res.UpstreamID,
		UpstreamName: res.UpstreamName,
		Snapshot:     toBalanceSnapshotView(res.Snapshot),
		Keys:         make([]gen.KeyBalanceCheckResponse, 0, len(res.Keys)),
	}
	for _, kr := range res.Keys {
		out.Keys = append(out.Keys, gen.KeyBalanceCheckResponse{
			KeyId:        kr.KeyID,
			KeyName:      kr.KeyName,
			Snapshot:     toBalanceSnapshotView(kr.Snapshot),
			AutoDisabled: kr.AutoDisabled,
		})
	}
	if includeUpstream && s.store != nil {
		if u, err := s.store.GetUpstream(ctx, res.UpstreamID); err == nil && u != nil {
			uv := s.toUpstreamView(u, now)
			out.Upstream = &uv
		}
	}
	return out
}

func toServerChanMaxSettingsView(st *domain.ServerChanMaxSettings) gen.ServerChanMaxSettingsView {
	if st == nil {
		d := domain.DefaultServerChanMaxSettings()
		st = &d
	}
	src := gen.ServerChanMaxSendKeySourceNone
	switch st.SendKeySource {
	case "db":
		src = gen.ServerChanMaxSendKeySourceDb
	case "env":
		src = gen.ServerChanMaxSendKeySourceEnv
	}
	uid := ""
	resolved := strings.TrimRight(strings.TrimSpace(st.ResolvedEndpoint), "/")
	if st.SendKeyPlain != "" {
		if parsedUID, defaultBase, err := domain.ParseServerChanSendKey(st.SendKeyPlain); err == nil {
			uid = parsedUID
			if resolved == "" {
				resolved = defaultBase
			}
		}
	}
	if strings.TrimSpace(st.Endpoint) != "" {
		resolved = strings.TrimRight(strings.TrimSpace(st.Endpoint), "/")
	}
	view := gen.ServerChanMaxSettingsView{
		Enabled:           st.Enabled,
		HasSendKey:        st.HasSendKey,
		SendKeyHint:       st.SendKeyHint,
		SendKeySource:     src,
		Uid:               uid,
		BaseUrl:           st.Endpoint,
		ResolvedBaseUrl:   resolved,
		Tags:              nonNilStrings(st.Tags),
		NotifyOnLow:       st.NotifyOnBalanceLow,
		NotifyOnEmpty:     st.NotifyOnBalanceEmpty,
		NotifyOnError:     st.NotifyOnBalanceError,
		NotifyOnRecovered: st.NotifyOnBalanceRecovered,
		CooldownMinutes:   st.RepeatCooldownMinutes,
		ActionBaseUrl:     st.ConsoleURL,
		LastPushedAt:      st.LastPushAt,
	}
	if st.LastPushID != "" {
		id := st.LastPushID
		view.LastPushId = &id
	}
	if st.LastError != "" {
		e := st.LastError
		view.LastError = &e
	}
	return view
}

func applyBalanceConfigInput(base domain.UpstreamBalanceConfig, in *gen.UpstreamBalanceConfigInput) domain.UpstreamBalanceConfig {
	out := base
	if out.IntervalMinutes < 5 {
		out.IntervalMinutes = 60
	}
	if in == nil {
		return out
	}
	if in.AutoCheckEnabled != nil {
		out.AutoCheckEnabled = *in.AutoCheckEnabled
	}
	if in.IntervalMinutes != nil && *in.IntervalMinutes >= 5 && *in.IntervalMinutes <= 1440 {
		out.IntervalMinutes = *in.IntervalMinutes
	}
	if in.LowThreshold != nil && *in.LowThreshold >= 0 {
		out.LowThreshold = *in.LowThreshold
	}
	if in.AutoDisableOnEmpty != nil {
		out.AutoDisableOnEmpty = *in.AutoDisableOnEmpty
	}
	if in.Custom != nil {
		c := &domain.CustomBalanceConfig{
			Enabled:       derefBoolDefault(in.Custom.Enabled, false),
			URL:           strings.TrimSpace(derefString(in.Custom.Url)),
			Method:        strings.ToUpper(strings.TrimSpace(derefString(in.Custom.Method))),
			Headers:       nonNilStringMap(derefMap(in.Custom.Headers)),
			Body:          derefString(in.Custom.Body),
			JSONPath:      strings.TrimSpace(derefString(in.Custom.JsonPath)),
			UsedJSONPath:  strings.TrimSpace(derefString(in.Custom.UsedJsonPath)),
			LimitJSONPath: strings.TrimSpace(derefString(in.Custom.LimitJsonPath)),
			Divisor:       derefPositiveFloatDefault(in.Custom.Divisor, 1),
			Currency:      strings.ToUpper(strings.TrimSpace(derefString(in.Custom.Currency))),
		}
		if c.Enabled || c.URL != "" || c.JSONPath != "" || c.LimitJSONPath != "" {
			out.Custom = c
		} else {
			out.Custom = nil
		}
	}
	return out
}

func toUpstreamBalanceConfigView(cfg domain.UpstreamBalanceConfig) gen.UpstreamBalanceConfigView {
	interval := cfg.IntervalMinutes
	if interval < 5 {
		interval = 60
	}
	view := gen.UpstreamBalanceConfigView{
		AutoCheckEnabled:   cfg.AutoCheckEnabled,
		IntervalMinutes:    interval,
		LowThreshold:       cfg.LowThreshold,
		AutoDisableOnEmpty: cfg.AutoDisableOnEmpty,
	}
	if cfg.Custom != nil {
		c := cfg.Custom
		hdrs := nonNilStringMap(c.Headers)
		div := c.Divisor
		if div <= 0 {
			div = 1
		}
		view.Custom = &gen.CustomBalanceConfig{
			Enabled:       &c.Enabled,
			Url:           strPtrNonEmpty(c.URL),
			Method:        strPtrNonEmpty(c.Method),
			Headers:       &hdrs,
			Body:          strPtrNonEmpty(c.Body),
			JsonPath:      strPtrNonEmpty(c.JSONPath),
			UsedJsonPath:  strPtrNonEmpty(c.UsedJSONPath),
			LimitJsonPath: strPtrNonEmpty(c.LimitJSONPath),
			Divisor:       &div,
			Currency:      strPtrNonEmpty(c.Currency),
		}
	}
	return view
}

func toBalanceSnapshotView(sn *domain.BalanceSnapshot) *gen.BalanceSnapshot {
	if sn == nil {
		return nil
	}
	status := gen.BalanceStatus(sn.Status)
	if sn.Status == domain.BalanceStatusUnchecked || status == "" {
		status = gen.BalanceStatusUnchecked
	}
	var unlimPtr *bool
	if sn.Unlimited {
		t := true
		unlimPtr = &t
	}
	var windowsPtr *[]gen.BalanceWindow
	if len(sn.Windows) > 0 {
		wins := make([]gen.BalanceWindow, 0, len(sn.Windows))
		for _, w := range sn.Windows {
			wins = append(wins, gen.BalanceWindow{
				Name:      w.Name,
				Used:      w.Used,
				Limit:     w.Limit,
				Remaining: w.Remaining,
				Unit:      strPtrNonEmpty(w.Unit),
				ResetAt:   w.ResetAt,
			})
		}
		windowsPtr = &wins
	}
	return &gen.BalanceSnapshot{
		Status:        status,
		Source:        strPtrNonEmpty(sn.Source),
		Scope:         strPtrNonEmpty(sn.Scope),
		Amount:        sn.Amount,
		Currency:      strPtrNonEmpty(sn.Currency),
		Unlimited:     unlimPtr,
		Used:          sn.Used,
		PlanName:      strPtrNonEmpty(sn.PlanName),
		Windows:       windowsPtr,
		Note:          strPtrNonEmpty(sn.Note),
		Error:         strPtrNonEmpty(sn.Error),
		CheckedAt:     sn.CheckedAt,
		LastSuccessAt: sn.LastSuccessAt,
	}
}

func strPtrNonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	cp := s
	return &cp
}

func derefPositiveFloatDefault(p *float64, def float64) float64 {
	if p == nil || *p <= 0 {
		return def
	}
	return *p
}

package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/yreidev/vernier/internal/admin"
	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/executor"
	"github.com/yreidev/vernier/internal/store"
)

// adminStoreAdapter bridges *store.Store to the admin.Store port interface,
// mapping store sentinel errors and invalidating cached upstream HTTP clients on change.
type adminStoreAdapter struct {
	s    *store.Store
	pool *executor.ClientPool
	flow domain.FlowObserver
}

func mapStoreErr(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return errors.Join(admin.ErrNotFound, err)
	case errors.Is(err, store.ErrConflict):
		return errors.Join(admin.ErrConflict, err)
	case errors.Is(err, store.ErrInvalidArgument), errors.Is(err, store.ErrCannotDeleteDefaultGroup):
		return errors.Join(admin.ErrInvalidInput, err)
	default:
		return err
	}
}

func (a *adminStoreAdapter) OverviewStats(ctx context.Context, windowMinutes int) (admin.OverviewStats, error) {
	st, err := a.s.OverviewStats(ctx, windowMinutes)
	if err != nil {
		return admin.OverviewStats{}, mapStoreErr(err)
	}
	series := make([]admin.OverviewBucket, 0, len(st.Series))
	for _, b := range st.Series {
		series = append(series, admin.OverviewBucket{
			Timestamp:    b.Timestamp,
			Requests:     int(b.Requests),
			Errors:       int(b.Errors),
			TTFTP50Ms:    b.TTFTP50Ms,
			TTFTP95Ms:    b.TTFTP95Ms,
			CacheHitRate: b.CacheHitRate,
		})
	}
	return admin.OverviewStats{
		TotalRequests: int(st.TotalRequests),
		SuccessRate:   st.SuccessRate,
		CacheHitRate:  st.CacheHitRate,
		HedgeRate:     st.HedgeRate,
		HedgeWinRate:  st.HedgeWinRate,
		TTFTP50Ms:     st.TTFTP50Ms,
		TTFTP95Ms:     st.TTFTP95Ms,
		AvgTPS:        st.AvgTPS,
		Series:        series,
	}, nil
}

func (a *adminStoreAdapter) ListRequestLogs(ctx context.Context, filter admin.LogFilter) ([]domain.RequestLog, int, error) {
	page, err := a.s.ListRequestLogs(ctx, store.RequestLogFilter{
		Page:          filter.Page,
		PageSize:      filter.PageSize,
		Status:        filter.Status,
		Protocol:      filter.Protocol,
		Operation:     filter.Operation,
		Model:         filter.Model,
		GroupID:       filter.GroupID,
		UpstreamID:    filter.UpstreamID,
		UpstreamKeyID: filter.UpstreamKeyID,
		ClientKeyID:   filter.ClientKeyID,
		ErrorClass:    filter.ErrorClass,
		Query:         filter.Query,
	})
	if err != nil {
		return nil, 0, mapStoreErr(err)
	}
	return page.Items, int(page.Total), nil
}

func (a *adminStoreAdapter) GetRequestLog(ctx context.Context, id string) (*domain.RequestLog, error) {
	rec, err := a.s.GetRequestLog(ctx, id)
	return rec, mapStoreErr(err)
}

func (a *adminStoreAdapter) ListUpstreams(ctx context.Context) ([]domain.Upstream, error) {
	items, err := a.s.ListUpstreams(ctx)
	return items, mapStoreErr(err)
}

func (a *adminStoreAdapter) GetUpstream(ctx context.Context, id string) (*domain.Upstream, error) {
	u, err := a.s.GetUpstream(ctx, id)
	return u, mapStoreErr(err)
}

func (a *adminStoreAdapter) CreateUpstream(ctx context.Context, u *domain.Upstream) error {
	created, err := a.s.CreateUpstream(ctx, u)
	if err != nil {
		return mapStoreErr(err)
	}
	*u = *created
	return nil
}

func (a *adminStoreAdapter) UpdateUpstream(ctx context.Context, u *domain.Upstream) error {
	updated, err := a.s.UpdateUpstream(ctx, u)
	if err != nil {
		return mapStoreErr(err)
	}
	*u = *updated
	if a.pool != nil {
		a.pool.Evict(u.ID)
	}
	return nil
}

func (a *adminStoreAdapter) DeleteUpstream(ctx context.Context, id string) error {
	if err := a.s.DeleteUpstream(ctx, id); err != nil {
		return mapStoreErr(err)
	}
	if a.pool != nil {
		a.pool.Evict(id)
	}
	return nil
}

func (a *adminStoreAdapter) GetUpstreamKey(ctx context.Context, keyID string) (*domain.UpstreamKey, error) {
	k, err := a.s.GetUpstreamKey(ctx, keyID)
	return k, mapStoreErr(err)
}

func (a *adminStoreAdapter) CreateUpstreamKey(ctx context.Context, k *domain.UpstreamKey) error {
	created, err := a.s.CreateUpstreamKey(ctx, k)
	if err != nil {
		return mapStoreErr(err)
	}
	*k = *created
	return nil
}

func (a *adminStoreAdapter) UpdateUpstreamKey(ctx context.Context, k *domain.UpstreamKey) error {
	updated, err := a.s.UpdateUpstreamKey(ctx, k)
	if err != nil {
		return mapStoreErr(err)
	}
	*k = *updated
	return nil
}

func (a *adminStoreAdapter) DeleteUpstreamKey(ctx context.Context, keyID string) error {
	return mapStoreErr(a.s.DeleteUpstreamKey(ctx, keyID))
}

func (a *adminStoreAdapter) ReplaceKeyGroups(ctx context.Context, keyID string, groupIDs []string) error {
	return mapStoreErr(a.s.ReplaceKeyGroups(ctx, keyID, groupIDs))
}

func (a *adminStoreAdapter) UpdateUpstreamMgmtAuthAndSync(
	ctx context.Context,
	upstreamID string,
	mgmtUserID string,
	mgmtTokenPlain string,
	syncCfg *domain.UpstreamSyncConfig,
) (*domain.Upstream, error) {
	updated, err := a.s.UpdateUpstreamMgmtAuthAndSync(ctx, upstreamID, mgmtUserID, mgmtTokenPlain, syncCfg)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	if a.flow != nil && syncCfg != nil && syncCfg.LastSyncStatus != "" {
		lvl := "info"
		if syncCfg.LastSyncStatus != "ok" {
			lvl = "warn"
		}
		src := upstreamID
		if updated != nil && updated.Name != "" {
			src = updated.Name
		}
		msg := syncCfg.LastSyncMessage
		if msg == "" {
			msg = fmt.Sprintf("upstream sync status: %s", syncCfg.LastSyncStatus)
		}
		a.flow.RecordSystemEvent(domain.SystemEvent{
			Level:    lvl,
			Category: "sync",
			Source:   src,
			Message:  msg,
		})
	}
	return updated, nil
}

func (a *adminStoreAdapter) UpdateUpstreamKeyRatio(
	ctx context.Context,
	keyID string,
	multiplier float64,
	upstreamGroup string,
	ratioSource string,
	syncedAt time.Time,
) (*domain.UpstreamKey, error) {
	updated, err := a.s.UpdateUpstreamKeyRatio(ctx, keyID, multiplier, upstreamGroup, ratioSource, syncedAt)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	return updated, nil
}

func (a *adminStoreAdapter) UpdateUpstreamBalanceSnapshot(ctx context.Context, upstreamID string, snap *domain.BalanceSnapshot) error {
	return mapStoreErr(a.s.UpdateUpstreamBalanceSnapshot(ctx, upstreamID, snap))
}

func (a *adminStoreAdapter) UpdateUpstreamKeyBalanceSnapshot(ctx context.Context, keyID string, snap *domain.BalanceSnapshot) error {
	return mapStoreErr(a.s.UpdateUpstreamKeyBalanceSnapshot(ctx, keyID, snap))
}

func (a *adminStoreAdapter) SetUpstreamKeyEnabled(ctx context.Context, keyID string, enabled bool) error {
	return mapStoreErr(a.s.SetUpstreamKeyEnabled(ctx, keyID, enabled))
}

func (a *adminStoreAdapter) GetServerChanMaxSettings(ctx context.Context, envFallbackSendKey string) (*domain.ServerChanMaxSettings, error) {
	out, err := a.s.GetServerChanMaxSettings(ctx, envFallbackSendKey)
	return out, mapStoreErr(err)
}

func (a *adminStoreAdapter) SaveServerChanMaxSettings(ctx context.Context, in *domain.ServerChanMaxSettings) (*domain.ServerChanMaxSettings, error) {
	out, err := a.s.SaveServerChanMaxSettings(ctx, in)
	return out, mapStoreErr(err)
}

func (a *adminStoreAdapter) UpdateServerChanMaxDeliveryState(ctx context.Context, pushID string, pushedAt time.Time, errMsg string) error {
	return mapStoreErr(a.s.UpdateServerChanMaxDeliveryState(ctx, pushID, pushedAt, errMsg))
}

func (a *adminStoreAdapter) ListRouteGroups(ctx context.Context) ([]domain.RouteGroup, error) {
	items, err := a.s.ListRouteGroups(ctx)
	return items, mapStoreErr(err)
}

func (a *adminStoreAdapter) GetRouteGroup(ctx context.Context, id string) (*domain.RouteGroup, error) {
	g, err := a.s.GetRouteGroup(ctx, id)
	return g, mapStoreErr(err)
}

func (a *adminStoreAdapter) CreateRouteGroup(ctx context.Context, g *domain.RouteGroup) error {
	created, err := a.s.CreateRouteGroup(ctx, g)
	if err != nil {
		return mapStoreErr(err)
	}
	*g = *created
	return nil
}

func (a *adminStoreAdapter) UpdateRouteGroup(ctx context.Context, g *domain.RouteGroup) error {
	updated, err := a.s.UpdateRouteGroup(ctx, g)
	if err != nil {
		return mapStoreErr(err)
	}
	*g = *updated
	return nil
}

func (a *adminStoreAdapter) DeleteRouteGroup(ctx context.Context, id string) error {
	return mapStoreErr(a.s.DeleteRouteGroup(ctx, id))
}

func (a *adminStoreAdapter) ListModelPrices(ctx context.Context) ([]domain.ModelPrice, error) {
	items, err := a.s.ListModelPrices(ctx)
	return items, mapStoreErr(err)
}

func (a *adminStoreAdapter) UpsertModelPrice(ctx context.Context, p *domain.ModelPrice) error {
	saved, err := a.s.UpsertModelPrice(ctx, p)
	if err != nil {
		return mapStoreErr(err)
	}
	*p = *saved
	return nil
}

func (a *adminStoreAdapter) DeleteModelPrice(ctx context.Context, id string) error {
	return mapStoreErr(a.s.DeleteModelPrice(ctx, id))
}

func (a *adminStoreAdapter) GetModelPriceSyncSettings(ctx context.Context) (*domain.ModelPriceSyncSettings, error) {
	out, err := a.s.GetModelPriceSyncSettings(ctx)
	return out, mapStoreErr(err)
}

func (a *adminStoreAdapter) SaveModelPriceSyncSettings(ctx context.Context, in *domain.ModelPriceSyncSettings) (*domain.ModelPriceSyncSettings, error) {
	out, err := a.s.SaveModelPriceSyncSettings(ctx, in)
	return out, mapStoreErr(err)
}

func (a *adminStoreAdapter) UpdateModelPriceSyncState(ctx context.Context, state *domain.ModelPriceSyncSettings) (*domain.ModelPriceSyncSettings, error) {
	out, err := a.s.UpdateModelPriceSyncState(ctx, state)
	return out, mapStoreErr(err)
}

func (a *adminStoreAdapter) SyncCatalogModelPrices(ctx context.Context, items []domain.ModelPrice) (int, int, int, error) {
	upserted, removed, skippedManual, err := a.s.SyncCatalogModelPrices(ctx, items)
	return upserted, removed, skippedManual, mapStoreErr(err)
}

func (a *adminStoreAdapter) ListClientKeys(ctx context.Context) ([]domain.ClientKey, error) {
	items, err := a.s.ListClientKeys(ctx)
	return items, mapStoreErr(err)
}

func (a *adminStoreAdapter) GetClientKey(ctx context.Context, id string) (*domain.ClientKey, error) {
	ck, err := a.s.GetClientKey(ctx, id)
	return ck, mapStoreErr(err)
}

func (a *adminStoreAdapter) CreateClientKey(ctx context.Context, ck *domain.ClientKey) error {
	created, _, err := a.s.CreateClientKey(ctx, ck)
	if err != nil {
		return mapStoreErr(err)
	}
	*ck = *created
	return nil
}

func (a *adminStoreAdapter) UpdateClientKey(ctx context.Context, ck *domain.ClientKey) error {
	updated, err := a.s.UpdateClientKey(ctx, ck)
	if err != nil {
		return mapStoreErr(err)
	}
	*ck = *updated
	return nil
}

func (a *adminStoreAdapter) DeleteClientKey(ctx context.Context, id string) error {
	return mapStoreErr(a.s.DeleteClientKey(ctx, id))
}

func (a *adminStoreAdapter) ListErrorRules(ctx context.Context) ([]domain.ErrorRule, error) {
	items, err := a.s.ListErrorRules(ctx)
	return items, mapStoreErr(err)
}

func (a *adminStoreAdapter) GetErrorRule(ctx context.Context, id string) (*domain.ErrorRule, error) {
	r, err := a.s.GetErrorRule(ctx, id)
	return r, mapStoreErr(err)
}

func (a *adminStoreAdapter) CreateErrorRule(ctx context.Context, r *domain.ErrorRule) error {
	created, err := a.s.CreateErrorRule(ctx, r)
	if err != nil {
		return mapStoreErr(err)
	}
	*r = *created
	return nil
}

func (a *adminStoreAdapter) UpdateErrorRule(ctx context.Context, r *domain.ErrorRule) error {
	updated, err := a.s.UpdateErrorRule(ctx, r)
	if err != nil {
		return mapStoreErr(err)
	}
	*r = *updated
	return nil
}

func (a *adminStoreAdapter) DeleteErrorRule(ctx context.Context, id string) error {
	return mapStoreErr(a.s.DeleteErrorRule(ctx, id))
}

// adminUpstreamOpsAdapter bridges *executor.Engine to admin.UpstreamOps.
type adminUpstreamOpsAdapter struct {
	engine *executor.Engine
	flow   domain.FlowObserver
}

func (a *adminUpstreamOpsAdapter) SyncModels(ctx context.Context, upstream *domain.Upstream, secretPlain string) ([]string, error) {
	models, err := a.engine.SyncModels(ctx, upstream, secretPlain)
	if a.flow != nil && upstream != nil {
		if err != nil {
			a.flow.RecordSystemEvent(domain.SystemEvent{
				Level:    "warn",
				Category: "sync",
				Source:   upstream.Name,
				Message:  "Upstream model sync failed",
				Detail:   err.Error(),
			})
		} else {
			a.flow.RecordSystemEvent(domain.SystemEvent{
				Level:    "info",
				Category: "sync",
				Source:   upstream.Name,
				Message:  fmt.Sprintf("Synced %d models from upstream", len(models)),
			})
		}
	}
	return models, err
}

func (a *adminUpstreamOpsAdapter) ProbeKey(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, model string) admin.ProbeResult {
	res := a.engine.ProbeKey(ctx, upstream, key, model)
	if a.flow != nil && upstream != nil && key != nil {
		lvl := "info"
		msg := fmt.Sprintf("Key probe succeeded (%s, %dms)", res.Model, res.LatencyMs)
		if !res.OK {
			lvl = "warn"
			msg = fmt.Sprintf("Key probe failed (%s, HTTP %d)", res.Model, res.StatusCode)
		}
		a.flow.RecordSystemEvent(domain.SystemEvent{
			Level:    lvl,
			Category: "probe",
			Source:   upstream.Name + "/" + key.Name,
			Message:  msg,
			Detail:   res.Error,
		})
	}
	return admin.ProbeResult{
		Ok:             res.OK,
		StatusCode:     res.StatusCode,
		LatencyMs:      int(res.LatencyMs),
		Model:          res.Model,
		Error:          res.Error,
		HealthRecorded: res.HealthRecorded,
	}
}

func (a *adminUpstreamOpsAdapter) RetryBudgetActiveRatio() float64 {
	return a.engine.BudgetRate()
}

// ingressLogWriterAdapter bridges *store.LogWriter to ingress.LogWriter.
type ingressLogWriterAdapter struct {
	lw *store.LogWriter
}

func (a *ingressLogWriterAdapter) Enqueue(rec domain.RequestLog) {
	if a.lw != nil {
		a.lw.Write(rec)
	}
}

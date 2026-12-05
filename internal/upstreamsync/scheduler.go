package upstreamsync

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	// DefaultCheckInterval is the background cadence at which Scheduler checks due upstreams.
	DefaultCheckInterval = 1 * time.Minute
	perUpstreamSyncLimit = 45 * time.Second
)

// Scheduler periodically scans upstreams with AutoSyncEnabled and refreshes managed groups
// or probes key multipliers once IntervalMinutes has elapsed since LastSyncedAt.
type Scheduler struct {
	svc           *Service
	checkInterval time.Duration
}

// NewScheduler constructs a background upstream sync scheduler.
func NewScheduler(svc *Service, checkInterval time.Duration) *Scheduler {
	if checkInterval <= 0 {
		checkInterval = DefaultCheckInterval
	}
	return &Scheduler{
		svc:           svc,
		checkInterval: checkInterval,
	}
}

// Start runs the periodic scan loop until ctx is canceled.
func (sc *Scheduler) Start(ctx context.Context) {
	if sc == nil || sc.svc == nil {
		return
	}
	initialDelay := 15 * time.Second
	if sc.checkInterval > 0 && sc.checkInterval < initialDelay {
		initialDelay = sc.checkInterval
	}
	initTimer := time.NewTimer(initialDelay)
	select {
	case <-ctx.Done():
		initTimer.Stop()
		return
	case <-initTimer.C:
		sc.RunOnce(ctx)
	}

	ticker := time.NewTicker(sc.checkInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sc.RunOnce(ctx)
		}
	}
}

// RunOnce executes a single scan pass across pricing catalog sync and all due upstreams.
func (sc *Scheduler) RunOnce(ctx context.Context) {
	if sc == nil || sc.svc == nil || sc.svc.store == nil {
		return
	}
	sc.svc.SyncPricingCatalogIfDue(ctx)
	upstreams, err := sc.svc.store.ListUpstreams(ctx)
	if err != nil {
		slog.Warn("upstreamsync scheduler failed to list upstreams", "err", err)
		return
	}

	now := sc.svc.now()
	var dueBalanceIDs []string
	for i := range upstreams {
		u := &upstreams[i]
		if !u.Enabled {
			continue
		}

		if u.SyncConfig.AutoSyncEnabled {
			intervalMin := u.SyncConfig.IntervalMinutes
			if intervalMin <= 0 {
				intervalMin = 60
			}
			syncDue := true
			if u.SyncConfig.LastSyncedAt != nil {
				if now.Sub(*u.SyncConfig.LastSyncedAt) < time.Duration(intervalMin)*time.Minute {
					syncDue = false
				}
			}
			if syncDue {
				runCtx, cancel := context.WithTimeout(ctx, perUpstreamSyncLimit)
				sc.syncDueUpstream(runCtx, u, now)
				cancel()
			}
		}

		if u.BalanceConfig.AutoCheckEnabled {
			balInterval := u.BalanceConfig.IntervalMinutes
			if balInterval < 5 {
				balInterval = 60
			}
			balDue := true
			if u.BalanceSnapshot != nil && u.BalanceSnapshot.CheckedAt != nil {
				if now.Sub(*u.BalanceSnapshot.CheckedAt) < time.Duration(balInterval)*time.Minute {
					balDue = false
				}
			}
			if balDue {
				dueBalanceIDs = append(dueBalanceIDs, u.ID)
			}
		}
	}

	if len(dueBalanceIDs) > 0 {
		if _, err := sc.svc.CheckUpstreamsBalanceBatch(ctx, dueBalanceIDs); err != nil {
			slog.Warn("upstreamsync scheduler balance check batch failed", "err", err)
		}
	}
}

func (sc *Scheduler) syncDueUpstream(ctx context.Context, u *domain.Upstream, now time.Time) {
	hasMgmtToken := strings.TrimSpace(u.MgmtTokenPlain) != ""

	// Collect already-managed New-API groups on this upstream.
	var managedGroups []string
	var hasManualKeys bool
	seenGroup := make(map[string]bool)
	for _, k := range u.Keys {
		if k.ManagedSource == "new_api" && strings.TrimSpace(k.UpstreamGroup) != "" {
			g := strings.TrimSpace(k.UpstreamGroup)
			if u.SyncConfig.ExcludeAutoGroup && strings.EqualFold(g, "auto") {
				continue
			}
			if !seenGroup[g] {
				seenGroup[g] = true
				managedGroups = append(managedGroups, g)
			}
		} else if k.ManagedSource == "" {
			hasManualKeys = true
		}
	}

	// Path 1: Upstream has New-API mgmt token and existing managed group keys -> refresh ratios & models (respecting ModelSyncExclusions).
	if hasMgmtToken && len(managedGroups) > 0 {
		selections := make([]NewAPISyncSelection, 0, len(managedGroups))
		for _, g := range managedGroups {
			selections = append(selections, NewAPISyncSelection{
				UpstreamGroup: g,
				BindMode:      BindNone, // Preserve existing local key-group bindings.
			})
		}
		_, err := sc.svc.SyncNewAPIGroups(ctx, u.ID, NewAPISyncInput{
			SaveCredentials:     false,
			AdoptExistingTokens: u.SyncConfig.AdoptExistingTokens,
			Groups:              selections,
		})
		if err != nil {
			slog.Warn("upstreamsync auto refresh managed groups failed", "upstream_id", u.ID, "err", err)
			return
		}
		// If this upstream also carries manual keys, probe their ratios without modifying models/secrets.
		if hasManualKeys {
			cache := &newAPIProbeCache{}
			changed := false
			for idx := range u.Keys {
				mk := u.Keys[idx]
				if mk.ManagedSource != "" {
					continue
				}
				if res, pErr := sc.svc.probeAndPersistKeyRatio(ctx, u, &mk, "", cache); pErr == nil && res != nil && res.Status == StatusSynced {
					changed = true
				}
			}
			if changed {
				sc.svc.reloadRouting(ctx)
			}
		}
		return
	}

	// Path 2: Probe and sync key multipliers across all keys on this upstream.
	res, err := sc.svc.ProbeAndSyncUpstreamRatios(ctx, u.ID)
	syncCfg := u.SyncConfig
	if syncCfg.IntervalMinutes <= 0 {
		syncCfg.IntervalMinutes = 60
	}
	syncCfg.LastSyncedAt = &now
	if err != nil {
		syncCfg.LastSyncStatus = "error"
		syncCfg.LastSyncMessage = domain.TruncateRunes(err.Error(), 200)
		slog.Warn("upstreamsync auto probe ratios failed", "upstream_id", u.ID, "err", err)
	} else {
		syncCfg.LastSyncStatus = "ok"
		syncCfg.LastSyncMessage = fmt.Sprintf("自动探测倍率完成：已更新 %d / 共 %d 把密钥", res.SyncedCount, res.TotalKeys)
	}
	_, _ = sc.svc.store.UpdateUpstreamMgmtAuthAndSync(ctx, u.ID, "", "", &syncCfg)
	if res != nil && res.SyncedCount > 0 {
		sc.svc.reloadRouting(ctx)
	}
}

package upstreamsync

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/notify"

	"github.com/tidwall/gjson"
)

const (
	// DefaultBalanceConcurrency caps concurrent upstream balance checks.
	DefaultBalanceConcurrency = 4
	// DefaultBalancePacing enforces a minimum interval between check dispatches.
	DefaultBalancePacing = 200 * time.Millisecond
	// DefaultBalanceKeyTimeout bounds a single key balance probe.
	DefaultBalanceKeyTimeout = 15 * time.Second

	newAPIUnlimitedSentinel = 100000000.0
)

// WithEventSink attaches a callback to record balance SystemEvents into control-plane telemetry.
func WithEventSink(fn func(domain.SystemEvent)) Option {
	return func(s *Service) {
		s.eventSink = fn
	}
}

// WithBalanceAlertSink attaches a dispatcher for balance threshold/error/recovery alerts.
func WithBalanceAlertSink(fn func(context.Context, []notify.BalanceAlertEvent)) Option {
	return func(s *Service) {
		s.balanceAlertSink = fn
	}
}

// WithBalancePacing overrides the dispatch pacing delay between balance probes (intended for tests).
func WithBalancePacing(d time.Duration) Option {
	return func(s *Service) {
		if d < 0 {
			d = 0
		}
		s.balancePacing = d
	}
}

// KeyBalanceCheckResult reports the balance check outcome for a single upstream key.
type KeyBalanceCheckResult struct {
	KeyID        string                  `json:"keyId"`
	KeyName      string                  `json:"keyName"`
	Snapshot     *domain.BalanceSnapshot `json:"snapshot,omitempty"`
	AutoDisabled bool                    `json:"autoDisabled"`
}

// UpstreamBalanceCheckResult reports the aggregated upstream and per-key balance outcomes.
type UpstreamBalanceCheckResult struct {
	UpstreamID   string                  `json:"upstreamId"`
	UpstreamName string                  `json:"upstreamName"`
	Snapshot     *domain.BalanceSnapshot `json:"snapshot,omitempty"`
	Keys         []KeyBalanceCheckResult `json:"keys"`
}

// AllBalancesCheckResult summarizes a multi-upstream balance sweep.
type AllBalancesCheckResult struct {
	CheckedUpstreams int                          `json:"checkedUpstreams"`
	CheckedKeys      int                          `json:"checkedKeys"`
	Errors           int                          `json:"errors"`
	Results          []UpstreamBalanceCheckResult `json:"results"`
}

type balanceFlightCall struct {
	done chan struct{}
	val  any
	err  error
}

func runBalanceSingleflight[T any](ctx context.Context, s *Service, flightKey string, fn func() (T, error)) (T, error) {
	var zero T
	s.balanceMu.Lock()
	if s.balanceInflight == nil {
		s.balanceInflight = make(map[string]*balanceFlightCall)
	}
	if existing, ok := s.balanceInflight[flightKey]; ok {
		s.balanceMu.Unlock()
		select {
		case <-existing.done:
			if existing.err != nil {
				return zero, existing.err
			}
			if typed, ok := existing.val.(T); ok {
				return typed, nil
			}
			return zero, fmt.Errorf("unexpected singleflight result type for %s", flightKey)
		case <-ctx.Done():
			return zero, ctx.Err()
		}
	}
	call := &balanceFlightCall{done: make(chan struct{})}
	s.balanceInflight[flightKey] = call
	s.balanceMu.Unlock()

	val, err := fn()

	s.balanceMu.Lock()
	call.val = val
	call.err = err
	close(call.done)
	delete(s.balanceInflight, flightKey)
	s.balanceMu.Unlock()

	return val, err
}

type newAPIBalanceCache struct {
	mu             sync.Mutex
	statusLoaded   bool
	quotaPerUnit   float64
	currency       string
	userSelfLoaded bool
	userSelf       *newAPIUserSelfInfo
	userSelfErr    error
	tokensLoaded   bool
	tokens         []newAPITokenItem
	tokensErr      error
}

func (c *newAPIBalanceCache) getStatus(ctx context.Context, s *Service, u *domain.Upstream) (float64, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.statusLoaded {
		c.quotaPerUnit, c.currency = s.fetchNewAPIQuotaPerUnit(ctx, u.BaseURL, u.ProxyURL, u.ExtraHeaders)
		c.statusLoaded = true
	}
	return c.quotaPerUnit, c.currency
}

func (c *newAPIBalanceCache) getUserSelf(ctx context.Context, s *Service, u *domain.Upstream) (*newAPIUserSelfInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.userSelfLoaded {
		c.userSelf, c.userSelfErr = s.fetchNewAPIUserSelfInfo(ctx, u.BaseURL, u.ProxyURL, u.MgmtTokenPlain, u.MgmtUserID, u.ExtraHeaders)
		c.userSelfLoaded = true
	}
	return c.userSelf, c.userSelfErr
}

func (c *newAPIBalanceCache) getTokens(ctx context.Context, s *Service, u *domain.Upstream) ([]newAPITokenItem, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.tokensLoaded {
		c.tokens, c.tokensErr = s.fetchNewAPITokens(ctx, u.BaseURL, u.ProxyURL, u.MgmtTokenPlain, u.MgmtUserID, u.ExtraHeaders)
		c.tokensLoaded = true
	}
	return c.tokens, c.tokensErr
}

// CheckKeyBalance checks balance for a single upstream key, updates both key and parent upstream snapshots,
// and dispatches any alert notifications.
func (s *Service) CheckKeyBalance(ctx context.Context, keyID string) (*KeyBalanceCheckResult, error) {
	if s == nil || s.store == nil {
		return nil, fmt.Errorf("%w: store is not configured", ErrInvalidInput)
	}
	cleanKeyID := strings.TrimSpace(keyID)
	if cleanKeyID == "" {
		return nil, fmt.Errorf("%w: keyId is required", ErrInvalidInput)
	}
	return runBalanceSingleflight(ctx, s, "key:"+cleanKeyID, func() (*KeyBalanceCheckResult, error) {
		key, err := s.store.GetUpstreamKey(ctx, cleanKeyID)
		if err != nil {
			return nil, ErrNotFound
		}
		upstream, err := s.store.GetUpstream(ctx, key.UpstreamID)
		if err != nil {
			return nil, ErrNotFound
		}
		cache := &newAPIBalanceCache{}
		var alerts []notify.BalanceAlertEvent
		res, reloadNeeded := s.probeAndPersistSingleKeyBalance(ctx, upstream, key, cache, &alerts)

		// Refresh parent upstream aggregated snapshot from all persisted key snapshots.
		if refreshed, gErr := s.store.GetUpstream(ctx, upstream.ID); gErr == nil && refreshed != nil {
			agg := aggregateUpstreamBalance(refreshed.BalanceSnapshot, refreshed.Keys, effectiveLowThreshold(refreshed), s.now())
			if agg != nil {
				_ = s.store.UpdateUpstreamBalanceSnapshot(ctx, upstream.ID, agg)
			}
		}

		if reloadNeeded {
			s.reloadRouting(ctx)
		}
		s.dispatchBalanceAlerts(ctx, alerts)
		return res, nil
	})
}

// CheckUpstreamBalance checks balances for all keys under an upstream and persists the aggregated snapshot.
func (s *Service) CheckUpstreamBalance(ctx context.Context, upstreamID string) (*UpstreamBalanceCheckResult, error) {
	if s == nil || s.store == nil {
		return nil, fmt.Errorf("%w: store is not configured", ErrInvalidInput)
	}
	cleanID := strings.TrimSpace(upstreamID)
	if cleanID == "" {
		return nil, fmt.Errorf("%w: upstreamId is required", ErrInvalidInput)
	}
	return runBalanceSingleflight(ctx, s, "upstream:"+cleanID, func() (*UpstreamBalanceCheckResult, error) {
		upstream, err := s.store.GetUpstream(ctx, cleanID)
		if err != nil {
			return nil, ErrNotFound
		}
		res, alerts, reloadNeeded := s.checkUpstreamBalanceInternal(ctx, upstream)
		if reloadNeeded {
			s.reloadRouting(ctx)
		}
		s.dispatchBalanceAlerts(ctx, alerts)
		return res, nil
	})
}

// CheckAllUpstreamsBalance sweeps all enabled upstreams concurrently (max 4, >= 200ms pacing)
// and aggregates all alert transitions into one dispatcher call.
func (s *Service) CheckAllUpstreamsBalance(ctx context.Context) (*AllBalancesCheckResult, error) {
	if s == nil || s.store == nil {
		return nil, fmt.Errorf("%w: store is not configured", ErrInvalidInput)
	}
	return runBalanceSingleflight(ctx, s, "all", func() (*AllBalancesCheckResult, error) {
		upstreams, err := s.store.ListUpstreams(ctx)
		if err != nil {
			return nil, err
		}
		var targets []*domain.Upstream
		for i := range upstreams {
			if upstreams[i].Enabled {
				u := upstreams[i]
				targets = append(targets, &u)
			}
		}
		return s.runUpstreamsBalanceSweep(ctx, targets), nil
	})
}

// CheckUpstreamsBalanceBatch runs bounded parallel balance checks across the given upstream IDs
// so scheduled due checks batch their SCMax alert dispatch into a single digest.
func (s *Service) CheckUpstreamsBalanceBatch(ctx context.Context, upstreamIDs []string) (*AllBalancesCheckResult, error) {
	if s == nil || s.store == nil {
		return nil, fmt.Errorf("%w: store is not configured", ErrInvalidInput)
	}
	if len(upstreamIDs) == 0 {
		return &AllBalancesCheckResult{Results: []UpstreamBalanceCheckResult{}}, nil
	}
	upstreams, err := s.store.ListUpstreams(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*domain.Upstream, len(upstreams))
	for i := range upstreams {
		u := upstreams[i]
		byID[u.ID] = &u
	}
	var targets []*domain.Upstream
	for _, id := range upstreamIDs {
		if u, ok := byID[id]; ok && u.Enabled {
			targets = append(targets, u)
		}
	}
	return s.runUpstreamsBalanceSweep(ctx, targets), nil
}

func (s *Service) runUpstreamsBalanceSweep(ctx context.Context, targets []*domain.Upstream) *AllBalancesCheckResult {
	out := &AllBalancesCheckResult{
		Results: make([]UpstreamBalanceCheckResult, len(targets)),
	}
	if len(targets) == 0 {
		return out
	}

	var (
		mu           sync.Mutex
		allAlerts    []notify.BalanceAlertEvent
		reloadNeeded bool
		sem          = make(chan struct{}, DefaultBalanceConcurrency)
		wg           sync.WaitGroup
	)

	pacing := s.balancePacing
	for idx, u := range targets {
		if idx > 0 && pacing > 0 {
			timer := time.NewTimer(pacing)
			select {
			case <-ctx.Done():
				timer.Stop()
				goto WAIT_AND_FINISH
			case <-timer.C:
			}
		}
		if ctx.Err() != nil {
			break
		}

		wg.Add(1)
		sem <- struct{}{}
		go func(slot int, upstream *domain.Upstream) {
			defer wg.Done()
			defer func() { <-sem }()

			res, alerts, needReload := s.checkUpstreamBalanceInternal(ctx, upstream)
			mu.Lock()
			if res != nil {
				out.Results[slot] = *res
				out.CheckedUpstreams++
				out.CheckedKeys += len(res.Keys)
				for _, kr := range res.Keys {
					if kr.Snapshot != nil && kr.Snapshot.Status == domain.BalanceStatusError {
						out.Errors++
					}
				}
			}
			allAlerts = append(allAlerts, alerts...)
			if needReload {
				reloadNeeded = true
			}
			mu.Unlock()
		}(idx, u)
	}

WAIT_AND_FINISH:
	wg.Wait()

	// Compact any unvisited slots when canceled mid-loop.
	compact := make([]UpstreamBalanceCheckResult, 0, len(targets))
	for _, r := range out.Results {
		if r.UpstreamID != "" {
			compact = append(compact, r)
		}
	}
	out.Results = compact

	if reloadNeeded {
		s.reloadRouting(ctx)
	}
	s.dispatchBalanceAlerts(ctx, allAlerts)
	return out
}

func (s *Service) checkUpstreamBalanceInternal(ctx context.Context, upstream *domain.Upstream) (*UpstreamBalanceCheckResult, []notify.BalanceAlertEvent, bool) {
	cache := &newAPIBalanceCache{}
	var (
		alerts       []notify.BalanceAlertEvent
		reloadNeeded bool
		keyResults   = make([]KeyBalanceCheckResult, 0, len(upstream.Keys))
		updatedKeys  = make([]domain.UpstreamKey, len(upstream.Keys))
	)
	copy(updatedKeys, upstream.Keys)

	pacing := s.balancePacing
	for i := range upstream.Keys {
		if i > 0 && pacing > 0 {
			t := time.NewTimer(pacing)
			select {
			case <-ctx.Done():
				t.Stop()
				goto AGGREGATE
			case <-t.C:
			}
		}
		k := upstream.Keys[i]
		res, disabled := s.probeAndPersistSingleKeyBalance(ctx, upstream, &k, cache, &alerts)
		if disabled {
			reloadNeeded = true
			updatedKeys[i].Enabled = false
		}
		if res != nil {
			updatedKeys[i].BalanceSnapshot = res.Snapshot
			keyResults = append(keyResults, *res)
		}
	}

AGGREGATE:
	agg := aggregateUpstreamBalance(upstream.BalanceSnapshot, updatedKeys, effectiveLowThreshold(upstream), s.now())
	if agg != nil {
		if err := s.store.UpdateUpstreamBalanceSnapshot(ctx, upstream.ID, agg); err != nil {
			slog.Warn("upstreamsync persist upstream balance snapshot failed", "upstream_id", upstream.ID, "err", err)
		}
	}
	return &UpstreamBalanceCheckResult{
		UpstreamID:   upstream.ID,
		UpstreamName: upstream.Name,
		Snapshot:     agg,
		Keys:         keyResults,
	}, alerts, reloadNeeded
}

func (s *Service) probeAndPersistSingleKeyBalance(
	ctx context.Context,
	upstream *domain.Upstream,
	key *domain.UpstreamKey,
	cache *newAPIBalanceCache,
	alerts *[]notify.BalanceAlertEvent,
) (*KeyBalanceCheckResult, bool) {
	// Ensure plaintext secret is hydrated if store stub omitted it.
	if key.SecretPlain == "" && s.routing != nil {
		if _, rk, ok := s.routing.FindUpstreamKey(key.ID); ok && rk != nil && rk.SecretPlain != "" {
			cp := *key
			cp.SecretPlain = rk.SecretPlain
			key = &cp
		}
	}

	prevSnap := key.BalanceSnapshot
	var prevStatus domain.BalanceStatus
	if prevSnap != nil {
		prevStatus = prevSnap.Status
	}

	lowThreshold := effectiveLowThreshold(upstream)
	probeCtx, cancel := context.WithTimeout(ctx, DefaultBalanceKeyTimeout)
	fresh := s.probeKeyBalance(probeCtx, upstream, key, cache, lowThreshold)
	cancel()

	finalSnap := mergeBalanceOnError(prevSnap, fresh)
	if err := s.store.UpdateUpstreamKeyBalanceSnapshot(ctx, key.ID, finalSnap); err != nil {
		slog.Warn("upstreamsync persist key balance snapshot failed", "key_id", key.ID, "err", err)
	}

	didAutoDisable := false
	keyStillEnabled := key.Enabled
	if upstream.BalanceConfig.AutoDisableOnEmpty &&
		finalSnap != nil &&
		finalSnap.Status == domain.BalanceStatusEmpty &&
		!finalSnap.Unlimited &&
		finalSnap.Amount != nil &&
		*finalSnap.Amount <= 0 &&
		key.Enabled {
		if err := s.store.SetUpstreamKeyEnabled(ctx, key.ID, false); err == nil {
			didAutoDisable = true
			keyStillEnabled = false
			s.emitBalanceEvent("warn", fmt.Sprintf("上游「%s」密钥「%s」余额耗尽，已自动禁用", upstream.Name, key.Name), formatSnapshotBrief(finalSnap))
		} else {
			slog.Warn("upstreamsync auto-disable empty key failed", "key_id", key.ID, "err", err)
		}
	}

	if finalSnap != nil {
		s.recordTransitionSystemEvent(upstream, key, prevStatus, finalSnap, didAutoDisable)
		if alerts != nil && shouldQueueBalanceAlert(prevStatus, finalSnap.Status) {
			checkedAt := s.now()
			if finalSnap.CheckedAt != nil {
				checkedAt = *finalSnap.CheckedAt
			}
			*alerts = append(*alerts, notify.BalanceAlertEvent{
				UpstreamID:      upstream.ID,
				UpstreamName:    upstream.Name,
				KeyID:           key.ID,
				KeyName:         key.Name,
				PreviousStatus:  prevStatus,
				CurrentStatus:   finalSnap.Status,
				Amount:          finalSnap.Amount,
				Currency:        finalSnap.Currency,
				Unlimited:       finalSnap.Unlimited,
				LowThreshold:    lowThreshold,
				AutoDisabled:    didAutoDisable,
				KeyStillEnabled: keyStillEnabled,
				Error:           finalSnap.Error,
				CheckedAt:       checkedAt,
			})
		}
	}

	return &KeyBalanceCheckResult{
		KeyID:        key.ID,
		KeyName:      key.Name,
		Snapshot:     finalSnap,
		AutoDisabled: didAutoDisable,
	}, didAutoDisable
}

func shouldQueueBalanceAlert(prev, curr domain.BalanceStatus) bool {
	switch curr {
	case domain.BalanceStatusLow, domain.BalanceStatusEmpty, domain.BalanceStatusError:
		return true
	case domain.BalanceStatusOK, domain.BalanceStatusUnlimited:
		return prev == domain.BalanceStatusLow || prev == domain.BalanceStatusEmpty || prev == domain.BalanceStatusError
	default:
		return false
	}
}

func (s *Service) recordTransitionSystemEvent(upstream *domain.Upstream, key *domain.UpstreamKey, prev domain.BalanceStatus, snap *domain.BalanceSnapshot, autoDisabled bool) {
	if s.eventSink == nil || autoDisabled {
		return
	}
	if prev == snap.Status && snap.Status != domain.BalanceStatusEmpty {
		return
	}
	switch snap.Status {
	case domain.BalanceStatusEmpty:
		s.emitBalanceEvent("error", fmt.Sprintf("上游「%s」密钥「%s」余额已耗尽", upstream.Name, key.Name), formatSnapshotBrief(snap))
	case domain.BalanceStatusLow:
		s.emitBalanceEvent("warn", fmt.Sprintf("上游「%s」密钥「%s」余额不足", upstream.Name, key.Name), formatSnapshotBrief(snap))
	case domain.BalanceStatusError:
		s.emitBalanceEvent("warn", fmt.Sprintf("上游「%s」密钥「%s」余额查询失败", upstream.Name, key.Name), snap.Error)
	case domain.BalanceStatusOK, domain.BalanceStatusUnlimited:
		if prev == domain.BalanceStatusLow || prev == domain.BalanceStatusEmpty || prev == domain.BalanceStatusError {
			s.emitBalanceEvent("info", fmt.Sprintf("上游「%s」密钥「%s」余额已恢复正常", upstream.Name, key.Name), formatSnapshotBrief(snap))
		}
	}
}

func (s *Service) emitBalanceEvent(level, msg, detail string) {
	if s.eventSink == nil {
		return
	}
	s.eventSink(domain.SystemEvent{
		ID:        domain.NewID("ev"),
		Timestamp: s.now(),
		Level:     level,
		Category:  "sync",
		Source:    "balance",
		Message:   msg,
		Detail:    detail,
	})
}

func (s *Service) dispatchBalanceAlerts(ctx context.Context, alerts []notify.BalanceAlertEvent) {
	if s.balanceAlertSink == nil || len(alerts) == 0 {
		return
	}
	s.balanceAlertSink(ctx, alerts)
}

func effectiveLowThreshold(upstream *domain.Upstream) float64 {
	if upstream != nil && upstream.BalanceConfig.LowThreshold > 0 {
		return upstream.BalanceConfig.LowThreshold
	}
	return domain.DefaultUpstreamBalanceConfig().LowThreshold
}

func classifyAmountStatus(amount, lowThreshold float64) domain.BalanceStatus {
	if amount <= 0 {
		return domain.BalanceStatusEmpty
	}
	if lowThreshold > 0 && amount <= lowThreshold {
		return domain.BalanceStatusLow
	}
	return domain.BalanceStatusOK
}

// mergeBalanceOnError preserves previously known successful balance figures on transient errors.
func mergeBalanceOnError(prev, fresh *domain.BalanceSnapshot) *domain.BalanceSnapshot {
	if fresh == nil {
		return prev
	}
	if fresh.Status != domain.BalanceStatusError || prev == nil {
		return fresh
	}
	if prev.LastSuccessAt == nil && prev.Amount == nil && !prev.Unlimited {
		return fresh
	}
	merged := *fresh
	merged.Amount = prev.Amount
	merged.Currency = prev.Currency
	merged.Unlimited = prev.Unlimited
	merged.Used = prev.Used
	merged.PlanName = prev.PlanName
	merged.Windows = prev.Windows
	merged.LastSuccessAt = prev.LastSuccessAt
	if prev.Scope != "" {
		merged.Scope = prev.Scope
	}
	if merged.Source == "" {
		merged.Source = prev.Source
	}
	if merged.Note == "" {
		merged.Note = prev.Note
	}
	return &merged
}

func (s *Service) probeKeyBalance(
	ctx context.Context,
	upstream *domain.Upstream,
	key *domain.UpstreamKey,
	cache *newAPIBalanceCache,
	lowThreshold float64,
) *domain.BalanceSnapshot {
	now := s.now()

	// Priority 0: Explicit Tier 3 custom balance endpoint takes precedence even on unsupported hosts.
	if upstream.BalanceConfig.Custom != nil && upstream.BalanceConfig.Custom.Enabled {
		if snap := s.probeCustomBalance(ctx, upstream, key.SecretPlain, upstream.BalanceConfig.Custom, lowThreshold); snap != nil {
			return snap
		}
	}

	uType := upstream.UpstreamType
	if uType == "" {
		uType = domain.UpstreamTypeAuto
	}

	switch uType {
	case domain.UpstreamTypeCCHP:
		if snap, matched := s.probeCCHPBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "cchp",
			Note:      "未检测到 CCHP /v1/cchp/account 接口",
			CheckedAt: &now,
		}

	case domain.UpstreamTypeCCH:
		if snap, matched := s.probeCCHBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "cch",
			Note:      "未检测到 CCH 余额接口",
			CheckedAt: &now,
		}

	case domain.UpstreamTypeSub2API:
		if snap, matched := s.probeSub2APIBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "sub2api",
			Note:      "未检测到 Sub2API /v1/usage 余额接口",
			CheckedAt: &now,
		}

	case domain.UpstreamTypeNewAPI:
		if snap, matched := s.probeNewAPIBalance(ctx, upstream, key, cache, lowThreshold); matched {
			return snap
		}
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "new_api",
			Note:      "New-API 站点未开放令牌或账户余额查询接口",
			CheckedAt: &now,
		}

	case domain.UpstreamTypeLiteLLM:
		if snap, matched := s.probeLiteLLMBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "litellm",
			Note:      "LiteLLM 未返回 /key/info 或 /user/info 预算字段",
			CheckedAt: &now,
		}

	case domain.UpstreamTypeCRS:
		if snap, matched := s.probeCRSBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "crs",
			Note:      "CRS 未返回 /apiStats/api/user-stats 配额字段",
			CheckedAt: &now,
		}

	case domain.UpstreamTypeStandard:
		if snap, matched := s.probeKnownVendorBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		if knownUnsupportedBalanceHost(upstream.BaseURL) {
			return &domain.BalanceSnapshot{
				Status:    domain.BalanceStatusUnsupported,
				Source:    "standard",
				Note:      "官方接口不开放 API Key 余额查询",
				CheckedAt: &now,
			}
		}
		if snap := s.probeCreditGrantsBalance(ctx, upstream, key.SecretPlain, "credit_grants", lowThreshold); snap != nil && snap.Status != domain.BalanceStatusError {
			return snap
		}
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "standard",
			Note:      "标准站点未开放公开余额查询接口，可按需配置自定义 HTTP 适配",
			CheckedAt: &now,
		}

	default: // UpstreamTypeAuto
		if snap, matched := s.probeKnownVendorBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		if knownUnsupportedBalanceHost(upstream.BaseURL) {
			return &domain.BalanceSnapshot{
				Status:    domain.BalanceStatusUnsupported,
				Source:    "standard",
				Note:      "官方接口不开放 API Key 余额查询",
				CheckedAt: &now,
			}
		}
		if snap, matched := s.probeCCHPBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		if snap, matched := s.probeSub2APIBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		if snap, matched := s.probeNewAPIBalance(ctx, upstream, key, cache, lowThreshold); matched {
			return snap
		}
		if snap, matched := s.probeCCHBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		if snap, matched := s.probeLiteLLMBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		if snap, matched := s.probeCRSBalance(ctx, upstream, key, lowThreshold); matched {
			return snap
		}
		if snap := s.probeCreditGrantsBalance(ctx, upstream, key.SecretPlain, "credit_grants", lowThreshold); snap != nil && snap.Status != domain.BalanceStatusError {
			return snap
		}
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    "auto",
			Note:      "未检测到已知余额接口，可在渠道编辑中手动指定上游类型或配置自定义 HTTP 查询",
			CheckedAt: &now,
		}
	}
}

func (s *Service) probeCCHPBalance(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, lowThreshold float64) (*domain.BalanceSnapshot, bool) {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	if root == "" {
		return nil, false
	}
	hdr := buildKeyProbeHeaders(upstream, key.SecretPlain)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/v1/cchp/account", upstream.ProxyURL, hdr, nil)
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		if upstream.UpstreamType == domain.UpstreamTypeCCHP {
			return s.vendorErrSnap("cchp", "account", key.SecretPlain, code, body, err), true
		}
		return nil, false
	}
	p := gjson.ParseBytes(body)
	if p.Get("object").String() != "cchp.account" && !p.Get("balance").IsObject() {
		return nil, false
	}

	bal := p.Get("balance")
	currency := strings.ToUpper(strings.TrimSpace(bal.Get("currency").String()))
	if currency == "" {
		currency = strings.ToUpper(strings.TrimSpace(p.Get("currency").String()))
	}
	if currency == "" {
		currency = "USD"
	}
	unlimited := bal.Get("unlimited").Bool()
	avail := parseOptionalFloat(bal.Get("spendable"))
	if avail == nil {
		avail = parseOptionalFloat(bal.Get("available"))
	}
	used := parseOptionalFloat(bal.Get("used"))

	var windows []domain.BalanceWindow
	var tightestLim *float64
	tightestScope := "account"
	parseLimitArr := func(path, scope, prefix string) {
		arr := p.Get(path)
		if !arr.IsArray() {
			return
		}
		arr.ForEach(func(_, item gjson.Result) bool {
			lim := parseOptionalFloat(item.Get("limit"))
			if lim == nil || *lim <= 0 {
				return true
			}
			uVal := 0.0
			if u := parseOptionalFloat(item.Get("used")); u != nil {
				uVal = *u
			}
			rem := *lim - uVal
			if r := parseOptionalFloat(item.Get("remaining")); r != nil {
				rem = *r
			}
			name := strings.TrimSpace(item.Get("window").String())
			if name == "" {
				name = strings.TrimSpace(item.Get("name").String())
			}
			if prefix != "" && name != "" {
				name = prefix + ":" + name
			}
			windows = append(windows, domain.BalanceWindow{
				Name:      name,
				Used:      uVal,
				Limit:     *lim,
				Remaining: rem,
				Unit:      currency,
			})
			if tightestLim == nil || rem < *tightestLim {
				rc := rem
				tightestLim = &rc
				tightestScope = scope
			}
			return true
		})
	}
	parseLimitArr("limits.key", "key", "key")
	parseLimitArr("limits.user", "account", "user")

	var notes []string
	if pkg := parseOptionalFloat(bal.Get("packages")); pkg != nil && *pkg > 0 {
		notes = append(notes, fmt.Sprintf("套餐 %.2f", *pkg))
	}
	if w := parseOptionalFloat(bal.Get("wallet")); w != nil && *w > 0 {
		notes = append(notes, fmt.Sprintf("钱包 %.2f", *w))
	}

	effectiveAvail := avail
	effectiveScope := "account"
	if tightestLim != nil {
		if effectiveAvail == nil || *tightestLim < *effectiveAvail {
			effectiveAvail = tightestLim
			effectiveScope = tightestScope
		}
	}

	snap := &domain.BalanceSnapshot{
		Source:        "cchp",
		Scope:         effectiveScope,
		Currency:      currency,
		Used:          used,
		Windows:       windows,
		Note:          strings.Join(notes, " · "),
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
	if unlimited && tightestLim == nil {
		snap.Unlimited = true
		snap.Status = domain.BalanceStatusUnlimited
	} else if effectiveAvail != nil {
		amt := *effectiveAvail
		snap.Amount = &amt
		snap.Status = classifyAmountStatus(amt, lowThreshold)
	} else {
		snap.Status = domain.BalanceStatusError
		snap.Error = "CCHP 响应缺少 balance 数值"
		snap.LastSuccessAt = nil
	}
	return snap, true
}

func (s *Service) probeSub2APIBalance(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, lowThreshold float64) (*domain.BalanceSnapshot, bool) {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	if root == "" {
		return nil, false
	}
	hdr := buildKeyProbeHeaders(upstream, key.SecretPlain)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/v1/usage", upstream.ProxyURL, hdr, nil)
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		bodyLower := strings.ToLower(string(body))
		isSub2APIErr := strings.Contains(bodyLower, "usage_temporarily_disabled") || strings.Contains(bodyLower, "key_inactive")
		if upstream.UpstreamType == domain.UpstreamTypeSub2API || isSub2APIErr {
			return s.vendorErrSnap("sub2api", "account", key.SecretPlain, code, body, err), true
		}
		return nil, false
	}
	p := gjson.ParseBytes(body)
	bal := parseOptionalFloat(p.Get("balance"))
	if bal == nil {
		bal = parseOptionalFloat(p.Get("remaining"))
	}
	if bal == nil {
		bal = parseOptionalFloat(p.Get("data.balance"))
	}
	if bal == nil {
		if p.Get("unlimited").Bool() {
			return &domain.BalanceSnapshot{
				Status:        domain.BalanceStatusUnlimited,
				Source:        "sub2api",
				Scope:         "account",
				Unlimited:     true,
				Currency:      "USD",
				CheckedAt:     &now,
				LastSuccessAt: &now,
			}, true
		}
		return nil, false
	}
	currency := strings.ToUpper(strings.TrimSpace(p.Get("unit").String()))
	if currency == "" {
		currency = strings.ToUpper(strings.TrimSpace(p.Get("currency").String()))
	}
	if currency == "" {
		currency = "USD"
	}
	amt := *bal
	snap := &domain.BalanceSnapshot{
		Status:        classifyAmountStatus(amt, lowThreshold),
		Source:        "sub2api",
		Scope:         "account",
		Amount:        &amt,
		Currency:      currency,
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}
	if p.Get("isValid").Exists() && !p.Get("isValid").Bool() {
		snap.Note = "Sub2API 标记该密钥无效 (isValid=false)"
		if amt > 0 {
			snap.Status = domain.BalanceStatusError
			snap.Error = snap.Note
		} else {
			snap.Status = domain.BalanceStatusEmpty
		}
	}
	return snap, true
}

func (s *Service) probeNewAPIBalance(
	ctx context.Context,
	upstream *domain.Upstream,
	key *domain.UpstreamKey,
	cache *newAPIBalanceCache,
	lowThreshold float64,
) (*domain.BalanceSnapshot, bool) {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	if root == "" {
		return nil, false
	}

	qpu, currency := cache.getStatus(ctx, s, upstream)
	if qpu <= 0 {
		qpu = 500000
	}
	if currency == "" {
		currency = "USD"
	}

	var lastErrSnap *domain.BalanceSnapshot

	// Path A: Management token (/api/user/self + /api/token/)
	if strings.TrimSpace(upstream.MgmtTokenPlain) != "" {
		userSelf, uErr := cache.getUserSelf(ctx, s, upstream)
		if uErr == nil && userSelf != nil {
			userAvail := float64(userSelf.Quota) / qpu
			userUsed := float64(userSelf.UsedQuota) / qpu

			tokens, tErr := cache.getTokens(ctx, s, upstream)
			if tErr == nil {
				if tok := findMatchingNewAPIToken(key, tokens); tok != nil {
					var notes []string
					if exp := formatUnixDateNote(tok.ExpiredTime); exp != "" {
						notes = append(notes, "到期 "+exp)
					}
					if tok.Status != 1 {
						amt := userAvail
						if !tok.UnlimitedQuota {
							amt = math.Min(float64(tok.RemainQuota)/qpu, userAvail)
						}
						return &domain.BalanceSnapshot{
							Status:        domain.BalanceStatusError,
							Source:        "new_api",
							Scope:         "key",
							Amount:        &amt,
							Currency:      currency,
							Error:         "New-API 令牌已被上游禁用",
							Note:          strings.Join(notes, " · "),
							CheckedAt:     &now,
							LastSuccessAt: &now,
						}, true
					}
					if !tok.UnlimitedQuota {
						keyAvail := float64(tok.RemainQuota) / qpu
						keyUsed := float64(tok.UsedQuota) / qpu
						effAvail := math.Min(keyAvail, userAvail)
						scope := "key"
						effUsed := keyUsed
						if userAvail < keyAvail {
							scope = "account"
							effUsed = userUsed
							notes = append(notes, fmt.Sprintf("令牌余额 %.2f · 受账户余额限制", keyAvail))
						}
						return &domain.BalanceSnapshot{
							Status:   classifyAmountStatus(effAvail, lowThreshold),
							Source:   "new_api",
							Scope:    scope,
							Amount:   &effAvail,
							Used:     &effUsed,
							Currency: currency,
							Windows: []domain.BalanceWindow{
								{Name: "token", Used: keyUsed, Limit: keyAvail + keyUsed, Remaining: keyAvail, Unit: currency},
								{Name: "account", Used: userUsed, Limit: userAvail + userUsed, Remaining: userAvail, Unit: currency},
							},
							Note:          strings.Join(notes, " · "),
							CheckedAt:     &now,
							LastSuccessAt: &now,
						}, true
					}
					// Token is unlimited -> constrained by account wallet.
					notes = append(notes, "令牌不限额 · 按账户余额")
					return &domain.BalanceSnapshot{
						Status:        classifyAmountStatus(userAvail, lowThreshold),
						Source:        "new_api",
						Scope:         "account",
						Amount:        &userAvail,
						Used:          &userUsed,
						Currency:      currency,
						Note:          strings.Join(notes, " · "),
						CheckedAt:     &now,
						LastSuccessAt: &now,
					}, true
				}
			}

			return &domain.BalanceSnapshot{
				Status:        classifyAmountStatus(userAvail, lowThreshold),
				Source:        "new_api",
				Scope:         "account",
				Amount:        &userAvail,
				Used:          &userUsed,
				Currency:      currency,
				Note:          "New-API 账户总余额",
				CheckedAt:     &now,
				LastSuccessAt: &now,
			}, true
		}
		if uErr != nil && upstream.UpstreamType == domain.UpstreamTypeNewAPI {
			lastErrSnap = &domain.BalanceSnapshot{
				Status:    domain.BalanceStatusError,
				Source:    "new_api",
				Scope:     "account",
				Error:     domain.TruncateRunes(uErr.Error(), 220),
				CheckedAt: &now,
			}
		}
	}

	// Path B: Read-only token endpoint (/api/usage/token/) with sk-.
	hdr := buildKeyProbeHeaders(upstream, key.SecretPlain)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/api/usage/token/", upstream.ProxyURL, hdr, nil)
	if err == nil && code == http.StatusOK && gjson.ValidBytes(body) {
		parsed := gjson.ParseBytes(body)
		data := parsed.Get("data")
		if data.IsObject() && (parsed.Get("code").Bool() || data.Get("unlimited_quota").Exists() || data.Get("total_available").Exists()) {
			unlimited := data.Get("unlimited_quota").Bool()
			var notes []string
			if exp := formatUnixDateNote(data.Get("expires_at").Int()); exp != "" {
				notes = append(notes, "到期 "+exp)
			}

			var usedPtr *float64
			if uRaw := parseOptionalFloat(data.Get("total_used")); uRaw != nil && *uRaw >= 0 {
				v := *uRaw / qpu
				usedPtr = &v
			}

			// Optional embedded user_quota when AllowUserQuotaQuery is enabled on upstream token.
			if uq := data.Get("user_quota"); uq.IsObject() {
				if uAvailRaw := parseOptionalFloat(uq.Get("total_available")); uAvailRaw != nil {
					userAvail := *uAvailRaw / qpu
					userUsed := parseOptionalFloatDiv(uq.Get("total_used"), qpu)
					if unlimited {
						notes = append(notes, "密钥不限额 · 受账户额度约束")
						return &domain.BalanceSnapshot{
							Status:        classifyAmountStatus(userAvail, lowThreshold),
							Source:        "new_api",
							Scope:         "account",
							Amount:        &userAvail,
							Used:          userUsed,
							Currency:      currency,
							Note:          strings.Join(notes, " · "),
							CheckedAt:     &now,
							LastSuccessAt: &now,
						}, true
					}
					keyAvail := data.Get("total_available").Float() / qpu
					eff := math.Min(keyAvail, userAvail)
					scope := "key"
					if userAvail < keyAvail {
						scope = "account"
					}
					return &domain.BalanceSnapshot{
						Status:        classifyAmountStatus(eff, lowThreshold),
						Source:        "new_api",
						Scope:         scope,
						Amount:        &eff,
						Used:          usedPtr,
						Currency:      currency,
						Note:          strings.Join(notes, " · "),
						CheckedAt:     &now,
						LastSuccessAt: &now,
					}, true
				}
			}

			// Check unlimited_quota FIRST before looking at total_available (which may be negative due to rollover bug!).
			if unlimited {
				return &domain.BalanceSnapshot{
					Status:        domain.BalanceStatusUnlimited,
					Source:        "new_api",
					Scope:         "key",
					Unlimited:     true,
					Used:          usedPtr,
					Currency:      currency,
					Note:          strings.Join(notes, " · "),
					CheckedAt:     &now,
					LastSuccessAt: &now,
				}, true
			}

			if keyRaw := parseOptionalFloat(data.Get("total_available")); keyRaw != nil {
				amt := *keyRaw / qpu
				return &domain.BalanceSnapshot{
					Status:        classifyAmountStatus(amt, lowThreshold),
					Source:        "new_api",
					Scope:         "key",
					Amount:        &amt,
					Used:          usedPtr,
					Currency:      currency,
					Note:          strings.Join(notes, " · "),
					CheckedAt:     &now,
					LastSuccessAt: &now,
				}, true
			}
		}
	} else if upstream.UpstreamType == domain.UpstreamTypeNewAPI && (err != nil || (code != http.StatusNotFound && code != http.StatusMethodNotAllowed)) {
		lastErrSnap = s.vendorErrSnap("new_api", "key", key.SecretPlain, code, body, err)
	}

	// Path C: OpenAI billing subscription + usage pair.
	subCode, subBody, subErr := s.doJSONRequest(ctx, http.MethodGet, root+"/v1/dashboard/billing/subscription", upstream.ProxyURL, hdr, nil)
	if subErr == nil && subCode == http.StatusOK && gjson.ValidBytes(subBody) {
		sub := gjson.ParseBytes(subBody)
		hardLimit := parseOptionalFloat(sub.Get("hard_limit_usd"))
		if hardLimit == nil {
			hardLimit = parseOptionalFloat(sub.Get("system_hard_limit_usd"))
		}
		if hardLimit != nil {
			endDate := now.Format("2006-01-02")
			startDate := now.AddDate(0, 0, -99).Format("2006-01-02")
			if sub.Get("has_payment_method").Bool() {
				startDate = now.Format("2006-01") + "-01"
			}
			usageURL := fmt.Sprintf("%s/v1/dashboard/billing/usage?start_date=%s&end_date=%s", root, startDate, endDate)
			var usedPtr *float64
			uCode, uBody, uErr := s.doJSONRequest(ctx, http.MethodGet, usageURL, upstream.ProxyURL, hdr, nil)
			if uErr == nil && uCode == http.StatusOK && gjson.ValidBytes(uBody) {
				if tu := parseOptionalFloat(gjson.ParseBytes(uBody).Get("total_usage")); tu != nil {
					v := *tu / 100.0
					usedPtr = &v
				}
			}

			// Guard against New-API/One-API 100,000,000 unlimited sentinel.
			if *hardLimit >= newAPIUnlimitedSentinel {
				return &domain.BalanceSnapshot{
					Status:        domain.BalanceStatusUnlimited,
					Source:        "new_api_billing",
					Scope:         "key",
					Unlimited:     true,
					Used:          usedPtr,
					Currency:      "USD",
					Note:          "不限额度密钥 (hard_limit_usd >= 1e8)",
					CheckedAt:     &now,
					LastSuccessAt: &now,
				}, true
			}

			usedVal := 0.0
			if usedPtr != nil {
				usedVal = *usedPtr
			}
			rem := *hardLimit - usedVal
			return &domain.BalanceSnapshot{
				Status:        classifyAmountStatus(rem, lowThreshold),
				Source:        "new_api_billing",
				Scope:         "key",
				Amount:        &rem,
				Used:          usedPtr,
				Currency:      "USD",
				CheckedAt:     &now,
				LastSuccessAt: &now,
			}, true
		}
	} else if upstream.UpstreamType == domain.UpstreamTypeNewAPI && lastErrSnap == nil && (subErr != nil || (subCode != http.StatusNotFound && subCode != http.StatusMethodNotAllowed)) {
		lastErrSnap = s.vendorErrSnap("new_api_billing", "key", key.SecretPlain, subCode, subBody, subErr)
	}

	// Path D: credit_grants fallback.
	if cg := s.probeCreditGrantsBalance(ctx, upstream, key.SecretPlain, "new_api_grants", lowThreshold); cg != nil && cg.Status != domain.BalanceStatusError {
		return cg, true
	}

	if upstream.UpstreamType == domain.UpstreamTypeNewAPI && lastErrSnap != nil {
		return lastErrSnap, true
	}
	return nil, false
}

func (s *Service) probeLiteLLMBalance(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, lowThreshold float64) (*domain.BalanceSnapshot, bool) {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	if root == "" {
		return nil, false
	}
	hdr := buildKeyProbeHeaders(upstream, key.SecretPlain)
	code, body, err := s.doJSONRequest(ctx, http.MethodGet, root+"/key/info", upstream.ProxyURL, hdr, nil)
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		if upstream.UpstreamType == domain.UpstreamTypeLiteLLM {
			return s.vendorErrSnap("litellm", "key", key.SecretPlain, code, body, err), true
		}
		return nil, false
	}
	p := gjson.ParseBytes(body)
	info := p.Get("info")
	if !info.IsObject() {
		info = p
	}
	if !info.Get("spend").Exists() && !info.Get("max_budget").Exists() && !p.Get("key").Exists() {
		return nil, false
	}

	spend := info.Get("spend").Float()
	maxBudget := parseOptionalFloat(info.Get("max_budget"))
	scope := "key"

	if maxBudget == nil {
		// Fall back to /user/info if key has no explicit max_budget.
		uCode, uBody, uErr := s.doJSONRequest(ctx, http.MethodGet, root+"/user/info", upstream.ProxyURL, hdr, nil)
		if uErr == nil && uCode == http.StatusOK && gjson.ValidBytes(uBody) {
			up := gjson.ParseBytes(uBody)
			uInfo := up.Get("user_info")
			if !uInfo.IsObject() {
				uInfo = up
			}
			if mb := parseOptionalFloat(uInfo.Get("max_budget")); mb != nil {
				maxBudget = mb
				spend = uInfo.Get("spend").Float()
				scope = "account"
			}
		}
	}

	if maxBudget == nil {
		return &domain.BalanceSnapshot{
			Status:        domain.BalanceStatusUnlimited,
			Source:        "litellm",
			Scope:         scope,
			Unlimited:     true,
			Used:          &spend,
			Currency:      "USD",
			CheckedAt:     &now,
			LastSuccessAt: &now,
		}, true
	}

	rem := *maxBudget - spend
	return &domain.BalanceSnapshot{
		Status:        classifyAmountStatus(rem, lowThreshold),
		Source:        "litellm",
		Scope:         scope,
		Amount:        &rem,
		Used:          &spend,
		Currency:      "USD",
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}, true
}

func (s *Service) probeCRSBalance(ctx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, lowThreshold float64) (*domain.BalanceSnapshot, bool) {
	now := s.now()
	root := normalizeSiteRoot(upstream.BaseURL)
	if root == "" {
		return nil, false
	}
	hdr := buildKeyProbeHeaders(upstream, key.SecretPlain)
	if hdr.Get("x-api-key") == "" && strings.TrimSpace(key.SecretPlain) != "" {
		hdr.Set("x-api-key", strings.TrimSpace(key.SecretPlain))
	}

	var code int
	var body []byte
	var err error
	code, body, err = s.doJSONRequest(ctx, http.MethodPost, root+"/apiStats/api/user-stats", upstream.ProxyURL, hdr, map[string]any{})
	if err != nil || code == http.StatusMethodNotAllowed || code == http.StatusNotFound {
		gCode, gBody, gErr := s.doJSONRequest(ctx, http.MethodGet, root+"/apiStats/api/user-stats", upstream.ProxyURL, hdr, nil)
		if gErr == nil && gCode == http.StatusOK {
			code, body, err = gCode, gBody, gErr
		}
	}
	if err != nil || code != http.StatusOK || !gjson.ValidBytes(body) {
		if upstream.UpstreamType == domain.UpstreamTypeCRS {
			return s.vendorErrSnap("crs", "key", key.SecretPlain, code, body, err), true
		}
		return nil, false
	}

	p := gjson.ParseBytes(body)
	limits := p.Get("data.limits")
	if !limits.IsObject() {
		limits = p.Get("limits")
	}
	if !limits.IsObject() {
		return nil, false
	}

	type crsWinSpec struct {
		name  string
		limK  string
		usedK string
	}
	specs := []crsWinSpec{
		{name: "daily", limK: "dailyCostLimit", usedK: "currentDailyCost"},
		{name: "weekly_opus", limK: "weeklyOpusCostLimit", usedK: "currentWeeklyOpusCost"},
		{name: "total", limK: "totalCostLimit", usedK: "currentTotalCost"},
	}

	var windows []domain.BalanceWindow
	var tightestRem *float64
	var tightestUsed *float64
	for _, sp := range specs {
		lim := parseOptionalFloat(limits.Get(sp.limK))
		if lim == nil || *lim <= 0 {
			continue
		}
		used := 0.0
		if u := parseOptionalFloat(limits.Get(sp.usedK)); u != nil {
			used = *u
		}
		rem := *lim - used
		windows = append(windows, domain.BalanceWindow{
			Name:      sp.name,
			Used:      used,
			Limit:     *lim,
			Remaining: rem,
			Unit:      "USD",
		})
		if tightestRem == nil || rem < *tightestRem {
			rc := rem
			uc := used
			tightestRem = &rc
			tightestUsed = &uc
		}
	}

	if tightestRem == nil {
		return &domain.BalanceSnapshot{
			Status:        domain.BalanceStatusUnlimited,
			Source:        "crs",
			Scope:         "key",
			Unlimited:     true,
			Currency:      "USD",
			CheckedAt:     &now,
			LastSuccessAt: &now,
		}, true
	}

	amt := *tightestRem
	return &domain.BalanceSnapshot{
		Status:        classifyAmountStatus(amt, lowThreshold),
		Source:        "crs",
		Scope:         "key",
		Amount:        &amt,
		Used:          tightestUsed,
		Currency:      "USD",
		Windows:       windows,
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}, true
}

func parseOptionalFloatDiv(res gjson.Result, div float64) *float64 {
	v := parseOptionalFloat(res)
	if v == nil {
		return nil
	}
	if div <= 0 {
		div = 1
	}
	out := *v / div
	return &out
}

func aggregateUpstreamBalance(prev *domain.BalanceSnapshot, keys []domain.UpstreamKey, lowThreshold float64, now time.Time) *domain.BalanceSnapshot {
	if len(keys) == 0 {
		return nil
	}
	// Prefer enabled keys with snapshots; fallback to all keys if all keys are disabled.
	var candidates []domain.UpstreamKey
	disabledCount := 0
	for _, k := range keys {
		if k.BalanceSnapshot == nil {
			continue
		}
		if k.Enabled {
			candidates = append(candidates, k)
		} else {
			disabledCount++
		}
	}
	if len(candidates) == 0 {
		for _, k := range keys {
			if k.BalanceSnapshot != nil {
				candidates = append(candidates, k)
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	// Preserve native currencies cleanly without distorting balances via FX assumptions.
	type acctBucket struct {
		minAmount float64
		used      float64
		hasUsed   bool
	}
	accountBuckets := make(map[string]map[string]*acctBucket) // currency -> source -> bucket
	keySums := make(map[string]float64)                       // currency -> sum
	usedSums := make(map[string]float64)
	sources := make(map[string]struct{})
	var unlimitedCount, errorCount, unsupportedCount int
	var firstErrMsg, firstPlan, firstScope string
	var latestSuccess *time.Time
	var repWindows []domain.BalanceWindow

	for _, k := range candidates {
		sn := k.BalanceSnapshot
		if sn == nil {
			continue
		}
		if sn.Source != "" {
			sources[sn.Source] = struct{}{}
		}
		if sn.PlanName != "" && firstPlan == "" {
			firstPlan = sn.PlanName
		}
		if sn.LastSuccessAt != nil {
			if latestSuccess == nil || sn.LastSuccessAt.After(*latestSuccess) {
				ts := *sn.LastSuccessAt
				latestSuccess = &ts
			}
		}
		if len(repWindows) == 0 && len(sn.Windows) > 0 {
			repWindows = sn.Windows
		}

		switch sn.Status {
		case domain.BalanceStatusError:
			errorCount++
			if firstErrMsg == "" && sn.Error != "" {
				firstErrMsg = sn.Error
			}
			// If error snapshot still carries a stale valid Amount/Unlimited from previous success, keep it for visibility below?
			// Actually only count stale amounts if NO fresh finite/unlimited keys exist; let's handle pure-error fallback cleanly below.
			continue
		case domain.BalanceStatusUnsupported, domain.BalanceStatusUnchecked:
			unsupportedCount++
			continue
		}

		if sn.Unlimited {
			unlimitedCount++
			continue
		}
		if sn.Amount == nil {
			continue
		}

		curr := strings.ToUpper(strings.TrimSpace(sn.Currency))
		if curr == "" {
			curr = "USD"
		}
		scope := sn.Scope
		if scope == "" {
			scope = "account"
		}
		if firstScope == "" {
			firstScope = scope
		} else if firstScope != scope {
			firstScope = "key"
		}

		if scope == "account" {
			srcKey := sn.Source
			if srcKey == "" {
				srcKey = "default"
			}
			bySrc, ok := accountBuckets[curr]
			if !ok {
				bySrc = make(map[string]*acctBucket)
				accountBuckets[curr] = bySrc
			}
			if b, exists := bySrc[srcKey]; !exists {
				nb := &acctBucket{minAmount: *sn.Amount}
				if sn.Used != nil {
					nb.used = *sn.Used
					nb.hasUsed = true
				}
				bySrc[srcKey] = nb
			} else if *sn.Amount < b.minAmount {
				b.minAmount = *sn.Amount
			}
		} else {
			keySums[curr] += *sn.Amount
			if sn.Used != nil {
				usedSums[curr] += *sn.Used
			}
		}
	}

	// Combine account-scoped representative amounts + key-scoped sums per currency.
	totalsByCurrency := make(map[string]float64)
	for curr, bySrc := range accountBuckets {
		for _, b := range bySrc {
			totalsByCurrency[curr] += b.minAmount
			if b.hasUsed {
				usedSums[curr] += b.used
			}
		}
	}
	for curr, sum := range keySums {
		totalsByCurrency[curr] += sum
	}

	sourceLabel := "mixed"
	if len(sources) == 1 {
		for sName := range sources {
			sourceLabel = sName
		}
	}

	if len(totalsByCurrency) > 0 {
		// Pick primary currency deterministically: USD > CNY > alphabetical.
		currencies := make([]string, 0, len(totalsByCurrency))
		for c := range totalsByCurrency {
			currencies = append(currencies, c)
		}
		sort.Slice(currencies, func(i, j int) bool {
			rank := func(c string) int {
				switch c {
				case "USD":
					return 0
				case "CNY":
					return 1
				default:
					return 2
				}
			}
			ri, rj := rank(currencies[i]), rank(currencies[j])
			if ri != rj {
				return ri < rj
			}
			return currencies[i] < currencies[j]
		})
		primaryCurr := currencies[0]
		primaryAmt := totalsByCurrency[primaryCurr]

		var notes []string
		if len(currencies) > 1 {
			var parts []string
			for _, c := range currencies {
				parts = append(parts, formatNativeAmount(totalsByCurrency[c], c))
			}
			notes = append(notes, strings.Join(parts, " + "))
		}
		if unlimitedCount > 0 {
			notes = append(notes, fmt.Sprintf("另含 %d 把不限额密钥", unlimitedCount))
		}
		if errorCount > 0 {
			notes = append(notes, fmt.Sprintf("%d 把查询异常", errorCount))
		}
		if disabledCount > 0 && len(candidates) < len(keys) {
			notes = append(notes, fmt.Sprintf("%d 把已禁用未计入", disabledCount))
		}

		var usedPtr *float64
		if u, ok := usedSums[primaryCurr]; ok && u > 0 {
			usedPtr = &u
		}
		return &domain.BalanceSnapshot{
			Status:        classifyAmountStatus(primaryAmt, lowThreshold),
			Source:        sourceLabel,
			Scope:         firstScope,
			Amount:        &primaryAmt,
			Currency:      primaryCurr,
			Used:          usedPtr,
			PlanName:      firstPlan,
			Windows:       repWindows,
			Note:          strings.Join(notes, " · "),
			CheckedAt:     &now,
			LastSuccessAt: latestSuccess,
		}
	}

	if unlimitedCount > 0 {
		var notes []string
		if errorCount > 0 {
			notes = append(notes, fmt.Sprintf("%d 把查询异常", errorCount))
		}
		return &domain.BalanceSnapshot{
			Status:        domain.BalanceStatusUnlimited,
			Source:        sourceLabel,
			Scope:         firstScope,
			Unlimited:     true,
			PlanName:      firstPlan,
			Windows:       repWindows,
			Note:          strings.Join(notes, " · "),
			CheckedAt:     &now,
			LastSuccessAt: latestSuccess,
		}
	}

	if errorCount > 0 {
		errSnap := &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusError,
			Source:    sourceLabel,
			Error:     firstErrMsg,
			CheckedAt: &now,
		}
		return mergeBalanceOnError(prev, errSnap)
	}

	if unsupportedCount > 0 {
		return &domain.BalanceSnapshot{
			Status:    domain.BalanceStatusUnsupported,
			Source:    sourceLabel,
			Note:      candidates[0].BalanceSnapshot.Note,
			CheckedAt: &now,
		}
	}
	return nil
}

func formatNativeAmount(amt float64, currency string) string {
	switch strings.ToUpper(currency) {
	case "USD":
		return fmt.Sprintf("$%.2f", amt)
	case "CNY", "RMB":
		return fmt.Sprintf("¥%.2f", amt)
	case "PTS":
		return fmt.Sprintf("%.0f pts", amt)
	case "TOKENS":
		return fmt.Sprintf("%.0f tokens", amt)
	case "PCT":
		return fmt.Sprintf("%.0f%%", amt)
	default:
		return fmt.Sprintf("%.2f %s", amt, currency)
	}
}

func formatSnapshotBrief(sn *domain.BalanceSnapshot) string {
	if sn == nil {
		return ""
	}
	if sn.Unlimited {
		if sn.Note != "" {
			return "不限额 (" + sn.Note + ")"
		}
		return "不限额"
	}
	if sn.Amount != nil {
		s := formatNativeAmount(*sn.Amount, sn.Currency)
		if sn.Note != "" {
			return s + " · " + sn.Note
		}
		return s
	}
	return sn.Error
}

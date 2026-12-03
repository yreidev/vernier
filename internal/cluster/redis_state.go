package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/inflight"
	"github.com/yreidev/vernier/internal/ratelimit"
	"github.com/yreidev/vernier/internal/session"
)

const (
	ModeStandalone = "standalone"
	ModeRedis      = "redis"

	defaultFailOpenTimeout  = 300 * time.Millisecond
	defaultUnhealthyBackoff = 3 * time.Second
	defaultPrefixTTLSec     = 1800
	extended1hTTLSec        = 3600
	openaiPrefixTTLSec      = 5400
	responsePinTTLSec       = 3600
)

var (
	_ domain.InflightProvider      = (*Manager)(nil)
	_ domain.QueueAcquirer         = (*Manager)(nil)
	_ domain.RateLimiter           = (*Manager)(nil)
	_ domain.SessionProvider       = (*Manager)(nil)
	_ domain.ClusterStatusProvider = (*Manager)(nil)
)

// Manager coordinates optional Redis/Dragonfly distributed hot state with strict
// fail-open guarantees (default 300ms timeout) and zero-overhead standalone passthrough.
type Manager struct {
	mode            string
	keyPrefix       string
	failOpenTimeout time.Duration
	instanceID      string

	client *redis.Client

	localInflight domain.InflightProvider
	localQueue    domain.QueueAcquirer
	localRate     domain.RateLimiter
	localSession  domain.SessionProvider

	redisHealthy     atomic.Bool
	nextProbeAtNano  atomic.Int64
	leaseSeq         atomic.Uint64
	unhealthyBackoff time.Duration
	nowFn            func() time.Time

	eventMu   sync.RWMutex
	eventSink func(domain.SystemEvent)
}

// NewManager constructs a cluster hot-state Manager.
//   - When redisURL is empty, ClusterMode() is "standalone", RedisHealthy() is false,
//     and all subsystem providers pass straight through to the local in-memory instances.
//   - When redisURL is non-empty, ClusterMode() is "redis" and all Redis operations are
//     bounded by failOpenTimeout (default 300ms). Invalid or unreachable endpoints never
//     block startup and fail open transparently to the local implementations.
func NewManager(
	ctx context.Context,
	redisURL string,
	keyPrefix string,
	failOpenTimeout time.Duration,
	localInflight domain.InflightProvider,
	localRate domain.RateLimiter,
	localSession domain.SessionProvider,
) *Manager {
	if ctx == nil {
		ctx = context.Background()
	}
	if localInflight == nil {
		localInflight = inflight.NewTracker()
	}
	localQueue, _ := localInflight.(domain.QueueAcquirer)
	if localQueue == nil {
		localQueue = inflight.NewTracker()
	}
	if localRate == nil {
		localRate = ratelimit.NewLimiter()
	}
	if localSession == nil {
		localSession = session.NewManager()
	}
	if failOpenTimeout <= 0 {
		failOpenTimeout = defaultFailOpenTimeout
	}
	prefix := strings.TrimSpace(keyPrefix)
	if prefix == "" {
		prefix = "vernier:"
	}

	m := &Manager{
		mode:             ModeStandalone,
		keyPrefix:        prefix,
		failOpenTimeout:  failOpenTimeout,
		instanceID:       uuid.NewString(),
		localInflight:    localInflight,
		localQueue:       localQueue,
		localRate:        localRate,
		localSession:     localSession,
		unhealthyBackoff: defaultUnhealthyBackoff,
		nowFn:            time.Now,
	}

	rawURL := strings.TrimSpace(redisURL)
	if rawURL == "" {
		return m
	}

	m.mode = ModeRedis
	opt, err := redis.ParseURL(rawURL)
	if err != nil {
		slog.Warn("cluster: invalid REDIS_URL; failing open to standalone local state", "error", err)
		m.markUnhealthy("parse_url", err)
		return m
	}

	opt.DialTimeout = failOpenTimeout
	opt.ReadTimeout = failOpenTimeout
	opt.WriteTimeout = failOpenTimeout
	opt.PoolTimeout = failOpenTimeout
	opt.MaxRetries = 0

	client := redis.NewClient(opt)
	m.client = client

	pingCtx, cancel := context.WithTimeout(ctx, failOpenTimeout)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		slog.Warn("cluster: Redis ping failed on startup; failing open to local state", "error", err)
		m.markUnhealthy("startup_ping", err)
	} else {
		m.redisHealthy.Store(true)
	}

	return m
}

// SetEventSink attaches an optional diagnostic callback for Redis degrade/recovery events.
func (m *Manager) SetEventSink(fn func(domain.SystemEvent)) {
	m.eventMu.Lock()
	m.eventSink = fn
	m.eventMu.Unlock()
}

// Close closes the underlying Redis client if initialized.
func (m *Manager) Close() error {
	if m == nil || m.client == nil {
		return nil
	}
	return m.client.Close()
}

// InflightProvider returns the zero-overhead local tracker in standalone mode, or
// the fail-open cluster proxy in Redis mode.
func (m *Manager) InflightProvider() domain.InflightProvider {
	if m.mode == ModeStandalone {
		return m.localInflight
	}
	return m
}

// QueueAcquirer returns the zero-overhead local queue acquirer in standalone mode, or
// the fail-open cluster proxy in Redis mode.
func (m *Manager) QueueAcquirer() domain.QueueAcquirer {
	if m.mode == ModeStandalone {
		return m.localQueue
	}
	return m
}

// RateLimiter returns the zero-overhead local rate limiter in standalone mode, or
// the fail-open cluster proxy in Redis mode.
func (m *Manager) RateLimiter() domain.RateLimiter {
	if m.mode == ModeStandalone {
		return m.localRate
	}
	return m
}

// SessionProvider returns the zero-overhead local session manager in standalone mode, or
// the fail-open cluster proxy in Redis mode.
func (m *Manager) SessionProvider() domain.SessionProvider {
	if m.mode == ModeStandalone {
		return m.localSession
	}
	return m
}

// ClusterMode returns "standalone" or "redis".
func (m *Manager) ClusterMode() string {
	if m == nil || m.mode == "" {
		return ModeStandalone
	}
	return m.mode
}

// RedisHealthy reports whether Redis is currently reachable and healthy.
func (m *Manager) RedisHealthy() bool {
	if m == nil || m.mode != ModeRedis || m.client == nil {
		return false
	}
	return m.redisHealthy.Load()
}

func (m *Manager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *Manager) shouldUseRedis() bool {
	if m == nil || m.mode != ModeRedis || m.client == nil {
		return false
	}
	if m.redisHealthy.Load() {
		return true
	}
	nowNano := m.now().UnixNano()
	nextNano := m.nextProbeAtNano.Load()
	if nowNano < nextNano {
		return false
	}
	// Allow a single probe attempt after backoff expires to detect Redis recovery.
	return m.nextProbeAtNano.CompareAndSwap(nextNano, nowNano+m.unhealthyBackoff.Nanoseconds())
}

func (m *Manager) markHealthy() {
	if !m.redisHealthy.Swap(true) {
		m.emitEvent("info", "Redis cluster connection recovered")
	}
}

func (m *Manager) markUnhealthy(op string, err error) {
	wasHealthy := m.redisHealthy.Swap(false)
	m.nextProbeAtNano.Store(m.now().Add(m.unhealthyBackoff).UnixNano())
	if wasHealthy || op == "startup_ping" || op == "parse_url" {
		detail := ""
		if err != nil {
			detail = err.Error()
		}
		m.emitEvent("warn", fmt.Sprintf("Redis %s failed; failing open to local state", op), detail)
	}
}

func (m *Manager) emitEvent(level, message string, detail ...string) {
	m.eventMu.RLock()
	sink := m.eventSink
	m.eventMu.RUnlock()
	if sink == nil {
		return
	}
	d := ""
	if len(detail) > 0 {
		d = detail[0]
	}
	sink(domain.SystemEvent{
		ID:        uuid.NewString(),
		Timestamp: m.now().UTC(),
		Level:     level,
		Category:  "cluster",
		Source:    "redis",
		Message:   message,
		Detail:    d,
	})
}

func (m *Manager) opCtx(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, m.failOpenTimeout)
}

func (m *Manager) leaseKey(scope, id string) string {
	return m.keyPrefix + "lease:" + scope + ":" + id
}

func (m *Manager) rateKey(scope, id string) string {
	return m.keyPrefix + "rate:" + scope + ":" + id
}

func (m *Manager) affinityKey(scopeID, fp string) string {
	// Hash tag {scopeID} ensures all fingerprints in a chain map to the same Redis Cluster slot.
	return m.keyPrefix + "affin:{" + scopeID + "}:" + fp
}

func (m *Manager) responsePinKey(responseID string) string {
	return m.keyPrefix + "resp:" + responseID
}

func (m *Manager) reloadChannel() string {
	return m.keyPrefix + "routing:reload"
}

func (m *Manager) nextLeaseMember() string {
	seq := m.leaseSeq.Add(1)
	return fmt.Sprintf("%s:%d", m.instanceID, seq)
}

// --- Routing Reload Pub/Sub ---

// PublishRoutingReload broadcasts a routing snapshot reload notification to peer instances.
func (m *Manager) PublishRoutingReload(ctx context.Context) error {
	if m == nil || m.mode == ModeStandalone {
		return nil
	}
	if !m.shouldUseRedis() {
		return errors.New("cluster: redis unavailable (fail-open)")
	}
	pubCtx, cancel := m.opCtx(ctx)
	defer cancel()

	payload := fmt.Sprintf("%s:%d", m.instanceID, m.now().UnixNano())
	if err := m.client.Publish(pubCtx, m.reloadChannel(), payload).Err(); err != nil {
		m.markUnhealthy("publish_reload", err)
		return err
	}
	m.markHealthy()
	return nil
}

// SubscribeRoutingReload starts a background subscriber listening on the routing reload
// Pub/Sub channel and invokes onReload whenever another instance publishes an update.
func (m *Manager) SubscribeRoutingReload(ctx context.Context, onReload func()) {
	if m == nil || m.mode == ModeStandalone || m.client == nil || onReload == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	go func() {
		channel := m.reloadChannel()
		for {
			if ctx.Err() != nil {
				return
			}
			sub := m.client.Subscribe(ctx, channel)
			subCtx, cancel := m.opCtx(ctx)
			_, err := sub.Receive(subCtx)
			cancel()
			if err != nil {
				_ = sub.Close()
				if ctx.Err() != nil {
					return
				}
				m.markUnhealthy("subscribe_reload", err)
				timer := time.NewTimer(m.unhealthyBackoff)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				continue
			}

			m.markHealthy()
			ch := sub.Channel()
			for {
				select {
				case <-ctx.Done():
					_ = sub.Close()
					return
				case msg, ok := <-ch:
					if !ok {
						_ = sub.Close()
						goto reconnect
					}
					if msg == nil {
						continue
					}
					// Skip self-published notifications to avoid redundant reloads.
					if sender, _, found := strings.Cut(msg.Payload, ":"); found && sender == m.instanceID {
						continue
					}
					onReload()
				}
			}
		reconnect:
		}
	}()
}

// --- domain.InflightProvider + domain.QueueAcquirer ---

func (m *Manager) acquireRedisLease(ctx context.Context, scope, id string, limit int, enforceLimit bool) (acquired bool, active int, member string, err error) {
	opCtx, cancel := m.opCtx(ctx)
	defer cancel()

	member = m.nextLeaseMember()
	nowMs := m.now().UnixMilli()
	ttlMs := int64(DefaultLeaseTTLSeconds * 1000)
	enforce := 0
	if enforceLimit {
		enforce = 1
	}

	res, err := luaLeaseAcquire.Run(opCtx, m.client, []string{m.leaseKey(scope, id)}, member, nowMs, ttlMs, limit, enforce).Slice()
	if err != nil {
		return false, 0, "", err
	}
	if len(res) < 2 {
		return false, 0, "", errors.New("cluster: unexpected lease acquire result")
	}
	acq, _ := toInt64(res[0])
	cnt, _ := toInt64(res[1])
	return acq == 1, int(cnt), member, nil
}

func (m *Manager) releaseRedisLease(scope, id, member string) {
	if member == "" || m.client == nil {
		return
	}
	opCtx, cancel := m.opCtx(context.Background())
	defer cancel()
	if err := luaLeaseRelease.Run(opCtx, m.client, []string{m.leaseKey(scope, id)}, member, m.now().UnixMilli()).Err(); err != nil {
		m.markUnhealthy("lease_release", err)
		return
	}
	m.markHealthy()
}

func (m *Manager) TryAcquireUpstream(keyID string, limit int) (active int, release func()) {
	if m.mode == ModeStandalone || keyID == "" || !m.shouldUseRedis() {
		return m.localInflight.TryAcquireUpstream(keyID, limit)
	}

	_, rActive, member, err := m.acquireRedisLease(context.Background(), "upstream", keyID, limit, false)
	if err != nil {
		m.markUnhealthy("lease_acquire", err)
		return m.localInflight.TryAcquireUpstream(keyID, limit)
	}
	m.markHealthy()

	_, localRel := m.localInflight.TryAcquireUpstream(keyID, limit)
	var released atomic.Bool
	return rActive, func() {
		if released.CompareAndSwap(false, true) {
			localRel()
			m.releaseRedisLease("upstream", keyID, member)
		}
	}
}

func (m *Manager) ActiveUpstream(keyID string) int {
	if m.mode == ModeStandalone || keyID == "" || !m.shouldUseRedis() {
		return m.localInflight.ActiveUpstream(keyID)
	}
	opCtx, cancel := m.opCtx(context.Background())
	defer cancel()

	minScore := "(" + strconv.FormatInt(m.now().UnixMilli(), 10)
	cnt, err := m.client.ZCount(opCtx, m.leaseKey("upstream", keyID), minScore, "+inf").Result()
	if err != nil {
		m.markUnhealthy("lease_count", err)
		return m.localInflight.ActiveUpstream(keyID)
	}
	m.markHealthy()
	if cnt < 0 {
		return 0
	}
	return int(cnt)
}

func (m *Manager) TryAcquireClient(clientKeyID string, limit int) (ok bool, release func()) {
	if m.mode == ModeStandalone || clientKeyID == "" || !m.shouldUseRedis() {
		return m.localInflight.TryAcquireClient(clientKeyID, limit)
	}

	acquired, _, member, err := m.acquireRedisLease(context.Background(), "client", clientKeyID, limit, limit > 0)
	if err != nil {
		m.markUnhealthy("client_lease_acquire", err)
		return m.localInflight.TryAcquireClient(clientKeyID, limit)
	}
	m.markHealthy()
	if !acquired {
		return false, func() {}
	}

	_, localRel := m.localInflight.TryAcquireClient(clientKeyID, 0)
	var released atomic.Bool
	return true, func() {
		if released.CompareAndSwap(false, true) {
			localRel()
			m.releaseRedisLease("client", clientKeyID, member)
		}
	}
}

func (m *Manager) TotalActive() int {
	return m.localInflight.TotalActive()
}

func (m *Manager) AcquireUpstreamWithQueue(
	ctx context.Context,
	keyID string,
	limit int,
	opts domain.QueueOptions,
) (active int, queuedMs int64, release func(), err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if m.mode == ModeStandalone || keyID == "" || !m.shouldUseRedis() {
		return m.localQueue.AcquireUpstreamWithQueue(ctx, keyID, limit, opts)
	}

	// Acquire local bounded queue slot first to preserve FIFO, MaxSize, DropOldest, and zero stampedes locally.
	localActive, localQueuedMs, localRel, localErr := m.localQueue.AcquireUpstreamWithQueue(ctx, keyID, limit, opts)
	if localErr != nil {
		return 0, localQueuedMs, func() {}, localErr
	}

	// Coordinate cluster-wide lease in Redis with fail-open fallback.
	acquired, rActive, member, rErr := m.acquireRedisLease(ctx, "upstream", keyID, limit, limit > 0)
	if rErr != nil {
		m.markUnhealthy("queue_lease_acquire", rErr)
		return localActive, localQueuedMs, localRel, nil
	}
	m.markHealthy()

	if acquired {
		var released atomic.Bool
		return rActive, localQueuedMs, func() {
			if released.CompareAndSwap(false, true) {
				localRel()
				m.releaseRedisLease("upstream", keyID, member)
			}
		}, nil
	}

	// Cluster-wide slots are currently held by peer nodes; wait up to remaining budget.
	policy := opts.Policy
	if policy == "" {
		policy = domain.QueuePolicyBlock
	}
	if !opts.IsStickyWait && (policy == domain.QueuePolicyReject || opts.Timeout <= 0) {
		localRel()
		return 0, localQueuedMs, func() {}, inflight.ErrQueueFull
	}

	waitStart := time.Now()
	remaining := opts.Timeout - time.Duration(localQueuedMs)*time.Millisecond
	var deadlineCh <-chan time.Time
	var timer *time.Timer
	if opts.Timeout > 0 {
		if remaining <= 0 {
			localRel()
			return 0, localQueuedMs, func() {}, inflight.ErrQueueTimeout
		}
		timer = time.NewTimer(remaining)
		defer timer.Stop()
		deadlineCh = timer.C
	}

	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			localRel()
			totalQ := localQueuedMs + time.Since(waitStart).Milliseconds()
			return 0, totalQ, func() {}, ctx.Err()
		case <-deadlineCh:
			localRel()
			totalQ := localQueuedMs + time.Since(waitStart).Milliseconds()
			return 0, totalQ, func() {}, inflight.ErrQueueTimeout
		case <-ticker.C:
			if !m.shouldUseRedis() {
				totalQ := localQueuedMs + time.Since(waitStart).Milliseconds()
				return localActive, totalQ, localRel, nil
			}
			acq, cnt, mem, err := m.acquireRedisLease(ctx, "upstream", keyID, limit, limit > 0)
			if err != nil {
				m.markUnhealthy("queue_lease_retry", err)
				totalQ := localQueuedMs + time.Since(waitStart).Milliseconds()
				return localActive, totalQ, localRel, nil
			}
			m.markHealthy()
			if acq {
				totalQ := localQueuedMs + time.Since(waitStart).Milliseconds()
				var released atomic.Bool
				return cnt, totalQ, func() {
					if released.CompareAndSwap(false, true) {
						localRel()
						m.releaseRedisLease("upstream", keyID, mem)
					}
				}, nil
			}
		}
	}
}

func (m *Manager) QueuedCount(keyID string) int {
	return m.localQueue.QueuedCount(keyID)
}

func (m *Manager) TotalQueued() int {
	return m.localQueue.TotalQueued()
}

// --- domain.RateLimiter ---

func (m *Manager) TryReserve(scope, id string, rpmLimit, tpmLimit, estTokens int) (ok bool, reason string) {
	if m.mode == ModeStandalone || id == "" || !m.shouldUseRedis() {
		return m.localRate.TryReserve(scope, id, rpmLimit, tpmLimit, estTokens)
	}
	if estTokens < 0 {
		estTokens = 0
	}

	opCtx, cancel := m.opCtx(context.Background())
	defer cancel()

	res, err := luaSlidingRateReserve.Run(
		opCtx,
		m.client,
		[]string{m.rateKey(scope, id)},
		m.now().Unix(),
		rpmLimit,
		tpmLimit,
		estTokens,
		DefaultRateWindowTTLSeconds,
	).Slice()
	if err != nil {
		m.markUnhealthy("rate_reserve", err)
		return m.localRate.TryReserve(scope, id, rpmLimit, tpmLimit, estTokens)
	}
	m.markHealthy()

	if len(res) < 2 {
		return m.localRate.TryReserve(scope, id, rpmLimit, tpmLimit, estTokens)
	}
	allowed, _ := toInt64(res[0])
	why, _ := res[1].(string)
	if allowed == 1 {
		// Mirror locally (unlimited) so local fallback remains warm if Redis later degrades.
		_, _ = m.localRate.TryReserve(scope, id, 0, 0, estTokens)
		return true, ""
	}
	return false, why
}

func (m *Manager) ReconcileTokens(scope, id string, deltaTokens int) {
	m.localRate.ReconcileTokens(scope, id, deltaTokens)
	if m.mode == ModeStandalone || id == "" || deltaTokens == 0 || !m.shouldUseRedis() {
		return
	}

	opCtx, cancel := m.opCtx(context.Background())
	defer cancel()

	if err := luaSlidingRateReconcile.Run(
		opCtx,
		m.client,
		[]string{m.rateKey(scope, id)},
		m.now().Unix(),
		deltaTokens,
		DefaultRateWindowTTLSeconds,
	).Err(); err != nil {
		m.markUnhealthy("rate_reconcile", err)
		return
	}
	m.markHealthy()
}

func (m *Manager) Snapshot(scope, id string, rpmLimit, tpmLimit int) domain.RateUsageSnapshot {
	if m.mode == ModeStandalone || id == "" || !m.shouldUseRedis() {
		return m.localRate.Snapshot(scope, id, rpmLimit, tpmLimit)
	}

	opCtx, cancel := m.opCtx(context.Background())
	defer cancel()

	raw, err := m.client.HGetAll(opCtx, m.rateKey(scope, id)).Result()
	if err != nil {
		m.markUnhealthy("rate_snapshot", err)
		return m.localRate.Snapshot(scope, id, rpmLimit, tpmLimit)
	}
	m.markHealthy()

	nowSec := m.now().Unix()
	cutoff := nowSec - 60
	var curRPM, curTPM int64
	for _, val := range raw {
		parts := strings.Split(val, ":")
		if len(parts) != 3 {
			continue
		}
		ep, err1 := strconv.ParseInt(parts[0], 10, 64)
		r, err2 := strconv.ParseInt(parts[1], 10, 64)
		t, err3 := strconv.ParseInt(parts[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		if ep > cutoff && ep <= nowSec {
			curRPM += r
			curTPM += t
		}
	}

	snap := domain.RateUsageSnapshot{
		CurrentRPM: int(curRPM),
		CurrentTPM: int(curTPM),
	}
	if rpmLimit > 0 {
		snap.RPMRatio = float64(curRPM) / float64(rpmLimit)
	}
	if tpmLimit > 0 {
		snap.TPMRatio = float64(curTPM) / float64(tpmLimit)
	}
	return snap
}

// --- domain.SessionProvider ---

type redisAffinityPayload struct {
	Vendor          string `json:"vendor"`
	Model           string `json:"model"`
	UpstreamID      string `json:"upstreamId"`
	UpstreamName    string `json:"upstreamName"`
	KeyName         string `json:"keyName"`
	ExtendedCache1h bool   `json:"extendedCache1h,omitempty"`
}

func prefixTTLSeconds(vendor string, ext1h bool) int {
	v := session.NormalizeVendor(vendor)
	ttl := defaultPrefixTTLSec
	if ext1h {
		ttl = extended1hTTLSec
	}
	if v == "openai" && ttl < openaiPrefixTTLSec {
		ttl = openaiPrefixTTLSec
	}
	return ttl
}

func (m *Manager) ResolveAffinity(req domain.AffinityLookup) (domain.AffinityMatch, bool) {
	if m.mode == ModeStandalone || !m.shouldUseRedis() {
		return m.localSession.ResolveAffinity(req)
	}

	now := m.now()

	// 1. OpenAI Responses strong pin lookup.
	if req.PreviousResponseID != "" {
		if keyID, ok := m.LookupResponseOwner(req.PreviousResponseID); ok {
			return domain.AffinityMatch{
				KeyID:        keyID,
				Fingerprint:  req.PreviousResponseID,
				Kind:         "response_pin",
				IdleSeconds:  0,
				EstRetention: session.Retention(req.Vendor, 0, false),
			}, true
		}
	}

	if req.ContextCompacted {
		return domain.AffinityMatch{}, false
	}

	// 2. Build ordered deepest -> shallowest candidate key list for single atomic Lua lookup.
	type candidateFP struct {
		fp  string
		key string
	}
	candidates := make([]candidateFP, 0, len(req.ChainFingerprints)+2)
	for i := len(req.ChainFingerprints) - 1; i >= 0; i-- {
		fp := req.ChainFingerprints[i]
		if fp == "" {
			continue
		}
		candidates = append(candidates, candidateFP{
			fp:  fp,
			key: m.affinityKey(req.ScopeID, fp),
		})
	}
	if req.ExplicitSessionID != "" {
		for _, fp := range []string{"sid:" + req.ExplicitSessionID, req.ExplicitSessionID} {
			candidates = append(candidates, candidateFP{
				fp:  fp,
				key: m.affinityKey(req.ScopeID, fp),
			})
		}
	}
	if len(candidates) == 0 {
		return m.localSession.ResolveAffinity(req)
	}

	keys := make([]string, len(candidates))
	for i, c := range candidates {
		keys[i] = c.key
	}
	refreshTTL := prefixTTLSeconds(req.Vendor, req.ExtendedCache1h)

	opCtx, cancel := m.opCtx(context.Background())
	defer cancel()

	res, err := luaPrefixAffinityLookup.Run(opCtx, m.client, keys, now.Unix(), refreshTTL).Slice()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			m.markHealthy()
			return m.localSession.ResolveAffinity(req)
		}
		m.markUnhealthy("affinity_lookup", err)
		return m.localSession.ResolveAffinity(req)
	}
	m.markHealthy()

	if len(res) < 4 {
		return m.localSession.ResolveAffinity(req)
	}
	idx1, _ := toInt64(res[0])
	keyID, _ := res[1].(string)
	payloadRaw, _ := res[2].(string)
	prevSeenSec, _ := toInt64(res[3])

	if keyID == "" || idx1 < 1 || int(idx1) > len(candidates) {
		return m.localSession.ResolveAffinity(req)
	}

	var meta redisAffinityPayload
	if payloadRaw != "" {
		_ = json.Unmarshal([]byte(payloadRaw), &meta)
	}
	vendor := req.Vendor
	if vendor == "" {
		vendor = meta.Vendor
	}
	idleSec := now.Unix() - prevSeenSec
	if idleSec < 0 {
		idleSec = 0
	}
	ext1h := req.ExtendedCache1h || meta.ExtendedCache1h

	return domain.AffinityMatch{
		KeyID:        keyID,
		Fingerprint:  candidates[idx1-1].fp,
		Kind:         "prefix_affinity",
		IdleSeconds:  idleSec,
		EstRetention: session.Retention(vendor, time.Duration(idleSec)*time.Second, ext1h),
	}, true
}

func (m *Manager) RecordAffinity(rec domain.AffinityRecord) {
	m.localSession.RecordAffinity(rec)
	if m.mode == ModeStandalone || rec.KeyID == "" || len(rec.ChainFingerprints) == 0 || !m.shouldUseRedis() {
		return
	}

	keys := make([]string, 0, len(rec.ChainFingerprints))
	for _, fp := range rec.ChainFingerprints {
		if fp == "" {
			continue
		}
		keys = append(keys, m.affinityKey(rec.ScopeID, fp))
	}
	if len(keys) == 0 {
		return
	}

	payloadBytes, _ := json.Marshal(redisAffinityPayload{
		Vendor:          session.NormalizeVendor(rec.Vendor),
		Model:           rec.Model,
		UpstreamID:      rec.UpstreamID,
		UpstreamName:    rec.UpstreamName,
		KeyName:         rec.KeyName,
		ExtendedCache1h: rec.ExtendedCache1h,
	})
	ttlSec := prefixTTLSeconds(rec.Vendor, rec.ExtendedCache1h)

	opCtx, cancel := m.opCtx(context.Background())
	defer cancel()

	if err := luaPrefixAffinityPut.Run(
		opCtx,
		m.client,
		keys,
		string(payloadBytes),
		ttlSec,
		m.now().Unix(),
		rec.KeyID,
	).Err(); err != nil {
		m.markUnhealthy("affinity_put", err)
		return
	}
	m.markHealthy()
}

func (m *Manager) LookupResponseOwner(responseID string) (string, bool) {
	if m.mode == ModeStandalone || responseID == "" || !m.shouldUseRedis() {
		return m.localSession.LookupResponseOwner(responseID)
	}

	opCtx, cancel := m.opCtx(context.Background())
	defer cancel()

	keyID, err := m.client.Get(opCtx, m.responsePinKey(responseID)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			m.markHealthy()
			return m.localSession.LookupResponseOwner(responseID)
		}
		m.markUnhealthy("response_pin_get", err)
		return m.localSession.LookupResponseOwner(responseID)
	}
	m.markHealthy()
	if keyID == "" {
		return "", false
	}
	return keyID, true
}

func (m *Manager) BindResponseOwner(responseID, upstreamID, upstreamName, keyID, keyName, model string) {
	m.localSession.BindResponseOwner(responseID, upstreamID, upstreamName, keyID, keyName, model)
	if m.mode == ModeStandalone || responseID == "" || keyID == "" || !m.shouldUseRedis() {
		return
	}

	opCtx, cancel := m.opCtx(context.Background())
	defer cancel()

	if err := m.client.Set(opCtx, m.responsePinKey(responseID), keyID, time.Duration(responsePinTTLSec)*time.Second).Err(); err != nil {
		m.markUnhealthy("response_pin_set", err)
		return
	}
	m.markHealthy()
}

func (m *Manager) ListActive(now time.Time) []domain.ActiveSession {
	return m.localSession.ListActive(now)
}

func (m *Manager) Clear(keyID, fingerprint string) {
	m.localSession.Clear(keyID, fingerprint)
	if m.mode == ModeStandalone || !m.shouldUseRedis() {
		return
	}
	if fingerprint != "" {
		opCtx, cancel := m.opCtx(context.Background())
		defer cancel()
		if err := m.client.Del(opCtx, m.responsePinKey(fingerprint)).Err(); err != nil {
			m.markUnhealthy("affinity_clear", err)
		} else {
			m.markHealthy()
		}
	}
}

func (m *Manager) ShouldKeepSticky(match domain.AffinityMatch, estInputTokens int, keyHealth domain.HealthView, estFailureRate float64, spilled bool) bool {
	return m.localSession.ShouldKeepSticky(match, estInputTokens, keyHealth, estFailureRate, spilled)
}

func toInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	case uint64:
		return int64(x), true
	case float64:
		return int64(x), true
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

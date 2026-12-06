package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/budget"
	"github.com/failsafe-go/failsafe-go/hedgepolicy"
	"github.com/failsafe-go/failsafe-go/retrypolicy"
	"github.com/tidwall/sjson"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/protocol"
)

const (
	defaultFirstContentTimeout = 15 * time.Second
	defaultMaxSwitches         = 3
	defaultBudgetMaxRate       = 0.10
	defaultBudgetMinConc       = 3
	maxErrorBodyReadBytes      = 256 * 1024
	defaultQueueMaxSize        = 128
	defaultQueueTimeout        = 2000 * time.Millisecond
	maxFallbackWaves           = 8
)

var (
	errNoMoreCandidates = errors.New("no more upstream candidates available")
)

// EngineDeps bundles the collaborators injected into Engine.
// RateLimiter, Queue, and FlowObserver are optional (nil preserves zero-overhead behavior).
type EngineDeps struct {
	Scheduler    domain.SchedulerProvider
	Health       domain.HealthProvider
	Inflight     domain.InflightProvider
	Session      domain.SessionProvider
	Routing      domain.RoutingProvider
	RateLimiter  domain.RateLimiter
	Queue        domain.QueueAcquirer
	FlowObserver domain.FlowObserver
	Pool         *ClientPool
	Bridge       *protocol.Bridge
	Gate         *ContentGate
	Budget       budget.Budget
}

// Engine executes upstream LLM requests with pre-commit ContentGate validation,
// failsafe-go global anti-storm budget, hedged tail-latency racing, protocol bridging,
// Phase D capability/rate/queue governance, cross-key signature sanitization,
// custom ErrorRules, context/model/group fallbacks, multimodal relay, realtime WS proxy,
// model syncing, and active key probing.
type Engine struct {
	scheduler   domain.SchedulerProvider
	health      domain.HealthProvider
	inflight    domain.InflightProvider
	session     domain.SessionProvider
	routing     domain.RoutingProvider
	rateLimiter domain.RateLimiter
	queue       domain.QueueAcquirer
	flow        domain.FlowObserver
	pool        *ClientPool
	bridge      *protocol.Bridge
	gate        *ContentGate
	budget      budget.Budget
}

// NewEngine creates an Engine with default pool, bridge, ContentGate, and
// failsafe-go global anti-storm budget (maxRate=0.10, minConcurrency=3) when omitted.
func NewEngine(deps EngineDeps) *Engine {
	pool := deps.Pool
	if pool == nil {
		pool = NewClientPool()
	}
	bridge := deps.Bridge
	if bridge == nil {
		bridge = protocol.NewBridge()
	}
	gate := deps.Gate
	if gate == nil {
		gate = NewContentGate(GateConfig{})
	}
	b := deps.Budget
	if b == nil {
		b = budget.NewBuilder().
			WithMaxRate(defaultBudgetMaxRate).
			WithMinConcurrency(defaultBudgetMinConc).
			Build()
	}
	return &Engine{
		scheduler:   deps.Scheduler,
		health:      deps.Health,
		inflight:    deps.Inflight,
		session:     deps.Session,
		routing:     deps.Routing,
		rateLimiter: deps.RateLimiter,
		queue:       deps.Queue,
		flow:        deps.FlowObserver,
		pool:        pool,
		bridge:      bridge,
		gate:        gate,
		budget:      b,
	}
}

// BudgetRate returns the current combined retry/hedge rate of the global budget.
func (e *Engine) BudgetRate() float64 {
	if e.budget == nil {
		return 0
	}
	return e.budget.Rate()
}

// ClientPool returns the underlying req/v3 HTTP client pool.
func (e *Engine) ClientPool() *ClientPool {
	return e.pool
}

// Bridge returns the protocol translation bridge.
func (e *Engine) Bridge() *protocol.Bridge {
	return e.bridge
}

// ForwardCountTokens forwards POST /v1/messages/count_tokens directly to isomorphic Anthropic candidates.
func (e *Engine) ForwardCountTokens(ctx context.Context, w http.ResponseWriter, candidates []domain.Candidate, rawBody []byte, headers http.Header) (bool, error) {
	if len(candidates) == 0 {
		return false, nil
	}
	res := e.Execute(ctx, w, domain.ExecRequest{
		InboundProtocol:   domain.ProtocolAnthropic,
		RequestedModel:    candidates[0].UpstreamModel,
		Operation:         "count_tokens",
		Stream:            false,
		RawBody:           rawBody,
		Headers:           headers,
		Candidates:        candidates,
		ManageClientLease: false,
	})
	return res.Committed, res.Err
}

type attemptOutcome struct {
	attemptNum     int
	hedgedBranch   bool
	group          *domain.RouteGroup
	cand           domain.Candidate
	translatedReq  []byte
	stream         *GatedStream
	nonStream      *GatedNonStream
	startTime      time.Time
	rateReserved   bool
	reservedTokens int

	closeOnce sync.Once
	cleanup   func()
}

func (o *attemptOutcome) Close() {
	if o == nil {
		return
	}
	o.closeOnce.Do(func() {
		if o.stream != nil {
			o.stream.Close()
		}
		if o.cleanup != nil {
			o.cleanup()
		}
	})
}

// Execute plans candidate routing, executes upstream attempts with failsafe-go retry/hedge
// policies, ContentGate pre-commit validation, rate limiting, bounded queuing,
// cross-key signature sanitization, custom ErrorRules, context/model/group fallbacks,
// forensics snapshots, and live FlowObserver updates.
func (e *Engine) Execute(ctx context.Context, w http.ResponseWriter, req domain.ExecRequest) (res domain.ExecResult) {
	reqStart := time.Now()
	res = domain.ExecResult{
		ClientAgent:     req.ClientAgent,
		Operation:       req.Operation,
		InboundProtocol: req.InboundProtocol,
		RequestedModel:  req.RequestedModel,
	}
	if req.Group != nil {
		res.GroupID = req.Group.ID
		res.RoutingStrategy = req.Group.RoutingStrategy
	}

	// Inspect request shape & capabilities if not already provided by caller.
	if req.RequestShape == nil && len(req.RawBody) > 0 {
		shape := protocol.InspectRequestShape(req.InboundProtocol, req.RawBody, req.EstimatedInputTokens, req.Stream)
		req.RequestShape = &shape
	}
	res.RequestShape = req.RequestShape

	reqCaps := req.RequiredCapabilities
	if len(reqCaps) == 0 && req.RequestShape != nil && len(req.RequestShape.Capabilities) > 0 {
		reqCaps = req.RequestShape.Capabilities
	}

	// Live route flow tracking (zero-cost when FlowObserver == nil).
	tracker := newFlowTracker(
		e.flow,
		req.RequestID,
		req.ClientAgent,
		req.Operation,
		req.RequestedModel,
		req.InboundProtocol,
		req.ClientKey,
		req.Group,
		reqStart,
		flowSummaryConfig{
			FallbackPrefix:  "req",
			CanceledSummary: "499 · 客户端已取消",
			CompletedSummary: func(r *domain.ExecResult, _ int64) string {
				return fmt.Sprintf("%d · 首字 %dms", r.StatusCode, r.TTFTMs)
			},
		},
	)
	if tracker != nil {
		defer tracker.Finish(&res)
	}
	updateFlow := tracker.Update

	// INV-EXEC-03: optional engine-managed downstream ClientKey concurrency lease.
	if releaseClient, ok := e.acquireClientLease(w, reqStart, req.ManageClientLease, req.ClientKey, req.InboundProtocol, &res); !ok {
		return res
	} else if releaseClient != nil {
		defer releaseClient()
	}

	// 1. Resolve session / prompt-cache affinity if enabled.
	var stickyMatch *domain.AffinityMatch
	if e.session != nil && (req.Group == nil || req.Group.StickyEnabled) {
		lookup := req.AffinityLookup
		if lookup.ScopeID == "" && (req.ClientKey != nil || req.Group != nil) {
			var cid, gid string
			if req.ClientKey != nil {
				cid = req.ClientKey.ID
			}
			if req.Group != nil {
				gid = req.Group.ID
			}
			lookup.ScopeID = cid + ":" + gid + ":" + req.RequestedModel
		}
		if lookup.Vendor == "" {
			lookup.Vendor = domain.VendorFromProtocol(req.InboundProtocol)
			if e.routing != nil {
				if price := e.routing.MatchPrice(req.RequestedModel); price.Vendor != "" {
					lookup.Vendor = price.Vendor
				}
			}
		}
		if lookup.Model == "" {
			lookup.Model = req.RequestedModel
		}
		if lookup.EstimatedInputTokens <= 0 {
			lookup.EstimatedInputTokens = req.EstimatedInputTokens
		}
		if lookup.PreviousResponseID != "" || len(lookup.ChainFingerprints) > 0 || lookup.ExplicitSessionID != "" {
			if match, ok := e.session.ResolveAffinity(lookup); ok {
				m := match
				stickyMatch = &m
			}
		}
	}

	// Shared state across all execution waves (primary + context fallback + spillover + model fallback).
	var (
		attemptSeq     atomic.Int32
		hedgedAny      atomic.Bool
		trailMu        sync.Mutex
		attemptTrail   []domain.AttemptRecord
		openedMu       sync.Mutex
		openedOutcomes []*attemptOutcome
		allTraces      []domain.CandidateScoreTrace
		primaryPlanSet bool
		wavesRun       int
		visitedWaves   = make(map[string]bool)
	)

	recordAttempt := func(rec domain.AttemptRecord) {
		trailMu.Lock()
		attemptTrail = append(attemptTrail, rec)
		trailMu.Unlock()
	}

	registerOpened := func(o *attemptOutcome) {
		openedMu.Lock()
		openedOutcomes = append(openedOutcomes, o)
		openedMu.Unlock()
	}

	// Ensure EVERY opened GatedStream / lease (both winner and any simultaneous tie loser) is cleaned up.
	defer func() {
		openedMu.Lock()
		all := append([]*attemptOutcome(nil), openedOutcomes...)
		openedMu.Unlock()
		for _, o := range all {
			o.Close()
		}
	}()

	runWave := func(
		waveGroup *domain.RouteGroup,
		waveModel string,
		preResolved []domain.Candidate,
		fallbackReason string,
		waveSticky *domain.AffinityMatch,
	) (waveWinner *attemptOutcome, waveErr error, hadCandidates bool) {
		if wavesRun >= maxFallbackWaves {
			return nil, errNoMoreCandidates, false
		}
		wk := waveKey(waveGroup, waveModel)
		if visitedWaves[wk] {
			return nil, errNoMoreCandidates, false
		}
		visitedWaves[wk] = true
		wavesRun++

		candidates := preResolved
		if len(candidates) == 0 && e.routing != nil && waveGroup != nil {
			candidates = e.routing.ResolveCandidates(waveGroup, waveModel, req.InboundProtocol)
		}
		if len(candidates) > 0 && (fallbackReason != "" || waveGroup != nil) {
			copied := make([]domain.Candidate, len(candidates))
			copy(copied, candidates)
			for i := range copied {
				if copied[i].GroupID == "" && waveGroup != nil {
					copied[i].GroupID = waveGroup.ID
				}
				if fallbackReason != "" {
					copied[i].IsFallbackModel = strings.Contains(fallbackReason, "model_fallback") || strings.Contains(fallbackReason, "context_exceeded")
					if copied[i].FallbackReason == "" {
						copied[i].FallbackReason = fallbackReason
					}
				}
			}
			candidates = copied
		}

		ordered, traces, stickyUsed, effStrategy := e.planCandidates(
			waveGroup,
			req.InboundProtocol,
			waveModel,
			req.Operation,
			candidates,
			waveSticky,
			req.EstimatedInputTokens,
			reqCaps,
			req.Seed,
			time.Now(),
		)

		if len(traces) > 0 {
			allTraces = append(allTraces, traces...)
		}
		if !primaryPlanSet {
			primaryPlanSet = true
			res.CacheAffinityHit = stickyUsed
			if effStrategy != "" {
				res.RoutingStrategy = effStrategy
			}
		}

		if len(ordered) == 0 {
			return nil, errNoMoreCandidates, false
		}

		firstContentTimeout := defaultFirstContentTimeout
		maxSwitches := defaultMaxSwitches
		hedgeEnabled := false
		if waveGroup != nil {
			if waveGroup.FirstContentTimeoutMs > 0 {
				firstContentTimeout = time.Duration(waveGroup.FirstContentTimeoutMs) * time.Millisecond
			}
			if waveGroup.MaxSwitches >= 0 {
				maxSwitches = waveGroup.MaxSwitches
			}
			hedgeEnabled = waveGroup.HedgeEnabled
		}

		maxAttempts := maxSwitches + 1
		if maxAttempts > len(ordered) {
			maxAttempts = len(ordered)
		}
		if maxAttempts < 1 {
			maxAttempts = 1
		}

		useHedge := hedgeEnabled && req.Stream && len(ordered) >= 2 && req.Operation != "count_tokens"

		var (
			candCursor   atomic.Int32
			waveInflight atomic.Int32
		)
		candCursor.Store(-1)

		attemptFn := func(exec failsafe.Execution[*attemptOutcome]) (*attemptOutcome, error) {
			idx := int(candCursor.Add(1))
			if idx >= len(ordered) {
				return nil, errNoMoreCandidates
			}

			waveInflight.Add(1)
			defer waveInflight.Add(-1)

			cand := ordered[idx]
			attemptNum := int(attemptSeq.Add(1))
			isHedgeBranch := exec.Hedges() > 0
			if isHedgeBranch {
				hedgedAny.Store(true)
			}

			if cand.Upstream == nil || cand.Key == nil {
				return nil, &ClassifiedError{
					Class:      domain.ErrClassServerOrTransport,
					StatusCode: http.StatusInternalServerError,
					Retryable:  true,
					Message:    "invalid candidate missing upstream or key",
				}
			}

			// Decouple winning stream context from failsafe-go hedge cleanup Cancel(nil),
			// while still canceling losing branches immediately upon exec.Canceled().
			attemptCtx, attemptCancel := context.WithCancel(ctx)
			var passedGate atomic.Bool
			doneWatch := make(chan struct{})
			go func() {
				select {
				case <-exec.Canceled():
					if !passedGate.Load() {
						attemptCancel()
					}
				case <-doneWatch:
				}
			}()

			attemptGroupID := cand.GroupID
			if attemptGroupID == "" && waveGroup != nil {
				attemptGroupID = waveGroup.ID
			}
			attemptFallbackReason := cand.FallbackReason
			if attemptFallbackReason == "" {
				attemptFallbackReason = fallbackReason
			}

			rec := domain.AttemptRecord{
				Attempt:        attemptNum,
				GroupID:        attemptGroupID,
				UpstreamID:     cand.Upstream.ID,
				UpstreamName:   cand.Upstream.Name,
				KeyID:          cand.Key.ID,
				KeyName:        cand.Key.Name,
				UpstreamModel:  cand.UpstreamModel,
				HedgedBranch:   isHedgeBranch,
				FallbackReason: attemptFallbackReason,
			}

			// Pre-attempt RPM/TPM sliding window reservation (Phase D).
			var rateReserved bool
			var reservedTokens int
			if e.rateLimiter != nil && (cand.Key.RPMLimit > 0 || cand.Key.TPMLimit > 0) {
				estTok := req.EstimatedInputTokens
				if estTok < 0 {
					estTok = 0
				}
				ok, reason := e.rateLimiter.TryReserve("upstream_key", cand.Key.ID, cand.Key.RPMLimit, cand.Key.TPMLimit, estTok)
				if !ok {
					close(doneWatch)
					attemptCancel()
					ce := &ClassifiedError{
						Class:      domain.ErrClassRateLimit,
						StatusCode: http.StatusTooManyRequests,
						Retryable:  true,
						Message:    reason,
					}
					rec.StatusCode = ce.StatusCode
					rec.ErrorClass = ce.Class
					rec.ErrorMessage = ce.Message
					recordAttempt(rec)
					return nil, ce
				}
				rateReserved = true
				reservedTokens = estTok
			}

			// Acquire upstream concurrency slot with optional bounded queue / sticky short-wait.
			isStickyCand := waveSticky != nil && cand.Key.ID == waveSticky.KeyID
			queuedMs, releaseUpstream, qErr := e.acquireUpstreamSlot(attemptCtx, waveGroup, cand, isStickyCand, func() {
				updateFlow(func(f *domain.LiveRouteFlow) {
					if waveGroup != nil {
						f.GroupID = waveGroup.ID
						f.GroupName = waveGroup.Name
					}
					f.UpstreamID = cand.Upstream.ID
					f.UpstreamName = cand.Upstream.Name
					f.KeyID = cand.Key.ID
					f.KeyName = cand.Key.Name
					f.UpstreamModel = cand.UpstreamModel
					f.State = "queued"
					f.StatusSummary = "排队等待槽位"
				})
			})
			rec.QueuedMs = queuedMs

			if qErr != nil {
				close(doneWatch)
				attemptCancel()
				if errors.Is(qErr, context.Canceled) && (exec.IsCanceled() || ctx.Err() != nil) {
					if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
						rec.StatusCode = 499
						rec.ErrorClass = domain.ErrClassClientCanceled
					}
					rec.LatencyMs = queuedMs
					rec.GateVerdict = "canceled"
					rec.ErrorMessage = qErr.Error()
					recordAttempt(rec)
					return nil, qErr
				}
				if e.flow != nil {
					e.flow.RecordSystemEvent(domain.SystemEvent{
						ID:        fmt.Sprintf("queue-%d", time.Now().UnixNano()),
						Timestamp: time.Now().UTC(),
						Level:     "warn",
						Category:  "queue",
						Source:    cand.Key.Name,
						Message:   fmt.Sprintf("密钥 %s 排队未获取到槽位：%v", cand.Key.Name, qErr),
					})
				}
				ce := &ClassifiedError{
					Class:      domain.ErrClassRateLimit,
					StatusCode: http.StatusTooManyRequests,
					Retryable:  true,
					Message:    qErr.Error(),
					Cause:      qErr,
				}
				rec.StatusCode = ce.StatusCode
				rec.LatencyMs = queuedMs
				rec.ErrorClass = ce.Class
				rec.ErrorMessage = ce.Message
				recordAttempt(rec)
				return nil, ce
			}

			// Cleanup helper for failed / canceled attempts.
			transferred := false
			defer func() {
				close(doneWatch)
				if !transferred {
					attemptCancel()
					releaseUpstream()
				}
			}()

			// Notify live flow observer of active upstream attempt / switch / hedge.
			updateFlow(func(f *domain.LiveRouteFlow) {
				if waveGroup != nil {
					f.GroupID = waveGroup.ID
					f.GroupName = waveGroup.Name
				}
				f.UpstreamID = cand.Upstream.ID
				f.UpstreamName = cand.Upstream.Name
				f.KeyID = cand.Key.ID
				f.KeyName = cand.Key.Name
				f.UpstreamModel = cand.UpstreamModel
				f.StickyHit = res.CacheAffinityHit
				switch {
				case isHedgeBranch:
					f.State = "hedging"
					f.StatusSummary = "并发对冲竞速中"
				case attemptNum > 1 || attemptFallbackReason != "":
					f.State = "switched"
					f.Switched = true
					f.StatusSummary = "已无感切换上游"
				default:
					f.State = "in_flight"
					f.StatusSummary = "生成中"
				}
			})

			attemptStart := time.Now()
			paramOverrides, paramDeletes := effectiveParamOverrides(cand)
			headerOverrides, headerDeletes := effectiveHeaderOverrides(cand)

			// Proactive cross-key thinking signature / encrypted history sanitization.
			srcBody := req.RawBody
			alreadySanitized := false
			if (stickyMatch != nil && cand.Key.ID != stickyMatch.KeyID) || attemptNum > 1 {
				if sanitized, changed := protocol.SanitizeForeignSignatures(req.InboundProtocol, req.RawBody); changed {
					srcBody = sanitized
					alreadySanitized = true
					rec.SanitizedSignature = true
				}
			}

			// Many openai_responses (Codex) upstreams reject stream=false or return
			// non-standard non-stream JSON. Force stream=true upstream for non-stream
			// generation requests routed to openai_responses and synthesize JSON from SSE.
			synthesizeResponsesNonStream := !req.Stream && isGenerationOperation(req.Operation) && cand.Upstream.Protocol == domain.ProtocolOpenAIResponses
			upstreamStream := req.Stream || synthesizeResponsesNonStream

			buildOutBody := func(inputBody []byte) ([]byte, error) {
				var body []byte
				var err error
				if cand.Upstream.Protocol == req.InboundProtocol {
					body, err = protocol.RewriteModelPassthrough(inputBody, req.RequestedModel, cand.UpstreamModel)
					if err == nil && synthesizeResponsesNonStream {
						body, err = sjson.SetBytes(body, "stream", true)
					}
				} else {
					body, err = e.bridge.TranslateRequest(attemptCtx, req.InboundProtocol, cand.Upstream.Protocol, cand.UpstreamModel, inputBody, upstreamStream)
				}
				if err != nil {
					return nil, err
				}
				return protocol.ApplyParamOverrides(body, paramOverrides, paramDeletes)
			}

			outBody, prepErr := buildOutBody(srcBody)
			if prepErr != nil {
				ce := &ClassifiedError{
					Class:      domain.ErrClassClientInvalid,
					StatusCode: http.StatusBadRequest,
					Retryable:  false,
					Message:    prepErr.Error(),
					Cause:      prepErr,
				}
				rec.StatusCode = ce.StatusCode
				rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
				rec.ErrorClass = ce.Class
				rec.ErrorMessage = ce.Message
				recordAttempt(rec)
				return nil, ce
			}

			targetURL := protocol.BuildUpstreamURL(cand.Upstream, cand.UpstreamModel, req.Operation, upstreamStream)
			headers := protocol.BuildUpstreamHeaders(cand.Upstream, cand.Key.SecretPlain, req.Headers)
			protocol.ApplyHeaderOverrides(headers, headerOverrides, headerDeletes)

			sendOnce := func(payload []byte) (*http.Response, error) {
				client := e.pool.Get(cand.Upstream.ID, cand.Upstream.ProxyURL)
				httpReq := client.R().SetContext(attemptCtx).SetBodyBytes(payload)
				for k, vals := range headers {
					for _, v := range vals {
						httpReq.SetHeader(k, v)
					}
				}
				r, err := httpReq.Post(targetURL)
				if err != nil {
					if r != nil && r.Response != nil && r.Body != nil {
						_ = r.Body.Close()
					}
					return nil, err
				}
				if r == nil || r.Response == nil {
					return nil, errors.New("nil HTTP response from upstream")
				}
				return r.Response, nil
			}

			rawResp, err := sendOnce(outBody)
			if err != nil {
				if errors.Is(err, context.Canceled) && (exec.IsCanceled() || ctx.Err() != nil) {
					if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
						rec.StatusCode = 499
						rec.ErrorClass = domain.ErrClassClientCanceled
					}
					rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
					rec.GateVerdict = "canceled"
					rec.ErrorMessage = err.Error()
					recordAttempt(rec)
					return nil, err
				}
				ce := ClassifyTransportError(err)
				e.recordAttemptFailure(cand, req.Operation, ce, time.Since(attemptStart))
				rec.StatusCode = ce.StatusCode
				rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
				rec.ErrorClass = ce.Class
				rec.ErrorMessage = ce.Message
				rec.Forensics = BuildAttemptForensics(targetURL, headers, nil, []byte(err.Error()))
				recordAttempt(rec)
				return nil, ce
			}

			if rawResp.StatusCode != http.StatusOK {
				var errBody []byte
				if rawResp.Body != nil {
					errBody, _ = io.ReadAll(io.LimitReader(rawResp.Body, maxErrorBodyReadBytes))
					_ = rawResp.Body.Close()
				}

				// Reactive 1st-hop auto-sanitize retry when upstream rejects foreign signature / encrypted_content with 400.
				ce, matchedRule, ruleHandled := e.evaluateNon200(cand, req.Operation, rawResp.StatusCode, rawResp.Header, errBody, time.Since(attemptStart))
				if !ruleHandled && rawResp.StatusCode == http.StatusBadRequest && !alreadySanitized && looksLikeSignatureError(errBody, ce.Message) {
					if sanitized, changed := protocol.SanitizeForeignSignatures(req.InboundProtocol, req.RawBody); changed {
						if rebuilt, rbErr := buildOutBody(sanitized); rbErr == nil {
							outBody = rebuilt
							alreadySanitized = true
							rec.SanitizedSignature = true

							retryResp, retryErr := sendOnce(outBody)
							if retryErr != nil {
								if errors.Is(retryErr, context.Canceled) && (exec.IsCanceled() || ctx.Err() != nil) {
									if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
										rec.StatusCode = 499
										rec.ErrorClass = domain.ErrClassClientCanceled
									}
									rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
									rec.GateVerdict = "canceled"
									rec.ErrorMessage = retryErr.Error()
									recordAttempt(rec)
									return nil, retryErr
								}
								rce := ClassifyTransportError(retryErr)
								e.recordAttemptFailure(cand, req.Operation, rce, time.Since(attemptStart))
								rec.StatusCode = rce.StatusCode
								rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
								rec.ErrorClass = rce.Class
								rec.ErrorMessage = rce.Message
								rec.Forensics = BuildAttemptForensics(targetURL, headers, nil, []byte(retryErr.Error()))
								recordAttempt(rec)
								return nil, rce
							}
							if retryResp.StatusCode == http.StatusOK {
								rawResp = retryResp
								goto http200Ready
							}
							var retryErrBody []byte
							if retryResp.Body != nil {
								retryErrBody, _ = io.ReadAll(io.LimitReader(retryResp.Body, maxErrorBodyReadBytes))
								_ = retryResp.Body.Close()
							}
							rawResp = retryResp
							errBody = retryErrBody
							ce, matchedRule, ruleHandled = e.evaluateNon200(cand, req.Operation, rawResp.StatusCode, rawResp.Header, errBody, time.Since(attemptStart))
						}
					}
				}

				if !ruleHandled {
					e.recordAttemptFailure(cand, req.Operation, ce, time.Since(attemptStart))
				}
				rec.StatusCode = ce.StatusCode
				if rec.StatusCode == 0 {
					rec.StatusCode = rawResp.StatusCode
				}
				rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
				rec.ErrorClass = ce.Class
				rec.ErrorMessage = ce.Message
				rec.MatchedErrorRule = matchedRule
				rec.Forensics = BuildAttemptForensics(targetURL, headers, rawResp.Header, errBody)
				recordAttempt(rec)
				return nil, ce
			}

		http200Ready:
			// HTTP 200 received — run pre-commit ContentGate validation (INV-GATE-01..03).
			gateTimeout := firstContentTimeout
			if useHedge && !isHedgeBranch && idx+1 < len(ordered) {
				gateTimeout = firstContentTimeout * 2
			}

			if req.Stream {
				gs, gateErr := e.gate.OpenStream(attemptCtx, cand.Upstream.Protocol, rawResp.Body, rawResp.Header, gateTimeout, attemptStart)
				if gateErr != nil {
					if errors.Is(gateErr.Cause, context.Canceled) && (exec.IsCanceled() || ctx.Err() != nil) {
						if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
							rec.StatusCode = 499
							rec.ErrorClass = domain.ErrClassClientCanceled
						} else {
							rec.StatusCode = http.StatusOK
						}
						rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
						rec.GateVerdict = "canceled"
						rec.ErrorMessage = gateErr.Message
						recordAttempt(rec)
						return nil, gateErr.Cause
					}
					e.recordAttemptFailure(cand, req.Operation, gateErr, time.Since(attemptStart))
					rec.StatusCode = gateErr.StatusCode
					rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
					rec.GateVerdict = gateErr.GateVerdict
					rec.ErrorClass = gateErr.Class
					rec.ErrorMessage = gateErr.Message
					forensicBody := gateErr.Body
					if len(forensicBody) == 0 && gateErr.Message != "" {
						forensicBody = []byte(gateErr.Message)
					}
					rec.Forensics = BuildAttemptForensics(targetURL, headers, rawResp.Header, forensicBody)
					recordAttempt(rec)
					return nil, gateErr
				}

				passedGate.Store(true)
				transferred = true
				outcome := &attemptOutcome{
					attemptNum:     attemptNum,
					hedgedBranch:   isHedgeBranch,
					group:          waveGroup,
					cand:           cand,
					translatedReq:  outBody,
					stream:         gs,
					startTime:      attemptStart,
					rateReserved:   rateReserved,
					reservedTokens: reservedTokens,
					cleanup: func() {
						attemptCancel()
						releaseUpstream()
					},
				}
				registerOpened(outcome)

				rec.StatusCode = http.StatusOK
				rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
				rec.TTFTMs = gs.TTFT.Milliseconds()
				rec.GateVerdict = GateVerdictValid
				recordAttempt(rec)
				return outcome, nil
			}

			// Non-streaming HTTP 200 validation (or SSE-to-non-stream synthesis when
			// forcing stream=true against an openai_responses upstream).
			var gns *GatedNonStream
			var gateErr *ClassifiedError
			if synthesizeResponsesNonStream {
				gns, gateErr = e.gate.CollectResponsesStreamAsNonStream(attemptCtx, cand.Upstream.Protocol, rawResp.Body, rawResp.Header, req.Operation, gateTimeout, attemptStart)
			} else {
				gns, gateErr = e.gate.ValidateNonStream(attemptCtx, cand.Upstream.Protocol, rawResp.Body, rawResp.Header, req.Operation, gateTimeout, attemptStart)
			}
			if gateErr != nil {
				if errors.Is(gateErr.Cause, context.Canceled) && (exec.IsCanceled() || ctx.Err() != nil) {
					if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
						rec.StatusCode = 499
						rec.ErrorClass = domain.ErrClassClientCanceled
					} else {
						rec.StatusCode = http.StatusOK
					}
					rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
					rec.GateVerdict = "canceled"
					rec.ErrorMessage = gateErr.Message
					recordAttempt(rec)
					return nil, gateErr.Cause
				}
				e.recordAttemptFailure(cand, req.Operation, gateErr, time.Since(attemptStart))
				rec.StatusCode = gateErr.StatusCode
				rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
				rec.GateVerdict = gateErr.GateVerdict
				rec.ErrorClass = gateErr.Class
				rec.ErrorMessage = gateErr.Message
				forensicBody := gateErr.Body
				if len(forensicBody) == 0 && gateErr.Message != "" {
					forensicBody = []byte(gateErr.Message)
				}
				rec.Forensics = BuildAttemptForensics(targetURL, headers, rawResp.Header, forensicBody)
				recordAttempt(rec)
				return nil, gateErr
			}

			passedGate.Store(true)
			transferred = true
			outcome := &attemptOutcome{
				attemptNum:     attemptNum,
				hedgedBranch:   isHedgeBranch,
				group:          waveGroup,
				cand:           cand,
				translatedReq:  outBody,
				nonStream:      gns,
				startTime:      attemptStart,
				rateReserved:   rateReserved,
				reservedTokens: reservedTokens,
				cleanup: func() {
					attemptCancel()
					releaseUpstream()
				},
			}
			registerOpened(outcome)

			rec.StatusCode = http.StatusOK
			rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
			rec.TTFTMs = gns.TTFT.Milliseconds()
			rec.GateVerdict = GateVerdictValid
			recordAttempt(rec)
			return outcome, nil
		}

		// Build failsafe-go executor composing RetryPolicy (outer) and optional HedgePolicy (inner).
		rp := retrypolicy.NewBuilder[*attemptOutcome]().
			WithMaxAttempts(maxAttempts).
			WithBudget(e.budget).
			ReturnLastFailure().
			AbortIf(func(o *attemptOutcome, err error) bool {
				return isAbortError(err) || (err == nil && o != nil)
			}).
			HandleIf(func(o *attemptOutcome, err error) bool {
				return err != nil && !isAbortError(err)
			}).
			Build()

		var fexec failsafe.Executor[*attemptOutcome]
		if useHedge {
			hp := hedgepolicy.NewBuilderWithDelay[*attemptOutcome](firstContentTimeout).
				WithMaxHedges(1).
				WithBudget(e.budget).
				OnHedge(func(_ failsafe.ExecutionEvent[*attemptOutcome]) {
					hedgedAny.Store(true)
				}).
				CancelIf(func(o *attemptOutcome, err error) bool {
					if err == nil && o != nil {
						return true
					}
					if isAbortError(err) {
						return true
					}
					if err != nil && waveInflight.Load() == 0 {
						return true
					}
					return false
				}).
				Build()
			fexec = failsafe.With[*attemptOutcome](rp, hp).WithContext(ctx)
		} else {
			fexec = failsafe.With[*attemptOutcome](rp).WithContext(ctx)
		}

		wOutcome, wErr := fexec.GetWithExecution(attemptFn)
		return wOutcome, wErr, true
	}

	// 2. Execute Primary Wave + Dynamic Context Fallback / Group Spillover / Model Fallback.
	var (
		winner           *attemptOutcome
		execErr          error
		hadAnyCandidates bool
	)

	groupChain := e.resolveFallbackGroupChain(req.Group)
	tryContextJumpIn := func(originGroup *domain.RouteGroup, originModel string) (*attemptOutcome, error, bool) {
		ctxModel, ok := e.resolveContextFallbackModel(originGroup, originModel)
		if !ok {
			for _, g := range groupChain {
				if originGroup != nil && g.ID == originGroup.ID {
					continue
				}
				if m, found := e.resolveContextFallbackModel(g, originModel); found {
					ctxModel = m
					ok = true
					break
				}
			}
		}
		if !ok || ctxModel == "" {
			return nil, nil, false
		}

		searchGroups := groupChain
		if len(searchGroups) == 0 && originGroup != nil {
			searchGroups = []*domain.RouteGroup{originGroup}
		}
		var lastCtxErr error
		var anyCtxCands bool
		for idx, g := range searchGroups {
			reason := "context_exceeded"
			if idx > 0 {
				reason = "context_exceeded:group_spillover"
			}
			wOut, wErr, wHad := runWave(g, ctxModel, nil, reason, nil)
			if wHad {
				anyCtxCands = true
			}
			if wOut != nil {
				return wOut, nil, true
			}
			if wErr != nil && !errors.Is(wErr, errNoMoreCandidates) {
				lastCtxErr = wErr
			}
			if isHardStopError(wErr) {
				return nil, wErr, anyCtxCands
			}
		}
		return nil, lastCtxErr, anyCtxCands
	}

	// Primary wave
	winner, execErr, hadAnyCandidates = runWave(req.Group, req.RequestedModel, req.Candidates, "", stickyMatch)

	// If primary wave hit context_exceeded -> immediately jump into large-context fallback model!
	if winner == nil && isContextExceededError(execErr) {
		ctxWin, ctxErr, ctxHad := tryContextJumpIn(req.Group, req.RequestedModel)
		if ctxHad {
			hadAnyCandidates = true
		}
		if ctxWin != nil {
			winner = ctxWin
			execErr = nil
		} else if ctxErr != nil {
			execErr = ctxErr
		}
	} else if winner == nil && !isHardStopError(execErr) && req.Group != nil {
		// Cross-group spillover (preserving exact requested model first)
		if len(groupChain) > 1 {
			for _, fbGroup := range groupChain[1:] {
				if winner != nil {
					break
				}
				wOut, wErr, wHad := runWave(fbGroup, req.RequestedModel, nil, "group_spillover", nil)
				if wHad {
					hadAnyCandidates = true
				}
				if wOut != nil {
					winner = wOut
					execErr = nil
					break
				}
				if wErr != nil && !errors.Is(wErr, errNoMoreCandidates) {
					execErr = wErr
				}
				if isContextExceededError(wErr) {
					ctxWin, ctxErr, ctxHad := tryContextJumpIn(fbGroup, req.RequestedModel)
					if ctxHad {
						hadAnyCandidates = true
					}
					if ctxWin != nil {
						winner = ctxWin
						execErr = nil
					} else if ctxErr != nil {
						execErr = ctxErr
					}
					break
				}
				if isHardStopError(wErr) {
					break
				}
			}
		}

		// Cross-model fallback degradation (across primary group and spillover groups)
		if winner == nil && !isHardStopError(execErr) && !isContextExceededError(execErr) {
			fbModels := e.resolveFallbackModels(req.Group, req.RequestedModel)
			if len(fbModels) == 0 && len(groupChain) > 1 {
				for _, fbGroup := range groupChain[1:] {
					if ms := e.resolveFallbackModels(fbGroup, req.RequestedModel); len(ms) > 0 {
						fbModels = ms
						break
					}
				}
			}
			targetGroups := groupChain
			if len(targetGroups) == 0 {
				targetGroups = []*domain.RouteGroup{req.Group}
			}
			for _, fbModel := range fbModels {
				if winner != nil || isHardStopError(execErr) {
					break
				}
				for idx, g := range targetGroups {
					reason := "model_fallback"
					if idx > 0 {
						reason = "group_spillover:model_fallback"
					}
					wOut, wErr, wHad := runWave(g, fbModel, nil, reason, nil)
					if wHad {
						hadAnyCandidates = true
					}
					if wOut != nil {
						winner = wOut
						execErr = nil
						break
					}
					if wErr != nil && !errors.Is(wErr, errNoMoreCandidates) {
						execErr = wErr
					}
					if isHardStopError(wErr) {
						break
					}
				}
			}
		}
	}

	// Close any simultaneous non-winning opened branches immediately before committing winner.
	openedMu.Lock()
	for _, o := range openedOutcomes {
		if o != winner {
			o.Close()
		}
	}
	openedMu.Unlock()

	trailMu.Lock()
	if winner != nil {
		for i := range attemptTrail {
			if attemptTrail[i].Attempt == winner.attemptNum {
				attemptTrail[i].Won = true
				break
			}
		}
	}
	res.AttemptTrail = append([]domain.AttemptRecord(nil), attemptTrail...)
	trailMu.Unlock()

	res.ScoreTrace = allTraces
	res.Attempts = len(res.AttemptTrail)
	res.Hedged = hedgedAny.Load()

	// 3. Handle failure (nothing has been written to w yet!).
	if execErr != nil || winner == nil {
		backfillFailedRouteTarget(&res)
		if !hadAnyCandidates {
			if req.Operation == "count_tokens" {
				return e.respondOfflineCountTokens(w, req, res, reqStart)
			}
			res.StatusCode = http.StatusServiceUnavailable
			res.ErrorClass = domain.ErrClassServerOrTransport
			res.ErrorMessage = "no available upstream candidates"
			res.TotalMs = time.Since(reqStart).Milliseconds()
			protocol.WriteError(w, req.InboundProtocol, http.StatusServiceUnavailable, "service_unavailable", res.ErrorMessage)
			res.Committed = true
			res.Err = errors.New(res.ErrorMessage)
			return res
		}

		if req.Operation == "count_tokens" && !isClientInvalidError(execErr) && !isPassthroughStopError(execErr) {
			return e.respondOfflineCountTokens(w, req, res, reqStart)
		}

		res.TotalMs = time.Since(reqStart).Milliseconds()
		res.Err = execErr

		if errors.Is(execErr, context.Canceled) || (ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)) {
			res.StatusCode = 499
			res.ErrorClass = domain.ErrClassClientCanceled
			res.ErrorMessage = "client disconnected"
			return res
		}

		var ce *ClassifiedError
		if errors.As(execErr, &ce) {
			res.StatusCode = ce.StatusCode
			res.ErrorClass = ce.Class
			res.ErrorMessage = ce.Message
			if (ce.PassthroughStop || ce.Class == domain.ErrClassClientInvalid || ce.Class == domain.ErrClassContextExceeded) && len(ce.Body) > 0 {
				if ce.ContentType != "" {
					w.Header().Set("Content-Type", ce.ContentType)
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				status := ce.StatusCode
				if status < 400 {
					status = http.StatusBadRequest
				}
				res.StatusCode = status
				w.WriteHeader(status)
				_, _ = w.Write(ce.Body)
				res.Committed = true
				return res
			}
			status := ce.StatusCode
			if status < 400 || status == http.StatusOK {
				status = http.StatusBadGateway
			}
			res.StatusCode = status
			protocol.WriteError(w, req.InboundProtocol, status, string(ce.Class), ce.Message)
			res.Committed = true
			return res
		}

		if errors.Is(execErr, budget.ErrExceeded) {
			res.StatusCode = http.StatusServiceUnavailable
			res.ErrorClass = domain.ErrClassRateLimit
			res.ErrorMessage = "retry/hedge storm budget exceeded"
			protocol.WriteError(w, req.InboundProtocol, http.StatusServiceUnavailable, "overloaded_error", res.ErrorMessage)
			res.Committed = true
			return res
		}

		res.StatusCode = http.StatusBadGateway
		res.ErrorClass = domain.ErrClassServerOrTransport
		if execErr != nil {
			res.ErrorMessage = execErr.Error()
		} else {
			res.ErrorMessage = "all upstream attempts failed"
		}
		protocol.WriteError(w, req.InboundProtocol, http.StatusBadGateway, "upstream_error", res.ErrorMessage)
		res.Committed = true
		return res
	}

	// 4. Commit the single winning response to the downstream ResponseWriter.
	if winner.cand.GroupID != "" {
		res.GroupID = winner.cand.GroupID
	} else if winner.group != nil {
		res.GroupID = winner.group.ID
	}
	res.UpstreamProtocol = winner.cand.Upstream.Protocol
	res.IsPassthrough = winner.cand.Upstream.Protocol == req.InboundProtocol
	res.UpstreamModel = winner.cand.UpstreamModel
	res.UpstreamID = winner.cand.Upstream.ID
	res.UpstreamKeyID = winner.cand.Key.ID
	res.HedgeWon = res.Hedged && winner.attemptNum > 1
	res.StatusCode = http.StatusOK
	res.Committed = true

	var usage protocol.UsageInfo
	var ttft time.Duration
	var relayErr error

	if winner.stream != nil {
		ttft = winner.stream.TTFT
		usage, relayErr = winner.stream.CommitAndRelay(
			ctx,
			w,
			req.InboundProtocol,
			e.bridge,
			winner.cand.UpstreamModel,
			req.RawBody,
			winner.translatedReq,
		)
	} else if winner.nonStream != nil {
		ttft = winner.nonStream.TTFT
		usage = protocol.ExtractUsage(winner.cand.Upstream.Protocol, winner.nonStream.Body)

		outBytes := winner.nonStream.Body
		translationFailed := false
		if !res.IsPassthrough {
			translated, err := e.bridge.TranslateNonStreamResponse(
				ctx,
				winner.cand.Upstream.Protocol,
				req.InboundProtocol,
				winner.cand.UpstreamModel,
				req.RawBody,
				winner.translatedReq,
				winner.nonStream.Body,
			)
			if err != nil || len(translated) == 0 {
				if err == nil {
					err = fmt.Errorf("empty non-stream translation from %s to %s", winner.cand.Upstream.Protocol, req.InboundProtocol)
				}
				relayErr = err
				translationFailed = true
				res.StatusCode = http.StatusBadGateway
				res.ErrorClass = domain.ErrClassServerOrTransport
				res.ErrorMessage = err.Error()
				res.Err = err
				protocol.WriteError(w, req.InboundProtocol, http.StatusBadGateway, "translation_error", err.Error())
			} else {
				outBytes = translated
				usage.Merge(protocol.ExtractUsage(req.InboundProtocol, outBytes))
			}
		}

		if !translationFailed {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, writeErr := w.Write(outBytes)
			if relayErr == nil {
				relayErr = writeErr
			}
		}
	}

	// Ensure winner cleanup runs promptly (also covered by outer defer).
	winner.Close()

	endTime := time.Now()
	totalDur := endTime.Sub(reqStart)
	genDur := totalDur - ttft
	if genDur < 0 {
		genDur = 0
	}

	res.TTFTMs = ttft.Milliseconds()
	res.TotalMs = totalDur.Milliseconds()
	res.InputTokens = usage.InputTokens
	res.OutputTokens = usage.OutputTokens
	res.CacheReadTokens = usage.CacheReadTokens
	res.CacheWriteTokens = usage.CacheWriteTokens
	res.ResponseID = usage.ResponseID
	res.EstimatedCostUSD = candidateCostUSD(winner.cand, usage)
	res.Err = relayErr

	// Reconcile actual token usage against pre-reserved TPM estimate.
	if winner.cand.Key != nil {
		e.reconcileUpstreamTokens(winner.cand.Key.ID, winner.rateReserved, winner.reservedTokens, usage.InputTokens, usage.OutputTokens)
	}

	// Distinguish post-commit client cancellation (499) vs mid-stream upstream abort (stream_aborted).
	// Only classify as client_canceled when relayErr != nil; once the response/stream has been
	// completely delivered without error (relayErr == nil), a subsequent downstream connection close
	// cancelling r.Context() during cleanup is normal HTTP lifecycle, not a 499 cancellation.
	clientCanceled := relayErr != nil && (errors.Is(relayErr, context.Canceled) || (ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)))
	if clientCanceled {
		res.StatusCode = 499
		res.ErrorClass = domain.ErrClassClientCanceled
		res.ErrorMessage = "client canceled stream"
	} else if relayErr != nil && winner.stream != nil {
		res.ErrorClass = domain.ErrClassStreamAborted
		res.ErrorMessage = relayErr.Error()
		if e.health != nil {
			e.health.RecordFailure(winner.cand.Key.ID, winner.cand.UpstreamModel, domain.ErrClassServerOrTransport, http.StatusOK, 0, endTime)
		}
		if e.scheduler != nil {
			e.scheduler.Record(domain.Observation{
				UpstreamKeyID: winner.cand.Key.ID,
				Model:         winner.cand.UpstreamModel,
				Operation:     req.Operation,
				Success:       false,
				WasteSeconds:  totalDur.Seconds(),
				At:            endTime,
			})
		}
	}

	// 5. Record success observations to HealthProvider, SchedulerProvider, and SessionProvider.
	if relayErr == nil || clientCanceled {
		if e.health != nil {
			e.health.RecordSuccess(winner.cand.Key.ID, winner.cand.UpstreamModel, float64(ttft.Milliseconds()), endTime)
		}
		if e.scheduler != nil {
			e.scheduler.Record(domain.Observation{
				UpstreamKeyID:    winner.cand.Key.ID,
				UpstreamProtocol: candidateProtocol(winner.cand),
				Model:            winner.cand.UpstreamModel,
				Operation:        req.Operation,
				Success:          true,
				TTFTSeconds:      ttft.Seconds(),
				GenSeconds:       genDur.Seconds(),
				InputTokens:      usage.InputTokens,
				OutputTokens:     usage.OutputTokens,
				CacheReadTokens:  usage.CacheReadTokens,
				CacheWriteTokens: usage.CacheWriteTokens,
				At:               endTime,
			})
		}
		if e.session != nil {
			if (req.Group == nil || req.Group.StickyEnabled) && len(req.AffinityLookup.ChainFingerprints) > 0 {
				vendor := req.AffinityLookup.Vendor
				if vendor == "" {
					vendor = domain.VendorFromProtocol(winner.cand.Upstream.Protocol)
				}
				e.session.RecordAffinity(domain.AffinityRecord{
					ScopeID:           req.AffinityLookup.ScopeID,
					Vendor:            vendor,
					Model:             req.RequestedModel,
					UpstreamID:        winner.cand.Upstream.ID,
					UpstreamName:      winner.cand.Upstream.Name,
					KeyID:             winner.cand.Key.ID,
					KeyName:           winner.cand.Key.Name,
					ChainFingerprints: req.AffinityLookup.ChainFingerprints,
					ExtendedCache1h:   req.AffinityLookup.ExtendedCache1h,
				})
			}
			if req.InboundProtocol == domain.ProtocolOpenAIResponses && usage.ResponseID != "" {
				e.session.BindResponseOwner(
					usage.ResponseID,
					winner.cand.Upstream.ID,
					winner.cand.Upstream.Name,
					winner.cand.Key.ID,
					winner.cand.Key.Name,
					req.RequestedModel,
				)
			}
		}
	}

	return res
}

func (e *Engine) errorRules() []domain.ErrorRule {
	if ext, ok := e.routing.(domain.ExtendedRoutingProvider); ok {
		return ext.ErrorRules()
	}
	return nil
}

func (e *Engine) resolveFallbackGroupChain(primary *domain.RouteGroup) []*domain.RouteGroup {
	if primary == nil {
		return nil
	}
	if ext, ok := e.routing.(domain.ExtendedRoutingProvider); ok {
		chain := ext.ResolveFallbackGroupChain(primary)
		if len(chain) == 0 {
			return []*domain.RouteGroup{primary}
		}
		if chain[0] != nil && chain[0].ID == primary.ID {
			return chain
		}
		out := make([]*domain.RouteGroup, 0, len(chain)+1)
		out = append(out, primary)
		for _, g := range chain {
			if g != nil && g.ID != primary.ID {
				out = append(out, g)
			}
		}
		return out
	}
	return []*domain.RouteGroup{primary}
}

func (e *Engine) resolveContextFallbackModel(group *domain.RouteGroup, requestedModel string) (string, bool) {
	if group == nil || strings.TrimSpace(requestedModel) == "" {
		return "", false
	}
	if ext, ok := e.routing.(domain.ExtendedRoutingProvider); ok {
		return ext.ResolveContextFallbackModel(group, requestedModel)
	}
	if len(group.ContextFallbacks) > 0 {
		if fb, ok := group.ContextFallbacks[requestedModel]; ok {
			fb = strings.TrimSpace(fb)
			if fb != "" && fb != requestedModel {
				return fb, true
			}
		}
	}
	return "", false
}

func (e *Engine) resolveFallbackModels(group *domain.RouteGroup, requestedModel string) []string {
	if group == nil || strings.TrimSpace(requestedModel) == "" {
		return nil
	}
	if ext, ok := e.routing.(domain.ExtendedRoutingProvider); ok {
		return ext.ResolveFallbackModels(group, requestedModel)
	}
	if len(group.ModelFallbacks) > 0 {
		raw := group.ModelFallbacks[requestedModel]
		out := make([]string, 0, len(raw))
		seen := map[string]bool{requestedModel: true}
		for _, m := range raw {
			m = strings.TrimSpace(m)
			if m != "" && !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func (e *Engine) buildRateUsageSnapshot(candidates []domain.Candidate) map[string]domain.RateUsageSnapshot {
	if e.rateLimiter == nil || len(candidates) == 0 {
		return nil
	}
	var snap map[string]domain.RateUsageSnapshot
	for _, cand := range candidates {
		if cand.Key == nil {
			continue
		}
		if cand.Key.RPMLimit <= 0 && cand.Key.TPMLimit <= 0 {
			continue
		}
		if snap == nil {
			snap = make(map[string]domain.RateUsageSnapshot)
		}
		if _, exists := snap[cand.Key.ID]; !exists {
			snap[cand.Key.ID] = e.rateLimiter.Snapshot("upstream_key", cand.Key.ID, cand.Key.RPMLimit, cand.Key.TPMLimit)
		}
	}
	return snap
}

func (e *Engine) planCandidates(
	group *domain.RouteGroup,
	inbound domain.Protocol,
	requestedModel, operation string,
	candidates []domain.Candidate,
	sticky *domain.AffinityMatch,
	estTokens int,
	reqCaps []domain.Capability,
	seed string,
	now time.Time,
) ([]domain.Candidate, []domain.CandidateScoreTrace, bool, domain.RoutingStrategy) {
	if len(candidates) == 0 {
		return nil, nil, false, ""
	}
	if e.scheduler != nil {
		plan := e.scheduler.Plan(domain.PlanRequest{
			Group:                group,
			InboundProtocol:      inbound,
			RequestedModel:       requestedModel,
			Operation:            operation,
			Candidates:           candidates,
			Sticky:               sticky,
			EstimatedInputTokens: estTokens,
			RequiredCapabilities: reqCaps,
			RateUsage:            e.buildRateUsageSnapshot(candidates),
			Seed:                 seed,
			Now:                  now,
		})
		return plan.Ordered, plan.Traces, plan.StickyUsed, plan.EffectiveStrategy
	}

	// Standalone fallback without SchedulerProvider: still enforce capability filtering if configured.
	if len(reqCaps) == 0 {
		return candidates, nil, false, ""
	}
	filtered := make([]domain.Candidate, 0, len(candidates))
	for _, c := range candidates {
		if _, blocked := firstDisabledCapability(c, reqCaps); blocked {
			continue
		}
		filtered = append(filtered, c)
	}
	return filtered, nil, false, ""
}

func firstDisabledCapability(cand domain.Candidate, required []domain.Capability) (domain.Capability, bool) {
	if len(required) == 0 {
		return "", false
	}
	for _, req := range required {
		if cand.Upstream != nil {
			for _, dis := range cand.Upstream.DisabledCapabilities {
				if dis == req {
					return req, true
				}
			}
		}
		if cand.Key != nil {
			for _, dis := range cand.Key.DisabledCapabilities {
				if dis == req {
					return req, true
				}
			}
		}
	}
	return "", false
}

func (e *Engine) acquireUpstreamSlot(
	ctx context.Context,
	group *domain.RouteGroup,
	cand domain.Candidate,
	isSticky bool,
	onQueued func(),
) (queuedMs int64, release func(), err error) {
	if cand.Key == nil {
		return 0, func() {}, nil
	}
	effLimit := cand.Key.MaxConcurrency
	if e.health != nil {
		hv := e.health.Evaluate(cand.Key.ID, cand.UpstreamModel, cand.Key.MaxConcurrency, time.Now())
		if hv.EffectiveLimit > 0 {
			effLimit = hv.EffectiveLimit
		}
	}

	if e.queue != nil {
		opts := buildQueueOptions(group, isSticky)
		if onQueued != nil && e.inflight != nil && effLimit > 0 && e.inflight.ActiveUpstream(cand.Key.ID) >= effLimit {
			onQueued()
		}
		_, qMs, rel, qErr := e.queue.AcquireUpstreamWithQueue(ctx, cand.Key.ID, effLimit, opts)
		if qErr != nil {
			return qMs, func() {}, qErr
		}
		var once sync.Once
		return qMs, func() {
			once.Do(func() {
				if rel != nil {
					rel()
				}
			})
		}, nil
	}

	if e.inflight != nil {
		_, rel := e.inflight.TryAcquireUpstream(cand.Key.ID, effLimit)
		var once sync.Once
		return 0, func() {
			once.Do(func() {
				if rel != nil {
					rel()
				}
			})
		}, nil
	}

	return 0, func() {}, nil
}

func buildQueueOptions(group *domain.RouteGroup, isSticky bool) domain.QueueOptions {
	maxSize := defaultQueueMaxSize
	if group != nil && group.QueueMaxSize > 0 {
		maxSize = group.QueueMaxSize
	}

	if isSticky && group != nil && group.StickyWaitMs > 0 {
		return domain.QueueOptions{
			Policy:       domain.QueuePolicyBlock,
			MaxSize:      maxSize,
			Timeout:      time.Duration(group.StickyWaitMs) * time.Millisecond,
			IsStickyWait: true,
		}
	}

	policy := domain.QueuePolicyBlock
	timeout := defaultQueueTimeout
	if group != nil {
		if group.QueuePolicy != "" {
			policy = group.QueuePolicy
		}
		if group.QueueTimeoutMs > 0 {
			timeout = time.Duration(group.QueueTimeoutMs) * time.Millisecond
		} else if policy == domain.QueuePolicyReject {
			timeout = 0
		}
	}

	return domain.QueueOptions{
		Policy:       policy,
		MaxSize:      maxSize,
		Timeout:      timeout,
		IsStickyWait: false,
	}
}

func (e *Engine) evaluateNon200(
	cand domain.Candidate,
	operation string,
	statusCode int,
	respHeader http.Header,
	errBody []byte,
	dur time.Duration,
) (ce *ClassifiedError, matchedRuleName string, ruleHandled bool) {
	ce = ClassifyHTTPResponse(statusCode, respHeader, errBody)
	rules := e.errorRules()
	if len(rules) == 0 || cand.Upstream == nil {
		return ce, "", false
	}
	rule, matched := MatchErrorRule(rules, cand.Upstream.Protocol, cand.Upstream.ID, statusCode, errBody, ce.Message)
	if !matched || rule == nil {
		return ce, "", false
	}

	ruleName := strings.TrimSpace(rule.Name)
	if ruleName == "" {
		ruleName = rule.ID
	}
	ce.MatchedRule = ruleName

	switch rule.Action {
	case domain.ErrorActionPassthroughStop:
		ce.PassthroughStop = true
		ce.Retryable = false
		if rule.OverrideStatusCode > 0 {
			ce.StatusCode = rule.OverrideStatusCode
		}
		return ce, ruleName, true

	case domain.ErrorActionRetrySwitch:
		ce.Retryable = true
		return ce, ruleName, true

	case domain.ErrorActionCooldownKey:
		ce.Class = domain.ErrClassRateLimit
		ce.Retryable = true
		if rule.CooldownSeconds > 0 {
			ce.RetryAfter = time.Duration(rule.CooldownSeconds) * time.Second
		}
		e.recordAttemptFailure(cand, operation, ce, dur)
		return ce, ruleName, true

	case domain.ErrorActionBlockModel:
		ce.Class = domain.ErrClassModelUnavailable
		ce.Retryable = true
		e.recordAttemptFailure(cand, operation, ce, dur)
		return ce, ruleName, true

	case domain.ErrorActionContextExceeded:
		ce.Class = domain.ErrClassContextExceeded
		ce.Retryable = false
		return ce, ruleName, true

	default:
		return ce, ruleName, false
	}
}

func (e *Engine) recordAttemptFailure(cand domain.Candidate, operation string, ce *ClassifiedError, dur time.Duration) {
	if ce == nil || ce.Class == domain.ErrClassClientInvalid || ce.Class == domain.ErrClassContextExceeded || ce.PassthroughStop {
		return
	}
	now := time.Now()
	if e.health != nil && cand.Key != nil {
		e.health.RecordFailure(cand.Key.ID, cand.UpstreamModel, ce.Class, ce.StatusCode, ce.RetryAfter, now)
	}
	if e.scheduler != nil && cand.Key != nil {
		e.scheduler.Record(domain.Observation{
			UpstreamKeyID: cand.Key.ID,
			Model:         cand.UpstreamModel,
			Operation:     operation,
			Success:       false,
			WasteSeconds:  dur.Seconds(),
			At:            now,
		})
	}
}

func effectiveParamOverrides(cand domain.Candidate) (map[string]any, []string) {
	var upOv map[string]any
	var upDel []string
	if cand.Upstream != nil {
		upOv = cand.Upstream.ParamOverrides
		upDel = cand.Upstream.ParamDeletes
	}
	if len(upOv) == 0 && len(cand.ParamOverrides) == 0 && len(upDel) == 0 && len(cand.ParamDeletes) == 0 {
		return nil, nil
	}

	var mergedOv map[string]any
	if len(upOv) > 0 || len(cand.ParamOverrides) > 0 {
		mergedOv = make(map[string]any, len(upOv)+len(cand.ParamOverrides))
		for k, v := range upOv {
			mergedOv[k] = v
		}
		for k, v := range cand.ParamOverrides {
			mergedOv[k] = v
		}
	}

	mergedDel := mergeStringSet(upDel, cand.ParamDeletes)
	return mergedOv, mergedDel
}

func effectiveHeaderOverrides(cand domain.Candidate) (map[string]string, []string) {
	var upOv map[string]string
	var upDel []string
	if cand.Upstream != nil {
		upOv = cand.Upstream.HeaderOverrides
		upDel = cand.Upstream.HeaderDeletes
	}
	if len(upOv) == 0 && len(cand.HeaderOverrides) == 0 && len(upDel) == 0 && len(cand.HeaderDeletes) == 0 {
		return nil, nil
	}

	var mergedOv map[string]string
	if len(upOv) > 0 || len(cand.HeaderOverrides) > 0 {
		mergedOv = make(map[string]string, len(upOv)+len(cand.HeaderOverrides))
		for k, v := range upOv {
			mergedOv[k] = v
		}
		for k, v := range cand.HeaderOverrides {
			mergedOv[k] = v
		}
	}

	mergedDel := mergeStringSet(upDel, cand.HeaderDeletes)
	return mergedOv, mergedDel
}

func mergeStringSet(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make([]string, 0, len(a)+len(b))
	seen := make(map[string]struct{}, len(a)+len(b))
	for _, s := range a {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range b {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func looksLikeSignatureError(body []byte, msg string) bool {
	lower := strings.ToLower(msg + " " + string(body))
	for _, kw := range []string{
		"signature",
		"encrypted_content",
		"redacted_thinking",
		"previous_response_id",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func waveKey(g *domain.RouteGroup, model string) string {
	gid := ""
	if g != nil {
		gid = g.ID
	}
	return gid + "\x00" + model
}

func (e *Engine) respondOfflineCountTokens(w http.ResponseWriter, req domain.ExecRequest, res domain.ExecResult, start time.Time) domain.ExecResult {
	count := protocol.CountTokensOffline(req.RawBody)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if req.InboundProtocol == domain.ProtocolGemini {
		_, _ = fmt.Fprintf(w, `{"totalTokens":%d}`, count)
	} else {
		_, _ = fmt.Fprintf(w, `{"input_tokens":%d}`, count)
	}
	res.StatusCode = http.StatusOK
	res.InputTokens = int64(count)
	res.TotalMs = time.Since(start).Milliseconds()
	res.Committed = true
	res.Err = nil
	return res
}

func isAbortError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errNoMoreCandidates) || errors.Is(err, context.Canceled) {
		return true
	}
	var ce *ClassifiedError
	if errors.As(err, &ce) && !ce.Retryable {
		return true
	}
	return false
}

func isHardStopError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, budget.ErrExceeded) {
		return true
	}
	var ce *ClassifiedError
	if errors.As(err, &ce) {
		if ce.PassthroughStop || ce.Class == domain.ErrClassClientInvalid {
			return true
		}
	}
	return false
}

func isClientInvalidError(err error) bool {
	var ce *ClassifiedError
	return errors.As(err, &ce) && ce.Class == domain.ErrClassClientInvalid
}

func isPassthroughStopError(err error) bool {
	var ce *ClassifiedError
	return errors.As(err, &ce) && ce.PassthroughStop
}

func isContextExceededError(err error) bool {
	var ce *ClassifiedError
	return errors.As(err, &ce) && ce.Class == domain.ErrClassContextExceeded
}

func isGenerationOperation(op string) bool {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "messages", "chat", "responses", "generate":
		return true
	default:
		return false
	}
}

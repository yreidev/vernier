package executor

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/protocol"
)

const (
	realtimeWSDialTimeout    = 15 * time.Second
	realtimeWSReadLimitBytes = 16 << 20 // 16 MiB to support base64 PCM audio chunks
	defaultOpenAIRealtimeVer = "realtime=v1"
)

// ProxyRealtimeWS upgrades an inbound client WebSocket request using github.com/coder/websocket,
// selects an upstream candidate via SchedulerProvider, dials wss://.../v1/realtime?model=<upstreamModel>
// through an http.Transport honoring Upstream.ProxyURL with upstream auth and OpenAI-Beta: realtime=v1,
// holds the upstream Inflight lease until either side disconnects, copies text/binary frames
// bidirectionally and concurrently, and reports lifecycle updates to FlowObserver.
func (e *Engine) ProxyRealtimeWS(ctx context.Context, w http.ResponseWriter, r *http.Request, req RawExecRequest) (res ExecResult) {
	reqStart := time.Now()
	if req.InboundProtocol == "" {
		req.InboundProtocol = domain.ProtocolOpenAIChat
	}
	if req.Operation == "" {
		req.Operation = "realtime"
	}

	res = ExecResult{
		ClientAgent:     req.ClientAgent,
		Operation:       req.Operation,
		InboundProtocol: req.InboundProtocol,
		RequestedModel:  req.RequestedModel,
	}
	if req.Group != nil {
		res.GroupID = req.Group.ID
		res.RoutingStrategy = req.Group.RoutingStrategy
	}

	// FlowObserver setup.
	flowID := strings.TrimSpace(req.RequestID)
	if flowID == "" && e.flow != nil {
		flowID = fmt.Sprintf("ws-%d", reqStart.UnixNano())
	}
	var flowMu sync.Mutex
	curFlow := domain.LiveRouteFlow{
		RequestID:       flowID,
		ClientAgent:     req.ClientAgent,
		InboundProtocol: req.InboundProtocol,
		Operation:       req.Operation,
		RequestedModel:  req.RequestedModel,
		State:           "in_flight",
		StartedAt:       reqStart,
		UpdatedAt:       reqStart,
	}
	if req.ClientKey != nil {
		curFlow.ClientKeyID = req.ClientKey.ID
		curFlow.ClientKeyName = req.ClientKey.Name
	}
	if req.Group != nil {
		curFlow.GroupID = req.Group.ID
		curFlow.GroupName = req.Group.Name
	}
	if e.flow != nil {
		e.flow.OnRequestStart(curFlow)
		defer func() {
			flowMu.Lock()
			finalFlow := curFlow
			flowMu.Unlock()
			now := time.Now()
			finalFlow.UpdatedAt = now
			finalFlow.ElapsedMs = now.Sub(reqStart).Milliseconds()
			finalFlow.StatusCode = res.StatusCode
			finalFlow.TTFTMs = res.TTFTMs
			if res.GroupID != "" {
				finalFlow.GroupID = res.GroupID
			}
			if res.UpstreamID != "" {
				finalFlow.UpstreamID = res.UpstreamID
			}
			if res.UpstreamKeyID != "" {
				finalFlow.KeyID = res.UpstreamKeyID
			}
			if res.UpstreamModel != "" {
				finalFlow.UpstreamModel = res.UpstreamModel
			}
			if res.Attempts > 1 {
				finalFlow.Switched = true
			}
			switch {
			case res.StatusCode == 499 || res.ErrorClass == domain.ErrClassClientCanceled:
				finalFlow.State = "canceled"
				finalFlow.StatusSummary = "499 · 实时会话已取消"
			case res.StatusCode >= 200 && res.StatusCode < 400 && res.ErrorClass == "":
				finalFlow.State = "completed"
				finalFlow.StatusSummary = fmt.Sprintf("WS · 持续 %dms", finalFlow.ElapsedMs)
			default:
				finalFlow.State = "error"
				finalFlow.StatusSummary = fmt.Sprintf("%d · %s", res.StatusCode, res.ErrorClass)
			}
			e.flow.OnRequestFinish(finalFlow)
		}()
	}

	updateFlow := func(fn func(*domain.LiveRouteFlow)) {
		if e.flow == nil {
			return
		}
		flowMu.Lock()
		fn(&curFlow)
		curFlow.UpdatedAt = time.Now()
		curFlow.ElapsedMs = curFlow.UpdatedAt.Sub(reqStart).Milliseconds()
		snap := curFlow
		flowMu.Unlock()
		e.flow.OnRequestUpdate(snap)
	}

	// Optional downstream ClientKey concurrency lease.
	if req.ManageClientLease && req.ClientKey != nil && req.ClientKey.MaxConcurrency > 0 && e.inflight != nil {
		ok, releaseClient := e.inflight.TryAcquireClient(req.ClientKey.ID, req.ClientKey.MaxConcurrency)
		if !ok {
			res.StatusCode = http.StatusTooManyRequests
			res.ErrorClass = domain.ErrClassRateLimit
			res.ErrorMessage = "client key max concurrency exceeded"
			res.RejectStage = "client_concurrency"
			res.TotalMs = time.Since(reqStart).Milliseconds()
			writeGatewayError(w, req.InboundProtocol, http.StatusTooManyRequests, "rate_limit_error", res.ErrorMessage)
			res.Committed = true
			res.Err = errors.New(res.ErrorMessage)
			return res
		}
		defer releaseClient()
	}

	// Plan candidate waves across primary + spillover groups BEFORE upgrading client connection
	// so we can return a clean HTTP 503 if zero candidates exist.
	type wsPlannedWave struct {
		group          *domain.RouteGroup
		ordered        []domain.Candidate
		fallbackReason string
	}

	groupChain := e.resolveFallbackGroupChain(req.Group)
	var plannedWaves []wsPlannedWave
	primaryPlanSet := false

	appendPlanned := func(g *domain.RouteGroup, pre []domain.Candidate, fbReason string) {
		cands := pre
		if len(cands) == 0 && e.routing != nil && g != nil {
			cands = e.routing.ResolveCandidates(g, req.RequestedModel, req.InboundProtocol)
		}
		ordered, traces, _, effStrategy := e.planCandidates(
			g,
			req.InboundProtocol,
			req.RequestedModel,
			req.Operation,
			cands,
			nil,
			req.EstimatedInputTokens,
			nil,
			req.Seed,
			time.Now(),
		)
		if len(traces) > 0 {
			res.ScoreTrace = append(res.ScoreTrace, traces...)
		}
		if !primaryPlanSet && len(ordered) > 0 {
			primaryPlanSet = true
			if effStrategy != "" {
				res.RoutingStrategy = effStrategy
			}
		}
		if len(ordered) > 0 {
			plannedWaves = append(plannedWaves, wsPlannedWave{
				group:          g,
				ordered:        ordered,
				fallbackReason: fbReason,
			})
		}
	}

	if len(groupChain) > 0 {
		for idx, g := range groupChain {
			if idx == 0 {
				appendPlanned(g, req.Candidates, "")
			} else {
				appendPlanned(g, nil, "group_spillover")
			}
		}
	} else {
		appendPlanned(req.Group, req.Candidates, "")
	}

	if len(plannedWaves) == 0 {
		res.StatusCode = http.StatusServiceUnavailable
		res.ErrorClass = domain.ErrClassServerOrTransport
		res.ErrorMessage = "no available upstream candidates for realtime websocket"
		res.TotalMs = time.Since(reqStart).Milliseconds()
		writeGatewayError(w, req.InboundProtocol, http.StatusServiceUnavailable, "service_unavailable", res.ErrorMessage)
		res.Committed = true
		res.Err = errors.New(res.ErrorMessage)
		return res
	}

	// Upgrade inbound client connection to WebSocket.
	clientSubprotocols := parseWebSocketSubprotocols(r.Header)
	clientConn, acceptErr := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
		Subprotocols:       clientSubprotocols,
	})
	if acceptErr != nil {
		res.StatusCode = http.StatusBadRequest
		res.ErrorClass = domain.ErrClassClientInvalid
		res.ErrorMessage = fmt.Sprintf("websocket accept failed: %v", acceptErr)
		res.TotalMs = time.Since(reqStart).Milliseconds()
		res.Err = acceptErr
		return res
	}
	clientConn.SetReadLimit(realtimeWSReadLimitBytes)
	res.Committed = true

	// Merge query params (caller-supplied req.Query or r.URL.Query()).
	inboundQuery := req.Query
	if len(inboundQuery) == 0 && r != nil && r.URL != nil {
		inboundQuery = r.URL.Query()
	}
	inboundHeaders := req.Headers
	if inboundHeaders == nil && r != nil {
		inboundHeaders = r.Header
	}
	upstreamSubprotocols := filterSafeUpstreamSubprotocols(clientSubprotocols)

	// Dial upstream candidates with automatic failover.
	var (
		attemptNum   int
		upConn       *websocket.Conn
		winCand      domain.Candidate
		winGroupID   string
		winRelease   func()
		winRateRes   bool
		winResTokens int
		winDialTTFT  time.Duration
		lastDialErr  error
		stopDial     bool
	)

	for _, wv := range plannedWaves {
		maxSwitches := defaultMaxSwitches
		if wv.group != nil && wv.group.MaxSwitches >= 0 {
			maxSwitches = wv.group.MaxSwitches
		}
		maxAttempts := maxSwitches + 1
		if maxAttempts > len(wv.ordered) {
			maxAttempts = len(wv.ordered)
		}
		if maxAttempts < 1 {
			maxAttempts = 1
		}

		for i := 0; i < maxAttempts; i++ {
			cand := wv.ordered[i]
			if cand.Upstream == nil || cand.Key == nil {
				continue
			}

			attemptNum++
			attemptGroupID := cand.GroupID
			if attemptGroupID == "" && wv.group != nil {
				attemptGroupID = wv.group.ID
			}
			fbReason := cand.FallbackReason
			if fbReason == "" {
				fbReason = wv.fallbackReason
			}

			rec := domain.AttemptRecord{
				Attempt:        attemptNum,
				GroupID:        attemptGroupID,
				UpstreamID:     cand.Upstream.ID,
				UpstreamName:   cand.Upstream.Name,
				KeyID:          cand.Key.ID,
				KeyName:        cand.Key.Name,
				UpstreamModel:  cand.UpstreamModel,
				FallbackReason: fbReason,
			}

			// RPM/TPM reservation.
			var rateReserved bool
			var reservedTokens int
			if e.rateLimiter != nil && (cand.Key.RPMLimit > 0 || cand.Key.TPMLimit > 0) {
				estTok := req.EstimatedInputTokens
				if estTok < 0 {
					estTok = 0
				}
				ok, reason := e.rateLimiter.TryReserve("upstream_key", cand.Key.ID, cand.Key.RPMLimit, cand.Key.TPMLimit, estTok)
				if !ok {
					ce := &ClassifiedError{
						Class:      domain.ErrClassRateLimit,
						StatusCode: http.StatusTooManyRequests,
						Retryable:  true,
						Message:    reason,
					}
					rec.StatusCode = ce.StatusCode
					rec.ErrorClass = ce.Class
					rec.ErrorMessage = ce.Message
					res.AttemptTrail = append(res.AttemptTrail, rec)
					lastDialErr = ce
					continue
				}
				rateReserved = true
				reservedTokens = estTok
			}

			// Acquire upstream Inflight lease — held for the entire WS session once connected.
			queuedMs, releaseUpstream, qErr := e.acquireUpstreamSlot(ctx, wv.group, cand, false, func() {
				updateFlow(func(f *domain.LiveRouteFlow) {
					if wv.group != nil {
						f.GroupID = wv.group.ID
						f.GroupName = wv.group.Name
					}
					f.UpstreamID = cand.Upstream.ID
					f.UpstreamName = cand.Upstream.Name
					f.KeyID = cand.Key.ID
					f.KeyName = cand.Key.Name
					f.UpstreamModel = cand.UpstreamModel
					f.State = "queued"
					f.StatusSummary = "排队等待实时槽位"
				})
			})
			rec.QueuedMs = queuedMs
			if qErr != nil {
				if errors.Is(qErr, context.Canceled) || (ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)) {
					rec.StatusCode = 499
					rec.ErrorClass = domain.ErrClassClientCanceled
					rec.LatencyMs = queuedMs
					rec.ErrorMessage = qErr.Error()
					res.AttemptTrail = append(res.AttemptTrail, rec)
					lastDialErr = context.Canceled
					stopDial = true
					break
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
				res.AttemptTrail = append(res.AttemptTrail, rec)
				lastDialErr = ce
				continue
			}

			updateFlow(func(f *domain.LiveRouteFlow) {
				if wv.group != nil {
					f.GroupID = wv.group.ID
					f.GroupName = wv.group.Name
				}
				f.UpstreamID = cand.Upstream.ID
				f.UpstreamName = cand.Upstream.Name
				f.KeyID = cand.Key.ID
				f.KeyName = cand.Key.Name
				f.UpstreamModel = cand.UpstreamModel
				if attemptNum > 1 || fbReason != "" {
					f.State = "switched"
					f.Switched = true
					f.StatusSummary = "切换上游实时连接"
				} else {
					f.State = "in_flight"
					f.StatusSummary = "建立实时连接中"
				}
			})

			attemptStart := time.Now()
			targetURL := buildRealtimeUpstreamURL(cand.Upstream, cand.UpstreamModel, inboundQuery)
			headers := protocol.BuildUpstreamHeaders(cand.Upstream, cand.Key.SecretPlain, inboundHeaders)
			headers.Del("Content-Type")
			if beta := strings.TrimSpace(inboundHeaders.Get("OpenAI-Beta")); beta != "" {
				headers.Set("OpenAI-Beta", beta)
			} else if headers.Get("OpenAI-Beta") == "" {
				headers.Set("OpenAI-Beta", defaultOpenAIRealtimeVer)
			}
			headerOverrides, headerDeletes := effectiveHeaderOverrides(cand)
			protocol.ApplyHeaderOverrides(headers, headerOverrides, headerDeletes)

			httpClient, transportErr := buildWSDialHTTPClient(cand.Upstream.ProxyURL)
			if transportErr != nil {
				releaseUpstream()
				ce := ClassifyTransportError(transportErr)
				e.recordAttemptFailure(cand, req.Operation, ce, time.Since(attemptStart))
				rec.StatusCode = ce.StatusCode
				rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
				rec.ErrorClass = ce.Class
				rec.ErrorMessage = ce.Message
				rec.Forensics = BuildAttemptForensics(targetURL, headers, nil, []byte(transportErr.Error()))
				res.AttemptTrail = append(res.AttemptTrail, rec)
				lastDialErr = ce
				continue
			}

			dialCtx, dialCancel := context.WithTimeout(ctx, realtimeWSDialTimeout)
			conn, upResp, dialErr := websocket.Dial(dialCtx, targetURL, &websocket.DialOptions{
				HTTPClient:   httpClient,
				HTTPHeader:   headers,
				Subprotocols: upstreamSubprotocols,
			})
			dialCancel()
			httpClient.CloseIdleConnections()

			if dialErr != nil {
				releaseUpstream()
				if errors.Is(dialErr, context.Canceled) || (ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)) {
					rec.StatusCode = 499
					rec.ErrorClass = domain.ErrClassClientCanceled
					rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
					rec.ErrorMessage = dialErr.Error()
					res.AttemptTrail = append(res.AttemptTrail, rec)
					lastDialErr = context.Canceled
					stopDial = true
					break
				}

				var errBody []byte
				var respHdr http.Header
				var ce *ClassifiedError
				var matchedRule string
				var ruleHandled bool

				if upResp != nil {
					respHdr = upResp.Header
					if upResp.Body != nil {
						errBody, _ = io.ReadAll(io.LimitReader(upResp.Body, 4096))
					}
					ce, matchedRule, ruleHandled = e.evaluateNon200(cand, req.Operation, upResp.StatusCode, respHdr, errBody, time.Since(attemptStart))
				} else {
					ce = ClassifyTransportError(dialErr)
					errBody = []byte(dialErr.Error())
				}
				if !ruleHandled {
					e.recordAttemptFailure(cand, req.Operation, ce, time.Since(attemptStart))
				}

				rec.StatusCode = ce.StatusCode
				if rec.StatusCode == 0 && upResp != nil {
					rec.StatusCode = upResp.StatusCode
				}
				rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
				rec.ErrorClass = ce.Class
				rec.ErrorMessage = ce.Message
				rec.MatchedErrorRule = matchedRule
				rec.Forensics = BuildAttemptForensics(targetURL, headers, respHdr, errBody)
				res.AttemptTrail = append(res.AttemptTrail, rec)
				lastDialErr = ce
				if !ce.Retryable {
					stopDial = true
					break
				}
				continue
			}

			// Connected to upstream Realtime WS!
			conn.SetReadLimit(realtimeWSReadLimitBytes)
			winDialTTFT = time.Since(attemptStart)
			upConn = conn
			winCand = cand
			winGroupID = attemptGroupID
			winRelease = releaseUpstream
			winRateRes = rateReserved
			winResTokens = reservedTokens

			rec.StatusCode = http.StatusSwitchingProtocols
			rec.LatencyMs = queuedMs + winDialTTFT.Milliseconds()
			rec.TTFTMs = winDialTTFT.Milliseconds()
			rec.GateVerdict = GateVerdictValid
			rec.Won = true
			res.AttemptTrail = append(res.AttemptTrail, rec)
			break
		}

		if upConn != nil || stopDial {
			break
		}
	}

	if upConn == nil {
		_ = clientConn.Close(websocket.StatusTryAgainLater, "upstream realtime connection unavailable")
		res.Attempts = len(res.AttemptTrail)
		res.TotalMs = time.Since(reqStart).Milliseconds()
		res.Err = lastDialErr
		backfillFailedRouteTarget(&res)

		if errors.Is(lastDialErr, context.Canceled) || (ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)) {
			res.StatusCode = 499
			res.ErrorClass = domain.ErrClassClientCanceled
			res.ErrorMessage = "client disconnected"
			return res
		}
		var ce *ClassifiedError
		if errors.As(lastDialErr, &ce) {
			status := ce.StatusCode
			if status < 400 {
				status = http.StatusBadGateway
			}
			res.StatusCode = status
			res.ErrorClass = ce.Class
			res.ErrorMessage = ce.Message
			return res
		}
		res.StatusCode = http.StatusBadGateway
		res.ErrorClass = domain.ErrClassServerOrTransport
		if lastDialErr != nil {
			res.ErrorMessage = lastDialErr.Error()
		} else {
			res.ErrorMessage = "failed to connect to upstream realtime endpoint"
		}
		return res
	}

	// Hold upstream Inflight lease strictly until both connections close and relay goroutines finish.
	defer winRelease()

	res.GroupID = winGroupID
	res.UpstreamProtocol = winCand.Upstream.Protocol
	res.IsPassthrough = true
	res.UpstreamModel = winCand.UpstreamModel
	res.UpstreamID = winCand.Upstream.ID
	res.UpstreamKeyID = winCand.Key.ID
	res.Attempts = len(res.AttemptTrail)
	res.TTFTMs = winDialTTFT.Milliseconds()

	updateFlow(func(f *domain.LiveRouteFlow) {
		f.GroupID = winGroupID
		f.UpstreamID = winCand.Upstream.ID
		f.UpstreamName = winCand.Upstream.Name
		f.KeyID = winCand.Key.ID
		f.KeyName = winCand.Key.Name
		f.UpstreamModel = winCand.UpstreamModel
		f.StatusCode = http.StatusSwitchingProtocols
		f.TTFTMs = winDialTTFT.Milliseconds()
		f.State = "in_flight"
		f.StatusSummary = "实时语音双向通道活跃"
	})

	// Bidirectional concurrent copy of text & binary WebSocket frames.
	relayCtx, relayCancel := context.WithCancel(ctx)
	defer relayCancel()

	var (
		usageMu sync.Mutex
		usage   protocol.UsageInfo
	)

	type sideResult struct {
		side string // "client" | "upstream"
		err  error
	}
	doneCh := make(chan sideResult, 2)
	var wg sync.WaitGroup
	wg.Add(2)

	// Client -> Upstream
	go func() {
		defer wg.Done()
		for {
			msgType, data, err := clientConn.Read(relayCtx)
			if err != nil {
				doneCh <- sideResult{side: "client", err: err}
				return
			}
			if err := upConn.Write(relayCtx, msgType, data); err != nil {
				doneCh <- sideResult{side: "upstream", err: err}
				return
			}
		}
	}()

	// Upstream -> Client (with lightweight usage parsing on text response.done events)
	go func() {
		defer wg.Done()
		for {
			msgType, data, err := upConn.Read(relayCtx)
			if err != nil {
				doneCh <- sideResult{side: "upstream", err: err}
				return
			}
			if msgType == websocket.MessageText {
				if u := extractRealtimeUsage(data); u.InputTokens > 0 || u.OutputTokens > 0 || u.CacheReadTokens > 0 {
					usageMu.Lock()
					usage.InputTokens += u.InputTokens
					usage.OutputTokens += u.OutputTokens
					usage.CacheReadTokens += u.CacheReadTokens
					usageMu.Unlock()
				}
			}
			if err := clientConn.Write(relayCtx, msgType, data); err != nil {
				doneCh <- sideResult{side: "client", err: err}
				return
			}
		}
	}()

	// Wait until either side closes or errors, then tear down both cleanly.
	first := <-doneCh
	closeCode := websocket.CloseStatus(first.err)
	if closeCode == websocket.StatusNormalClosure || closeCode == websocket.StatusGoingAway {
		if first.side == "client" {
			_ = upConn.Close(closeCode, "client closed")
		} else {
			_ = clientConn.Close(closeCode, "upstream closed")
		}
	}
	relayCancel()
	_ = clientConn.CloseNow()
	_ = upConn.CloseNow()
	wg.Wait()

	endTime := time.Now()
	totalDur := endTime.Sub(reqStart)

	usageMu.Lock()
	finalUsage := usage
	usageMu.Unlock()

	res.TotalMs = totalDur.Milliseconds()
	res.InputTokens = finalUsage.InputTokens
	res.OutputTokens = finalUsage.OutputTokens
	res.CacheReadTokens = finalUsage.CacheReadTokens
	res.EstimatedCostUSD = estimateCostUSD(winCand, finalUsage)

	if e.rateLimiter != nil && winRateRes {
		actualTokens := int(finalUsage.InputTokens + finalUsage.OutputTokens)
		if actualTokens > 0 && actualTokens != winResTokens {
			e.rateLimiter.ReconcileTokens("upstream_key", winCand.Key.ID, actualTokens-winResTokens)
		}
	}

	isNormalClose := closeCode == websocket.StatusNormalClosure || closeCode == websocket.StatusGoingAway
	clientCanceled := ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)

	switch {
	case isNormalClose || first.side == "client" && closeCode != -1:
		res.StatusCode = http.StatusOK
	case clientCanceled:
		res.StatusCode = 499
		res.ErrorClass = domain.ErrClassClientCanceled
		res.ErrorMessage = "client canceled realtime session"
		res.Err = context.Canceled
	case first.side == "upstream" && !isNormalClose && first.err != nil:
		res.StatusCode = http.StatusOK
		res.ErrorClass = domain.ErrClassStreamAborted
		res.ErrorMessage = first.err.Error()
		res.Err = first.err
	default:
		res.StatusCode = http.StatusOK
	}

	if res.ErrorClass == "" || res.ErrorClass == domain.ErrClassClientCanceled {
		if e.health != nil {
			e.health.RecordSuccess(winCand.Key.ID, winCand.UpstreamModel, float64(winDialTTFT.Milliseconds()), endTime)
		}
		if e.scheduler != nil {
			e.scheduler.Record(domain.Observation{
				UpstreamKeyID:   winCand.Key.ID,
				Model:           winCand.UpstreamModel,
				Operation:       req.Operation,
				Success:         true,
				TTFTSeconds:     winDialTTFT.Seconds(),
				GenSeconds:      totalDur.Seconds() - winDialTTFT.Seconds(),
				InputTokens:     finalUsage.InputTokens,
				OutputTokens:    finalUsage.OutputTokens,
				CacheReadTokens: finalUsage.CacheReadTokens,
				At:              endTime,
			})
		}
	}

	return res
}

func buildRealtimeUpstreamURL(upstream *domain.Upstream, upstreamModel string, inboundQuery url.Values) string {
	baseURL := protocol.BuildUpstreamURL(upstream, upstreamModel, "realtime", false)
	if len(inboundQuery) == 0 {
		return baseURL
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return baseURL
	}
	q := u.Query()
	for k, vals := range inboundQuery {
		if strings.EqualFold(k, "model") {
			continue
		}
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func buildWSDialHTTPClient(proxyURL string) (*http.Client, error) {
	tr := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		// RFC 6455 WebSocket upgrade requires HTTP/1.1 rather than HTTP/2.
		ForceAttemptHTTP2: false,
		TLSNextProto:      make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
	}

	if trimmed := strings.TrimSpace(proxyURL); trimmed != "" {
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return nil, fmt.Errorf("invalid upstream proxy_url %q: %w", trimmed, err)
		}
		tr.Proxy = http.ProxyURL(parsed)
	}

	return &http.Client{
		Transport: tr,
	}, nil
}

func parseWebSocketSubprotocols(hdr http.Header) []string {
	if hdr == nil {
		return nil
	}
	var out []string
	for _, raw := range hdr.Values("Sec-WebSocket-Protocol") {
		for _, part := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func filterSafeUpstreamSubprotocols(subprotocols []string) []string {
	if len(subprotocols) == 0 {
		return nil
	}
	out := make([]string, 0, len(subprotocols))
	for _, sp := range subprotocols {
		lower := strings.ToLower(strings.TrimSpace(sp))
		if lower == "" || strings.HasPrefix(lower, "openai-insecure-api-key.") {
			continue
		}
		out = append(out, sp)
	}
	return out
}

func extractRealtimeUsage(frame []byte) protocol.UsageInfo {
	if len(frame) == 0 || !gjson.ValidBytes(frame) {
		return protocol.UsageInfo{}
	}
	root := gjson.ParseBytes(frame)
	if root.Get("type").String() != "response.done" {
		return protocol.UsageInfo{}
	}
	usage := root.Get("response.usage")
	if !usage.Exists() || !usage.IsObject() {
		return protocol.UsageInfo{}
	}
	return protocol.UsageInfo{
		InputTokens:     usage.Get("input_tokens").Int(),
		OutputTokens:    usage.Get("output_tokens").Int(),
		CacheReadTokens: usage.Get("input_token_details.cached_tokens").Int(),
	}
}

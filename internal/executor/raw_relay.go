package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/protocol"
)

const (
	maxRawJSONResponseBytes = 64 << 20 // 64 MiB cap for JSON multimodal responses
)

// RawExecRequest carries everything needed to execute a multimodal HTTP relay
// (embeddings, rerank, images_generations, images_edits, audio_speech,
// audio_transcriptions, audio_translations) or a Realtime WebSocket proxy session.
type RawExecRequest struct {
	RequestID            string
	ClientKey            *domain.ClientKey
	ClientAgent          string
	Group                *domain.RouteGroup
	InboundProtocol      domain.Protocol
	RequestedModel       string
	Operation            string
	ContentType          string
	RawBody              []byte
	Headers              http.Header
	Query                url.Values
	Candidates           []domain.Candidate
	EstimatedInputTokens int
	Seed                 string
	ManageClientLease    bool
}

// ExecuteRaw relays multimodal JSON and multipart/form-data requests across
// scheduled candidates with automatic key failover, group spillover, RPM/TPM
// reservation & reconciliation, custom ErrorRules, forensic error snapshots,
// and live FlowObserver updates.
func (e *Engine) ExecuteRaw(ctx context.Context, w http.ResponseWriter, req RawExecRequest) (res ExecResult) {
	reqStart := time.Now()
	if req.InboundProtocol == "" {
		req.InboundProtocol = domain.ProtocolOpenAIChat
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

	isMultipart := strings.HasPrefix(strings.ToLower(strings.TrimSpace(req.ContentType)), "multipart/form-data")
	if !isMultipart && len(req.RawBody) > 0 && gjson.ValidBytes(req.RawBody) {
		shape := protocol.InspectRequestShape(req.InboundProtocol, req.RawBody, req.EstimatedInputTokens, false)
		res.RequestShape = &shape
	} else {
		res.RequestShape = &domain.RequestShapeSummary{
			BodyBytes: len(req.RawBody),
			Stream:    false,
		}
	}

	// FlowObserver tracking.
	flowID := strings.TrimSpace(req.RequestID)
	if flowID == "" && e.flow != nil {
		flowID = fmt.Sprintf("raw-%d", reqStart.UnixNano())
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
				finalFlow.StatusSummary = "499 · 客户端已取消"
			case res.StatusCode >= 200 && res.StatusCode < 400 && res.ErrorClass == "":
				finalFlow.State = "completed"
				finalFlow.StatusSummary = fmt.Sprintf("%d · %dms", res.StatusCode, finalFlow.ElapsedMs)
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

	// Optional downstream client concurrency lease.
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

	type rawWave struct {
		group          *domain.RouteGroup
		candidates     []domain.Candidate
		fallbackReason string
	}

	groupChain := e.resolveFallbackGroupChain(req.Group)
	var waves []rawWave
	if len(groupChain) > 0 {
		for idx, g := range groupChain {
			reason := ""
			var pre []domain.Candidate
			if idx == 0 {
				pre = req.Candidates
			} else {
				reason = "group_spillover"
			}
			waves = append(waves, rawWave{
				group:          g,
				candidates:     pre,
				fallbackReason: reason,
			})
		}
	} else {
		waves = append(waves, rawWave{
			group:      req.Group,
			candidates: req.Candidates,
		})
	}

	var (
		attemptNum       int
		hadAnyCandidates bool
		lastErr          error
		primaryPlanSet   bool
	)

	for _, wv := range waves {
		cands := wv.candidates
		if len(cands) == 0 && e.routing != nil && wv.group != nil {
			cands = e.routing.ResolveCandidates(wv.group, req.RequestedModel, req.InboundProtocol)
		}
		ordered, traces, _, effStrategy := e.planCandidates(
			wv.group,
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
		if len(ordered) == 0 {
			continue
		}
		hadAnyCandidates = true

		maxSwitches := defaultMaxSwitches
		if wv.group != nil && wv.group.MaxSwitches >= 0 {
			maxSwitches = wv.group.MaxSwitches
		}
		maxAttempts := maxSwitches + 1
		if maxAttempts > len(ordered) {
			maxAttempts = len(ordered)
		}
		if maxAttempts < 1 {
			maxAttempts = 1
		}

		stopAll := false
		for i := 0; i < maxAttempts; i++ {
			cand := ordered[i]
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
					lastErr = ce
					continue
				}
				rateReserved = true
				reservedTokens = estTok
			}

			// Acquire upstream concurrency lease (with optional queue).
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
					f.StatusSummary = "排队等待槽位"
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
					lastErr = context.Canceled
					stopAll = true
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
				lastErr = ce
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
					f.StatusSummary = "已无感切换上游"
				} else {
					f.State = "in_flight"
					f.StatusSummary = "转发中"
				}
			})

			attemptStart := time.Now()
			paramOverrides, paramDeletes := effectiveParamOverrides(cand)
			headerOverrides, headerDeletes := effectiveHeaderOverrides(cand)

			var outBody []byte
			outContentType := strings.TrimSpace(req.ContentType)
			var prepErr error

			if isMultipart {
				outBody, outContentType, prepErr = rewriteMultipartModel(req.RawBody, req.ContentType, cand.UpstreamModel)
			} else {
				outBody, prepErr = protocol.RewriteModelPassthrough(req.RawBody, req.RequestedModel, cand.UpstreamModel)
				if prepErr == nil {
					outBody, prepErr = protocol.ApplyParamOverrides(outBody, paramOverrides, paramDeletes)
				}
				if outContentType == "" {
					outContentType = "application/json"
				}
			}
			if prepErr != nil {
				releaseUpstream()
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
				res.AttemptTrail = append(res.AttemptTrail, rec)
				lastErr = ce
				stopAll = true
				break
			}

			targetURL := protocol.BuildUpstreamURL(cand.Upstream, cand.UpstreamModel, req.Operation, false)
			headers := protocol.BuildUpstreamHeaders(cand.Upstream, cand.Key.SecretPlain, req.Headers)
			if outContentType != "" {
				headers.Set("Content-Type", outContentType)
			}
			protocol.ApplyHeaderOverrides(headers, headerOverrides, headerDeletes)

			client := e.pool.Get(cand.Upstream.ID, cand.Upstream.ProxyURL)
			httpReq := client.R().SetContext(ctx).SetBodyBytes(outBody)
			for k, vals := range headers {
				for _, v := range vals {
					httpReq.SetHeader(k, v)
				}
			}

			resp, err := httpReq.Post(targetURL)
			if err != nil {
				if resp != nil && resp.Response != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
				releaseUpstream()
				if errors.Is(err, context.Canceled) || (ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)) {
					rec.StatusCode = 499
					rec.ErrorClass = domain.ErrClassClientCanceled
					rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
					rec.ErrorMessage = err.Error()
					res.AttemptTrail = append(res.AttemptTrail, rec)
					lastErr = context.Canceled
					stopAll = true
					break
				}
				ce := ClassifyTransportError(err)
				e.recordAttemptFailure(cand, req.Operation, ce, time.Since(attemptStart))
				rec.StatusCode = ce.StatusCode
				rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
				rec.ErrorClass = ce.Class
				rec.ErrorMessage = ce.Message
				rec.Forensics = BuildAttemptForensics(targetURL, headers, nil, []byte(err.Error()))
				res.AttemptTrail = append(res.AttemptTrail, rec)
				lastErr = ce
				continue
			}

			if resp.Response == nil {
				releaseUpstream()
				ce := ClassifyTransportError(errors.New("nil HTTP response from upstream"))
				e.recordAttemptFailure(cand, req.Operation, ce, time.Since(attemptStart))
				rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
				rec.ErrorClass = ce.Class
				rec.ErrorMessage = ce.Message
				res.AttemptTrail = append(res.AttemptTrail, rec)
				lastErr = ce
				continue
			}

			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				var errBody []byte
				if resp.Body != nil {
					errBody, _ = io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyReadBytes))
					_ = resp.Body.Close()
				}
				releaseUpstream()
				ce, matchedRule, ruleHandled := e.evaluateNon200(cand, req.Operation, resp.StatusCode, resp.Header, errBody, time.Since(attemptStart))
				if !ruleHandled {
					e.recordAttemptFailure(cand, req.Operation, ce, time.Since(attemptStart))
				}
				rec.StatusCode = ce.StatusCode
				if rec.StatusCode == 0 {
					rec.StatusCode = resp.StatusCode
				}
				rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
				rec.ErrorClass = ce.Class
				rec.ErrorMessage = ce.Message
				rec.MatchedErrorRule = matchedRule
				rec.Forensics = BuildAttemptForensics(targetURL, headers, resp.Header, errBody)
				res.AttemptTrail = append(res.AttemptTrail, rec)
				lastErr = ce
				if !ce.Retryable {
					stopAll = true
					break
				}
				continue
			}

			// 2xx Success! Commit response (streaming binary payloads directly, or reading JSON for usage extraction).
			ttft := time.Since(attemptStart)
			respCT := resp.Header.Get("Content-Type")
			var usage protocol.UsageInfo
			var writeErr error

			if isJSONContentType(respCT) {
				var respBytes []byte
				if resp.Body != nil {
					respBytes, writeErr = io.ReadAll(io.LimitReader(resp.Body, maxRawJSONResponseBytes))
					_ = resp.Body.Close()
				}
				usage = extractRawUsage(req.Operation, respBytes)
				if respCT != "" {
					w.Header().Set("Content-Type", respCT)
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				w.WriteHeader(resp.StatusCode)
				if _, wErr := w.Write(respBytes); wErr != nil && writeErr == nil {
					writeErr = wErr
				}
			} else {
				if respCT != "" {
					w.Header().Set("Content-Type", respCT)
				}
				if cd := resp.Header.Get("Content-Disposition"); cd != "" {
					w.Header().Set("Content-Disposition", cd)
				}
				if cl := resp.Header.Get("Content-Length"); cl != "" {
					w.Header().Set("Content-Length", cl)
				}
				w.WriteHeader(resp.StatusCode)
				if resp.Body != nil {
					_, writeErr = io.Copy(w, resp.Body)
					_ = resp.Body.Close()
				}
			}

			releaseUpstream()

			endTime := time.Now()
			totalDur := endTime.Sub(reqStart)

			rec.StatusCode = resp.StatusCode
			rec.LatencyMs = queuedMs + time.Since(attemptStart).Milliseconds()
			rec.TTFTMs = ttft.Milliseconds()
			rec.GateVerdict = GateVerdictValid
			rec.Won = true
			res.AttemptTrail = append(res.AttemptTrail, rec)

			res.GroupID = attemptGroupID
			res.UpstreamProtocol = cand.Upstream.Protocol
			res.IsPassthrough = true
			res.UpstreamModel = cand.UpstreamModel
			res.UpstreamID = cand.Upstream.ID
			res.UpstreamKeyID = cand.Key.ID
			res.Attempts = len(res.AttemptTrail)
			res.StatusCode = resp.StatusCode
			res.TTFTMs = ttft.Milliseconds()
			res.TotalMs = totalDur.Milliseconds()
			res.InputTokens = usage.InputTokens
			res.OutputTokens = usage.OutputTokens
			res.CacheReadTokens = usage.CacheReadTokens
			res.CacheWriteTokens = usage.CacheWriteTokens
			res.ResponseID = usage.ResponseID
			res.EstimatedCostUSD = estimateCostUSD(cand, usage)
			res.Committed = true
			res.Err = writeErr

			if e.rateLimiter != nil && rateReserved {
				actualTokens := int(usage.InputTokens + usage.OutputTokens)
				if actualTokens > 0 && actualTokens != reservedTokens {
					e.rateLimiter.ReconcileTokens("upstream_key", cand.Key.ID, actualTokens-reservedTokens)
				}
			}

			if writeErr == nil || errors.Is(writeErr, context.Canceled) {
				if errors.Is(writeErr, context.Canceled) || (ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)) {
					res.StatusCode = 499
					res.ErrorClass = domain.ErrClassClientCanceled
					res.ErrorMessage = "client canceled response"
				}
				if e.health != nil {
					e.health.RecordSuccess(cand.Key.ID, cand.UpstreamModel, float64(ttft.Milliseconds()), endTime)
				}
				if e.scheduler != nil {
					e.scheduler.Record(domain.Observation{
						UpstreamKeyID: cand.Key.ID,
						Model:         cand.UpstreamModel,
						Operation:     req.Operation,
						Success:       true,
						TTFTSeconds:   ttft.Seconds(),
						GenSeconds:    totalDur.Seconds() - ttft.Seconds(),
						InputTokens:   usage.InputTokens,
						OutputTokens:  usage.OutputTokens,
						At:            endTime,
					})
				}
			}

			return res
		}

		if stopAll {
			break
		}
	}

	// All waves exhausted without winning.
	res.Attempts = len(res.AttemptTrail)
	res.TotalMs = time.Since(reqStart).Milliseconds()
	res.Err = lastErr
	backfillFailedRouteTarget(&res)

	if !hadAnyCandidates {
		res.StatusCode = http.StatusServiceUnavailable
		res.ErrorClass = domain.ErrClassServerOrTransport
		res.ErrorMessage = "no available upstream candidates"
		writeGatewayError(w, req.InboundProtocol, http.StatusServiceUnavailable, "service_unavailable", res.ErrorMessage)
		res.Committed = true
		res.Err = errors.New(res.ErrorMessage)
		return res
	}

	if errors.Is(lastErr, context.Canceled) || (ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)) {
		res.StatusCode = 499
		res.ErrorClass = domain.ErrClassClientCanceled
		res.ErrorMessage = "client disconnected"
		return res
	}

	var ce *ClassifiedError
	if errors.As(lastErr, &ce) {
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
		writeGatewayError(w, req.InboundProtocol, status, string(ce.Class), ce.Message)
		res.Committed = true
		return res
	}

	res.StatusCode = http.StatusBadGateway
	res.ErrorClass = domain.ErrClassServerOrTransport
	if lastErr != nil {
		res.ErrorMessage = lastErr.Error()
	} else {
		res.ErrorMessage = "all upstream attempts failed"
	}
	writeGatewayError(w, req.InboundProtocol, http.StatusBadGateway, "upstream_error", res.ErrorMessage)
	res.Committed = true
	return res
}

// rewriteMultipartModel rewrites the "model" form field inside a multipart/form-data payload
// to newModel while preserving all uploaded file streams, filenames, and per-part MIME headers.
func rewriteMultipartModel(rawBody []byte, origContentType, newModel string) ([]byte, string, error) {
	if len(rawBody) == 0 || strings.TrimSpace(newModel) == "" {
		return rawBody, origContentType, nil
	}
	mediaType, params, err := mime.ParseMediaType(origContentType)
	if err != nil {
		return nil, "", fmt.Errorf("invalid multipart content-type: %w", err)
	}
	if !strings.EqualFold(mediaType, "multipart/form-data") {
		return rawBody, origContentType, nil
	}
	boundary := params["boundary"]
	if boundary == "" {
		return nil, "", errors.New("missing multipart boundary")
	}

	mr := multipart.NewReader(bytes.NewReader(rawBody), boundary)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	wroteModel := false
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("read multipart part: %w", err)
		}

		if part.FormName() == "model" && part.FileName() == "" {
			_, _ = io.Copy(io.Discard, part)
			_ = part.Close()
			if !wroteModel {
				if err := mw.WriteField("model", newModel); err != nil {
					return nil, "", err
				}
				wroteModel = true
			}
			continue
		}

		dst, err := mw.CreatePart(part.Header)
		if err != nil {
			_ = part.Close()
			return nil, "", err
		}
		if _, err := io.Copy(dst, part); err != nil {
			_ = part.Close()
			return nil, "", err
		}
		_ = part.Close()
	}

	if !wroteModel {
		if err := mw.WriteField("model", newModel); err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

func isJSONContentType(ct string) bool {
	lower := strings.ToLower(strings.TrimSpace(ct))
	return lower == "" || strings.Contains(lower, "application/json") || strings.Contains(lower, "+json")
}

// extractRawUsage parses token accounting from multimodal JSON responses
// (embeddings, rerank, images, audio transcriptions).
func extractRawUsage(operation string, body []byte) protocol.UsageInfo {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || !gjson.ValidBytes(trimmed) {
		return protocol.UsageInfo{}
	}

	root := gjson.ParseBytes(trimmed)
	var u protocol.UsageInfo

	if usage := root.Get("usage"); usage.Exists() && usage.IsObject() {
		if pt := usage.Get("prompt_tokens").Int(); pt > 0 {
			u.InputTokens = pt
		} else if it := usage.Get("input_tokens").Int(); it > 0 {
			u.InputTokens = it
		}
		if ct := usage.Get("completion_tokens").Int(); ct > 0 {
			u.OutputTokens = ct
		} else if ot := usage.Get("output_tokens").Int(); ot > 0 {
			u.OutputTokens = ot
		}
		if u.InputTokens == 0 && u.OutputTokens == 0 {
			if tt := usage.Get("total_tokens").Int(); tt > 0 {
				u.InputTokens = tt
			}
		}
		if cached := usage.Get("input_tokens_details.cached_tokens").Int(); cached > 0 {
			u.CacheReadTokens = cached
		} else if cached := usage.Get("prompt_tokens_details.cached_tokens").Int(); cached > 0 {
			u.CacheReadTokens = cached
		}
	}

	// Cohere / Jina / SiliconFlow rerank style: meta.tokens.{input_tokens, output_tokens}
	if tokens := root.Get("meta.tokens"); tokens.Exists() && tokens.IsObject() {
		if it := tokens.Get("input_tokens").Int(); it > u.InputTokens {
			u.InputTokens = it
		}
		if ot := tokens.Get("output_tokens").Int(); ot > u.OutputTokens {
			u.OutputTokens = ot
		}
	}
	if u.InputTokens == 0 && operation == "rerank" {
		if tt := root.Get("total_tokens").Int(); tt > 0 {
			u.InputTokens = tt
		}
	}

	return u
}

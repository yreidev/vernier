package ingress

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

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/protocol"

	"github.com/go-chi/chi/v5"
	"github.com/tidwall/gjson"
)

const realtimeInsecureKeyPrefix = "openai-insecure-api-key."

// RawExecRequest carries validated multimodal HTTP or Realtime WebSocket request state into the engine.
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
}

// RawExecutor executes multimodal HTTP relays and bidirectional Realtime WebSocket sessions.
type RawExecutor interface {
	ExecuteRaw(ctx context.Context, w http.ResponseWriter, req RawExecRequest) ExecResult
	ProxyRealtimeWS(ctx context.Context, w http.ResponseWriter, r *http.Request, req RawExecRequest) ExecResult
}

func (h *Handler) mountMultimodal(r chi.Router) {
	r.Post("/v1/embeddings", h.handleEmbeddings)
	r.Post("/v1/rerank", h.handleRerank)
	r.Post("/v1/images/generations", h.handleImagesGenerations)
	r.Post("/v1/images/edits", h.handleImagesEdits)
	r.Post("/v1/audio/speech", h.handleAudioSpeech)
	r.Post("/v1/audio/transcriptions", h.handleAudioTranscriptions)
	r.Post("/v1/audio/translations", h.handleAudioTranslations)
	r.Get("/v1/realtime", h.handleRealtimeWS)
}

func (h *Handler) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	h.handleRawMultimodal(w, r, "embeddings", false)
}

func (h *Handler) handleRerank(w http.ResponseWriter, r *http.Request) {
	h.handleRawMultimodal(w, r, "rerank", false)
}

func (h *Handler) handleImagesGenerations(w http.ResponseWriter, r *http.Request) {
	h.handleRawMultimodal(w, r, "images_generations", false)
}

func (h *Handler) handleImagesEdits(w http.ResponseWriter, r *http.Request) {
	h.handleRawMultimodal(w, r, "images_edits", true)
}

func (h *Handler) handleAudioSpeech(w http.ResponseWriter, r *http.Request) {
	h.handleRawMultimodal(w, r, "audio_speech", false)
}

func (h *Handler) handleAudioTranscriptions(w http.ResponseWriter, r *http.Request) {
	h.handleRawMultimodal(w, r, "audio_transcriptions", true)
}

func (h *Handler) handleAudioTranslations(w http.ResponseWriter, r *http.Request) {
	h.handleRawMultimodal(w, r, "audio_translations", true)
}

func (h *Handler) handleRawMultimodal(w http.ResponseWriter, r *http.Request, operation string, allowMultipart bool) {
	const proto = domain.ProtocolOpenAIChat
	meta := h.newMeta(r, proto, operation)
	setRequestIDHeaders(w, meta.reqID)

	clientKey, ok := h.authenticateClient(w, r, meta)
	if !ok {
		return
	}

	group, ok := h.resolveAuthorizedGroup(w, r, meta, clientKey)
	if !ok {
		return
	}

	contentType := strings.TrimSpace(r.Header.Get("Content-Type"))
	isMultipart := allowMultipart && isMultipartContentType(contentType)

	var (
		body           []byte
		requestedModel string
		estTokens      int
		shape          domain.RequestShapeSummary
	)

	if isMultipart {
		body, ok = h.readRawBodyBytes(w, r, meta, clientKey, group)
		if !ok {
			return
		}
		var textBytes int
		var err error
		requestedModel, textBytes, err = extractModelFromMultipart(body, contentType)
		if err != nil {
			h.rejectAndLog(w, meta, clientKey, group, "", http.StatusBadRequest, "invalid_request_error", domain.ErrClassClientInvalid, "payload_parse", err.Error())
			return
		}
		if requestedModel == "" {
			h.rejectAndLog(w, meta, clientKey, group, "", http.StatusBadRequest, "invalid_request_error", domain.ErrClassClientInvalid, "payload_parse", "missing required field: model")
			return
		}
		estTokens = textBytes / 4
		if estTokens < 1 {
			estTokens = 1
		}
		shape = domain.RequestShapeSummary{
			BodyBytes: len(body),
			Stream:    false,
		}
	} else {
		body, ok = h.readBody(w, r, meta, clientKey, group)
		if !ok {
			return
		}
		requestedModel = strings.TrimSpace(gjson.GetBytes(body, "model").String())
		if requestedModel == "" {
			h.rejectAndLog(w, meta, clientKey, group, "", http.StatusBadRequest, "invalid_request_error", domain.ErrClassClientInvalid, "payload_parse", "missing required field: model")
			return
		}
		if contentType == "" {
			contentType = "application/json"
		}
		estTokens = fallbackByteTokenEstimate(body)
		shape = protocol.InspectRequestShape(proto, body, estTokens, false)
	}

	if !matchModelAllowlist(clientKey.ModelAllowlist, requestedModel) {
		h.rejectAndLog(w, meta, clientKey, group, requestedModel, http.StatusForbidden, "permission_error", domain.ErrClassAuth, "model_acl", fmt.Sprintf("model %q is not allowed for this API key", requestedModel))
		return
	}

	if h.inflight != nil {
		acquired, release := h.inflight.TryAcquireClient(clientKey.ID, clientKey.MaxConcurrency)
		if !acquired {
			h.rejectAndLog(w, meta, clientKey, group, requestedModel, http.StatusTooManyRequests, "rate_limit_error", domain.ErrClassRateLimit, "client_concurrency", "client key concurrency limit exceeded")
			return
		}
		defer release()
	}

	clientRateReserved := false
	if h.rateLimiter != nil {
		allowed, reason := h.rateLimiter.TryReserve("client_key", clientKey.ID, clientKey.RPMLimit, clientKey.TPMLimit, estTokens)
		if !allowed {
			msg := "client key rate limit exceeded"
			if reason != "" {
				msg = msg + ": " + reason
			}
			h.rejectAndLog(w, meta, clientKey, group, requestedModel, http.StatusTooManyRequests, "rate_limit_error", domain.ErrClassRateLimit, "client_ratelimit", msg)
			return
		}
		clientRateReserved = true
	}

	candidates := h.routing.ResolveCandidates(group, requestedModel, proto)
	if len(candidates) == 0 && !h.hasConfiguredFallbacks(group, requestedModel) {
		if clientRateReserved && estTokens > 0 {
			h.rateLimiter.ReconcileTokens("client_key", clientKey.ID, -estTokens)
		}
		msg := fmt.Sprintf("no available upstream candidates for model %q in group %q", requestedModel, group.Slug)
		h.rejectAndLog(w, meta, clientKey, group, requestedModel, http.StatusServiceUnavailable, "overloaded_error", domain.ErrClassModelUnavailable, "no_candidates", msg)
		return
	}

	if h.rawExecutor == nil {
		if clientRateReserved && estTokens > 0 {
			h.rateLimiter.ReconcileTokens("client_key", clientKey.ID, -estTokens)
		}
		h.rejectAndLog(w, meta, clientKey, group, requestedModel, http.StatusServiceUnavailable, "api_error", domain.ErrClassServerOrTransport, "executor_unavailable", "multimodal execution engine not initialized")
		return
	}

	res := h.rawExecutor.ExecuteRaw(r.Context(), w, RawExecRequest{
		RequestID:            meta.reqID,
		ClientKey:            clientKey,
		ClientAgent:          meta.clientAgent,
		Group:                group,
		InboundProtocol:      proto,
		RequestedModel:       requestedModel,
		Operation:            operation,
		ContentType:          contentType,
		RawBody:              body,
		Headers:              sanitizeForwardHeaders(r.Header),
		Query:                sanitizeForwardQuery(r.URL.Query(), requestedModel),
		Candidates:           candidates,
		EstimatedInputTokens: estTokens,
		Seed:                 meta.reqID,
	})

	if clientRateReserved && h.rateLimiter != nil {
		actualTokens := int(res.InputTokens + res.OutputTokens)
		if actualTokens > 0 && actualTokens != estTokens {
			h.rateLimiter.ReconcileTokens("client_key", clientKey.ID, actualTokens-estTokens)
		}
	}

	h.recordRawExecLog(meta, clientKey, group, requestedModel, candidates, &shape, res)
}

func (h *Handler) handleRealtimeWS(w http.ResponseWriter, r *http.Request) {
	const proto = domain.ProtocolOpenAIChat
	meta := h.newMeta(r, proto, "realtime")
	setRequestIDHeaders(w, meta.reqID)

	clientKey, ok := h.authenticateWithToken(w, ExtractRealtimeToken(r), meta)
	if !ok {
		return
	}

	group, ok := h.resolveAuthorizedGroup(w, r, meta, clientKey)
	if !ok {
		return
	}

	requestedModel := strings.TrimSpace(r.URL.Query().Get("model"))
	if requestedModel == "" {
		h.rejectAndLog(w, meta, clientKey, group, "", http.StatusBadRequest, "invalid_request_error", domain.ErrClassClientInvalid, "payload_parse", "missing required query parameter: model")
		return
	}

	if !matchModelAllowlist(clientKey.ModelAllowlist, requestedModel) {
		h.rejectAndLog(w, meta, clientKey, group, requestedModel, http.StatusForbidden, "permission_error", domain.ErrClassAuth, "model_acl", fmt.Sprintf("model %q is not allowed for this API key", requestedModel))
		return
	}

	if h.inflight != nil {
		acquired, release := h.inflight.TryAcquireClient(clientKey.ID, clientKey.MaxConcurrency)
		if !acquired {
			h.rejectAndLog(w, meta, clientKey, group, requestedModel, http.StatusTooManyRequests, "rate_limit_error", domain.ErrClassRateLimit, "client_concurrency", "client key concurrency limit exceeded")
			return
		}
		defer release()
	}

	clientRateReserved := false
	if h.rateLimiter != nil {
		allowed, reason := h.rateLimiter.TryReserve("client_key", clientKey.ID, clientKey.RPMLimit, clientKey.TPMLimit, 0)
		if !allowed {
			msg := "client key rate limit exceeded"
			if reason != "" {
				msg = msg + ": " + reason
			}
			h.rejectAndLog(w, meta, clientKey, group, requestedModel, http.StatusTooManyRequests, "rate_limit_error", domain.ErrClassRateLimit, "client_ratelimit", msg)
			return
		}
		clientRateReserved = true
	}

	candidates := h.routing.ResolveCandidates(group, requestedModel, proto)
	if len(candidates) == 0 && !h.hasConfiguredFallbacks(group, requestedModel) {
		msg := fmt.Sprintf("no available upstream candidates for model %q in group %q", requestedModel, group.Slug)
		h.rejectAndLog(w, meta, clientKey, group, requestedModel, http.StatusServiceUnavailable, "overloaded_error", domain.ErrClassModelUnavailable, "no_candidates", msg)
		return
	}

	if h.rawExecutor == nil {
		h.rejectAndLog(w, meta, clientKey, group, requestedModel, http.StatusServiceUnavailable, "api_error", domain.ErrClassServerOrTransport, "executor_unavailable", "realtime websocket engine not initialized")
		return
	}

	res := h.rawExecutor.ProxyRealtimeWS(r.Context(), w, r, RawExecRequest{
		RequestID:       meta.reqID,
		ClientKey:       clientKey,
		ClientAgent:     meta.clientAgent,
		Group:           group,
		InboundProtocol: proto,
		RequestedModel:  requestedModel,
		Operation:       "realtime",
		Headers:         sanitizeForwardHeaders(r.Header),
		Query:           sanitizeForwardQuery(r.URL.Query(), requestedModel),
		Candidates:      candidates,
		Seed:            meta.reqID,
	})

	if clientRateReserved && h.rateLimiter != nil {
		actualTokens := int(res.InputTokens + res.OutputTokens)
		if actualTokens > 0 {
			h.rateLimiter.ReconcileTokens("client_key", clientKey.ID, actualTokens)
		}
	}

	shape := &domain.RequestShapeSummary{
		Stream: true,
	}
	h.recordRawExecLog(meta, clientKey, group, requestedModel, candidates, shape, res)
}

func (h *Handler) recordRawExecLog(
	meta ingressMeta,
	clientKey *domain.ClientKey,
	group *domain.RouteGroup,
	requestedModel string,
	candidates []domain.Candidate,
	fallbackShape *domain.RequestShapeSummary,
	res ExecResult,
) {
	totalMs := res.TotalMs
	if totalMs <= 0 {
		totalMs = nonNegativeMs(h.nowFn().Sub(meta.startedAt))
	}

	groupID := res.GroupID
	if groupID == "" && group != nil {
		groupID = group.ID
	}
	strategy := res.RoutingStrategy
	if strategy == "" && group != nil {
		strategy = group.RoutingStrategy
	}
	upstreamModel := res.UpstreamModel
	if upstreamModel == "" {
		upstreamModel = requestedModel
	}

	costUSD := res.EstimatedCostUSD
	if costUSD == 0 && (res.InputTokens > 0 || res.OutputTokens > 0 || res.CacheReadTokens > 0 || res.CacheWriteTokens > 0) {
		costUSD = h.estimateCostUSD(upstreamModel, res.UpstreamKeyID, candidates, res.InputTokens, res.OutputTokens, res.CacheReadTokens, res.CacheWriteTokens)
	}

	attempts := res.Attempts
	if attempts <= 0 && len(res.AttemptTrail) > 0 {
		attempts = len(res.AttemptTrail)
	}

	logShape := res.RequestShape
	if logShape == nil {
		logShape = fallbackShape
	}

	h.recordLog(domain.RequestLog{
		ID:               meta.reqID,
		CreatedAt:        meta.startedAt.UTC(),
		ClientKeyID:      clientKey.ID,
		ClientAgent:      meta.clientAgent,
		Operation:        meta.operation,
		RejectStage:      res.RejectStage,
		GroupID:          groupID,
		RoutingStrategy:  strategy,
		InboundProtocol:  meta.proto,
		UpstreamProtocol: res.UpstreamProtocol,
		IsPassthrough:    res.IsPassthrough,
		RequestedModel:   requestedModel,
		UpstreamModel:    upstreamModel,
		UpstreamID:       res.UpstreamID,
		UpstreamKeyID:    res.UpstreamKeyID,
		StatusCode:       res.StatusCode,
		ErrorClass:       res.ErrorClass,
		ErrorMessage:     domain.TruncateUTF8Bytes(res.ErrorMessage, maxErrorMessageLen),
		Attempts:         attempts,
		Hedged:           res.Hedged,
		HedgeWon:         res.HedgeWon,
		CacheAffinityHit: res.CacheAffinityHit,
		TTFTMs:           res.TTFTMs,
		TotalMs:          totalMs,
		InputTokens:      res.InputTokens,
		OutputTokens:     res.OutputTokens,
		CacheReadTokens:  res.CacheReadTokens,
		CacheWriteTokens: res.CacheWriteTokens,
		EstimatedCostUSD: costUSD,
		RequestShape:     logShape,
		ScoreTrace:       res.ScoreTrace,
		AttemptTrail:     res.AttemptTrail,
	})
}

// ExtractRealtimeToken extracts a downstream API key from Realtime WebSocket requests:
// Authorization Bearer / x-api-key / x-goog-api-key, Sec-WebSocket-Protocol
// (openai-insecure-api-key.<tok>), or ?api_key= / ?key=.
func ExtractRealtimeToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if len(auth) >= 7 && strings.EqualFold(auth[:7], "Bearer ") {
			if tok := strings.TrimSpace(auth[7:]); tok != "" {
				return tok
			}
		}
	}
	if tok := strings.TrimSpace(r.Header.Get("x-api-key")); tok != "" {
		return tok
	}
	if tok := strings.TrimSpace(r.Header.Get("x-goog-api-key")); tok != "" {
		return tok
	}
	for _, raw := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, part := range strings.Split(raw, ",") {
			trimmed := strings.TrimSpace(part)
			if len(trimmed) > len(realtimeInsecureKeyPrefix) && strings.EqualFold(trimmed[:len(realtimeInsecureKeyPrefix)], realtimeInsecureKeyPrefix) {
				if tok := strings.TrimSpace(trimmed[len(realtimeInsecureKeyPrefix):]); tok != "" {
					return tok
				}
			}
		}
	}
	if r.URL != nil {
		q := r.URL.Query()
		if tok := strings.TrimSpace(q.Get("api_key")); tok != "" {
			return tok
		}
		if tok := strings.TrimSpace(q.Get("key")); tok != "" {
			return tok
		}
	}
	return ""
}

func isMultipartContentType(ct string) bool {
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "multipart/form-data")
	}
	return strings.EqualFold(mediaType, "multipart/form-data")
}

func extractModelFromMultipart(rawBody []byte, contentType string) (model string, textBytes int, err error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", 0, fmt.Errorf("invalid multipart content-type: %w", err)
	}
	if !strings.EqualFold(mediaType, "multipart/form-data") {
		return "", 0, errors.New("expected multipart/form-data content-type")
	}
	boundary := params["boundary"]
	if boundary == "" {
		return "", 0, errors.New("missing multipart boundary")
	}

	mr := multipart.NewReader(bytes.NewReader(rawBody), boundary)
	for {
		part, nextErr := mr.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return "", 0, fmt.Errorf("invalid multipart payload: %w", nextErr)
		}
		if part.FileName() == "" {
			valBytes, readErr := io.ReadAll(io.LimitReader(part, 64*1024))
			_ = part.Close()
			if readErr != nil {
				return "", 0, fmt.Errorf("failed reading multipart field: %w", readErr)
			}
			textBytes += len(valBytes)
			if part.FormName() == "model" && model == "" {
				model = strings.TrimSpace(string(valBytes))
			}
		} else {
			_, _ = io.Copy(io.Discard, part)
			_ = part.Close()
		}
	}
	return model, textBytes, nil
}

func sanitizeForwardQuery(in url.Values, model string) url.Values {
	out := make(url.Values, len(in)+1)
	for k, vals := range in {
		lower := strings.ToLower(k)
		if lower == "api_key" || lower == "key" {
			continue
		}
		cp := make([]string, len(vals))
		copy(cp, vals)
		out[k] = cp
	}
	if model != "" && out.Get("model") == "" {
		out.Set("model", model)
	}
	return out
}

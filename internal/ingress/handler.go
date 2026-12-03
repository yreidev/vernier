package ingress

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/protocol"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const (
	DefaultMaxBodyBytes = 32 << 20 // 32 MiB
	maxErrorMessageLen  = 512
)

// FingerprintResult holds prefix-fingerprint and prompt metadata extracted from a raw request payload.
type FingerprintResult struct {
	ChainFingerprints    []string
	EstimatedInputTokens int
	ExtendedCache1h      bool
	ContextCompacted     bool
	PreviousResponseID   string
}

// FingerprintExtractor extracts prefix fingerprints and token estimates from a raw protocol request body.
type FingerprintExtractor func(protocol domain.Protocol, rawBody []byte) FingerprintResult

// OfflineTokenCounter estimates Anthropic input tokens locally when no isomorphic upstream is available.
type OfflineTokenCounter func(rawBody []byte) int

// ExecRequest carries all validated data-plane request context into the forwarding engine.
type ExecRequest struct {
	RequestID            string
	ClientKey            *domain.ClientKey
	ClientAgent          string
	Group                *domain.RouteGroup
	InboundProtocol      domain.Protocol
	Operation            string
	RequestedModel       string
	Stream               bool
	GeminiAction         string
	RawBody              []byte
	InboundHeaders       http.Header
	Candidates           []domain.Candidate
	ExplicitSessionID    string
	PreviousResponseID   string
	ChainFingerprints    []string
	EstimatedInputTokens int
	ExtendedCache1h      bool
	ContextCompacted     bool
	RequiredCapabilities []domain.Capability
	RequestShape         *domain.RequestShapeSummary
}

// ExecResult summarizes execution outcomes, usage, attempts, and score traces for request logging.
type ExecResult struct {
	ClientAgent      string
	Operation        string
	RejectStage      string
	GroupID          string
	RoutingStrategy  domain.RoutingStrategy
	UpstreamProtocol domain.Protocol
	IsPassthrough    bool
	UpstreamID       string
	UpstreamKeyID    string
	UpstreamModel    string
	StatusCode       int
	ErrorClass       domain.ErrorClass
	ErrorMessage     string
	Attempts         int
	Hedged           bool
	HedgeWon         bool
	CacheAffinityHit bool
	TTFTMs           int64
	TotalMs          int64
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	EstimatedCostUSD float64
	RequestShape     *domain.RequestShapeSummary
	ScoreTrace       []domain.CandidateScoreTrace
	AttemptTrail     []domain.AttemptRecord
}

// Executor executes a planned data-plane request with failover, ContentGate, and optional hedging.
type Executor interface {
	Execute(ctx context.Context, w http.ResponseWriter, req ExecRequest) ExecResult
}

// CountTokensForwarder optionally forwards POST /v1/messages/count_tokens directly to an Anthropic upstream.
type CountTokensForwarder interface {
	ForwardCountTokens(ctx context.Context, w http.ResponseWriter, candidates []domain.Candidate, rawBody []byte, headers http.Header) (bool, error)
}

// LogWriter asynchronously persists RequestLog entries.
type LogWriter interface {
	Enqueue(log domain.RequestLog)
}

// Config configures the data-plane ingress Handler.
type Config struct {
	Routing              domain.RoutingProvider
	Inflight             domain.InflightProvider
	RateLimiter          domain.RateLimiter
	Executor             Executor
	RawExecutor          RawExecutor
	CountTokensForwarder CountTokensForwarder
	FingerprintExtractor FingerprintExtractor
	OfflineTokenCounter  OfflineTokenCounter
	LogWriter            LogWriter
	MaxBodyBytes         int64
	NowFn                func() time.Time
}

// Handler handles all LLM data-plane ingress routes.
type Handler struct {
	routing      domain.RoutingProvider
	inflight     domain.InflightProvider
	rateLimiter  domain.RateLimiter
	executor     Executor
	rawExecutor  RawExecutor
	countForward CountTokensForwarder
	fingerprint  FingerprintExtractor
	offlineCount OfflineTokenCounter
	logs         LogWriter
	maxBodyBytes int64
	nowFn        func() time.Time
}

// NewHandler creates a configured data-plane Handler.
func NewHandler(cfg Config) *Handler {
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxBodyBytes
	}
	nowFn := cfg.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Handler{
		routing:      cfg.Routing,
		inflight:     cfg.Inflight,
		rateLimiter:  cfg.RateLimiter,
		executor:     cfg.Executor,
		rawExecutor:  cfg.RawExecutor,
		countForward: cfg.CountTokensForwarder,
		fingerprint:  cfg.FingerprintExtractor,
		offlineCount: cfg.OfflineTokenCounter,
		logs:         cfg.LogWriter,
		maxBodyBytes: maxBody,
		nowFn:        nowFn,
	}
}

// Mount registers all data-plane routes on the provided chi.Router.
func (h *Handler) Mount(r chi.Router) {
	r.Post("/v1/messages", h.handleAnthropicMessages)
	r.Post("/v1/messages/count_tokens", h.handleAnthropicCountTokens)
	r.Post("/v1/chat/completions", h.handleOpenAIChat)
	r.Post("/v1/responses", h.handleOpenAIResponses)
	r.Post("/v1beta/models/*", h.handleGeminiModels)
	r.Get("/v1/models", h.handleListModels)
	h.mountMultimodal(r)
}

// Router returns a standalone chi.Router with all data-plane routes mounted.
func (h *Handler) Router() chi.Router {
	r := chi.NewRouter()
	h.Mount(r)
	return r
}

type ingressMeta struct {
	reqID       string
	startedAt   time.Time
	proto       domain.Protocol
	operation   string
	clientAgent string
}

func (h *Handler) newMeta(r *http.Request, proto domain.Protocol, operation string) ingressMeta {
	return ingressMeta{
		reqID:       newRequestID(),
		startedAt:   h.nowFn(),
		proto:       proto,
		operation:   operation,
		clientAgent: extractClientAgent(r),
	}
}

func (h *Handler) rejectAndLog(
	w http.ResponseWriter,
	meta ingressMeta,
	clientKey *domain.ClientKey,
	group *domain.RouteGroup,
	requestedModel string,
	status int,
	errType string,
	errClass domain.ErrorClass,
	rejectStage string,
	message string,
) {
	setRequestIDHeaders(w, meta.reqID)
	writeProtocolError(w, meta.proto, status, errType, message)

	rec := domain.RequestLog{
		ID:              meta.reqID,
		CreatedAt:       meta.startedAt.UTC(),
		ClientAgent:     meta.clientAgent,
		Operation:       meta.operation,
		RejectStage:     rejectStage,
		InboundProtocol: meta.proto,
		RequestedModel:  requestedModel,
		StatusCode:      status,
		ErrorClass:      errClass,
		ErrorMessage:    truncateString(message, maxErrorMessageLen),
		TotalMs:         nonNegativeMs(h.nowFn().Sub(meta.startedAt)),
	}
	if clientKey != nil {
		rec.ClientKeyID = clientKey.ID
	}
	if group != nil {
		rec.GroupID = group.ID
		rec.RoutingStrategy = group.RoutingStrategy
	}
	h.recordLog(rec)
}

func (h *Handler) handleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	h.handleForward(w, r, domain.ProtocolAnthropic, "messages")
}

func (h *Handler) handleOpenAIChat(w http.ResponseWriter, r *http.Request) {
	h.handleForward(w, r, domain.ProtocolOpenAIChat, "chat")
}

func (h *Handler) handleOpenAIResponses(w http.ResponseWriter, r *http.Request) {
	h.handleForward(w, r, domain.ProtocolOpenAIResponses, "responses")
}

func (h *Handler) handleGeminiModels(w http.ResponseWriter, r *http.Request) {
	h.handleForward(w, r, domain.ProtocolGemini, "generate")
}

func (h *Handler) handleForward(w http.ResponseWriter, r *http.Request, proto domain.Protocol, operation string) {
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

	body, ok := h.readBody(w, r, meta, clientKey, group)
	if !ok {
		return
	}

	requestedModel, isStream, geminiAction, err := extractModelAndStream(proto, r, body)
	if err != nil {
		h.rejectAndLog(w, meta, clientKey, group, "", http.StatusBadRequest, "invalid_request_error", domain.ErrClassClientInvalid, "payload_parse", err.Error())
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

	var fp FingerprintResult
	if h.fingerprint != nil {
		fp = h.fingerprint(proto, body)
	}
	if fp.PreviousResponseID == "" && proto == domain.ProtocolOpenAIResponses {
		fp.PreviousResponseID = strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String())
	}

	estTokens := fp.EstimatedInputTokens
	if estTokens <= 0 {
		estTokens = fallbackByteTokenEstimate(body)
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

	shape := protocol.InspectRequestShape(proto, body, estTokens, isStream)
	explicitSessionID := extractExplicitSessionID(r, body)

	if h.executor == nil {
		if clientRateReserved && estTokens > 0 {
			h.rateLimiter.ReconcileTokens("client_key", clientKey.ID, -estTokens)
		}
		h.rejectAndLog(w, meta, clientKey, group, requestedModel, http.StatusServiceUnavailable, "api_error", domain.ErrClassServerOrTransport, "executor_unavailable", "execution engine not initialized")
		return
	}

	execReq := ExecRequest{
		RequestID:            meta.reqID,
		ClientKey:            clientKey,
		ClientAgent:          meta.clientAgent,
		Group:                group,
		InboundProtocol:      proto,
		Operation:            operation,
		RequestedModel:       requestedModel,
		Stream:               isStream,
		GeminiAction:         geminiAction,
		RawBody:              body,
		InboundHeaders:       sanitizeForwardHeaders(r.Header),
		Candidates:           candidates,
		ExplicitSessionID:    explicitSessionID,
		PreviousResponseID:   fp.PreviousResponseID,
		ChainFingerprints:    fp.ChainFingerprints,
		EstimatedInputTokens: estTokens,
		ExtendedCache1h:      fp.ExtendedCache1h,
		ContextCompacted:     fp.ContextCompacted,
		RequiredCapabilities: shape.Capabilities,
		RequestShape:         &shape,
	}

	res := h.executor.Execute(r.Context(), w, execReq)

	if clientRateReserved && h.rateLimiter != nil {
		actualTokens := int(res.InputTokens + res.OutputTokens)
		if actualTokens > 0 && actualTokens != estTokens {
			h.rateLimiter.ReconcileTokens("client_key", clientKey.ID, actualTokens-estTokens)
		}
	}

	totalMs := res.TotalMs
	if totalMs <= 0 {
		totalMs = nonNegativeMs(h.nowFn().Sub(meta.startedAt))
	}

	groupID := res.GroupID
	if groupID == "" {
		groupID = group.ID
	}
	strategy := res.RoutingStrategy
	if strategy == "" {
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
		logShape = &shape
	}

	h.recordLog(domain.RequestLog{
		ID:               meta.reqID,
		CreatedAt:        meta.startedAt.UTC(),
		ClientKeyID:      clientKey.ID,
		ClientAgent:      meta.clientAgent,
		Operation:        operation,
		RejectStage:      res.RejectStage,
		GroupID:          groupID,
		RoutingStrategy:  strategy,
		InboundProtocol:  proto,
		UpstreamProtocol: res.UpstreamProtocol,
		IsPassthrough:    res.IsPassthrough,
		RequestedModel:   requestedModel,
		UpstreamModel:    upstreamModel,
		UpstreamID:       res.UpstreamID,
		UpstreamKeyID:    res.UpstreamKeyID,
		StatusCode:       res.StatusCode,
		ErrorClass:       res.ErrorClass,
		ErrorMessage:     truncateString(res.ErrorMessage, maxErrorMessageLen),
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

func (h *Handler) handleAnthropicCountTokens(w http.ResponseWriter, r *http.Request) {
	const proto = domain.ProtocolAnthropic
	meta := h.newMeta(r, proto, "count_tokens")
	setRequestIDHeaders(w, meta.reqID)

	clientKey, ok := h.authenticateClient(w, r, meta)
	if !ok {
		return
	}

	group, ok := h.resolveAuthorizedGroup(w, r, meta, clientKey)
	if !ok {
		return
	}

	body, ok := h.readBody(w, r, meta, clientKey, group)
	if !ok {
		return
	}

	model := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if model == "" {
		h.rejectAndLog(w, meta, clientKey, group, "", http.StatusBadRequest, "invalid_request_error", domain.ErrClassClientInvalid, "payload_parse", "missing required field: model")
		return
	}

	if !matchModelAllowlist(clientKey.ModelAllowlist, model) {
		h.rejectAndLog(w, meta, clientKey, group, model, http.StatusForbidden, "permission_error", domain.ErrClassAuth, "model_acl", fmt.Sprintf("model %q is not allowed for this API key", model))
		return
	}

	if h.inflight != nil {
		acquired, release := h.inflight.TryAcquireClient(clientKey.ID, clientKey.MaxConcurrency)
		if !acquired {
			h.rejectAndLog(w, meta, clientKey, group, model, http.StatusTooManyRequests, "rate_limit_error", domain.ErrClassRateLimit, "client_concurrency", "client key concurrency limit exceeded")
			return
		}
		defer release()
	}

	// Prefer isomorphic Anthropic passthrough when available.
	if h.countForward != nil && h.routing != nil {
		allCandidates := h.routing.ResolveCandidates(group, model, proto)
		iso := make([]domain.Candidate, 0, len(allCandidates))
		for _, c := range allCandidates {
			if c.IsPassthrough && c.Upstream != nil && c.Upstream.Protocol == domain.ProtocolAnthropic {
				iso = append(iso, c)
			}
		}
		if len(iso) > 0 {
			if handled, err := h.countForward.ForwardCountTokens(r.Context(), w, iso, body, sanitizeForwardHeaders(r.Header)); err == nil && handled {
				return
			}
		}
	}

	// Offline fallback estimation.
	inputTokens := 0
	if h.offlineCount != nil {
		inputTokens = h.offlineCount(body)
	} else {
		inputTokens = fallbackByteTokenEstimate(body)
	}
	if inputTokens < 0 {
		inputTokens = 0
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]int{
		"input_tokens": inputTokens,
	})
}

func (h *Handler) handleListModels(w http.ResponseWriter, r *http.Request) {
	meta := h.newMeta(r, domain.ProtocolOpenAIChat, "models")
	setRequestIDHeaders(w, meta.reqID)

	clientKey, ok := h.authenticateClient(w, r, meta)
	if !ok {
		return
	}

	var groupIDs []string
	if requestedGroup := extractRequestedGroup(r); requestedGroup != "" {
		group, ok := h.resolveAuthorizedGroup(w, r, meta, clientKey)
		if !ok {
			return
		}
		groupIDs = []string{group.ID}
	} else if len(clientKey.AllowedGroupIDs) > 0 {
		groupIDs = h.resolveGroupIDList(clientKey.AllowedGroupIDs)
	} else if clientKey.DefaultGroupID != "" {
		if g, found := h.routing.FindGroup(clientKey.DefaultGroupID); found && g.Enabled {
			groupIDs = []string{g.ID}
		}
	} else if g, found := h.routing.DefaultGroup(); found && g.Enabled {
		groupIDs = []string{g.ID}
	} else {
		for _, g := range h.routing.AllGroups() {
			if g != nil && g.Enabled {
				groupIDs = append(groupIDs, g.ID)
			}
		}
	}

	rawModels := h.routing.ListModelsForGroups(groupIDs)
	nowUnix := h.nowFn().Unix()

	type modelObject struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	data := make([]modelObject, 0, len(rawModels))
	for _, m := range rawModels {
		if !matchModelAllowlist(clientKey.ModelAllowlist, m) {
			continue
		}
		data = append(data, modelObject{
			ID:      m,
			Object:  "model",
			Created: nowUnix,
			OwnedBy: "vernier",
		})
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"object": "list",
		"data":   data,
	})
}

// --- Auth, Group, and Extraction Helpers ---

func (h *Handler) authenticateClient(w http.ResponseWriter, r *http.Request, meta ingressMeta) (*domain.ClientKey, bool) {
	return h.authenticateWithToken(w, ExtractDownstreamToken(r), meta)
}

func (h *Handler) authenticateWithToken(w http.ResponseWriter, token string, meta ingressMeta) (*domain.ClientKey, bool) {
	if token == "" {
		h.rejectAndLog(w, meta, nil, nil, "", http.StatusUnauthorized, "authentication_error", domain.ErrClassAuth, "auth", "missing API key")
		return nil, false
	}
	if h.routing == nil {
		h.rejectAndLog(w, meta, nil, nil, "", http.StatusServiceUnavailable, "api_error", domain.ErrClassServerOrTransport, "auth", "routing table not ready")
		return nil, false
	}
	hash := hashSHA256Hex(token)
	ck, found := h.routing.FindClientKeyByHash(hash)
	if !found || ck == nil {
		h.rejectAndLog(w, meta, nil, nil, "", http.StatusUnauthorized, "authentication_error", domain.ErrClassAuth, "auth", "invalid API key")
		return nil, false
	}
	if !ck.Enabled {
		h.rejectAndLog(w, meta, ck, nil, "", http.StatusForbidden, "permission_error", domain.ErrClassAuth, "auth", "API key is disabled")
		return nil, false
	}
	return ck, true
}

func (h *Handler) resolveAuthorizedGroup(w http.ResponseWriter, r *http.Request, meta ingressMeta, ck *domain.ClientKey) (*domain.RouteGroup, bool) {
	reqGroup := extractRequestedGroup(r)
	var (
		group *domain.RouteGroup
		found bool
	)

	switch {
	case reqGroup != "":
		group, found = h.routing.FindGroup(reqGroup)
		if !found || group == nil {
			h.rejectAndLog(w, meta, ck, nil, "", http.StatusNotFound, "not_found_error", domain.ErrClassClientInvalid, "group_acl", fmt.Sprintf("route group %q not found", reqGroup))
			return nil, false
		}
	case strings.TrimSpace(ck.DefaultGroupID) != "":
		group, found = h.routing.FindGroup(ck.DefaultGroupID)
		if !found || group == nil {
			group, found = h.routing.DefaultGroup()
		}
	default:
		group, found = h.routing.DefaultGroup()
	}

	if !found || group == nil {
		h.rejectAndLog(w, meta, ck, nil, "", http.StatusServiceUnavailable, "api_error", domain.ErrClassServerOrTransport, "group_acl", "no default route group configured")
		return nil, false
	}
	if !group.Enabled {
		h.rejectAndLog(w, meta, ck, group, "", http.StatusForbidden, "permission_error", domain.ErrClassAuth, "group_acl", fmt.Sprintf("route group %q is disabled", group.Slug))
		return nil, false
	}
	if !isGroupAllowed(ck.AllowedGroupIDs, group) {
		h.rejectAndLog(w, meta, ck, group, "", http.StatusForbidden, "permission_error", domain.ErrClassAuth, "group_acl", fmt.Sprintf("API key is not permitted to access group %q", group.Slug))
		return nil, false
	}
	return group, true
}

func (h *Handler) resolveGroupIDList(allowed []string) []string {
	ids := make([]string, 0, len(allowed))
	seen := make(map[string]struct{}, len(allowed))
	for _, idOrSlug := range allowed {
		g, ok := h.routing.FindGroup(idOrSlug)
		if !ok || g == nil || !g.Enabled {
			continue
		}
		if _, dup := seen[g.ID]; dup {
			continue
		}
		seen[g.ID] = struct{}{}
		ids = append(ids, g.ID)
	}
	return ids
}

func (h *Handler) hasConfiguredFallbacks(group *domain.RouteGroup, requestedModel string) bool {
	if group == nil {
		return false
	}
	if len(group.FallbackGroupIDs) > 0 {
		return true
	}
	if len(group.ModelFallbacks) == 0 {
		return false
	}
	if ext, ok := h.routing.(domain.ExtendedRoutingProvider); ok {
		return len(ext.ResolveFallbackModels(group, requestedModel)) > 0
	}
	for pattern, targets := range group.ModelFallbacks {
		if len(targets) == 0 {
			continue
		}
		p := strings.TrimSpace(pattern)
		if p == "" {
			continue
		}
		if p == "*" || p == requestedModel {
			return true
		}
		if matched, err := doublestar.Match(p, requestedModel); err == nil && matched {
			return true
		}
	}
	return false
}

func (h *Handler) readBody(w http.ResponseWriter, r *http.Request, meta ingressMeta, ck *domain.ClientKey, group *domain.RouteGroup) ([]byte, bool) {
	data, ok := h.readRawBodyBytes(w, r, meta, ck, group)
	if !ok {
		return nil, false
	}
	if !gjson.ValidBytes(data) {
		h.rejectAndLog(w, meta, ck, group, "", http.StatusBadRequest, "invalid_request_error", domain.ErrClassClientInvalid, "payload_parse", "request body is not valid JSON")
		return nil, false
	}
	return data, true
}

func (h *Handler) readRawBodyBytes(w http.ResponseWriter, r *http.Request, meta ingressMeta, ck *domain.ClientKey, group *domain.RouteGroup) ([]byte, bool) {
	if r.Body == nil {
		h.rejectAndLog(w, meta, ck, group, "", http.StatusBadRequest, "invalid_request_error", domain.ErrClassClientInvalid, "payload_parse", "request body is empty")
		return nil, false
	}
	defer r.Body.Close()

	limited := io.LimitReader(r.Body, h.maxBodyBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		h.rejectAndLog(w, meta, ck, group, "", http.StatusBadRequest, "invalid_request_error", domain.ErrClassClientInvalid, "payload_parse", "failed to read request body")
		return nil, false
	}
	if int64(len(data)) > h.maxBodyBytes {
		h.rejectAndLog(w, meta, ck, group, "", http.StatusRequestEntityTooLarge, "invalid_request_error", domain.ErrClassClientInvalid, "payload_parse", "request payload too large")
		return nil, false
	}
	if len(data) == 0 {
		h.rejectAndLog(w, meta, ck, group, "", http.StatusBadRequest, "invalid_request_error", domain.ErrClassClientInvalid, "payload_parse", "request body is empty")
		return nil, false
	}
	return data, true
}

func (h *Handler) estimateCostUSD(upstreamModel, keyID string, candidates []domain.Candidate, inTok, outTok, cacheRead, cacheWrite int64) float64 {
	if h.routing == nil {
		return 0
	}
	price := h.routing.MatchPrice(upstreamModel)
	if price.InputPerMillion == 0 && price.OutputPerMillion == 0 {
		return 0
	}
	mult := 1.0
	for _, c := range candidates {
		if c.Key != nil && c.Key.ID == keyID {
			if c.CostMultiplier > 0 {
				mult = c.CostMultiplier
			}
			break
		}
	}
	inputCost := float64(inTok) * price.InputPerMillion
	cacheReadCost := float64(cacheRead) * price.InputPerMillion * price.CacheReadRatio
	cacheWriteCost := float64(cacheWrite) * price.InputPerMillion * price.CacheWriteRatio
	outputCost := float64(outTok) * price.OutputPerMillion
	return ((inputCost + cacheReadCost + cacheWriteCost + outputCost) / 1_000_000.0) * mult
}

func (h *Handler) recordLog(rec domain.RequestLog) {
	if h.logs != nil {
		h.logs.Enqueue(rec)
	}
}

func setRequestIDHeaders(w http.ResponseWriter, reqID string) {
	if w == nil || reqID == "" {
		return
	}
	w.Header().Set("X-Vernier-Request-Id", reqID)
}

func extractRequestedGroup(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.Header.Get("X-Vernier-Group"))
}

// extractClientAgent identifies a concise human-readable client label from User-Agent and protocol headers.
func extractClientAgent(r *http.Request) string {
	if r == nil {
		return ""
	}
	ua := strings.TrimSpace(r.Header.Get("User-Agent"))
	lowerUA := strings.ToLower(ua)
	beta := strings.ToLower(strings.TrimSpace(r.Header.Get("anthropic-beta")))
	orig := strings.ToLower(strings.TrimSpace(r.Header.Get("originator")))

	switch {
	case strings.Contains(lowerUA, "claude-cli") || strings.Contains(lowerUA, "claude-code") || strings.Contains(lowerUA, "claude code") || strings.Contains(beta, "claude-code"):
		return "Claude Code"
	case strings.Contains(lowerUA, "codex") || strings.Contains(orig, "codex"):
		return "Codex"
	case strings.Contains(lowerUA, "gemini-cli") || strings.Contains(lowerUA, "gemini cli") || strings.Contains(lowerUA, "gemini-code-assist") || strings.Contains(lowerUA, "google-genai"):
		return "Gemini CLI"
	case strings.Contains(lowerUA, "cursor"):
		return "Cursor"
	case strings.Contains(lowerUA, "windsurf") || strings.Contains(lowerUA, "codeium"):
		return "Windsurf"
	case strings.Contains(lowerUA, "roo-code") || strings.Contains(lowerUA, "roocode"):
		return "Roo Code"
	case strings.Contains(lowerUA, "cline"):
		return "Cline"
	case strings.Contains(lowerUA, "opencode"):
		return "OpenCode"
	case strings.Contains(lowerUA, "aider"):
		return "Aider"
	case strings.Contains(lowerUA, "cherry-studio") || strings.Contains(lowerUA, "cherrystudio"):
		return "Cherry Studio"
	case strings.Contains(lowerUA, "openai"):
		return "OpenAI SDK"
	case strings.Contains(lowerUA, "anthropic"):
		return "Anthropic SDK"
	case strings.HasPrefix(lowerUA, "curl/"):
		return "curl"
	case strings.Contains(lowerUA, "httpie"):
		return "HTTPie"
	case strings.Contains(lowerUA, "python-httpx") || strings.Contains(lowerUA, "python-requests") || strings.Contains(lowerUA, "aiohttp"):
		return "Python HTTP"
	case strings.Contains(lowerUA, "go-http-client"):
		return "Go HTTP"
	case strings.Contains(lowerUA, "undici") || strings.Contains(lowerUA, "axios") || strings.Contains(lowerUA, "node"):
		return "Node.js"
	}

	if ua != "" {
		token := ua
		if idx := strings.IndexAny(token, " \t"); idx > 0 {
			token = token[:idx]
		}
		if idx := strings.IndexByte(token, '/'); idx > 0 {
			token = token[:idx]
		}
		token = strings.TrimSpace(token)
		if len(token) > 48 {
			token = token[:48]
		}
		return token
	}
	if beta != "" {
		return "Anthropic Client"
	}
	return ""
}

// ExtractDownstreamToken extracts a downstream API key from Authorization Bearer, x-api-key, x-goog-api-key, or ?key=.
func ExtractDownstreamToken(r *http.Request) string {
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
	if tok := strings.TrimSpace(r.URL.Query().Get("key")); tok != "" {
		return tok
	}
	return ""
}

func extractModelAndStream(proto domain.Protocol, r *http.Request, body []byte) (model string, isStream bool, geminiAction string, err error) {
	if proto == domain.ProtocolGemini {
		wildcard := strings.TrimPrefix(chi.URLParam(r, "*"), "/")
		wildcard = strings.TrimPrefix(wildcard, "models/")
		if idx := strings.LastIndex(wildcard, ":"); idx >= 0 {
			model = strings.TrimSpace(wildcard[:idx])
			geminiAction = strings.TrimSpace(wildcard[idx+1:])
		} else {
			model = strings.TrimSpace(wildcard)
			geminiAction = "generateContent"
		}
		if model == "" {
			model = strings.TrimSpace(gjson.GetBytes(body, "model").String())
		}
		if model == "" {
			return "", false, "", errors.New("missing model in Gemini path")
		}
		isStream = strings.Contains(strings.ToLower(geminiAction), "stream") || strings.EqualFold(r.URL.Query().Get("alt"), "sse")
		return model, isStream, geminiAction, nil
	}

	model = strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if model == "" {
		return "", false, "", errors.New("missing required field: model")
	}
	isStream = gjson.GetBytes(body, "stream").Bool()
	return model, isStream, "", nil
}

func extractExplicitSessionID(r *http.Request, body []byte) string {
	for _, hdr := range []string{"X-Vernier-Session", "X-Session-Id", "Session-Id"} {
		if v := strings.TrimSpace(r.Header.Get(hdr)); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(gjson.GetBytes(body, "prompt_cache_key").String()); v != "" {
		return v
	}
	if v := strings.TrimSpace(gjson.GetBytes(body, "metadata.user_id").String()); v != "" {
		return v
	}
	return ""
}

func sanitizeForwardHeaders(in http.Header) http.Header {
	out := make(http.Header, len(in))
	for k, vals := range in {
		lower := strings.ToLower(k)
		switch lower {
		case "authorization",
			"x-api-key",
			"x-goog-api-key",
			"host",
			"content-length",
			"connection",
			"transfer-encoding",
			"upgrade",
			"sec-websocket-key",
			"sec-websocket-version",
			"sec-websocket-extensions",
			"sec-websocket-protocol",
			"x-vernier-group",
			"x-vernier-session":
			continue
		}
		cp := make([]string, len(vals))
		copy(cp, vals)
		out[k] = cp
	}
	return out
}

func isGroupAllowed(allowed []string, group *domain.RouteGroup) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, a := range allowed {
		if a == group.ID || a == group.Slug {
			return true
		}
	}
	return false
}

func matchModelAllowlist(allowlist []string, model string) bool {
	if len(allowlist) == 0 {
		return true
	}
	for _, pattern := range allowlist {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if pattern == "*" || pattern == model {
			return true
		}
		if matched, err := doublestar.Match(pattern, model); err == nil && matched {
			return true
		}
	}
	return false
}

func writeProtocolError(w http.ResponseWriter, proto domain.Protocol, status int, errType, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	switch proto {
	case domain.ProtocolAnthropic:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    errType,
				"message": message,
			},
		})
	case domain.ProtocolGemini:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"code":    status,
				"message": message,
				"status":  geminiStatusFromHTTP(status),
			},
		})
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"message": message,
				"type":    errType,
				"code":    errType,
			},
		})
	}
}

func geminiStatusFromHTTP(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	default:
		return "UNAVAILABLE"
	}
}

func fallbackByteTokenEstimate(body []byte) int {
	n := len(body) / 4
	if n < 1 && len(body) > 0 {
		return 1
	}
	return n
}

func nonNegativeMs(d time.Duration) int64 {
	ms := d.Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}

func hashSHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func newRequestID() string {
	id, err := uuid.NewV7()
	if err != nil {
		id = uuid.New()
	}
	return "req_" + strings.ReplaceAll(id.String(), "-", "")
}

func truncateString(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes]
}

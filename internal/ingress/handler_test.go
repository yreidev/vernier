package ingress

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/ratelimit"
)

type mockRouting struct {
	groups     map[string]*domain.RouteGroup
	clientKeys map[string]*domain.ClientKey
	candidates map[string][]domain.Candidate // key: groupID + ":" + model
	modelsByG  map[string][]string
	price      domain.ModelPrice
}

func (m *mockRouting) Reload(_ context.Context) error { return nil }
func (m *mockRouting) FindGroup(idOrSlug string) (*domain.RouteGroup, bool) {
	if g, ok := m.groups[idOrSlug]; ok {
		return g, true
	}
	for _, g := range m.groups {
		if g.Slug == idOrSlug {
			return g, true
		}
	}
	return nil, false
}
func (m *mockRouting) DefaultGroup() (*domain.RouteGroup, bool) {
	return m.FindGroup("default")
}
func (m *mockRouting) FindClientKeyByHash(hash string) (*domain.ClientKey, bool) {
	ck, ok := m.clientKeys[hash]
	return ck, ok
}
func (m *mockRouting) ResolveCandidates(group *domain.RouteGroup, requestedModel string, _ domain.Protocol) []domain.Candidate {
	return m.candidates[group.ID+":"+requestedModel]
}
func (m *mockRouting) ListModelsForGroups(groupIDs []string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, gid := range groupIDs {
		for _, mdl := range m.modelsByG[gid] {
			if _, ok := seen[mdl]; !ok {
				seen[mdl] = struct{}{}
				out = append(out, mdl)
			}
		}
	}
	return out
}
func (m *mockRouting) AllUpstreams() []*domain.Upstream { return nil }
func (m *mockRouting) AllGroups() []*domain.RouteGroup {
	out := make([]*domain.RouteGroup, 0, len(m.groups))
	for _, g := range m.groups {
		out = append(out, g)
	}
	return out
}
func (m *mockRouting) FindUpstreamKey(_ string) (*domain.Upstream, *domain.UpstreamKey, bool) {
	return nil, nil, false
}
func (m *mockRouting) MatchPrice(_ string) domain.ModelPrice { return m.price }

type mockInflight struct {
	mu       sync.Mutex
	active   map[string]int
	released int
}

func (i *mockInflight) TryAcquireUpstream(_ string, _ int) (int, func()) { return 1, func() {} }
func (i *mockInflight) ActiveUpstream(_ string) int                      { return 0 }
func (i *mockInflight) TotalActive() int                                 { return 0 }
func (i *mockInflight) TryAcquireClient(clientKeyID string, limit int) (bool, func()) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.active == nil {
		i.active = make(map[string]int)
	}
	if limit > 0 && i.active[clientKeyID] >= limit {
		return false, func() {}
	}
	i.active[clientKeyID]++
	var once sync.Once
	return true, func() {
		once.Do(func() {
			i.mu.Lock()
			i.active[clientKeyID]--
			i.released++
			i.mu.Unlock()
		})
	}
}

type mockExecutor struct {
	mu          sync.Mutex
	lastReq     domain.ExecRequest
	lastRawReq  domain.RawExecRequest
	lastWSReq   domain.RawExecRequest
	called      int
	rawCalled   int
	wsCalled    int
	respBody    string
	rawRespBody string
	result      domain.ExecResult
	rawResult   domain.ExecResult
	wsResult    domain.ExecResult
}

func (e *mockExecutor) Execute(_ context.Context, w http.ResponseWriter, req domain.ExecRequest) domain.ExecResult {
	e.mu.Lock()
	e.lastReq = req
	e.called++
	body := e.respBody
	res := e.result
	e.mu.Unlock()

	if res.StatusCode == 0 {
		res.StatusCode = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.StatusCode)
	if body != "" {
		_, _ = w.Write([]byte(body))
	}
	return res
}

func (e *mockExecutor) ExecuteRaw(_ context.Context, w http.ResponseWriter, req domain.RawExecRequest) domain.ExecResult {
	e.mu.Lock()
	e.lastRawReq = req
	e.rawCalled++
	body := e.rawRespBody
	res := e.rawResult
	e.mu.Unlock()

	if res.StatusCode == 0 {
		res.StatusCode = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.StatusCode)
	if body != "" {
		_, _ = w.Write([]byte(body))
	}
	return res
}

func (e *mockExecutor) ProxyRealtimeWS(_ context.Context, w http.ResponseWriter, _ *http.Request, req domain.RawExecRequest) domain.ExecResult {
	e.mu.Lock()
	e.lastWSReq = req
	e.wsCalled++
	res := e.wsResult
	e.mu.Unlock()

	if res.StatusCode == 0 {
		res.StatusCode = http.StatusOK
	}
	w.WriteHeader(res.StatusCode)
	return res
}

type mockLogWriter struct {
	mu   sync.Mutex
	logs []domain.RequestLog
}

func (l *mockLogWriter) Enqueue(rec domain.RequestLog) {
	l.mu.Lock()
	l.logs = append(l.logs, rec)
	l.mu.Unlock()
}

func (l *mockLogWriter) snapshot() []domain.RequestLog {
	l.mu.Lock()
	defer l.mu.Unlock()
	cp := make([]domain.RequestLog, len(l.logs))
	copy(cp, l.logs)
	return cp
}

type mockCountTokensForwarder struct {
	handled bool
	called  int
}

func (f *mockCountTokensForwarder) ForwardCountTokens(_ context.Context, w http.ResponseWriter, _ []domain.Candidate, _ []byte, _ http.Header) (bool, error) {
	f.called++
	if !f.handled {
		return false, nil
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"input_tokens":777}`))
	return true, nil
}

func setupIngressTest() (http.Handler, *mockRouting, *mockInflight, *mockExecutor, *mockLogWriter, *mockCountTokensForwarder, *ratelimit.Limiter) {
	defaultGroup := &domain.RouteGroup{
		ID:              "grp_default",
		Slug:            "default",
		Name:            "Default",
		RoutingStrategy: domain.StrategyAutoCost,
		Enabled:         true,
	}
	prodGroup := &domain.RouteGroup{
		ID:              "grp_prod",
		Slug:            "claude-prod",
		Name:            "Claude Prod",
		RoutingStrategy: domain.StrategyAutoSpeed,
		Enabled:         true,
	}
	fallbackGroup := &domain.RouteGroup{
		ID:               "grp_fallback",
		Slug:             "fallback-only",
		Name:             "Fallback Only",
		RoutingStrategy:  domain.StrategyAutoCost,
		FallbackGroupIDs: []string{"grp_default"},
		ModelFallbacks:   map[string][]string{"claude-opus-*": {"claude-sonnet-4"}},
		Enabled:          true,
	}

	tokenActive := "sk-vrn-active-token"
	tokenDisabled := "sk-vrn-disabled-token"
	tokenRestricted := "sk-vrn-restricted-token"
	tokenRateLimited := "sk-vrn-ratelimited-token"

	activeCK := &domain.ClientKey{
		ID:              "ck_active",
		Name:            "active",
		TokenHash:       domain.HashTokenSHA256(tokenActive),
		AllowedGroupIDs: []string{"grp_default", "grp_prod", "grp_fallback"},
		DefaultGroupID:  "grp_default",
		ModelAllowlist:  []string{"claude-*", "gpt-5*", "gpt-4o*", "gemini-2.5-*", "text-embedding-*", "bge-*", "dall-e-*", "tts-*", "whisper-*"},
		MaxConcurrency:  2,
		Enabled:         true,
	}

	rt := &mockRouting{
		groups: map[string]*domain.RouteGroup{
			"grp_default":  defaultGroup,
			"grp_prod":     prodGroup,
			"grp_fallback": fallbackGroup,
		},
		clientKeys: map[string]*domain.ClientKey{
			domain.HashTokenSHA256(tokenActive): activeCK,
			domain.HashTokenSHA256(tokenDisabled): {
				ID:        "ck_disabled",
				Name:      "disabled",
				TokenHash: domain.HashTokenSHA256(tokenDisabled),
				Enabled:   false,
			},
			domain.HashTokenSHA256(tokenRestricted): {
				ID:              "ck_restricted",
				Name:            "restricted",
				TokenHash:       domain.HashTokenSHA256(tokenRestricted),
				AllowedGroupIDs: []string{"grp_default"},
				DefaultGroupID:  "grp_default",
				ModelAllowlist:  []string{"claude-sonnet-*"},
				MaxConcurrency:  1,
				Enabled:         true,
			},
			domain.HashTokenSHA256(tokenRateLimited): {
				ID:              "ck_ratelimited",
				Name:            "ratelimited",
				TokenHash:       domain.HashTokenSHA256(tokenRateLimited),
				AllowedGroupIDs: []string{"grp_default"},
				DefaultGroupID:  "grp_default",
				ModelAllowlist:  []string{"*"},
				MaxConcurrency:  10,
				RPMLimit:        1,
				TPMLimit:        50000,
				Enabled:         true,
			},
		},
		candidates: map[string][]domain.Candidate{
			"grp_default:claude-sonnet-4": {
				{
					GroupID:        "grp_default",
					Upstream:       &domain.Upstream{ID: "up_ant", Name: "Ant", Protocol: domain.ProtocolAnthropic},
					Key:            &domain.UpstreamKey{ID: "uk_ant_1", Name: "K1"},
					UpstreamModel:  "claude-sonnet-4",
					IsPassthrough:  true,
					CostMultiplier: 0.5,
				},
			},
			"grp_prod:claude-sonnet-4": {
				{
					GroupID:        "grp_prod",
					Upstream:       &domain.Upstream{ID: "up_ant_prod", Name: "AntProd", Protocol: domain.ProtocolAnthropic},
					Key:            &domain.UpstreamKey{ID: "uk_ant_p1", Name: "P1"},
					UpstreamModel:  "claude-sonnet-4",
					IsPassthrough:  true,
					CostMultiplier: 1.0,
				},
			},
			"grp_default:gpt-5": {
				{
					GroupID:        "grp_default",
					Upstream:       &domain.Upstream{ID: "up_oai", Name: "OAI", Protocol: domain.ProtocolOpenAIChat},
					Key:            &domain.UpstreamKey{ID: "uk_oai_1", Name: "O1"},
					UpstreamModel:  "gpt-5",
					IsPassthrough:  true,
					CostMultiplier: 1.0,
				},
			},
			"grp_default:gemini-2.5-pro": {
				{
					GroupID:        "grp_default",
					Upstream:       &domain.Upstream{ID: "up_gem", Name: "Gem", Protocol: domain.ProtocolGemini},
					Key:            &domain.UpstreamKey{ID: "uk_gem_1", Name: "G1"},
					UpstreamModel:  "gemini-2.5-pro",
					IsPassthrough:  true,
					CostMultiplier: 1.0,
				},
			},
			"grp_default:text-embedding-3-small": {
				{
					GroupID:        "grp_default",
					Upstream:       &domain.Upstream{ID: "up_oai", Name: "OAI", Protocol: domain.ProtocolOpenAIChat},
					Key:            &domain.UpstreamKey{ID: "uk_oai_1", Name: "O1"},
					UpstreamModel:  "text-embedding-3-small",
					IsPassthrough:  true,
					CostMultiplier: 1.0,
				},
			},
			"grp_default:bge-reranker-v2": {
				{
					GroupID:        "grp_default",
					Upstream:       &domain.Upstream{ID: "up_oai", Name: "OAI", Protocol: domain.ProtocolOpenAIChat},
					Key:            &domain.UpstreamKey{ID: "uk_oai_1", Name: "O1"},
					UpstreamModel:  "bge-reranker-v2",
					IsPassthrough:  true,
					CostMultiplier: 1.0,
				},
			},
			"grp_default:dall-e-3": {
				{
					GroupID:        "grp_default",
					Upstream:       &domain.Upstream{ID: "up_oai", Name: "OAI", Protocol: domain.ProtocolOpenAIChat},
					Key:            &domain.UpstreamKey{ID: "uk_oai_1", Name: "O1"},
					UpstreamModel:  "dall-e-3",
					IsPassthrough:  true,
					CostMultiplier: 1.0,
				},
			},
			"grp_default:tts-1": {
				{
					GroupID:        "grp_default",
					Upstream:       &domain.Upstream{ID: "up_oai", Name: "OAI", Protocol: domain.ProtocolOpenAIChat},
					Key:            &domain.UpstreamKey{ID: "uk_oai_1", Name: "O1"},
					UpstreamModel:  "tts-1",
					IsPassthrough:  true,
					CostMultiplier: 1.0,
				},
			},
			"grp_default:whisper-1": {
				{
					GroupID:        "grp_default",
					Upstream:       &domain.Upstream{ID: "up_oai", Name: "OAI", Protocol: domain.ProtocolOpenAIChat},
					Key:            &domain.UpstreamKey{ID: "uk_oai_1", Name: "O1"},
					UpstreamModel:  "whisper-1",
					IsPassthrough:  true,
					CostMultiplier: 1.0,
				},
			},
			"grp_default:gpt-4o-realtime-preview": {
				{
					GroupID:        "grp_default",
					Upstream:       &domain.Upstream{ID: "up_oai", Name: "OAI", Protocol: domain.ProtocolOpenAIChat},
					Key:            &domain.UpstreamKey{ID: "uk_oai_1", Name: "O1"},
					UpstreamModel:  "gpt-4o-realtime-preview",
					IsPassthrough:  true,
					CostMultiplier: 1.0,
				},
			},
		},
		modelsByG: map[string][]string{
			"grp_default": {"claude-sonnet-4", "gpt-5", "gemini-2.5-pro"},
			"grp_prod":    {"claude-sonnet-4", "claude-opus-4", "o3-pro"},
		},
		price: domain.ModelPrice{
			InputPerMillion:  3.0,
			OutputPerMillion: 15.0,
			CacheReadRatio:   0.1,
			CacheWriteRatio:  1.25,
		},
	}

	inf := &mockInflight{}
	rl := ratelimit.NewLimiter()
	exec := &mockExecutor{
		respBody:    `{"ok":true}`,
		rawRespBody: `{"object":"list","data":[]}`,
		result: domain.ExecResult{
			UpstreamProtocol: domain.ProtocolAnthropic,
			IsPassthrough:    true,
			UpstreamID:       "up_ant",
			UpstreamKeyID:    "uk_ant_1",
			UpstreamModel:    "claude-sonnet-4",
			StatusCode:       200,
			Attempts:         1,
			InputTokens:      1000,
			OutputTokens:     200,
			CacheReadTokens:  500,
		},
		rawResult: domain.ExecResult{
			UpstreamProtocol: domain.ProtocolOpenAIChat,
			IsPassthrough:    true,
			UpstreamID:       "up_oai",
			UpstreamKeyID:    "uk_oai_1",
			StatusCode:       200,
			Attempts:         1,
			InputTokens:      64,
		},
		wsResult: domain.ExecResult{
			UpstreamProtocol: domain.ProtocolOpenAIChat,
			IsPassthrough:    true,
			UpstreamID:       "up_oai",
			UpstreamKeyID:    "uk_oai_1",
			UpstreamModel:    "gpt-4o-realtime-preview",
			StatusCode:       200,
			Attempts:         1,
			InputTokens:      120,
			OutputTokens:     80,
		},
	}
	logs := &mockLogWriter{}
	cf := &mockCountTokensForwarder{}

	h := NewHandler(Config{
		Routing:              rt,
		Inflight:             inf,
		RateLimiter:          rl,
		Executor:             exec,
		RawExecutor:          exec,
		CountTokensForwarder: cf,
		FingerprintExtractor: func(_ domain.Protocol, _ []byte) FingerprintResult {
			return FingerprintResult{
				ChainFingerprints:    []string{"fp0", "fp1"},
				EstimatedInputTokens: 3200,
			}
		},
		OfflineTokenCounter: func(_ []byte) int { return 123 },
		LogWriter:           logs,
	})

	return h.Router(), rt, inf, exec, logs, cf, rl
}

func TestIngress_AuthExtractionAndAllowlistAndGroup(t *testing.T) {
	router, _, inf, exec, logs, _, _ := setupIngressTest()

	// 1. Missing token -> 401 + logged with reject_stage="auth"
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4"}`))
	req.Header.Set("User-Agent", "claude-cli/1.0.3")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing token, got %d", rec.Code)
	}
	if rec.Header().Get("X-Vernier-Request-Id") == "" {
		t.Fatalf("expected X-Vernier-Request-Id header")
	}

	// 2. Disabled client key -> 403 + logged with reject_stage="auth"
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4"}`))
	req.Header.Set("x-api-key", "sk-vrn-disabled-token")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disabled key, got %d", rec.Code)
	}

	// 3. Model blocked by allowlist -> 403 + logged with reject_stage="model_acl"
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5"}`))
	req.Header.Set("Authorization", "Bearer sk-vrn-restricted-token")
	req.Header.Set("User-Agent", "Cursor/0.48.0")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed model, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Disallowed X-Vernier-Group -> 403 + logged with reject_stage="group_acl"
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4"}`))
	req.Header.Set("x-api-key", "sk-vrn-restricted-token")
	req.Header.Set("X-Vernier-Group", "claude-prod")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized group, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. Authorized X-Vernier-Group -> 200, stripped auth headers, fingerprint + shape + log recorded
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{
		"model":"claude-sonnet-4",
		"stream":true,
		"thinking":{"type":"enabled","budget_tokens":1024},
		"tools":[{"name":"search","input_schema":{"type":"object"}}],
		"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"AA=="}}]}]
	}`))
	req.Header.Set("x-api-key", "sk-vrn-active-token")
	req.Header.Set("X-Vernier-Group", "claude-prod")
	req.Header.Set("anthropic-beta", "prompt-caching-2024-07-31,claude-code-20250219")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if exec.lastReq.Group.Slug != "claude-prod" {
		t.Fatalf("expected X-Vernier-Group claude-prod, got %q", exec.lastReq.Group.Slug)
	}
	if exec.lastReq.ClientAgent != "Claude Code" {
		t.Fatalf("expected ClientAgent=Claude Code, got %q", exec.lastReq.ClientAgent)
	}
	if exec.lastReq.Headers.Get("x-api-key") != "" || exec.lastReq.Headers.Get("X-Vernier-Group") != "" {
		t.Fatalf("downstream auth and routing group headers must be stripped before forwarding")
	}
	if exec.lastReq.Headers.Get("anthropic-beta") == "" {
		t.Fatalf("anthropic-beta header must be preserved")
	}
	if len(exec.lastReq.AffinityLookup.ChainFingerprints) != 2 || exec.lastReq.EstimatedInputTokens != 3200 {
		t.Fatalf("expected extracted fingerprints to reach executor, got %+v", exec.lastReq.AffinityLookup.ChainFingerprints)
	}
	if exec.lastReq.RequestShape == nil || len(exec.lastReq.RequiredCapabilities) < 3 {
		t.Fatalf("expected inspected RequestShape & RequiredCapabilities (vision/tools/thinking), got shape=%+v caps=%+v", exec.lastReq.RequestShape, exec.lastReq.RequiredCapabilities)
	}
	if inf.released != 1 {
		t.Fatalf("expected client concurrency lease released once, got %d", inf.released)
	}

	recorded := logs.snapshot()
	if len(recorded) != 5 {
		t.Fatalf("expected all 5 requests (4 pre-rejections + 1 success) logged, got %d: %+v", len(recorded), recorded)
	}
	if recorded[0].RejectStage != "auth" || recorded[0].StatusCode != 401 || recorded[0].ClientAgent != "Claude Code" || recorded[0].Operation != "messages" {
		t.Fatalf("unexpected log[0]: %+v", recorded[0])
	}
	if recorded[1].RejectStage != "auth" || recorded[1].StatusCode != 403 || recorded[1].ClientKeyID != "ck_disabled" {
		t.Fatalf("unexpected log[1]: %+v", recorded[1])
	}
	if recorded[2].RejectStage != "model_acl" || recorded[2].StatusCode != 403 || recorded[2].ClientAgent != "Cursor" || recorded[2].RequestedModel != "gpt-5" {
		t.Fatalf("unexpected log[2]: %+v", recorded[2])
	}
	if recorded[3].RejectStage != "group_acl" || recorded[3].StatusCode != 403 || recorded[3].GroupID != "grp_prod" {
		t.Fatalf("unexpected log[3]: %+v", recorded[3])
	}
	if recorded[4].StatusCode != 200 || recorded[4].EstimatedCostUSD <= 0 || recorded[4].RequestShape == nil || recorded[4].Operation != "messages" {
		t.Fatalf("unexpected log[4]: %+v", recorded[4])
	}
}

func TestIngress_AllProtocolEndpointsAndConcurrencyAndRateLimit(t *testing.T) {
	router, _, inf, exec, logs, _, rl := setupIngressTest()

	// Gemini via ?key= query parameter & streamGenerateContent
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent?key=sk-vrn-active-token", strings.NewReader(`{"contents":[]}`))
	req.Header.Set("User-Agent", "gemini-cli/0.2.1")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("gemini expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if exec.lastReq.InboundProtocol != domain.ProtocolGemini || exec.lastReq.RequestedModel != "gemini-2.5-pro" || !exec.lastReq.Stream || exec.lastReq.GeminiAction != "streamGenerateContent" {
		t.Fatalf("unexpected gemini ExecRequest: proto=%s model=%s stream=%v action=%s", exec.lastReq.InboundProtocol, exec.lastReq.RequestedModel, exec.lastReq.Stream, exec.lastReq.GeminiAction)
	}
	if exec.lastReq.ClientAgent != "Gemini CLI" {
		t.Fatalf("expected ClientAgent=Gemini CLI, got %q", exec.lastReq.ClientAgent)
	}

	// OpenAI Responses with previous_response_id
	req = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5","previous_response_id":"resp_xyz"}`))
	req.Header.Set("Authorization", "Bearer sk-vrn-active-token")
	req.Header.Set("User-Agent", "codex-cli/0.1")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("responses expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if exec.lastReq.InboundProtocol != domain.ProtocolOpenAIResponses || exec.lastReq.AffinityLookup.PreviousResponseID != "resp_xyz" || exec.lastReq.ClientAgent != "Codex" {
		t.Fatalf("unexpected responses ExecRequest: proto=%s prev=%q agent=%q", exec.lastReq.InboundProtocol, exec.lastReq.AffinityLookup.PreviousResponseID, exec.lastReq.ClientAgent)
	}

	// Client concurrency limit exceeded -> 429 logged as client_concurrency
	ok, release := inf.TryAcquireClient("ck_restricted", 1)
	if !ok {
		t.Fatalf("expected first acquire to succeed")
	}
	defer release()

	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4"}`))
	req.Header.Set("x-api-key", "sk-vrn-restricted-token")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when concurrency exhausted, got %d", rec.Code)
	}

	// Client RPM rate limit: 1st succeeds & reconciles actual tokens (1200 vs 3200 est), 2nd gets 429 client_ratelimit logged!
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4"}`))
	req.Header.Set("x-api-key", "sk-vrn-ratelimited-token")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 1st request under RPM=1 to succeed, got %d: %s", rec.Code, rec.Body.String())
	}
	snap := rl.Snapshot("client_key", "ck_ratelimited", 1, 50000)
	if snap.CurrentRPM != 1 || snap.CurrentTPM != 1200 {
		t.Fatalf("expected reconciled client TPM=1200 (1000+200) and RPM=1, got %+v", snap)
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4"}`))
	req.Header.Set("x-api-key", "sk-vrn-ratelimited-token")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 2nd request under RPM=1 to return 429, got %d", rec.Code)
	}

	recorded := logs.snapshot()
	var sawConc, sawRL bool
	for _, l := range recorded {
		if l.RejectStage == "client_concurrency" && l.StatusCode == 429 {
			sawConc = true
		}
		if l.RejectStage == "client_ratelimit" && l.StatusCode == 429 {
			sawRL = true
		}
	}
	if !sawConc || !sawRL {
		t.Fatalf("expected both client_concurrency and client_ratelimit rejections logged, got %+v", recorded)
	}
}

func TestIngress_FallbackGroupAndModelPassThroughToExecutor(t *testing.T) {
	router, _, _, exec, _, _, _ := setupIngressTest()

	// grp_fallback has 0 direct candidates for claude-opus-4, but has FallbackGroupIDs & ModelFallbacks -> MUST pass to executor!
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-opus-4","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "sk-vrn-active-token")
	req.Header.Set("X-Vernier-Group", "fallback-only")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected group with fallbacks to pass through to executor, got %d: %s", rec.Code, rec.Body.String())
	}
	if exec.called != 1 || len(exec.lastReq.Candidates) != 0 || exec.lastReq.Group.Slug != "fallback-only" {
		t.Fatalf("expected executor invoked with fallback-only group, called=%d cands=%d", exec.called, len(exec.lastReq.Candidates))
	}
}

func TestIngress_MultimodalAndRealtimeRoutes(t *testing.T) {
	router, _, _, exec, logs, _, _ := setupIngressTest()

	// 1. POST /v1/embeddings
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"text-embedding-3-small","input":"hello world"}`))
	req.Header.Set("Authorization", "Bearer sk-vrn-active-token")
	req.Header.Set("User-Agent", "openai-python/1.75.0")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("embeddings expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if exec.lastRawReq.Operation != "embeddings" || exec.lastRawReq.RequestedModel != "text-embedding-3-small" || exec.lastRawReq.ClientAgent != "OpenAI SDK" {
		t.Fatalf("unexpected embeddings raw req: %+v", exec.lastRawReq)
	}

	// 2. POST /v1/rerank
	req = httptest.NewRequest(http.MethodPost, "/v1/rerank", strings.NewReader(`{"model":"bge-reranker-v2","query":"go","documents":["rust","go"]}`))
	req.Header.Set("Authorization", "Bearer sk-vrn-active-token")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || exec.lastRawReq.Operation != "rerank" {
		t.Fatalf("rerank failed: code=%d op=%q", rec.Code, exec.lastRawReq.Operation)
	}

	// 3. POST /v1/images/generations & /v1/audio/speech
	req = httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"dall-e-3","prompt":"a vernier caliper"}`))
	req.Header.Set("Authorization", "Bearer sk-vrn-active-token")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || exec.lastRawReq.Operation != "images_generations" {
		t.Fatalf("images/generations failed: code=%d op=%q", rec.Code, exec.lastRawReq.Operation)
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(`{"model":"tts-1","input":"hello","voice":"alloy"}`))
	req.Header.Set("Authorization", "Bearer sk-vrn-active-token")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || exec.lastRawReq.Operation != "audio_speech" {
		t.Fatalf("audio/speech failed: code=%d op=%q", rec.Code, exec.lastRawReq.Operation)
	}

	// 4. Multipart POST /v1/audio/transcriptions, /v1/audio/translations, /v1/images/edits
	makeMultipart := func(model, filename string) (*bytes.Buffer, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("model", model)
		fw, _ := mw.CreateFormFile("file", filename)
		_, _ = fw.Write([]byte("BINARYDATA"))
		_ = mw.Close()
		return &buf, mw.FormDataContentType()
	}

	for _, tc := range []struct {
		path string
		op   string
		mdl  string
	}{
		{"/v1/audio/transcriptions", "audio_transcriptions", "whisper-1"},
		{"/v1/audio/translations", "audio_translations", "whisper-1"},
		{"/v1/images/edits", "images_edits", "dall-e-3"},
	} {
		buf, ct := makeMultipart(tc.mdl, "sample.bin")
		req = httptest.NewRequest(http.MethodPost, tc.path, buf)
		req.Header.Set("Authorization", "Bearer sk-vrn-active-token")
		req.Header.Set("Content-Type", ct)
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || exec.lastRawReq.Operation != tc.op || exec.lastRawReq.RequestedModel != tc.mdl {
			t.Fatalf("%s failed: code=%d op=%q mdl=%q body=%s", tc.path, rec.Code, exec.lastRawReq.Operation, exec.lastRawReq.RequestedModel, rec.Body.String())
		}
	}

	// 5. GET /v1/realtime via Sec-WebSocket-Protocol openai-insecure-api-key.<tok> & ?api_key=
	req = httptest.NewRequest(http.MethodGet, "/v1/realtime?model=gpt-4o-realtime-preview", nil)
	req.Header.Set("Sec-WebSocket-Protocol", "realtime, openai-insecure-api-key.sk-vrn-active-token, openai-beta.realtime-v1")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || exec.wsCalled != 1 || exec.lastWSReq.RequestedModel != "gpt-4o-realtime-preview" {
		t.Fatalf("realtime WS via subprotocol failed: code=%d called=%d req=%+v", rec.Code, exec.wsCalled, exec.lastWSReq)
	}
	if exec.lastWSReq.Headers.Get("Sec-WebSocket-Protocol") != "" {
		t.Fatalf("Sec-WebSocket-Protocol must be stripped from forwarded headers")
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/realtime?model=gpt-4o-realtime-preview&api_key=sk-vrn-active-token&voice=alloy", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || exec.wsCalled != 2 {
		t.Fatalf("realtime WS via ?api_key= failed: code=%d called=%d", rec.Code, exec.wsCalled)
	}
	if exec.lastWSReq.Query.Get("api_key") != "" || exec.lastWSReq.Query.Get("voice") != "alloy" {
		t.Fatalf("api_key must be sanitized from forwarded query while keeping non-secret params, got %v", exec.lastWSReq.Query)
	}

	// Missing model on realtime -> 400 payload_parse logged
	req = httptest.NewRequest(http.MethodGet, "/v1/realtime?key=sk-vrn-active-token", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when realtime model missing, got %d", rec.Code)
	}

	recorded := logs.snapshot()
	if len(recorded) != 10 {
		t.Fatalf("expected 10 multimodal/realtime logs recorded, got %d", len(recorded))
	}
	if recorded[9].Operation != "realtime" || recorded[9].RejectStage != "payload_parse" || recorded[9].StatusCode != 400 {
		t.Fatalf("unexpected realtime reject log: %+v", recorded[9])
	}
}

func TestIngress_ModelsAggregationAndCountTokensFallback(t *testing.T) {
	router, _, _, _, _, cf, _ := setupIngressTest()

	// GET /v1/models aggregates allowed groups and filters by ModelAllowlist (o3-pro excluded!)
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-vrn-active-token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var modelsResp struct {
		Object string `json:"object"`
		Data   []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &modelsResp); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	if modelsResp.Object != "list" {
		t.Fatalf("expected object=list, got %q", modelsResp.Object)
	}
	ids := make(map[string]bool)
	for _, m := range modelsResp.Data {
		ids[m.ID] = true
	}
	if !ids["claude-sonnet-4"] || !ids["claude-opus-4"] || !ids["gpt-5"] || !ids["gemini-2.5-pro"] {
		t.Fatalf("missing expected aggregated models: %+v", ids)
	}
	if ids["o3-pro"] {
		t.Fatalf("o3-pro should be filtered out by client key ModelAllowlist")
	}

	// Count tokens offline fallback when passthrough forwarder declines
	cf.handled = false
	req = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"claude-sonnet-4","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "sk-vrn-active-token")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("count_tokens fallback expected 200, got %d", rec.Code)
	}
	var ct map[string]int
	_ = json.Unmarshal(rec.Body.Bytes(), &ct)
	if ct["input_tokens"] != 123 {
		t.Fatalf("expected offline count 123, got %+v", ct)
	}

	// Count tokens passthrough when isomorphic upstream handles it
	cf.handled = true
	req = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"claude-sonnet-4","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "sk-vrn-active-token")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	_ = json.Unmarshal(rec.Body.Bytes(), &ct)
	if ct["input_tokens"] != 777 {
		t.Fatalf("expected passthrough count 777, got %+v", ct)
	}
}

func TestIngress_NoCandidatesLogs503AndMalformedJSONLogs400(t *testing.T) {
	router, _, _, _, logs, _, _ := setupIngressTest()

	// Valid key via x-goog-api-key, allowed model pattern (gemini-2.5-*), but no candidates configured -> 503 + RequestLog recorded
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-ultra:generateContent", strings.NewReader(`{"contents":[]}`))
	req.Header.Set("x-goog-api-key", "sk-vrn-active-token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when no candidates, got %d: %s", rec.Code, rec.Body.String())
	}

	// Invalid JSON body -> 400 + RequestLog recorded with reject_stage="payload_parse"
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{bad json`))
	req.Header.Set("Authorization", "Bearer sk-vrn-active-token")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed JSON, got %d", rec.Code)
	}

	recorded := logs.snapshot()
	if len(recorded) != 2 {
		t.Fatalf("expected 2 rejection logs, got %d: %+v", len(recorded), recorded)
	}
	if recorded[0].StatusCode != http.StatusServiceUnavailable || recorded[0].ErrorClass != domain.ErrClassModelUnavailable || recorded[0].RejectStage != "no_candidates" {
		t.Fatalf("unexpected 503 log: %+v", recorded[0])
	}
	if recorded[1].StatusCode != http.StatusBadRequest || recorded[1].ErrorClass != domain.ErrClassClientInvalid || recorded[1].RejectStage != "payload_parse" {
		t.Fatalf("unexpected 400 log: %+v", recorded[1])
	}
}

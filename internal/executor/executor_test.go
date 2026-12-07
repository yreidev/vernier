package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/failsafe-go/failsafe-go/budget"
	"github.com/tidwall/gjson"
	"github.com/tmaxmax/go-sse"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/health"
)

// --- Test Helpers ---

type mockInflight struct {
	mu       sync.Mutex
	upstream map[string]int
	client   map[string]int
	total    atomic.Int32
}

func newMockInflight() *mockInflight {
	return &mockInflight{
		upstream: make(map[string]int),
		client:   make(map[string]int),
	}
}

func (m *mockInflight) TryAcquireUpstream(keyID string, _ int) (int, func()) {
	m.mu.Lock()
	m.upstream[keyID]++
	active := m.upstream[keyID]
	m.mu.Unlock()
	m.total.Add(1)

	var once sync.Once
	return active, func() {
		once.Do(func() {
			m.mu.Lock()
			m.upstream[keyID]--
			m.mu.Unlock()
			m.total.Add(-1)
		})
	}
}

func (m *mockInflight) ActiveUpstream(keyID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.upstream[keyID]
}

func (m *mockInflight) TryAcquireClient(clientKeyID string, limit int) (bool, func()) {
	m.mu.Lock()
	if limit > 0 && m.client[clientKeyID] >= limit {
		m.mu.Unlock()
		return false, nil
	}
	m.client[clientKeyID]++
	m.mu.Unlock()

	var once sync.Once
	return true, func() {
		once.Do(func() {
			m.mu.Lock()
			m.client[clientKeyID]--
			m.mu.Unlock()
		})
	}
}

func (m *mockInflight) ActiveClient(clientKeyID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.client[clientKeyID]
}

func (m *mockInflight) TotalActive() int {
	return int(m.total.Load())
}

type mockSession struct {
	mu            sync.Mutex
	boundRespID   string
	boundKeyID    string
	recordedAffin int
}

func (s *mockSession) ResolveAffinity(domain.AffinityLookup) (domain.AffinityMatch, bool) {
	return domain.AffinityMatch{}, false
}

func (s *mockSession) RecordAffinity(domain.AffinityRecord) {
	s.mu.Lock()
	s.recordedAffin++
	s.mu.Unlock()
}

func (s *mockSession) LookupResponseOwner(string) (string, bool) { return "", false }

func (s *mockSession) BindResponseOwner(responseID, _, _, keyID, _, _ string) {
	s.mu.Lock()
	s.boundRespID = responseID
	s.boundKeyID = keyID
	s.mu.Unlock()
}

func (s *mockSession) ListActive(time.Time) []domain.ActiveSession { return nil }
func (s *mockSession) Clear(string, string)                        {}
func (s *mockSession) ShouldKeepSticky(domain.AffinityMatch, int, domain.HealthView, float64, bool) bool {
	return false
}

// trackingRecorder wraps httptest.ResponseRecorder to assert WriteHeader is called strictly once.
type trackingRecorder struct {
	*httptest.ResponseRecorder
	writeHeaderCalls atomic.Int32
}

func newTrackingRecorder() *trackingRecorder {
	return &trackingRecorder{ResponseRecorder: httptest.NewRecorder()}
}

func (tr *trackingRecorder) WriteHeader(code int) {
	tr.writeHeaderCalls.Add(1)
	tr.ResponseRecorder.WriteHeader(code)
}

func makeCandidate(upID, keyID, baseURL string, proto domain.Protocol, model string) domain.Candidate {
	return domain.Candidate{
		GroupID: "grp-1",
		Upstream: &domain.Upstream{
			ID:       upID,
			Name:     upID,
			Protocol: proto,
			BaseURL:  baseURL,
			Enabled:  true,
		},
		Key: &domain.UpstreamKey{
			ID:             keyID,
			UpstreamID:     upID,
			Name:           keyID,
			SecretPlain:    "sk-test-" + keyID,
			MaxConcurrency: 10,
			Enabled:        true,
		},
		UpstreamModel:  model,
		IsPassthrough:  true,
		CostMultiplier: 1.0,
		Price: domain.ModelPrice{
			InputPerMillion:  3.0,
			OutputPerMillion: 15.0,
			CacheReadRatio:   0.1,
			CacheWriteRatio:  1.25,
		},
	}
}

// --- Tests ---

func TestClassifierAndParseRetryAfter(t *testing.T) {
	// ParseRetryAfter delta-seconds, HTTP-date, and Retry-After-Ms.
	if d := ParseRetryAfter(http.Header{"Retry-After": []string{"42"}}); d != 42*time.Second {
		t.Fatalf("expected 42s Retry-After, got %v", d)
	}
	if d := ParseRetryAfter(http.Header{"Retry-After-Ms": []string{"1500"}}); d != 1500*time.Millisecond {
		t.Fatalf("expected 1500ms Retry-After-Ms, got %v", d)
	}
	future := time.Now().Add(20 * time.Second).UTC().Format(http.TimeFormat)
	if d := ParseRetryAfter(http.Header{"Retry-After": []string{future}}); d < 15*time.Second || d > 22*time.Second {
		t.Fatalf("expected ~20s HTTP-date Retry-After, got %v", d)
	}

	cases := []struct {
		name      string
		status    int
		body      string
		wantClass domain.ErrorClass
		wantRetry bool
	}{
		{"client_invalid 400", 400, `{"error":{"message":"invalid temperature"}}`, domain.ErrClassClientInvalid, false},
		{"client_invalid 422", 422, `{"error":{"message":"unprocessable"}}`, domain.ErrClassClientInvalid, false},
		{"auth 401", 401, `{"error":{"message":"invalid api key"}}`, domain.ErrClassAuth, true},
		{"auth 403", 403, `{"error":{"message":"forbidden"}}`, domain.ErrClassAuth, true},
		{"payment 402", 402, `{"error":{"message":"payment required"}}`, domain.ErrClassPayment, true},
		{"payment 429 quota", 429, `{"error":{"code":"insufficient_quota","message":"You exceeded your current quota"}}`, domain.ErrClassPayment, true},
		{"rate_limit 429", 429, `{"error":{"message":"rate limit exceeded"}}`, domain.ErrClassRateLimit, true},
		{"overloaded 529", 529, `{"error":{"type":"overloaded_error","message":"Overloaded"}}`, domain.ErrClassRateLimit, true},
		{"model_unavailable 404", 404, `{"error":{"message":"model claude-x does not exist"}}`, domain.ErrClassModelUnavailable, true},
		{"model_unavailable 403", 403, `{"error":{"message":"account does not have access to model o3-pro"}}`, domain.ErrClassModelUnavailable, true},
		{"server 502", 502, `bad gateway`, domain.ErrClassServerOrTransport, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ce := ClassifyHTTPResponse(tc.status, nil, []byte(tc.body))
			if ce.Class != tc.wantClass || ce.Retryable != tc.wantRetry {
				t.Fatalf("got class=%s retryable=%v, want class=%s retryable=%v", ce.Class, ce.Retryable, tc.wantClass, tc.wantRetry)
			}
		})
	}
}

func TestINV_GATE_02_AllFourProtocolsValidFrames(t *testing.T) {
	// Anthropic
	if IsValidStreamEvent(domain.ProtocolAnthropic, sse.Event{Type: "message_start", Data: `{"type":"message_start"}`}) {
		t.Fatalf("Anthropic message_start alone must not pass ContentGate")
	}
	if !IsValidStreamEvent(domain.ProtocolAnthropic, sse.Event{Type: "content_block_delta", Data: `{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}`}) {
		t.Fatalf("Anthropic text delta must pass ContentGate")
	}
	if !IsValidStreamEvent(domain.ProtocolAnthropic, sse.Event{Type: "content_block_delta", Data: `{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"hmm"}}`}) {
		t.Fatalf("Anthropic thinking delta must pass ContentGate")
	}
	if !IsValidStreamEvent(domain.ProtocolAnthropic, sse.Event{Type: "content_block_start", Data: `{"type":"content_block_start","content_block":{"type":"tool_use","id":"t1","name":"ls"}}`}) {
		t.Fatalf("Anthropic tool_use start must pass ContentGate")
	}

	// OpenAI Chat
	if IsValidStreamEvent(domain.ProtocolOpenAIChat, sse.Event{Data: `{"choices":[{"delta":{"role":"assistant"}}]}`}) {
		t.Fatalf("OpenAI Chat empty role-only delta must not pass ContentGate")
	}
	if !IsValidStreamEvent(domain.ProtocolOpenAIChat, sse.Event{Data: `{"choices":[{"delta":{"content":"hello"}}]}`}) {
		t.Fatalf("OpenAI Chat content delta must pass ContentGate")
	}
	if !IsValidStreamEvent(domain.ProtocolOpenAIChat, sse.Event{Data: `{"choices":[{"delta":{"reasoning_content":"step 1"}}]}`}) {
		t.Fatalf("OpenAI Chat reasoning_content delta must pass ContentGate")
	}
	if !IsValidStreamEvent(domain.ProtocolOpenAIChat, sse.Event{Data: `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1"}]}}]}`}) {
		t.Fatalf("OpenAI Chat tool_calls delta must pass ContentGate")
	}

	// OpenAI Responses
	if IsValidStreamEvent(domain.ProtocolOpenAIResponses, sse.Event{Type: "response.created", Data: `{"type":"response.created","response":{"id":"resp_1"}}`}) {
		t.Fatalf("OpenAI Responses response.created alone must not pass ContentGate")
	}
	if !IsValidStreamEvent(domain.ProtocolOpenAIResponses, sse.Event{Type: "response.output_text.delta", Data: `{"type":"response.output_text.delta","delta":"ok"}`}) {
		t.Fatalf("OpenAI Responses output_text.delta must pass ContentGate")
	}
	if !IsValidStreamEvent(domain.ProtocolOpenAIResponses, sse.Event{Type: "response.completed", Data: `{"type":"response.completed","response":{"id":"resp_1","output":[{"type":"message"}]}}`}) {
		t.Fatalf("OpenAI Responses response.completed with output must pass ContentGate")
	}

	// Gemini
	if IsValidStreamEvent(domain.ProtocolGemini, sse.Event{Data: `{"candidates":[{"content":{"role":"model","parts":[]}}]}`}) {
		t.Fatalf("Gemini empty parts must not pass ContentGate")
	}
	if !IsValidStreamEvent(domain.ProtocolGemini, sse.Event{Data: `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}]}`}) {
		t.Fatalf("Gemini text part must pass ContentGate")
	}
}

func TestINV_GATE_01_03_Fake200EmptyStreamAndEmbeddedErrorFailover(t *testing.T) {
	// Healthy Upstream #2 serving valid Anthropic SSE (including >64KB tool payload to verify go-sse 10MiB limit).
	largeJSON := strings.Repeat("a", 80*1024)
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_ok\",\"usage\":{\"input_tokens\":12,\"output_tokens\":0}}}\n\n")
		fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", largeJSON)
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":99}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		if fl != nil {
			fl.Flush()
		}
	}))
	defer up2.Close()

	// Subtest A: Upstream #1 returns fake HTTP 200 empty stream (0 bytes / ping only) -> switches cleanly to Upstream #2.
	t.Run("fake_200_empty_stream_failover", func(t *testing.T) {
		up1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
			// EOF without any content_block_delta!
		}))
		defer up1.Close()

		tr := health.NewTracker()
		inf := newMockInflight()
		eng := NewEngine(EngineDeps{Health: tr, Inflight: inf})

		rec := newTrackingRecorder()
		res := eng.Execute(context.Background(), rec, domain.ExecRequest{
			Group: &domain.RouteGroup{
				ID:                    "g1",
				MaxSwitches:           2,
				FirstContentTimeoutMs: 2000,
			},
			InboundProtocol: domain.ProtocolAnthropic,
			RequestedModel:  "claude-sonnet-4",
			Operation:       "messages",
			Stream:          true,
			RawBody:         []byte(`{"model":"claude-sonnet-4","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			Candidates: []domain.Candidate{
				makeCandidate("up1", "k1", up1.URL, domain.ProtocolAnthropic, "claude-sonnet-4"),
				makeCandidate("up2", "k2", up2.URL, domain.ProtocolAnthropic, "claude-sonnet-4"),
			},
		})

		if res.Err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("expected failover success from up2, got status=%d err=%v", res.StatusCode, res.Err)
		}
		if res.UpstreamID != "up2" || res.UpstreamKeyID != "k2" {
			t.Fatalf("expected winner up2/k2, got %s/%s", res.UpstreamID, res.UpstreamKeyID)
		}
		if rec.writeHeaderCalls.Load() != 1 {
			t.Fatalf("INV-GATE-01 violated: WriteHeader called %d times, want strictly 1", rec.writeHeaderCalls.Load())
		}
		if !strings.Contains(rec.Body.String(), largeJSON) {
			t.Fatalf("expected 80KB payload from up2 without 64KB truncation")
		}
		if len(res.AttemptTrail) != 2 || res.AttemptTrail[0].ErrorClass != domain.ErrClassFake200EmptyStream || !res.AttemptTrail[1].Won {
			t.Fatalf("unexpected AttemptTrail: %+v", res.AttemptTrail)
		}
		if res.InputTokens != 12 || res.OutputTokens != 99 {
			t.Fatalf("unexpected token extraction: in=%d out=%d", res.InputTokens, res.OutputTokens)
		}
		if inf.TotalActive() != 0 {
			t.Fatalf("INV-EXEC-03 leaked inflight=%d", inf.TotalActive())
		}
	})

	// Subtest B: Upstream #1 returns HTTP 200 with embedded SSE event: error -> switches cleanly to Upstream #2.
	t.Run("fake_200_embedded_error_failover", func(t *testing.T) {
		up1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_bad\"}}\n\n")
			fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
		}))
		defer up1.Close()

		eng := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: newMockInflight()})
		rec := newTrackingRecorder()
		res := eng.Execute(context.Background(), rec, domain.ExecRequest{
			Group: &domain.RouteGroup{
				ID:                    "g1",
				MaxSwitches:           2,
				FirstContentTimeoutMs: 2000,
			},
			InboundProtocol: domain.ProtocolAnthropic,
			RequestedModel:  "claude-sonnet-4",
			Operation:       "messages",
			Stream:          true,
			RawBody:         []byte(`{"model":"claude-sonnet-4","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			Candidates: []domain.Candidate{
				makeCandidate("up1", "k1", up1.URL, domain.ProtocolAnthropic, "claude-sonnet-4"),
				makeCandidate("up2", "k2", up2.URL, domain.ProtocolAnthropic, "claude-sonnet-4"),
			},
		})

		if res.Err != nil || res.UpstreamID != "up2" {
			t.Fatalf("expected embedded error failover to up2, got up=%s err=%v", res.UpstreamID, res.Err)
		}
		if rec.writeHeaderCalls.Load() != 1 {
			t.Fatalf("WriteHeader called %d times, want 1", rec.writeHeaderCalls.Load())
		}
		if strings.Contains(rec.Body.String(), "msg_bad") || strings.Contains(rec.Body.String(), "overloaded_error") {
			t.Fatalf("INV-GATE-03 violated: leaked rejected upstream #1 bytes into client stream")
		}
		if res.AttemptTrail[0].GateVerdict != GateVerdictEmbeddedError {
			t.Fatalf("expected GateVerdictEmbeddedError on attempt 1, got %+v", res.AttemptTrail[0])
		}
	})

	// Subtest C: client_invalid (HTTP 400) must NOT retry and must NOT penalize health score.
	t.Run("client_invalid_no_retry_no_health_penalty", func(t *testing.T) {
		var up2Called atomic.Int32
		up1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"bad max_tokens"}}`)
		}))
		defer up1.Close()
		up2Check := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			up2Called.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer up2Check.Close()

		tr := health.NewTracker()
		eng := NewEngine(EngineDeps{Health: tr, Inflight: newMockInflight()})
		rec := newTrackingRecorder()
		res := eng.Execute(context.Background(), rec, domain.ExecRequest{
			Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 2, FirstContentTimeoutMs: 2000},
			InboundProtocol: domain.ProtocolAnthropic,
			RequestedModel:  "claude-sonnet-4",
			Operation:       "messages",
			Stream:          false,
			RawBody:         []byte(`{"model":"claude-sonnet-4","max_tokens":-1}`),
			Candidates: []domain.Candidate{
				makeCandidate("up1", "k1", up1.URL, domain.ProtocolAnthropic, "claude-sonnet-4"),
				makeCandidate("up2", "k2", up2Check.URL, domain.ProtocolAnthropic, "claude-sonnet-4"),
			},
		})

		if res.StatusCode != http.StatusBadRequest || res.ErrorClass != domain.ErrClassClientInvalid {
			t.Fatalf("expected 400 client_invalid passthrough, got status=%d class=%s", res.StatusCode, res.ErrorClass)
		}
		if up2Called.Load() != 0 {
			t.Fatalf("client_invalid must NOT retry upstream #2")
		}
		if hv := tr.Evaluate("k1", "claude-sonnet-4", 10, time.Now()); hv.Score != 100 || hv.Tier != domain.TierHealthy {
			t.Fatalf("client_invalid must NOT deduct health score: %+v", hv)
		}
		if !strings.Contains(rec.Body.String(), "bad max_tokens") {
			t.Fatalf("expected original 400 error body passed through verbatim, got %s", rec.Body.String())
		}
	})
}

func TestINV_GATE_04_NativeKeepalive(t *testing.T) {
	runKeepaliveCase := func(t *testing.T, proto domain.Protocol, firstFrame, lastFrame, wantKeepalive string) {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			fmt.Fprint(w, firstFrame)
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(110 * time.Millisecond)
			fmt.Fprint(w, lastFrame)
			if fl != nil {
				fl.Flush()
			}
		}))
		defer srv.Close()

		gate := NewContentGate(GateConfig{KeepaliveInterval: 35 * time.Millisecond})
		eng := NewEngine(EngineDeps{Gate: gate, Health: health.NewTracker(), Inflight: newMockInflight()})

		rec := newTrackingRecorder()
		res := eng.Execute(context.Background(), rec, domain.ExecRequest{
			Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 0, FirstContentTimeoutMs: 2000},
			InboundProtocol: proto,
			RequestedModel:  "test-model",
			Operation:       "chat",
			Stream:          true,
			RawBody:         []byte(`{"model":"test-model","stream":true}`),
			Candidates:      []domain.Candidate{makeCandidate("up1", "k1", srv.URL, proto, "test-model")},
		})

		if res.Err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("unexpected error: status=%d err=%v", res.StatusCode, res.Err)
		}
		if !strings.Contains(rec.Body.String(), wantKeepalive) {
			t.Fatalf("expected native keepalive %q in stream output, got:\n%s", wantKeepalive, rec.Body.String())
		}
	}

	t.Run("anthropic_ping_event", func(t *testing.T) {
		runKeepaliveCase(t, domain.ProtocolAnthropic,
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			"event: ping\ndata: {\"type\":\"ping\"}\n\n",
		)
	})
	t.Run("openai_comment_ping", func(t *testing.T) {
		runKeepaliveCase(t, domain.ProtocolOpenAIChat,
			"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n",
			"data: [DONE]\n\n",
			": ping\n\n",
		)
	})
}

func TestINV_EXEC_01_GlobalRetryStormBudget(t *testing.T) {
	// Verify default Engine budget exists and starts at rate 0.
	defaultEng := NewEngine(EngineDeps{})
	if defaultEng.BudgetRate() != 0 {
		t.Fatalf("expected initial budget rate 0, got %f", defaultEng.BudgetRate())
	}

	// Create a tight budget (maxRate=0.10, minConcurrency=1) and trigger concurrent retries
	// so retry concurrency exceeds budget and stops additional retries cleanly.
	var exceededCount atomic.Int32
	tightBudget := budget.NewBuilder().
		WithMaxRate(0.10).
		WithMinConcurrency(1).
		OnBudgetExceeded(func(_ budget.ExceededEvent) {
			exceededCount.Add(1)
		}).
		Build()

	upFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(40 * time.Millisecond)
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":{"message":"boom"}}`)
	}))
	defer upFail.Close()

	eng := NewEngine(EngineDeps{
		Budget:   tightBudget,
		Health:   health.NewTracker(),
		Inflight: newMockInflight(),
	})

	const workers = 6
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			rec := newTrackingRecorder()
			eng.Execute(context.Background(), rec, domain.ExecRequest{
				Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 3, FirstContentTimeoutMs: 2000},
				InboundProtocol: domain.ProtocolOpenAIChat,
				RequestedModel:  "gpt-5",
				Operation:       "chat",
				Stream:          false,
				RawBody:         []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`),
				Candidates: []domain.Candidate{
					makeCandidate("u1", fmt.Sprintf("k1-%d", idx), upFail.URL, domain.ProtocolOpenAIChat, "gpt-5"),
					makeCandidate("u2", fmt.Sprintf("k2-%d", idx), upFail.URL, domain.ProtocolOpenAIChat, "gpt-5"),
					makeCandidate("u3", fmt.Sprintf("k3-%d", idx), upFail.URL, domain.ProtocolOpenAIChat, "gpt-5"),
				},
			})
		}(i)
	}
	wg.Wait()

	if exceededCount.Load() == 0 {
		t.Fatalf("INV-EXEC-01 expected global retry storm budget to trigger OnBudgetExceeded under concurrent failures")
	}
}

func TestINV_EXEC_02_03_HedgeRacingCancelsStalledLoserAndZeroLeaks(t *testing.T) {
	up1Started := make(chan struct{}, 1)
	up1Canceled := make(chan struct{}, 1)

	// Upstream #1 stalls after sending HTTP 200 + message_start (no valid content frame!)
	// until its request context is canceled by failsafe-go hedge winner.
	up1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_slow\"}}\n\n")
		if fl != nil {
			fl.Flush()
		}
		select {
		case up1Started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
		select {
		case up1Canceled <- struct{}{}:
		default:
		}
	}))
	defer up1.Close()

	// Upstream #2 answers immediately with valid content.
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hedge-winner\"}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		if fl != nil {
			fl.Flush()
		}
	}))
	defer up2.Close()

	tr := health.NewTracker()
	inf := newMockInflight()
	eng := NewEngine(EngineDeps{Health: tr, Inflight: inf})

	rec := newTrackingRecorder()
	clientKey := &domain.ClientKey{ID: "ck-1", MaxConcurrency: 2, Enabled: true}
	res := eng.Execute(context.Background(), rec, domain.ExecRequest{
		ClientKey:         clientKey,
		ManageClientLease: true,
		Group: &domain.RouteGroup{
			ID:                    "g-hedge",
			HedgeEnabled:          true,
			FirstContentTimeoutMs: 70, // trigger hedge after 70ms stall
			MaxSwitches:           2,
		},
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "messages",
		Stream:          true,
		RawBody:         []byte(`{"model":"claude-sonnet-4","stream":true,"messages":[{"role":"user","content":"fast"}]}`),
		Candidates: []domain.Candidate{
			makeCandidate("up1", "k1", up1.URL, domain.ProtocolAnthropic, "claude-sonnet-4"),
			makeCandidate("up2", "k2", up2.URL, domain.ProtocolAnthropic, "claude-sonnet-4"),
		},
	})

	if res.Err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("expected hedged request to succeed via up2, got status=%d err=%v", res.StatusCode, res.Err)
	}
	if !res.Hedged || !res.HedgeWon {
		t.Fatalf("INV-EXEC-02 expected hedged=true hedge_won=true, got hedged=%v hedge_won=%v", res.Hedged, res.HedgeWon)
	}
	if res.UpstreamID != "up2" || res.UpstreamKeyID != "k2" {
		t.Fatalf("expected up2/k2 to win hedge race, got %s/%s", res.UpstreamID, res.UpstreamKeyID)
	}
	if rec.writeHeaderCalls.Load() != 1 {
		t.Fatalf("WriteHeader must be called exactly once, got %d", rec.writeHeaderCalls.Load())
	}
	if !strings.Contains(rec.Body.String(), "hedge-winner") || strings.Contains(rec.Body.String(), "msg_slow") {
		t.Fatalf("unexpected hedged client output: %s", rec.Body.String())
	}

	// Verify stalled loser branch #1 was canceled promptly!
	select {
	case <-up1Started:
	case <-time.After(time.Second):
		t.Fatalf("expected up1 to have been contacted")
	}
	select {
	case <-up1Canceled:
	case <-time.After(2 * time.Second):
		t.Fatalf("INV-EXEC-02 violated: stalled upstream #1 context was NOT canceled after hedge winner succeeded")
	}

	// Wait briefly for loser goroutine defer cleanup to run, then verify ZERO inflight leaks (INV-EXEC-03).
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if inf.TotalActive() == 0 && inf.ActiveClient("ck-1") == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if inf.ActiveUpstream("k1") != 0 || inf.ActiveUpstream("k2") != 0 || inf.TotalActive() != 0 || inf.ActiveClient("ck-1") != 0 {
		t.Fatalf("INV-EXEC-03 leaked leases: k1=%d k2=%d total=%d client=%d",
			inf.ActiveUpstream("k1"), inf.ActiveUpstream("k2"), inf.TotalActive(), inf.ActiveClient("ck-1"))
	}
}

func TestINV_EXEC_03_ClientDisconnectReleasesInflight(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"chunk1\"}}]}\n\n")
		if fl != nil {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	inf := newMockInflight()
	eng := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: inf})

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(60 * time.Millisecond)
		cancel()
	}()

	rec := newTrackingRecorder()
	eng.Execute(ctx, rec, domain.ExecRequest{
		ClientKey:         &domain.ClientKey{ID: "ck-disc", MaxConcurrency: 1, Enabled: true},
		ManageClientLease: true,
		Group:             &domain.RouteGroup{ID: "g1", MaxSwitches: 0, FirstContentTimeoutMs: 2000},
		InboundProtocol:   domain.ProtocolOpenAIChat,
		RequestedModel:    "gpt-5",
		Operation:         "chat",
		Stream:            true,
		RawBody:           []byte(`{"model":"gpt-5","stream":true}`),
		Candidates:        []domain.Candidate{makeCandidate("up1", "k1", srv.URL, domain.ProtocolOpenAIChat, "gpt-5")},
	})

	if inf.ActiveUpstream("k1") != 0 || inf.TotalActive() != 0 || inf.ActiveClient("ck-disc") != 0 {
		t.Fatalf("INV-EXEC-03 leaked lease on client disconnect: up=%d total=%d client=%d",
			inf.ActiveUpstream("k1"), inf.TotalActive(), inf.ActiveClient("ck-disc"))
	}
}

func TestEngineSyncModelsProbeKeyCrossProtoAndCountTokens(t *testing.T) {
	// 1. SyncModels across OpenAI/Anthropic and Gemini schemas.
	oaiModelsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer sk-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"gpt-5"},{"id":"gpt-4.1"},{"id":"gpt-5"}]}`)
	}))
	defer oaiModelsSrv.Close()

	gemModelsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models" || r.Header.Get("x-goog-api-key") != "AIza-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"models":[{"name":"models/gemini-2.5-pro"},{"name":"models/gemini-2.5-flash"}]}`)
	}))
	defer gemModelsSrv.Close()

	tr := health.NewTracker()
	sess := &mockSession{}
	eng := NewEngine(EngineDeps{Health: tr, Inflight: newMockInflight(), Session: sess})

	oaiModels, err := eng.SyncModels(context.Background(), &domain.Upstream{ID: "u-oai", Protocol: domain.ProtocolOpenAIChat, BaseURL: oaiModelsSrv.URL}, "sk-1")
	if err != nil || len(oaiModels) != 2 || oaiModels[0] != "gpt-4.1" || oaiModels[1] != "gpt-5" {
		t.Fatalf("unexpected OpenAI SyncModels: models=%v err=%v", oaiModels, err)
	}
	gemModels, err := eng.SyncModels(context.Background(), &domain.Upstream{ID: "u-gem", Protocol: domain.ProtocolGemini, BaseURL: gemModelsSrv.URL}, "AIza-1")
	if err != nil || len(gemModels) != 2 || gemModels[0] != "gemini-2.5-flash" || gemModels[1] != "gemini-2.5-pro" {
		t.Fatalf("unexpected Gemini SyncModels: models=%v err=%v", gemModels, err)
	}

	// 2. ProbeKey updates HealthProvider on both failure and recovery.
	var probeOK atomic.Bool
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !probeOK.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"message":"invalid key"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-p","choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer probeSrv.Close()

	probeUp := &domain.Upstream{ID: "u-probe", Protocol: domain.ProtocolOpenAIChat, BaseURL: probeSrv.URL, ProbeModel: "gpt-4o-mini"}
	probeKey := &domain.UpstreamKey{ID: "k-probe", UpstreamID: "u-probe", SecretPlain: "sk-p"}

	prFail := eng.ProbeKey(context.Background(), probeUp, probeKey, "")
	if prFail.OK || prFail.StatusCode != http.StatusUnauthorized || prFail.Model != "gpt-4o-mini" {
		t.Fatalf("unexpected failed ProbeKey result: %+v", prFail)
	}
	if tr.Evaluate("k-probe", "gpt-4o-mini", 10, time.Now()).Tier != domain.TierBanned {
		t.Fatalf("expected failed probe to cool down key")
	}

	probeOK.Store(true)
	prOK := eng.ProbeKey(context.Background(), probeUp, probeKey, "gpt-4o-mini")
	if !prOK.OK || prOK.StatusCode != http.StatusOK {
		t.Fatalf("unexpected successful ProbeKey result: %+v", prOK)
	}
	if tr.Evaluate("k-probe", "gpt-4o-mini", 10, time.Now()).Tier != domain.TierHealthy {
		t.Fatalf("expected successful probe to immediately restore healthy tier")
	}

	// 3. Cross-protocol streaming (Anthropic inbound -> OpenAI Chat upstream) + Responses session pin.
	oaiStreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-x\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"CrossProtoOK\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-x\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer oaiStreamSrv.Close()

	recCross := newTrackingRecorder()
	crossCand := makeCandidate("u-oai-s", "k-oai-s", oaiStreamSrv.URL, domain.ProtocolOpenAIChat, "gpt-5")
	crossCand.IsPassthrough = false
	resCross := eng.Execute(context.Background(), recCross, domain.ExecRequest{
		Group:           &domain.RouteGroup{ID: "g1", AllowCrossProtocol: true, FirstContentTimeoutMs: 2000},
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "messages",
		Stream:          true,
		RawBody:         []byte(`{"model":"claude-sonnet-4","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		Candidates:      []domain.Candidate{crossCand},
	})
	if resCross.Err != nil || resCross.IsPassthrough || !strings.Contains(recCross.Body.String(), "CrossProtoOK") || !strings.Contains(recCross.Body.String(), "content_block_delta") {
		t.Fatalf("unexpected cross-protocol stream result: err=%v passthrough=%v body=%s", resCross.Err, resCross.IsPassthrough, recCross.Body.String())
	}

	// 4. OpenAI Responses non-stream binds resp_* owner in SessionProvider.
	respSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"resp_pin_42","object":"response","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"pinned"}]}],"usage":{"input_tokens":10,"output_tokens":5}}`)
	}))
	defer respSrv.Close()

	recResp := newTrackingRecorder()
	resResp := eng.Execute(context.Background(), recResp, domain.ExecRequest{
		Group:           &domain.RouteGroup{ID: "g1", StickyEnabled: true, FirstContentTimeoutMs: 2000},
		InboundProtocol: domain.ProtocolOpenAIResponses,
		RequestedModel:  "gpt-5",
		Operation:       "responses",
		Stream:          false,
		RawBody:         []byte(`{"model":"gpt-5","input":"hello"}`),
		Candidates:      []domain.Candidate{makeCandidate("u-resp", "k-resp", respSrv.URL, domain.ProtocolOpenAIResponses, "gpt-5")},
	})
	if resResp.Err != nil || resResp.ResponseID != "resp_pin_42" || sess.boundRespID != "resp_pin_42" || sess.boundKeyID != "k-resp" {
		t.Fatalf("expected Responses ID pin in SessionProvider, got resID=%s bound=%s/%s err=%v", resResp.ResponseID, sess.boundRespID, sess.boundKeyID, resResp.Err)
	}

	// 5. Offline count_tokens fallback when no candidates exist.
	recTok := newTrackingRecorder()
	resTok := eng.Execute(context.Background(), recTok, domain.ExecRequest{
		Group:           &domain.RouteGroup{ID: "g1"},
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "count_tokens",
		RawBody:         []byte(`{"model":"claude-sonnet-4","messages":[{"role":"user","content":"Count my tokens offline please"}]}`),
		Candidates:      nil,
	})
	if resTok.StatusCode != http.StatusOK || gjson.GetBytes(recTok.Body.Bytes(), "input_tokens").Int() <= 0 {
		t.Fatalf("expected offline count_tokens fallback 200, got status=%d body=%s", resTok.StatusCode, recTok.Body.String())
	}
}

func TestProbeKey_OpenAIResponsesNullErrorAndCleanErrorMessages(t *testing.T) {
	var seenMaxOut int64
	var seenModel string
	respSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seenMaxOut = gjson.GetBytes(body, "max_output_tokens").Int()
		seenModel = gjson.GetBytes(body, "model").String()
		w.Header().Set("Content-Type", "application/json")
		// Real OpenAI /v1/responses wire payload always includes `"error": null` (and may return status="incomplete").
		fmt.Fprint(w, `{"id":"01a236b2cc2e710397cfa558327870a3","object":"response","status":"incomplete","error":null,"incomplete_details":{"reason":"max_output_tokens"},"max_output_tokens":16,"model":"gpt-4o-mini"}`)
	}))
	defer respSrv.Close()

	ht := health.NewTracker()
	eng := NewEngine(EngineDeps{Health: ht})

	up := &domain.Upstream{
		ID:              "u-wb",
		Name:            "wb",
		Protocol:        domain.ProtocolOpenAIResponses,
		BaseURL:         respSrv.URL,
		SupportedModels: []string{"auto", "text-embedding-3-small", "gpt-4o-mini", "gpt-5"},
		Enabled:         true,
	}
	key := &domain.UpstreamKey{
		ID:             "k-wb",
		UpstreamID:     "u-wb",
		Name:           "key1",
		SecretPlain:    "sk-test",
		MaxConcurrency: 10,
		Enabled:        true,
	}

	probeRes := eng.ProbeKey(context.Background(), up, key, "")
	if !probeRes.OK || probeRes.StatusCode != http.StatusOK {
		t.Fatalf("expected ProbeKey OK=true on HTTP 200 /v1/responses with error:null, got %+v", probeRes)
	}
	if seenMaxOut < 16 {
		t.Fatalf("expected OpenAI /v1/responses probe max_output_tokens >= 16, got %d", seenMaxOut)
	}
	if seenModel != "gpt-4o-mini" {
		t.Fatalf("expected defaultProbeModel to prefer gpt-4o-mini over auto/embedding, got %q", seenModel)
	}
	hv := ht.Evaluate("k-wb", "gpt-4o-mini", 10, time.Now())
	if hv.CooldownRemainingSec > 0 || hv.Tier == domain.TierBanned {
		t.Fatalf("expected key to stay healthy with zero cooldown after valid probe, got %+v", hv)
	}

	// Verify HTML and unrecognized JSON error bodies never dump raw markup/JSON.
	if got := extractErrorMessage([]byte(`<!DOCTYPE html><html><head><title>502 Bad Gateway</title></head><body>nginx</body></html>`)); got != "502 Bad Gateway" {
		t.Fatalf("expected HTML title extraction, got %q", got)
	}
	if got := extractErrorMessage([]byte(`{"id":"01a23","object":"response","status":"failed"}`)); got != "响应状态 failed" {
		t.Fatalf("expected compact JSON status summary, got %q", got)
	}
}

func TestProbeKey_CodexResponsesArraySSEAndSelfHealingNoInfiniteCooldown(t *testing.T) {
	var mode atomic.Int32 // 0 = SSE ok, 1 = SSE response.failed, 2 = HTTP 400 client invalid, 3 = HTTP 402 payment
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !gjson.GetBytes(body, "input").IsArray() {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"Codex Responses 的 input 必须是数组，不支持字符串或单对象简写。"}}`)
			return
		}
		if !gjson.GetBytes(body, "stream").Bool() {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"Codex Responses 仅支持流式请求。请省略 stream 或将其设为 true。"}}`)
			return
		}
		switch mode.Load() {
		case 0:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"status\":\"in_progress\",\"error\":null}}\n\n")
			fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"error\":null,\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"hi\"}]}]}}\n\n")
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"message\":\"upstream stream quota error\"}}}\n\n")
		case 2:
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"bad parameter"}}`)
		case 3:
			w.WriteHeader(http.StatusPaymentRequired)
			fmt.Fprint(w, `{"error":{"message":"总消费上限已达到"}}`)
		}
	}))
	defer sseSrv.Close()

	ht := health.NewTracker()
	eng := NewEngine(EngineDeps{Health: ht})

	up := &domain.Upstream{
		ID:              "u-cc2",
		Name:            "cc2",
		Protocol:        domain.ProtocolOpenAIResponses,
		BaseURL:         sseSrv.URL,
		SupportedModels: []string{"gpt-5.6-sol", "gpt-6-astra"},
		Enabled:         true,
	}
	key := &domain.UpstreamKey{
		ID:             "k-cc2",
		UpstreamID:     "u-cc2",
		Name:           "cc2",
		SecretPlain:    "sk-cc2",
		ModelAllowlist: []string{"gpt-6-astra"},
		MaxConcurrency: 10,
		Enabled:        true,
	}

	// 1. Direct ProbeKey respects key.ModelAllowlist, sends array input + stream:true, and accepts SSE 200.
	resOK := eng.ProbeKey(context.Background(), up, key, "")
	if !resOK.OK || resOK.Model != "gpt-6-astra" || !resOK.HealthRecorded {
		t.Fatalf("expected SSE Responses ProbeKey OK with allowlist model gpt-6-astra, got %+v", resOK)
	}

	// 2. Direct ProbeKey on HTTP 400 must NOT ban the key.
	mode.Store(2)
	res400 := eng.ProbeKey(context.Background(), up, key, "")
	if res400.OK || !res400.HealthRecorded {
		t.Fatalf("expected failed ProbeKey with HealthRecorded=true on 400, got %+v", res400)
	}
	if hv := ht.Evaluate("k-cc2", "gpt-6-astra", 10, time.Now()); hv.Tier != domain.TierHealthy || hv.CooldownRemainingSec != 0 {
		t.Fatalf("expected 400 probe rejection not to cool down key, got %+v", hv)
	}

	// 3. Direct ProbeKey on SSE response.failed extracts response.error.message and cools down key once.
	mode.Store(1)
	resSSEFail := eng.ProbeKey(context.Background(), up, key, "")
	if resSSEFail.OK || resSSEFail.Error != "upstream stream quota error" {
		t.Fatalf("expected SSE response.failed message extraction, got %+v", resSSEFail)
	}
	hvAfterFail := ht.Evaluate("k-cc2", "gpt-6-astra", 10, time.Now())
	if hvAfterFail.Tier != domain.TierBanned || hvAfterFail.Score < 70 {
		t.Fatalf("expected single probe penalty (score ~76, not double-penalized), got %+v", hvAfterFail)
	}

	// 4. Background self-healing prober failing with 402 must NOT stack penalties or extend CooldownUntil forever;
	//    once upstream recovers (mode=0), prober immediately clears cooldown.
	ht.ResetKey("k-cc2")
	baseNow := time.Now()
	shortCooldownEnd := baseNow.Add(30 * time.Second)
	ht.RecordFailure("k-cc2", "gpt-6-astra", domain.ErrClassRateLimit, http.StatusTooManyRequests, 30*time.Second, baseNow)

	prober := health.NewProber(ht, func(kid string) (*domain.Upstream, *domain.UpstreamKey, bool) {
		if kid == "k-cc2" {
			return up, key, true
		}
		return nil, nil, false
	}, eng.HealthProbeFunc(), health.DefaultProbeInterval)

	mode.Store(3) // 402 quota exhausted during background probe
	prober.RunOnce(context.Background())

	hvDuring := ht.Evaluate("k-cc2", "gpt-6-astra", 10, baseNow.Add(1*time.Second))
	if hvDuring.CooldownUntil.After(shortCooldownEnd.Add(time.Second)) {
		t.Fatalf("background failed probe must not extend existing 30s cooldown to 2m+, got CooldownUntil=%v want<=%v", hvDuring.CooldownUntil, shortCooldownEnd)
	}
	// After the original 30s cooldown elapses without new traffic, key must naturally exit cooldown.
	if hvExpired := ht.Evaluate("k-cc2", "gpt-6-astra", 10, shortCooldownEnd.Add(time.Second)); hvExpired.Tier == domain.TierBanned {
		t.Fatalf("expected key to exit cooldown naturally after original window without infinite probe loop, got %+v", hvExpired)
	}

	// Put back into cooldown, then let upstream recover -> background prober immediately heals key.
	ht.RecordFailure("k-cc2", "gpt-6-astra", domain.ErrClassPayment, http.StatusPaymentRequired, 0, time.Now())
	mode.Store(0)
	prober.RunOnce(context.Background())
	if hvHealed := ht.Evaluate("k-cc2", "gpt-6-astra", 10, time.Now()); hvHealed.Tier != domain.TierHealthy || hvHealed.CooldownRemainingSec != 0 {
		t.Fatalf("expected recovered SSE probe to clear payment cooldown immediately, got %+v", hvHealed)
	}
}

// --- Phase D Mock Collaborators ---

type mockExtendedRouting struct {
	groups           map[string]*domain.RouteGroup
	candidates       map[string][]domain.Candidate // key: groupID + ":" + model
	errorRules       []domain.ErrorRule
	fallbackModels   map[string][]string // key: groupID + ":" + model
	contextFallbacks map[string]string   // key: groupID + ":" + model
	fallbackChains   map[string][]*domain.RouteGroup
}

func (m *mockExtendedRouting) Reload(context.Context) error { return nil }
func (m *mockExtendedRouting) FindGroup(id string) (*domain.RouteGroup, bool) {
	g, ok := m.groups[id]
	return g, ok
}
func (m *mockExtendedRouting) DefaultGroup() (*domain.RouteGroup, bool) { return nil, false }
func (m *mockExtendedRouting) FindClientKeyByHash(string) (*domain.ClientKey, bool) {
	return nil, false
}
func (m *mockExtendedRouting) ResolveCandidates(group *domain.RouteGroup, requestedModel string, _ domain.Protocol) []domain.Candidate {
	if group == nil {
		return nil
	}
	return m.candidates[group.ID+":"+requestedModel]
}
func (m *mockExtendedRouting) ListModelsForGroups([]string) []string { return nil }
func (m *mockExtendedRouting) AllUpstreams() []*domain.Upstream      { return nil }
func (m *mockExtendedRouting) AllGroups() []*domain.RouteGroup       { return nil }
func (m *mockExtendedRouting) FindUpstreamKey(string) (*domain.Upstream, *domain.UpstreamKey, bool) {
	return nil, nil, false
}
func (m *mockExtendedRouting) MatchPrice(string) domain.ModelPrice { return domain.ModelPrice{} }
func (m *mockExtendedRouting) ErrorRules() []domain.ErrorRule      { return m.errorRules }
func (m *mockExtendedRouting) ResolveFallbackModels(group *domain.RouteGroup, requestedModel string) []string {
	if group == nil {
		return nil
	}
	return m.fallbackModels[group.ID+":"+requestedModel]
}
func (m *mockExtendedRouting) ResolveContextFallbackModel(group *domain.RouteGroup, requestedModel string) (string, bool) {
	if group == nil {
		return "", false
	}
	v, ok := m.contextFallbacks[group.ID+":"+requestedModel]
	return v, ok && v != ""
}
func (m *mockExtendedRouting) ResolveFallbackGroupChain(primary *domain.RouteGroup) []*domain.RouteGroup {
	if primary == nil {
		return nil
	}
	if ch, ok := m.fallbackChains[primary.ID]; ok {
		return ch
	}
	return []*domain.RouteGroup{primary}
}
func (m *mockExtendedRouting) CountEffectiveGroupKeys(string) int { return 0 }

type mockRateLimiter struct {
	mu          sync.Mutex
	rpmUsed     map[string]int
	tpmUsed     map[string]int
	reconciled  map[string]int
	denyKeyID   string
	denyReason  string
	snapByKeyID map[string]domain.RateUsageSnapshot
}

func newMockRateLimiter() *mockRateLimiter {
	return &mockRateLimiter{
		rpmUsed:     make(map[string]int),
		tpmUsed:     make(map[string]int),
		reconciled:  make(map[string]int),
		snapByKeyID: make(map[string]domain.RateUsageSnapshot),
	}
}

func (r *mockRateLimiter) TryReserve(_, id string, rpmLimit, tpmLimit, estTokens int) (bool, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if id == r.denyKeyID {
		return false, r.denyReason
	}
	if rpmLimit > 0 && r.rpmUsed[id] >= rpmLimit {
		return false, "rpm_limit_exceeded"
	}
	if tpmLimit > 0 && r.tpmUsed[id]+estTokens > tpmLimit {
		return false, "tpm_limit_exceeded"
	}
	r.rpmUsed[id]++
	if estTokens > 0 {
		r.tpmUsed[id] += estTokens
	}
	return true, ""
}

func (r *mockRateLimiter) ReconcileTokens(_, id string, deltaTokens int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reconciled[id] += deltaTokens
	r.tpmUsed[id] += deltaTokens
}

func (r *mockRateLimiter) Snapshot(_, id string, rpmLimit, tpmLimit int) domain.RateUsageSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.snapByKeyID[id]; ok {
		return s
	}
	var rpmRatio, tpmRatio float64
	if rpmLimit > 0 {
		rpmRatio = float64(r.rpmUsed[id]) / float64(rpmLimit)
	}
	if tpmLimit > 0 {
		tpmRatio = float64(r.tpmUsed[id]) / float64(tpmLimit)
	}
	return domain.RateUsageSnapshot{
		CurrentRPM: r.rpmUsed[id],
		CurrentTPM: r.tpmUsed[id],
		RPMRatio:   rpmRatio,
		TPMRatio:   tpmRatio,
	}
}

type mockQueueAcquirer struct {
	mu           sync.Mutex
	inflight     *mockInflight
	simulatedMs  int64
	lastOpts     domain.QueueOptions
	acquireCalls int
}

func (q *mockQueueAcquirer) AcquireUpstreamWithQueue(_ context.Context, keyID string, limit int, opts domain.QueueOptions) (int, int64, func(), error) {
	q.mu.Lock()
	q.lastOpts = opts
	q.acquireCalls++
	simMs := q.simulatedMs
	q.mu.Unlock()
	if simMs > 0 {
		time.Sleep(time.Duration(simMs) * time.Millisecond)
	}
	active, rel := q.inflight.TryAcquireUpstream(keyID, limit)
	return active, simMs, rel, nil
}

func (q *mockQueueAcquirer) QueuedCount(string) int { return 0 }
func (q *mockQueueAcquirer) TotalQueued() int       { return 0 }

type mockFlowObserver struct {
	mu       sync.Mutex
	starts   []domain.LiveRouteFlow
	updates  []domain.LiveRouteFlow
	finishes []domain.LiveRouteFlow
	events   []domain.SystemEvent
}

func (f *mockFlowObserver) OnRequestStart(flow domain.LiveRouteFlow) {
	f.mu.Lock()
	f.starts = append(f.starts, flow)
	f.mu.Unlock()
}

func (f *mockFlowObserver) OnRequestUpdate(flow domain.LiveRouteFlow) {
	f.mu.Lock()
	f.updates = append(f.updates, flow)
	f.mu.Unlock()
}

func (f *mockFlowObserver) OnRequestFinish(flow domain.LiveRouteFlow) {
	f.mu.Lock()
	f.finishes = append(f.finishes, flow)
	f.mu.Unlock()
}

func (f *mockFlowObserver) RecordSystemEvent(ev domain.SystemEvent) {
	f.mu.Lock()
	f.events = append(f.events, ev)
	f.mu.Unlock()
}

func (f *mockFlowObserver) ListSystemEvents(int) []domain.SystemEvent { return nil }
func (f *mockFlowObserver) SnapshotTopology(domain.RoutingProvider, domain.InflightProvider, domain.HealthProvider, string, string, bool, time.Time) domain.RoutingTopologySnapshot {
	return domain.RoutingTopologySnapshot{}
}

type mockStickySession struct {
	mockSession
	match   domain.AffinityMatch
	matched bool
}

func (s *mockStickySession) ResolveAffinity(domain.AffinityLookup) (domain.AffinityMatch, bool) {
	return s.match, s.matched
}

type mockPlanRecorderScheduler struct {
	mu          sync.Mutex
	lastPlanReq domain.PlanRequest
	planCalls   int
}

func (s *mockPlanRecorderScheduler) Plan(req domain.PlanRequest) domain.PlanResult {
	s.mu.Lock()
	s.lastPlanReq = req
	s.planCalls++
	s.mu.Unlock()
	return domain.PlanResult{
		EffectiveStrategy: domain.StrategyAutoCost,
		Ordered:           req.Candidates,
	}
}
func (s *mockPlanRecorderScheduler) Record(domain.Observation)                     {}
func (s *mockPlanRecorderScheduler) KeySummary(string) (float64, float64, float64) { return 0, 0, 0 }
func (s *mockPlanRecorderScheduler) LiveQuantiles() (float64, float64, float64)    { return 0, 0, 0 }
func (s *mockPlanRecorderScheduler) SnapshotBytes() ([]byte, error)                { return nil, nil }
func (s *mockPlanRecorderScheduler) RestoreBytes([]byte) error                     { return nil }

// --- Phase D Tests ---

func TestPhaseD_ClassifierContextExceeded_ErrorRules_AndForensicsRedaction(t *testing.T) {
	// 1. Classifier context_exceeded phrases vs rate_limit.
	ctxPhrases := []string{
		`{"error":{"code":"context_length_exceeded","message":"too long"}}`,
		`{"error":{"message":"This model's maximum context length is 128000 tokens"}}`,
		`{"error":{"message":"prompt is too long: 210000 tokens > 200000 maximum"}}`,
		`{"error":{"message":"input is too long for this model"}}`,
		`{"error":{"message":"Request exceeds the context window"}}`,
		`{"error":{"message":"Exceeded max token limit"}}`,
	}
	for _, body := range ctxPhrases {
		ce := ClassifyHTTPResponse(http.StatusBadRequest, nil, []byte(body))
		if ce.Class != domain.ErrClassContextExceeded || ce.Retryable {
			t.Fatalf("expected ErrClassContextExceeded retryable=false for %s, got class=%s retryable=%v", body, ce.Class, ce.Retryable)
		}
	}
	// Rate limit 429 mentioning tokens per min must remain ErrClassRateLimit.
	rl := ClassifyHTTPResponse(http.StatusTooManyRequests, nil, []byte(`{"error":{"message":"Rate limit reached on tokens per min (TPM)"}}`))
	if rl.Class != domain.ErrClassRateLimit {
		t.Fatalf("expected 429 TPM limit to remain rate_limit, got %s", rl.Class)
	}

	// 2. MatchErrorRule: Priority DESC, enabled filter, scope filter, substring & cached /regex/.
	rules := []domain.ErrorRule{
		{ID: "r-low", Name: "low-prio", Priority: 10, Enabled: true, StatusCodes: []int{400}, KeywordPattern: "policy", Action: domain.ErrorActionRetrySwitch},
		{ID: "r-disabled", Name: "disabled-high", Priority: 999, Enabled: false, StatusCodes: []int{400}, KeywordPattern: "policy", Action: domain.ErrorActionCooldownKey},
		{ID: "r-regex", Name: "regex-high", Priority: 200, Enabled: true, ScopeProtocol: domain.ProtocolAnthropic, StatusCodes: []int{400}, KeywordPattern: `/(?i)content_policy_\w+/`, Action: domain.ErrorActionPassthroughStop, OverrideStatusCode: 451},
		{ID: "r-upstream", Name: "upstream-only", Priority: 300, Enabled: true, ScopeUpstreamID: "up-special", StatusCodes: []int{500}, KeywordPattern: "upstream_busy", Action: domain.ErrorActionCooldownKey, CooldownSeconds: 45},
	}

	matched, ok := MatchErrorRule(rules, domain.ProtocolAnthropic, "up-1", 400, []byte(`{"error":{"message":"Content_Policy_Violation detected"}}`), "Content_Policy_Violation detected")
	if !ok || matched.ID != "r-regex" || matched.OverrideStatusCode != 451 {
		t.Fatalf("expected r-regex to win by priority DESC & regex, got ok=%v matched=%+v", ok, matched)
	}
	// Different protocol should skip r-regex and match r-low substring.
	matched2, ok2 := MatchErrorRule(rules, domain.ProtocolOpenAIChat, "up-1", 400, []byte(`{"error":{"message":"CONTENT_POLICY_VIOLATION"}}`), "")
	if !ok2 || matched2.ID != "r-low" {
		t.Fatalf("expected r-low substring match for openai_chat, got ok=%v matched=%+v", ok2, matched2)
	}
	// Upstream-scoped rule only matches up-special.
	if _, ok3 := MatchErrorRule(rules, domain.ProtocolOpenAIChat, "up-other", 500, []byte(`upstream_busy`), ""); ok3 {
		t.Fatalf("upstream-scoped rule must not match different upstream")
	}
	if m4, ok4 := MatchErrorRule(rules, domain.ProtocolOpenAIChat, "up-special", 500, []byte(`upstream_busy`), ""); !ok4 || m4.ID != "r-upstream" {
		t.Fatalf("expected r-upstream match, got ok=%v m=%+v", ok4, m4)
	}

	// 3. BuildAttemptForensics: header redaction, tracing response headers, 16KB cap, sk-/AIza/Bearer redaction.
	reqHdr := http.Header{
		"Authorization":  []string{"Bearer sk-proj-supersecret1234567890"},
		"X-Api-Key":      []string{"sk-ant-api03-secretvalue999"},
		"X-Goog-Api-Key": []string{"AIzaSySecretGoogleKey1234567890"},
		"Cookie":         []string{"session=topsecret"},
		"Content-Type":   []string{"application/json"},
	}
	respHdr := http.Header{
		"X-Request-Id":                 []string{"req_abc123"},
		"Cf-Ray":                       []string{"89abcdef-SJC"},
		"Retry-After":                  []string{"30"},
		"Content-Type":                 []string{"application/json"},
		"X-Ratelimit-Remaining-Tokens": []string{"0"},
		"Server":                       []string{"should-not-capture"},
	}
	hugeBody := []byte(
		`{"error":{"message":"Invalid key sk-ant-leaked9876543210 and Bearer tok_abcdefghijklmno and AIzaSyLeakedBodyKey123456789"}} ` +
			strings.Repeat("Z", 20*1024),
	)
	forensics := BuildAttemptForensics("https://generativelanguage.googleapis.com/v1beta/models/g:generate?key=AIzaSyQueryKey123456789&alt=sse", reqHdr, respHdr, hugeBody)
	if forensics == nil {
		t.Fatalf("expected non-nil forensics")
	}
	if strings.Contains(forensics.TargetURL, "AIzaSyQueryKey") || !strings.Contains(forensics.TargetURL, "alt=sse") {
		t.Fatalf("expected target URL query key redacted while preserving alt=sse, got %q", forensics.TargetURL)
	}
	for _, k := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Cookie"} {
		if forensics.RequestHeaders[k] != "[REDACTED]" {
			t.Fatalf("expected request header %s redacted, got %q", k, forensics.RequestHeaders[k])
		}
	}
	if forensics.RequestHeaders["Content-Type"] != "application/json" {
		t.Fatalf("expected non-sensitive Content-Type preserved, got %q", forensics.RequestHeaders["Content-Type"])
	}
	if forensics.ResponseHeaders["x-request-id"] != "req_abc123" ||
		forensics.ResponseHeaders["cf-ray"] != "89abcdef-SJC" ||
		forensics.ResponseHeaders["retry-after"] != "30" ||
		forensics.ResponseHeaders["x-ratelimit-remaining-tokens"] != "0" {
		t.Fatalf("missing expected tracing response headers: %+v", forensics.ResponseHeaders)
	}
	if _, exists := forensics.ResponseHeaders["server"]; exists {
		t.Fatalf("unexpected non-tracing response header captured: %+v", forensics.ResponseHeaders)
	}
	if len(forensics.RawErrorBody) > maxForensicsErrorBodyBytes {
		t.Fatalf("expected RawErrorBody <= 16KB, got %d bytes", len(forensics.RawErrorBody))
	}
	for _, secret := range []string{"sk-ant-leaked9876543210", "tok_abcdefghijklmno", "AIzaSyLeakedBodyKey123456789"} {
		if strings.Contains(forensics.RawErrorBody, secret) {
			t.Fatalf("forensics RawErrorBody leaked secret %q: %s", secret, forensics.RawErrorBody[:200])
		}
	}
}

func TestPhaseD_ErrorRulePassthroughStopAndActions(t *testing.T) {
	var up2Calls atomic.Int32
	up1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "req_upstream_policy")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"type":"content_policy_violation","message":"Blocked by safety policy for sk-secretkey123456"}}`)
	}))
	defer up1.Close()
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up2Calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-ok","choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer up2.Close()

	ht := health.NewTracker()
	rt := &mockExtendedRouting{
		errorRules: []domain.ErrorRule{
			{
				ID:                 "rule-policy",
				Name:               "内容安全透传",
				Priority:           200,
				Enabled:            true,
				StatusCodes:        []int{400},
				KeywordPattern:     "content_policy_violation",
				Action:             domain.ErrorActionPassthroughStop,
				OverrideStatusCode: 451,
			},
		},
	}

	eng := NewEngine(EngineDeps{Health: ht, Inflight: newMockInflight(), Routing: rt})
	rec := newTrackingRecorder()
	res := eng.Execute(context.Background(), rec, domain.ExecRequest{
		Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 2, FirstContentTimeoutMs: 2000},
		InboundProtocol: domain.ProtocolOpenAIChat,
		RequestedModel:  "gpt-5",
		Operation:       "chat",
		RawBody:         []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`),
		Candidates: []domain.Candidate{
			makeCandidate("up1", "k1", up1.URL, domain.ProtocolOpenAIChat, "gpt-5"),
			makeCandidate("up2", "k2", up2.URL, domain.ProtocolOpenAIChat, "gpt-5"),
		},
	})

	if res.StatusCode != 451 || rec.Code != 451 {
		t.Fatalf("expected passthrough_stop OverrideStatusCode=451, got res=%d rec=%d", res.StatusCode, rec.Code)
	}
	if up2Calls.Load() != 0 {
		t.Fatalf("passthrough_stop must not retry candidate #2")
	}
	if !strings.Contains(rec.Body.String(), "content_policy_violation") {
		t.Fatalf("expected original upstream body passed through, got %s", rec.Body.String())
	}
	if hv := ht.Evaluate("k1", "gpt-5", 10, time.Now()); hv.Score != 100 || hv.Tier != domain.TierHealthy {
		t.Fatalf("passthrough_stop must not penalize health, got %+v", hv)
	}
	if len(res.AttemptTrail) != 1 || res.AttemptTrail[0].MatchedErrorRule != "内容安全透传" || res.AttemptTrail[0].Forensics == nil {
		t.Fatalf("expected MatchedErrorRule and Forensics recorded on attempt: %+v", res.AttemptTrail)
	}
	if res.AttemptTrail[0].Forensics.ResponseHeaders["x-request-id"] != "req_upstream_policy" {
		t.Fatalf("expected x-request-id in forensics: %+v", res.AttemptTrail[0].Forensics)
	}
	if strings.Contains(res.AttemptTrail[0].Forensics.RawErrorBody, "sk-secretkey123456") {
		t.Fatalf("expected sk-... redacted in attempt forensics: %s", res.AttemptTrail[0].Forensics.RawErrorBody)
	}

	// Verify cooldown_key rule puts key #1 in cooldown and switches cleanly to key #2.
	upCooldown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"temporary_account_busy"}}`)
	}))
	defer upCooldown.Close()

	rt.errorRules = []domain.ErrorRule{
		{
			ID:              "rule-cd",
			Name:            "临时冷却",
			Priority:        100,
			Enabled:         true,
			StatusCodes:     []int{400},
			KeywordPattern:  "temporary_account_busy",
			Action:          domain.ErrorActionCooldownKey,
			CooldownSeconds: 90,
		},
	}
	rec2 := newTrackingRecorder()
	res2 := eng.Execute(context.Background(), rec2, domain.ExecRequest{
		Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 2, FirstContentTimeoutMs: 2000},
		InboundProtocol: domain.ProtocolOpenAIChat,
		RequestedModel:  "gpt-5",
		Operation:       "chat",
		RawBody:         []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`),
		Candidates: []domain.Candidate{
			makeCandidate("up1", "k-cd", upCooldown.URL, domain.ProtocolOpenAIChat, "gpt-5"),
			makeCandidate("up2", "k2", up2.URL, domain.ProtocolOpenAIChat, "gpt-5"),
		},
	})
	if res2.Err != nil || res2.StatusCode != http.StatusOK || res2.UpstreamKeyID != "k2" {
		t.Fatalf("expected cooldown_key failover to k2, got status=%d key=%s err=%v", res2.StatusCode, res2.UpstreamKeyID, res2.Err)
	}
	if hv := ht.Evaluate("k-cd", "gpt-5", 10, time.Now()); hv.Tier != domain.TierBanned || hv.CooldownRemainingSec < 80 {
		t.Fatalf("expected k-cd cooled down ~90s, got %+v", hv)
	}
	if res2.AttemptTrail[0].MatchedErrorRule != "临时冷却" {
		t.Fatalf("expected MatchedErrorRule recorded on cooldown attempt: %+v", res2.AttemptTrail[0])
	}
}

func TestPhaseD_ContextExceededJumpIn_CrossModelFallback_AndGroupSpillover(t *testing.T) {
	// 1. Context-Exceeded Jump-In: primary model returns 400 context_length_exceeded -> jumps directly to large-context model!
	var seenModels []string
	var mu sync.Mutex
	ctxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		model := gjson.GetBytes(body, "model").String()
		mu.Lock()
		seenModels = append(seenModels, model)
		mu.Unlock()
		if model == "claude-sonnet-4" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_1m","type":"message","role":"assistant","content":[{"type":"text","text":"handled-by-1m"}],"usage":{"input_tokens":210000,"output_tokens":12}}`)
	}))
	defer ctxSrv.Close()

	g1 := &domain.RouteGroup{
		ID:                    "g-primary",
		Slug:                  "primary",
		Name:                  "Primary",
		MaxSwitches:           1,
		FirstContentTimeoutMs: 2000,
		Enabled:               true,
	}
	g2 := &domain.RouteGroup{
		ID:                    "g-backup",
		Slug:                  "backup",
		Name:                  "Backup",
		MaxSwitches:           1,
		FirstContentTimeoutMs: 2000,
		Enabled:               true,
	}

	cPrimarySmall := makeCandidate("up-small", "k-small", ctxSrv.URL, domain.ProtocolAnthropic, "claude-sonnet-4")
	cPrimarySmall.GroupID = g1.ID
	cPrimaryLong := makeCandidate("up-long", "k-long", ctxSrv.URL, domain.ProtocolAnthropic, "claude-sonnet-4-1m")
	cPrimaryLong.GroupID = g1.ID

	rt := &mockExtendedRouting{
		groups: map[string]*domain.RouteGroup{g1.ID: g1, g2.ID: g2},
		candidates: map[string][]domain.Candidate{
			g1.ID + ":claude-sonnet-4":    {cPrimarySmall},
			g1.ID + ":claude-sonnet-4-1m": {cPrimaryLong},
		},
		contextFallbacks: map[string]string{
			g1.ID + ":claude-sonnet-4": "claude-sonnet-4-1m",
		},
		fallbackChains: map[string][]*domain.RouteGroup{
			g1.ID: {g1, g2},
		},
	}

	eng := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: newMockInflight(), Routing: rt})
	rec := newTrackingRecorder()
	res := eng.Execute(context.Background(), rec, domain.ExecRequest{
		Group:           g1,
		InboundProtocol: domain.ProtocolAnthropic,
		RequestedModel:  "claude-sonnet-4",
		Operation:       "messages",
		Stream:          false,
		RawBody:         []byte(`{"model":"claude-sonnet-4","messages":[{"role":"user","content":"very long prompt"}]}`),
	})

	if res.Err != nil || res.StatusCode != http.StatusOK || res.UpstreamModel != "claude-sonnet-4-1m" {
		t.Fatalf("expected context_exceeded jump-in to claude-sonnet-4-1m, got status=%d model=%s err=%v", res.StatusCode, res.UpstreamModel, res.Err)
	}
	if len(res.AttemptTrail) != 2 || res.AttemptTrail[0].ErrorClass != domain.ErrClassContextExceeded ||
		res.AttemptTrail[1].FallbackReason != "context_exceeded" || !res.AttemptTrail[1].Won {
		t.Fatalf("unexpected context fallback AttemptTrail: %+v", res.AttemptTrail)
	}

	// 2. Cross-Group Spillover: g-primary fails 503 -> spills over to g-backup for same model!
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"message":"primary down"}}`)
	}))
	defer failSrv.Close()
	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-fb","choices":[{"message":{"role":"assistant","content":"from-backup-group"}}]}`)
	}))
	defer backupSrv.Close()

	cFail := makeCandidate("up-g1", "k-g1", failSrv.URL, domain.ProtocolOpenAIChat, "gpt-5")
	cFail.GroupID = g1.ID
	cBackup := makeCandidate("up-g2", "k-g2", backupSrv.URL, domain.ProtocolOpenAIChat, "gpt-5")
	cBackup.GroupID = g2.ID

	rt.candidates[g1.ID+":gpt-5"] = []domain.Candidate{cFail}
	rt.candidates[g2.ID+":gpt-5"] = []domain.Candidate{cBackup}

	recSpill := newTrackingRecorder()
	resSpill := eng.Execute(context.Background(), recSpill, domain.ExecRequest{
		Group:           g1,
		InboundProtocol: domain.ProtocolOpenAIChat,
		RequestedModel:  "gpt-5",
		Operation:       "chat",
		RawBody:         []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`),
	})
	if resSpill.Err != nil || resSpill.StatusCode != http.StatusOK || resSpill.GroupID != g2.ID || resSpill.UpstreamKeyID != "k-g2" {
		t.Fatalf("expected cross-group spillover to g-backup/k-g2, got status=%d group=%s key=%s err=%v", resSpill.StatusCode, resSpill.GroupID, resSpill.UpstreamKeyID, resSpill.Err)
	}
	if len(resSpill.AttemptTrail) != 2 || resSpill.AttemptTrail[0].GroupID != g1.ID ||
		resSpill.AttemptTrail[1].GroupID != g2.ID || resSpill.AttemptTrail[1].FallbackReason != "group_spillover" {
		t.Fatalf("unexpected spillover AttemptTrail: %+v", resSpill.AttemptTrail)
	}

	// 3. Cross-Model Fallback when both groups fail for requested model.
	cFailG2 := makeCandidate("up-g2-fail", "k-g2-fail", failSrv.URL, domain.ProtocolOpenAIChat, "gpt-5")
	cFailG2.GroupID = g2.ID
	cDegraded := makeCandidate("up-mini", "k-mini", backupSrv.URL, domain.ProtocolOpenAIChat, "gpt-5-mini")
	cDegraded.GroupID = g1.ID

	rt.candidates[g2.ID+":gpt-5"] = []domain.Candidate{cFailG2}
	rt.candidates[g1.ID+":gpt-5-mini"] = []domain.Candidate{cDegraded}
	rt.fallbackModels = map[string][]string{
		g1.ID + ":gpt-5": {"gpt-5-mini"},
	}

	recDegrade := newTrackingRecorder()
	resDegrade := eng.Execute(context.Background(), recDegrade, domain.ExecRequest{
		Group:           g1,
		InboundProtocol: domain.ProtocolOpenAIChat,
		RequestedModel:  "gpt-5",
		Operation:       "chat",
		RawBody:         []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`),
	})
	if resDegrade.Err != nil || resDegrade.StatusCode != http.StatusOK || resDegrade.UpstreamModel != "gpt-5-mini" {
		t.Fatalf("expected cross-model fallback to gpt-5-mini, got status=%d model=%s err=%v", resDegrade.StatusCode, resDegrade.UpstreamModel, resDegrade.Err)
	}
	lastAttempt := resDegrade.AttemptTrail[len(resDegrade.AttemptTrail)-1]
	if lastAttempt.FallbackReason != "model_fallback" || !lastAttempt.Won {
		t.Fatalf("expected winning attempt with FallbackReason=model_fallback, got %+v", lastAttempt)
	}
}

func TestPhaseD_SignatureSanitization_ParamHeaderOverrides_RateQueueFlow(t *testing.T) {
	// 1. Reactive 1st-hop 400 invalid signature auto-sanitize retry + Param/Header overrides!
	var callNum atomic.Int32
	var secondCallBody []byte
	var secondCallHeaders http.Header
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callNum.Add(1)
		body, _ := io.ReadAll(r.Body)
		if n == 1 {
			// First call still has foreign thinking signature -> reject with 400 invalid signature.
			if !strings.Contains(string(body), "sig_foreign_1") {
				t.Errorf("expected 1st attempt to carry original thinking signature before reactive retry")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid signature in thinking block"}}`)
			return
		}
		secondCallBody = append([]byte(nil), body...)
		secondCallHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_sanitized_ok","type":"message","role":"assistant","content":[{"type":"text","text":"sanitized-ok"}],"usage":{"input_tokens":150,"output_tokens":50}}`)
	}))
	defer anthSrv.Close()

	cand := makeCandidate("up-anth", "k-anth", anthSrv.URL, domain.ProtocolAnthropic, "claude-sonnet-4")
	cand.Key.RPMLimit = 60
	cand.Key.TPMLimit = 100000
	cand.ParamOverrides = map[string]any{
		"?temperature": 0.3,
		"top_k":        40,
	}
	cand.ParamDeletes = []string{"drop_param"}
	cand.HeaderOverrides = map[string]string{
		"X-Custom-Tag": "vernier-phase-d",
		"x-api-key":    "", // empty credential override must NOT wipe auth
	}
	cand.HeaderDeletes = []string{"x-stainless-*"}
	cand.Upstream.ExtraHeaders = map[string]string{"X-Stainless-Lang": "go"}

	ht := health.NewTracker()
	inf := newMockInflight()
	rl := newMockRateLimiter()
	qa := &mockQueueAcquirer{inflight: inf, simulatedMs: 12}
	flow := &mockFlowObserver{}
	sched := &mockPlanRecorderScheduler{}

	eng := NewEngine(EngineDeps{
		Scheduler:    sched,
		Health:       ht,
		Inflight:     inf,
		RateLimiter:  rl,
		Queue:        qa,
		FlowObserver: flow,
	})

	rec := newTrackingRecorder()
	res := eng.Execute(context.Background(), rec, domain.ExecRequest{
		RequestID:            "req-phase-d-1",
		ClientAgent:          "Claude Code",
		Group:                &domain.RouteGroup{ID: "g1", Name: "Default", MaxSwitches: 1, QueuePolicy: domain.QueuePolicyBlock, QueueMaxSize: 64, QueueTimeoutMs: 500, StickyWaitMs: 300},
		InboundProtocol:      domain.ProtocolAnthropic,
		RequestedModel:       "claude-sonnet-4",
		Operation:            "messages",
		EstimatedInputTokens: 100,
		RawBody: []byte(`{
			"model": "claude-sonnet-4",
			"drop_param": 123,
			"thinking": {"type": "enabled", "budget_tokens": 1024},
			"messages": [
				{"role": "assistant", "content": [
					{"type": "thinking", "thinking": "old", "signature": "sig_foreign_1"},
					{"type": "text", "text": "prev"}
				]},
				{"role": "user", "content": "continue"}
			]
		}`),
		Candidates: []domain.Candidate{cand},
	})

	if res.Err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("expected reactive sanitize retry success, got status=%d err=%v", res.StatusCode, res.Err)
	}
	if callNum.Load() != 2 {
		t.Fatalf("expected 2 HTTP calls (initial 400 + 1 reactive sanitized retry), got %d", callNum.Load())
	}
	if len(res.AttemptTrail) != 1 || !res.AttemptTrail[0].SanitizedSignature || res.AttemptTrail[0].QueuedMs != 12 {
		t.Fatalf("expected SanitizedSignature=true and QueuedMs=12, got %+v", res.AttemptTrail)
	}
	if strings.Contains(string(secondCallBody), "sig_foreign_1") || gjson.GetBytes(secondCallBody, "drop_param").Exists() {
		t.Fatalf("expected foreign signature and drop_param stripped: %s", secondCallBody)
	}
	if gjson.GetBytes(secondCallBody, "thinking.type").String() != "enabled" ||
		gjson.GetBytes(secondCallBody, "temperature").Float() != 0.3 ||
		gjson.GetBytes(secondCallBody, "top_k").Int() != 40 {
		t.Fatalf("expected top-level thinking & param overrides preserved: %s", secondCallBody)
	}
	if secondCallHeaders.Get("X-Stainless-Lang") != "" || secondCallHeaders.Get("X-Custom-Tag") != "vernier-phase-d" || secondCallHeaders.Get("x-api-key") != "sk-test-k-anth" {
		t.Fatalf("unexpected overridden upstream headers: %+v", secondCallHeaders)
	}
	// RateLimiter reserved 100 est tokens and reconciled +100 (actual 150+50 = 200 -> delta +100).
	if rl.tpmUsed["k-anth"] != 200 || rl.reconciled["k-anth"] != 100 {
		t.Fatalf("expected RateLimiter reconcile to 200 (delta +100), got used=%d delta=%d", rl.tpmUsed["k-anth"], rl.reconciled["k-anth"])
	}
	// Scheduler received auto-inspected Capabilities ([thinking]) and RateUsage snapshot.
	if len(sched.lastPlanReq.RequiredCapabilities) == 0 || sched.lastPlanReq.RequiredCapabilities[0] != domain.CapThinking {
		t.Fatalf("expected Scheduler to receive thinking capability, got %v", sched.lastPlanReq.RequiredCapabilities)
	}
	if _, hasSnap := sched.lastPlanReq.RateUsage["k-anth"]; !hasSnap {
		t.Fatalf("expected Scheduler to receive RateUsage snapshot for k-anth")
	}
	// FlowObserver received Start -> Update -> Finish.
	if len(flow.starts) != 1 || len(flow.updates) == 0 || len(flow.finishes) != 1 || flow.finishes[0].State != "completed" {
		t.Fatalf("unexpected FlowObserver calls: starts=%d updates=%d finishes=%+v", len(flow.starts), len(flow.updates), flow.finishes)
	}
	// Health must stay 100 after reactive 400 retry success.
	if hv := ht.Evaluate("k-anth", "claude-sonnet-4", 10, time.Now()); hv.Score != 100 {
		t.Fatalf("expected zero health penalty on reactive signature retry, got %+v", hv)
	}

	// 2. Proactive cross-key sanitization on OpenAI Responses when stickyMatch points to a different key.
	var respReceivedBody []byte
	oaiRespSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		respReceivedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"resp_new_2","object":"response","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	defer oaiRespSrv.Close()

	stickySess := &mockStickySession{
		match:   domain.AffinityMatch{KeyID: "k-old-owner", Kind: "response_pin"},
		matched: true,
	}
	eng2 := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: newMockInflight(), Session: stickySess})
	recResp := newTrackingRecorder()
	resResp := eng2.Execute(context.Background(), recResp, domain.ExecRequest{
		Group:           &domain.RouteGroup{ID: "g1", StickyEnabled: true, MaxSwitches: 0, FirstContentTimeoutMs: 2000},
		InboundProtocol: domain.ProtocolOpenAIResponses,
		RequestedModel:  "gpt-5",
		Operation:       "responses",
		AffinityLookup:  domain.AffinityLookup{PreviousResponseID: "resp_old_1"},
		RawBody: []byte(`{
			"model": "gpt-5",
			"previous_response_id": "resp_old_1",
			"input": [
				{"id": "rs_foreign_1", "type": "reasoning", "encrypted_content": "enc_secret"},
				{"id": "msg_foreign_2", "type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "hi"}]}
			]
		}`),
		Candidates: []domain.Candidate{makeCandidate("up-new", "k-new-owner", oaiRespSrv.URL, domain.ProtocolOpenAIResponses, "gpt-5")},
	})
	if resResp.Err != nil || resResp.StatusCode != http.StatusOK || !resResp.AttemptTrail[0].SanitizedSignature {
		t.Fatalf("expected proactive Responses sanitization success, got status=%d err=%v trail=%+v", resResp.StatusCode, resResp.Err, resResp.AttemptTrail)
	}
	if gjson.GetBytes(respReceivedBody, "previous_response_id").Exists() ||
		gjson.GetBytes(respReceivedBody, "input.0.encrypted_content").Exists() ||
		gjson.GetBytes(respReceivedBody, "input.0.id").Exists() ||
		gjson.GetBytes(respReceivedBody, "input.1.id").Exists() {
		t.Fatalf("expected foreign Responses IDs and encrypted_content stripped proactively: %s", respReceivedBody)
	}
}

func TestPhaseD_ClientCanceled499_And_StreamAborted(t *testing.T) {
	// 1. Post-commit client cancellation -> StatusCode=499, ErrorClass=ErrClassClientCanceled.
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"part1\"}}]}\n\n")
		if fl != nil {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer slowSrv.Close()

	flow := &mockFlowObserver{}
	eng := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: newMockInflight(), FlowObserver: flow})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	resCancel := eng.Execute(ctx, newTrackingRecorder(), domain.ExecRequest{
		Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 0, FirstContentTimeoutMs: 2000},
		InboundProtocol: domain.ProtocolOpenAIChat,
		RequestedModel:  "gpt-5",
		Operation:       "chat",
		Stream:          true,
		RawBody:         []byte(`{"model":"gpt-5","stream":true}`),
		Candidates:      []domain.Candidate{makeCandidate("up1", "k1", slowSrv.URL, domain.ProtocolOpenAIChat, "gpt-5")},
	})
	if resCancel.StatusCode != 499 || resCancel.ErrorClass != domain.ErrClassClientCanceled {
		t.Fatalf("expected 499 ErrClassClientCanceled, got status=%d class=%s", resCancel.StatusCode, resCancel.ErrorClass)
	}
	if len(flow.finishes) != 1 || flow.finishes[0].State != "canceled" {
		t.Fatalf("expected FlowObserver finish state=canceled, got %+v", flow.finishes)
	}

	// 2. Post-commit mid-stream upstream TCP break -> ErrorClass=ErrClassStreamAborted.
	abortSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("server does not support Hijacker")
			return
		}
		conn, bufrw, err := hj.Hijack()
		if err != nil {
			return
		}
		// Send HTTP 200 chunked response with 1 valid SSE chunk, then abruptly close without terminating 0-chunk!
		chunk := "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n"
		_, _ = fmt.Fprintf(bufrw, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n", len(chunk), chunk)
		_ = bufrw.Flush()
		time.Sleep(20 * time.Millisecond)
		_ = conn.Close()
	}))
	defer abortSrv.Close()

	resAbort := eng.Execute(context.Background(), newTrackingRecorder(), domain.ExecRequest{
		Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 0, FirstContentTimeoutMs: 2000},
		InboundProtocol: domain.ProtocolOpenAIChat,
		RequestedModel:  "gpt-5",
		Operation:       "chat",
		Stream:          true,
		RawBody:         []byte(`{"model":"gpt-5","stream":true}`),
		Candidates:      []domain.Candidate{makeCandidate("up-abort", "k-abort", abortSrv.URL, domain.ProtocolOpenAIChat, "gpt-5")},
	})
	if resAbort.ErrorClass != domain.ErrClassStreamAborted {
		t.Fatalf("expected ErrClassStreamAborted on mid-stream disconnect, got status=%d class=%s err=%v", resAbort.StatusCode, resAbort.ErrorClass, resAbort.Err)
	}
}

func TestPhaseD_ExecuteRaw_JSONFailover_MultipartAudioRewrite_AndBinarySpeech(t *testing.T) {
	// 1. Embeddings JSON failover (up1 returns 500 with forensics -> up2 succeeds with usage & RateLimiter reconcile).
	upFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "emb_fail_1")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":{"message":"backend error for sk-leakedembed9999"}}`)
	}))
	defer upFail.Close()

	var embPath, embModel string
	upEmb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		embPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		embModel = gjson.GetBytes(b, "model").String()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":"list","data":[{"embedding":[0.1,0.2],"index":0}],"usage":{"prompt_tokens":42,"total_tokens":42}}`)
	}))
	defer upEmb.Close()

	inf := newMockInflight()
	rl := newMockRateLimiter()
	eng := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: inf, RateLimiter: rl})

	c1 := makeCandidate("up-emb-1", "k-emb-1", upFail.URL, domain.ProtocolOpenAIChat, "text-embedding-3-small")
	c2 := makeCandidate("up-emb-2", "k-emb-2", upEmb.URL, domain.ProtocolOpenAIChat, "text-embedding-3-small-upstream")
	c2.Key.RPMLimit = 100
	c2.Key.TPMLimit = 10000

	recEmb := newTrackingRecorder()
	resEmb := eng.ExecuteRaw(context.Background(), recEmb, domain.RawExecRequest{
		Group:                &domain.RouteGroup{ID: "g1", MaxSwitches: 2},
		InboundProtocol:      domain.ProtocolOpenAIChat,
		RequestedModel:       "text-embedding-3-small",
		Operation:            "embeddings",
		ContentType:          "application/json",
		EstimatedInputTokens: 20,
		RawBody:              []byte(`{"model":"text-embedding-3-small","input":"hello embeddings"}`),
		Candidates:           []domain.Candidate{c1, c2},
	})
	if resEmb.Err != nil || resEmb.StatusCode != http.StatusOK || embPath != "/v1/embeddings" || embModel != "text-embedding-3-small-upstream" {
		t.Fatalf("unexpected embeddings result: status=%d path=%s model=%s err=%v", resEmb.StatusCode, embPath, embModel, resEmb.Err)
	}
	if resEmb.InputTokens != 42 || rl.tpmUsed["k-emb-2"] != 42 || rl.reconciled["k-emb-2"] != 22 {
		t.Fatalf("unexpected embeddings token accounting: in=%d tpm=%d delta=%d", resEmb.InputTokens, rl.tpmUsed["k-emb-2"], rl.reconciled["k-emb-2"])
	}
	if resEmb.AttemptTrail[0].Forensics == nil || strings.Contains(resEmb.AttemptTrail[0].Forensics.RawErrorBody, "sk-leakedembed9999") {
		t.Fatalf("expected redacted forensics on failed embeddings attempt: %+v", resEmb.AttemptTrail[0].Forensics)
	}
	if inf.TotalActive() != 0 {
		t.Fatalf("leaked inflight after ExecuteRaw: %d", inf.TotalActive())
	}

	// 2. Multipart audio/transcriptions model rewrite preserving binary file payload & MIME headers.
	audioBytes := []byte{0x49, 0x44, 0x33, 0x03, 0x00, 0xFF, 0xFE, 0x01, 0x02, 0x03}
	var gotAudioPath, gotModel, gotLang, gotFilename, gotFileCT string
	var gotFileBytes []byte

	upAudio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAudioPath = r.URL.Path
		mr, err := r.MultipartReader()
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, "multipart parse failed: %v", err)
			return
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			data, _ := io.ReadAll(part)
			switch part.FormName() {
			case "model":
				gotModel = string(data)
			case "language":
				gotLang = string(data)
			case "file":
				gotFilename = part.FileName()
				gotFileCT = part.Header.Get("Content-Type")
				gotFileBytes = data
			}
			_ = part.Close()
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"text":"hello vernier audio","usage":{"input_tokens":15,"output_tokens":6}}`)
	}))
	defer upAudio.Close()

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("model", "whisper-alias")
	_ = mw.WriteField("language", "zh")
	fh := make(textproto.MIMEHeader)
	fh.Set("Content-Disposition", `form-data; name="file"; filename="clip.mp3"`)
	fh.Set("Content-Type", "audio/mpeg")
	fw, _ := mw.CreatePart(fh)
	_, _ = fw.Write(audioBytes)
	_ = mw.Close()

	recAudio := newTrackingRecorder()
	resAudio := eng.ExecuteRaw(context.Background(), recAudio, domain.RawExecRequest{
		Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 0},
		InboundProtocol: domain.ProtocolOpenAIChat,
		RequestedModel:  "whisper-alias",
		Operation:       "audio_transcriptions",
		ContentType:     mw.FormDataContentType(),
		RawBody:         mpBuf.Bytes(),
		Candidates:      []domain.Candidate{makeCandidate("up-audio", "k-audio", upAudio.URL, domain.ProtocolOpenAIChat, "whisper-1")},
	})
	if resAudio.Err != nil || resAudio.StatusCode != http.StatusOK {
		t.Fatalf("multipart audio transcription failed: status=%d err=%v body=%s", resAudio.StatusCode, resAudio.Err, recAudio.Body.String())
	}
	if gotAudioPath != "/v1/audio/transcriptions" || gotModel != "whisper-1" || gotLang != "zh" ||
		gotFilename != "clip.mp3" || gotFileCT != "audio/mpeg" || !bytes.Equal(gotFileBytes, audioBytes) {
		t.Fatalf("multipart rewrite mismatch: path=%s model=%s lang=%s file=%s ct=%s bytes=%x",
			gotAudioPath, gotModel, gotLang, gotFilename, gotFileCT, gotFileBytes)
	}
	if resAudio.InputTokens != 15 || resAudio.OutputTokens != 6 {
		t.Fatalf("unexpected audio usage: in=%d out=%d", resAudio.InputTokens, resAudio.OutputTokens)
	}

	// 3. Binary audio/speech streaming relay.
	speechPayload := []byte{0xFF, 0xFB, 0x90, 0x64, 0x00, 0x11, 0x22, 0x33}
	upSpeech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/speech" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(speechPayload)
	}))
	defer upSpeech.Close()

	recSpeech := newTrackingRecorder()
	resSpeech := eng.ExecuteRaw(context.Background(), recSpeech, domain.RawExecRequest{
		Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 0},
		InboundProtocol: domain.ProtocolOpenAIChat,
		RequestedModel:  "tts-1",
		Operation:       "audio_speech",
		ContentType:     "application/json",
		RawBody:         []byte(`{"model":"tts-1","input":"hello","voice":"alloy"}`),
		Candidates:      []domain.Candidate{makeCandidate("up-tts", "k-tts", upSpeech.URL, domain.ProtocolOpenAIChat, "tts-1")},
	})
	if resSpeech.Err != nil || resSpeech.StatusCode != http.StatusOK || recSpeech.Header().Get("Content-Type") != "audio/mpeg" || !bytes.Equal(recSpeech.Body.Bytes(), speechPayload) {
		t.Fatalf("binary audio/speech relay mismatch: status=%d ct=%s err=%v", resSpeech.StatusCode, recSpeech.Header().Get("Content-Type"), resSpeech.Err)
	}
}

func TestPhaseD_ProxyRealtimeWS_LoopbackFailoverAndZeroLeak(t *testing.T) {
	// Candidate #1 rejects WebSocket upgrade with 503 -> Gateway must fail over to Candidate #2.
	upFailWS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"message":"realtime overloaded"}}`)
	}))
	defer upFailWS.Close()

	// Candidate #2 accepts real WebSocket upgrade, asserts query/headers, echoes text & binary frames,
	// and sends a response.done frame with usage!
	var (
		gotWSPath   string
		gotWSModel  string
		gotWSAuth   string
		gotWSBeta   string
		wsActiveNow atomic.Int32
	)
	upOKWS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotWSPath = r.URL.Path
		gotWSModel = r.URL.Query().Get("model")
		gotWSAuth = r.Header.Get("Authorization")
		gotWSBeta = r.Header.Get("OpenAI-Beta")

		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()

		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			// Echo frame back with same type (text or binary).
			if err := c.Write(r.Context(), typ, data); err != nil {
				return
			}
			// After binary frame, send a realtime response.done usage frame.
			if typ == websocket.MessageBinary {
				usageFrame := []byte(`{"type":"response.done","response":{"usage":{"input_tokens":120,"output_tokens":45,"input_token_details":{"cached_tokens":30}}}}`)
				if err := c.Write(r.Context(), websocket.MessageText, usageFrame); err != nil {
					return
				}
			}
		}
	}))
	defer upOKWS.Close()

	inf := newMockInflight()
	flow := &mockFlowObserver{}
	eng := NewEngine(EngineDeps{
		Health:       health.NewTracker(),
		Inflight:     inf,
		FlowObserver: flow,
	})

	resultCh := make(chan domain.ExecResult, 1)
	gatewaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res := eng.ProxyRealtimeWS(r.Context(), w, r, domain.RawExecRequest{
			RequestID:       "ws-req-1",
			ClientAgent:     "RealtimeSDK",
			Group:           &domain.RouteGroup{ID: "g-rt", Name: "Realtime", MaxSwitches: 2},
			InboundProtocol: domain.ProtocolOpenAIChat,
			RequestedModel:  "gpt-4o-realtime",
			Operation:       "realtime",
			Candidates: []domain.Candidate{
				makeCandidate("up-ws-1", "k-ws-1", upFailWS.URL, domain.ProtocolOpenAIChat, "gpt-4o-realtime-preview"),
				makeCandidate("up-ws-2", "k-ws-2", upOKWS.URL, domain.ProtocolOpenAIChat, "gpt-4o-realtime-preview"),
			},
		})
		resultCh <- res
	}))
	defer gatewaySrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	clientURL := "ws" + strings.TrimPrefix(gatewaySrv.URL, "http") + "/v1/realtime?model=gpt-4o-realtime"
	clientConn, _, err := websocket.Dial(ctx, clientURL, nil)
	if err != nil {
		t.Fatalf("client websocket.Dial failed: %v", err)
	}

	// 1. Text frame round-trip.
	wantText := `{"type":"session.update","session":{"voice":"alloy"}}`
	if err := clientConn.Write(ctx, websocket.MessageText, []byte(wantText)); err != nil {
		t.Fatalf("client write text failed: %v", err)
	}
	gotType, gotData, err := clientConn.Read(ctx)
	if err != nil || gotType != websocket.MessageText || string(gotData) != wantText {
		t.Fatalf("unexpected text echo: type=%v data=%q err=%v", gotType, gotData, err)
	}

	// Verify Inflight lease is actively held while WS session is open!
	wsActiveNow.Store(int32(inf.ActiveUpstream("k-ws-2")))
	if wsActiveNow.Load() != 1 {
		t.Fatalf("expected active inflight lease == 1 on k-ws-2 while WS open, got %d", wsActiveNow.Load())
	}

	// 2. Binary frame round-trip + response.done usage frame.
	wantBin := []byte{0x01, 0x02, 0x03, 0x04, 0xAA, 0xBB, 0xCC}
	if err := clientConn.Write(ctx, websocket.MessageBinary, wantBin); err != nil {
		t.Fatalf("client write binary failed: %v", err)
	}
	gotBinType, gotBinData, err := clientConn.Read(ctx)
	if err != nil || gotBinType != websocket.MessageBinary || !bytes.Equal(gotBinData, wantBin) {
		t.Fatalf("unexpected binary echo: type=%v data=%x err=%v", gotBinType, gotBinData, err)
	}
	// Read the response.done usage frame sent by upstream.
	uType, uData, err := clientConn.Read(ctx)
	if err != nil || uType != websocket.MessageText || !strings.Contains(string(uData), "response.done") {
		t.Fatalf("expected response.done frame, got type=%v data=%q err=%v", uType, uData, err)
	}

	// Cleanly close client WebSocket.
	_ = clientConn.Close(websocket.StatusNormalClosure, "done")

	var wsRes domain.ExecResult
	select {
	case wsRes = <-resultCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for ProxyRealtimeWS result")
	}

	if wsRes.Err != nil || wsRes.StatusCode != http.StatusOK {
		t.Fatalf("unexpected ProxyRealtimeWS result: status=%d class=%s err=%v", wsRes.StatusCode, wsRes.ErrorClass, wsRes.Err)
	}
	if gotWSPath != "/v1/realtime" || gotWSModel != "gpt-4o-realtime-preview" ||
		gotWSAuth != "Bearer sk-test-k-ws-2" || gotWSBeta != "realtime=v1" {
		t.Fatalf("unexpected upstream WS handshake: path=%s model=%s auth=%s beta=%s", gotWSPath, gotWSModel, gotWSAuth, gotWSBeta)
	}
	if wsRes.UpstreamID != "up-ws-2" || wsRes.UpstreamKeyID != "k-ws-2" || len(wsRes.AttemptTrail) != 2 {
		t.Fatalf("expected failover to up-ws-2/k-ws-2 in 2 attempts, got up=%s key=%s trail=%+v", wsRes.UpstreamID, wsRes.UpstreamKeyID, wsRes.AttemptTrail)
	}
	if wsRes.InputTokens != 120 || wsRes.OutputTokens != 45 || wsRes.CacheReadTokens != 30 {
		t.Fatalf("expected realtime usage extracted (120/45/30), got in=%d out=%d cache=%d", wsRes.InputTokens, wsRes.OutputTokens, wsRes.CacheReadTokens)
	}
	if inf.ActiveUpstream("k-ws-1") != 0 || inf.ActiveUpstream("k-ws-2") != 0 || inf.TotalActive() != 0 {
		t.Fatalf("leaked inflight lease after WS close: k1=%d k2=%d total=%d", inf.ActiveUpstream("k-ws-1"), inf.ActiveUpstream("k-ws-2"), inf.TotalActive())
	}
	if len(flow.starts) != 1 || len(flow.updates) == 0 || len(flow.finishes) != 1 || flow.finishes[0].State != "completed" {
		t.Fatalf("unexpected FlowObserver lifecycle for WS: starts=%d updates=%d finishes=%+v", len(flow.starts), len(flow.updates), flow.finishes)
	}
}

func TestEngine_NonStreamCodexSynthesisAndBridgeTranslation(t *testing.T) {
	streamOnlyHandler := func(respID, text string, seenStream *atomic.Bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			reqBody, _ := io.ReadAll(r.Body)
			if !gjson.GetBytes(reqBody, "stream").Bool() {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"message":"Stream must be set to true"}}`)
				return
			}
			if seenStream != nil {
				seenStream.Store(true)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":%q,\"object\":\"response\",\"status\":\"in_progress\",\"output\":[]}}\n\n", respID)
			fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", text)
			fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":%q,\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-5\",\"output\":[{\"id\":\"msg_1\",\"type\":\"message\",\"status\":\"completed\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}],\"usage\":{\"input_tokens\":15,\"output_tokens\":3,\"total_tokens\":18}}}\n\n", respID, text)
			fmt.Fprint(w, "data: [DONE]\n\n")
		}
	}

	// 1. Inbound OpenAI Chat (stream:false) -> stream-only Codex upstream -> OpenAI Chat JSON.
	t.Run("OpenAIChat_to_stream_only_Codex", func(t *testing.T) {
		var sawStream atomic.Bool
		srv := httptest.NewServer(streamOnlyHandler("resp_sse_chat", "PONG", &sawStream))
		defer srv.Close()

		inf := newMockInflight()
		eng := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: inf})
		cand := makeCandidate("u-codex-1", "k-codex-1", srv.URL, domain.ProtocolOpenAIResponses, "gpt-5")
		cand.IsPassthrough = false

		rec := newTrackingRecorder()
		res := eng.Execute(context.Background(), rec, domain.ExecRequest{
			Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 0, FirstContentTimeoutMs: 2000},
			InboundProtocol: domain.ProtocolOpenAIChat,
			RequestedModel:  "gpt-5",
			Operation:       "chat",
			Stream:          false,
			RawBody:         []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"Reply PONG"}]}`),
			Candidates:      []domain.Candidate{cand},
		})
		if res.Err != nil || res.StatusCode != http.StatusOK || !sawStream.Load() {
			t.Fatalf("expected HTTP 200 with forced upstream stream, got status=%d sawStream=%v err=%v body=%s", res.StatusCode, sawStream.Load(), res.Err, rec.Body.String())
		}
		if got := gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.content").String(); got != "PONG" {
			t.Fatalf("expected choices[0].message.content=PONG, got %q body=%s", got, rec.Body.String())
		}
		if res.InputTokens != 15 || res.OutputTokens != 3 {
			t.Fatalf("expected usage 15/3, got in=%d out=%d", res.InputTokens, res.OutputTokens)
		}
		if inf.TotalActive() != 0 {
			t.Fatalf("leaked inflight lease: %d", inf.TotalActive())
		}
	})

	// 2. Inbound OpenAI Responses (stream:false, passthrough) -> stream-only Codex upstream -> canonical Responses JSON.
	t.Run("OpenAIResponses_passthrough_to_stream_only_Codex", func(t *testing.T) {
		var sawStream atomic.Bool
		srv := httptest.NewServer(streamOnlyHandler("resp_sse_pass", "PASS_OK", &sawStream))
		defer srv.Close()

		eng := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: newMockInflight()})
		cand := makeCandidate("u-codex-2", "k-codex-2", srv.URL, domain.ProtocolOpenAIResponses, "gpt-5")
		cand.IsPassthrough = true

		rec := newTrackingRecorder()
		res := eng.Execute(context.Background(), rec, domain.ExecRequest{
			Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 0, FirstContentTimeoutMs: 2000},
			InboundProtocol: domain.ProtocolOpenAIResponses,
			RequestedModel:  "gpt-5",
			Operation:       "responses",
			Stream:          false,
			RawBody:         []byte(`{"model":"gpt-5","input":"hi"}`),
			Candidates:      []domain.Candidate{cand},
		})
		if res.Err != nil || res.StatusCode != http.StatusOK || !sawStream.Load() {
			t.Fatalf("expected HTTP 200 with forced upstream stream, got status=%d sawStream=%v err=%v body=%s", res.StatusCode, sawStream.Load(), res.Err, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); !strings.Contains(got, "application/json") {
			t.Fatalf("expected application/json Content-Type, got %q", got)
		}
		if got := gjson.GetBytes(rec.Body.Bytes(), "object").String(); got != "response" {
			t.Fatalf("expected object=response, got %q body=%s", got, rec.Body.String())
		}
		if got := gjson.GetBytes(rec.Body.Bytes(), "output.0.content.0.text").String(); got != "PASS_OK" {
			t.Fatalf("expected output[0].content[0].text=PASS_OK, got %q body=%s", got, rec.Body.String())
		}
		if res.InputTokens != 15 || res.OutputTokens != 3 {
			t.Fatalf("expected usage 15/3, got in=%d out=%d", res.InputTokens, res.OutputTokens)
		}
	})

	// 3. Inbound OpenAI Chat (stream:false) -> application/json openai_responses upstream -> OpenAI Chat JSON.
	t.Run("OpenAIChat_to_JSON_OpenAIResponses", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"resp_json_1","object":"response","status":"completed","model":"gpt-5","output":[{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"JSON_OK"}]}],"usage":{"input_tokens":9,"output_tokens":4,"total_tokens":13}}`)
		}))
		defer srv.Close()

		eng := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: newMockInflight()})
		cand := makeCandidate("u-resp-json", "k-resp-json", srv.URL, domain.ProtocolOpenAIResponses, "gpt-5")
		cand.IsPassthrough = false

		rec := newTrackingRecorder()
		res := eng.Execute(context.Background(), rec, domain.ExecRequest{
			Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 0, FirstContentTimeoutMs: 2000},
			InboundProtocol: domain.ProtocolOpenAIChat,
			RequestedModel:  "gpt-5",
			Operation:       "chat",
			Stream:          false,
			RawBody:         []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"Reply JSON_OK"}]}`),
			Candidates:      []domain.Candidate{cand},
		})
		if res.Err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("expected HTTP 200, got status=%d err=%v body=%s", res.StatusCode, res.Err, rec.Body.String())
		}
		if got := gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.content").String(); got != "JSON_OK" {
			t.Fatalf("expected choices[0].message.content=JSON_OK, got %q body=%s", got, rec.Body.String())
		}
		if res.InputTokens != 9 || res.OutputTokens != 4 {
			t.Fatalf("expected usage 9/4, got in=%d out=%d", res.InputTokens, res.OutputTokens)
		}
	})

	// 4. CollectResponsesStreamAsNonStream surfaces retryable gate error if SSE terminates before response.completed.
	t.Run("CollectResponsesStreamAsNonStream_missing_completed_returns_retryable", func(t *testing.T) {
		gate := NewContentGate(GateConfig{})
		sseBody := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"half\"}\n\ndata: [DONE]\n\n"
		hdr := make(http.Header)
		hdr.Set("Content-Type", "text/event-stream")
		_, ce := gate.CollectResponsesStreamAsNonStream(
			context.Background(),
			domain.ProtocolOpenAIResponses,
			io.NopCloser(strings.NewReader(sseBody)),
			hdr,
			"responses",
			2*time.Second,
			time.Now(),
		)
		if ce == nil || !ce.Retryable || ce.GateVerdict != GateVerdictNonStreamInvalid {
			t.Fatalf("expected retryable GateVerdictNonStreamInvalid error, got %+v", ce)
		}
	})
}

type mockTraceScheduler struct {
	mockPlanRecorderScheduler
}

func (s *mockTraceScheduler) Plan(req domain.PlanRequest) domain.PlanResult {
	res := s.mockPlanRecorderScheduler.Plan(req)
	for i, c := range res.Ordered {
		if c.Upstream == nil || c.Key == nil {
			continue
		}
		res.Traces = append(res.Traces, domain.CandidateScoreTrace{
			Rank:             i + 1,
			UpstreamID:       c.Upstream.ID,
			UpstreamName:     c.Upstream.Name,
			KeyID:            c.Key.ID,
			KeyName:          c.Key.Name,
			UpstreamProtocol: c.Upstream.Protocol,
			IsPassthrough:    c.IsPassthrough,
		})
	}
	return res
}

func TestEngine_FailedExecutionBackfillsUpstreamTarget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"bad model input","type":"invalid_request_error","code":"invalid_request_error"}}`)
	}))
	defer srv.Close()

	eng := NewEngine(EngineDeps{Scheduler: &mockTraceScheduler{}, Health: health.NewTracker(), Inflight: newMockInflight()})
	cand := makeCandidate("up-fail-target", "k-fail-target", srv.URL, domain.ProtocolOpenAIResponses, "gpt-5")
	cand.IsPassthrough = false

	rec := newTrackingRecorder()
	res := eng.Execute(context.Background(), rec, domain.ExecRequest{
		Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 0, FirstContentTimeoutMs: 2000},
		InboundProtocol: domain.ProtocolOpenAIChat,
		RequestedModel:  "gpt-5",
		Operation:       "chat",
		Stream:          false,
		RawBody:         []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`),
		Candidates:      []domain.Candidate{cand},
	})

	if res.StatusCode != http.StatusBadRequest || res.ErrorClass != domain.ErrClassClientInvalid {
		t.Fatalf("expected 400 client_invalid, got status=%d class=%s err=%v", res.StatusCode, res.ErrorClass, res.Err)
	}
	if res.UpstreamID != "up-fail-target" || res.UpstreamKeyID != "k-fail-target" || res.UpstreamModel != "gpt-5" {
		t.Fatalf("expected failed execution to backfill target, got up=%q key=%q model=%q", res.UpstreamID, res.UpstreamKeyID, res.UpstreamModel)
	}
	if res.UpstreamProtocol != domain.ProtocolOpenAIResponses || res.IsPassthrough {
		t.Fatalf("expected failed execution to backfill upstreamProtocol=openai_responses isPassthrough=false, got proto=%q passthrough=%v", res.UpstreamProtocol, res.IsPassthrough)
	}
}

func TestContentGate_OpenAIResponsesLongReasoningEnvelopeAndKeepalives(t *testing.T) {
	t.Run("long_reasoning_envelope_with_keepalives_streams_cleanly", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)

			// Emit > 20 lifecycle, keepalive, and reasoning envelope events before first text delta
			// (reproduces production Codex gpt-6.1-sol false-positive buffer_overflow at 8 events).
			frames := []string{
				`event: response.created` + "\n" + `data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}` + "\n\n",
				`event: response.queued` + "\n" + `data: {"type":"response.queued","response":{"id":"resp_1","status":"queued"}}` + "\n\n",
				`event: response.in_progress` + "\n" + `data: {"type":"response.in_progress","response":{"id":"resp_1","status":"in_progress"}}` + "\n\n",
			}
			for i := 0; i < 12; i++ {
				frames = append(frames, `event: ping`+"\n"+`data: {"type":"ping"}`+"\n\n")
			}
			frames = append(frames,
				`event: response.output_item.added`+"\n"+`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`+"\n\n",
				`event: response.reasoning_summary_part.added`+"\n"+`data: {"type":"response.reasoning_summary_part.added","item_id":"rs_1","part":{"type":"summary_text","text":""}}`+"\n\n",
				`event: response.reasoning_summary_part.done`+"\n"+`data: {"type":"response.reasoning_summary_part.done","item_id":"rs_1","part":{"type":"summary_text","text":""}}`+"\n\n",
				`event: response.output_item.done`+"\n"+`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`+"\n\n",
				`event: response.output_item.added`+"\n"+`data: {"type":"response.output_item.added","output_index":1,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`+"\n\n",
				`event: response.content_part.added`+"\n"+`data: {"type":"response.content_part.added","item_id":"msg_1","part":{"type":"output_text","text":""}}`+"\n\n",
				`event: response.output_text.delta`+"\n"+`data: {"type":"response.output_text.delta","item_id":"msg_1","delta":"Hello Codex"}`+"\n\n",
				`event: response.completed`+"\n"+`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"id":"msg_1","type":"message","content":[{"type":"output_text","text":"Hello Codex"}]}],"usage":{"input_tokens":50,"output_tokens":10}}}`+"\n\n",
			)
			for _, f := range frames {
				_, _ = io.WriteString(w, f)
				if fl != nil {
					fl.Flush()
				}
			}
		}))
		defer up.Close()

		eng := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: newMockInflight()})
		rec := newTrackingRecorder()
		res := eng.Execute(context.Background(), rec, domain.ExecRequest{
			Group:           &domain.RouteGroup{ID: "g1", MaxSwitches: 1, FirstContentTimeoutMs: 5000},
			InboundProtocol: domain.ProtocolOpenAIResponses,
			RequestedModel:  "gpt-6.1-sol",
			Operation:       "responses",
			Stream:          true,
			RawBody:         []byte(`{"model":"gpt-6.1-sol","stream":true,"input":"hi"}`),
			Candidates: []domain.Candidate{
				makeCandidate("up-resp", "k-resp", up.URL, domain.ProtocolOpenAIResponses, "gpt-6.1-sol"),
			},
		})
		if res.Err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 OK without fake_200_empty_stream, got status=%d class=%s err=%v", res.StatusCode, res.ErrorClass, res.Err)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `"type":"response.created"`) || !strings.Contains(body, `"delta":"Hello Codex"`) {
			t.Fatalf("expected prebuffered lifecycle and delta events in relayed stream, got:\n%s", body)
		}
	})

	t.Run("encrypted_reasoning_and_codex_tool_events_recognized", func(t *testing.T) {
		cases := []struct {
			name  string
			ev    sse.Event
			valid bool
		}{
			{
				name:  "lifecycle_in_progress_not_yet_valid",
				ev:    sse.Event{Type: "response.in_progress", Data: `{"type":"response.in_progress"}`},
				valid: false,
			},
			{
				name:  "empty_reasoning_added_not_yet_valid",
				ev:    sse.Event{Type: "response.output_item.added", Data: `{"type":"response.output_item.added","item":{"type":"reasoning","summary":[]}}`},
				valid: false,
			},
			{
				name:  "encrypted_reasoning_done_is_valid",
				ev:    sse.Event{Type: "response.output_item.done", Data: `{"type":"response.output_item.done","item":{"type":"reasoning","encrypted_content":"gAAAAAB..."}}`},
				valid: true,
			},
			{
				name:  "custom_tool_call_input_delta_is_valid",
				ev:    sse.Event{Type: "response.custom_tool_call_input.delta", Data: `{"type":"response.custom_tool_call_input.delta","delta":"*** Begin Patch"}`},
				valid: true,
			},
			{
				name:  "shell_call_item_added_is_valid",
				ev:    sse.Event{Type: "response.output_item.added", Data: `{"type":"response.output_item.added","item":{"type":"shell_call","id":"sh_1"}}`},
				valid: true,
			},
			{
				name:  "response_incomplete_with_output_is_valid",
				ev:    sse.Event{Type: "response.incomplete", Data: `{"type":"response.incomplete","response":{"output":[{"type":"message"}]}}`},
				valid: true,
			},
		}
		for _, tc := range cases {
			if got := IsValidStreamEvent(domain.ProtocolOpenAIResponses, tc.ev); got != tc.valid {
				t.Errorf("%s: IsValidStreamEvent() = %v, want %v", tc.name, got, tc.valid)
			}
		}
	})

	t.Run("non_stream_synthesis_survives_many_keepalives_and_envelope_frames", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("event: response.created\ndata: {\"type\":\"response.created\"}\n\n")
		sb.WriteString("event: response.in_progress\ndata: {\"type\":\"response.in_progress\"}\n\n")
		for i := 0; i < 15; i++ {
			sb.WriteString("event: ping\ndata: {\"type\":\"ping\"}\n\n")
		}
		for i := 0; i < 10; i++ {
			sb.WriteString("event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"reasoning\"}}\n\n")
		}
		sb.WriteString("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"done\"}]}]}}\n\n")

		gate := NewContentGate(GateConfig{})
		hdr := http.Header{"Content-Type": []string{"text/event-stream"}}
		gns, ce := gate.CollectResponsesStreamAsNonStream(
			context.Background(),
			domain.ProtocolOpenAIResponses,
			io.NopCloser(strings.NewReader(sb.String())),
			hdr,
			"responses",
			2*time.Second,
			time.Now(),
		)
		if ce != nil || gns == nil {
			t.Fatalf("expected clean non-stream synthesis across >25 frames, got err=%+v", ce)
		}
	})
}

type cancelOnDoneWriter struct {
	*trackingRecorder
	cancelOnSubstring string
	cancel            context.CancelFunc
}

func (w *cancelOnDoneWriter) Write(p []byte) (int, error) {
	n, err := w.trackingRecorder.Write(p)
	if w.cancel != nil && w.cancelOnSubstring != "" && strings.Contains(string(p), w.cancelOnSubstring) {
		w.cancel()
	}
	return n, err
}

func TestEngine_ClientDisconnectAfterTerminalEventIs200Not499(t *testing.T) {
	t.Run("disconnect_immediately_upon_done_while_upstream_eof_lags_records_200", func(t *testing.T) {
		upstreamRelease := make(chan struct{})
		defer close(upstreamRelease)

		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_test_1\",\"created_at\":1700000000,\"model\":\"gpt-6.2-sol\"}}\n\n")
			_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Hello world\"}\n\n")
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_test_1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":86686,\"output_tokens\":230,\"input_tokens_details\":{\"cached_tokens\":80256}}}}\n\n")
			if fl != nil {
				fl.Flush()
			}
			// Simulate remote upstream lagging on HTTP chunked EOF until downstream closes.
			select {
			case <-r.Context().Done():
			case <-upstreamRelease:
			}
		}))
		defer up.Close()

		eng := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: newMockInflight()})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		rec := &cancelOnDoneWriter{
			trackingRecorder:  newTrackingRecorder(),
			cancelOnSubstring: "data: [DONE]",
			cancel:            cancel,
		}

		cand := makeCandidate("up_aishenji", "k1", up.URL, domain.ProtocolOpenAIResponses, "gpt-6.2-sol")
		cand.IsPassthrough = false

		res := eng.Execute(ctx, rec, domain.ExecRequest{
			Group:           &domain.RouteGroup{ID: "grp_stable", FirstContentTimeoutMs: 5000},
			InboundProtocol: domain.ProtocolOpenAIChat,
			RequestedModel:  "gpt-6.2-sol",
			Operation:       "chat",
			Stream:          true,
			RawBody:         []byte(`{"model":"gpt-6.2-sol","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			Candidates:      []domain.Candidate{cand},
		})

		if res.StatusCode != http.StatusOK || res.ErrorClass != "" {
			t.Fatalf("expected 200 OK without error_class, got status=%d class=%q msg=%q err=%v", res.StatusCode, res.ErrorClass, res.ErrorMessage, res.Err)
		}
		if res.InputTokens != 86686 || res.OutputTokens != 230 || res.CacheReadTokens != 80256 {
			t.Fatalf("unexpected usage: in=%d out=%d cr=%d", res.InputTokens, res.OutputTokens, res.CacheReadTokens)
		}
		if gotDone := strings.Count(rec.Body.String(), "data: [DONE]"); gotDone != 1 {
			t.Fatalf("expected exactly 1 data: [DONE] marker, got %d in body:\n%s", gotDone, rec.Body.String())
		}
	})

	t.Run("disconnect_mid_stream_before_terminal_event_still_records_499", func(t *testing.T) {
		upstreamRelease := make(chan struct{})
		defer close(upstreamRelease)

		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Partial\"}\n\n")
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-upstreamRelease:
			}
		}))
		defer up.Close()

		eng := NewEngine(EngineDeps{Health: health.NewTracker(), Inflight: newMockInflight()})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		rec := &cancelOnDoneWriter{
			trackingRecorder:  newTrackingRecorder(),
			cancelOnSubstring: "Partial",
			cancel:            cancel,
		}

		cand := makeCandidate("up_aishenji", "k1", up.URL, domain.ProtocolOpenAIResponses, "gpt-6.2-sol")
		cand.IsPassthrough = false

		res := eng.Execute(ctx, rec, domain.ExecRequest{
			Group:           &domain.RouteGroup{ID: "grp_stable", FirstContentTimeoutMs: 5000},
			InboundProtocol: domain.ProtocolOpenAIChat,
			RequestedModel:  "gpt-6.2-sol",
			Operation:       "chat",
			Stream:          true,
			RawBody:         []byte(`{"model":"gpt-6.2-sol","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			Candidates:      []domain.Candidate{cand},
		})

		if res.StatusCode != 499 || res.ErrorClass != domain.ErrClassClientCanceled {
			t.Fatalf("expected 499 client_canceled on mid-stream disconnect, got status=%d class=%q", res.StatusCode, res.ErrorClass)
		}
	})
}

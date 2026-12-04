package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

func TestParseSendKeyAndTags(t *testing.T) {
	uid, base, err := ParseSendKey("scx-42098-AbCdEf1234567890")
	if err != nil {
		t.Fatalf("ParseSendKey valid error: %v", err)
	}
	if uid != "42098" || base != "https://42098.max.ft07.com" {
		t.Fatalf("unexpected ParseSendKey output: uid=%q base=%q", uid, base)
	}

	for _, bad := range []string{"", "SCX-42-AbCdEf1234567890", "sct-42-abc", "scx-000-AbCdEf1234567890", "scx-12-short"} {
		if _, _, err := ParseSendKey(bad); err == nil {
			t.Fatalf("expected ParseSendKey error for %q", bad)
		}
	}

	tags, err := NormalizeTags([]string{"  Vernier ", "Vernier", strings.Repeat("字", 40)})
	if err != nil {
		t.Fatalf("NormalizeTags unexpected error: %v", err)
	}
	if len(tags) != 2 || len([]rune(tags[1])) != 32 {
		t.Fatalf("unexpected normalized tags: %+v", tags)
	}
}

func TestSCMaxClient_SendPayloadsErrorsAndRetries(t *testing.T) {
	const testKey = "scx-9988-AbCdEfGhIjKlMnOpQrStUvWx"

	t.Run("200_success_with_footer_and_action_motion_preserved_on_truncation", func(t *testing.T) {
		var gotAuth, gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/send" || r.Method != http.MethodPost {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			gotAuth = r.Header.Get("Authorization")
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			raw, _ := json.Marshal(payload)
			gotBody = string(raw)
			w.Header().Set("X-Request-ID", "req_scmax_1")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"pushid":"401","message_id":"401"}`))
		}))
		defer srv.Close()

		c, err := NewClient(testKey, srv.URL, srv.Client())
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		btn, ok := BuildActionButton("https://vernier.example.com", []byte("secret-hmac"), ActionButtonOptions{
			Label:       "复检",
			ConfirmText: "立即复检？",
			Style:       "primary",
			Icon:        "zap",
			Action:      ActionRecheckBalances,
		})
		if !ok {
			t.Fatalf("expected BuildActionButton ok")
		}
		res, err := c.Send(context.Background(), Message{
			Title:         strings.Repeat("标", 120),
			Body:          strings.Repeat("内容正文 ", 6000), // > 32 KB
			Links:         []LinkItem{{Label: "控制台", URL: "https://vernier.example.com/upstreams"}},
			ActionButtons: []ActionButton{btn},
		})
		if err != nil {
			t.Fatalf("Send failed: %v", err)
		}
		if res.PushID != "401" || res.RequestID != "req_scmax_1" {
			t.Fatalf("unexpected SendResult: %+v", res)
		}
		if gotAuth != "Bearer "+testKey {
			t.Fatalf("unexpected auth header: %q", gotAuth)
		}
		var decoded struct {
			Title string `json:"title"`
			Desp  string `json:"desp"`
		}
		if err := json.Unmarshal([]byte(gotBody), &decoded); err != nil {
			t.Fatalf("decode captured payload: %v", err)
		}
		if len([]rune(decoded.Title)) > MaxTitleRunes {
			t.Fatalf("title exceeded %d runes: %d", MaxTitleRunes, len([]rune(decoded.Title)))
		}
		if len(decoded.Desp) > MaxDespBytes {
			t.Fatalf("desp exceeded %d bytes: %d", MaxDespBytes, len(decoded.Desp))
		}
		if !strings.Contains(decoded.Desp, "\n\n[复检](sccall://vernier.example.com/api/scmax/action?") {
			t.Fatalf("expected standalone ActionMotion button preserved at tail, got tail=%q", decoded.Desp[len(decoded.Desp)-240:])
		}
	})

	t.Run("permanent_403_never_retries_and_redacts_key", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"host_mismatch","message":"bad host for ` + testKey + `"}`))
		}))
		defer srv.Close()

		c, _ := NewClient(testKey, srv.URL, srv.Client())
		c.retryDelays = []time.Duration{time.Millisecond, time.Millisecond}
		_, err := c.Send(context.Background(), Message{Title: "hi"})
		if calls.Load() != 1 {
			t.Fatalf("expected permanent 403 not to retry, got %d calls", calls.Load())
		}
		var se *SendError
		if !errors.As(err, &se) || !se.Permanent {
			t.Fatalf("expected Permanent SendError, got %+v", err)
		}
		if strings.Contains(err.Error(), testKey) {
			t.Fatalf("SendKey leaked into error message: %s", err.Error())
		}
	})

	t.Run("429_silent_or_with_retry_after_never_retries", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "45")
			w.WriteHeader(http.StatusTooManyRequests)
			// Silent empty body (>2x firewall limit)
		}))
		defer srv.Close()

		c, _ := NewClient(testKey, srv.URL, srv.Client())
		c.retryDelays = []time.Duration{time.Millisecond}
		_, err := c.Send(context.Background(), Message{Title: "hi"})
		if calls.Load() != 1 {
			t.Fatalf("expected 429 not to retry inside Send, got %d", calls.Load())
		}
		var se *SendError
		if !errors.As(err, &se) || se.RetryAfter != 45*time.Second || !strings.Contains(se.Error(), "firewall_silent") {
			t.Fatalf("expected firewall_silent SendError with 45s retryAfter, got %+v err=%v", se, err)
		}
	})

	t.Run("5xx_retries_and_succeeds", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"pushid":"402","message_id":"402"}`))
		}))
		defer srv.Close()

		c, _ := NewClient(testKey, srv.URL, srv.Client())
		c.retryDelays = []time.Duration{time.Millisecond, time.Millisecond}
		res, err := c.Send(context.Background(), Message{Title: "retry ok"})
		if err != nil || res.PushID != "402" || calls.Load() != 2 {
			t.Fatalf("expected retry success on 2nd call, got res=%+v err=%v calls=%d", res, err, calls.Load())
		}
	})
}

func TestActionMotionGuardsAndHMAC(t *testing.T) {
	for _, bad := range []string{
		"http://vernier.example.com",
		"https://localhost:8080",
		"https://vernier.local",
		"https://127.0.0.1",
		"https://10.0.0.5",
		"https://192.168.1.10",
		"https://172.18.0.14",
		"https://100.64.1.2",
		"https://vernier",
	} {
		if _, ok := IsPublicHTTPSURL(bad); ok {
			t.Fatalf("expected IsPublicHTTPSURL to reject %q", bad)
		}
	}

	now := time.Unix(1700000000, 0).UTC()
	secret := []byte("session-secret-hmac")
	btn, ok := BuildActionButton("https://vernier.example.com", secret, ActionButtonOptions{
		Label:       "停用密钥",
		ConfirmText: "确认停用？",
		Style:       "danger",
		Icon:        "invalid-icon-name", // should fallback cleanly to zap
		Action:      ActionDisableKey,
		TargetID:    "uk_123",
		TTL:         time.Hour,
		Now:         now,
	})
	if !ok {
		t.Fatalf("expected BuildActionButton ok")
	}
	u, err := url.Parse(btn.Href)
	if err != nil || u.Scheme != "sccall" || u.Query().Get("sc.icon") != "zap" || u.Query().Get("sc.button") != "1" {
		t.Fatalf("unexpected ActionMotion href: %s (err=%v)", btn.Href, err)
	}
	act, target, err := VerifyActionRequest(secret, u.Query(), now.Add(5*time.Minute))
	if err != nil || act != ActionDisableKey || target != "uk_123" {
		t.Fatalf("VerifyActionRequest failed: act=%q target=%q err=%v", act, target, err)
	}
	if _, _, err := VerifyActionRequest(secret, u.Query(), now.Add(2*time.Hour)); err == nil {
		t.Fatalf("expected expired token error")
	}
}

type mockDispatcherStore struct {
	mu       sync.Mutex
	settings domain.ServerChanMaxSettings
	lastPush string
	lastErr  string
}

func (m *mockDispatcherStore) GetServerChanMaxSettings(_ context.Context, envFallback string) (*domain.ServerChanMaxSettings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.settings
	if cp.SendKeyPlain == "" && envFallback != "" {
		cp.SendKeyPlain = envFallback
		cp.HasSendKey = true
		cp.SendKeySource = "env"
	}
	return &cp, nil
}

func (m *mockDispatcherStore) UpdateServerChanMaxDeliveryState(_ context.Context, pushID string, pushedAt time.Time, errMsg string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastPush = pushID
	m.lastErr = errMsg
	m.settings.LastPushID = pushID
	m.settings.LastPushAt = &pushedAt
	m.settings.LastError = errMsg
	return nil
}

func TestDispatcher_DigestDedupAndCooldown(t *testing.T) {
	var sentCount atomic.Int32
	var lastTitle, lastDesp string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Title string `json:"title"`
			Desp  string `json:"desp"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		lastTitle, lastDesp = body.Title, body.Desp
		if sentCount.Add(1) == 3 {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"pushid":"p-1","message_id":"p-1"}`))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC)
	st := &mockDispatcherStore{
		settings: domain.ServerChanMaxSettings{
			Enabled:                  true,
			SendKeyPlain:             "scx-555-AbCdEf1234567890",
			HasSendKey:               true,
			Endpoint:                 srv.URL,
			ConsoleURL:               "https://vernier.example.com",
			ActionMotionEnabled:      true,
			RepeatCooldownMinutes:    60,
			NotifyOnBalanceLow:       true,
			NotifyOnBalanceEmpty:     true,
			NotifyOnBalanceError:     true,
			NotifyOnBalanceRecovered: true,
		},
	}
	d := NewDispatcher(st, "", []byte("hmac"), nil)
	d.httpClient = srv.Client()
	d.nowFn = func() time.Time { return now }

	amt1 := 1.25
	amt0 := 0.0
	events := []BalanceAlertEvent{
		{
			UpstreamID: "up1", UpstreamName: "relay-a", KeyID: "k1", KeyName: "Plus",
			PreviousStatus: domain.BalanceStatusOK, CurrentStatus: domain.BalanceStatusLow,
			Amount: &amt1, Currency: "USD", LowThreshold: 5, KeyStillEnabled: true,
		},
		{
			UpstreamID: "up2", UpstreamName: "relay-b", KeyID: "k2", KeyName: "Main",
			PreviousStatus: domain.BalanceStatusLow, CurrentStatus: domain.BalanceStatusEmpty,
			Amount: &amt0, Currency: "USD", KeyStillEnabled: true,
		},
	}

	// 1. Batch merges into 1 digest send.
	d.NotifyBalanceEvents(context.Background(), events)
	if sentCount.Load() != 1 || !strings.Contains(lastTitle, "2 项变动") || !strings.Contains(lastDesp, "relay-a") || !strings.Contains(lastDesp, "relay-b") {
		t.Fatalf("expected 1 merged digest push, count=%d title=%q desp=%q", sentCount.Load(), lastTitle, lastDesp)
	}

	// 2. Duplicate alerts within cooldown window are suppressed.
	now = now.Add(10 * time.Minute)
	d.NotifyBalanceEvents(context.Background(), events)
	if sentCount.Load() != 1 {
		t.Fatalf("expected duplicate alerts suppressed within cooldown, got count=%d", sentCount.Load())
	}

	// 3. Recovery fires immediately & triggers 429 on mock (count becomes 2? wait recovery is 2nd call -> succeeds, then escalation triggers 3rd -> 429).
	amtOK := 20.0
	d.NotifyBalanceEvents(context.Background(), []BalanceAlertEvent{{
		UpstreamID: "up1", UpstreamName: "relay-a", KeyID: "k1", KeyName: "Plus",
		PreviousStatus: domain.BalanceStatusLow, CurrentStatus: domain.BalanceStatusOK,
		Amount: &amtOK, Currency: "USD",
	}})
	if sentCount.Load() != 2 {
		t.Fatalf("expected recovery alert to bypass repeat cooldown, got count=%d", sentCount.Load())
	}

	// 4. Re-triggering low after recovery sends -> mock returns 429 -> sets cooldown.
	d.NotifyBalanceEvents(context.Background(), []BalanceAlertEvent{events[0]})
	if sentCount.Load() != 3 {
		t.Fatalf("expected 3rd call hitting 429, got %d", sentCount.Load())
	}
	if _, err := d.SendTest(context.Background()); err == nil || !strings.Contains(err.Error(), "冷却中") {
		t.Fatalf("expected SendTest blocked by 429 cooldown, got err=%v", err)
	}
}

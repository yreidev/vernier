package upstreamsync

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/notify"
)

func TestCheckBalance_NewAPIUnlimitedQuotaAndSentinel(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			_, _ = w.Write([]byte(`{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"USD"}}`))
		case "/api/usage/token/":
			if r.Header.Get("Authorization") == "Bearer sk-neg-unlimited" {
				// Regression guard: unlimited_quota=true with negative total_available must stay unlimited.
				_, _ = w.Write([]byte(`{"code":true,"message":"ok","data":{"total_available":-37789576,"total_granted":342,"total_used":37789918,"unlimited_quota":true}}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":false,"message":"not found"}`))
		case "/v1/dashboard/billing/subscription":
			_, _ = w.Write([]byte(`{"hard_limit_usd":100000000,"has_payment_method":false}`))
		case "/v1/dashboard/billing/usage":
			_, _ = w.Write([]byte(`{"total_usage":5595.4}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st := newMemSyncStore()
	up := domain.Upstream{
		ID:           "up_newapi",
		Name:         "newapi-relay",
		Protocol:     domain.ProtocolOpenAIChat,
		BaseURL:      srv.URL,
		UpstreamType: domain.UpstreamTypeNewAPI,
		BalanceConfig: domain.UpstreamBalanceConfig{
			AutoDisableOnEmpty: true,
			LowThreshold:       5,
		},
		Enabled: true,
	}
	st.upstreams[up.ID] = up
	st.keys["uk_1"] = domain.UpstreamKey{
		ID:          "uk_1",
		UpstreamID:  up.ID,
		Name:        "unlimited-neg",
		SecretPlain: "sk-neg-unlimited",
		Enabled:     true,
	}
	st.keys["uk_2"] = domain.UpstreamKey{
		ID:          "uk_2",
		UpstreamID:  up.ID,
		Name:        "sentinel-1e8",
		SecretPlain: "sk-billing-sentinel",
		Enabled:     true,
	}

	svc := NewService(st, &noopRouting{}, WithBalancePacing(0))
	res, err := svc.CheckUpstreamBalance(context.Background(), up.ID)
	if err != nil {
		t.Fatalf("CheckUpstreamBalance: %v", err)
	}
	if len(res.Keys) != 2 {
		t.Fatalf("expected 2 keys checked, got %d", len(res.Keys))
	}

	k1 := st.keys["uk_1"]
	if !k1.Enabled {
		t.Fatal("unlimited key with negative total_available must NEVER be auto-disabled")
	}
	if k1.BalanceSnapshot == nil || k1.BalanceSnapshot.Status != domain.BalanceStatusUnlimited || !k1.BalanceSnapshot.Unlimited {
		t.Fatalf("expected unlimited status for uk_1, got %+v", k1.BalanceSnapshot)
	}
	if k1.BalanceSnapshot.Amount != nil {
		t.Fatalf("expected nil Amount on unlimited snapshot, got %v", *k1.BalanceSnapshot.Amount)
	}

	k2 := st.keys["uk_2"]
	if k2.BalanceSnapshot == nil || k2.BalanceSnapshot.Status != domain.BalanceStatusUnlimited || !k2.BalanceSnapshot.Unlimited {
		t.Fatalf("expected sentinel 1e8 to resolve to unlimited, got %+v", k2.BalanceSnapshot)
	}
	if k2.BalanceSnapshot.Used == nil || *k2.BalanceSnapshot.Used < 55.95 || *k2.BalanceSnapshot.Used > 55.96 {
		t.Fatalf("expected Used=55.954 USD, got %v", k2.BalanceSnapshot.Used)
	}

	if res.Snapshot == nil || res.Snapshot.Status != domain.BalanceStatusUnlimited {
		t.Fatalf("expected upstream aggregate unlimited, got %+v", res.Snapshot)
	}
}

func TestCheckBalance_NewAPIMgmtAndMinCap(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			_, _ = w.Write([]byte(`{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"USD"}}`))
		case "/api/user/self":
			_, _ = w.Write([]byte(`{"success":true,"data":{"group":"default","quota":5000000,"used_quota":2500000,"username":"tester"}}`))
		case "/api/token/":
			_, _ = w.Write([]byte(`{"success":true,"data":[{"id":7,"name":"k-capped","key":"test1111","status":1,"remain_quota":1500000,"used_quota":500000,"unlimited_quota":false,"expired_time":0},{"id":8,"name":"k-unlim","key":"test2222","status":1,"remain_quota":0,"used_quota":100000,"unlimited_quota":true,"expired_time":0}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st := newMemSyncStore()
	up := domain.Upstream{
		ID:             "up_mgmt",
		Name:           "newapi-mgmt",
		Protocol:       domain.ProtocolOpenAIChat,
		BaseURL:        srv.URL,
		UpstreamType:   domain.UpstreamTypeNewAPI,
		MgmtUserID:     "42",
		MgmtTokenPlain: "mgmt-secret",
		Enabled:        true,
	}
	st.upstreams[up.ID] = up
	st.keys["uk_cap"] = domain.UpstreamKey{
		ID:             "uk_cap",
		UpstreamID:     up.ID,
		Name:           "capped",
		SecretPlain:    "sk-test1111",
		ManagedTokenID: 7,
		Enabled:        true,
	}
	st.keys["uk_unlim"] = domain.UpstreamKey{
		ID:             "uk_unlim",
		UpstreamID:     up.ID,
		Name:           "unlim",
		SecretPlain:    "sk-test2222",
		ManagedTokenID: 8,
		Enabled:        true,
	}

	svc := NewService(st, &noopRouting{}, WithBalancePacing(0))
	_, err := svc.CheckUpstreamBalance(context.Background(), up.ID)
	if err != nil {
		t.Fatalf("CheckUpstreamBalance: %v", err)
	}
	capKey := st.keys["uk_cap"]
	if capKey.BalanceSnapshot == nil || capKey.BalanceSnapshot.Amount == nil || *capKey.BalanceSnapshot.Amount != 3.0 {
		t.Fatalf("expected capped token min($3, $10)=$3, got %+v", capKey.BalanceSnapshot)
	}
	unlimKey := st.keys["uk_unlim"]
	if unlimKey.BalanceSnapshot == nil || unlimKey.BalanceSnapshot.Amount == nil || *unlimKey.BalanceSnapshot.Amount != 10.0 {
		t.Fatalf("expected unlimited token to reflect account $10, got %+v", unlimKey.BalanceSnapshot)
	}
}

func TestCheckBalance_Sub2APIAccountDedupAnd503Retention(t *testing.T) {
	t.Parallel()

	var failMode atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/usage" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if failMode.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"type":"usage_temporarily_disabled","message":"usage endpoint temporarily disabled"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"isValid":true,"balance":8.51,"remaining":8.51,"unit":"USD"}`))
	}))
	defer srv.Close()

	st := newMemSyncStore()
	up := domain.Upstream{
		ID:           "up_sub2",
		Name:         "sub2-relay",
		Protocol:     domain.ProtocolOpenAIResponses,
		BaseURL:      srv.URL,
		UpstreamType: domain.UpstreamTypeAuto,
		BalanceConfig: domain.UpstreamBalanceConfig{
			AutoDisableOnEmpty: true,
			LowThreshold:       5,
		},
		Enabled: true,
	}
	st.upstreams[up.ID] = up
	for i := 1; i <= 4; i++ {
		id := fmt.Sprintf("uk_s%d", i)
		st.keys[id] = domain.UpstreamKey{
			ID:          id,
			UpstreamID:  up.ID,
			Name:        id,
			SecretPlain: "sk-sub-" + id,
			Enabled:     true,
		}
	}

	svc := NewService(st, &noopRouting{}, WithBalancePacing(0))
	res, err := svc.CheckUpstreamBalance(context.Background(), up.ID)
	if err != nil {
		t.Fatalf("first CheckUpstreamBalance: %v", err)
	}
	// Crucial: 4 account-scoped keys must report $8.51 once, NOT 4 * 8.51 = $34.04.
	if res.Snapshot == nil || res.Snapshot.Amount == nil || *res.Snapshot.Amount != 8.51 {
		t.Fatalf("expected account-deduped balance $8.51, got %+v", res.Snapshot)
	}

	// Simulate transient 503 error -> previous Amount & LastSuccessAt must be preserved.
	failMode.Store(true)
	res2, err := svc.CheckUpstreamBalance(context.Background(), up.ID)
	if err != nil {
		t.Fatalf("second CheckUpstreamBalance: %v", err)
	}
	if res2.Snapshot == nil || res2.Snapshot.Status != domain.BalanceStatusError {
		t.Fatalf("expected error status on 503, got %+v", res2.Snapshot)
	}
	if res2.Snapshot.Amount == nil || *res2.Snapshot.Amount != 8.51 {
		t.Fatalf("expected previous amount $8.51 retained on 503, got %+v", res2.Snapshot)
	}
	if res2.Snapshot.LastSuccessAt == nil {
		t.Fatal("expected LastSuccessAt preserved on 503")
	}
	for i := 1; i <= 4; i++ {
		k := st.keys[fmt.Sprintf("uk_s%d", i)]
		if !k.Enabled {
			t.Fatalf("transient 503 error must NEVER disable key %s", k.ID)
		}
	}
}

func TestCCH_LoginQuotaSessionRefreshAndRatioProbe(t *testing.T) {
	t.Parallel()

	var (
		mu         sync.Mutex
		loginCount int
		seenUA     string
		invalidate bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenUA = r.Header.Get("User-Agent")
		mu.Unlock()

		switch r.URL.Path {
		case "/api/auth/login":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["key"] != "sk-cch-valid" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			mu.Lock()
			loginCount++
			tok := fmt.Sprintf("sess-%d", loginCount)
			invalidate = false
			mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "auth-token", Value: tok, HttpOnly: true})
			_, _ = w.Write([]byte(`{"ok":true}`))

		case "/api/actions/my-usage/getMyQuota":
			c, err := r.Cookie("auth-token")
			mu.Lock()
			should401 := invalidate
			mu.Unlock()
			if err != nil || c.Value == "" || should401 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"expired"}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"keyIsEnabled": true,
				"userIsEnabled": true,
				"keyProviderGroup": "openai-codex",
				"keyLimit5hUsd": 20,
				"keyCurrent5hUsd": 5,
				"keyLimitTotalUsd": 100,
				"keyCurrentTotalUsd": 97.5,
				"userLimitDailyUsd": 50,
				"userCurrentDailyUsd": 10
			}`))

		case "/api/actions/my-usage/getMyUsageLogsBatchFull":
			c, err := r.Cookie("auth-token")
			if err != nil || c.Value == "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			nowStr := time.Now().UTC().Format(time.RFC3339)
			_, _ = fmt.Fprintf(w, `{
				"logs": [
					{"statusCode": 200, "costUsd": 1.0, "createdAt": %q, "providerChain": [{"multiplier": 0.25}]},
					{"statusCode": 200, "costUsd": 3.0, "createdAt": %q, "providerChain": [{"multiplier": 0.20}]}
				]
			}`, nowStr, nowStr)

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st := newMemSyncStore()
	up := domain.Upstream{
		ID:           "up_cch",
		Name:         "cc2",
		Protocol:     domain.ProtocolOpenAIResponses,
		BaseURL:      srv.URL,
		UpstreamType: domain.UpstreamTypeCCH,
		BalanceConfig: domain.UpstreamBalanceConfig{
			LowThreshold: 5,
		},
		Enabled: true,
	}
	st.upstreams[up.ID] = up
	st.keys["uk_cch"] = domain.UpstreamKey{
		ID:          "uk_cch",
		UpstreamID:  up.ID,
		Name:        "cc2",
		SecretPlain: "sk-cch-valid",
		Enabled:     true,
	}

	svc := NewService(st, &noopRouting{}, WithBalancePacing(0))

	// 1. Balance probe -> tightest window is key:total (100 - 97.5 = 2.5 <= LowThreshold 5 => low)
	kRes, err := svc.CheckKeyBalance(context.Background(), "uk_cch")
	if err != nil {
		t.Fatalf("CheckKeyBalance CCH: %v", err)
	}
	if seenUA != cchUserAgent {
		t.Fatalf("expected CCH User-Agent %q, got %q", cchUserAgent, seenUA)
	}
	if kRes.Snapshot == nil || kRes.Snapshot.Status != domain.BalanceStatusLow {
		t.Fatalf("expected status low ($2.50 <= $5), got %+v", kRes.Snapshot)
	}
	if kRes.Snapshot.Amount == nil || *kRes.Snapshot.Amount != 2.5 {
		t.Fatalf("expected tightest remaining 2.5, got %v", kRes.Snapshot.Amount)
	}
	if len(kRes.Snapshot.Windows) != 3 {
		t.Fatalf("expected 3 active quota windows, got %d", len(kRes.Snapshot.Windows))
	}

	// 2. Ratio probe reuses session and computes weighted multiplier: (1*0.25 + 3*0.20)/4 = 0.2125
	rRes, err := svc.SyncKeyRatio(context.Background(), "uk_cch", "")
	if err != nil {
		t.Fatalf("SyncKeyRatio CCH: %v", err)
	}
	if rRes.Status != StatusSynced || rRes.Multiplier == nil || *rRes.Multiplier != 0.2125 {
		t.Fatalf("expected ratio 0.2125 synced, got %+v", rRes)
	}
	if rRes.UpstreamGroup != "openai-codex" {
		t.Fatalf("expected UpstreamGroup openai-codex, got %q", rRes.UpstreamGroup)
	}
	if loginCount != 1 {
		t.Fatalf("expected cached CCH cookie reuse (loginCount=1), got %d", loginCount)
	}

	// 3. Invalidate session -> must transparently re-login once
	mu.Lock()
	invalidate = true
	mu.Unlock()
	if _, err := svc.CheckKeyBalance(context.Background(), "uk_cch"); err != nil {
		t.Fatalf("re-login balance check failed: %v", err)
	}
	if loginCount != 2 {
		t.Fatalf("expected re-login on 401 (loginCount=2), got %d", loginCount)
	}
}

func TestCheckBalance_VendorsAndCustomAdapterAndAutoDisable(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/cchp/account":
			_, _ = w.Write([]byte(`{"object":"cchp.account","currency":"USD","balance":{"available":12.5,"unlimited":false,"wallet":12.5,"packages":0,"spendable":12.5},"limits":{"key":[{"window":"daily","limit":20,"used":19,"remaining":1}]}}`))
		case "/key/info":
			_, _ = w.Write([]byte(`{"key":"sk-litellm","info":{"spend":40,"max_budget":100}}`))
		case "/apiStats/api/user-stats":
			_, _ = w.Write([]byte(`{"success":true,"data":{"limits":{"dailyCostLimit":10,"currentDailyCost":10,"totalCostLimit":50,"currentTotalCost":10}}}`))
		case "/custom-bal":
			// Deliberately fail with secret echoed in error to verify redaction.
			if r.URL.Query().Get("fail") == "1" {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"bad key ` + r.URL.Query().Get("k") + `"}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"credits_left":250000}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st := newMemSyncStore()
	upCCHP := domain.Upstream{ID: "up_cchp", Name: "cchp", Protocol: domain.ProtocolOpenAIResponses, BaseURL: srv.URL, UpstreamType: domain.UpstreamTypeCCHP, Enabled: true}
	upLite := domain.Upstream{ID: "up_lite", Name: "lite", Protocol: domain.ProtocolOpenAIChat, BaseURL: srv.URL, UpstreamType: domain.UpstreamTypeLiteLLM, Enabled: true}
	upCRS := domain.Upstream{
		ID: "up_crs", Name: "crs", Protocol: domain.ProtocolAnthropic, BaseURL: srv.URL, UpstreamType: domain.UpstreamTypeCRS,
		BalanceConfig: domain.UpstreamBalanceConfig{AutoDisableOnEmpty: true, LowThreshold: 5},
		Enabled:       true,
	}
	upCustom := domain.Upstream{
		ID: "up_custom", Name: "custom-openai", Protocol: domain.ProtocolOpenAIChat, BaseURL: "https://api.openai.com", UpstreamType: domain.UpstreamTypeStandard,
		BalanceConfig: domain.UpstreamBalanceConfig{
			Custom: &domain.CustomBalanceConfig{
				Enabled:  true,
				URL:      srv.URL + "/custom-bal?k={{apiKey}}",
				Method:   "GET",
				JSONPath: "data.credits_left",
				Divisor:  10000,
				Currency: "CNY",
			},
		},
		Enabled: true,
	}
	upCustomErr := domain.Upstream{
		ID: "up_custom_err", Name: "custom-err", Protocol: domain.ProtocolOpenAIChat, BaseURL: "https://api.openai.com", UpstreamType: domain.UpstreamTypeStandard,
		BalanceConfig: domain.UpstreamBalanceConfig{
			Custom: &domain.CustomBalanceConfig{
				Enabled:  true,
				URL:      srv.URL + "/custom-bal?k={{apiKey}}&fail=1",
				Method:   "GET",
				JSONPath: "data.credits_left",
			},
		},
		Enabled: true,
	}
	upOfficial := domain.Upstream{ID: "up_oai", Name: "openai-official", Protocol: domain.ProtocolOpenAIChat, BaseURL: "https://api.openai.com/v1", UpstreamType: domain.UpstreamTypeAuto, Enabled: true}

	for _, u := range []domain.Upstream{upCCHP, upLite, upCRS, upCustom, upCustomErr, upOfficial} {
		st.upstreams[u.ID] = u
	}
	st.keys["uk_cchp"] = domain.UpstreamKey{ID: "uk_cchp", UpstreamID: "up_cchp", Name: "k1", SecretPlain: "sk-cchp", Enabled: true}
	st.keys["uk_lite"] = domain.UpstreamKey{ID: "uk_lite", UpstreamID: "up_lite", Name: "k2", SecretPlain: "sk-lite", Enabled: true}
	st.keys["uk_crs"] = domain.UpstreamKey{ID: "uk_crs", UpstreamID: "up_crs", Name: "k3", SecretPlain: "sk-crs", Enabled: true}
	st.keys["uk_custom"] = domain.UpstreamKey{ID: "uk_custom", UpstreamID: "up_custom", Name: "k4", SecretPlain: "sk-super-secret-custom", Enabled: true}
	st.keys["uk_custom_err"] = domain.UpstreamKey{ID: "uk_custom_err", UpstreamID: "up_custom_err", Name: "k5", SecretPlain: "sk-secret-to-redact-1234", Enabled: true}
	st.keys["uk_oai"] = domain.UpstreamKey{ID: "uk_oai", UpstreamID: "up_oai", Name: "k6", SecretPlain: "sk-oai", Enabled: true}

	var alerts []notify.BalanceAlertEvent
	svc := NewService(st, &noopRouting{},
		WithBalancePacing(0),
		WithBalanceAlertSink(func(_ context.Context, evs []notify.BalanceAlertEvent) {
			alerts = append(alerts, evs...)
		}),
	)

	sweep, err := svc.CheckAllUpstreamsBalance(context.Background())
	if err != nil {
		t.Fatalf("CheckAllUpstreamsBalance: %v", err)
	}
	if sweep.CheckedUpstreams != 6 {
		t.Fatalf("expected 6 checked upstreams, got %d", sweep.CheckedUpstreams)
	}

	if sn := st.keys["uk_cchp"].BalanceSnapshot; sn == nil || sn.Amount == nil || *sn.Amount != 1.0 {
		t.Fatalf("expected CCHP tightest daily key remaining $1.0, got %+v", sn)
	}
	if sn := st.keys["uk_lite"].BalanceSnapshot; sn == nil || sn.Amount == nil || *sn.Amount != 60.0 {
		t.Fatalf("expected LiteLLM remaining $60.0, got %+v", sn)
	}
	// CRS daily limit exhausted -> status empty AND autoDisableOnEmpty disabled uk_crs!
	if st.keys["uk_crs"].Enabled {
		t.Fatal("expected uk_crs with exhausted finite quota and AutoDisableOnEmpty=true to be disabled")
	}
	if sn := st.keys["uk_custom"].BalanceSnapshot; sn == nil || sn.Amount == nil || *sn.Amount != 25.0 || sn.Currency != "CNY" {
		t.Fatalf("expected Custom CNY 25.0, got %+v", sn)
	}
	if sn := st.keys["uk_custom_err"].BalanceSnapshot; sn == nil || sn.Status != domain.BalanceStatusError {
		t.Fatalf("expected Custom error status, got %+v", sn)
	} else if stringsContainsSecret(sn.Error, "sk-secret-to-redact-1234") {
		t.Fatalf("expected API key redacted in error snapshot, got %q", sn.Error)
	}
	if sn := st.keys["uk_oai"].BalanceSnapshot; sn == nil || sn.Status != domain.BalanceStatusUnsupported {
		t.Fatalf("expected OpenAI official host unsupported without HTTP call, got %+v", sn)
	}
	if len(alerts) == 0 {
		t.Fatal("expected at least one BalanceAlertEvent dispatched for empty/low/error keys")
	}
}

func stringsContainsSecret(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) && containsFold(haystack, needle)
}

func containsFold(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestCheckBalance_DirectVendorsAndSchedulerDue(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/balance":
			_, _ = w.Write([]byte(`{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"48.50","granted_balance":"10.00","topped_up_balance":"38.50"}]}`))
		case "/api/v1/key":
			if r.Header.Get("Authorization") == "Bearer sk-or-unlimited" {
				_, _ = w.Write([]byte(`{"data":{"limit":null,"limit_remaining":null,"usage":1.25}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"limit":20,"limit_remaining":14.5,"usage":5.5,"is_free_tier":false}}`))
		case "/api/v1/credits":
			_, _ = w.Write([]byte(`{"data":{"total_credits":50,"total_usage":12.5}}`))
		case "/v1/user/info":
			_, _ = w.Write([]byte(`{"code":20000,"status":true,"data":{"balance":"5.0","chargeBalance":"15.0","totalBalance":"20.0"}}`))
		case "/v1/users/me/balance":
			_, _ = w.Write([]byte(`{"code":0,"status":true,"data":{"available_balance":66.6,"cash_balance":50.0,"voucher_balance":16.6}}`))
		case "/v1/token_plan/remains":
			_, _ = w.Write([]byte(`{"code":0,"base_resp":{"status_code":0},"data":{"current_interval_total_count":100000,"current_interval_usage_count":25000}}`))
		case "/api/monitor/usage/quota/limit":
			// Ensure raw API key without Bearer prefix is sent to Zhipu monitor endpoint.
			if r.Header.Get("Authorization") != "sk-zhipu-coding" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"code":200,"data":{"level":"Max","limits":[{"type":"TOKENS_LIMIT","percentage":35}]}}`))
		case "/v1/user/balance":
			_, _ = w.Write([]byte(`{"credit_balance":125000}`))
		case "/api/report/getUserOverview":
			if r.Header.Get("Api-Key") != "sk-aiproxy" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"data":{"totalPoints":3200}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st := newMemSyncStore()
	svc := NewService(st, &noopRouting{}, WithBalancePacing(0))
	ctx := context.Background()
	u := &domain.Upstream{ID: "u_v", Name: "vendor", BaseURL: srv.URL, Enabled: true}

	if sn := svc.probeDeepSeekBalance(ctx, u, "sk-ds", 5); sn.Currency != "CNY" || sn.Amount == nil || *sn.Amount != 48.50 {
		t.Fatalf("DeepSeek failed: %+v", sn)
	}
	if sn := svc.probeOpenRouterBalance(ctx, u, "sk-or-cap", 5); sn.Scope != "key" || sn.Amount == nil || *sn.Amount != 14.5 {
		t.Fatalf("OpenRouter key limit failed: %+v", sn)
	}
	if sn := svc.probeOpenRouterBalance(ctx, u, "sk-or-unlimited", 5); sn.Scope != "account" || sn.Amount == nil || *sn.Amount != 37.5 {
		t.Fatalf("OpenRouter credits fallback failed: %+v", sn)
	}
	if sn := svc.probeSiliconFlowBalance(ctx, u, "sk-sf", 5); sn.Currency != "CNY" || sn.Amount == nil || *sn.Amount != 20.0 {
		t.Fatalf("SiliconFlow failed: %+v", sn)
	}
	if sn := svc.probeMoonshotBalance(ctx, u, "sk-ms", 5); sn.Currency != "CNY" || sn.Amount == nil || *sn.Amount != 66.6 {
		t.Fatalf("Moonshot failed: %+v", sn)
	}
	if sn := svc.probeMiniMaxBalance(ctx, u, "sk-mm", 5); sn.Currency != "TOKENS" || sn.Amount == nil || *sn.Amount != 75000 {
		t.Fatalf("MiniMax failed: %+v", sn)
	}
	if sn := svc.probeZhipuBalance(ctx, u, "sk-zhipu-coding", 5); sn.Currency != "PCT" || sn.PlanName != "Max" || sn.Amount == nil || *sn.Amount != 65 {
		t.Fatalf("Zhipu failed: %+v", sn)
	}
	if sn := svc.probeNovitaBalance(ctx, u, "sk-novita", 5); sn.Currency != "USD" || sn.Amount == nil || *sn.Amount != 12.5 {
		t.Fatalf("Novita failed: %+v", sn)
	}
	if sn := svc.probeAIProxyBalance(ctx, u, "sk-aiproxy", 5); sn.Currency != "PTS" || sn.Amount == nil || *sn.Amount != 3200 {
		t.Fatalf("AIProxy failed: %+v", sn)
	}

	// Verify Scheduler due balance sweep updates upstream & key snapshots.
	st.upstreams["up_sched"] = domain.Upstream{
		ID:           "up_sched",
		Name:         "sched-custom",
		Protocol:     domain.ProtocolOpenAIChat,
		BaseURL:      srv.URL,
		UpstreamType: domain.UpstreamTypeStandard,
		BalanceConfig: domain.UpstreamBalanceConfig{
			AutoCheckEnabled: true,
			IntervalMinutes:  15,
			LowThreshold:     5,
			Custom: &domain.CustomBalanceConfig{
				Enabled:  true,
				URL:      srv.URL + "/v1/user/balance",
				JSONPath: "credit_balance",
				Divisor:  10000,
				Currency: "USD",
			},
		},
		Enabled: true,
	}
	st.keys["uk_sched"] = domain.UpstreamKey{
		ID:          "uk_sched",
		UpstreamID:  "up_sched",
		Name:        "sched-k",
		SecretPlain: "sk-sched",
		Enabled:     true,
	}
	sched := NewScheduler(svc, time.Minute)
	sched.RunOnce(ctx)
	if upSnap := st.upstreams["up_sched"].BalanceSnapshot; upSnap == nil || upSnap.Amount == nil || *upSnap.Amount != 12.5 {
		t.Fatalf("expected Scheduler.RunOnce to populate upstream balance $12.5, got %+v", upSnap)
	}
}

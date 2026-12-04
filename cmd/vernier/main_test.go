package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/yreidev/vernier/internal/admin/gen"
	"github.com/yreidev/vernier/internal/config"
	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/notify"
	"github.com/yreidev/vernier/internal/release"
	"github.com/yreidev/vernier/internal/selfupdate"

	"github.com/caarlos0/env/v11"
)

func TestEndToEnd_FullStackAdminIngressAndCheckpoint(t *testing.T) {
	// 1. Start a mock Anthropic upstream server.
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-20250514"}]}`))
		case "/v1/messages":
			if r.Header.Get("x-api-key") != "sk-ant-upstream-secret-9999" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"bad upstream key"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{
				"id":"msg_e2e_1",
				"type":"message",
				"role":"assistant",
				"model":"claude-sonnet-4-20250514",
				"content":[{"type":"text","text":"hello from upstream"}],
				"usage":{"input_tokens":120,"output_tokens":30,"cache_read_input_tokens":40}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstreamSrv.Close()

	// 2. Boot the full application backed by an isolated temp SQLite database.
	dataDir := t.TempDir()
	cfg, err := config.LoadWithOptions(env.Options{
		Environment: map[string]string{
			"ADDR":                    "127.0.0.1:0",
			"DATA_DIR":                dataDir,
			"ADMIN_PASSWORD":          "e2e-admin-pass",
			"CHECKPOINT_INTERVAL_SEC": "60",
		},
	})
	if err != nil {
		t.Fatalf("config.LoadWithOptions: %v", err)
	}

	ctx := context.Background()
	app, err := buildApplication(ctx, cfg)
	if err != nil {
		t.Fatalf("buildApplication: %v", err)
	}
	app.startBackground()

	// Verify /healthz
	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected /healthz 200, got %d", rec.Code)
	}

	// Verify SPA root responds cleanly
	rec = httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected / SPA 200, got %d", rec.Code)
	}

	// 3. Admin login -> cookie
	loginReq := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", strings.NewReader(`{"password":"e2e-admin-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	app.router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]

	doAdmin := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rr := httptest.NewRecorder()
		app.router.ServeHTTP(rr, req)
		return rr
	}

	// 4. Create upstream + upstream key + sync models + bind to default group + create client key
	rec = doAdmin(http.MethodPost, "/api/admin/upstreams", `{
		"name":"Mock Anthropic",
		"protocol":"anthropic",
		"baseUrl":"`+upstreamSrv.URL+`",
		"costMultiplier":0.5
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create upstream: %d %s", rec.Code, rec.Body.String())
	}
	var up gen.UpstreamView
	_ = json.Unmarshal(rec.Body.Bytes(), &up)

	rec = doAdmin(http.MethodPost, "/api/admin/upstreams/"+up.Id+"/keys", `{
		"name":"Mock Key",
		"secret":"sk-ant-upstream-secret-9999",
		"maxConcurrency":5
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create upstream key: %d %s", rec.Code, rec.Body.String())
	}

	rec = doAdmin(http.MethodPost, "/api/admin/upstreams/"+up.Id+"/sync-models", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sync models: %d %s", rec.Code, rec.Body.String())
	}

	// Fetch default group and bind upstream
	rec = doAdmin(http.MethodGet, "/api/admin/groups", "")
	var groupsResp gen.RouteGroupListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &groupsResp)
	if len(groupsResp.Items) == 0 {
		t.Fatalf("expected seeded default route group")
	}
	defaultGroup := groupsResp.Items[0]

	rec = doAdmin(http.MethodPut, "/api/admin/groups/"+defaultGroup.Id, `{
		"slug":"`+defaultGroup.Slug+`",
		"name":"`+defaultGroup.Name+`",
		"routingStrategy":"auto_cost",
		"bindings":[{"upstreamId":"`+up.Id+`"}]
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("bind upstream to default group: %d %s", rec.Code, rec.Body.String())
	}

	// Simulate route group
	rec = doAdmin(http.MethodPost, "/api/admin/groups/"+defaultGroup.Id+"/simulate", `{
		"model":"claude-sonnet-4-20250514",
		"inboundProtocol":"anthropic"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("simulate: %d %s", rec.Code, rec.Body.String())
	}
	var simResp gen.SimulateRouteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &simResp)
	if len(simResp.Candidates) != 1 || simResp.Candidates[0].WinProbability <= 0 {
		t.Fatalf("unexpected simulate candidates: %+v", simResp.Candidates)
	}

	// Create client key
	rec = doAdmin(http.MethodPost, "/api/admin/client-keys", `{
		"name":"e2e-cli",
		"modelAllowlist":["claude-*"]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create client key: %d %s", rec.Code, rec.Body.String())
	}
	var ckResp gen.ClientKeyCreateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &ckResp)

	// 5. Call GET /v1/models with client key
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+ckResp.PlaintextToken)
	rec = httptest.NewRecorder()
	app.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "claude-sonnet-4-20250514") {
		t.Fatalf("GET /v1/models failed: %d %s", rec.Code, rec.Body.String())
	}

	// 6. Call POST /v1/messages through full ingress -> scheduler -> ContentGate -> mock upstream
	msgBody := `{"model":"claude-sonnet-4-20250514","max_tokens":64,"messages":[{"role":"user","content":"say hello"}]}`
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(msgBody))
	req.Header.Set("x-api-key", ckResp.PlaintextToken)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	app.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "hello from upstream") {
		t.Fatalf("POST /v1/messages failed: %d %s", rec.Code, rec.Body.String())
	}

	// Flush async logs and verify log detail contains ScoreTrace & AttemptTrail
	flushCtx, flushCancel := context.WithTimeout(ctx, 5*time.Second)
	defer flushCancel()
	if err := app.logWriter.Flush(flushCtx); err != nil {
		t.Fatalf("flush logs: %v", err)
	}

	rec = doAdmin(http.MethodGet, "/api/admin/logs", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list logs: %d %s", rec.Code, rec.Body.String())
	}
	var logsResp gen.RequestLogListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &logsResp)
	if logsResp.Total != 1 || len(logsResp.Items) != 1 {
		t.Fatalf("expected 1 persisted request log, got total=%d len=%d", logsResp.Total, len(logsResp.Items))
	}

	rec = doAdmin(http.MethodGet, "/api/admin/logs/"+logsResp.Items[0].Id, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get log detail: %d %s", rec.Code, rec.Body.String())
	}
	var detail gen.RequestLogDetailResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &detail)
	if len(detail.AttemptTrail) == 0 || len(detail.ScoreTrace) == 0 {
		t.Fatalf("expected non-empty attemptTrail and scoreTrace, got %d / %d", len(detail.AttemptTrail), len(detail.ScoreTrace))
	}

	// 7. Graceful shutdown persists checkpoints, and a fresh restart restores them cleanly!
	shutCtx, shutCancel := context.WithTimeout(ctx, 10*time.Second)
	defer shutCancel()
	if err := app.shutdown(shutCtx); err != nil {
		t.Fatalf("app.shutdown: %v", err)
	}

	app2, err := buildApplication(ctx, cfg)
	if err != nil {
		t.Fatalf("second buildApplication after checkpoint save: %v", err)
	}
	shutCtx2, shutCancel2 := context.WithTimeout(ctx, 10*time.Second)
	defer shutCancel2()
	if err := app2.shutdown(shutCtx2); err != nil {
		t.Fatalf("app2.shutdown: %v", err)
	}
}

func TestEndToEnd_PhaseD_VernierFullStack(t *testing.T) {
	// Mock OpenAI-compatible upstream supporting chat, embeddings, models, and a triggerable custom error.
	var upstreamChatCalls int
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini"},{"id":"text-embedding-3-small"}]}`))
		case "/v1/embeddings":
			if r.Header.Get("Authorization") != "Bearer sk-upstream-oai-secret" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"bad upstream auth"}}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{
				"object":"list",
				"data":[{"object":"embedding","index":0,"embedding":[0.1,0.2,0.3]}],
				"model":"text-embedding-3-small",
				"usage":{"prompt_tokens":42,"total_tokens":42}
			}`))
		case "/v1/chat/completions":
			upstreamChatCalls++
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if msgs, ok := payload["messages"].([]any); ok && len(msgs) > 0 {
				if first, ok := msgs[0].(map[string]any); ok && first["content"] == "trigger-rule" {
					w.Header().Set("x-request-id", "up_req_rule_999")
					w.WriteHeader(http.StatusBadGateway)
					_, _ = w.Write([]byte(`{"error":{"type":"policy","message":"custom_policy_block triggered"}}`))
					return
				}
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{
				"id":"chatcmpl_1",
				"object":"chat.completion",
				"model":"gpt-4o-mini",
				"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
				"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstreamSrv.Close()

	dataDir := t.TempDir()
	cfg, err := config.LoadWithOptions(env.Options{
		Environment: map[string]string{
			"ADDR":                    "127.0.0.1:0",
			"DATA_DIR":                dataDir,
			"ADMIN_PASSWORD":          "vernier-e2e-pass",
			"CHECKPOINT_INTERVAL_SEC": "60",
		},
	})
	if err != nil {
		t.Fatalf("config.LoadWithOptions: %v", err)
	}

	ctx := context.Background()
	app, err := buildApplication(ctx, cfg)
	if err != nil {
		t.Fatalf("buildApplication: %v", err)
	}
	app.startBackground()
	defer func() {
		shutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_ = app.shutdown(shutCtx)
	}()

	// 1. Login -> verify vernier_session cookie
	loginReq := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", strings.NewReader(`{"password":"vernier-e2e-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	app.router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]
	if cookie.Name != "vernier_session" {
		t.Fatalf("expected vernier_session cookie, got %q", cookie.Name)
	}

	doAdmin := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rr := httptest.NewRecorder()
		app.router.ServeHTTP(rr, req)
		return rr
	}

	// 2. Provision OpenAI upstream, key, sync models, bind to default group
	rec := doAdmin(http.MethodPost, "/api/admin/upstreams", `{
		"name":"Mock OpenAI",
		"protocol":"openai_chat",
		"baseUrl":"`+upstreamSrv.URL+`"
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create upstream: %d %s", rec.Code, rec.Body.String())
	}
	var up gen.UpstreamView
	_ = json.Unmarshal(rec.Body.Bytes(), &up)

	rec = doAdmin(http.MethodPost, "/api/admin/upstreams/"+up.Id+"/keys", `{
		"name":"OAI Key 1",
		"secret":"sk-upstream-oai-secret",
		"maxConcurrency":5,
		"rpmLimit":100,
		"tpmLimit":500000
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create key: %d %s", rec.Code, rec.Body.String())
	}
	var uk gen.UpstreamKeyView
	_ = json.Unmarshal(rec.Body.Bytes(), &uk)

	rec = doAdmin(http.MethodPost, "/api/admin/upstreams/"+up.Id+"/sync-models", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sync-models: %d %s", rec.Code, rec.Body.String())
	}

	// Probe key so a probe system event is recorded too
	rec = doAdmin(http.MethodPost, "/api/admin/upstream-keys/"+uk.Id+"/probe", `{"model":"gpt-4o-mini"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("probe key: %d %s", rec.Code, rec.Body.String())
	}

	rec = doAdmin(http.MethodGet, "/api/admin/groups", "")
	var groupsResp gen.RouteGroupListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &groupsResp)
	defaultGroup := groupsResp.Items[0]

	rec = doAdmin(http.MethodPut, "/api/admin/groups/"+defaultGroup.Id, `{
		"slug":"`+defaultGroup.Slug+`",
		"name":"`+defaultGroup.Name+`",
		"routingStrategy":"auto_cost",
		"bindings":[{"upstreamId":"`+up.Id+`"}]
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("bind upstream: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Create ClientKey -> verify sk-vrn- prefix
	rec = doAdmin(http.MethodPost, "/api/admin/client-keys", `{
		"name":"vernier-cli",
		"modelAllowlist":["gpt-4o-mini","text-embedding-*"]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create client key: %d %s", rec.Code, rec.Body.String())
	}
	var ckResp gen.ClientKeyCreateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &ckResp)
	if !strings.HasPrefix(ckResp.PlaintextToken, "sk-vrn-") {
		t.Fatalf("expected sk-vrn- prefix on new client key, got %q", ckResp.PlaintextToken)
	}

	// 4. Create custom ErrorRule (passthrough_stop + overrideStatusCode=422)
	rec = doAdmin(http.MethodPost, "/api/admin/error-rules", `{
		"name":"Custom Policy Passthrough",
		"priority":500,
		"enabled":true,
		"scopeProtocol":"openai_chat",
		"statusCodes":[502],
		"keywordPattern":"custom_policy_block",
		"action":"passthrough_stop",
		"overrideStatusCode":422
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create error rule: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Ingress 403 rejection (model_acl) -> MUST be persisted in request_logs!
	req403 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"claude-forbidden","messages":[{"role":"user","content":"hi"}]}`))
	req403.Header.Set("Authorization", "Bearer "+ckResp.PlaintextToken)
	req403.Header.Set("User-Agent", "Cursor/0.50.0")
	req403.Header.Set("Content-Type", "application/json")
	rec403 := httptest.NewRecorder()
	app.router.ServeHTTP(rec403, req403)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed model, got %d: %s", rec403.Code, rec403.Body.String())
	}
	req403ID := rec403.Header().Get("X-Vernier-Request-Id")
	if req403ID == "" {
		t.Fatalf("expected X-Vernier-Request-Id header")
	}

	// 6. Trigger custom ErrorRule passthrough_stop -> receives overridden 422 + raw upstream error body
	beforeCalls := upstreamChatCalls
	reqRule := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"trigger-rule"}]}`))
	reqRule.Header.Set("Authorization", "Bearer "+ckResp.PlaintextToken)
	reqRule.Header.Set("Content-Type", "application/json")
	recRule := httptest.NewRecorder()
	app.router.ServeHTTP(recRule, reqRule)
	if recRule.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected ErrorRule override status 422, got %d: %s", recRule.Code, recRule.Body.String())
	}
	if !strings.Contains(recRule.Body.String(), "custom_policy_block") {
		t.Fatalf("expected raw upstream error body passed through, got %s", recRule.Body.String())
	}
	if upstreamChatCalls-beforeCalls != 1 {
		t.Fatalf("passthrough_stop must stop after 1 attempt, got %d calls", upstreamChatCalls-beforeCalls)
	}
	reqRuleID := recRule.Header().Get("X-Vernier-Request-Id")

	// 7. Multimodal POST /v1/embeddings -> 200 + usage extracted + flow recorded
	reqEmb := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"text-embedding-3-small","input":"vernier gauge"}`))
	reqEmb.Header.Set("Authorization", "Bearer "+ckResp.PlaintextToken)
	reqEmb.Header.Set("X-Vernier-Group", "default")
	reqEmb.Header.Set("User-Agent", "openai-python/1.75.0")
	reqEmb.Header.Set("Content-Type", "application/json")
	recEmb := httptest.NewRecorder()
	app.router.ServeHTTP(recEmb, reqEmb)
	if recEmb.Code != http.StatusOK || !strings.Contains(recEmb.Body.String(), `"embedding"`) {
		t.Fatalf("POST /v1/embeddings failed: %d %s", recEmb.Code, recEmb.Body.String())
	}
	reqEmbID := recEmb.Header().Get("X-Vernier-Request-Id")

	// Flush async request logs to SQLite
	flushCtx, flushCancel := context.WithTimeout(ctx, 5*time.Second)
	defer flushCancel()
	if err := app.logWriter.Flush(flushCtx); err != nil {
		t.Fatalf("flush logs: %v", err)
	}

	// Verify 403 rejection persisted & queryable via /api/admin/logs
	rec = doAdmin(http.MethodGet, "/api/admin/logs/"+req403ID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 403 ingress rejection persisted in DB, got %d: %s", rec.Code, rec.Body.String())
	}
	var detail403 gen.RequestLogDetailResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &detail403)
	if detail403.Summary.StatusCode != 403 || detail403.Summary.RejectStage == nil || *detail403.Summary.RejectStage != "model_acl" ||
		detail403.Summary.ClientAgent == nil || *detail403.Summary.ClientAgent != "Cursor" {
		t.Fatalf("unexpected 403 rejection log: %+v", detail403.Summary)
	}

	// Verify ErrorRule log detail contains matchedErrorRule & Forensics
	rec = doAdmin(http.MethodGet, "/api/admin/logs/"+reqRuleID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected error rule log detail 200, got %d", rec.Code)
	}
	var detailRule gen.RequestLogDetailResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &detailRule)
	if len(detailRule.AttemptTrail) != 1 || detailRule.AttemptTrail[0].MatchedErrorRule == nil ||
		*detailRule.AttemptTrail[0].MatchedErrorRule != "Custom Policy Passthrough" ||
		detailRule.AttemptTrail[0].Forensics == nil || detailRule.AttemptTrail[0].Forensics.RawErrorBody == nil ||
		!strings.Contains(*detailRule.AttemptTrail[0].Forensics.RawErrorBody, "custom_policy_block") {
		t.Fatalf("expected matchedErrorRule and forensics on error attempt, got %+v", detailRule.AttemptTrail)
	}

	// Verify embeddings log persisted & filterable by operation=embeddings
	rec = doAdmin(http.MethodGet, "/api/admin/logs?operation=embeddings&clientKeyId="+ckResp.Key.Id, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("filter logs by operation=embeddings failed: %d", rec.Code)
	}
	var embLogs gen.RequestLogListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &embLogs)
	if embLogs.Total != 1 || len(embLogs.Items) != 1 || embLogs.Items[0].Id != reqEmbID || embLogs.Items[0].InputTokens != 42 {
		t.Fatalf("unexpected embeddings log list: %+v", embLogs)
	}

	// 8. Verify GET /api/admin/routing-flows
	rec = doAdmin(http.MethodGet, "/api/admin/routing-flows", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /routing-flows failed: %d %s", rec.Code, rec.Body.String())
	}
	var topo gen.RoutingTopologyResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &topo)
	if topo.ClusterMode != gen.RoutingTopologyResponseClusterModeStandalone || topo.TotalSuccess < 1 || len(topo.Groups) == 0 || len(topo.RecentFlows) == 0 {
		t.Fatalf("unexpected routing topology: %+v", topo)
	}

	// 9. Verify GET /api/admin/system-events (should have startup system + sync + probe events)
	rec = doAdmin(http.MethodGet, "/api/admin/system-events?limit=50", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /system-events failed: %d %s", rec.Code, rec.Body.String())
	}
	var sysEvs gen.SystemEventsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &sysEvs)
	cats := map[string]bool{}
	for _, ev := range sysEvs.Items {
		cats[ev.Category] = true
	}
	if !cats["system"] || !cats["sync"] || !cats["probe"] {
		t.Fatalf("expected system, sync, and probe events in /system-events, got categories=%+v items=%+v", cats, sysEvs.Items)
	}
}

func TestRunSelfTest(t *testing.T) {
	if err := runSelfTest(); err != nil {
		t.Fatalf("runSelfTest() failed: %v", err)
	}
}

func TestRunUpdateStatus(t *testing.T) {
	dataDir := t.TempDir()
	cfg, err := config.LoadWithOptions(env.Options{
		Environment: map[string]string{
			"DATA_DIR":             dataDir,
			"UPDATE_REPO":          "acme/vernier",
			"UPDATE_CHANNEL":       "prerelease",
			"UPDATE_CHECK_ENABLED": "true",
		},
	})
	if err != nil {
		t.Fatalf("config.LoadWithOptions: %v", err)
	}

	var buf bytes.Buffer
	if err := runUpdateStatus(cfg, &buf); err != nil {
		t.Fatalf("runUpdateStatus: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(buf.Bytes(), &payload); err != nil {
		t.Fatalf("decode update-status JSON: %v (raw=%s)", err, buf.String())
	}
	if payload["version"] != version {
		t.Fatalf("version = %v, want %q", payload["version"], version)
	}
	if payload["updateRepo"] != "acme/vernier" {
		t.Fatalf("updateRepo = %v, want acme/vernier", payload["updateRepo"])
	}
	if payload["updateChannel"] != "prerelease" {
		t.Fatalf("updateChannel = %v, want prerelease", payload["updateChannel"])
	}
}

func TestEndToEnd_SystemVersionPreferencesAndRollbackNotice(t *testing.T) {
	dataDir := t.TempDir()

	// Seed a fresh auto-rollback notice before startup to verify SystemEvent emission
	// and persistence of EventConsumed while keeping the banner visible until dismissed.
	if err := selfupdate.SaveManifest(dataDir, &selfupdate.Manifest{
		Slots: map[string]selfupdate.SlotMeta{},
		RolledBack: &selfupdate.RolledBackNotice{
			FailedVersion:    "0.2.0",
			RestoredVersion:  release.DefaultVersion,
			Reason:           "healthz timeout after 20s",
			CrashLogTail:     "fatal error: migration failed",
			DatabaseRestored: true,
			OccurredAt:       time.Now().UTC().Truncate(time.Second),
			EventConsumed:    false,
		},
	}); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	cfg, err := config.LoadWithOptions(env.Options{
		Environment: map[string]string{
			"ADDR":                    "127.0.0.1:0",
			"DATA_DIR":                dataDir,
			"ADMIN_PASSWORD":          "version-e2e-pass",
			"CHECKPOINT_INTERVAL_SEC": "60",
			"UPDATE_REPO":             "acme/vernier",
			"UPDATE_CHECK_ENABLED":    "true",
		},
	})
	if err != nil {
		t.Fatalf("config.LoadWithOptions: %v", err)
	}

	ctx := context.Background()
	app, err := buildApplication(ctx, cfg)
	if err != nil {
		t.Fatalf("buildApplication: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_ = app.shutdown(shutCtx)
	}()

	// Login
	loginReq := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", strings.NewReader(`{"password":"version-e2e-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	app.router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]

	doAdmin := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rr := httptest.NewRecorder()
		app.router.ServeHTTP(rr, req)
		return rr
	}

	// 1. Verify startup emitted the fresh auto-rollback warn SystemEvent
	rec := doAdmin(http.MethodGet, "/api/admin/system-events?limit=20", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /system-events: %d %s", rec.Code, rec.Body.String())
	}
	var sysEvs gen.SystemEventsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &sysEvs)
	foundSelfUpdateEvent := false
	for _, ev := range sysEvs.Items {
		if ev.Source == "selfupdate" && ev.Category == "system" && ev.Level == gen.SystemEventViewLevelWarn &&
			strings.Contains(ev.Message, "v0.2.0") && strings.Contains(ev.Message, "v"+release.DefaultVersion) {
			foundSelfUpdateEvent = true
			break
		}
	}
	if !foundSelfUpdateEvent {
		t.Fatalf("expected startup selfupdate warn SystemEvent, got %+v", sysEvs.Items)
	}

	// 2. Verify GET /api/admin/system/version?since=0.0.1 exposes embedded changelog whatsNew + rolledBack
	rec = doAdmin(http.MethodGet, "/api/admin/system/version?since=0.0.1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /system/version: %d %s", rec.Code, rec.Body.String())
	}
	var verResp gen.SystemVersionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &verResp); err != nil {
		t.Fatalf("decode /system/version: %v", err)
	}
	if verResp.Version != version || verResp.RepoSlug == nil || *verResp.RepoSlug != "acme/vernier" {
		t.Fatalf("unexpected version/repoSlug: %+v", verResp)
	}
	if len(verResp.WhatsNew) == 0 || verResp.WhatsNew[0].Version != release.DefaultVersion {
		t.Fatalf("expected embedded changelog whatsNew for %s, got %+v", release.DefaultVersion, verResp.WhatsNew)
	}
	if verResp.SelfUpdate.RolledBack == nil || verResp.SelfUpdate.RolledBack.FailedVersion != "0.2.0" ||
		!verResp.SelfUpdate.RolledBack.DatabaseRestored {
		t.Fatalf("expected rolledBack notice still visible until dismissed, got %+v", verResp.SelfUpdate.RolledBack)
	}

	// 3. Switch channel via PUT /api/admin/system/version/preferences
	rec = doAdmin(http.MethodPut, "/api/admin/system/version/preferences", `{"updateChannel":"prerelease"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /system/version/preferences: %d %s", rec.Code, rec.Body.String())
	}
	var prefResp gen.SystemVersionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prefResp)
	if prefResp.UpdateChannel != gen.Prerelease {
		t.Fatalf("expected updateChannel=prerelease, got %q", prefResp.UpdateChannel)
	}

	// 4. Dismiss auto-rollback notice via POST /api/admin/system/update/rollback
	rec = doAdmin(http.MethodPost, "/api/admin/system/update/rollback", `{"dismissNoticeOnly":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /system/update/rollback dismiss: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodGet, "/api/admin/system/version", "")
	var afterDismiss gen.SystemVersionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &afterDismiss)
	if afterDismiss.SelfUpdate.RolledBack != nil {
		t.Fatalf("expected rolledBack cleared after dismiss, got %+v", afterDismiss.SelfUpdate.RolledBack)
	}

	// Verify manifest persisted EventConsumed + channel preference
	m, err := selfupdate.LoadManifest(dataDir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if m.UpdateChannel != selfupdate.ChannelPrerelease || m.RolledBack != nil {
		t.Fatalf("unexpected persisted manifest: %+v", m)
	}
}

func TestEndToEnd_SCMaxActionCallbackEndpoint(t *testing.T) {
	dataDir := t.TempDir()
	balSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/usage" {
			_, _ = w.Write([]byte(`{"isValid":true,"balance":9.5,"unit":"USD"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer balSrv.Close()

	cfg, err := config.LoadWithOptions(env.Options{
		Environment: map[string]string{
			"ADDR":                    "127.0.0.1:0",
			"DATA_DIR":                dataDir,
			"ADMIN_PASSWORD":          "action-e2e-pass",
			"CHECKPOINT_INTERVAL_SEC": "60",
			"UPDATE_CHECK_ENABLED":    "false",
			"SERVERCHAN_SENDKEY":      "scx-77-0123456789abcdef",
		},
	})
	if err != nil {
		t.Fatalf("config.LoadWithOptions: %v", err)
	}

	ctx := context.Background()
	app, err := buildApplication(ctx, cfg)
	if err != nil {
		t.Fatalf("buildApplication: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_ = app.shutdown(shutCtx)
	}()

	// Login to admin API and seed one upstream + key.
	loginReq := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", strings.NewReader(`{"password":"action-e2e-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	app.router.ServeHTTP(loginRec, loginReq)
	cookie := loginRec.Result().Cookies()[0]

	doAdmin := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rr := httptest.NewRecorder()
		app.router.ServeHTTP(rr, req)
		return rr
	}

	createUp := `{"name":"sub2","protocol":"` + string(domain.ProtocolOpenAIResponses) + `","baseUrl":"` + balSrv.URL + `","upstreamType":"` + string(domain.UpstreamTypeSub2API) + `"}`
	rec := doAdmin(http.MethodPost, "/api/admin/upstreams", createUp)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create upstream: %d %s", rec.Code, rec.Body.String())
	}
	var upView gen.UpstreamView
	_ = json.Unmarshal(rec.Body.Bytes(), &upView)

	rec = doAdmin(http.MethodPost, "/api/admin/upstreams/"+upView.Id+"/keys", `{"name":"k1","secret":"sk-e2e-bal"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create key: %d %s", rec.Code, rec.Body.String())
	}
	var keyView gen.UpstreamKeyView
	_ = json.Unmarshal(rec.Body.Bytes(), &keyView)

	// 1. Unsigned / invalid signature callback must be rejected with 403.
	badReq := httptest.NewRequest(http.MethodPost, "/api/scmax/action?action=recheck_balances&sig=invalid", nil)
	badRec := httptest.NewRecorder()
	app.router.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on bad signature, got %d", badRec.Code)
	}

	// Derive the same HMAC secret as main.go and build signed ActionMotion URLs.
	keyMat := append(append([]byte(nil), cfg.MasterKey...), []byte(":scmax-action")...)
	if len(cfg.MasterKey) == 0 {
		keyMat = []byte(cfg.SessionSecret + ":scmax-action")
	}
	hmacSecret := sha256.Sum256(keyMat)

	// 2. Signed recheck_balances runs sweep and persists balance snapshot.
	recheckBtn, ok := notify.BuildActionButton("https://vernier.example.com", hmacSecret[:], notify.ActionButtonOptions{
		Label:  "复检余额",
		Action: notify.ActionRecheckBalances,
		Now:    time.Now().UTC(),
	})
	if !ok {
		t.Fatal("BuildActionButton recheck failed")
	}
	uRecheck, _ := url.Parse(recheckBtn.Href)
	recheckReq := httptest.NewRequest(http.MethodPost, uRecheck.Path+"?"+uRecheck.RawQuery, nil)
	recheckRec := httptest.NewRecorder()
	app.router.ServeHTTP(recheckRec, recheckReq)
	if recheckRec.Code != http.StatusOK {
		t.Fatalf("signed recheck expected 200, got %d: %s", recheckRec.Code, recheckRec.Body.String())
	}

	// 3. Signed disable_key disables target key cleanly.
	disBtn, ok := notify.BuildActionButton("https://vernier.example.com", hmacSecret[:], notify.ActionButtonOptions{
		Label:    "禁用密钥",
		Action:   notify.ActionDisableKey,
		TargetID: keyView.Id,
		Now:      time.Now().UTC(),
	})
	if !ok {
		t.Fatal("BuildActionButton disable failed")
	}
	uDis, _ := url.Parse(disBtn.Href)
	disReq := httptest.NewRequest(http.MethodPost, uDis.Path+"?"+uDis.RawQuery, nil)
	disRec := httptest.NewRecorder()
	app.router.ServeHTTP(disRec, disReq)
	if disRec.Code != http.StatusOK {
		t.Fatalf("signed disable_key expected 200, got %d: %s", disRec.Code, disRec.Body.String())
	}

	// Verify key is now disabled and upstream balance snapshot was recorded.
	listRec := doAdmin(http.MethodGet, "/api/admin/upstreams", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list upstreams: %d", listRec.Code)
	}
	var listResp gen.UpstreamListResponse
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	if len(listResp.Items) != 1 || len(listResp.Items[0].Keys) != 1 {
		t.Fatalf("unexpected upstream list: %+v", listResp.Items)
	}
	gotKey := listResp.Items[0].Keys[0]
	if gotKey.Enabled {
		t.Fatal("expected ActionDisableKey to disable target key")
	}
	if gotKey.BalanceSnapshot == nil || gotKey.BalanceSnapshot.Amount == nil || *gotKey.BalanceSnapshot.Amount != 9.5 {
		t.Fatalf("expected persisted key balance snapshot $9.5, got %+v", gotKey.BalanceSnapshot)
	}
}

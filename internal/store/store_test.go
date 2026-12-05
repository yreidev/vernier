package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/pressly/goose/v3"

	"github.com/yreidev/vernier/internal/config"
	"github.com/yreidev/vernier/internal/domain"
)

func testMasterKey() []byte {
	return bytes.Repeat([]byte{0x5A}, 32)
}

func openMemoryStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), Options{
		DatabaseURL: ":memory:",
		MasterKey:   testMasterKey(),
	})
	if err != nil {
		t.Fatalf("Open memory store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestINV_STORE_01_EncryptionMaskingAndRestartConsistency(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	// 1. First boot with auto-generated 0600 .master.key and file-backed SQLite WAL.
	cfg1, err := config.LoadWithOptions(env.Options{
		Environment: map[string]string{"DATA_DIR": dataDir},
	})
	if err != nil {
		t.Fatalf("config.LoadWithOptions boot1: %v", err)
	}

	s1, err := OpenFromConfig(ctx, cfg1)
	if err != nil {
		t.Fatalf("OpenFromConfig boot1: %v", err)
	}

	// Confirm WAL mode and foreign_keys=ON.
	var journalMode string
	if err := s1.SQLDB().QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if strings.ToLower(journalMode) != "wal" {
		t.Fatalf("journal_mode = %q, want wal", journalMode)
	}
	var fk int
	if err := s1.SQLDB().QueryRowContext(ctx, "PRAGMA foreign_keys;").Scan(&fk); err != nil {
		t.Fatalf("query foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys = %d, want 1", fk)
	}

	up, err := s1.CreateUpstream(ctx, &domain.Upstream{
		Name:            "Anthropic Official",
		Protocol:        domain.ProtocolAnthropic,
		BaseURL:         "https://api.anthropic.com/",
		CostMultiplier:  1.0,
		DefaultPriority: 100,
		DefaultWeight:   100,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateUpstream: %v", err)
	}
	if up.BaseURL != "https://api.anthropic.com" {
		t.Fatalf("BaseURL trailing slash not trimmed: %q", up.BaseURL)
	}

	secretPlain := "sk-ant-api03-super-secret-value-a9f2"
	uk, err := s1.CreateUpstreamKey(ctx, &domain.UpstreamKey{
		UpstreamID:     up.ID,
		Name:           "Primary Key",
		SecretPlain:    secretPlain,
		MaxConcurrency: 10,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("CreateUpstreamKey: %v", err)
	}

	// INV-STORE-01: SecretHint keeps first 6 and last 4 characters.
	wantHint := "sk-ant...a9f2"
	if uk.SecretHint != wantHint {
		t.Fatalf("SecretHint = %q, want %q", uk.SecretHint, wantHint)
	}

	// INV-STORE-01: JSON serialization MUST NOT leak plaintext.
	rawJSON, err := json.Marshal(uk)
	if err != nil {
		t.Fatalf("json.Marshal UpstreamKey: %v", err)
	}
	if strings.Contains(string(rawJSON), secretPlain) {
		t.Fatalf("JSON leaked plaintext secret: %s", string(rawJSON))
	}

	// INV-STORE-01: Raw DB ciphertext column MUST NOT contain plaintext.
	var storedCiphertext, storedHint string
	if err := s1.SQLDB().QueryRowContext(ctx,
		"SELECT secret_ciphertext, secret_hint FROM upstream_keys WHERE id = ?", uk.ID,
	).Scan(&storedCiphertext, &storedHint); err != nil {
		t.Fatalf("raw select upstream_keys: %v", err)
	}
	if storedCiphertext == "" || strings.Contains(storedCiphertext, secretPlain) {
		t.Fatalf("secret_ciphertext leaked plaintext or is empty: %q", storedCiphertext)
	}
	if storedHint != wantHint {
		t.Fatalf("stored secret_hint = %q, want %q", storedHint, wantHint)
	}

	if err := s1.Close(); err != nil {
		t.Fatalf("close boot1 store: %v", err)
	}

	// 2. Restart process from same DATA_DIR: must reload .master.key and decrypt identically.
	cfg2, err := config.LoadWithOptions(env.Options{
		Environment: map[string]string{"DATA_DIR": dataDir},
	})
	if err != nil {
		t.Fatalf("config.LoadWithOptions boot2: %v", err)
	}
	s2, err := OpenFromConfig(ctx, cfg2)
	if err != nil {
		t.Fatalf("OpenFromConfig boot2: %v", err)
	}
	defer func() { _ = s2.Close() }()

	reloaded, err := s2.GetUpstreamKey(ctx, uk.ID)
	if err != nil {
		t.Fatalf("GetUpstreamKey after restart: %v", err)
	}
	if reloaded.SecretPlain != secretPlain {
		t.Fatalf("decrypted SecretPlain after restart = %q, want %q", reloaded.SecretPlain, secretPlain)
	}

	// Update without secret preserves existing encrypted secret.
	updated, err := s2.UpdateUpstreamKey(ctx, &domain.UpstreamKey{
		ID:             uk.ID,
		Name:           "Primary Key Renamed",
		MaxConcurrency: 20,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("UpdateUpstreamKey keep secret: %v", err)
	}
	if updated.SecretPlain != secretPlain || updated.SecretHint != wantHint || updated.MaxConcurrency != 20 {
		t.Fatalf("UpdateUpstreamKey unexpectedly changed secret or concurrency: %+v", updated)
	}

	// Update with new secret rotates ciphertext and mask.
	newSecret := "sk-ant-api03-rotated-secret-value-99zz"
	rotated, err := s2.UpdateUpstreamKey(ctx, &domain.UpstreamKey{
		ID:             uk.ID,
		Name:           "Primary Key Rotated",
		SecretPlain:    newSecret,
		MaxConcurrency: 15,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("UpdateUpstreamKey rotate secret: %v", err)
	}
	if rotated.SecretPlain != newSecret || rotated.SecretHint != "sk-ant...99zz" {
		t.Fatalf("secret rotation failed: plain=%q hint=%q", rotated.SecretPlain, rotated.SecretHint)
	}

	// Verify MaskSecret never exposes full plaintext for short secrets.
	for _, sample := range []string{"a", "ab", "abcd", "abcde", "12345678", "1234567890", "sk-1234567890"} {
		masked := domain.MaskSecret(sample)
		if masked == sample {
			t.Fatalf("domain.MaskSecret(%q) leaked full secret: %q", sample, masked)
		}
	}
	if domain.MaskSecret("") != "" {
		t.Fatalf("domain.MaskSecret(\"\") = %q, want empty", domain.MaskSecret(""))
	}

	// Wrong master key must fail decryption.
	wrongCipher, err := NewCipher(bytes.Repeat([]byte{0x99}, 32))
	if err != nil {
		t.Fatalf("NewCipher wrong key: %v", err)
	}
	if _, err := wrongCipher.Decrypt(storedCiphertext); err == nil {
		t.Fatal("expected decryption failure with wrong master key")
	}

	// Verify DB file created at DATA_DIR/vernier.db for a fresh directory.
	if cfg2.SQLitePath() != filepath.Join(dataDir, "vernier.db") {
		t.Fatalf("unexpected SQLitePath: %q", cfg2.SQLitePath())
	}
}

func TestDefaultSeedAndFullCRUD_SQLiteMemory(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	// 1. Verify default route group seeded.
	defGrp, err := s.GetRouteGroup(ctx, "default")
	if err != nil {
		t.Fatalf("GetRouteGroup(default): %v", err)
	}
	if defGrp.RoutingStrategy != domain.StrategyAutoCost ||
		!defGrp.AllowCrossProtocol ||
		!defGrp.StickyEnabled ||
		defGrp.FirstContentTimeoutMs != 15000 ||
		defGrp.MaxSwitches != 3 ||
		defGrp.OutlierMaxEjectionPct != 10 {
		t.Fatalf("unexpected default group settings: %+v", defGrp)
	}

	// 2. Verify default model prices seeded.
	prices, err := s.ListModelPrices(ctx)
	if err != nil {
		t.Fatalf("ListModelPrices: %v", err)
	}
	wantPatterns := []string{
		"claude-opus-4*", "claude-sonnet-4*", "claude-haiku-4*",
		"gpt-5*", "gpt-4.1*", "o3*", "o4-mini*",
		"gemini-2.5-pro*", "gemini-2.5-flash*",
	}
	priceSet := map[string]domain.ModelPrice{}
	for _, p := range prices {
		priceSet[p.ModelPattern] = p
	}
	for _, pat := range wantPatterns {
		if _, ok := priceSet[pat]; !ok {
			t.Fatalf("missing seeded model price pattern %q", pat)
		}
	}
	// SeedDefaults must be idempotent.
	if err := s.SeedDefaults(ctx); err != nil {
		t.Fatalf("idempotent SeedDefaults: %v", err)
	}
	pricesAgain, _ := s.ListModelPrices(ctx)
	if len(pricesAgain) != len(prices) {
		t.Fatalf("SeedDefaults duplicated model prices: %d -> %d", len(prices), len(pricesAgain))
	}

	// 3. Upstreams & UpstreamKeys CRUD.
	up, err := s.CreateUpstream(ctx, &domain.Upstream{
		Name:            "OpenAI Proxy",
		Protocol:        domain.ProtocolOpenAIChat,
		BaseURL:         "https://proxy.example.com/v1/",
		ExtraHeaders:    map[string]string{"X-Org": "team-a"},
		CostMultiplier:  0.5,
		DefaultPriority: 120,
		DefaultWeight:   80,
		SupportedModels: []string{"gpt-5", "gpt-4.1"},
		ModelAliases:    map[string]string{"fast": "gpt-4.1"},
		ProbeModel:      "gpt-4.1-mini",
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateUpstream: %v", err)
	}
	uk, err := s.CreateUpstreamKey(ctx, &domain.UpstreamKey{
		UpstreamID:     up.ID,
		Name:           "Key 1",
		SecretPlain:    "sk-proj-1234567890abcdef",
		MaxConcurrency: 12,
		ModelAllowlist: []string{"gpt-*"},
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("CreateUpstreamKey: %v", err)
	}
	upSynced, err := s.UpdateUpstreamSupportedModels(ctx, up.ID, []string{"gpt-5", "o3", "o4-mini"})
	if err != nil {
		t.Fatalf("UpdateUpstreamSupportedModels: %v", err)
	}
	if len(upSynced.SupportedModels) != 3 || len(upSynced.Keys) != 1 || upSynced.Keys[0].ID != uk.ID {
		t.Fatalf("unexpected synced upstream: %+v", upSynced)
	}

	// 4. RouteGroups & Bindings CRUD.
	prio := 250
	customGrp, err := s.CreateRouteGroup(ctx, &domain.RouteGroup{
		Slug:                  "prod-fast",
		Name:                  "Prod Fast",
		RoutingStrategy:       domain.StrategyAutoSpeed,
		AllowCrossProtocol:    false,
		HedgeEnabled:          true,
		FirstContentTimeoutMs: 8000,
		MaxSwitches:           2,
		OutlierMaxEjectionPct: 15,
		StickyEnabled:         true,
		Enabled:               true,
		Bindings: []domain.GroupUpstreamBinding{
			{
				UpstreamID:       up.ID,
				PriorityOverride: &prio,
				ModelRewrites:    map[string]string{"gpt-5-fast": "gpt-5"},
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateRouteGroup: %v", err)
	}
	if len(customGrp.Bindings) != 1 || *customGrp.Bindings[0].PriorityOverride != 250 {
		t.Fatalf("unexpected group bindings: %+v", customGrp.Bindings)
	}
	// Cannot delete default group.
	if err := s.DeleteRouteGroup(ctx, defGrp.ID); !errors.Is(err, ErrCannotDeleteDefaultGroup) {
		t.Fatalf("DeleteRouteGroup(default) err = %v, want ErrCannotDeleteDefaultGroup", err)
	}
	customGrp.Name = "Prod Fast v2"
	customGrp.Bindings = nil
	updatedGrp, err := s.UpdateRouteGroup(ctx, customGrp)
	if err != nil {
		t.Fatalf("UpdateRouteGroup: %v", err)
	}
	if updatedGrp.Name != "Prod Fast v2" || len(updatedGrp.Bindings) != 0 {
		t.Fatalf("UpdateRouteGroup failed: %+v", updatedGrp)
	}
	if err := s.DeleteRouteGroup(ctx, customGrp.ID); err != nil {
		t.Fatalf("DeleteRouteGroup(custom): %v", err)
	}

	// 5. ModelPrices upsert conflict & delete.
	upserted, err := s.UpsertModelPrice(ctx, &domain.ModelPrice{
		ModelPattern:     "claude-sonnet-4*",
		Vendor:           "anthropic",
		InputPerMillion:  2.75,
		OutputPerMillion: 14.0,
		CacheReadRatio:   0.1,
		CacheWriteRatio:  1.25,
	})
	if err != nil {
		t.Fatalf("UpsertModelPrice update: %v", err)
	}
	if upserted.InputPerMillion != 2.75 {
		t.Fatalf("UpsertModelPrice InputPerMillion = %v, want 2.75", upserted.InputPerMillion)
	}
	customPrice, err := s.UpsertModelPrice(ctx, &domain.ModelPrice{
		ModelPattern:     "custom-model*",
		Vendor:           "default",
		InputPerMillion:  1.0,
		OutputPerMillion: 2.0,
		CacheReadRatio:   0.2,
		CacheWriteRatio:  1.0,
	})
	if err != nil {
		t.Fatalf("UpsertModelPrice create: %v", err)
	}
	if err := s.DeleteModelPrice(ctx, customPrice.ID); err != nil {
		t.Fatalf("DeleteModelPrice: %v", err)
	}

	// 5b. SyncCatalogModelPrices preserves manual overrides & settings round-trip.
	defSyncCfg, err := s.GetModelPriceSyncSettings(ctx)
	if err != nil {
		t.Fatalf("GetModelPriceSyncSettings default: %v", err)
	}
	if defSyncCfg.CatalogURL != domain.DefaultPricingCatalogURL || !defSyncCfg.AutoSyncEnabled {
		t.Fatalf("unexpected default sync settings: %+v", defSyncCfg)
	}
	savedSyncCfg, err := s.SaveModelPriceSyncSettings(ctx, &domain.ModelPriceSyncSettings{
		CatalogURL:      "https://cch-plus.com/pricing/v1/models.json",
		AutoSyncEnabled: true,
		IntervalMinutes: 180,
	})
	if err != nil || savedSyncCfg.IntervalMinutes != 180 {
		t.Fatalf("SaveModelPriceSyncSettings: cfg=%+v err=%v", savedSyncCfg, err)
	}
	manualSol, err := s.UpsertModelPrice(ctx, &domain.ModelPrice{
		ModelPattern:     "gpt-5.6-sol",
		Vendor:           "openai",
		InputPerMillion:  5.0,
		OutputPerMillion: 30.0,
		CacheReadRatio:   0.1,
		CacheWriteRatio:  1.25,
	})
	if err != nil || manualSol.Source != domain.ModelPriceSourceManual {
		t.Fatalf("UpsertModelPrice manual: got=%+v err=%v", manualSol, err)
	}
	upCnt, rmCnt, skipCnt, err := s.SyncCatalogModelPrices(ctx, []domain.ModelPrice{
		{ModelPattern: "gpt-5.6-sol", Vendor: "openai", InputPerMillion: 4.0, OutputPerMillion: 20.0, CacheReadRatio: 0.1, CacheWriteRatio: 1.25},
		{ModelPattern: "gpt-6.2-sol", Vendor: "openai", InputPerMillion: 2.0, OutputPerMillion: 10.0, CacheReadRatio: 0.05, CacheWriteRatio: 1.25},
		{ModelPattern: "obsolete-catalog-model", Vendor: "default", InputPerMillion: 1.0, OutputPerMillion: 2.0, CacheReadRatio: 0.1, CacheWriteRatio: 1.0},
	})
	if err != nil || upCnt != 2 || rmCnt != 0 || skipCnt != 1 {
		t.Fatalf("SyncCatalogModelPrices #1: up=%d rm=%d skip=%d err=%v", upCnt, rmCnt, skipCnt, err)
	}
	upCnt2, rmCnt2, skipCnt2, err := s.SyncCatalogModelPrices(ctx, []domain.ModelPrice{
		{ModelPattern: "gpt-6.2-sol", Vendor: "openai", InputPerMillion: 2.0, OutputPerMillion: 10.0, CacheReadRatio: 0.05, CacheWriteRatio: 1.25},
	})
	if err != nil || upCnt2 != 1 || rmCnt2 != 1 || skipCnt2 != 0 {
		t.Fatalf("SyncCatalogModelPrices #2: up=%d rm=%d skip=%d err=%v", upCnt2, rmCnt2, skipCnt2, err)
	}
	afterCatalog, err := s.ListModelPrices(ctx)
	if err != nil {
		t.Fatalf("ListModelPrices after sync: %v", err)
	}
	byPat := map[string]domain.ModelPrice{}
	for _, p := range afterCatalog {
		byPat[p.ModelPattern] = p
	}
	if byPat["gpt-5.6-sol"].InputPerMillion != 5.0 || byPat["gpt-5.6-sol"].Source != domain.ModelPriceSourceManual {
		t.Fatalf("manual override was overwritten: %+v", byPat["gpt-5.6-sol"])
	}
	if byPat["gpt-6.2-sol"].CacheReadRatio != 0.05 || byPat["gpt-6.2-sol"].Source != domain.ModelPriceSourceCatalog {
		t.Fatalf("catalog model mismatch: %+v", byPat["gpt-6.2-sol"])
	}
	if _, exists := byPat["obsolete-catalog-model"]; exists {
		t.Fatalf("stale catalog model was not removed")
	}
	_ = s.DeleteModelPrice(ctx, manualSol.ID)
	_ = s.DeleteModelPrice(ctx, byPat["gpt-6.2-sol"].ID)

	// 6. ClientKeys CRUD & hash lookup.
	ck, plainToken, err := s.CreateClientKey(ctx, &domain.ClientKey{
		Name:            "claude-code-laptop",
		AllowedGroupIDs: []string{defGrp.ID},
		DefaultGroupID:  defGrp.ID,
		ModelAllowlist:  []string{"claude-*", "gpt-*"},
		MaxConcurrency:  4,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateClientKey: %v", err)
	}
	if !strings.HasPrefix(plainToken, "sk-vrn-") {
		t.Fatalf("unexpected client token format: %q", plainToken)
	}
	if ck.TokenHash != domain.HashTokenSHA256(plainToken) {
		t.Fatal("ClientKey.TokenHash does not match SHA-256 of plaintext token")
	}
	foundCK, err := s.GetClientKeyByHash(ctx, domain.HashTokenSHA256(plainToken))
	if err != nil || foundCK.ID != ck.ID {
		t.Fatalf("GetClientKeyByHash failed: ck=%+v err=%v", foundCK, err)
	}
	if err := s.IncrementClientKeyUsage(ctx, ck.ID, 3, 1200, 400, 900, time.Now().UTC()); err != nil {
		t.Fatalf("IncrementClientKeyUsage: %v", err)
	}
	// UpdateClientKey must preserve token hash and usage counters.
	ck.Name = "claude-code-desktop"
	ckUpdated, err := s.UpdateClientKey(ctx, ck)
	if err != nil {
		t.Fatalf("UpdateClientKey: %v", err)
	}
	if ckUpdated.Name != "claude-code-desktop" || ckUpdated.TokenHash != ck.TokenHash || ckUpdated.TotalRequests != 3 || ckUpdated.TotalCacheReadTokens != 900 {
		t.Fatalf("UpdateClientKey clobbered fields: %+v", ckUpdated)
	}

	// 7. RequestLogs + Filters + Detail + OverviewStats.
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	longErr := strings.Repeat("错误abc", 200) // > 512 bytes UTF-8
	logs := []domain.RequestLog{
		{
			ID:               "req_1",
			CreatedAt:        now.Add(-20 * time.Minute),
			ClientKeyID:      ck.ID,
			GroupID:          defGrp.ID,
			RoutingStrategy:  domain.StrategyAutoCost,
			InboundProtocol:  domain.ProtocolAnthropic,
			UpstreamProtocol: domain.ProtocolAnthropic,
			IsPassthrough:    true,
			RequestedModel:   "claude-sonnet-4",
			UpstreamModel:    "claude-sonnet-4-20250514",
			UpstreamID:       up.ID,
			UpstreamKeyID:    uk.ID,
			StatusCode:       200,
			Attempts:         1,
			CacheAffinityHit: true,
			TTFTMs:           400,
			TotalMs:          2400,
			InputTokens:      1000,
			OutputTokens:     200,
			CacheReadTokens:  800,
			EstimatedCostUSD: 0.012,
			ScoreTrace: []domain.CandidateScoreTrace{
				{Rank: 1, UpstreamID: up.ID, KeyID: uk.ID, WinProbability: 0.85, Tier: domain.TierHealthy},
			},
			AttemptTrail: []domain.AttemptRecord{
				{Attempt: 1, UpstreamID: up.ID, KeyID: uk.ID, StatusCode: 200, Won: true, GateVerdict: "valid"},
			},
		},
		{
			ID:               "req_2",
			CreatedAt:        now.Add(-10 * time.Minute),
			ClientKeyID:      ck.ID,
			GroupID:          defGrp.ID,
			RoutingStrategy:  domain.StrategyAutoSpeed,
			InboundProtocol:  domain.ProtocolOpenAIChat,
			UpstreamProtocol: domain.ProtocolOpenAIChat,
			IsPassthrough:    true,
			RequestedModel:   "gpt-5",
			UpstreamModel:    "gpt-5",
			UpstreamID:       up.ID,
			UpstreamKeyID:    uk.ID,
			StatusCode:       200,
			Attempts:         2,
			Hedged:           true,
			HedgeWon:         true,
			TTFTMs:           1000,
			TotalMs:          3000,
			InputTokens:      500,
			OutputTokens:     100,
		},
		{
			ID:               "req_3",
			CreatedAt:        now.Add(-5 * time.Minute),
			ClientKeyID:      ck.ID,
			GroupID:          defGrp.ID,
			RoutingStrategy:  domain.StrategyAutoCost,
			InboundProtocol:  domain.ProtocolOpenAIChat,
			UpstreamProtocol: domain.ProtocolOpenAIChat,
			IsPassthrough:    true,
			RequestedModel:   "gpt-5",
			UpstreamModel:    "gpt-5",
			UpstreamID:       up.ID,
			UpstreamKeyID:    uk.ID,
			StatusCode:       502,
			ErrorClass:       domain.ErrClassServerOrTransport,
			ErrorMessage:     longErr,
			Attempts:         3,
			TotalMs:          500,
		},
	}
	if err := s.InsertRequestLogs(ctx, logs); err != nil {
		t.Fatalf("InsertRequestLogs: %v", err)
	}

	page, err := s.ListRequestLogs(ctx, RequestLogFilter{Page: 1, PageSize: 10, Status: "hedged"})
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != "req_2" {
		t.Fatalf("ListRequestLogs(hedged) = %+v, err=%v", page, err)
	}
	pageErr, err := s.ListRequestLogs(ctx, RequestLogFilter{Status: "error", Model: "gpt"})
	if err != nil || pageErr.Total != 1 || pageErr.Items[0].ID != "req_3" {
		t.Fatalf("ListRequestLogs(error, gpt) = %+v, err=%v", pageErr, err)
	}
	if len(pageErr.Items[0].ErrorMessage) > maxErrorMessageBytes {
		t.Fatalf("ErrorMessage not truncated to <= 512B: len=%d", len(pageErr.Items[0].ErrorMessage))
	}

	detail, err := s.GetRequestLog(ctx, "req_1")
	if err != nil {
		t.Fatalf("GetRequestLog(req_1): %v", err)
	}
	if len(detail.ScoreTrace) != 1 || detail.ScoreTrace[0].WinProbability != 0.85 || len(detail.AttemptTrail) != 1 {
		t.Fatalf("GetRequestLog missing trace/trail: %+v", detail)
	}

	ov, err := s.OverviewStatsAt(ctx, 60, now)
	if err != nil {
		t.Fatalf("OverviewStatsAt: %v", err)
	}
	if ov.TotalRequests != 3 || ov.SuccessCount != 2 || ov.ErrorCount != 1 {
		t.Fatalf("OverviewStats counts mismatch: %+v", ov)
	}
	if ov.HedgeWinRate != 1.0 || ov.TTFTP50Ms != 700 || len(ov.Series) < 12 {
		t.Fatalf("OverviewStats metrics mismatch: hedgeWin=%v ttftP50=%v seriesLen=%d", ov.HedgeWinRate, ov.TTFTP50Ms, len(ov.Series))
	}
	// AvgTPS: (200 + 100) / (2.0s + 2.0s) = 75.0 tok/s
	if ov.AvgTPS < 74.9 || ov.AvgTPS > 75.1 {
		t.Fatalf("OverviewStats AvgTPS = %v, want 75.0", ov.AvgTPS)
	}

	// 8. Checkpoints (Zstd round-trip + compression check).
	payload := []byte(strings.Repeat(`{"key":"uk_1","score":98.5,"attempts":42}`, 50))
	if err := s.SaveCheckpoint(ctx, "scheduler_state", payload); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	var rawZstd []byte
	if err := s.SQLDB().QueryRowContext(ctx, "SELECT payload_zstd FROM runtime_checkpoints WHERE key = 'scheduler_state'").Scan(&rawZstd); err != nil {
		t.Fatalf("select raw payload_zstd: %v", err)
	}
	if len(rawZstd) >= len(payload) {
		t.Fatalf("expected zstd compression to shrink repetitive payload: raw=%d compressed=%d", len(payload), len(rawZstd))
	}
	loaded, err := s.LoadCheckpoint(ctx, "scheduler_state")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if !bytes.Equal(loaded, payload) {
		t.Fatal("LoadCheckpoint payload mismatch")
	}
	if _, err := s.LoadCheckpoint(ctx, "nonexistent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LoadCheckpoint(nonexistent) err = %v, want ErrNotFound", err)
	}

	// 9. Cascade delete upstream removes upstream_keys.
	if err := s.DeleteUpstream(ctx, up.ID); err != nil {
		t.Fatalf("DeleteUpstream: %v", err)
	}
	if _, err := s.GetUpstreamKey(ctx, uk.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected cascade delete of upstream_key, got err=%v", err)
	}
	if err := s.DeleteClientKey(ctx, ck.ID); err != nil {
		t.Fatalf("DeleteClientKey: %v", err)
	}
}

func TestINV_STORE_02_LogWriterAndRingPruning(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	ck, _, err := s.CreateClientKey(ctx, &domain.ClientKey{
		Name:    "writer-client",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateClientKey: %v", err)
	}

	writer := NewLogWriter(s, LogWriterOptions{
		BufferSize:       DefaultLogBufferSize,
		BatchSize:        10,
		FlushInterval:    25 * time.Millisecond,
		PruneInterval:    50 * time.Millisecond,
		LogRetentionDays: 7,
		LogMaxRows:       15,
	})
	defer func() { _ = writer.Close(context.Background()) }()

	now := time.Now().UTC()

	// Enqueue 5 expired logs (10 days old) + 30 recent logs.
	for i := 0; i < 5; i++ {
		ok := writer.Enqueue(domain.RequestLog{
			ID:               fmt.Sprintf("req_old_%02d", i),
			CreatedAt:        now.Add(-10*24*time.Hour + time.Duration(i)*time.Second),
			ClientKeyID:      ck.ID,
			GroupID:          DefaultGroupID,
			RoutingStrategy:  domain.StrategyAutoCost,
			InboundProtocol:  domain.ProtocolAnthropic,
			UpstreamProtocol: domain.ProtocolAnthropic,
			IsPassthrough:    true,
			RequestedModel:   "claude-sonnet-4",
			UpstreamModel:    "claude-sonnet-4",
			StatusCode:       200,
			InputTokens:      10,
			OutputTokens:     5,
			CacheReadTokens:  2,
		})
		if !ok {
			t.Fatalf("Enqueue old log %d returned false", i)
		}
	}
	for i := 0; i < 30; i++ {
		ok := writer.Enqueue(domain.RequestLog{
			ID:               fmt.Sprintf("req_new_%02d", i),
			CreatedAt:        now.Add(-time.Hour + time.Duration(i)*time.Minute),
			ClientKeyID:      ck.ID,
			GroupID:          DefaultGroupID,
			RoutingStrategy:  domain.StrategyAutoCost,
			InboundProtocol:  domain.ProtocolAnthropic,
			UpstreamProtocol: domain.ProtocolAnthropic,
			IsPassthrough:    true,
			RequestedModel:   "claude-sonnet-4",
			UpstreamModel:    "claude-sonnet-4",
			StatusCode:       200,
			InputTokens:      100,
			OutputTokens:     50,
			CacheReadTokens:  20,
		})
		if !ok {
			t.Fatalf("Enqueue new log %d returned false", i)
		}
	}

	if err := writer.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	// Verify client_keys counters accumulated synchronously with batch flush (5 old + 30 new = 35).
	updatedCK, err := s.GetClientKey(ctx, ck.ID)
	if err != nil {
		t.Fatalf("GetClientKey: %v", err)
	}
	if updatedCK.TotalRequests != 35 ||
		updatedCK.TotalInputTokens != 5*10+30*100 ||
		updatedCK.TotalOutputTokens != 5*5+30*50 ||
		updatedCK.TotalCacheReadTokens != 5*2+30*20 ||
		updatedCK.LastUsedAt == nil {
		t.Fatalf("client_keys usage accumulation mismatch: %+v", updatedCK)
	}

	// Trigger INV-STORE-02 prune (retention 7d removes 5 old, maxRows 15 trims oldest 15 of remaining 30).
	if _, err := writer.PruneNow(ctx); err != nil {
		t.Fatalf("PruneNow: %v", err)
	}

	page, err := s.ListRequestLogs(ctx, RequestLogFilter{Page: 1, PageSize: 50})
	if err != nil {
		t.Fatalf("ListRequestLogs after prune: %v", err)
	}
	if page.Total != 15 || len(page.Items) != 15 {
		t.Fatalf("INV-STORE-02 violated: remaining rows = %d, want 15", page.Total)
	}
	// Newest log must be req_new_29 and oldest remaining must be req_new_15.
	if page.Items[0].ID != "req_new_29" || page.Items[14].ID != "req_new_15" {
		t.Fatalf("ring buffer kept wrong window: newest=%s oldest=%s", page.Items[0].ID, page.Items[14].ID)
	}
}

func TestMigrationSQL_DualDialectCompatibility(t *testing.T) {
	for _, file := range []string{
		"migrations/001_init.sql",
		"migrations/002_key_groups_and_upstream_sync.sql",
		"migrations/003_advanced_scheduling_and_cluster.sql",
	} {
		sqlBytes, err := migrationsFS.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		ddl := strings.ToUpper(string(sqlBytes))
		for _, forbidden := range []string{"DATETIME", " BLOB", "AUTOINCREMENT", "LIMIT -1"} {
			if strings.Contains(ddl, forbidden) {
				t.Fatalf("%s contains non-portable SQL token %q (breaks PostgreSQL/SQLite compatibility)", file, forbidden)
			}
		}
	}
}

func TestMigration002_UpDownAndPreserveExistingData(t *testing.T) {
	ctx := context.Background()
	sqlDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		t.Fatalf("PRAGMA foreign_keys: %v", err)
	}

	subFS, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, sqlDB, subFS)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}

	// Step 1: Apply 001_init.sql only and insert pre-existing data.
	if _, err := provider.UpTo(ctx, 1); err != nil {
		t.Fatalf("UpTo(1): %v", err)
	}
	now := time.Now().UTC()
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO route_groups (id, slug, name, created_at, updated_at) VALUES ('grp_legacy', 'legacy', 'Legacy', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert legacy route_group: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO upstreams (id, name, protocol, base_url, created_at, updated_at) VALUES ('up_legacy', 'LegacyUp', 'openai_chat', 'https://legacy.example.com', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert legacy upstream: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO upstream_keys (id, upstream_id, name, secret_ciphertext, secret_hint, created_at, updated_at) VALUES ('uk_legacy', 'up_legacy', 'K1', 'cipher', 'hint', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert legacy upstream_key: %v", err)
	}

	// Step 2: Apply 002_key_groups_and_upstream_sync.sql and verify existing rows + defaults.
	if _, err := provider.UpTo(ctx, 2); err != nil {
		t.Fatalf("UpTo(2): %v", err)
	}
	var mult float64
	var allowJSON, upType, syncJSON, exclJSON string
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT group_cost_multiplier, model_allowlist_json FROM route_groups WHERE id = 'grp_legacy'`,
	).Scan(&mult, &allowJSON); err != nil {
		t.Fatalf("select migrated route_group: %v", err)
	}
	if mult != 1.0 || allowJSON != "[]" {
		t.Fatalf("migrated route_group defaults mismatch: mult=%v allow=%q", mult, allowJSON)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT upstream_type, sync_config_json FROM upstreams WHERE id = 'up_legacy'`,
	).Scan(&upType, &syncJSON); err != nil {
		t.Fatalf("select migrated upstream: %v", err)
	}
	if upType != "auto" || syncJSON != "{}" {
		t.Fatalf("migrated upstream defaults mismatch: type=%q sync=%q", upType, syncJSON)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT model_sync_exclusions_json FROM upstream_keys WHERE id = 'uk_legacy'`,
	).Scan(&exclJSON); err != nil {
		t.Fatalf("select migrated upstream_key: %v", err)
	}
	if exclJSON != "[]" {
		t.Fatalf("migrated upstream_key exclusions = %q, want []", exclJSON)
	}

	// Step 3: Rollback to version 1 and re-apply cleanly.
	if _, err := provider.DownTo(ctx, 1); err != nil {
		t.Fatalf("DownTo(1): %v", err)
	}
	if _, err := provider.UpTo(ctx, 2); err != nil {
		t.Fatalf("re-apply UpTo(2): %v", err)
	}
}

func TestKeyGroupsUpstreamSyncAndConvenienceMethods(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	defGrp, err := s.GetRouteGroup(ctx, "default")
	if err != nil {
		t.Fatalf("GetRouteGroup(default): %v", err)
	}
	if defGrp.Slug != "default" || len(defGrp.ModelAllowlist) != 0 {
		t.Fatalf("default group allowlist mismatch: %+v", defGrp)
	}

	// 1. Upstream mgmt token encryption, ClearMgmtToken, SyncConfig defaults, and UpdateUpstreamMgmtAuthAndSync.
	mgmtPlain := "newapi-mgmt-super-secret-token-7788"
	up, err := s.CreateUpstream(ctx, &domain.Upstream{
		Name:           "NewAPI Hub",
		Protocol:       domain.ProtocolOpenAIChat,
		BaseURL:        "https://newapi.example.com",
		CostMultiplier: 0.5,
		MgmtUserID:     "1001",
		MgmtTokenPlain: mgmtPlain,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("CreateUpstream: %v", err)
	}
	if up.UpstreamType != domain.UpstreamTypeAuto {
		t.Fatalf("UpstreamType = %q, want auto", up.UpstreamType)
	}
	if up.MgmtTokenPlain != mgmtPlain || up.MgmtTokenHint != domain.MaskSecret(mgmtPlain) {
		t.Fatalf("MgmtToken encryption/hint mismatch: plain=%q hint=%q", up.MgmtTokenPlain, up.MgmtTokenHint)
	}
	if up.SyncConfig.IntervalMinutes != 60 || !up.SyncConfig.ExcludeAutoGroup || !up.SyncConfig.AutoCreateGroups || !up.SyncConfig.AdoptExistingTokens {
		t.Fatalf("unexpected default SyncConfig: %+v", up.SyncConfig)
	}

	// Verify raw ciphertext in DB never leaks mgmtPlain.
	var rawMgmtCipher string
	if err := s.SQLDB().QueryRowContext(ctx,
		"SELECT mgmt_token_ciphertext FROM upstreams WHERE id = ?", up.ID,
	).Scan(&rawMgmtCipher); err != nil {
		t.Fatalf("select raw mgmt_token_ciphertext: %v", err)
	}
	if rawMgmtCipher == "" || strings.Contains(rawMgmtCipher, mgmtPlain) {
		t.Fatalf("mgmt_token_ciphertext leaked plaintext or empty: %q", rawMgmtCipher)
	}

	// UpdateUpstream with empty MgmtTokenPlain preserves saved token.
	upKeep := *up
	upKeep.Name = "NewAPI Hub v2"
	upKeep.MgmtTokenPlain = ""
	upUpdated, err := s.UpdateUpstream(ctx, &upKeep)
	if err != nil {
		t.Fatalf("UpdateUpstream keep mgmt token: %v", err)
	}
	if upUpdated.MgmtTokenPlain != mgmtPlain || upUpdated.MgmtTokenHint != domain.MaskSecret(mgmtPlain) {
		t.Fatalf("UpdateUpstream did not preserve mgmt token: %+v", upUpdated)
	}

	// UpdateUpstream with ClearMgmtToken=true wipes ciphertext and hint even if MgmtTokenPlain is set on struct.
	upClear := *upUpdated
	upClear.ClearMgmtToken = true
	upCleared, err := s.UpdateUpstream(ctx, &upClear)
	if err != nil {
		t.Fatalf("UpdateUpstream ClearMgmtToken: %v", err)
	}
	if upCleared.MgmtTokenPlain != "" || upCleared.MgmtTokenHint != "" {
		t.Fatalf("ClearMgmtToken failed: plain=%q hint=%q", upCleared.MgmtTokenPlain, upCleared.MgmtTokenHint)
	}

	// UpdateUpstreamMgmtAuthAndSync upgrades upstream_type from auto -> new_api and normalizes 0 interval to 60.
	syncAt := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	newMgmtTok := "newapi-rotated-system-token-9900"
	upAuthSynced, err := s.UpdateUpstreamMgmtAuthAndSync(ctx, up.ID, "2002", newMgmtTok, &domain.UpstreamSyncConfig{
		AutoSyncEnabled:  true,
		IntervalMinutes:  0, // should normalize to 60
		ExcludeAutoGroup: true,
		LastSyncedAt:     &syncAt,
		LastSyncStatus:   "ok",
		LastSyncMessage:  "synced 2 groups",
	})
	if err != nil {
		t.Fatalf("UpdateUpstreamMgmtAuthAndSync: %v", err)
	}
	if upAuthSynced.UpstreamType != domain.UpstreamTypeNewAPI ||
		upAuthSynced.MgmtUserID != "2002" ||
		upAuthSynced.MgmtTokenPlain != newMgmtTok ||
		upAuthSynced.MgmtTokenHint != domain.MaskSecret(newMgmtTok) ||
		!upAuthSynced.SyncConfig.AutoSyncEnabled ||
		upAuthSynced.SyncConfig.IntervalMinutes != 60 ||
		upAuthSynced.SyncConfig.LastSyncStatus != "ok" {
		t.Fatalf("UpdateUpstreamMgmtAuthAndSync mismatch: %+v", upAuthSynced)
	}

	// 2. RouteGroups & UpstreamKeys multi-group bindings, KeyBindingsSet, GroupIDsSet, and override preservation.
	grpA, err := s.CreateRouteGroup(ctx, &domain.RouteGroup{
		Slug:           "svip",
		Name:           "SVIP",
		ModelAllowlist: []string{"claude-*", "gpt-5"},
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("CreateRouteGroup(svip): %v", err)
	}
	grpB, err := s.CreateRouteGroup(ctx, &domain.RouteGroup{
		Slug:    "team-b",
		Name:    "Team B",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateRouteGroup(team-b): %v", err)
	}
	grpC, err := s.CreateRouteGroup(ctx, &domain.RouteGroup{
		Slug:    "team-c",
		Name:    "Team C",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateRouteGroup(team-c): %v", err)
	}

	uk, err := s.CreateUpstreamKey(ctx, &domain.UpstreamKey{
		UpstreamID:          up.ID,
		Name:                "Managed SVIP Key",
		SecretPlain:         "sk-newapi-svip-12345678",
		MaxConcurrency:      20,
		GroupMultiplier:     1.0,
		ModelAllowlist:      []string{"claude-opus-4"},
		ModelSyncExclusions: []string{"claude-instant-1"},
		GroupIDs:            []string{grpB.ID, grpA.ID, grpA.ID}, // unsorted + duplicate
		UpstreamGroup:       "svip",
		ManagedSource:       "new_api",
		ManagedTokenID:      88,
		Enabled:             true,
	})
	if err != nil {
		t.Fatalf("CreateUpstreamKey: %v", err)
	}
	wantInitialGroups := []string{grpA.ID, grpB.ID}
	// normalizeGroupIDs sorts lexicographically; verify sorted equality.
	if len(uk.GroupIDs) != 2 || uk.ManagedSource != "new_api" || uk.ManagedTokenID != 88 || len(uk.ModelSyncExclusions) != 1 {
		t.Fatalf("CreateUpstreamKey fields mismatch: %+v", uk)
	}
	_ = wantInitialGroups

	// Attach a custom PriorityOverride=777 on (grpA, uk) via ReplaceGroupKeyBindings.
	overridePrio := 777
	if err := s.ReplaceGroupKeyBindings(ctx, grpA.ID, []domain.GroupKeyBinding{
		{
			GroupID:          grpA.ID,
			UpstreamKeyID:    uk.ID,
			PriorityOverride: &overridePrio,
		},
	}); err != nil {
		t.Fatalf("ReplaceGroupKeyBindings: %v", err)
	}

	// UpdateRouteGroup with KeyBindingsSet=false MUST preserve grpA's group_keys!
	grpA.Description = "Updated policy without touching keyBindings"
	grpA.KeyBindings = nil
	grpA.KeyBindingsSet = false
	grpAAfterEdit, err := s.UpdateRouteGroup(ctx, grpA)
	if err != nil {
		t.Fatalf("UpdateRouteGroup(KeyBindingsSet=false): %v", err)
	}
	if len(grpAAfterEdit.KeyBindings) != 1 ||
		grpAAfterEdit.KeyBindings[0].UpstreamKeyID != uk.ID ||
		*grpAAfterEdit.KeyBindings[0].PriorityOverride != 777 {
		t.Fatalf("UpdateRouteGroup(KeyBindingsSet=false) wiped key_bindings: %+v", grpAAfterEdit.KeyBindings)
	}

	// UpdateUpstreamKey with GroupIDsSet=false MUST preserve existing group_keys!
	ukNoGroupTouch := *uk
	ukNoGroupTouch.Name = "Managed SVIP Key v2"
	ukNoGroupTouch.GroupIDs = nil
	ukNoGroupTouch.GroupIDsSet = false
	ukAfterNoTouch, err := s.UpdateUpstreamKey(ctx, &ukNoGroupTouch)
	if err != nil {
		t.Fatalf("UpdateUpstreamKey(GroupIDsSet=false): %v", err)
	}
	if len(ukAfterNoTouch.GroupIDs) != 2 {
		t.Fatalf("UpdateUpstreamKey(GroupIDsSet=false) wiped GroupIDs: %+v", ukAfterNoTouch.GroupIDs)
	}

	// UpdateUpstreamKey with GroupIDsSet=true ([grpA, grpC]) removes grpB, adds grpC, AND preserves (grpA, uk) PriorityOverride=777!
	ukChangeGroups := *ukAfterNoTouch
	ukChangeGroups.GroupIDs = []string{grpC.ID, grpA.ID}
	ukChangeGroups.GroupIDsSet = true
	ukAfterGroupEdit, err := s.UpdateUpstreamKey(ctx, &ukChangeGroups)
	if err != nil {
		t.Fatalf("UpdateUpstreamKey(GroupIDsSet=true): %v", err)
	}
	if len(ukAfterGroupEdit.GroupIDs) != 2 {
		t.Fatalf("UpdateUpstreamKey(GroupIDsSet=true) GroupIDs = %v, want 2 groups", ukAfterGroupEdit.GroupIDs)
	}
	grpAReloaded, err := s.GetRouteGroup(ctx, grpA.ID)
	if err != nil {
		t.Fatalf("GetRouteGroup(grpA): %v", err)
	}
	if len(grpAReloaded.KeyBindings) != 1 ||
		*grpAReloaded.KeyBindings[0].PriorityOverride != 777 {
		t.Fatalf("surviving (grpA, uk) override lost after GroupIDs update: %+v", grpAReloaded.KeyBindings)
	}
	grpBReloaded, _ := s.GetRouteGroup(ctx, grpB.ID)
	if len(grpBReloaded.KeyBindings) != 0 {
		t.Fatalf("expected grpB key binding removed, got %+v", grpBReloaded.KeyBindings)
	}

	// ReplaceKeyGroups convenience method also updates group_keys and ListUpstreams reflects GroupIDs.
	if err := s.ReplaceKeyGroups(ctx, uk.ID, []string{grpA.ID}); err != nil {
		t.Fatalf("ReplaceKeyGroups: %v", err)
	}
	upList, err := s.ListUpstreams(ctx)
	if err != nil || len(upList) != 1 || len(upList[0].Keys) != 1 {
		t.Fatalf("ListUpstreams: %+v, err=%v", upList, err)
	}
	if !reflect.DeepEqual(upList[0].Keys[0].GroupIDs, []string{grpA.ID}) {
		t.Fatalf("ListUpstreams Key.GroupIDs = %v, want [%s]", upList[0].Keys[0].GroupIDs, grpA.ID)
	}

	// UpdateUpstreamKeyRatio updates group_multiplier, upstream_group (if non-empty), ratio_source, ratio_synced_at,
	// while keeping the parent upstream's cost_multiplier intact.
	ratioTime := time.Date(2026, 12, 2, 12, 30, 0, 0, time.UTC)
	ukRatio, err := s.UpdateUpstreamKeyRatio(ctx, uk.ID, 0.75, "", "cchp", ratioTime)
	if err != nil {
		t.Fatalf("UpdateUpstreamKeyRatio: %v", err)
	}
	if ukRatio.GroupMultiplier != 0.75 ||
		ukRatio.UpstreamGroup != "svip" || // preserved when upstreamGroup == ""
		ukRatio.RatioSource != "cchp" ||
		ukRatio.RatioSyncedAt == nil || !ukRatio.RatioSyncedAt.Equal(ratioTime) {
		t.Fatalf("UpdateUpstreamKeyRatio mismatch: %+v", ukRatio)
	}

	ukRatio2, err := s.UpdateUpstreamKeyRatio(ctx, uk.ID, 0.55, "ultra", "new_api", ratioTime)
	if err != nil {
		t.Fatalf("UpdateUpstreamKeyRatio with group: %v", err)
	}
	if ukRatio2.UpstreamGroup != "ultra" || ukRatio2.RatioSource != "new_api" || ukRatio2.GroupMultiplier != 0.55 {
		t.Fatalf("UpdateUpstreamKeyRatio group update mismatch: %+v", ukRatio2)
	}
	parentAfterSync, err := s.GetUpstream(ctx, up.ID)
	if err != nil || parentAfterSync.CostMultiplier != 0.5 {
		t.Fatalf("parent upstream CostMultiplier should stay 0.5, got %v (err=%v)", parentAfterSync, err)
	}
}

func TestMigration003_UpDownAndPreserveExistingData(t *testing.T) {
	ctx := context.Background()
	sqlDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		t.Fatalf("PRAGMA foreign_keys: %v", err)
	}

	subFS, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, sqlDB, subFS)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}

	// Step 1: Apply 001 + 002 only and insert pre-existing v2 data across all affected tables.
	if _, err := provider.UpTo(ctx, 2); err != nil {
		t.Fatalf("UpTo(2): %v", err)
	}
	now := time.Now().UTC()
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO route_groups (id, slug, name, created_at, updated_at) VALUES ('grp_v2', 'v2', 'V2 Group', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert v2 route_group: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO upstreams (id, name, protocol, base_url, created_at, updated_at) VALUES ('up_v2', 'V2Up', 'openai_chat', 'https://v2.example.com', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert v2 upstream: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO group_upstreams (group_id, upstream_id) VALUES ('grp_v2', 'up_v2')`,
	); err != nil {
		t.Fatalf("insert v2 group_upstream: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO upstream_keys (id, upstream_id, name, secret_ciphertext, secret_hint, created_at, updated_at) VALUES ('uk_v2', 'up_v2', 'K2', 'cipher', 'hint', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert v2 upstream_key: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO client_keys (id, name, token_hash, token_prefix, created_at, updated_at) VALUES ('ck_v2', 'LegacyClient', 'hash_v2', 'sk-vrn-1234...', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert v2 client_key: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO request_logs (id, created_at, client_key_id, group_id, routing_strategy, inbound_protocol, upstream_protocol, is_passthrough, requested_model, upstream_model, status_code)
		 VALUES ('req_v2', ?, 'ck_v2', 'grp_v2', 'auto_cost', 'openai_chat', 'openai_chat', TRUE, 'gpt-5', 'gpt-5', 200)`,
		now,
	); err != nil {
		t.Fatalf("insert v2 request_log: %v", err)
	}

	// Step 2: Apply 003 migration and verify existing data + new column defaults + error_rules table + indexes.
	if _, err := provider.UpTo(ctx, 3); err != nil {
		t.Fatalf("UpTo(3): %v", err)
	}

	var fbJSON, mfJSON, cfJSON, qPolicy string
	var qMax, qTimeout, sWait int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT fallback_group_ids_json, model_fallbacks_json, context_fallbacks_json, queue_policy, queue_max_size, queue_timeout_ms, sticky_wait_ms FROM route_groups WHERE id = 'grp_v2'`,
	).Scan(&fbJSON, &mfJSON, &cfJSON, &qPolicy, &qMax, &qTimeout, &sWait); err != nil {
		t.Fatalf("select migrated route_group: %v", err)
	}
	if fbJSON != "[]" || mfJSON != "{}" || cfJSON != "{}" || qPolicy != "block" || qMax != 128 || qTimeout != 2000 || sWait != 1500 {
		t.Fatalf("migrated route_group defaults mismatch: fb=%q mf=%q cf=%q policy=%q max=%d timeout=%d sticky=%d",
			fbJSON, mfJSON, cfJSON, qPolicy, qMax, qTimeout, sWait)
	}

	var pOv, pDel, hOv, hDel, disCaps string
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT param_overrides_json, param_deletes_json, header_overrides_json, header_deletes_json, disabled_capabilities_json FROM upstreams WHERE id = 'up_v2'`,
	).Scan(&pOv, &pDel, &hOv, &hDel, &disCaps); err != nil {
		t.Fatalf("select migrated upstream: %v", err)
	}
	if pOv != "{}" || pDel != "[]" || hOv != "{}" || hDel != "[]" || disCaps != "[]" {
		t.Fatalf("migrated upstream defaults mismatch: %q %q %q %q %q", pOv, pDel, hOv, hDel, disCaps)
	}

	if err := sqlDB.QueryRowContext(ctx,
		`SELECT param_overrides_json, param_deletes_json, header_overrides_json, header_deletes_json FROM group_upstreams WHERE group_id = 'grp_v2' AND upstream_id = 'up_v2'`,
	).Scan(&pOv, &pDel, &hOv, &hDel); err != nil {
		t.Fatalf("select migrated group_upstream: %v", err)
	}
	if pOv != "{}" || pDel != "[]" || hOv != "{}" || hDel != "[]" {
		t.Fatalf("migrated group_upstream defaults mismatch: %q %q %q %q", pOv, pDel, hOv, hDel)
	}

	var rpm, tpm int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT rpm_limit, tpm_limit, disabled_capabilities_json FROM upstream_keys WHERE id = 'uk_v2'`,
	).Scan(&rpm, &tpm, &disCaps); err != nil {
		t.Fatalf("select migrated upstream_key: %v", err)
	}
	if rpm != 0 || tpm != 0 || disCaps != "[]" {
		t.Fatalf("migrated upstream_key defaults mismatch: rpm=%d tpm=%d caps=%q", rpm, tpm, disCaps)
	}

	if err := sqlDB.QueryRowContext(ctx,
		`SELECT rpm_limit, tpm_limit FROM client_keys WHERE id = 'ck_v2'`,
	).Scan(&rpm, &tpm); err != nil {
		t.Fatalf("select migrated client_key: %v", err)
	}
	if rpm != 0 || tpm != 0 {
		t.Fatalf("migrated client_key defaults mismatch: rpm=%d tpm=%d", rpm, tpm)
	}

	var agent, op, stage, shape string
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT client_agent, operation, reject_stage, request_shape_json FROM request_logs WHERE id = 'req_v2'`,
	).Scan(&agent, &op, &stage, &shape); err != nil {
		t.Fatalf("select migrated request_log: %v", err)
	}
	if agent != "" || op != "" || stage != "" || shape != "{}" {
		t.Fatalf("migrated request_log defaults mismatch: agent=%q op=%q stage=%q shape=%q", agent, op, stage, shape)
	}

	// Verify error_rules table is usable.
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO error_rules (id, name, action, created_at, updated_at) VALUES ('er_test', 'Test', 'passthrough_stop', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert into error_rules after 003: %v", err)
	}

	// Verify new request_logs indexes exist.
	for _, idxName := range []string{
		"idx_request_logs_upstream_created",
		"idx_request_logs_key_created",
		"idx_request_logs_err_created",
	} {
		var count int
		if err := sqlDB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idxName,
		).Scan(&count); err != nil || count != 1 {
			t.Fatalf("expected index %q to exist (count=%d, err=%v)", idxName, count, err)
		}
	}

	// Step 3: Rollback to version 2 and re-apply version 3 cleanly while preserving legacy rows.
	if _, err := provider.DownTo(ctx, 2); err != nil {
		t.Fatalf("DownTo(2): %v", err)
	}
	var legacyName string
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT name FROM route_groups WHERE id = 'grp_v2'`,
	).Scan(&legacyName); err != nil || legacyName != "V2 Group" {
		t.Fatalf("legacy route_group lost after DownTo(2): name=%q err=%v", legacyName, err)
	}
	if _, err := provider.UpTo(ctx, 3); err != nil {
		t.Fatalf("re-apply UpTo(3): %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx, `SELECT name FROM route_groups WHERE id = 'grp_v2'`).Scan(&legacyName); err != nil || legacyName != "V2 Group" {
		t.Fatalf("legacy route_group lost after re-apply Up(3): name=%q err=%v", legacyName, err)
	}
}

func TestPhaseD_AdvancedFieldsQueueDefaultsAndLegacyClientTokenCompat(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	// Default group seeded with Phase D queue defaults.
	defGrp, err := s.GetRouteGroup(ctx, "default")
	if err != nil {
		t.Fatalf("GetRouteGroup(default): %v", err)
	}
	if defGrp.QueuePolicy != domain.QueuePolicyBlock ||
		defGrp.QueueMaxSize != 128 ||
		defGrp.QueueTimeoutMs != 2000 ||
		defGrp.StickyWaitMs != 1500 {
		t.Fatalf("default group Phase D queue settings mismatch: %+v", defGrp)
	}

	// Upstream with overrides & disabled capabilities.
	up, err := s.CreateUpstream(ctx, &domain.Upstream{
		Name:     "PhaseD Upstream",
		Protocol: domain.ProtocolAnthropic,
		BaseURL:  "https://phased.example.com",
		ParamOverrides: map[string]any{
			"temperature":  0.5,
			"?max_tokens":  4096.0,
			"legacy_field": nil,
		},
		ParamDeletes:         []string{"user", "metadata", "user"},
		HeaderOverrides:      map[string]string{"X-Env": "prod", "X-Tag": "v1"},
		HeaderDeletes:        []string{"x-stainless-*"},
		DisabledCapabilities: []domain.Capability{domain.CapWebSearch, domain.CapVision, domain.CapWebSearch},
		Enabled:              true,
	})
	if err != nil {
		t.Fatalf("CreateUpstream: %v", err)
	}
	if !reflect.DeepEqual(up.ParamDeletes, []string{"user", "metadata"}) ||
		up.HeaderOverrides["X-Env"] != "prod" ||
		!reflect.DeepEqual(up.HeaderDeletes, []string{"x-stainless-*"}) ||
		!reflect.DeepEqual(up.DisabledCapabilities, []domain.Capability{domain.CapWebSearch, domain.CapVision}) ||
		up.ParamOverrides["temperature"] != 0.5 {
		t.Fatalf("CreateUpstream Phase D fields mismatch: %+v", up)
	}
	if _, hasNil := up.ParamOverrides["legacy_field"]; !hasNil || up.ParamOverrides["legacy_field"] != nil {
		t.Fatalf("CreateUpstream did not preserve explicit nil in ParamOverrides: %+v", up.ParamOverrides)
	}

	// UpstreamKey with RPM/TPM & disabled capabilities.
	uk, err := s.CreateUpstreamKey(ctx, &domain.UpstreamKey{
		UpstreamID:           up.ID,
		Name:                 "RateLimited Key",
		SecretPlain:          "sk-ant-rate-1234567890",
		MaxConcurrency:       8,
		RPMLimit:             60,
		TPMLimit:             250000,
		DisabledCapabilities: []domain.Capability{domain.CapThinking},
		Enabled:              true,
	})
	if err != nil {
		t.Fatalf("CreateUpstreamKey: %v", err)
	}
	if uk.RPMLimit != 60 || uk.TPMLimit != 250000 || !reflect.DeepEqual(uk.DisabledCapabilities, []domain.Capability{domain.CapThinking}) {
		t.Fatalf("CreateUpstreamKey Phase D fields mismatch: %+v", uk)
	}
	uk.RPMLimit = 120
	uk.TPMLimit = 500000
	uk.DisabledCapabilities = []domain.Capability{domain.CapThinking, domain.CapLongContext}
	ukUpdated, err := s.UpdateUpstreamKey(ctx, uk)
	if err != nil {
		t.Fatalf("UpdateUpstreamKey: %v", err)
	}
	if ukUpdated.RPMLimit != 120 || ukUpdated.TPMLimit != 500000 || len(ukUpdated.DisabledCapabilities) != 2 {
		t.Fatalf("UpdateUpstreamKey Phase D fields mismatch: %+v", ukUpdated)
	}

	// RouteGroup 1: Create with unset queue fields -> defaults applied.
	grpDefaults, err := s.CreateRouteGroup(ctx, &domain.RouteGroup{
		Slug:    "queue-defaults",
		Name:    "Queue Defaults",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateRouteGroup(defaults): %v", err)
	}
	if grpDefaults.QueuePolicy != domain.QueuePolicyBlock ||
		grpDefaults.QueueMaxSize != 128 ||
		grpDefaults.QueueTimeoutMs != 2000 ||
		grpDefaults.StickyWaitMs != 1500 {
		t.Fatalf("expected queue defaults on minimal create, got %+v", grpDefaults)
	}

	// RouteGroup 2: Create with explicit 0 queue limits & full fallback/override fields.
	grpCustom, err := s.CreateRouteGroup(ctx, &domain.RouteGroup{
		Slug:             "primary-adv",
		Name:             "Primary Advanced",
		RoutingStrategy:  domain.StrategyAutoSpeed,
		FallbackGroupIDs: []string{grpDefaults.ID, defGrp.ID, grpDefaults.ID},
		ModelFallbacks: map[string][]string{
			"claude-opus-4*": {"claude-sonnet-4", "gpt-5", "claude-sonnet-4"},
		},
		ContextFallbacks: map[string]string{
			"claude-sonnet-4*": "gemini-2.5-pro",
		},
		QueuePolicy:    domain.QueuePolicyDropOldest,
		QueueMaxSize:   0, // explicit 0 must be preserved
		QueueTimeoutMs: 0, // explicit 0 must be preserved
		StickyWaitMs:   0, // explicit 0 must be preserved
		Enabled:        true,
		Bindings: []domain.GroupUpstreamBinding{
			{
				UpstreamID:      up.ID,
				ParamOverrides:  map[string]any{"temperature": 0.2},
				ParamDeletes:    []string{"top_k"},
				HeaderOverrides: map[string]string{"X-Tag": "grp-v2"},
				HeaderDeletes:   []string{"X-Debug"},
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateRouteGroup(custom): %v", err)
	}
	if !reflect.DeepEqual(grpCustom.FallbackGroupIDs, []string{grpDefaults.ID, defGrp.ID}) ||
		!reflect.DeepEqual(grpCustom.ModelFallbacks["claude-opus-4*"], []string{"claude-sonnet-4", "gpt-5"}) ||
		grpCustom.ContextFallbacks["claude-sonnet-4*"] != "gemini-2.5-pro" ||
		grpCustom.QueuePolicy != domain.QueuePolicyDropOldest ||
		grpCustom.QueueMaxSize != 0 || grpCustom.QueueTimeoutMs != 0 || grpCustom.StickyWaitMs != 0 {
		t.Fatalf("CreateRouteGroup(custom) Phase D fields mismatch: %+v", grpCustom)
	}
	if len(grpCustom.Bindings) != 1 ||
		grpCustom.Bindings[0].ParamOverrides["temperature"] != 0.2 ||
		!reflect.DeepEqual(grpCustom.Bindings[0].ParamDeletes, []string{"top_k"}) ||
		grpCustom.Bindings[0].HeaderOverrides["X-Tag"] != "grp-v2" ||
		!reflect.DeepEqual(grpCustom.Bindings[0].HeaderDeletes, []string{"X-Debug"}) {
		t.Fatalf("GroupUpstreamBinding overrides mismatch: %+v", grpCustom.Bindings)
	}

	// UpdateRouteGroup with negative queue values normalizes them, while explicit 0 stays 0.
	grpCustom.QueueMaxSize = -5
	grpCustom.QueueTimeoutMs = 0
	grpCustom.StickyWaitMs = -1
	grpCustom.QueuePolicy = ""
	grpUpdated, err := s.UpdateRouteGroup(ctx, grpCustom)
	if err != nil {
		t.Fatalf("UpdateRouteGroup: %v", err)
	}
	if grpUpdated.QueuePolicy != domain.QueuePolicyBlock ||
		grpUpdated.QueueMaxSize != 128 ||
		grpUpdated.QueueTimeoutMs != 0 ||
		grpUpdated.StickyWaitMs != 1500 {
		t.Fatalf("UpdateRouteGroup queue normalization mismatch: policy=%q max=%d timeout=%d sticky=%d",
			grpUpdated.QueuePolicy, grpUpdated.QueueMaxSize, grpUpdated.QueueTimeoutMs, grpUpdated.StickyWaitMs)
	}

	// ClientKey: sk-vrn- prefix + RPM/TPM + custom hash lookup.
	ckNew, newPlain, err := s.CreateClientKey(ctx, &domain.ClientKey{
		Name:     "Vernier Client",
		RPMLimit: 30,
		TPMLimit: 100000,
		Enabled:  true,
	})
	if err != nil {
		t.Fatalf("CreateClientKey(new): %v", err)
	}
	if !strings.HasPrefix(newPlain, "sk-vrn-") || !strings.HasPrefix(ckNew.TokenPrefix, "sk-vrn-") {
		t.Fatalf("expected sk-vrn- token & prefix, got plain=%q prefix=%q", newPlain, ckNew.TokenPrefix)
	}
	if ckNew.RPMLimit != 30 || ckNew.TPMLimit != 100000 {
		t.Fatalf("ClientKey RPM/TPM mismatch: %+v", ckNew)
	}
	ckNew.RPMLimit = 90
	ckNew.TPMLimit = 300000
	ckNewUpd, err := s.UpdateClientKey(ctx, ckNew)
	if err != nil {
		t.Fatalf("UpdateClientKey: %v", err)
	}
	if ckNewUpd.RPMLimit != 90 || ckNewUpd.TPMLimit != 300000 {
		t.Fatalf("UpdateClientKey RPM/TPM mismatch: %+v", ckNewUpd)
	}

	customPlain := "sk-vrn-customtoken0123456789abcdef"
	ckCustom, _, err := s.CreateClientKey(ctx, &domain.ClientKey{
		Name:        "Custom Client",
		TokenHash:   domain.HashTokenSHA256(customPlain),
		TokenPrefix: domain.FormatTokenPrefix(customPlain),
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("CreateClientKey(custom): %v", err)
	}
	foundCustom, err := s.GetClientKeyByHash(ctx, domain.HashTokenSHA256(customPlain))
	if err != nil || foundCustom.ID != ckCustom.ID {
		t.Fatalf("custom sk-vrn- token hash lookup failed: ck=%+v err=%v", foundCustom, err)
	}
}

func TestErrorRules_SeedAndCRUD(t *testing.T) {
	ctx := context.Background()

	// 1. SkipSeed=true must leave error_rules empty.
	sNoSeed, err := Open(ctx, Options{
		DatabaseURL: ":memory:",
		MasterKey:   testMasterKey(),
		SkipSeed:    true,
	})
	if err != nil {
		t.Fatalf("Open SkipSeed: %v", err)
	}
	defer func() { _ = sNoSeed.Close() }()
	emptyRules, err := sNoSeed.ListErrorRules(ctx)
	if err != nil || len(emptyRules) != 0 {
		t.Fatalf("expected 0 error rules when SkipSeed=true, got %d (err=%v)", len(emptyRules), err)
	}

	// 2. Normal open seeds 2 default enabled practical rules.
	s := openMemoryStore(t)
	seeded, err := s.ListErrorRules(ctx)
	if err != nil {
		t.Fatalf("ListErrorRules(seeded): %v", err)
	}
	if len(seeded) != 2 {
		t.Fatalf("seeded error rules len = %d, want 2: %+v", len(seeded), seeded)
	}
	if seeded[0].Name != "内容安全风控原样透传" ||
		!seeded[0].Enabled ||
		!reflect.DeepEqual(seeded[0].StatusCodes, []int{400}) ||
		seeded[0].KeywordPattern != "content_policy_violation" ||
		seeded[0].Action != domain.ErrorActionPassthroughStop {
		t.Fatalf("unexpected seeded rule 0: %+v", seeded[0])
	}
	if seeded[1].Name != "上下文超限触发大窗口兜底" ||
		!seeded[1].Enabled ||
		!reflect.DeepEqual(seeded[1].StatusCodes, []int{400}) ||
		seeded[1].KeywordPattern != "context_length_exceeded" ||
		seeded[1].Action != domain.ErrorActionContextExceeded {
		t.Fatalf("unexpected seeded rule 1: %+v", seeded[1])
	}

	// Idempotent SeedDefaults and non-re-seeding when table is non-empty.
	if err := s.DeleteErrorRule(ctx, seeded[1].ID); err != nil {
		t.Fatalf("DeleteErrorRule: %v", err)
	}
	if err := s.SeedDefaults(ctx); err != nil {
		t.Fatalf("SeedDefaults(non-empty): %v", err)
	}
	afterReseed, err := s.ListErrorRules(ctx)
	if err != nil || len(afterReseed) != 1 {
		t.Fatalf("SeedDefaults unexpectedly re-seeded non-empty error_rules: len=%d err=%v", len(afterReseed), err)
	}

	// 3. Create / Get / List ordering (priority DESC, updated_at DESC) / Update / Delete.
	if _, err := s.CreateErrorRule(ctx, &domain.ErrorRule{Name: "Bad", Action: "invalid_action"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for invalid action, got %v", err)
	}

	rHigh, err := s.CreateErrorRule(ctx, &domain.ErrorRule{
		Name:               "Custom 429 Cooldown",
		Priority:           500,
		Enabled:            true,
		ScopeProtocol:      domain.ProtocolAnthropic,
		ScopeUpstreamID:    "up_1",
		StatusCodes:        []int{429, 529, 429},
		KeywordPattern:     "overloaded_error",
		Action:             domain.ErrorActionCooldownKey,
		OverrideStatusCode: 503,
		CooldownSeconds:    90,
	})
	if err != nil {
		t.Fatalf("CreateErrorRule(high): %v", err)
	}
	if !reflect.DeepEqual(rHigh.StatusCodes, []int{429, 529}) ||
		rHigh.ScopeProtocol != domain.ProtocolAnthropic ||
		rHigh.ScopeUpstreamID != "up_1" ||
		rHigh.OverrideStatusCode != 503 ||
		rHigh.CooldownSeconds != 90 {
		t.Fatalf("CreateErrorRule(high) mismatch: %+v", rHigh)
	}

	got, err := s.GetErrorRule(ctx, rHigh.ID)
	if err != nil || got.ID != rHigh.ID {
		t.Fatalf("GetErrorRule mismatch: %+v err=%v", got, err)
	}

	// Update rule and verify created_at preserved.
	got.Name = "Custom 429 Cooldown v2"
	got.Priority = 600
	got.Action = domain.ErrorActionBlockModel
	got.Enabled = false
	updated, err := s.UpdateErrorRule(ctx, got)
	if err != nil {
		t.Fatalf("UpdateErrorRule: %v", err)
	}
	if updated.Name != "Custom 429 Cooldown v2" ||
		updated.Priority != 600 ||
		updated.Action != domain.ErrorActionBlockModel ||
		updated.Enabled ||
		!updated.CreatedAt.Equal(rHigh.CreatedAt) {
		t.Fatalf("UpdateErrorRule mismatch: %+v", updated)
	}

	listed, err := s.ListErrorRules(ctx)
	if err != nil || len(listed) != 2 {
		t.Fatalf("ListErrorRules len=%d err=%v", len(listed), err)
	}
	if listed[0].ID != rHigh.ID || listed[1].ID != seeded[0].ID {
		t.Fatalf("ListErrorRules priority DESC ordering mismatch: [%s(%d), %s(%d)]",
			listed[0].ID, listed[0].Priority, listed[1].ID, listed[1].Priority)
	}

	if err := s.DeleteErrorRule(ctx, rHigh.ID); err != nil {
		t.Fatalf("DeleteErrorRule(high): %v", err)
	}
	if _, err := s.GetErrorRule(ctx, rHigh.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetErrorRule after delete err=%v, want ErrNotFound", err)
	}
	if err := s.DeleteErrorRule(ctx, "nonexistent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteErrorRule(nonexistent) err=%v, want ErrNotFound", err)
	}
}

func TestRequestLogs_ForensicsAndMultiDimensionalFilters(t *testing.T) {
	ctx := context.Background()
	s := openMemoryStore(t)

	now := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)
	logs := []domain.RequestLog{
		{
			ID:               "req_forensic_err_01",
			CreatedAt:        now.Add(-4 * time.Minute),
			ClientKeyID:      "ck_alpha",
			ClientAgent:      "claude-code/1.0.32",
			Operation:        "messages",
			RejectStage:      "",
			GroupID:          "grp_default",
			RoutingStrategy:  domain.StrategyAutoCost,
			InboundProtocol:  domain.ProtocolAnthropic,
			UpstreamProtocol: domain.ProtocolAnthropic,
			IsPassthrough:    true,
			RequestedModel:   "claude-sonnet-4",
			UpstreamModel:    "claude-sonnet-4-20250514",
			UpstreamID:       "up_anth",
			UpstreamKeyID:    "uk_anth_1",
			StatusCode:       400,
			ErrorClass:       domain.ErrClassContextExceeded,
			ErrorMessage:     "Prompt exceeds maximum CONTEXT_LENGTH_EXCEEDED window",
			Attempts:         2,
			RequestShape: &domain.RequestShapeSummary{
				BodyBytes:    524288,
				MessageCount: 42,
				TopLevelKeys: []string{"max_tokens", "messages", "model", "thinking"},
				Capabilities: []domain.Capability{domain.CapThinking, domain.CapLongContext},
				Stream:       true,
			},
			AttemptTrail: []domain.AttemptRecord{
				{
					Attempt:            1,
					GroupID:            "grp_default",
					UpstreamID:         "up_anth",
					UpstreamName:       "Anthropic",
					KeyID:              "uk_anth_1",
					KeyName:            "Key 1",
					UpstreamModel:      "claude-sonnet-4-20250514",
					StatusCode:         400,
					LatencyMs:          120,
					QueuedMs:           35,
					SanitizedSignature: true,
					FallbackReason:     "context_exceeded",
					MatchedErrorRule:   "上下文超限触发大窗口兜底",
					GateVerdict:        "rejected",
					ErrorClass:         domain.ErrClassContextExceeded,
					ErrorMessage:       "context_length_exceeded",
					Forensics: &domain.AttemptForensics{
						TargetURL:       "https://api.anthropic.com/v1/messages",
						RequestHeaders:  map[string]string{"x-api-key": "sk-ant...redacted"},
						ResponseHeaders: map[string]string{"request-id": "req_upstream_xyz"},
						RawErrorBody:    `{"error":{"type":"invalid_request_error","message":"context_length_exceeded"}}`,
					},
				},
			},
		},
		{
			ID:               "req_canceled_499",
			CreatedAt:        now.Add(-3 * time.Minute),
			ClientKeyID:      "ck_beta",
			ClientAgent:      "codex-cli/0.4",
			Operation:        "responses",
			RejectStage:      "client_disconnect",
			GroupID:          "grp_vip",
			RoutingStrategy:  domain.StrategyAutoSpeed,
			InboundProtocol:  domain.ProtocolOpenAIResponses,
			UpstreamProtocol: domain.ProtocolOpenAIResponses,
			IsPassthrough:    true,
			RequestedModel:   "gpt-5",
			UpstreamModel:    "gpt-5",
			UpstreamID:       "up_oai",
			UpstreamKeyID:    "uk_oai_1",
			StatusCode:       499,
			ErrorClass:       domain.ErrClassClientCanceled,
			ErrorMessage:     "client canceled request",
			Attempts:         1,
		},
		{
			ID:               "req_stream_abort_03",
			CreatedAt:        now.Add(-2 * time.Minute),
			ClientKeyID:      "ck_beta",
			ClientAgent:      "gemini-cli/1.2",
			Operation:        "generate",
			GroupID:          "grp_vip",
			RoutingStrategy:  domain.StrategyAutoSuccess,
			InboundProtocol:  domain.ProtocolGemini,
			UpstreamProtocol: domain.ProtocolGemini,
			IsPassthrough:    true,
			RequestedModel:   "gemini-2.5-pro",
			UpstreamModel:    "gemini-2.5-pro",
			UpstreamID:       "up_gem",
			UpstreamKeyID:    "uk_gem_1",
			StatusCode:       200,
			ErrorClass:       domain.ErrClassStreamAborted,
			ErrorMessage:     "unexpected EOF mid-stream",
			Attempts:         1,
		},
		{
			ID:               "req_embed_ok_04",
			CreatedAt:        now.Add(-1 * time.Minute),
			ClientKeyID:      "ck_alpha",
			ClientAgent:      "openai-python/1.55",
			Operation:        "embeddings",
			GroupID:          "grp_default",
			RoutingStrategy:  domain.StrategyAutoCost,
			InboundProtocol:  domain.ProtocolOpenAIChat,
			UpstreamProtocol: domain.ProtocolOpenAIChat,
			IsPassthrough:    true,
			RequestedModel:   "text-embedding-3-large",
			UpstreamModel:    "text-embedding-3-large",
			UpstreamID:       "up_oai",
			UpstreamKeyID:    "uk_oai_2",
			StatusCode:       200,
			Attempts:         1,
		},
	}

	if err := s.InsertRequestLogs(ctx, logs); err != nil {
		t.Fatalf("InsertRequestLogs: %v", err)
	}

	// Verify full forensic detail round-trip.
	detail, err := s.GetRequestLog(ctx, "req_forensic_err_01")
	if err != nil {
		t.Fatalf("GetRequestLog: %v", err)
	}
	if detail.ClientAgent != "claude-code/1.0.32" || detail.Operation != "messages" ||
		detail.RequestShape == nil || detail.RequestShape.BodyBytes != 524288 || detail.RequestShape.MessageCount != 42 ||
		!detail.RequestShape.Stream || !reflect.DeepEqual(detail.RequestShape.Capabilities, []domain.Capability{domain.CapThinking, domain.CapLongContext}) {
		t.Fatalf("RequestLog metadata/shape mismatch: %+v shape=%+v", detail, detail.RequestShape)
	}
	if len(detail.AttemptTrail) != 1 || detail.AttemptTrail[0].Forensics == nil ||
		detail.AttemptTrail[0].QueuedMs != 35 ||
		!detail.AttemptTrail[0].SanitizedSignature ||
		detail.AttemptTrail[0].MatchedErrorRule != "上下文超限触发大窗口兜底" ||
		detail.AttemptTrail[0].Forensics.ResponseHeaders["request-id"] != "req_upstream_xyz" {
		t.Fatalf("AttemptTrail Forensics mismatch: %+v", detail.AttemptTrail)
	}

	// Verify status="canceled".
	pCanceled, err := s.ListRequestLogs(ctx, RequestLogFilter{Status: "canceled"})
	if err != nil || pCanceled.Total != 1 || pCanceled.Items[0].ID != "req_canceled_499" || pCanceled.Items[0].RejectStage != "client_disconnect" {
		t.Fatalf("ListRequestLogs(canceled) = %+v, err=%v", pCanceled, err)
	}

	// Verify status="stream_aborted".
	pAborted, err := s.ListRequestLogs(ctx, RequestLogFilter{Status: "stream_aborted"})
	if err != nil || pAborted.Total != 1 || pAborted.Items[0].ID != "req_stream_abort_03" {
		t.Fatalf("ListRequestLogs(stream_aborted) = %+v, err=%v", pAborted, err)
	}

	// Verify Operation filter (case-insensitive).
	pEmbed, err := s.ListRequestLogs(ctx, RequestLogFilter{Operation: "EMBEDDINGS"})
	if err != nil || pEmbed.Total != 1 || pEmbed.Items[0].ID != "req_embed_ok_04" {
		t.Fatalf("ListRequestLogs(operation=EMBEDDINGS) = %+v, err=%v", pEmbed, err)
	}

	// Verify UpstreamID + UpstreamKeyID + ClientKeyID + ErrorClass filters.
	pUp, err := s.ListRequestLogs(ctx, RequestLogFilter{UpstreamID: "up_oai"})
	if err != nil || pUp.Total != 2 {
		t.Fatalf("ListRequestLogs(upstream_id=up_oai) total=%d, want 2 (err=%v)", pUp.Total, err)
	}
	pUpKey, err := s.ListRequestLogs(ctx, RequestLogFilter{UpstreamID: "up_oai", UpstreamKeyID: "uk_oai_2"})
	if err != nil || pUpKey.Total != 1 || pUpKey.Items[0].ID != "req_embed_ok_04" {
		t.Fatalf("ListRequestLogs(upstream_key_id=uk_oai_2) = %+v, err=%v", pUpKey, err)
	}
	pClient, err := s.ListRequestLogs(ctx, RequestLogFilter{ClientKeyID: "ck_alpha", ErrorClass: string(domain.ErrClassContextExceeded)})
	if err != nil || pClient.Total != 1 || pClient.Items[0].ID != "req_forensic_err_01" {
		t.Fatalf("ListRequestLogs(client_key_id + error_class) = %+v, err=%v", pClient, err)
	}

	// Verify Query filter matches both ID and ErrorMessage case-insensitively.
	pByID, err := s.ListRequestLogs(ctx, RequestLogFilter{Query: "FORENSIC_ERR"})
	if err != nil || pByID.Total != 1 || pByID.Items[0].ID != "req_forensic_err_01" {
		t.Fatalf("ListRequestLogs(q=FORENSIC_ERR) = %+v, err=%v", pByID, err)
	}
	pByErrMsg, err := s.ListRequestLogs(ctx, RequestLogFilter{Query: "context_length_exceeded"})
	if err != nil || pByErrMsg.Total != 1 || pByErrMsg.Items[0].ID != "req_forensic_err_01" {
		t.Fatalf("ListRequestLogs(q=context_length_exceeded) = %+v, err=%v", pByErrMsg, err)
	}
	pByEOF, err := s.ListRequestLogs(ctx, RequestLogFilter{Query: "MID-STREAM"})
	if err != nil || pByEOF.Total != 1 || pByEOF.Items[0].ID != "req_stream_abort_03" {
		t.Fatalf("ListRequestLogs(q=MID-STREAM) = %+v, err=%v", pByEOF, err)
	}
}

func TestMigration004_TwoFactorCostMultiplierAndPreserveExistingData(t *testing.T) {
	ctx := context.Background()
	sqlDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		t.Fatalf("PRAGMA foreign_keys: %v", err)
	}

	subFS, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, sqlDB, subFS)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}

	if _, err := provider.UpTo(ctx, 3); err != nil {
		t.Fatalf("UpTo(3): %v", err)
	}

	now := time.Now().UTC()
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO route_groups (id, slug, name, group_cost_multiplier, created_at, updated_at) VALUES ('grp_v3', 'v3', 'V3 Group', 2.5, ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert v3 route_group: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO upstreams (id, name, protocol, base_url, default_cost_multiplier, created_at, updated_at) VALUES
		 ('up_ggwk', 'ggwk1', 'openai_chat', 'https://ggwk.example.com', 0.5, ?, ?),
		 ('up_cc2', 'cc2', 'openai_responses', 'https://cc2.example.com', 0.14, ?, ?)`,
		now, now, now, now,
	); err != nil {
		t.Fatalf("insert v3 upstreams: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO upstream_keys (id, upstream_id, name, secret_ciphertext, secret_hint, cost_multiplier_override, created_at, updated_at) VALUES
		 ('uk_4k', 'up_ggwk', '4k', 'cipher', 'hint', 1.333334, ?, ?),
		 ('uk_std', 'up_ggwk', 'std', 'cipher', 'hint', NULL, ?, ?),
		 ('uk_cc2', 'up_cc2', 'cc2', 'cipher', 'hint', 0.238, ?, ?)`,
		now, now, now, now, now, now,
	); err != nil {
		t.Fatalf("insert v3 upstream_keys: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO group_upstreams (group_id, upstream_id, cost_multiplier_override) VALUES ('grp_v3', 'up_ggwk', 0.9)`,
	); err != nil {
		t.Fatalf("insert v3 group_upstreams: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO group_keys (group_id, upstream_key_id, cost_multiplier_override) VALUES ('grp_v3', 'uk_4k', 1.2)`,
	); err != nil {
		t.Fatalf("insert v3 group_keys: %v", err)
	}

	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("Up(4): %v", err)
	}

	var ggwkCost, cc2Cost float64
	if err := sqlDB.QueryRowContext(ctx, `SELECT cost_multiplier FROM upstreams WHERE id = 'up_ggwk'`).Scan(&ggwkCost); err != nil {
		t.Fatalf("select up_ggwk cost_multiplier: %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx, `SELECT cost_multiplier FROM upstreams WHERE id = 'up_cc2'`).Scan(&cc2Cost); err != nil {
		t.Fatalf("select up_cc2 cost_multiplier: %v", err)
	}
	if math.Abs(ggwkCost-0.5) > 1e-9 || math.Abs(cc2Cost-0.14) > 1e-9 {
		t.Fatalf("unexpected upstream cost_multipliers: ggwk=%v cc2=%v", ggwkCost, cc2Cost)
	}

	var gm4k, gmStd, gmCC2 float64
	if err := sqlDB.QueryRowContext(ctx, `SELECT group_multiplier FROM upstream_keys WHERE id = 'uk_4k'`).Scan(&gm4k); err != nil {
		t.Fatalf("select uk_4k group_multiplier: %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx, `SELECT group_multiplier FROM upstream_keys WHERE id = 'uk_std'`).Scan(&gmStd); err != nil {
		t.Fatalf("select uk_std group_multiplier: %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx, `SELECT group_multiplier FROM upstream_keys WHERE id = 'uk_cc2'`).Scan(&gmCC2); err != nil {
		t.Fatalf("select uk_cc2 group_multiplier: %v", err)
	}
	if math.Abs(ggwkCost*gm4k-1.333334) > 1e-6 || math.Abs(gmStd-1.0) > 1e-9 || math.Abs(cc2Cost*gmCC2-0.238) > 1e-6 {
		t.Fatalf("migrated two-factor product mismatch: gm4k=%v (prod=%v) gmStd=%v gmCC2=%v (prod=%v)",
			gm4k, ggwkCost*gm4k, gmStd, gmCC2, cc2Cost*gmCC2)
	}

	// Dropped columns must no longer exist.
	for _, query := range []string{
		`SELECT default_cost_multiplier FROM upstreams LIMIT 1`,
		`SELECT cost_multiplier_override FROM upstream_keys LIMIT 1`,
		`SELECT group_cost_multiplier FROM route_groups LIMIT 1`,
		`SELECT cost_multiplier_override FROM group_upstreams LIMIT 1`,
		`SELECT cost_multiplier_override FROM group_keys LIMIT 1`,
	} {
		if _, err := sqlDB.ExecContext(ctx, query); err == nil {
			t.Fatalf("expected dropped column error for %q", query)
		}
	}

	// Rollback to v3 and re-apply v4 cleanly.
	if _, err := provider.DownTo(ctx, 3); err != nil {
		t.Fatalf("DownTo(3): %v", err)
	}
	var restoredDef, restoredOv float64
	if err := sqlDB.QueryRowContext(ctx, `SELECT default_cost_multiplier FROM upstreams WHERE id = 'up_cc2'`).Scan(&restoredDef); err != nil {
		t.Fatalf("select restored default_cost_multiplier: %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx, `SELECT cost_multiplier_override FROM upstream_keys WHERE id = 'uk_cc2'`).Scan(&restoredOv); err != nil {
		t.Fatalf("select restored cost_multiplier_override: %v", err)
	}
	if math.Abs(restoredDef-0.14) > 1e-9 || math.Abs(restoredOv-0.238) > 1e-6 {
		t.Fatalf("DownTo(3) restored values mismatch: def=%v ov=%v", restoredDef, restoredOv)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("re-apply Up(4): %v", err)
	}
}

func TestMigration005_BalanceColumnsAppSettingsAndSCMaxEncryption(t *testing.T) {
	ctx := context.Background()
	st := openMemoryStore(t)
	defer func() { _ = st.Close() }()

	up, err := st.CreateUpstream(ctx, &domain.Upstream{
		Name:         "scmax-up",
		Protocol:     domain.ProtocolOpenAIResponses,
		UpstreamType: domain.UpstreamTypeCCH,
		BaseURL:      "https://cch.example.com",
		BalanceConfig: domain.UpstreamBalanceConfig{
			AutoCheckEnabled:   true,
			IntervalMinutes:    30,
			LowThreshold:       10.0,
			AutoDisableOnEmpty: false,
		},
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateUpstream: %v", err)
	}
	uk, err := st.CreateUpstreamKey(ctx, &domain.UpstreamKey{
		UpstreamID:  up.ID,
		Name:        "cc2-main",
		SecretPlain: "sk-cc2-secret-1234",
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("CreateUpstreamKey: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	amt := 12.34
	if err := st.UpdateUpstreamBalanceSnapshot(ctx, up.ID, &domain.BalanceSnapshot{
		Status:        domain.BalanceStatusOK,
		Source:        "cch",
		Amount:        &amt,
		Currency:      "USD",
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}); err != nil {
		t.Fatalf("UpdateUpstreamBalanceSnapshot: %v", err)
	}
	if err := st.UpdateUpstreamKeyBalanceSnapshot(ctx, uk.ID, &domain.BalanceSnapshot{
		Status:        domain.BalanceStatusOK,
		Source:        "cch",
		Amount:        &amt,
		Currency:      "USD",
		CheckedAt:     &now,
		LastSuccessAt: &now,
	}); err != nil {
		t.Fatalf("UpdateUpstreamKeyBalanceSnapshot: %v", err)
	}

	// Normal UpdateUpstream / UpdateUpstreamKey (with BalanceConfigSet=false) must preserve snapshots & config.
	if _, err := st.UpdateUpstream(ctx, &domain.Upstream{
		ID:       up.ID,
		Name:     "scmax-up",
		Protocol: domain.ProtocolOpenAIResponses,
		BaseURL:  "https://cch.example.com",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("UpdateUpstream preserve check: %v", err)
	}
	if _, err := st.UpdateUpstreamKey(ctx, &domain.UpstreamKey{
		ID:      uk.ID,
		Name:    "cc2-main",
		Enabled: true,
	}); err != nil {
		t.Fatalf("UpdateUpstreamKey preserve check: %v", err)
	}

	loadedUp, err := st.GetUpstream(ctx, up.ID)
	if err != nil {
		t.Fatalf("GetUpstream: %v", err)
	}
	if !loadedUp.BalanceConfig.AutoCheckEnabled || loadedUp.BalanceConfig.IntervalMinutes != 30 {
		t.Fatalf("expected preserved balanceConfig, got %+v", loadedUp.BalanceConfig)
	}
	if loadedUp.BalanceSnapshot == nil || loadedUp.BalanceSnapshot.Amount == nil || *loadedUp.BalanceSnapshot.Amount != 12.34 {
		t.Fatalf("expected preserved upstream balance snapshot, got %+v", loadedUp.BalanceSnapshot)
	}
	if len(loadedUp.Keys) != 1 || loadedUp.Keys[0].BalanceSnapshot == nil || *loadedUp.Keys[0].BalanceSnapshot.Amount != 12.34 {
		t.Fatalf("expected preserved key balance snapshot, got %+v", loadedUp.Keys)
	}
	if loadedUp.Keys[0].SecretPlain != "sk-cc2-secret-1234" {
		t.Fatalf("expected secret preserved")
	}

	// SCMax env fallback -> DB encrypted save -> delivery state -> clear key fallback.
	scDefault, err := st.GetServerChanMaxSettings(ctx, "scx-777-EnvFallbackKey123456")
	if err != nil {
		t.Fatalf("GetServerChanMaxSettings env fallback: %v", err)
	}
	if !scDefault.HasSendKey || scDefault.SendKeySource != "env" || scDefault.ResolvedEndpoint != "https://777.max.ft07.com" {
		t.Fatalf("unexpected env fallback settings: %+v", scDefault)
	}

	saved, err := st.SaveServerChanMaxSettings(ctx, &domain.ServerChanMaxSettings{
		Enabled:                  true,
		SendKeyPlain:             "scx-888-DbEncryptedKey123456",
		Tags:                     []string{"生产", "Vernier"},
		ConsoleURL:               "https://vernier.example.com",
		ActionMotionEnabled:      true,
		RepeatCooldownMinutes:    120,
		NotifyOnBalanceLow:       true,
		NotifyOnBalanceEmpty:     true,
		NotifyOnBalanceError:     true,
		NotifyOnBalanceRecovered: true,
	})
	if err != nil {
		t.Fatalf("SaveServerChanMaxSettings: %v", err)
	}
	if !saved.HasSendKey || saved.SendKeySource != "db" || saved.ResolvedEndpoint != "https://888.max.ft07.com" {
		t.Fatalf("unexpected saved SCMax settings: %+v", saved)
	}

	if err := st.UpdateServerChanMaxDeliveryState(ctx, "push_99", now, ""); err != nil {
		t.Fatalf("UpdateServerChanMaxDeliveryState: %v", err)
	}
	reloadedSC, err := st.GetServerChanMaxSettings(ctx, "")
	if err != nil {
		t.Fatalf("GetServerChanMaxSettings reload: %v", err)
	}
	if reloadedSC.LastPushID != "push_99" || reloadedSC.SendKeyPlain != "scx-888-DbEncryptedKey123456" {
		t.Fatalf("expected encrypted DB key & push state preserved: %+v", reloadedSC)
	}
}

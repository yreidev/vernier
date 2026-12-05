package upstreamsync

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	pricingCatalogHTTPTimeout = 45 * time.Second
	maxPricingCatalogBytes    = 96 << 20 // 96 MiB uncompressed stream cap (CCHP v1 catalog is ~40 MiB)
)

type cchpCharge struct {
	Unit  string      `json:"unit"`
	Price json.Number `json:"price"`
}

type cchpPricingVariant struct {
	Provider    string                `json:"provider"`
	Official    bool                  `json:"official"`
	VariantKind string                `json:"variant_kind"`
	Region      string                `json:"region"`
	Charges     map[string]cchpCharge `json:"charges"`
}

type cchpCatalogModel struct {
	Slug           string                `json:"slug"`
	ModelName      string                `json:"model_name"`
	ModelNameCamel string                `json:"modelName"`
	Vendor         string                `json:"vendor"`
	Charges        map[string]cchpCharge `json:"charges"`
	Pricing        []cchpPricingVariant  `json:"pricing"`
}

type parsedPricingCatalog struct {
	Schema      string
	Version     string
	RefreshedAt string
	Items       []domain.ModelPrice
}

// SyncPricingCatalog fetches the configured CCHP-compatible remote pricing catalog JSON
// via streaming decoder, reconciles catalog entries in model_prices (preserving manual overrides),
// updates persisted sync metadata, and reloads the active routing snapshot.
func (s *Service) SyncPricingCatalog(ctx context.Context) (*domain.ModelPriceSyncResult, error) {
	if s == nil || s.store == nil {
		return nil, fmt.Errorf("%w: store is not configured", ErrInvalidInput)
	}
	return runBalanceSingleflight(ctx, s, "pricing_catalog_sync", func() (*domain.ModelPriceSyncResult, error) {
		return s.syncPricingCatalogImpl(ctx)
	})
}

// SyncPricingCatalogIfDue triggers background catalog sync when autoSyncEnabled is active
// and intervalMinutes has elapsed since lastSyncedAt (or on first run when lastSyncedAt is nil).
func (s *Service) SyncPricingCatalogIfDue(ctx context.Context) {
	if s == nil || s.store == nil {
		return
	}
	cfg, err := s.store.GetModelPriceSyncSettings(ctx)
	if err != nil || cfg == nil || !cfg.AutoSyncEnabled {
		return
	}
	intervalMin := cfg.IntervalMinutes
	if intervalMin < 15 {
		intervalMin = domain.DefaultPricingCatalogIntervalMinutes
	}
	now := s.now()
	if cfg.LastSyncedAt != nil && now.Sub(*cfg.LastSyncedAt) < time.Duration(intervalMin)*time.Minute {
		return
	}
	runCtx, cancel := context.WithTimeout(ctx, pricingCatalogHTTPTimeout+15*time.Second)
	defer cancel()
	if _, err := s.SyncPricingCatalog(runCtx); err != nil {
		slog.Warn("periodic pricing catalog sync failed", "url", cfg.CatalogURL, "err", err)
	}
}

func (s *Service) syncPricingCatalogImpl(ctx context.Context) (*domain.ModelPriceSyncResult, error) {
	cfg, err := s.store.GetModelPriceSyncSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("load pricing catalog settings: %w", err)
	}
	catalogURL := strings.TrimSpace(cfg.CatalogURL)
	if catalogURL == "" {
		catalogURL = domain.DefaultPricingCatalogURL
	}
	parsedURL, uErr := url.Parse(catalogURL)
	if uErr != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
		return nil, fmt.Errorf("%w: invalid catalogUrl %q", ErrInvalidInput, catalogURL)
	}

	now := s.now()
	recordFailure := func(syncErr error) {
		msg := domain.TruncateRunes(syncErr.Error(), 240)
		_, _ = s.store.UpdateModelPriceSyncState(ctx, &domain.ModelPriceSyncSettings{
			LastSyncedAt:    &now,
			LastSyncStatus:  "error",
			LastSyncMessage: msg,
		})
		if s.eventSink != nil {
			s.eventSink(domain.SystemEvent{
				Level:    "warn",
				Category: "sync",
				Source:   "pricing-catalog",
				Message:  "模型基准单价远程同步失败",
				Detail:   msg,
			})
		}
	}

	parsed, fetchErr := fetchAndParsePricingCatalog(ctx, catalogURL)
	if fetchErr != nil {
		recordFailure(fetchErr)
		return nil, fetchErr
	}
	if len(parsed.Items) == 0 {
		emptyErr := fmt.Errorf("%w: 远程价格目录 %s 未解析到有效的按百万 Token 计价模型", ErrUpstreamHTTP, catalogURL)
		recordFailure(emptyErr)
		return nil, emptyErr
	}

	upserted, removed, skippedManual, dbErr := s.store.SyncCatalogModelPrices(ctx, parsed.Items)
	if dbErr != nil {
		recordFailure(dbErr)
		return nil, fmt.Errorf("persist synced catalog prices: %w", dbErr)
	}

	summary := fmt.Sprintf("已同步 %d 个模型单价", upserted)
	if skippedManual > 0 {
		summary += fmt.Sprintf("（保留 %d 条手动覆盖）", skippedManual)
	}
	if removed > 0 {
		summary += fmt.Sprintf("，移除 %d 条下架项", removed)
	}

	updatedSettings, stateErr := s.store.UpdateModelPriceSyncState(ctx, &domain.ModelPriceSyncSettings{
		CatalogVersion:     parsed.Version,
		CatalogRefreshedAt: parsed.RefreshedAt,
		SyncedCount:        upserted,
		LastSyncedAt:       &now,
		LastSyncStatus:     "ok",
		LastSyncMessage:    summary,
	})
	if stateErr != nil {
		return nil, fmt.Errorf("save pricing catalog sync state: %w", stateErr)
	}

	s.reloadRouting(ctx)
	if s.eventSink != nil {
		detail := catalogURL
		if parsed.Version != "" {
			detail = fmt.Sprintf("version=%s url=%s", parsed.Version, catalogURL)
		}
		s.eventSink(domain.SystemEvent{
			Level:    "info",
			Category: "sync",
			Source:   "pricing-catalog",
			Message:  summary,
			Detail:   detail,
		})
	}

	return &domain.ModelPriceSyncResult{
		UpsertedCount:      upserted,
		RemovedCount:       removed,
		SkippedManualCount: skippedManual,
		Settings:           *updatedSettings,
	}, nil
}

func fetchAndParsePricingCatalog(ctx context.Context, catalogURL string) (*parsedPricingCatalog, error) {
	reqCtx, cancel := context.WithTimeout(ctx, pricingCatalogHTTPTimeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, catalogURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: build catalog request: %v", ErrInvalidInput, err)
	}
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", "Vernier-PricingSync/1.0")

	client := &http.Client{Timeout: pricingCatalogHTTPTimeout}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: 请求远程价格目录失败: %v", ErrUpstreamHTTP, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("%w: 远程价格目录返回 HTTP %d: %s", ErrUpstreamHTTP, resp.StatusCode, strings.TrimSpace(string(snippet)))
	}

	return parsePricingCatalogReader(io.LimitReader(resp.Body, maxPricingCatalogBytes))
}

func parsePricingCatalogReader(r io.Reader) (*parsedPricingCatalog, error) {
	dec := json.NewDecoder(r)
	dec.UseNumber()

	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%w: 解析价格目录 JSON 失败: %v", ErrUpstreamHTTP, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, fmt.Errorf("%w: 价格目录顶层必须是 JSON 对象", ErrUpstreamHTTP)
	}

	out := &parsedPricingCatalog{}
	seenModels := false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: 读取价格目录字段失败: %v", ErrUpstreamHTTP, err)
		}
		key, _ := keyTok.(string)
		switch key {
		case "schema", "$schema":
			var v string
			if err := dec.Decode(&v); err != nil {
				return nil, fmt.Errorf("%w: 解析 schema 字段失败: %v", ErrUpstreamHTTP, err)
			}
			out.Schema = strings.TrimSpace(v)
		case "version":
			var v string
			if err := dec.Decode(&v); err != nil {
				return nil, fmt.Errorf("%w: 解析 version 字段失败: %v", ErrUpstreamHTTP, err)
			}
			out.Version = strings.TrimSpace(v)
		case "refreshed_at", "refreshedAt":
			var v string
			if err := dec.Decode(&v); err != nil {
				return nil, fmt.Errorf("%w: 解析 refreshed_at 字段失败: %v", ErrUpstreamHTTP, err)
			}
			out.RefreshedAt = strings.TrimSpace(v)
		case "models":
			arrTok, err := dec.Token()
			if err != nil {
				return nil, fmt.Errorf("%w: 读取 models 数组失败: %v", ErrUpstreamHTTP, err)
			}
			if ad, ok := arrTok.(json.Delim); !ok || ad != '[' {
				return nil, fmt.Errorf("%w: models 字段必须是数组", ErrUpstreamHTTP)
			}
			seenModels = true
			for dec.More() {
				var m cchpCatalogModel
				if err := dec.Decode(&m); err != nil {
					return nil, fmt.Errorf("%w: 解析模型价格条目失败: %v", ErrUpstreamHTTP, err)
				}
				if mp, ok := convertCatalogModel(&m); ok {
					out.Items = append(out.Items, mp)
				}
			}
			if _, err := dec.Token(); err != nil {
				return nil, fmt.Errorf("%w: 读取 models 数组结尾失败: %v", ErrUpstreamHTTP, err)
			}
		default:
			if err := skipJSONValue(dec); err != nil {
				return nil, fmt.Errorf("%w: 跳过字段 %q 失败: %v", ErrUpstreamHTTP, key, err)
			}
		}
	}
	if !seenModels {
		return nil, fmt.Errorf("%w: 价格目录缺少 models 数组", ErrUpstreamHTTP)
	}
	return out, nil
}

func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok || (d != '{' && d != '[') {
		return nil
	}
	depth := 1
	for depth > 0 {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		if td, ok := t.(json.Delim); ok {
			switch td {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

func convertCatalogModel(m *cchpCatalogModel) (domain.ModelPrice, bool) {
	if m == nil {
		return domain.ModelPrice{}, false
	}
	name := strings.TrimSpace(m.ModelName)
	if name == "" {
		name = strings.TrimSpace(m.ModelNameCamel)
	}
	if name == "" {
		return domain.ModelPrice{}, false
	}

	charges, ok := selectBestCharges(m)
	if !ok {
		return domain.ModelPrice{}, false
	}

	inPerM, hasIn := parsePerMillionTokenCharge(charges, "prompt")
	outPerM, hasOut := parsePerMillionTokenCharge(charges, "completion")
	if (!hasIn && !hasOut) || (inPerM <= 0 && outPerM <= 0) || inPerM < 0 || outPerM < 0 {
		return domain.ModelPrice{}, false
	}

	vendor := mapCatalogVendor(m.Vendor, m.Slug, name)
	defRead, defWrite := defaultVendorCacheRatios(vendor)

	cacheReadRatio := defRead
	if cr, hasCR := parsePerMillionTokenCharge(charges, "cache_read"); hasCR && cr > 0 && inPerM > 0 {
		cacheReadRatio = roundRatio6(cr / inPerM)
	}

	cacheWriteRatio := defWrite
	if cw, hasCW := parsePerMillionTokenCharge(charges, "cache_write"); hasCW && inPerM > 0 {
		if cw > 0 {
			cacheWriteRatio = roundRatio6(cw / inPerM)
		} else if cw == 0 {
			cacheWriteRatio = 1.0
		}
	}

	return domain.ModelPrice{
		ModelPattern:     name,
		Vendor:           vendor,
		InputPerMillion:  inPerM,
		OutputPerMillion: outPerM,
		CacheReadRatio:   cacheReadRatio,
		CacheWriteRatio:  cacheWriteRatio,
		Source:           domain.ModelPriceSourceCatalog,
	}, true
}

func selectBestCharges(m *cchpCatalogModel) (map[string]cchpCharge, bool) {
	if len(m.Pricing) > 0 {
		bestIdx := -1
		bestVariant, bestRegion, bestProv := 99, 99, 99
		rawVendor := strings.ToLower(strings.TrimSpace(m.Vendor))

		for idx, p := range m.Pricing {
			inPerM, hasIn := parsePerMillionTokenCharge(p.Charges, "prompt")
			outPerM, hasOut := parsePerMillionTokenCharge(p.Charges, "completion")
			if (!hasIn && !hasOut) || (inPerM <= 0 && outPerM <= 0) {
				continue
			}

			vk := strings.ToLower(strings.TrimSpace(p.VariantKind))
			vRank := 1
			if vk == "" || vk == "standard" {
				vRank = 0
			}
			rRank := 1
			if strings.TrimSpace(p.Region) == "" {
				rRank = 0
			}
			pRank := 2
			if rawVendor != "" && strings.EqualFold(strings.TrimSpace(p.Provider), rawVendor) {
				pRank = 0
			} else if p.Official {
				pRank = 1
			}

			if bestIdx == -1 ||
				vRank < bestVariant ||
				(vRank == bestVariant && rRank < bestRegion) ||
				(vRank == bestVariant && rRank == bestRegion && pRank < bestProv) {
				bestIdx = idx
				bestVariant = vRank
				bestRegion = rRank
				bestProv = pRank
			}
		}
		if bestIdx >= 0 {
			return m.Pricing[bestIdx].Charges, true
		}
	}
	if len(m.Charges) > 0 {
		return m.Charges, true
	}
	return nil, false
}

func parsePerMillionTokenCharge(charges map[string]cchpCharge, key string) (float64, bool) {
	if len(charges) == 0 {
		return 0, false
	}
	ch, ok := charges[key]
	if !ok || ch.Unit != "per_M_tokens" {
		return 0, false
	}
	raw := strings.TrimSpace(ch.Price.String())
	if raw == "" {
		return 0, false
	}
	val, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, false
	}
	return val, true
}

func mapCatalogVendor(rawVendor, slug, modelName string) string {
	v := strings.ToLower(strings.TrimSpace(rawVendor))
	if v == "" && strings.Contains(slug, "/") {
		v = strings.ToLower(strings.TrimSpace(slug[:strings.Index(slug, "/")]))
	}
	switch v {
	case "anthropic":
		return "anthropic"
	case "openai":
		return "openai"
	case "google", "gemini":
		return "gemini"
	case "":
		lowerName := strings.ToLower(strings.TrimSpace(modelName))
		switch {
		case strings.HasPrefix(lowerName, "claude"):
			return "anthropic"
		case strings.HasPrefix(lowerName, "gemini"):
			return "gemini"
		case strings.HasPrefix(lowerName, "gpt-"),
			strings.HasPrefix(lowerName, "o1"),
			strings.HasPrefix(lowerName, "o3"),
			strings.HasPrefix(lowerName, "o4"),
			strings.HasPrefix(lowerName, "chatgpt-"),
			strings.HasPrefix(lowerName, "codex"):
			return "openai"
		default:
			return "default"
		}
	default:
		return "default"
	}
}

func defaultVendorCacheRatios(vendor string) (readRatio, writeRatio float64) {
	switch vendor {
	case "anthropic":
		return 0.1, 1.25
	case "gemini":
		return 0.25, 1.0
	case "openai":
		return 0.1, 1.0
	default:
		return 0.1, 1.0
	}
}

func roundRatio6(v float64) float64 {
	return math.Round(v*1_000_000) / 1_000_000
}

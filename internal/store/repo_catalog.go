package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/uptrace/bun"
	"github.com/yreidev/vernier/internal/domain"
)

const modelPriceSyncSettingKey = "catalog:model_prices_sync"

func normalizeModelPriceSource(src string) string {
	switch strings.TrimSpace(src) {
	case domain.ModelPriceSourceCatalog:
		return domain.ModelPriceSourceCatalog
	case domain.ModelPriceSourceSeed:
		return domain.ModelPriceSourceSeed
	default:
		return domain.ModelPriceSourceManual
	}
}

func (s *Store) ListModelPrices(ctx context.Context) ([]domain.ModelPrice, error) {
	var rows []modelPriceRow
	if err := s.db.NewSelect().Model(&rows).OrderExpr("CASE WHEN source = 'manual' THEN 0 WHEN source = 'seed' THEN 1 ELSE 2 END ASC, model_pattern ASC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := make([]domain.ModelPrice, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toDomain())
	}
	return out, nil
}

func (s *Store) UpsertModelPrice(ctx context.Context, p *domain.ModelPrice) (*domain.ModelPrice, error) {
	if p == nil {
		return nil, fmt.Errorf("%w: nil model price", ErrInvalidArgument)
	}
	pattern := strings.TrimSpace(p.ModelPattern)
	if pattern == "" {
		return nil, fmt.Errorf("%w: model_pattern is required", ErrInvalidArgument)
	}
	vendor := strings.TrimSpace(p.Vendor)
	if vendor == "" {
		vendor = "default"
	}
	now := time.Now().UTC()
	id := strings.TrimSpace(p.ID)
	if id == "" {
		id = domain.NewID("mp")
	}
	row := modelPriceRow{
		ID:               id,
		ModelPattern:     pattern,
		Vendor:           vendor,
		InputPerMillion:  p.InputPerMillion,
		OutputPerMillion: p.OutputPerMillion,
		CacheReadRatio:   p.CacheReadRatio,
		CacheWriteRatio:  p.CacheWriteRatio,
		Source:           normalizeModelPriceSource(p.Source),
		UpdatedAt:        now,
	}

	_, err := s.db.NewInsert().
		Model(&row).
		On("CONFLICT (model_pattern) DO UPDATE").
		Set("vendor = EXCLUDED.vendor").
		Set("input_per_million = EXCLUDED.input_per_million").
		Set("output_per_million = EXCLUDED.output_per_million").
		Set("cache_read_ratio = EXCLUDED.cache_read_ratio").
		Set("cache_write_ratio = EXCLUDED.cache_write_ratio").
		Set("source = EXCLUDED.source").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}

	var saved modelPriceRow
	if err := s.db.NewSelect().Model(&saved).Where("model_pattern = ?", pattern).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := saved.toDomain()
	return &out, nil
}

// SyncCatalogModelPrices atomically reconciles catalog-sourced model prices while preserving
// any user-defined manual rules (source = 'manual') and wildcard seed rules (source = 'seed').
func (s *Store) SyncCatalogModelPrices(ctx context.Context, items []domain.ModelPrice) (upserted int, removed int, skippedManual int, err error) {
	const batchSize = 200
	now := time.Now().UTC()

	txErr := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		var existing []modelPriceRow
		if err := tx.NewSelect().Model(&existing).Scan(ctx); err != nil {
			return mapDBError(err)
		}

		byLower := make(map[string]modelPriceRow, len(existing))
		for _, r := range existing {
			byLower[strings.ToLower(strings.TrimSpace(r.ModelPattern))] = r
		}

		seenIncoming := make(map[string]bool, len(items))
		toUpsert := make([]modelPriceRow, 0, len(items))
		for _, item := range items {
			pattern := strings.TrimSpace(item.ModelPattern)
			if pattern == "" {
				continue
			}
			lower := strings.ToLower(pattern)
			if seenIncoming[lower] {
				continue
			}
			seenIncoming[lower] = true

			if cur, ok := byLower[lower]; ok {
				if normalizeModelPriceSource(cur.Source) == domain.ModelPriceSourceManual {
					skippedManual++
					continue
				}
				pattern = cur.ModelPattern
			}

			vendor := strings.TrimSpace(item.Vendor)
			if vendor == "" {
				vendor = "default"
			}
			id := ""
			if cur, ok := byLower[lower]; ok {
				id = cur.ID
			}
			if id == "" {
				id = domain.NewID("mp")
			}
			toUpsert = append(toUpsert, modelPriceRow{
				ID:               id,
				ModelPattern:     pattern,
				Vendor:           vendor,
				InputPerMillion:  item.InputPerMillion,
				OutputPerMillion: item.OutputPerMillion,
				CacheReadRatio:   item.CacheReadRatio,
				CacheWriteRatio:  item.CacheWriteRatio,
				Source:           domain.ModelPriceSourceCatalog,
				UpdatedAt:        now,
			})
		}

		for start := 0; start < len(toUpsert); start += batchSize {
			end := start + batchSize
			if end > len(toUpsert) {
				end = len(toUpsert)
			}
			chunk := toUpsert[start:end]
			_, err := tx.NewInsert().
				Model(&chunk).
				On("CONFLICT (model_pattern) DO UPDATE").
				Set("vendor = EXCLUDED.vendor").
				Set("input_per_million = EXCLUDED.input_per_million").
				Set("output_per_million = EXCLUDED.output_per_million").
				Set("cache_read_ratio = EXCLUDED.cache_read_ratio").
				Set("cache_write_ratio = EXCLUDED.cache_write_ratio").
				Set("source = EXCLUDED.source").
				Set("updated_at = EXCLUDED.updated_at").
				Exec(ctx)
			if err != nil {
				return mapDBError(err)
			}
		}
		upserted = len(toUpsert)

		var staleIDs []string
		for lower, cur := range byLower {
			if normalizeModelPriceSource(cur.Source) == domain.ModelPriceSourceCatalog && !seenIncoming[lower] {
				staleIDs = append(staleIDs, cur.ID)
			}
		}
		for start := 0; start < len(staleIDs); start += batchSize {
			end := start + batchSize
			if end > len(staleIDs) {
				end = len(staleIDs)
			}
			if _, err := tx.NewDelete().Model((*modelPriceRow)(nil)).Where("id IN (?)", bun.In(staleIDs[start:end])).Exec(ctx); err != nil {
				return mapDBError(err)
			}
		}
		removed = len(staleIDs)
		return nil
	})
	if txErr != nil {
		return 0, 0, 0, txErr
	}
	return upserted, removed, skippedManual, nil
}

func (s *Store) loadStoredModelPriceSync(ctx context.Context) (domain.ModelPriceSyncSettings, bool, error) {
	var row appSettingRow
	err := s.db.NewSelect().Model(&row).Where("key = ?", modelPriceSyncSettingKey).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.DefaultModelPriceSyncSettings(), false, nil
		}
		return domain.ModelPriceSyncSettings{}, false, mapDBError(err)
	}
	out := domain.DefaultModelPriceSyncSettings()
	if strings.TrimSpace(row.ValueJSON) != "" && row.ValueJSON != "{}" {
		if jErr := json.Unmarshal([]byte(row.ValueJSON), &out); jErr != nil {
			return domain.ModelPriceSyncSettings{}, false, fmt.Errorf("store: decode model price sync settings: %w", jErr)
		}
	}
	if strings.TrimSpace(out.CatalogURL) == "" {
		out.CatalogURL = domain.DefaultPricingCatalogURL
	}
	if out.IntervalMinutes < 15 {
		out.IntervalMinutes = domain.DefaultPricingCatalogIntervalMinutes
	} else if out.IntervalMinutes > 10080 {
		out.IntervalMinutes = 10080
	}
	return out, true, nil
}

func (s *Store) saveStoredModelPriceSync(ctx context.Context, cfg domain.ModelPriceSyncSettings) error {
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	row := appSettingRow{
		Key:       modelPriceSyncSettingKey,
		ValueJSON: string(b),
		UpdatedAt: time.Now().UTC(),
	}
	_, err = s.db.NewInsert().
		Model(&row).
		On("CONFLICT (key) DO UPDATE").
		Set("value_json = EXCLUDED.value_json").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return mapDBError(err)
}

func ValidateCatalogURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		u = domain.DefaultPricingCatalogURL
	}
	parsed, err := url.Parse(u)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("%w: catalogUrl 必须是有效的 http/https 地址", ErrInvalidArgument)
	}
	return u, nil
}

func (s *Store) GetModelPriceSyncSettings(ctx context.Context) (*domain.ModelPriceSyncSettings, error) {
	cfg, _, err := s.loadStoredModelPriceSync(ctx)
	if err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (s *Store) SaveModelPriceSyncSettings(ctx context.Context, in *domain.ModelPriceSyncSettings) (*domain.ModelPriceSyncSettings, error) {
	if in == nil {
		return nil, fmt.Errorf("%w: nil model price sync settings", ErrInvalidArgument)
	}
	validURL, err := ValidateCatalogURL(in.CatalogURL)
	if err != nil {
		return nil, err
	}
	interval := in.IntervalMinutes
	if interval <= 0 {
		interval = domain.DefaultPricingCatalogIntervalMinutes
	}
	if interval < 15 || interval > 10080 {
		return nil, fmt.Errorf("%w: intervalMinutes 必须在 15 到 10080 之间", ErrInvalidArgument)
	}
	cur, _, err := s.loadStoredModelPriceSync(ctx)
	if err != nil {
		return nil, err
	}
	cur.CatalogURL = validURL
	cur.AutoSyncEnabled = in.AutoSyncEnabled
	cur.IntervalMinutes = interval
	if err := s.saveStoredModelPriceSync(ctx, cur); err != nil {
		return nil, err
	}
	return &cur, nil
}

func (s *Store) UpdateModelPriceSyncState(ctx context.Context, state *domain.ModelPriceSyncSettings) (*domain.ModelPriceSyncSettings, error) {
	if state == nil {
		return nil, fmt.Errorf("%w: nil model price sync state", ErrInvalidArgument)
	}
	cur, _, err := s.loadStoredModelPriceSync(ctx)
	if err != nil {
		return nil, err
	}
	if state.LastSyncedAt != nil {
		t := state.LastSyncedAt.UTC()
		cur.LastSyncedAt = &t
	}
	cur.LastSyncStatus = strings.TrimSpace(state.LastSyncStatus)
	cur.LastSyncMessage = strings.TrimSpace(state.LastSyncMessage)
	if v := strings.TrimSpace(state.CatalogVersion); v != "" {
		cur.CatalogVersion = v
	}
	if r := strings.TrimSpace(state.CatalogRefreshedAt); r != "" {
		cur.CatalogRefreshedAt = r
	}
	if state.SyncedCount > 0 || state.LastSyncStatus == "ok" {
		cur.SyncedCount = state.SyncedCount
	}
	if err := s.saveStoredModelPriceSync(ctx, cur); err != nil {
		return nil, err
	}
	return &cur, nil
}

func (s *Store) DeleteModelPrice(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	res, err := s.db.NewDelete().Model((*modelPriceRow)(nil)).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// -----------------------------------------------------------------------------
// ClientKeys CRUD
// -----------------------------------------------------------------------------

func (s *Store) ListClientKeys(ctx context.Context) ([]domain.ClientKey, error) {
	var rows []clientKeyRow
	if err := s.db.NewSelect().Model(&rows).OrderExpr("created_at DESC, id DESC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := make([]domain.ClientKey, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toDomain())
	}
	return out, nil
}

func (s *Store) GetClientKey(ctx context.Context, id string) (*domain.ClientKey, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	var row clientKeyRow
	if err := s.db.NewSelect().Model(&row).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := row.toDomain()
	return &out, nil
}

func (s *Store) GetClientKeyByHash(ctx context.Context, tokenHash string) (*domain.ClientKey, error) {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash == "" {
		return nil, ErrNotFound
	}
	var row clientKeyRow
	if err := s.db.NewSelect().Model(&row).Where("token_hash = ?", tokenHash).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := row.toDomain()
	return &out, nil
}

// CreateClientKey generates a new downstream access key, persists only its SHA-256 hash and display prefix,
// and returns the created entity plus the one-time plaintext token.
func (s *Store) CreateClientKey(ctx context.Context, k *domain.ClientKey) (*domain.ClientKey, string, error) {
	if k == nil {
		return nil, "", fmt.Errorf("%w: nil client key", ErrInvalidArgument)
	}
	name := strings.TrimSpace(k.Name)
	if name == "" {
		return nil, "", fmt.Errorf("%w: name is required", ErrInvalidArgument)
	}

	var plaintext, prefix, hash string
	if strings.TrimSpace(k.TokenHash) == "" {
		var err error
		plaintext, prefix, hash, err = domain.GenerateClientToken()
		if err != nil {
			return nil, "", err
		}
	} else {
		hash = strings.TrimSpace(k.TokenHash)
		prefix = strings.TrimSpace(k.TokenPrefix)
		if prefix == "" {
			prefix = domain.ClientTokenPrefix + "..."
		}
	}

	now := time.Now().UTC()
	id := strings.TrimSpace(k.ID)
	if id == "" {
		id = domain.NewID("ck")
	}
	row := clientKeyRow{
		ID:                   id,
		Name:                 name,
		TokenHash:            hash,
		TokenPrefix:          prefix,
		AllowedGroupIDsJSON:  marshalJSONSlice(k.AllowedGroupIDs),
		DefaultGroupID:       strings.TrimSpace(k.DefaultGroupID),
		ModelAllowlistJSON:   marshalJSONSlice(k.ModelAllowlist),
		MaxConcurrency:       k.MaxConcurrency,
		RPMLimit:             clampNonNegative(k.RPMLimit),
		TPMLimit:             clampNonNegative(k.TPMLimit),
		Enabled:              k.Enabled,
		TotalRequests:        k.TotalRequests,
		TotalInputTokens:     k.TotalInputTokens,
		TotalOutputTokens:    k.TotalOutputTokens,
		TotalCacheReadTokens: k.TotalCacheReadTokens,
		LastUsedAt:           cloneTimePtr(k.LastUsedAt),
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if _, err := s.db.NewInsert().Model(&row).Exec(ctx); err != nil {
		return nil, "", mapDBError(err)
	}
	created := row.toDomain()
	return &created, plaintext, nil
}

func (s *Store) UpdateClientKey(ctx context.Context, k *domain.ClientKey) (*domain.ClientKey, error) {
	if k == nil || strings.TrimSpace(k.ID) == "" {
		return nil, fmt.Errorf("%w: client key id is required", ErrInvalidArgument)
	}
	name := strings.TrimSpace(k.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	row := clientKeyRow{
		ID:                  strings.TrimSpace(k.ID),
		Name:                name,
		AllowedGroupIDsJSON: marshalJSONSlice(k.AllowedGroupIDs),
		DefaultGroupID:      strings.TrimSpace(k.DefaultGroupID),
		ModelAllowlistJSON:  marshalJSONSlice(k.ModelAllowlist),
		MaxConcurrency:      k.MaxConcurrency,
		RPMLimit:            clampNonNegative(k.RPMLimit),
		TPMLimit:            clampNonNegative(k.TPMLimit),
		Enabled:             k.Enabled,
		UpdatedAt:           now,
	}
	res, err := s.db.NewUpdate().
		Model(&row).
		ExcludeColumn(
			"token_hash",
			"token_prefix",
			"total_requests",
			"total_input_tokens",
			"total_output_tokens",
			"total_cache_read_tokens",
			"last_used_at",
			"created_at",
		).
		WherePK().
		Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetClientKey(ctx, row.ID)
}

func (s *Store) DeleteClientKey(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	res, err := s.db.NewDelete().Model((*clientKeyRow)(nil)).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// IncrementClientKeyUsage atomically accumulates usage counters and last_used_at on a client key.
func (s *Store) IncrementClientKeyUsage(ctx context.Context, clientKeyID string, requests, inputTokens, outputTokens, cacheReadTokens int64, usedAt time.Time) error {
	clientKeyID = strings.TrimSpace(clientKeyID)
	if clientKeyID == "" {
		return nil
	}
	if usedAt.IsZero() {
		usedAt = time.Now().UTC()
	} else {
		usedAt = usedAt.UTC()
	}
	_, err := s.db.NewUpdate().
		Model((*clientKeyRow)(nil)).
		Set("total_requests = total_requests + ?", requests).
		Set("total_input_tokens = total_input_tokens + ?", inputTokens).
		Set("total_output_tokens = total_output_tokens + ?", outputTokens).
		Set("total_cache_read_tokens = total_cache_read_tokens + ?", cacheReadTokens).
		Set("last_used_at = ?", usedAt).
		Set("updated_at = ?", usedAt).
		Where("id = ?", clientKeyID).
		Exec(ctx)
	return mapDBError(err)
}

// -----------------------------------------------------------------------------
// RequestLogs CRUD, pagination, ring pruning (INV-STORE-02), and OverviewStats

func (s *Store) ListErrorRules(ctx context.Context) ([]domain.ErrorRule, error) {
	var rows []errorRuleRow
	if err := s.db.NewSelect().
		Model(&rows).
		OrderExpr("priority DESC, updated_at DESC, id ASC").
		Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := make([]domain.ErrorRule, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toDomain())
	}
	return out, nil
}

func (s *Store) GetErrorRule(ctx context.Context, id string) (*domain.ErrorRule, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	var row errorRuleRow
	if err := s.db.NewSelect().Model(&row).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	out := row.toDomain()
	return &out, nil
}

func (s *Store) CreateErrorRule(ctx context.Context, r *domain.ErrorRule) (*domain.ErrorRule, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil error rule", ErrInvalidArgument)
	}
	name := strings.TrimSpace(r.Name)
	action := domain.ErrorRuleAction(strings.TrimSpace(string(r.Action)))
	if name == "" || !isValidErrorRuleAction(action) {
		return nil, fmt.Errorf("%w: name and valid action are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	id := strings.TrimSpace(r.ID)
	if id == "" {
		id = domain.NewID("er")
	}
	row := errorRuleRow{
		ID:                 id,
		Name:               name,
		Priority:           r.Priority,
		Enabled:            r.Enabled,
		ScopeProtocol:      strings.TrimSpace(string(r.ScopeProtocol)),
		ScopeUpstreamID:    strings.TrimSpace(r.ScopeUpstreamID),
		StatusCodesJSON:    marshalIntSlice(r.StatusCodes),
		KeywordPattern:     strings.TrimSpace(r.KeywordPattern),
		Action:             string(action),
		OverrideStatusCode: clampNonNegative(r.OverrideStatusCode),
		CooldownSeconds:    clampNonNegative(r.CooldownSeconds),
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if _, err := s.db.NewInsert().Model(&row).Exec(ctx); err != nil {
		return nil, mapDBError(err)
	}
	return s.GetErrorRule(ctx, row.ID)
}

func (s *Store) UpdateErrorRule(ctx context.Context, r *domain.ErrorRule) (*domain.ErrorRule, error) {
	if r == nil || strings.TrimSpace(r.ID) == "" {
		return nil, fmt.Errorf("%w: error rule id is required", ErrInvalidArgument)
	}
	name := strings.TrimSpace(r.Name)
	action := domain.ErrorRuleAction(strings.TrimSpace(string(r.Action)))
	if name == "" || !isValidErrorRuleAction(action) {
		return nil, fmt.Errorf("%w: name and valid action are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	row := errorRuleRow{
		ID:                 strings.TrimSpace(r.ID),
		Name:               name,
		Priority:           r.Priority,
		Enabled:            r.Enabled,
		ScopeProtocol:      strings.TrimSpace(string(r.ScopeProtocol)),
		ScopeUpstreamID:    strings.TrimSpace(r.ScopeUpstreamID),
		StatusCodesJSON:    marshalIntSlice(r.StatusCodes),
		KeywordPattern:     strings.TrimSpace(r.KeywordPattern),
		Action:             string(action),
		OverrideStatusCode: clampNonNegative(r.OverrideStatusCode),
		CooldownSeconds:    clampNonNegative(r.CooldownSeconds),
		UpdatedAt:          now,
	}
	res, err := s.db.NewUpdate().
		Model(&row).
		ExcludeColumn("created_at").
		WherePK().
		Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetErrorRule(ctx, row.ID)
}

func (s *Store) DeleteErrorRule(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	res, err := s.db.NewDelete().Model((*errorRuleRow)(nil)).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// -----------------------------------------------------------------------------
// Runtime Checkpoints (Zstd compressed)

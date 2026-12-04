package store

import (
	"context"
	"fmt"
	"github.com/yreidev/vernier/internal/domain"
	"strings"
	"time"
)

func (s *Store) ListModelPrices(ctx context.Context) ([]domain.ModelPrice, error) {
	var rows []modelPriceRow
	if err := s.db.NewSelect().Model(&rows).OrderExpr("model_pattern ASC").Scan(ctx); err != nil {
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

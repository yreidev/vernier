package store

import (
	"context"
	"fmt"
	"github.com/uptrace/bun"
	"github.com/yreidev/vernier/internal/domain"
	"strings"
	"time"
)

func (s *Store) ListUpstreams(ctx context.Context) ([]domain.Upstream, error) {
	var rows []upstreamRow
	if err := s.db.NewSelect().Model(&rows).OrderExpr("created_at ASC, id ASC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	keys, err := s.ListUpstreamKeys(ctx, "")
	if err != nil {
		return nil, err
	}
	keysByUpstream := make(map[string][]domain.UpstreamKey, len(rows))
	for _, k := range keys {
		keysByUpstream[k.UpstreamID] = append(keysByUpstream[k.UpstreamID], k)
	}

	out := make([]domain.Upstream, 0, len(rows))
	for _, r := range rows {
		u, err := r.toDomain(s.cipher, keysByUpstream[r.ID])
		if err != nil {
			return nil, fmt.Errorf("store: decrypt upstream %s: %w", r.ID, err)
		}
		out = append(out, u)
	}
	return out, nil
}

func (s *Store) GetUpstream(ctx context.Context, id string) (*domain.Upstream, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	var row upstreamRow
	if err := s.db.NewSelect().Model(&row).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	keys, err := s.ListUpstreamKeys(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	u, err := row.toDomain(s.cipher, keys)
	if err != nil {
		return nil, fmt.Errorf("store: decrypt upstream %s: %w", row.ID, err)
	}
	return &u, nil
}

func (s *Store) CreateUpstream(ctx context.Context, u *domain.Upstream) (*domain.Upstream, error) {
	if u == nil {
		return nil, fmt.Errorf("%w: nil upstream", ErrInvalidArgument)
	}
	name := strings.TrimSpace(u.Name)
	baseURL := strings.TrimRight(strings.TrimSpace(u.BaseURL), "/")
	if name == "" || baseURL == "" || strings.TrimSpace(string(u.Protocol)) == "" {
		return nil, fmt.Errorf("%w: name, protocol, and base_url are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	id := strings.TrimSpace(u.ID)
	if id == "" {
		id = domain.NewID("up")
	}
	row, err := upstreamRowFromDomain(s.cipher, *u, id, name, baseURL, true, now, now)
	if err != nil {
		return nil, err
	}
	if _, err := s.db.NewInsert().Model(&row).Exec(ctx); err != nil {
		return nil, mapDBError(err)
	}
	created, err := row.toDomain(s.cipher, nil)
	if err != nil {
		return nil, err
	}
	return &created, nil
}

func (s *Store) UpdateUpstream(ctx context.Context, u *domain.Upstream) (*domain.Upstream, error) {
	if u == nil || strings.TrimSpace(u.ID) == "" {
		return nil, fmt.Errorf("%w: upstream id is required", ErrInvalidArgument)
	}
	name := strings.TrimSpace(u.Name)
	baseURL := strings.TrimRight(strings.TrimSpace(u.BaseURL), "/")
	if name == "" || baseURL == "" || strings.TrimSpace(string(u.Protocol)) == "" {
		return nil, fmt.Errorf("%w: name, protocol, and base_url are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	row, err := upstreamRowFromDomain(s.cipher, *u, strings.TrimSpace(u.ID), name, baseURL, false, u.CreatedAt, now)
	if err != nil {
		return nil, err
	}

	exclude := []string{"created_at", "balance_snapshot_json"}
	if u.ClearMgmtToken {
		row.MgmtTokenCiphertext = ""
		row.MgmtTokenHint = ""
	} else if strings.TrimSpace(u.MgmtTokenPlain) == "" {
		exclude = append(exclude, "mgmt_token_ciphertext", "mgmt_token_hint")
	}
	if isZeroSyncConfig(u.SyncConfig) {
		exclude = append(exclude, "sync_config_json")
	}
	if !u.BalanceConfigSet && isZeroBalanceConfig(u.BalanceConfig) {
		exclude = append(exclude, "balance_config_json")
	}

	res, err := s.db.NewUpdate().
		Model(&row).
		ExcludeColumn(exclude...).
		WherePK().
		Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetUpstream(ctx, row.ID)
}

func (s *Store) UpdateUpstreamMgmtAuthAndSync(ctx context.Context, upstreamID string, mgmtUserID string, mgmtTokenPlain string, syncCfg *domain.UpstreamSyncConfig) (*domain.Upstream, error) {
	upstreamID = strings.TrimSpace(upstreamID)
	if upstreamID == "" {
		return nil, ErrNotFound
	}

	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		var row upstreamRow
		if err := tx.NewSelect().Model(&row).Where("id = ?", upstreamID).Scan(ctx); err != nil {
			return mapDBError(err)
		}

		q := tx.NewUpdate().
			Model((*upstreamRow)(nil)).
			Set("updated_at = ?", time.Now().UTC()).
			Where("id = ?", upstreamID)

		if trimmedUser := strings.TrimSpace(mgmtUserID); trimmedUser != "" {
			q = q.Set("mgmt_user_id = ?", trimmedUser)
		}
		if trimmedToken := strings.TrimSpace(mgmtTokenPlain); trimmedToken != "" {
			ciphertext, err := s.cipher.Encrypt(trimmedToken)
			if err != nil {
				return err
			}
			hint := domain.MaskSecret(trimmedToken)
			q = q.Set("mgmt_token_ciphertext = ?", ciphertext).
				Set("mgmt_token_hint = ?", hint)
			curType := strings.TrimSpace(row.UpstreamType)
			if curType == "" || curType == string(domain.UpstreamTypeAuto) {
				q = q.Set("upstream_type = ?", string(domain.UpstreamTypeNewAPI))
			}
		}
		if syncCfg != nil {
			q = q.Set("sync_config_json = ?", marshalSyncConfig(*syncCfg, false))
		}

		if _, err := q.Exec(ctx); err != nil {
			return mapDBError(err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetUpstream(ctx, upstreamID)
}

func (s *Store) UpdateUpstreamSupportedModels(ctx context.Context, id string, models []string) (*domain.Upstream, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	res, err := s.db.NewUpdate().
		Model((*upstreamRow)(nil)).
		Set("supported_models_json = ?", marshalJSONSlice(models)).
		Set("updated_at = ?", now).
		Where("id = ?", id).
		Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetUpstream(ctx, id)
}

func (s *Store) DeleteUpstream(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	res, err := s.db.NewDelete().Model((*upstreamRow)(nil)).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// -----------------------------------------------------------------------------
// UpstreamKeys CRUD (AES-256-GCM encrypted at rest, INV-STORE-01)
// -----------------------------------------------------------------------------

func (s *Store) ListUpstreamKeys(ctx context.Context, upstreamID string) ([]domain.UpstreamKey, error) {
	var rows []upstreamKeyRow
	trimmedUpstreamID := strings.TrimSpace(upstreamID)
	q := s.db.NewSelect().Model(&rows).OrderExpr("created_at ASC, id ASC")
	if trimmedUpstreamID != "" {
		q = q.Where("upstream_id = ?", trimmedUpstreamID)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	if len(rows) == 0 {
		return []domain.UpstreamKey{}, nil
	}

	var gkRows []groupKeyRow
	gkQuery := s.db.NewSelect().Model(&gkRows).OrderExpr("upstream_key_id ASC, group_id ASC")
	if trimmedUpstreamID != "" {
		keyIDs := make([]string, 0, len(rows))
		for _, r := range rows {
			keyIDs = append(keyIDs, r.ID)
		}
		gkQuery = gkQuery.Where("upstream_key_id IN (?)", bun.In(keyIDs))
	}
	if err := gkQuery.Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	groupsByKey := make(map[string][]string, len(rows))
	for _, gk := range gkRows {
		groupsByKey[gk.UpstreamKeyID] = append(groupsByKey[gk.UpstreamKeyID], gk.GroupID)
	}

	out := make([]domain.UpstreamKey, 0, len(rows))
	for _, r := range rows {
		k, err := r.toDomain(s.cipher, groupsByKey[r.ID])
		if err != nil {
			return nil, fmt.Errorf("store: decrypt upstream key %s: %w", r.ID, err)
		}
		out = append(out, k)
	}
	return out, nil
}

func (s *Store) GetUpstreamKey(ctx context.Context, keyID string) (*domain.UpstreamKey, error) {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return nil, ErrNotFound
	}
	var row upstreamKeyRow
	if err := s.db.NewSelect().Model(&row).Where("id = ?", keyID).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	var gkRows []groupKeyRow
	if err := s.db.NewSelect().
		Model(&gkRows).
		Where("upstream_key_id = ?", row.ID).
		OrderExpr("group_id ASC").
		Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	groupIDs := make([]string, 0, len(gkRows))
	for _, gk := range gkRows {
		groupIDs = append(groupIDs, gk.GroupID)
	}

	k, err := row.toDomain(s.cipher, groupIDs)
	if err != nil {
		return nil, fmt.Errorf("store: decrypt upstream key %s: %w", row.ID, err)
	}
	return &k, nil
}

func (s *Store) CreateUpstreamKey(ctx context.Context, k *domain.UpstreamKey) (*domain.UpstreamKey, error) {
	if k == nil {
		return nil, fmt.Errorf("%w: nil upstream key", ErrInvalidArgument)
	}
	upstreamID := strings.TrimSpace(k.UpstreamID)
	name := strings.TrimSpace(k.Name)
	secret := k.SecretPlain
	if upstreamID == "" || name == "" || secret == "" {
		return nil, fmt.Errorf("%w: upstream_id, name, and secret are required", ErrInvalidArgument)
	}

	ciphertext, err := s.cipher.Encrypt(secret)
	if err != nil {
		return nil, err
	}
	hint := domain.MaskSecret(secret)

	now := time.Now().UTC()
	id := strings.TrimSpace(k.ID)
	if id == "" {
		id = domain.NewID("uk")
	}
	groupMult := k.GroupMultiplier
	if groupMult <= 0 {
		groupMult = 1.0
	}
	row := upstreamKeyRow{
		ID:                       id,
		UpstreamID:               upstreamID,
		Name:                     name,
		SecretCiphertext:         ciphertext,
		SecretHint:               hint,
		MaxConcurrency:           k.MaxConcurrency,
		RPMLimit:                 clampNonNegative(k.RPMLimit),
		TPMLimit:                 clampNonNegative(k.TPMLimit),
		PriorityOverride:         cloneIntPtr(k.PriorityOverride),
		WeightOverride:           cloneIntPtr(k.WeightOverride),
		GroupMultiplier:          groupMult,
		ModelAllowlistJSON:       marshalJSONSlice(k.ModelAllowlist),
		ModelSyncExclusionsJSON:  marshalJSONSlice(k.ModelSyncExclusions),
		DisabledCapabilitiesJSON: marshalCapabilities(k.DisabledCapabilities),
		UpstreamGroup:            strings.TrimSpace(k.UpstreamGroup),
		ManagedSource:            strings.TrimSpace(k.ManagedSource),
		ManagedTokenID:           k.ManagedTokenID,
		RatioSource:              strings.TrimSpace(k.RatioSource),
		RatioSyncedAt:            cloneTimePtr(k.RatioSyncedAt),
		Enabled:                  k.Enabled,
		CreatedAt:                now,
		UpdatedAt:                now,
	}

	groupIDs := normalizeGroupIDs(k.GroupIDs)
	err = s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewInsert().Model(&row).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		if len(groupIDs) > 0 {
			if err := replaceKeyGroupsTx(ctx, tx, row.ID, groupIDs); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetUpstreamKey(ctx, row.ID)
}

func (s *Store) UpdateUpstreamKey(ctx context.Context, k *domain.UpstreamKey) (*domain.UpstreamKey, error) {
	if k == nil || strings.TrimSpace(k.ID) == "" {
		return nil, fmt.Errorf("%w: upstream key id is required", ErrInvalidArgument)
	}
	name := strings.TrimSpace(k.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	groupMult := k.GroupMultiplier
	if groupMult <= 0 {
		groupMult = 1.0
	}
	row := upstreamKeyRow{
		ID:                       strings.TrimSpace(k.ID),
		Name:                     name,
		MaxConcurrency:           k.MaxConcurrency,
		RPMLimit:                 clampNonNegative(k.RPMLimit),
		TPMLimit:                 clampNonNegative(k.TPMLimit),
		PriorityOverride:         cloneIntPtr(k.PriorityOverride),
		WeightOverride:           cloneIntPtr(k.WeightOverride),
		GroupMultiplier:          groupMult,
		ModelAllowlistJSON:       marshalJSONSlice(k.ModelAllowlist),
		ModelSyncExclusionsJSON:  marshalJSONSlice(k.ModelSyncExclusions),
		DisabledCapabilitiesJSON: marshalCapabilities(k.DisabledCapabilities),
		UpstreamGroup:            strings.TrimSpace(k.UpstreamGroup),
		ManagedSource:            strings.TrimSpace(k.ManagedSource),
		ManagedTokenID:           k.ManagedTokenID,
		RatioSource:              strings.TrimSpace(k.RatioSource),
		RatioSyncedAt:            cloneTimePtr(k.RatioSyncedAt),
		Enabled:                  k.Enabled,
		UpdatedAt:                now,
	}

	exclude := []string{"upstream_id", "created_at", "balance_snapshot_json"}
	if k.SecretPlain != "" {
		ciphertext, err := s.cipher.Encrypt(k.SecretPlain)
		if err != nil {
			return nil, err
		}
		row.SecretCiphertext = ciphertext
		row.SecretHint = domain.MaskSecret(k.SecretPlain)
	} else {
		exclude = append(exclude, "secret_ciphertext", "secret_hint")
	}

	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.NewUpdate().
			Model(&row).
			ExcludeColumn(exclude...).
			WherePK().
			Exec(ctx)
		if err != nil {
			return mapDBError(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if k.GroupIDsSet {
			if err := replaceKeyGroupsTx(ctx, tx, row.ID, k.GroupIDs); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetUpstreamKey(ctx, row.ID)
}

func (s *Store) ReplaceKeyGroups(ctx context.Context, keyID string, groupIDs []string) error {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return fmt.Errorf("%w: upstream key id is required", ErrInvalidArgument)
	}
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		exists, err := tx.NewSelect().Model((*upstreamKeyRow)(nil)).Where("id = ?", keyID).Exists(ctx)
		if err != nil {
			return mapDBError(err)
		}
		if !exists {
			return ErrNotFound
		}
		if err := replaceKeyGroupsTx(ctx, tx, keyID, groupIDs); err != nil {
			return err
		}
		if _, err := tx.NewUpdate().
			Model((*upstreamKeyRow)(nil)).
			Set("updated_at = ?", time.Now().UTC()).
			Where("id = ?", keyID).
			Exec(ctx); err != nil {
			return mapDBError(err)
		}
		return nil
	})
}

func (s *Store) UpdateUpstreamKeyRatio(ctx context.Context, keyID string, multiplier float64, upstreamGroup string, ratioSource string, syncedAt time.Time) (*domain.UpstreamKey, error) {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return nil, ErrNotFound
	}
	if syncedAt.IsZero() {
		syncedAt = time.Now().UTC()
	} else {
		syncedAt = syncedAt.UTC()
	}
	now := time.Now().UTC()

	if multiplier <= 0 {
		multiplier = 1.0
	}
	q := s.db.NewUpdate().
		Model((*upstreamKeyRow)(nil)).
		Set("group_multiplier = ?", multiplier).
		Set("ratio_source = ?", strings.TrimSpace(ratioSource)).
		Set("ratio_synced_at = ?", syncedAt).
		Set("updated_at = ?", now).
		Where("id = ?", keyID)
	if trimmedGroup := strings.TrimSpace(upstreamGroup); trimmedGroup != "" {
		q = q.Set("upstream_group = ?", trimmedGroup)
	}

	res, err := q.Exec(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetUpstreamKey(ctx, keyID)
}

func replaceKeyGroupsTx(ctx context.Context, tx bun.Tx, keyID string, groupIDs []string) error {
	targetIDs := normalizeGroupIDs(groupIDs)
	if len(targetIDs) == 0 {
		if _, err := tx.NewDelete().Model((*groupKeyRow)(nil)).Where("upstream_key_id = ?", keyID).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		return nil
	}

	var existing []groupKeyRow
	if err := tx.NewSelect().Model(&existing).Where("upstream_key_id = ?", keyID).Scan(ctx); err != nil {
		return mapDBError(err)
	}

	existingSet := make(map[string]struct{}, len(existing))
	for _, r := range existing {
		existingSet[r.GroupID] = struct{}{}
	}
	targetSet := make(map[string]struct{}, len(targetIDs))
	for _, gid := range targetIDs {
		targetSet[gid] = struct{}{}
	}

	var toRemove []string
	for _, r := range existing {
		if _, keep := targetSet[r.GroupID]; !keep {
			toRemove = append(toRemove, r.GroupID)
		}
	}
	if len(toRemove) > 0 {
		if _, err := tx.NewDelete().
			Model((*groupKeyRow)(nil)).
			Where("upstream_key_id = ?", keyID).
			Where("group_id IN (?)", bun.In(toRemove)).
			Exec(ctx); err != nil {
			return mapDBError(err)
		}
	}

	var toInsert []groupKeyRow
	for _, gid := range targetIDs {
		if _, exists := existingSet[gid]; !exists {
			toInsert = append(toInsert, groupKeyRow{
				GroupID:       gid,
				UpstreamKeyID: keyID,
			})
		}
	}
	if len(toInsert) > 0 {
		if _, err := tx.NewInsert().Model(&toInsert).Exec(ctx); err != nil {
			return mapDBError(err)
		}
	}
	return nil
}

func (s *Store) DeleteUpstreamKey(ctx context.Context, keyID string) error {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return ErrNotFound
	}
	res, err := s.db.NewDelete().Model((*upstreamKeyRow)(nil)).Where("id = ?", keyID).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// -----------------------------------------------------------------------------
// ModelPrices CRUD

func (s *Store) UpdateUpstreamBalanceSnapshot(ctx context.Context, upstreamID string, snap *domain.BalanceSnapshot) error {
	upstreamID = strings.TrimSpace(upstreamID)
	if upstreamID == "" {
		return ErrNotFound
	}
	res, err := s.db.NewUpdate().
		Model((*upstreamRow)(nil)).
		Set("balance_snapshot_json = ?", marshalBalanceSnapshot(snap)).
		Where("id = ?", upstreamID).
		Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateUpstreamKeyBalanceSnapshot(ctx context.Context, keyID string, snap *domain.BalanceSnapshot) error {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return ErrNotFound
	}
	res, err := s.db.NewUpdate().
		Model((*upstreamKeyRow)(nil)).
		Set("balance_snapshot_json = ?", marshalBalanceSnapshot(snap)).
		Where("id = ?", keyID).
		Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SetUpstreamKeyEnabled(ctx context.Context, keyID string, enabled bool) error {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return ErrNotFound
	}
	res, err := s.db.NewUpdate().
		Model((*upstreamKeyRow)(nil)).
		Set("enabled = ?", enabled).
		Set("updated_at = ?", time.Now().UTC()).
		Where("id = ?", keyID).
		Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

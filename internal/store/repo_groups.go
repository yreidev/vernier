package store

import (
	"context"
	"fmt"
	"github.com/uptrace/bun"
	"github.com/yreidev/vernier/internal/domain"
	"strings"
	"time"
)

func (s *Store) ListRouteGroups(ctx context.Context) ([]domain.RouteGroup, error) {
	var rows []routeGroupRow
	if err := s.db.NewSelect().Model(&rows).OrderExpr("created_at ASC, id ASC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	var bindingRows []groupUpstreamRow
	if err := s.db.NewSelect().Model(&bindingRows).OrderExpr("group_id ASC, upstream_id ASC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	var keyBindingRows []groupKeyRow
	if err := s.db.NewSelect().Model(&keyBindingRows).OrderExpr("group_id ASC, upstream_key_id ASC").Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}

	bindingsByGroup := make(map[string][]domain.GroupUpstreamBinding, len(rows))
	for _, b := range bindingRows {
		bindingsByGroup[b.GroupID] = append(bindingsByGroup[b.GroupID], b.toDomain())
	}

	keyBindingsByGroup := make(map[string][]domain.GroupKeyBinding, len(rows))
	for _, kb := range keyBindingRows {
		keyBindingsByGroup[kb.GroupID] = append(keyBindingsByGroup[kb.GroupID], kb.toDomain())
	}

	out := make([]domain.RouteGroup, 0, len(rows))
	for _, r := range rows {
		g := r.toDomain(bindingsByGroup[r.ID], keyBindingsByGroup[r.ID])
		out = append(out, g)
	}
	return out, nil
}

func (s *Store) GetRouteGroup(ctx context.Context, idOrSlug string) (*domain.RouteGroup, error) {
	idOrSlug = strings.TrimSpace(idOrSlug)
	if idOrSlug == "" {
		return nil, ErrNotFound
	}
	var row routeGroupRow
	err := s.db.NewSelect().
		Model(&row).
		Where("id = ? OR slug = ?", idOrSlug, idOrSlug).
		Limit(1).
		Scan(ctx)
	if err != nil {
		return nil, mapDBError(err)
	}

	var bindingRows []groupUpstreamRow
	if err := s.db.NewSelect().
		Model(&bindingRows).
		Where("group_id = ?", row.ID).
		OrderExpr("upstream_id ASC").
		Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	bindings := make([]domain.GroupUpstreamBinding, 0, len(bindingRows))
	for _, b := range bindingRows {
		bindings = append(bindings, b.toDomain())
	}

	var keyBindingRows []groupKeyRow
	if err := s.db.NewSelect().
		Model(&keyBindingRows).
		Where("group_id = ?", row.ID).
		OrderExpr("upstream_key_id ASC").
		Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	keyBindings := make([]domain.GroupKeyBinding, 0, len(keyBindingRows))
	for _, kb := range keyBindingRows {
		keyBindings = append(keyBindings, kb.toDomain())
	}

	g := row.toDomain(bindings, keyBindings)
	return &g, nil
}

func (s *Store) CreateRouteGroup(ctx context.Context, g *domain.RouteGroup) (*domain.RouteGroup, error) {
	if g == nil {
		return nil, fmt.Errorf("%w: nil route group", ErrInvalidArgument)
	}
	slug := strings.TrimSpace(g.Slug)
	name := strings.TrimSpace(g.Name)
	if slug == "" || name == "" {
		return nil, fmt.Errorf("%w: slug and name are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	id := strings.TrimSpace(g.ID)
	if id == "" {
		id = domain.NewID("grp")
	}
	row := routeGroupRowFromDomain(*g, id, slug, name, true, now, now)

	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewInsert().Model(&row).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		if err := insertGroupBindingsTx(ctx, tx, row.ID, g.Bindings); err != nil {
			return err
		}
		if len(g.KeyBindings) > 0 {
			if err := insertGroupKeyBindingsTx(ctx, tx, row.ID, g.KeyBindings); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetRouteGroup(ctx, row.ID)
}

func (s *Store) UpdateRouteGroup(ctx context.Context, g *domain.RouteGroup) (*domain.RouteGroup, error) {
	if g == nil || strings.TrimSpace(g.ID) == "" {
		return nil, fmt.Errorf("%w: route group id is required", ErrInvalidArgument)
	}
	slug := strings.TrimSpace(g.Slug)
	name := strings.TrimSpace(g.Name)
	if slug == "" || name == "" {
		return nil, fmt.Errorf("%w: slug and name are required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	row := routeGroupRowFromDomain(*g, strings.TrimSpace(g.ID), slug, name, false, g.CreatedAt, now)

	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.NewUpdate().
			Model(&row).
			ExcludeColumn("created_at").
			WherePK().
			Exec(ctx)
		if err != nil {
			return mapDBError(err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		if _, err := tx.NewDelete().Model((*groupUpstreamRow)(nil)).Where("group_id = ?", row.ID).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		if err := insertGroupBindingsTx(ctx, tx, row.ID, g.Bindings); err != nil {
			return err
		}
		if g.KeyBindingsSet {
			if _, err := tx.NewDelete().Model((*groupKeyRow)(nil)).Where("group_id = ?", row.ID).Exec(ctx); err != nil {
				return mapDBError(err)
			}
			if err := insertGroupKeyBindingsTx(ctx, tx, row.ID, g.KeyBindings); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetRouteGroup(ctx, row.ID)
}

func (s *Store) ReplaceGroupBindings(ctx context.Context, groupID string, bindings []domain.GroupUpstreamBinding) error {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return fmt.Errorf("%w: group id is required", ErrInvalidArgument)
	}
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		exists, err := tx.NewSelect().Model((*routeGroupRow)(nil)).Where("id = ?", groupID).Exists(ctx)
		if err != nil {
			return mapDBError(err)
		}
		if !exists {
			return ErrNotFound
		}
		if _, err := tx.NewDelete().Model((*groupUpstreamRow)(nil)).Where("group_id = ?", groupID).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		return insertGroupBindingsTx(ctx, tx, groupID, bindings)
	})
}

func (s *Store) ReplaceGroupKeyBindings(ctx context.Context, groupID string, bindings []domain.GroupKeyBinding) error {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return fmt.Errorf("%w: group id is required", ErrInvalidArgument)
	}
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		exists, err := tx.NewSelect().Model((*routeGroupRow)(nil)).Where("id = ?", groupID).Exists(ctx)
		if err != nil {
			return mapDBError(err)
		}
		if !exists {
			return ErrNotFound
		}
		if _, err := tx.NewDelete().Model((*groupKeyRow)(nil)).Where("group_id = ?", groupID).Exec(ctx); err != nil {
			return mapDBError(err)
		}
		return insertGroupKeyBindingsTx(ctx, tx, groupID, bindings)
	})
}

func (s *Store) DeleteRouteGroup(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	var row routeGroupRow
	err := s.db.NewSelect().Model(&row).Column("id", "slug").Where("id = ?", id).Scan(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if row.Slug == "default" {
		return ErrCannotDeleteDefaultGroup
	}
	res, err := s.db.NewDelete().Model((*routeGroupRow)(nil)).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return mapDBError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func insertGroupBindingsTx(ctx context.Context, tx bun.Tx, groupID string, bindings []domain.GroupUpstreamBinding) error {
	if len(bindings) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(bindings))
	rows := make([]groupUpstreamRow, 0, len(bindings))
	for _, b := range bindings {
		uid := strings.TrimSpace(b.UpstreamID)
		if uid == "" {
			continue
		}
		if _, dup := seen[uid]; dup {
			continue
		}
		seen[uid] = struct{}{}
		rows = append(rows, groupUpstreamRow{
			GroupID:             groupID,
			UpstreamID:          uid,
			PriorityOverride:    cloneIntPtr(b.PriorityOverride),
			WeightOverride:      cloneIntPtr(b.WeightOverride),
			ModelRewritesJSON:   marshalJSONMap(b.ModelRewrites),
			ParamOverridesJSON:  marshalJSONAnyMap(b.ParamOverrides),
			ParamDeletesJSON:    marshalJSONSlice(normalizeOrderedStrings(b.ParamDeletes)),
			HeaderOverridesJSON: marshalJSONMap(b.HeaderOverrides),
			HeaderDeletesJSON:   marshalJSONSlice(normalizeOrderedStrings(b.HeaderDeletes)),
		})
	}
	if len(rows) == 0 {
		return nil
	}
	if _, err := tx.NewInsert().Model(&rows).Exec(ctx); err != nil {
		return mapDBError(err)
	}
	return nil
}

func insertGroupKeyBindingsTx(ctx context.Context, tx bun.Tx, groupID string, bindings []domain.GroupKeyBinding) error {
	if len(bindings) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(bindings))
	rows := make([]groupKeyRow, 0, len(bindings))
	for _, kb := range bindings {
		kid := strings.TrimSpace(kb.UpstreamKeyID)
		if kid == "" {
			continue
		}
		if _, dup := seen[kid]; dup {
			continue
		}
		seen[kid] = struct{}{}
		rows = append(rows, groupKeyRow{
			GroupID:          groupID,
			UpstreamKeyID:    kid,
			PriorityOverride: cloneIntPtr(kb.PriorityOverride),
			WeightOverride:   cloneIntPtr(kb.WeightOverride),
		})
	}
	if len(rows) == 0 {
		return nil
	}
	if _, err := tx.NewInsert().Model(&rows).Exec(ctx); err != nil {
		return mapDBError(err)
	}
	return nil
}

// -----------------------------------------------------------------------------
// Upstreams CRUD

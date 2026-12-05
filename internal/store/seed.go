package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

const DefaultGroupID = "grp_default"

// DefaultModelPrices returns the built-in reference pricing catalog seeded on first boot.
func DefaultModelPrices() []domain.ModelPrice {
	return []domain.ModelPrice{
		// Anthropic (cache read 0.1x, cache write 1.25x)
		{
			ModelPattern:     "claude-opus-4*",
			Vendor:           "anthropic",
			InputPerMillion:  15.0,
			OutputPerMillion: 75.0,
			CacheReadRatio:   0.1,
			CacheWriteRatio:  1.25,
		},
		{
			ModelPattern:     "claude-sonnet-4*",
			Vendor:           "anthropic",
			InputPerMillion:  3.0,
			OutputPerMillion: 15.0,
			CacheReadRatio:   0.1,
			CacheWriteRatio:  1.25,
		},
		{
			ModelPattern:     "claude-haiku-4*",
			Vendor:           "anthropic",
			InputPerMillion:  0.8,
			OutputPerMillion: 4.0,
			CacheReadRatio:   0.1,
			CacheWriteRatio:  1.25,
		},
		// OpenAI (cache read 0.5x, cache write 1.0x)
		{
			ModelPattern:     "gpt-5*",
			Vendor:           "openai",
			InputPerMillion:  1.25,
			OutputPerMillion: 10.0,
			CacheReadRatio:   0.5,
			CacheWriteRatio:  1.0,
		},
		{
			ModelPattern:     "gpt-4.1*",
			Vendor:           "openai",
			InputPerMillion:  2.0,
			OutputPerMillion: 8.0,
			CacheReadRatio:   0.5,
			CacheWriteRatio:  1.0,
		},
		{
			ModelPattern:     "o3*",
			Vendor:           "openai",
			InputPerMillion:  2.0,
			OutputPerMillion: 8.0,
			CacheReadRatio:   0.5,
			CacheWriteRatio:  1.0,
		},
		{
			ModelPattern:     "o4-mini*",
			Vendor:           "openai",
			InputPerMillion:  1.1,
			OutputPerMillion: 4.4,
			CacheReadRatio:   0.5,
			CacheWriteRatio:  1.0,
		},
		// Gemini (cache read 0.25x, cache write 1.0x)
		{
			ModelPattern:     "gemini-2.5-pro*",
			Vendor:           "gemini",
			InputPerMillion:  1.25,
			OutputPerMillion: 10.0,
			CacheReadRatio:   0.25,
			CacheWriteRatio:  1.0,
		},
		{
			ModelPattern:     "gemini-2.5-flash*",
			Vendor:           "gemini",
			InputPerMillion:  0.15,
			OutputPerMillion: 0.60,
			CacheReadRatio:   0.25,
			CacheWriteRatio:  1.0,
		},
	}
}

// DefaultErrorRules returns the built-in practical error governance rules seeded on first boot.
func DefaultErrorRules() []domain.ErrorRule {
	return []domain.ErrorRule{
		{
			ID:             "er_default_content_policy",
			Name:           "内容安全风控原样透传",
			Priority:       200,
			Enabled:        true,
			StatusCodes:    []int{400},
			KeywordPattern: "content_policy_violation",
			Action:         domain.ErrorActionPassthroughStop,
		},
		{
			ID:             "er_default_context_exceeded",
			Name:           "上下文超限触发大窗口兜底",
			Priority:       190,
			Enabled:        true,
			StatusCodes:    []int{400},
			KeywordPattern: "context_length_exceeded",
			Action:         domain.ErrorActionContextExceeded,
		},
	}
}

// SeedDefaults seeds the default route group if route_groups is empty,
// mainstream model reference prices if model_prices is empty,
// and practical default error rules if error_rules is empty.
func (s *Store) SeedDefaults(ctx context.Context) error {
	now := time.Now().UTC()

	groupCount, err := s.db.NewSelect().Model((*routeGroupRow)(nil)).Count(ctx)
	if err != nil {
		return fmt.Errorf("store: count route_groups: %w", err)
	}
	if groupCount == 0 {
		row := routeGroupRow{
			ID:                    DefaultGroupID,
			Slug:                  "default",
			Name:                  "Default",
			Description:           "Default route group",
			RoutingStrategy:       string(domain.StrategyAutoCost),
			AllowCrossProtocol:    true,
			HedgeEnabled:          false,
			FirstContentTimeoutMs: 15000,
			MaxSwitches:           3,
			OutlierMaxEjectionPct: 10,
			StickyEnabled:         true,
			ModelAllowlistJSON:    "[]",
			FallbackGroupIDsJSON:  "[]",
			ModelFallbacksJSON:    "{}",
			ContextFallbacksJSON:  "{}",
			QueuePolicy:           string(domain.QueuePolicyBlock),
			QueueMaxSize:          128,
			QueueTimeoutMs:        2000,
			StickyWaitMs:          1500,
			Enabled:               true,
			CreatedAt:             now,
			UpdatedAt:             now,
		}
		if _, err := s.db.NewInsert().Model(&row).On("CONFLICT (slug) DO NOTHING").Exec(ctx); err != nil {
			return fmt.Errorf("store: seed default route group: %w", err)
		}
	}

	priceCount, err := s.db.NewSelect().Model((*modelPriceRow)(nil)).Count(ctx)
	if err != nil {
		return fmt.Errorf("store: count model_prices: %w", err)
	}
	if priceCount == 0 {
		defaults := DefaultModelPrices()
		rows := make([]modelPriceRow, 0, len(defaults))
		for _, p := range defaults {
			rows = append(rows, modelPriceRow{
				ID:               domain.NewID("mp"),
				ModelPattern:     p.ModelPattern,
				Vendor:           p.Vendor,
				InputPerMillion:  p.InputPerMillion,
				OutputPerMillion: p.OutputPerMillion,
				CacheReadRatio:   p.CacheReadRatio,
				CacheWriteRatio:  p.CacheWriteRatio,
				Source:           domain.ModelPriceSourceSeed,
				UpdatedAt:        now,
			})
		}
		if _, err := s.db.NewInsert().Model(&rows).On("CONFLICT (model_pattern) DO NOTHING").Exec(ctx); err != nil {
			return fmt.Errorf("store: seed default model prices: %w", err)
		}
	}

	ruleCount, err := s.db.NewSelect().Model((*errorRuleRow)(nil)).Count(ctx)
	if err != nil {
		return fmt.Errorf("store: count error_rules: %w", err)
	}
	if ruleCount == 0 {
		defaults := DefaultErrorRules()
		rows := make([]errorRuleRow, 0, len(defaults))
		for _, r := range defaults {
			id := strings.TrimSpace(r.ID)
			if id == "" {
				id = domain.NewID("er")
			}
			rows = append(rows, errorRuleRow{
				ID:                 id,
				Name:               r.Name,
				Priority:           r.Priority,
				Enabled:            r.Enabled,
				ScopeProtocol:      string(r.ScopeProtocol),
				ScopeUpstreamID:    r.ScopeUpstreamID,
				StatusCodesJSON:    marshalIntSlice(r.StatusCodes),
				KeywordPattern:     r.KeywordPattern,
				Action:             string(r.Action),
				OverrideStatusCode: clampNonNegative(r.OverrideStatusCode),
				CooldownSeconds:    clampNonNegative(r.CooldownSeconds),
				CreatedAt:          now,
				UpdatedAt:          now,
			})
		}
		if _, err := s.db.NewInsert().Model(&rows).On("CONFLICT (id) DO NOTHING").Exec(ctx); err != nil {
			return fmt.Errorf("store: seed default error rules: %w", err)
		}
	}

	return nil
}

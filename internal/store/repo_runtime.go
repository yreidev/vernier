package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/yreidev/vernier/internal/domain"
	"strings"
	"time"
)

// SaveCheckpoint Zstd-compresses payload and atomically upserts it under key.
func (s *Store) SaveCheckpoint(ctx context.Context, key string, payload []byte) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("%w: checkpoint key is required", ErrInvalidArgument)
	}
	compressed := s.zstdEnc.EncodeAll(payload, make([]byte, 0, len(payload)))
	row := runtimeCheckpointRow{
		Key:         key,
		PayloadZstd: compressed,
		UpdatedAt:   time.Now().UTC(),
	}
	_, err := s.db.NewInsert().
		Model(&row).
		On("CONFLICT (key) DO UPDATE").
		Set("payload_zstd = EXCLUDED.payload_zstd").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return mapDBError(err)
}

// LoadCheckpoint loads and Zstd-decompresses the checkpoint stored under key.
func (s *Store) LoadCheckpoint(ctx context.Context, key string) ([]byte, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, ErrNotFound
	}
	var row runtimeCheckpointRow
	if err := s.db.NewSelect().Model(&row).Where("key = ?", key).Scan(ctx); err != nil {
		return nil, mapDBError(err)
	}
	plain, err := s.zstdDec.DecodeAll(row.PayloadZstd, nil)
	if err != nil {
		return nil, fmt.Errorf("store: decompress checkpoint %q: %w", key, err)
	}
	return plain, nil
}

// -----------------------------------------------------------------------------
// Conversion & utility helpers

const serverChanMaxSettingKey = "notify:serverchan_max"

func (s *Store) loadStoredServerChanMax(ctx context.Context) (storedServerChanMaxSettings, time.Time, bool, error) {
	var row appSettingRow
	err := s.db.NewSelect().Model(&row).Where("key = ?", serverChanMaxSettingKey).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return storedServerChanMaxSettings{}, time.Time{}, false, nil
		}
		return storedServerChanMaxSettings{}, time.Time{}, false, mapDBError(err)
	}
	var raw storedServerChanMaxSettings
	if strings.TrimSpace(row.ValueJSON) != "" && row.ValueJSON != "{}" {
		if jErr := json.Unmarshal([]byte(row.ValueJSON), &raw); jErr != nil {
			return storedServerChanMaxSettings{}, time.Time{}, false, fmt.Errorf("store: decode serverchan_max settings: %w", jErr)
		}
	}
	return raw, row.UpdatedAt.UTC(), true, nil
}

func (s *Store) saveStoredServerChanMax(ctx context.Context, raw storedServerChanMaxSettings, now time.Time) error {
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	row := appSettingRow{
		Key:       serverChanMaxSettingKey,
		ValueJSON: string(b),
		UpdatedAt: now.UTC(),
	}
	_, err = s.db.NewInsert().
		Model(&row).
		On("CONFLICT (key) DO UPDATE").
		Set("value_json = EXCLUDED.value_json").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return mapDBError(err)
}

func (s *Store) toServerChanMaxDomain(raw storedServerChanMaxSettings, updatedAt time.Time, envFallbackSendKey string) (domain.ServerChanMaxSettings, error) {
	out := domain.DefaultServerChanMaxSettings()
	out.Enabled = raw.Enabled
	out.Endpoint = strings.TrimRight(strings.TrimSpace(raw.Endpoint), "/")
	if raw.Tags != nil {
		out.Tags = append([]string(nil), raw.Tags...)
	}
	out.ConsoleURL = strings.TrimSpace(raw.ConsoleURL)
	if raw.ActionMotionEnabled != nil {
		out.ActionMotionEnabled = *raw.ActionMotionEnabled
	}
	if raw.RepeatCooldownMinutes > 0 {
		out.RepeatCooldownMinutes = raw.RepeatCooldownMinutes
	}
	if raw.NotifyOnBalanceLow != nil {
		out.NotifyOnBalanceLow = *raw.NotifyOnBalanceLow
	}
	if raw.NotifyOnBalanceEmpty != nil {
		out.NotifyOnBalanceEmpty = *raw.NotifyOnBalanceEmpty
	}
	if raw.NotifyOnBalanceError != nil {
		out.NotifyOnBalanceError = *raw.NotifyOnBalanceError
	}
	if raw.NotifyOnBalanceRecovered != nil {
		out.NotifyOnBalanceRecovered = *raw.NotifyOnBalanceRecovered
	}
	out.LastPushAt = cloneTimePtr(raw.LastPushAt)
	out.LastPushID = strings.TrimSpace(raw.LastPushID)
	out.LastError = strings.TrimSpace(raw.LastError)
	if !updatedAt.IsZero() {
		out.UpdatedAt = updatedAt.UTC()
	}

	if strings.TrimSpace(raw.SendKeyCiphertext) != "" {
		plain, err := s.cipher.Decrypt(raw.SendKeyCiphertext)
		if err != nil {
			return domain.ServerChanMaxSettings{}, err
		}
		out.SendKeyPlain = plain
		out.HasSendKey = true
		out.SendKeyHint = raw.SendKeyHint
		if out.SendKeyHint == "" {
			out.SendKeyHint = domain.MaskSecret(plain)
		}
		out.SendKeySource = "db"
	} else if fb := strings.TrimSpace(envFallbackSendKey); fb != "" {
		out.SendKeyPlain = fb
		out.HasSendKey = true
		out.SendKeyHint = domain.MaskSecret(fb)
		out.SendKeySource = "env"
	}

	if out.Endpoint != "" {
		out.ResolvedEndpoint = out.Endpoint
	} else if out.SendKeyPlain != "" {
		if _, base, err := domain.ParseServerChanSendKey(out.SendKeyPlain); err == nil {
			out.ResolvedEndpoint = base
		}
	}
	return out, nil
}

func (s *Store) GetServerChanMaxSettings(ctx context.Context, envFallbackSendKey string) (*domain.ServerChanMaxSettings, error) {
	raw, updatedAt, _, err := s.loadStoredServerChanMax(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.toServerChanMaxDomain(raw, updatedAt, envFallbackSendKey)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) SaveServerChanMaxSettings(ctx context.Context, in *domain.ServerChanMaxSettings) (*domain.ServerChanMaxSettings, error) {
	if in == nil {
		return nil, fmt.Errorf("%w: nil settings", ErrInvalidArgument)
	}
	raw, _, _, err := s.loadStoredServerChanMax(ctx)
	if err != nil {
		return nil, err
	}

	if in.ClearSendKey {
		raw.SendKeyCiphertext = ""
		raw.SendKeyHint = ""
	} else if sk := strings.TrimSpace(in.SendKeyPlain); sk != "" {
		if _, _, err := domain.ParseServerChanSendKey(sk); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
		}
		cipherText, err := s.cipher.Encrypt(sk)
		if err != nil {
			return nil, err
		}
		raw.SendKeyCiphertext = cipherText
		raw.SendKeyHint = domain.MaskSecret(sk)
	}

	tags, err := domain.NormalizeNotificationTags(in.Tags)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	consoleURL := strings.TrimRight(strings.TrimSpace(in.ConsoleURL), "/")
	if consoleURL != "" {
		if _, ok := domain.IsPublicHTTPSURL(consoleURL); !ok {
			return nil, fmt.Errorf("%w: 控制台外网地址必须使用公网 HTTPS（不允许 localhost 或私网 IP）", ErrInvalidArgument)
		}
	}

	cooldown := in.RepeatCooldownMinutes
	if cooldown <= 0 {
		cooldown = 360
	}
	actionEnabled := in.ActionMotionEnabled
	onLow := in.NotifyOnBalanceLow
	onEmpty := in.NotifyOnBalanceEmpty
	onError := in.NotifyOnBalanceError
	onRecovered := in.NotifyOnBalanceRecovered

	raw.Enabled = in.Enabled
	raw.Endpoint = strings.TrimRight(strings.TrimSpace(in.Endpoint), "/")
	raw.Tags = tags
	raw.ConsoleURL = consoleURL
	raw.ActionMotionEnabled = &actionEnabled
	raw.RepeatCooldownMinutes = cooldown
	raw.NotifyOnBalanceLow = &onLow
	raw.NotifyOnBalanceEmpty = &onEmpty
	raw.NotifyOnBalanceError = &onError
	raw.NotifyOnBalanceRecovered = &onRecovered

	now := time.Now().UTC()
	if err := s.saveStoredServerChanMax(ctx, raw, now); err != nil {
		return nil, err
	}
	out, err := s.toServerChanMaxDomain(raw, now, "")
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) UpdateServerChanMaxDeliveryState(ctx context.Context, pushID string, pushedAt time.Time, errMsg string) error {
	raw, _, _, err := s.loadStoredServerChanMax(ctx)
	if err != nil {
		return err
	}
	if pushedAt.IsZero() {
		pushedAt = time.Now().UTC()
	} else {
		pushedAt = pushedAt.UTC()
	}
	raw.LastPushAt = &pushedAt
	if id := strings.TrimSpace(pushID); id != "" {
		raw.LastPushID = id
	}
	raw.LastError = strings.TrimSpace(errMsg)
	return s.saveStoredServerChanMax(ctx, raw, time.Now().UTC())
}

package config

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
)

const (
	Version                      = "Vernier"
	DefaultAddr                  = ":8080"
	DefaultDataDir               = "./data"
	DefaultAdminPassword         = "admin123"
	DefaultLogRetentionDays      = 7
	DefaultLogMaxRows            = 100000
	DefaultCheckpointIntervalSec = 30
	DefaultRedisKeyPrefix        = "vernier:"
	DefaultRedisFailOpenMs       = 300
	masterKeyFilename            = ".master.key"
	masterKeySize                = 32
)

// Config holds runtime configuration parsed from environment variables.
type Config struct {
	Addr                  string `env:"ADDR" envDefault:":8080"`
	DataDir               string `env:"DATA_DIR" envDefault:"./data"`
	DatabaseURL           string `env:"DATABASE_URL"`
	RedisURL              string `env:"REDIS_URL"`
	RedisKeyPrefix        string `env:"REDIS_KEY_PREFIX" envDefault:"vernier:"`
	RedisFailOpenMs       int    `env:"REDIS_FAILOPEN_MS" envDefault:"300"`
	AdminPassword         string `env:"ADMIN_PASSWORD"`
	EncryptionKey         string `env:"ENCRYPTION_KEY"`
	SessionSecret         string `env:"SESSION_SECRET"`
	LogRetentionDays      int    `env:"LOG_RETENTION_DAYS" envDefault:"7"`
	LogMaxRows            int    `env:"LOG_MAX_ROWS" envDefault:"100000"`
	CheckpointIntervalSec int    `env:"CHECKPOINT_INTERVAL_SEC" envDefault:"30"`
	UpdateRepo            string `env:"UPDATE_REPO"`
	UpdateMirrorURL       string `env:"UPDATE_MIRROR_URL"`
	UpdateMirrorPrefix    string `env:"UPDATE_MIRROR_PREFIX"`
	UpdateChannel         string `env:"UPDATE_CHANNEL"`
	UpdateCheckEnabled    bool   `env:"UPDATE_CHECK_ENABLED" envDefault:"true"`
	SafeMode              bool   `env:"VERNIER_SAFE_MODE" envDefault:"false"`
	ServerChanSendKey     string `env:"SERVERCHAN_SENDKEY"`

	// MasterKey is the resolved 32-byte AES-256 encryption key.
	MasterKey []byte `env:"-"`
	// AdminPasswordDefaulted is true when ADMIN_PASSWORD was empty and fell back to DefaultAdminPassword.
	AdminPasswordDefaulted bool `env:"-"`
	// UpdateChannelDefaulted is true when UPDATE_CHANNEL was not explicitly set in the environment.
	UpdateChannelDefaulted bool `env:"-"`
	// MasterKeyPath records the persisted .master.key path when EncryptionKey was auto-managed on disk.
	MasterKeyPath string `env:"-"`
}

// Load parses configuration from the process environment and prepares derived secrets.
func Load() (*Config, error) {
	return LoadWithOptions(env.Options{})
}

// LoadWithOptions parses configuration using custom env.Options (useful for isolated tests).
func LoadWithOptions(opts env.Options) (*Config, error) {
	var cfg Config
	if err := env.ParseWithOptions(&cfg, opts); err != nil {
		return nil, fmt.Errorf("config: parse env: %w", err)
	}

	cfg.Addr = strings.TrimSpace(cfg.Addr)
	if cfg.Addr == "" {
		cfg.Addr = DefaultAddr
	}
	cfg.DataDir = strings.TrimSpace(cfg.DataDir)
	if cfg.DataDir == "" {
		cfg.DataDir = DefaultDataDir
	}
	cfg.DatabaseURL = strings.TrimSpace(cfg.DatabaseURL)
	cfg.RedisURL = strings.TrimSpace(cfg.RedisURL)
	cfg.RedisKeyPrefix = strings.TrimSpace(cfg.RedisKeyPrefix)
	if cfg.RedisKeyPrefix == "" {
		cfg.RedisKeyPrefix = DefaultRedisKeyPrefix
	}
	if cfg.RedisFailOpenMs <= 0 {
		cfg.RedisFailOpenMs = DefaultRedisFailOpenMs
	}

	if cfg.LogRetentionDays <= 0 {
		cfg.LogRetentionDays = DefaultLogRetentionDays
	}
	if cfg.LogMaxRows <= 0 {
		cfg.LogMaxRows = DefaultLogMaxRows
	}
	if cfg.CheckpointIntervalSec <= 0 {
		cfg.CheckpointIntervalSec = DefaultCheckpointIntervalSec
	}
	cfg.UpdateRepo = strings.TrimSpace(cfg.UpdateRepo)
	cfg.UpdateMirrorURL = strings.TrimSpace(cfg.UpdateMirrorURL)
	cfg.ServerChanSendKey = strings.TrimSpace(cfg.ServerChanSendKey)
	cfg.UpdateMirrorPrefix = strings.TrimSpace(cfg.UpdateMirrorPrefix)
	if cfg.UpdateMirrorURL == "" && cfg.UpdateMirrorPrefix != "" {
		cfg.UpdateMirrorURL = cfg.UpdateMirrorPrefix
	}
	cfg.UpdateChannel = strings.TrimSpace(cfg.UpdateChannel)
	if cfg.UpdateChannel == "" {
		cfg.UpdateChannel = "stable"
		cfg.UpdateChannelDefaulted = true
	}

	if strings.TrimSpace(cfg.AdminPassword) == "" {
		cfg.AdminPassword = DefaultAdminPassword
		cfg.AdminPasswordDefaulted = true
		slog.Warn("ADMIN_PASSWORD is not configured; using default admin password (set ADMIN_PASSWORD in production)",
			"default_password", DefaultAdminPassword)
	}

	if err := resolveMasterKey(&cfg); err != nil {
		return nil, err
	}

	if strings.TrimSpace(cfg.SessionSecret) == "" {
		cfg.SessionSecret = deriveSessionSecret(cfg.MasterKey)
	}

	return &cfg, nil
}

// SQLitePath returns the SQLite database file path under DataDir (DATA_DIR/vernier.db).
func (c *Config) SQLitePath() string {
	dataDir := strings.TrimSpace(c.DataDir)
	if dataDir == "" {
		dataDir = DefaultDataDir
	}
	return filepath.Join(dataDir, "vernier.db")
}

// RedisFailOpenTimeout returns the configured Redis operation fail-open timeout (default 300ms).
func (c *Config) RedisFailOpenTimeout() time.Duration {
	if c == nil || c.RedisFailOpenMs <= 0 {
		return time.Duration(DefaultRedisFailOpenMs) * time.Millisecond
	}
	return time.Duration(c.RedisFailOpenMs) * time.Millisecond
}

// IsPostgres reports whether DatabaseURL targets PostgreSQL.
func (c *Config) IsPostgres() bool {
	u := strings.ToLower(strings.TrimSpace(c.DatabaseURL))
	return strings.HasPrefix(u, "postgres://") || strings.HasPrefix(u, "postgresql://")
}

// EffectiveDatabaseDSN returns DatabaseURL when configured, otherwise the default SQLite path.
func (c *Config) EffectiveDatabaseDSN() string {
	if strings.TrimSpace(c.DatabaseURL) != "" {
		return strings.TrimSpace(c.DatabaseURL)
	}
	return c.SQLitePath()
}

// CheckpointInterval returns the configured runtime checkpoint save interval.
func (c *Config) CheckpointInterval() time.Duration {
	if c.CheckpointIntervalSec <= 0 {
		return time.Duration(DefaultCheckpointIntervalSec) * time.Second
	}
	return time.Duration(c.CheckpointIntervalSec) * time.Second
}

// DecodeMasterKey decodes a 32-byte encryption key encoded as 64-char hex or base64.
func DecodeMasterKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("config: empty encryption key")
	}

	if len(s) == masterKeySize*2 {
		if key, err := hex.DecodeString(s); err == nil && len(key) == masterKeySize {
			return key, nil
		}
	}

	encodings := []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	for _, enc := range encodings {
		if key, err := enc.DecodeString(s); err == nil && len(key) == masterKeySize {
			return key, nil
		}
	}

	return nil, fmt.Errorf("config: ENCRYPTION_KEY must decode to exactly %d bytes (hex or base64)", masterKeySize)
}

func resolveMasterKey(cfg *Config) error {
	if raw := strings.TrimSpace(cfg.EncryptionKey); raw != "" {
		key, err := DecodeMasterKey(raw)
		if err != nil {
			return err
		}
		cfg.MasterKey = key
		return nil
	}

	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return fmt.Errorf("config: create data dir %q: %w", cfg.DataDir, err)
	}

	keyPath := filepath.Join(cfg.DataDir, masterKeyFilename)
	cfg.MasterKeyPath = keyPath

	if data, err := os.ReadFile(keyPath); err == nil {
		key, decErr := DecodeMasterKey(string(data))
		if decErr != nil {
			return fmt.Errorf("config: invalid master key in %q: %w", keyPath, decErr)
		}
		cfg.MasterKey = key
		cfg.EncryptionKey = hex.EncodeToString(key)
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("config: read master key %q: %w", keyPath, err)
	}

	key := make([]byte, masterKeySize)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("config: generate master key: %w", err)
	}
	encoded := hex.EncodeToString(key)

	f, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			data, readErr := os.ReadFile(keyPath)
			if readErr != nil {
				return fmt.Errorf("config: read existing master key %q: %w", keyPath, readErr)
			}
			existing, decErr := DecodeMasterKey(string(data))
			if decErr != nil {
				return fmt.Errorf("config: invalid master key in %q: %w", keyPath, decErr)
			}
			cfg.MasterKey = existing
			cfg.EncryptionKey = hex.EncodeToString(existing)
			return nil
		}
		return fmt.Errorf("config: create master key %q: %w", keyPath, err)
	}

	_, writeErr := f.WriteString(encoded + "\n")
	chmodErr := f.Chmod(0o600)
	closeErr := f.Close()
	if writeErr != nil {
		return fmt.Errorf("config: write master key %q: %w", keyPath, writeErr)
	}
	if chmodErr != nil {
		return fmt.Errorf("config: chmod master key %q: %w", keyPath, chmodErr)
	}
	if closeErr != nil {
		return fmt.Errorf("config: close master key %q: %w", keyPath, closeErr)
	}

	cfg.MasterKey = key
	cfg.EncryptionKey = encoded
	return nil
}

func deriveSessionSecret(masterKey []byte) string {
	mac := hmac.New(sha256.New, masterKey)
	mac.Write([]byte("vernier:session-secret:v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

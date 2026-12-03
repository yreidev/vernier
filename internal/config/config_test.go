package config

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/caarlos0/env/v11"
)

func TestLoadDefaultsAndAutoMasterKey(t *testing.T) {
	dir := t.TempDir()

	cfg1, err := LoadWithOptions(env.Options{
		Environment: map[string]string{
			"DATA_DIR": dir,
		},
	})
	if err != nil {
		t.Fatalf("LoadWithOptions failed: %v", err)
	}

	if cfg1.Addr != DefaultAddr {
		t.Fatalf("Addr = %q, want %q", cfg1.Addr, DefaultAddr)
	}
	if cfg1.DataDir != dir {
		t.Fatalf("DataDir = %q, want %q", cfg1.DataDir, dir)
	}
	if cfg1.AdminPassword != DefaultAdminPassword || !cfg1.AdminPasswordDefaulted {
		t.Fatalf("AdminPassword = %q (defaulted=%v), want %q/true", cfg1.AdminPassword, cfg1.AdminPasswordDefaulted, DefaultAdminPassword)
	}
	if cfg1.LogRetentionDays != DefaultLogRetentionDays {
		t.Fatalf("LogRetentionDays = %d, want %d", cfg1.LogRetentionDays, DefaultLogRetentionDays)
	}
	if cfg1.LogMaxRows != DefaultLogMaxRows {
		t.Fatalf("LogMaxRows = %d, want %d", cfg1.LogMaxRows, DefaultLogMaxRows)
	}
	if cfg1.CheckpointInterval() != 30*time.Second {
		t.Fatalf("CheckpointInterval = %v, want 30s", cfg1.CheckpointInterval())
	}
	if len(cfg1.MasterKey) != 32 {
		t.Fatalf("MasterKey len = %d, want 32", len(cfg1.MasterKey))
	}
	if cfg1.SessionSecret == "" {
		t.Fatal("SessionSecret should be derived when empty")
	}
	if Version != "Vernier" {
		t.Fatalf("Version = %q, want Vernier", Version)
	}
	if cfg1.RedisURL != "" {
		t.Fatalf("RedisURL = %q, want empty", cfg1.RedisURL)
	}
	if cfg1.RedisKeyPrefix != DefaultRedisKeyPrefix {
		t.Fatalf("RedisKeyPrefix = %q, want %q", cfg1.RedisKeyPrefix, DefaultRedisKeyPrefix)
	}
	if cfg1.RedisFailOpenMs != DefaultRedisFailOpenMs || cfg1.RedisFailOpenTimeout() != 300*time.Millisecond {
		t.Fatalf("RedisFailOpen = %dms (%v), want 300ms", cfg1.RedisFailOpenMs, cfg1.RedisFailOpenTimeout())
	}
	if cfg1.IsPostgres() {
		t.Fatal("expected SQLite mode by default")
	}
	if got, want := cfg1.EffectiveDatabaseDSN(), filepath.Join(dir, "vernier.db"); got != want {
		t.Fatalf("EffectiveDatabaseDSN = %q, want %q", got, want)
	}

	// Verify .master.key permissions are 0600.
	keyPath := filepath.Join(dir, ".master.key")
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat .master.key: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf(".master.key perm = %#o, want 0600", perm)
	}

	// Simulate restart: second load with empty ENCRYPTION_KEY must reload the exact same master key & derived session secret.
	cfg2, err := LoadWithOptions(env.Options{
		Environment: map[string]string{
			"DATA_DIR": dir,
		},
	})
	if err != nil {
		t.Fatalf("second LoadWithOptions failed: %v", err)
	}
	if !bytes.Equal(cfg1.MasterKey, cfg2.MasterKey) {
		t.Fatal("reloaded MasterKey differs after restart")
	}
	if cfg1.SessionSecret != cfg2.SessionSecret {
		t.Fatal("reloaded derived SessionSecret differs after restart")
	}
}

func TestLoadExplicitEnvAndKeyFormats(t *testing.T) {
	rawKey := bytes.Repeat([]byte{0x42}, 32)
	hexKey := hex.EncodeToString(rawKey)
	b64Key := base64.StdEncoding.EncodeToString(rawKey)
	rawB64Key := base64.RawURLEncoding.EncodeToString(rawKey)

	for _, tc := range []struct {
		name string
		val  string
	}{
		{"hex", hexKey},
		{"base64-std", b64Key},
		{"base64-rawurl", rawB64Key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadWithOptions(env.Options{
				Environment: map[string]string{
					"ADDR":                    "127.0.0.1:9090",
					"DATA_DIR":                t.TempDir(),
					"DATABASE_URL":            "postgres://user:pass@localhost:5432/vernier?sslmode=disable",
					"ADMIN_PASSWORD":          "super-secret-pass",
					"ENCRYPTION_KEY":          tc.val,
					"SESSION_SECRET":          "explicit-session-secret",
					"LOG_RETENTION_DAYS":      "14",
					"LOG_MAX_ROWS":            "50000",
					"CHECKPOINT_INTERVAL_SEC": "60",
				},
			})
			if err != nil {
				t.Fatalf("LoadWithOptions failed: %v", err)
			}
			if !bytes.Equal(cfg.MasterKey, rawKey) {
				t.Fatal("decoded MasterKey mismatch")
			}
			if cfg.AdminPasswordDefaulted {
				t.Fatal("AdminPasswordDefaulted should be false when configured")
			}
			if !cfg.IsPostgres() {
				t.Fatal("expected IsPostgres() == true")
			}
			if cfg.SessionSecret != "explicit-session-secret" {
				t.Fatalf("SessionSecret = %q, want explicit-session-secret", cfg.SessionSecret)
			}
			if cfg.LogRetentionDays != 14 || cfg.LogMaxRows != 50000 || cfg.CheckpointIntervalSec != 60 {
				t.Fatalf("unexpected overrides: %+v", cfg)
			}
		})
	}

	if _, err := DecodeMasterKey("too-short"); err == nil {
		t.Fatal("expected error for invalid key")
	}
}

func TestSQLitePathAndRedisConfig(t *testing.T) {
	// 1. Fresh directory -> vernier.db
	freshDir := t.TempDir()
	cfgFresh := &Config{DataDir: freshDir}
	if got, want := cfgFresh.SQLitePath(), filepath.Join(freshDir, "vernier.db"); got != want {
		t.Fatalf("fresh SQLitePath = %q, want %q", got, want)
	}

	// 2. Explicit Redis env configuration + invalid timeout fallback
	cfgRedis, err := LoadWithOptions(env.Options{
		Environment: map[string]string{
			"DATA_DIR":          t.TempDir(),
			"REDIS_URL":         "redis://127.0.0.1:6379/1",
			"REDIS_KEY_PREFIX":  "vernier:",
			"REDIS_FAILOPEN_MS": "450",
		},
	})
	if err != nil {
		t.Fatalf("LoadWithOptions redis failed: %v", err)
	}
	if cfgRedis.RedisURL != "redis://127.0.0.1:6379/1" {
		t.Fatalf("RedisURL = %q", cfgRedis.RedisURL)
	}
	if cfgRedis.RedisKeyPrefix != "vernier:" {
		t.Fatalf("RedisKeyPrefix = %q", cfgRedis.RedisKeyPrefix)
	}
	if cfgRedis.RedisFailOpenTimeout() != 450*time.Millisecond {
		t.Fatalf("RedisFailOpenTimeout = %v, want 450ms", cfgRedis.RedisFailOpenTimeout())
	}

	cfgFallback, err := LoadWithOptions(env.Options{
		Environment: map[string]string{
			"DATA_DIR":          t.TempDir(),
			"REDIS_KEY_PREFIX":  "   ",
			"REDIS_FAILOPEN_MS": "0",
		},
	})
	if err != nil {
		t.Fatalf("LoadWithOptions fallback failed: %v", err)
	}
	if cfgFallback.RedisKeyPrefix != DefaultRedisKeyPrefix {
		t.Fatalf("blank RedisKeyPrefix = %q, want %q", cfgFallback.RedisKeyPrefix, DefaultRedisKeyPrefix)
	}
	if cfgFallback.RedisFailOpenTimeout() != 300*time.Millisecond {
		t.Fatalf("zero RedisFailOpenTimeout = %v, want 300ms", cfgFallback.RedisFailOpenTimeout())
	}
}

func TestUpdateAndSafeModeConfig(t *testing.T) {
	// 1. Defaults
	cfgDef, err := LoadWithOptions(env.Options{
		Environment: map[string]string{
			"DATA_DIR":          t.TempDir(),
			"VERNIER_SAFE_MODE": "",
		},
	})
	if err != nil {
		t.Fatalf("LoadWithOptions defaults failed: %v", err)
	}
	if !cfgDef.UpdateCheckEnabled {
		t.Fatal("UpdateCheckEnabled should default to true")
	}
	if cfgDef.SafeMode {
		t.Fatal("SafeMode should default to false (even when env is empty)")
	}
	if cfgDef.UpdateRepo != "" || cfgDef.UpdateMirrorURL != "" {
		t.Fatalf("expected empty UpdateRepo/UpdateMirrorURL by default, got %q / %q", cfgDef.UpdateRepo, cfgDef.UpdateMirrorURL)
	}
	if cfgDef.UpdateChannel != "stable" || !cfgDef.UpdateChannelDefaulted {
		t.Fatalf("UpdateChannel = %q (defaulted=%v), want stable/true", cfgDef.UpdateChannel, cfgDef.UpdateChannelDefaulted)
	}

	// 2. Explicit values with surrounding whitespace
	cfgSet, err := LoadWithOptions(env.Options{
		Environment: map[string]string{
			"DATA_DIR":             t.TempDir(),
			"UPDATE_REPO":          "  acme/vernier  ",
			"UPDATE_MIRROR_URL":    "  https://ghfast.top/  ",
			"UPDATE_CHANNEL":       " prerelease ",
			"UPDATE_CHECK_ENABLED": "false",
			"VERNIER_SAFE_MODE":    "1",
		},
	})
	if err != nil {
		t.Fatalf("LoadWithOptions explicit update env failed: %v", err)
	}
	if cfgSet.UpdateRepo != "acme/vernier" {
		t.Fatalf("UpdateRepo = %q, want acme/vernier", cfgSet.UpdateRepo)
	}
	if cfgSet.UpdateMirrorURL != "https://ghfast.top/" {
		t.Fatalf("UpdateMirrorURL = %q, want https://ghfast.top/", cfgSet.UpdateMirrorURL)
	}
	if cfgSet.UpdateChannel != "prerelease" || cfgSet.UpdateChannelDefaulted {
		t.Fatalf("UpdateChannel = %q (defaulted=%v), want prerelease/false", cfgSet.UpdateChannel, cfgSet.UpdateChannelDefaulted)
	}
	if cfgSet.UpdateCheckEnabled {
		t.Fatal("UpdateCheckEnabled should be false")
	}
	if !cfgSet.SafeMode {
		t.Fatal("SafeMode should be true when VERNIER_SAFE_MODE=1")
	}

	// 3. UPDATE_MIRROR_PREFIX fallback when UPDATE_MIRROR_URL is unset
	cfgPrefix, err := LoadWithOptions(env.Options{
		Environment: map[string]string{
			"DATA_DIR":             t.TempDir(),
			"UPDATE_MIRROR_PREFIX": " https://mirror.example.com/ ",
		},
	})
	if err != nil {
		t.Fatalf("LoadWithOptions prefix fallback failed: %v", err)
	}
	if cfgPrefix.UpdateMirrorURL != "https://mirror.example.com/" {
		t.Fatalf("UpdateMirrorURL fallback = %q, want https://mirror.example.com/", cfgPrefix.UpdateMirrorURL)
	}
}

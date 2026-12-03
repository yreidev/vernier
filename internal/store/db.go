package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/klauspost/compress/zstd"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/dialect/sqlitedialect"
	_ "modernc.org/sqlite"

	"github.com/yreidev/vernier/internal/config"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Sentinel store errors.
var (
	ErrNotFound                 = errors.New("store: not found")
	ErrConflict                 = errors.New("store: conflict")
	ErrInvalidArgument          = errors.New("store: invalid argument")
	ErrCannotDeleteDefaultGroup = errors.New("store: cannot delete default route group")
)

const (
	DialectSQLite   = "sqlite"
	DialectPostgres = "postgres"
)

// Options configures opening a dual-dialect Store.
type Options struct {
	// DatabaseURL selects PostgreSQL when starting with postgres:// or postgresql://,
	// otherwise opens SQLite at DatabaseURL (or SQLitePath if DatabaseURL is empty).
	DatabaseURL string
	// SQLitePath is used when DatabaseURL is empty. Defaults to ":memory:" if both are empty.
	SQLitePath string
	// MasterKey is the 32-byte AES-256 key used to encrypt upstream credentials.
	MasterKey []byte
	// SkipSeed disables automatic initial seeding of default route group and model prices.
	SkipSeed bool
}

// Store is the dual-dialect (SQLite WAL / PostgreSQL) persistence layer backed by uptrace/bun.
type Store struct {
	sqlDB   *sql.DB
	db      *bun.DB
	dialect string
	cipher  *Cipher
	zstdEnc *zstd.Encoder
	zstdDec *zstd.Decoder
}

// OpenFromConfig opens a Store directly from loaded runtime config.
func OpenFromConfig(ctx context.Context, cfg *config.Config) (*Store, error) {
	if cfg == nil {
		return nil, fmt.Errorf("%w: nil config", ErrInvalidArgument)
	}
	return Open(ctx, Options{
		DatabaseURL: cfg.DatabaseURL,
		SQLitePath:  cfg.SQLitePath(),
		MasterKey:   cfg.MasterKey,
	})
}

// Open initializes the SQL connection pool, runs embedded goose migrations,
// and optionally seeds default route group and model reference prices.
func Open(ctx context.Context, opts Options) (*Store, error) {
	ciph, err := NewCipher(opts.MasterKey)
	if err != nil {
		return nil, err
	}

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		return nil, fmt.Errorf("store: init zstd encoder: %w", err)
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		_ = enc.Close()
		return nil, fmt.Errorf("store: init zstd decoder: %w", err)
	}

	rawDSN := strings.TrimSpace(opts.DatabaseURL)
	if rawDSN == "" {
		rawDSN = strings.TrimSpace(opts.SQLitePath)
	}
	if rawDSN == "" {
		rawDSN = ":memory:"
	}

	var (
		sqlDB        *sql.DB
		bunDB        *bun.DB
		dialectName  string
		gooseDialect goose.Dialect
	)

	if IsPostgresDSN(rawDSN) {
		dialectName = DialectPostgres
		gooseDialect = goose.DialectPostgres
		sqlDB, err = sql.Open("pgx", rawDSN)
		if err != nil {
			_ = enc.Close()
			dec.Close()
			return nil, fmt.Errorf("store: open postgres: %w", err)
		}
		sqlDB.SetMaxOpenConns(25)
		sqlDB.SetMaxIdleConns(5)
		sqlDB.SetConnMaxLifetime(30 * time.Minute)
		if err := sqlDB.PingContext(ctx); err != nil {
			_ = sqlDB.Close()
			_ = enc.Close()
			dec.Close()
			return nil, fmt.Errorf("store: ping postgres: %w", err)
		}
		bunDB = bun.NewDB(sqlDB, pgdialect.New())
	} else {
		dialectName = DialectSQLite
		gooseDialect = goose.DialectSQLite3
		sqliteDSN, isMemory, prepErr := prepareSQLiteDSN(rawDSN)
		if prepErr != nil {
			_ = enc.Close()
			dec.Close()
			return nil, prepErr
		}
		sqlDB, err = sql.Open("sqlite", sqliteDSN)
		if err != nil {
			_ = enc.Close()
			dec.Close()
			return nil, fmt.Errorf("store: open sqlite: %w", err)
		}
		// Keep a single connection for SQLite so :memory: shares state and WAL file writes never hit SQLITE_BUSY.
		sqlDB.SetMaxOpenConns(1)
		sqlDB.SetMaxIdleConns(1)
		sqlDB.SetConnMaxLifetime(0)

		if err := applySQLitePragmas(ctx, sqlDB, isMemory); err != nil {
			_ = sqlDB.Close()
			_ = enc.Close()
			dec.Close()
			return nil, err
		}
		bunDB = bun.NewDB(sqlDB, sqlitedialect.New())
	}

	if err := runMigrations(ctx, sqlDB, gooseDialect); err != nil {
		_ = bunDB.Close()
		_ = enc.Close()
		dec.Close()
		return nil, err
	}

	s := &Store{
		sqlDB:   sqlDB,
		db:      bunDB,
		dialect: dialectName,
		cipher:  ciph,
		zstdEnc: enc,
		zstdDec: dec,
	}

	if !opts.SkipSeed {
		if err := s.SeedDefaults(ctx); err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("store: seed defaults: %w", err)
		}
	}

	return s, nil
}

// IsPostgresDSN returns true if dsn targets PostgreSQL.
func IsPostgresDSN(dsn string) bool {
	u := strings.ToLower(strings.TrimSpace(dsn))
	return strings.HasPrefix(u, "postgres://") || strings.HasPrefix(u, "postgresql://")
}

// Close releases database and compression resources.
func (s *Store) Close() error {
	var errs []error
	if s.zstdEnc != nil {
		if err := s.zstdEnc.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.zstdDec != nil {
		s.zstdDec.Close()
	}
	if s.db != nil {
		if err := s.db.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Dialect returns "sqlite" or "postgres".
func (s *Store) Dialect() string {
	return s.dialect
}

// DB returns the underlying *bun.DB.
func (s *Store) DB() *bun.DB {
	return s.db
}

// SQLDB returns the underlying *sql.DB.
func (s *Store) SQLDB() *sql.DB {
	return s.sqlDB
}

// Cipher returns the AES-256-GCM credential cipher.
func (s *Store) Cipher() *Cipher {
	return s.cipher
}

func prepareSQLiteDSN(raw string) (dsn string, isMemory bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == ":memory:" {
		return ":memory:", true, nil
	}
	if strings.HasPrefix(trimmed, "file:") {
		isMem := strings.Contains(trimmed, ":memory:") || strings.Contains(trimmed, "mode=memory")
		return trimmed, isMem, nil
	}

	dir := filepath.Dir(trimmed)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", false, fmt.Errorf("store: create sqlite dir %q: %w", dir, err)
		}
	}

	u := &url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(trimmed),
	}
	q := u.Query()
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "synchronous(NORMAL)")
	u.RawQuery = q.Encode()
	return u.String(), false, nil
}

func applySQLitePragmas(ctx context.Context, sqlDB *sql.DB, isMemory bool) error {
	pragmas := []string{
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
	}
	if !isMemory {
		pragmas = append([]string{
			"PRAGMA journal_mode = WAL;",
			"PRAGMA synchronous = NORMAL;",
		}, pragmas...)
	}
	for _, stmt := range pragmas {
		if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("store: exec %q: %w", stmt, err)
		}
	}
	return nil
}

func runMigrations(ctx context.Context, sqlDB *sql.DB, dialect goose.Dialect) error {
	subFS, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("store: load migrations fs: %w", err)
	}
	provider, err := goose.NewProvider(dialect, sqlDB, subFS)
	if err != nil {
		return fmt.Errorf("store: init goose provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("store: apply migrations: %w", err)
	}
	return nil
}

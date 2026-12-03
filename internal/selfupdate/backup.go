package selfupdate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const maxRetainedBackups = 3

// BackupSQLite creates an online atomic snapshot of the SQLite database at dbPath
// inside backupDir using SQLite's VACUUM INTO, records the current goose migration
// version (0 if goose_db_version does not exist), and prunes older snapshots so at
// most 3 backups are retained.
func BackupSQLite(ctx context.Context, dbPath, backupDir, fromVer, toVer string) (backupPath string, sizeBytes int64, migrationVer int64, err error) {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" || dbPath == ":memory:" {
		return "", 0, 0, nil
	}
	info, statErr := os.Stat(dbPath)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return "", 0, 0, nil
		}
		return "", 0, 0, fmt.Errorf("selfupdate: stat sqlite db %q: %w", dbPath, statErr)
	}
	if info.IsDir() {
		return "", 0, 0, fmt.Errorf("selfupdate: sqlite path %q is a directory", dbPath)
	}

	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return "", 0, 0, fmt.Errorf("selfupdate: create backup dir: %w", err)
	}

	db, err := openSQLite(ctx, dbPath)
	if err != nil {
		return "", 0, 0, err
	}
	defer db.Close()

	migVer, err := queryMigrationVersion(ctx, db)
	if err != nil {
		return "", 0, 0, fmt.Errorf("selfupdate: query sqlite migration version: %w", err)
	}

	dstPath := uniqueBackupPath(backupDir, fromVer, toVer, time.Now().UTC())
	tmpPath := dstPath + ".tmp"
	_ = os.Remove(tmpPath)
	defer func() {
		if err != nil {
			_ = os.Remove(tmpPath)
		}
	}()

	absTmp, absErr := filepath.Abs(tmpPath)
	if absErr != nil {
		absTmp = tmpPath
	}

	// VACUUM INTO creates a self-contained, consistent copy even while the source DB
	// is open in WAL mode by the running server.
	quoted := "'" + strings.ReplaceAll(filepath.ToSlash(absTmp), "'", "''") + "'"
	if _, err = db.ExecContext(ctx, "VACUUM INTO "+quoted); err != nil {
		return "", 0, 0, fmt.Errorf("selfupdate: sqlite VACUUM INTO: %w", err)
	}

	if f, openErr := os.Open(tmpPath); openErr == nil {
		_ = f.Sync()
		_ = f.Close()
	}

	if err = os.Rename(tmpPath, dstPath); err != nil {
		return "", 0, 0, fmt.Errorf("selfupdate: finalize backup %q: %w", dstPath, err)
	}
	syncDirBestEffort(backupDir)

	st, err := os.Stat(dstPath)
	if err != nil {
		return "", 0, 0, fmt.Errorf("selfupdate: stat backup %q: %w", dstPath, err)
	}

	if pruneErr := pruneBackups(backupDir, maxRetainedBackups); pruneErr != nil {
		return dstPath, st.Size(), migVer, nil
	}

	return dstPath, st.Size(), migVer, nil
}

// CurrentSQLiteMigrationVersion returns MAX(version_id) from goose_db_version,
// returning 0 gracefully when the table does not exist.
func CurrentSQLiteMigrationVersion(ctx context.Context, dbPath string) (int64, error) {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" || dbPath == ":memory:" {
		return 0, nil
	}
	if _, err := os.Stat(dbPath); err != nil {
		return 0, fmt.Errorf("selfupdate: stat sqlite db %q: %w", dbPath, err)
	}
	db, err := openSQLite(ctx, dbPath)
	if err != nil {
		return 0, err
	}
	defer db.Close()

	return queryMigrationVersion(ctx, db)
}

// CheckSQLiteIntegrity executes PRAGMA quick_check on dbPath and returns nil only
// when SQLite reports "ok".
func CheckSQLiteIntegrity(ctx context.Context, dbPath string) error {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" || dbPath == ":memory:" {
		return nil
	}
	if _, err := os.Stat(dbPath); err != nil {
		return fmt.Errorf("selfupdate: stat sqlite db %q: %w", dbPath, err)
	}
	db, err := openSQLite(ctx, dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, "PRAGMA quick_check")
	if err != nil {
		return fmt.Errorf("selfupdate: sqlite quick_check: %w", err)
	}
	defer rows.Close()

	var results []string
	for rows.Next() {
		var msg string
		if scanErr := rows.Scan(&msg); scanErr != nil {
			return fmt.Errorf("selfupdate: scan quick_check: %w", scanErr)
		}
		results = append(results, strings.TrimSpace(msg))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("selfupdate: quick_check rows: %w", err)
	}
	if len(results) == 1 && strings.EqualFold(results[0], "ok") {
		return nil
	}
	return fmt.Errorf("selfupdate: sqlite integrity check failed: %s", strings.Join(results, "; "))
}

// RestoreSQLiteBackup safely restores backupPath over dbPath:
//  1. Moves existing dbPath to <dbPath>.failed-<unix>.bak
//  2. Removes stale -wal and -shm sidecar files
//  3. Copies backupPath to a temporary file in the same directory, fsyncs it, and
//     atomically renames it into place.
func RestoreSQLiteBackup(dbPath, backupPath string) error {
	dbPath = strings.TrimSpace(dbPath)
	backupPath = strings.TrimSpace(backupPath)
	if dbPath == "" {
		return errors.New("selfupdate: empty sqlite db path")
	}
	if backupPath == "" {
		return errors.New("selfupdate: empty backup path")
	}

	bInfo, err := os.Stat(backupPath)
	if err != nil {
		return fmt.Errorf("selfupdate: stat backup %q: %w", backupPath, err)
	}
	if bInfo.IsDir() || bInfo.Size() == 0 {
		return fmt.Errorf("selfupdate: invalid backup file %q", backupPath)
	}

	dir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("selfupdate: create db dir %q: %w", dir, err)
	}

	// Copy backup into a temp file in the destination directory BEFORE moving the
	// current DB away, so a read/copy failure leaves the original DB untouched.
	tmp, err := os.CreateTemp(dir, ".restore-*.db.tmp")
	if err != nil {
		return fmt.Errorf("selfupdate: create restore temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	src, err := os.Open(backupPath)
	if err != nil {
		_ = tmp.Close()
		return fmt.Errorf("selfupdate: open backup %q: %w", backupPath, err)
	}
	_, copyErr := io.Copy(tmp, src)
	closeSrcErr := src.Close()
	if copyErr != nil {
		_ = tmp.Close()
		return fmt.Errorf("selfupdate: copy backup: %w", copyErr)
	}
	if closeSrcErr != nil {
		_ = tmp.Close()
		return fmt.Errorf("selfupdate: close backup: %w", closeSrcErr)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("selfupdate: chmod restored db: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("selfupdate: sync restored db: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("selfupdate: close restored temp db: %w", err)
	}

	// Preserve existing DB as <dbPath>.failed-<ts>.bak if present.
	if _, statErr := os.Stat(dbPath); statErr == nil {
		failedBak := fmt.Sprintf("%s.failed-%d.bak", dbPath, time.Now().Unix())
		if _, existsErr := os.Stat(failedBak); existsErr == nil {
			failedBak = fmt.Sprintf("%s.failed-%d.bak", dbPath, time.Now().UnixNano())
		}
		if err := os.Rename(dbPath, failedBak); err != nil {
			return fmt.Errorf("selfupdate: move existing db to %q: %w", failedBak, err)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("selfupdate: stat existing db %q: %w", dbPath, statErr)
	}

	// Remove stale WAL/SHM files so SQLite does not replay old WAL frames onto the restored DB.
	for _, suffix := range []string{"-wal", "-shm"} {
		if rmErr := os.Remove(dbPath + suffix); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return fmt.Errorf("selfupdate: remove %q: %w", dbPath+suffix, rmErr)
		}
	}

	if err := os.Rename(tmpPath, dbPath); err != nil {
		return fmt.Errorf("selfupdate: rename restored db to %q: %w", dbPath, err)
	}
	cleanupTmp = false
	syncDirBestEffort(dir)
	return nil
}

func openSQLite(ctx context.Context, dbPath string) (*sql.DB, error) {
	u := &url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(dbPath),
	}
	q := u.Query()
	q.Add("_pragma", "busy_timeout(5000)")
	u.RawQuery = q.Encode()

	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("selfupdate: open sqlite %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("selfupdate: ping sqlite %q: %w", dbPath, err)
	}
	return db, nil
}

func queryMigrationVersion(ctx context.Context, db *sql.DB) (int64, error) {
	var ver int64
	err := db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version").Scan(&ver)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return 0, nil
		}
		return 0, err
	}
	return ver, nil
}

func uniqueBackupPath(backupDir, fromVer, toVer string, now time.Time) string {
	fromClean := sanitizeFilePart(fromVer)
	if fromClean == "" {
		fromClean = "unknown"
	}
	toClean := sanitizeFilePart(toVer)
	if toClean == "" {
		toClean = "unknown"
	}
	ts := now.Unix()
	for i := int64(0); i < 1000; i++ {
		name := fmt.Sprintf("pre-v%s-from-v%s-%d.db", toClean, fromClean, ts+i)
		candidate := filepath.Join(backupDir, name)
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
	}
	return filepath.Join(backupDir, fmt.Sprintf("pre-v%s-from-v%s-%d.db", toClean, fromClean, now.UnixNano()))
}

func pruneBackups(backupDir string, keep int) error {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	type item struct {
		path    string
		name    string
		modTime time.Time
	}
	var backups []item
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !strings.HasPrefix(name, "pre-v") || !strings.HasSuffix(name, ".db") {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		backups = append(backups, item{
			path:    filepath.Join(backupDir, name),
			name:    name,
			modTime: info.ModTime(),
		})
	}
	if len(backups) <= keep {
		return nil
	}
	sort.Slice(backups, func(i, j int) bool {
		if !backups[i].modTime.Equal(backups[j].modTime) {
			return backups[i].modTime.After(backups[j].modTime)
		}
		return backups[i].name > backups[j].name
	})

	var firstErr error
	for _, b := range backups[keep:] {
		if rmErr := os.Remove(b.path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) && firstErr == nil {
			firstErr = rmErr
		}
	}
	return firstErr
}

func sanitizeFilePart(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '.' || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

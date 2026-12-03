package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// TestHelperSupervisorChild is invoked as a real child subprocess by Supervisor tests
// via wrapper scripts placed in slots/<version>/vernier or baseExe.
func TestHelperSupervisorChild(t *testing.T) {
	if os.Getenv("VERNIER_TEST_HELPER") != "1" {
		return
	}

	ver := os.Getenv("VERNIER_TEST_VERSION")
	mode := os.Getenv("VERNIER_TEST_MODE")
	addr := os.Getenv("VERNIER_TEST_ADDR")
	sqlitePath := os.Getenv("VERNIER_TEST_SQLITE")

	switch mode {
	case "boot_crash":
		fmt.Fprintf(os.Stderr, "FATAL boot failure in vernier v%s: simulated panic on startup\n", ver)
		os.Exit(1)

	case "migrate_then_crash":
		if sqlitePath != "" {
			db, err := openSQLite(context.Background(), sqlitePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "FATAL open db: %v\n", err)
				os.Exit(2)
			}
			_, _ = db.Exec(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (6, 1)`)
			_, _ = db.Exec(`DELETE FROM items WHERE name = 'before_upgrade'`)
			_, _ = db.Exec(`INSERT INTO items (name) VALUES ('corrupted_new_version_row')`)
			_ = db.Close()
		}
		fmt.Fprintf(os.Stderr, "FATAL schema v6 incompatible crash in vernier v%s\n", ver)
		os.Exit(2)

	case "health_timeout":
		fmt.Fprintf(os.Stderr, "INFO vernier v%s stuck initializing without serving healthz\n", ver)
		sigCh := make(chan os.Signal, 2)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		select {
		case <-sigCh:
			os.Exit(0)
		case <-time.After(30 * time.Second):
			os.Exit(1)
		}
	}

	// Default / "healthy" / "crash_loop" / "switchable": serve /healthz + control endpoints.
	exitCodeCh := make(chan int, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":     "ok",
			"service":    "vernier",
			"version":    ver,
			"supervised": os.Getenv(EnvSupervised) == "1",
			"baseVer":    os.Getenv(EnvBaseVersion),
		})
	})
	mux.HandleFunc("/crash", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(os.Stderr, "FATAL runtime crash triggered in vernier v%s\n", ver)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("crashing"))
		select {
		case exitCodeCh <- 1:
		default:
		}
	})
	mux.HandleFunc("/exit42", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("switching"))
		select {
		case exitCodeCh <- ExitCodeSwitchVersion:
		default:
		}
	})

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FATAL listen %s: %v\n", addr, err)
		os.Exit(3)
	}
	srv := &http.Server{Handler: mux}
	go func() {
		_ = srv.Serve(ln)
	}()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	exitCode := 0
	select {
	case <-sigCh:
		exitCode = 0
	case code := <-exitCodeCh:
		exitCode = code
	case <-time.After(30 * time.Second):
		exitCode = 0
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = srv.Shutdown(shutCtx)
	cancel()
	os.Exit(exitCode)
}

func TestPlatformSupported(t *testing.T) {
	for _, tc := range []struct {
		goos, goarch string
		want         bool
	}{
		{"linux", "amd64", true},
		{"linux", "arm64", true},
		{"darwin", "amd64", true},
		{"darwin", "arm64", true},
		{"windows", "amd64", false},
		{"windows", "arm64", false},
		{"linux", "386", false},
	} {
		ok, reason := PlatformSupported(tc.goos, tc.goarch)
		if ok != tc.want {
			t.Errorf("PlatformSupported(%s, %s) = %v, want %v", tc.goos, tc.goarch, ok, tc.want)
		}
		if !ok && reason == "" {
			t.Errorf("PlatformSupported(%s, %s) returned empty reason", tc.goos, tc.goarch)
		}
	}
}

func TestSQLiteBackupRestoreAndPrune(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "vernier.db")
	backupDir := filepath.Join(tmpDir, "backups")

	// Create SQLite DB in WAL mode without goose_db_version first to verify graceful 0.
	db, err := openSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("openSQLite: %v", err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA journal_mode = WAL; CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO items (name) VALUES ('initial');`); err != nil {
		t.Fatalf("init db: %v", err)
	}
	if ver, err := CurrentSQLiteMigrationVersion(ctx, dbPath); err != nil || ver != 0 {
		t.Fatalf("CurrentSQLiteMigrationVersion without table = (%d, %v), want (0, nil)", ver, err)
	}

	// Add goose_db_version table at version 4.
	if _, err := db.ExecContext(ctx, `CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY AUTOINCREMENT, version_id INTEGER NOT NULL, is_applied INTEGER NOT NULL); INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, 1), (4, 1);`); err != nil {
		t.Fatalf("create goose_db_version: %v", err)
	}

	// Keep DB open (online WAL mode!) while taking 5 backups to verify VACUUM INTO + prune-to-3.
	var firstBackup, lastBackup string
	for i := 1; i <= 5; i++ {
		toVer := fmt.Sprintf("0.%d.0", i+1)
		bPath, sz, migVer, err := BackupSQLite(ctx, dbPath, backupDir, "0.1.0", toVer)
		if err != nil {
			t.Fatalf("BackupSQLite #%d: %v", i, err)
		}
		if sz <= 0 {
			t.Fatalf("BackupSQLite #%d returned size %d", i, sz)
		}
		if migVer != 4 {
			t.Fatalf("BackupSQLite #%d migVer = %d, want 4", i, migVer)
		}
		if i == 1 {
			firstBackup = bPath
		}
		lastBackup = bPath
		time.Sleep(15 * time.Millisecond)
	}

	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatalf("ReadDir backups: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 pruned backups, got %d", len(entries))
	}
	if _, err := os.Stat(firstBackup); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("oldest backup %q should have been pruned", firstBackup)
	}

	// Integrity check on live DB & backup.
	if err := CheckSQLiteIntegrity(ctx, dbPath); err != nil {
		t.Fatalf("CheckSQLiteIntegrity(live): %v", err)
	}
	if err := CheckSQLiteIntegrity(ctx, lastBackup); err != nil {
		t.Fatalf("CheckSQLiteIntegrity(backup): %v", err)
	}

	// Mutate DB after backup, then close and restore!
	if _, err := db.ExecContext(ctx, `INSERT INTO goose_db_version (version_id, is_applied) VALUES (7, 1); UPDATE items SET name = 'mutated';`); err != nil {
		t.Fatalf("mutate db: %v", err)
	}
	_ = db.Close()

	// Create dummy -wal/-shm sidecars to ensure RestoreSQLiteBackup removes them.
	_ = os.WriteFile(dbPath+"-wal", []byte("stale-wal"), 0o644)
	_ = os.WriteFile(dbPath+"-shm", []byte("stale-shm"), 0o644)

	if err := RestoreSQLiteBackup(dbPath, lastBackup); err != nil {
		t.Fatalf("RestoreSQLiteBackup: %v", err)
	}

	if _, err := os.Stat(dbPath + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("-wal file was not removed on restore")
	}
	if _, err := os.Stat(dbPath + "-shm"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("-shm file was not removed on restore")
	}

	// Verify .failed-*.bak was created.
	failedMatches, _ := filepath.Glob(dbPath + ".failed-*.bak")
	if len(failedMatches) != 1 {
		t.Errorf("expected 1 .failed-*.bak file, got %v", failedMatches)
	}

	// Verify data & migration version are restored to pre-mutation state!
	migAfter, err := CurrentSQLiteMigrationVersion(ctx, dbPath)
	if err != nil || migAfter != 4 {
		t.Fatalf("migration version after restore = (%d, %v), want (4, nil)", migAfter, err)
	}
	restoredDB, err := openSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen restored db: %v", err)
	}
	defer restoredDB.Close()
	var name string
	if err := restoredDB.QueryRowContext(ctx, `SELECT name FROM items LIMIT 1`).Scan(&name); err != nil {
		t.Fatalf("query restored row: %v", err)
	}
	if name != "initial" {
		t.Fatalf("restored item name = %q, want %q", name, "initial")
	}

	// Verify CheckSQLiteIntegrity fails on a corrupted file.
	corruptPath := filepath.Join(tmpDir, "corrupt.db")
	if err := os.WriteFile(corruptPath, []byte("this is not a valid sqlite database header!!"), 0o644); err != nil {
		t.Fatalf("write corrupt db: %v", err)
	}
	if err := CheckSQLiteIntegrity(ctx, corruptPath); err == nil {
		t.Fatalf("expected CheckSQLiteIntegrity to fail on corrupt file")
	}
}

func TestStageAndCommitSuccessChecksumMismatchAndSelfTestFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script mock binaries require unix")
	}

	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "vernier.db")
	createTestSQLiteDB(t, dbPath, 3)

	// Pre-populate an older stable slot 0.1.5 and an obsolete slot 0.1.1 so we test
	// PreviousStableVersion preservation AND pruning!
	for _, oldVer := range []string{"0.1.1", "0.1.5"} {
		slotBin := SlotBinaryPath(dataDir, oldVer)
		if err := os.MkdirAll(filepath.Dir(slotBin), 0o755); err != nil {
			t.Fatalf("mkdir slot %s: %v", oldVer, err)
		}
		if err := os.WriteFile(slotBin, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
			t.Fatalf("write slot %s: %v", oldVer, err)
		}
	}
	sha015, _ := FileSHA256(SlotBinaryPath(dataDir, "0.1.5"))
	sha011, _ := FileSHA256(SlotBinaryPath(dataDir, "0.1.1"))
	if err := SaveManifest(dataDir, &Manifest{
		ActiveVersion:         "0.1.5",
		PreviousStableVersion: "0.1.1",
		RolledBack: &RolledBackNotice{
			FailedVersion:   "0.1.4",
			RestoredVersion: "0.1.5",
			Reason:          "old notice",
			OccurredAt:      time.Now().UTC(),
		},
		Slots: map[string]SlotMeta{
			"0.1.1": {Version: "0.1.1", SHA256: sha011, Stable: true},
			"0.1.5": {Version: "0.1.5", SHA256: sha015, Stable: true},
		},
	}); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	assetName := AssetName("0.2.0", runtime.GOOS, runtime.GOARCH)
	goodScript := []byte("#!/bin/sh\nif [ \"$1\" = \"--self-test\" ]; then\n  echo \"vernier self-test ok version=0.2.0\"\n  exit 0\nfi\nexit 0\n")
	goodArchive := makeTarGz(t, "vernier-v0.2.0/vernier", goodScript)
	goodArchiveSHA := sha256Hex(goodArchive)

	badSelfTestScript := []byte("#!/bin/sh\necho \"broken self-test\" >&2\nexit 1\n")
	badSelfTestArchive := makeTarGz(t, "vernier", badSelfTestScript)
	badSelfTestSHA := sha256Hex(badSelfTestArchive)

	wrongVerScript := []byte("#!/bin/sh\necho \"version=0.9.9\"\nexit 0\n")
	wrongVerArchive := makeTarGz(t, "vernier", wrongVerScript)
	wrongVerSHA := sha256Hex(wrongVerArchive)

	var mode atomic.Value
	mode.Store("good")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := mode.Load().(string)
		switch r.URL.Path {
		case "/v0.2.0/checksums.txt":
			switch m {
			case "good":
				fmt.Fprintf(w, "%s  %s\n", goodArchiveSHA, assetName)
			case "bad_sha":
				fmt.Fprintf(w, "%s  %s\n", strings.Repeat("a", 64), assetName)
			case "bad_selftest":
				fmt.Fprintf(w, "%s  %s\n", badSelfTestSHA, assetName)
			case "wrong_ver":
				fmt.Fprintf(w, "%s  %s\n", wrongVerSHA, assetName)
			}
		case "/v0.2.0/" + assetName:
			switch m {
			case "good", "bad_sha":
				_, _ = w.Write(goodArchive)
			case "bad_selftest":
				_, _ = w.Write(badSelfTestArchive)
			case "wrong_ver":
				_, _ = w.Write(wrongVerArchive)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseCfg := StageConfig{
		DataDir:         dataDir,
		SQLitePath:      dbPath,
		RunningVersion:  "0.1.5",
		BaseVersion:     "0.1.0",
		DownloadBaseURL: srv.URL,
		HTTPClient:      srv.Client(),
	}

	// 1. Checksum mismatch must fail and leave manifest unchanged.
	mode.Store("bad_sha")
	if _, err := StageAndCommit(ctx, baseCfg, "0.2.0"); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("bad_sha err = %v, want ErrChecksumMismatch", err)
	}
	if m, _ := LoadManifest(dataDir); m.ActiveVersion != "0.1.5" {
		t.Fatalf("manifest modified on checksum mismatch: %+v", m)
	}

	// 2. --self-test non-zero exit must fail.
	mode.Store("bad_selftest")
	if _, err := StageAndCommit(ctx, baseCfg, "0.2.0"); !errors.Is(err, ErrSelfTestFailed) {
		t.Fatalf("bad_selftest err = %v, want ErrSelfTestFailed", err)
	}

	// 3. --self-test wrong version output must fail.
	mode.Store("wrong_ver")
	if _, err := StageAndCommit(ctx, baseCfg, "0.2.0"); !errors.Is(err, ErrSelfTestFailed) {
		t.Fatalf("wrong_ver err = %v, want ErrSelfTestFailed", err)
	}

	// 4. Success path: verify phases, progress, backup, commit, slot pruning, staging cleanup!
	mode.Store("good")
	var phases []string
	var maxDone, lastTotal int64
	cfg := baseCfg
	cfg.OnPhase = func(p string) { phases = append(phases, p) }
	cfg.OnProgress = func(done, total int64) {
		if done > maxDone {
			maxDone = done
		}
		lastTotal = total
	}

	res, err := StageAndCommit(ctx, cfg, "0.2.0")
	if err != nil {
		t.Fatalf("StageAndCommit(good): %v", err)
	}
	if res.Version != "0.2.0" || res.BinarySHA256 != sha256Hex(goodScript) {
		t.Fatalf("unexpected stage result: %+v", res)
	}
	if res.PreUpgradeBackup == "" || res.PreUpgradeMigration != 3 || res.PreUpgradeBackupSize <= 0 {
		t.Fatalf("expected SQLite pre-upgrade backup metadata, got %+v", res)
	}
	if maxDone != int64(len(goodArchive)) || lastTotal != int64(len(goodArchive)) {
		t.Errorf("progress = (%d/%d), want (%d/%d)", maxDone, lastTotal, len(goodArchive), len(goodArchive))
	}
	wantPhases := []string{PhaseDownloading, PhaseVerifying, PhaseBackingUp}
	if len(phases) != len(wantPhases) {
		t.Fatalf("phases = %v, want %v", phases, wantPhases)
	}
	for i, wp := range wantPhases {
		if phases[i] != wp {
			t.Errorf("phase[%d] = %q, want %q", i, phases[i], wp)
		}
	}

	m, err := LoadManifest(dataDir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if m.ActiveVersion != "0.2.0" {
		t.Errorf("ActiveVersion = %q, want 0.2.0", m.ActiveVersion)
	}
	if m.PreviousStableVersion != "0.1.5" {
		t.Errorf("PreviousStableVersion = %q, want 0.1.5", m.PreviousStableVersion)
	}
	if m.RolledBack != nil {
		t.Errorf("expected old RolledBack notice cleared, got %+v", m.RolledBack)
	}
	if _, exists := m.Slots["0.1.1"]; exists {
		t.Errorf("expected stale slot 0.1.1 pruned from manifest")
	}
	if _, err := os.Stat(filepath.Join(SlotsDir(dataDir), "0.1.1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected stale slot dir 0.1.1 pruned from disk")
	}
	stagingEntries, _ := os.ReadDir(StagingDir(dataDir))
	if len(stagingEntries) != 0 {
		t.Errorf("expected staging dir cleaned up, still has %d entries", len(stagingEntries))
	}
}

func TestShouldSuperviseGuardsAndAutoCleanup(t *testing.T) {
	dataDir := t.TempDir()
	slotBin := SlotBinaryPath(dataDir, "0.2.0")
	if err := os.MkdirAll(filepath.Dir(slotBin), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(slotBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write slot: %v", err)
	}
	sha, _ := FileSHA256(slotBin)
	if err := SaveManifest(dataDir, &Manifest{
		ActiveVersion: "0.2.0",
		Slots: map[string]SlotMeta{
			"0.2.0": {Version: "0.2.0", SHA256: sha},
		},
	}); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	cfg := SupervisorConfig{DataDir: dataDir, BaseVersion: "0.1.0"}
	if !ShouldSupervise(cfg) {
		t.Fatalf("ShouldSupervise = false, want true for active 0.2.0 > base 0.1.0")
	}

	// Safe mode disables supervision.
	t.Setenv(EnvSafeMode, "1")
	if ShouldSupervise(cfg) {
		t.Fatalf("ShouldSupervise should be false when VERNIER_SAFE_MODE=1")
	}
	t.Setenv(EnvSafeMode, "")

	// Already supervised child must not re-enter supervisor.
	t.Setenv(EnvSupervised, "1")
	if ShouldSupervise(cfg) {
		t.Fatalf("ShouldSupervise should be false when VERNIER_SUPERVISED=1")
	}
	t.Setenv(EnvSupervised, "")

	// Outdated ActiveVersion <= BaseVersion (newer Docker image pulled) auto-cleans!
	newerBaseCfg := SupervisorConfig{DataDir: dataDir, BaseVersion: "0.3.0"}
	if ShouldSupervise(newerBaseCfg) {
		t.Fatalf("ShouldSupervise should be false when base 0.3.0 >= active 0.2.0")
	}
	m, err := LoadManifest(dataDir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if m.ActiveVersion != "" {
		t.Errorf("expected outdated ActiveVersion cleaned up, got %q", m.ActiveVersion)
	}
	if _, err := os.Stat(filepath.Join(SlotsDir(dataDir), "0.2.0")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected outdated slot 0.2.0 pruned")
	}
}

func TestSupervisorBootCrashAutoRollbackToPreviousStableAndBase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix supervisor subprocess test")
	}

	t.Run("rollback_to_previous_stable_with_crash_log", func(t *testing.T) {
		dataDir := t.TempDir()
		addr := freeLocalAddr(t)

		baseExe := writeHelperWrapper(t, filepath.Join(dataDir, "base-vernier"), "0.1.0", "healthy", addr, "")
		prevBin := writeHelperWrapper(t, SlotBinaryPath(dataDir, "0.2.0"), "0.2.0", "healthy", addr, "")
		failBin := writeHelperWrapper(t, SlotBinaryPath(dataDir, "0.3.0"), "0.3.0", "boot_crash", addr, "")

		prevSHA, _ := FileSHA256(prevBin)
		failSHA, _ := FileSHA256(failBin)

		if err := SaveManifest(dataDir, &Manifest{
			ActiveVersion:         "0.3.0",
			PreviousStableVersion: "0.2.0",
			Slots: map[string]SlotMeta{
				"0.2.0": {Version: "0.2.0", SHA256: prevSHA, Stable: true},
				"0.3.0": {Version: "0.3.0", SHA256: failSHA, Stable: false},
			},
		}); err != nil {
			t.Fatalf("SaveManifest: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var logBuf safeBuffer
		doneCh := make(chan error, 1)
		go func() {
			doneCh <- RunSupervisor(ctx, SupervisorConfig{
				DataDir:             dataDir,
				BaseExe:             baseExe,
				BaseVersion:         "0.1.0",
				ListenAddr:          addr,
				ChildArgs:           []string{},
				Stdout:              &logBuf,
				Stderr:              &logBuf,
				BootTimeout:         2 * time.Second,
				StableAfter:         400 * time.Millisecond,
				HealthPollInterval:  100 * time.Millisecond,
				MaxBootAttempts:     2,
				GracefulStopTimeout: 2 * time.Second,
			})
		}()

		waitForHealthVersion(t, addr, "0.2.0", 8*time.Second)

		m, err := LoadManifest(dataDir)
		if err != nil {
			t.Fatalf("LoadManifest: %v", err)
		}
		if m.ActiveVersion != "0.2.0" {
			t.Errorf("ActiveVersion = %q, want 0.2.0", m.ActiveVersion)
		}
		if m.RolledBack == nil {
			t.Fatalf("expected RolledBack notice recorded")
		}
		if m.RolledBack.FailedVersion != "0.3.0" || m.RolledBack.RestoredVersion != "0.2.0" {
			t.Errorf("RolledBack versions = %+v", m.RolledBack)
		}
		if !strings.Contains(m.RolledBack.CrashLogTail, "simulated panic on startup") {
			t.Errorf("CrashLogTail missing crash output: %q", m.RolledBack.CrashLogTail)
		}

		cancel()
		if err := <-doneCh; err != nil {
			t.Fatalf("RunSupervisor returned err: %v", err)
		}
	})

	t.Run("rollback_to_base_binary", func(t *testing.T) {
		dataDir := t.TempDir()
		addr := freeLocalAddr(t)

		baseExe := writeHelperWrapper(t, filepath.Join(dataDir, "base-vernier"), "0.1.0", "healthy", addr, "")
		failBin := writeHelperWrapper(t, SlotBinaryPath(dataDir, "0.2.0"), "0.2.0", "boot_crash", addr, "")
		failSHA, _ := FileSHA256(failBin)

		if err := SaveManifest(dataDir, &Manifest{
			ActiveVersion: "0.2.0",
			Slots: map[string]SlotMeta{
				"0.2.0": {Version: "0.2.0", SHA256: failSHA, Stable: false},
			},
		}); err != nil {
			t.Fatalf("SaveManifest: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var logBuf safeBuffer
		doneCh := make(chan error, 1)
		go func() {
			doneCh <- RunSupervisor(ctx, SupervisorConfig{
				DataDir:             dataDir,
				BaseExe:             baseExe,
				BaseVersion:         "0.1.0",
				ListenAddr:          addr,
				ChildArgs:           []string{},
				Stdout:              &logBuf,
				Stderr:              &logBuf,
				BootTimeout:         2 * time.Second,
				StableAfter:         400 * time.Millisecond,
				HealthPollInterval:  100 * time.Millisecond,
				MaxBootAttempts:     2,
				GracefulStopTimeout: 2 * time.Second,
			})
		}()

		waitForHealthVersion(t, addr, "0.1.0", 8*time.Second)

		m, err := LoadManifest(dataDir)
		if err != nil {
			t.Fatalf("LoadManifest: %v", err)
		}
		if m.ActiveVersion != "" {
			t.Errorf("ActiveVersion = %q, want empty (base)", m.ActiveVersion)
		}
		if m.RolledBack == nil || m.RolledBack.FailedVersion != "0.2.0" || m.RolledBack.RestoredVersion != "0.1.0" {
			t.Fatalf("unexpected RolledBack notice: %+v", m.RolledBack)
		}
		if !strings.Contains(m.RolledBack.CrashLogTail, "FATAL boot failure in vernier v0.2.0") {
			t.Errorf("CrashLogTail missing stderr: %q", m.RolledBack.CrashLogTail)
		}

		cancel()
		if err := <-doneCh; err != nil {
			t.Fatalf("RunSupervisor returned err: %v", err)
		}
	})
}

func TestSupervisorAutoDBRestoreOnSchemaAdvanceCrash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix supervisor subprocess test")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	addr := freeLocalAddr(t)
	dbPath := filepath.Join(dataDir, "vernier.db")
	createTestSQLiteDB(t, dbPath, 5)

	backupPath, backupSize, migVer, err := BackupSQLite(ctx, dbPath, BackupsDir(dataDir), "0.1.0", "0.2.0")
	if err != nil {
		t.Fatalf("BackupSQLite: %v", err)
	}
	if migVer != 5 {
		t.Fatalf("expected migVer=5, got %d", migVer)
	}

	baseExe := writeHelperWrapper(t, filepath.Join(dataDir, "base-vernier"), "0.1.0", "healthy", addr, dbPath)
	failBin := writeHelperWrapper(t, SlotBinaryPath(dataDir, "0.2.0"), "0.2.0", "migrate_then_crash", addr, dbPath)
	failSHA, _ := FileSHA256(failBin)

	if err := SaveManifest(dataDir, &Manifest{
		ActiveVersion: "0.2.0",
		Slots: map[string]SlotMeta{
			"0.2.0": {
				Version:                "0.2.0",
				SHA256:                 failSHA,
				PreUpgradeBackup:       backupPath,
				PreUpgradeBackupSize:   backupSize,
				PreUpgradeBackupAt:     time.Now().UTC(),
				PreUpgradeMigrationVer: migVer,
			},
		},
	}); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	var logBuf safeBuffer
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- RunSupervisor(ctx, SupervisorConfig{
			DataDir:             dataDir,
			BaseExe:             baseExe,
			BaseVersion:         "0.1.0",
			ListenAddr:          addr,
			SQLitePath:          dbPath,
			ChildArgs:           []string{},
			Stdout:              &logBuf,
			Stderr:              &logBuf,
			BootTimeout:         2 * time.Second,
			StableAfter:         400 * time.Millisecond,
			HealthPollInterval:  100 * time.Millisecond,
			MaxBootAttempts:     2,
			GracefulStopTimeout: 2 * time.Second,
		})
	}()

	waitForHealthVersion(t, addr, "0.1.0", 8*time.Second)

	m, err := LoadManifest(dataDir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if m.RolledBack == nil || !m.RolledBack.DatabaseRestored {
		t.Fatalf("expected DatabaseRestored=true, got %+v", m.RolledBack)
	}

	// Verify DB schema version rolled back to 5 and pre-upgrade row is intact!
	gotMig, err := CurrentSQLiteMigrationVersion(ctx, dbPath)
	if err != nil || gotMig != 5 {
		t.Fatalf("migration version after auto-DB-restore = (%d, %v), want 5", gotMig, err)
	}
	db, err := openSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM items WHERE name = 'before_upgrade'`).Scan(&count); err != nil {
		t.Fatalf("query items: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 'before_upgrade' row restored, count = %d", count)
	}

	cancel()
	if err := <-doneCh; err != nil {
		t.Fatalf("RunSupervisor: %v", err)
	}
}

func TestSupervisorSeamlessSwitchOnExitCode42(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix supervisor subprocess test")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	addr := freeLocalAddr(t)

	baseExe := writeHelperWrapper(t, filepath.Join(dataDir, "base-vernier"), "0.1.0", "healthy", addr, "")
	v2Bin := writeHelperWrapper(t, SlotBinaryPath(dataDir, "0.2.0"), "0.2.0", "healthy", addr, "")
	v3Bin := writeHelperWrapper(t, SlotBinaryPath(dataDir, "0.3.0"), "0.3.0", "healthy", addr, "")
	v2SHA, _ := FileSHA256(v2Bin)
	v3SHA, _ := FileSHA256(v3Bin)

	if err := SaveManifest(dataDir, &Manifest{
		ActiveVersion: "0.2.0",
		Slots: map[string]SlotMeta{
			"0.2.0": {Version: "0.2.0", SHA256: v2SHA, Stable: true},
			"0.3.0": {Version: "0.3.0", SHA256: v3SHA, Stable: false},
		},
	}); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	var logBuf safeBuffer
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- RunSupervisor(ctx, SupervisorConfig{
			DataDir:             dataDir,
			BaseExe:             baseExe,
			BaseVersion:         "0.1.0",
			ListenAddr:          addr,
			ChildArgs:           []string{},
			Stdout:              &logBuf,
			Stderr:              &logBuf,
			BootTimeout:         2 * time.Second,
			StableAfter:         400 * time.Millisecond,
			HealthPollInterval:  100 * time.Millisecond,
			MaxBootAttempts:     2,
			GracefulStopTimeout: 2 * time.Second,
		})
	}()

	waitForHealthVersion(t, addr, "0.2.0", 5*time.Second)

	// Update manifest to 0.3.0 and instruct v0.2.0 child to exit with code 42!
	m, _ := LoadManifest(dataDir)
	m.PreviousStableVersion = "0.2.0"
	m.ActiveVersion = "0.3.0"
	if err := SaveManifest(dataDir, m); err != nil {
		t.Fatalf("SaveManifest(0.3.0): %v", err)
	}
	triggerChildEndpoint(t, addr, "/exit42")

	// Supervisor should seamlessly launch 0.3.0 and mark it stable after StableAfter!
	waitForHealthVersion(t, addr, "0.3.0", 5*time.Second)
	waitForCondition(t, 3*time.Second, func() bool {
		cur, err := LoadManifest(dataDir)
		return err == nil && cur.Slots["0.3.0"].Stable
	}, "slot 0.3.0 to be marked stable")

	cancel()
	if err := <-doneCh; err != nil {
		t.Fatalf("RunSupervisor: %v", err)
	}
}

func TestSupervisorCrashLoopAutoRollback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix supervisor subprocess test")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	addr := freeLocalAddr(t)

	baseExe := writeHelperWrapper(t, filepath.Join(dataDir, "base-vernier"), "0.1.0", "healthy", addr, "")
	v2Bin := writeHelperWrapper(t, SlotBinaryPath(dataDir, "0.2.0"), "0.2.0", "crash_loop", addr, "")
	v2SHA, _ := FileSHA256(v2Bin)

	if err := SaveManifest(dataDir, &Manifest{
		ActiveVersion: "0.2.0",
		Slots: map[string]SlotMeta{
			"0.2.0": {Version: "0.2.0", SHA256: v2SHA, Stable: false},
		},
	}); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	var logBuf safeBuffer
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- RunSupervisor(ctx, SupervisorConfig{
			DataDir:             dataDir,
			BaseExe:             baseExe,
			BaseVersion:         "0.1.0",
			ListenAddr:          addr,
			ChildArgs:           []string{},
			Stdout:              &logBuf,
			Stderr:              &logBuf,
			BootTimeout:         2 * time.Second,
			StableAfter:         300 * time.Millisecond,
			HealthPollInterval:  80 * time.Millisecond,
			MaxBootAttempts:     2,
			CrashLoopLimit:      3,
			CrashLoopWindow:     30 * time.Second,
			GracefulStopTimeout: 2 * time.Second,
		})
	}()

	// Wait for v0.2.0 to become Stable=true first.
	waitForHealthVersion(t, addr, "0.2.0", 5*time.Second)
	waitForCondition(t, 3*time.Second, func() bool {
		m, err := LoadManifest(dataDir)
		return err == nil && m.Slots["0.2.0"].Stable
	}, "slot 0.2.0 to reach Stable=true")

	// Trigger 3 crashes within CrashLoopWindow.
	for i := 1; i <= 3; i++ {
		waitForHealthVersion(t, addr, "0.2.0", 5*time.Second)
		triggerChildEndpoint(t, addr, "/crash")
		if i < 3 {
			// Give child a moment to exit before next health probe hits restarted instance.
			time.Sleep(150 * time.Millisecond)
		}
	}

	// After 3rd crash, watchdog should automatically roll back to base 0.1.0!
	waitForHealthVersion(t, addr, "0.1.0", 6*time.Second)

	m, err := LoadManifest(dataDir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if m.ActiveVersion != "" {
		t.Errorf("ActiveVersion = %q, want empty (base)", m.ActiveVersion)
	}
	if m.RolledBack == nil || m.RolledBack.FailedVersion != "0.2.0" || m.RolledBack.RestoredVersion != "0.1.0" {
		t.Fatalf("unexpected RolledBack notice: %+v", m.RolledBack)
	}
	if !strings.Contains(m.RolledBack.Reason, "crash loop") {
		t.Errorf("expected crash loop reason, got %q", m.RolledBack.Reason)
	}
	if !strings.Contains(m.RolledBack.CrashLogTail, "FATAL runtime crash triggered") {
		t.Errorf("expected crash log tail captured, got %q", m.RolledBack.CrashLogTail)
	}

	cancel()
	if err := <-doneCh; err != nil {
		t.Fatalf("RunSupervisor: %v", err)
	}
}

func TestCLIRollbackLiveSignalAndPendingDBRestore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix SIGUSR2 CLI rollback test")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	addr := freeLocalAddr(t)
	dbPath := filepath.Join(dataDir, "vernier.db")
	createTestSQLiteDB(t, dbPath, 2)

	backupPath, backupSize, migVer, err := BackupSQLite(ctx, dbPath, BackupsDir(dataDir), "0.1.0", "0.2.0")
	if err != nil {
		t.Fatalf("BackupSQLite: %v", err)
	}

	// Mutate DB after backup so we can confirm supervisor restores it on SIGUSR2 rollback!
	db, err := openSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("openSQLite: %v", err)
	}
	_, _ = db.ExecContext(ctx, `UPDATE items SET name = 'after_v2_mutation'`)
	_ = db.Close()

	baseExe := writeHelperWrapper(t, filepath.Join(dataDir, "base-vernier"), "0.1.0", "healthy", addr, dbPath)
	v2Bin := writeHelperWrapper(t, SlotBinaryPath(dataDir, "0.2.0"), "0.2.0", "healthy", addr, dbPath)
	v2SHA, _ := FileSHA256(v2Bin)

	if err := SaveManifest(dataDir, &Manifest{
		ActiveVersion: "0.2.0",
		Slots: map[string]SlotMeta{
			"0.2.0": {
				Version:                "0.2.0",
				SHA256:                 v2SHA,
				Stable:                 true,
				PreUpgradeBackup:       backupPath,
				PreUpgradeBackupSize:   backupSize,
				PreUpgradeBackupAt:     time.Now().UTC(),
				PreUpgradeMigrationVer: migVer,
			},
		},
	}); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	var logBuf safeBuffer
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- RunSupervisor(ctx, SupervisorConfig{
			DataDir:             dataDir,
			BaseExe:             baseExe,
			BaseVersion:         "0.1.0",
			ListenAddr:          addr,
			SQLitePath:          dbPath,
			ChildArgs:           []string{},
			Stdout:              &logBuf,
			Stderr:              &logBuf,
			BootTimeout:         2 * time.Second,
			StableAfter:         400 * time.Millisecond,
			HealthPollInterval:  100 * time.Millisecond,
			GracefulStopTimeout: 2 * time.Second,
		})
	}()

	waitForHealthVersion(t, addr, "0.2.0", 5*time.Second)

	// Trigger CLI rollback with restoreDB=true while supervisor is running!
	res, err := RunCLIRollback(dataDir, dbPath, "base", true)
	if err != nil {
		t.Fatalf("RunCLIRollback: %v", err)
	}
	if !res.SignaledSupervisor || !res.DatabaseRestoreQueued {
		t.Fatalf("expected SignaledSupervisor=true and DatabaseRestoreQueued=true, got %+v", res)
	}

	// Supervisor should receive SIGUSR2, stop v0.2.0, restore SQLite backup, and launch base v0.1.0!
	waitForHealthVersion(t, addr, "0.1.0", 6*time.Second)

	// Confirm DB restored!
	checkDB, err := openSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer checkDB.Close()
	var itemName string
	if err := checkDB.QueryRowContext(ctx, `SELECT name FROM items LIMIT 1`).Scan(&itemName); err != nil {
		t.Fatalf("query item: %v", err)
	}
	if itemName != "before_upgrade" {
		t.Fatalf("expected restored item 'before_upgrade', got %q", itemName)
	}

	cancel()
	if err := <-doneCh; err != nil {
		t.Fatalf("RunSupervisor: %v", err)
	}
}

func TestManagerCheckerPreferencesUpdateAndRollback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script mock binary requires unix")
	}

	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "vernier.db")
	createTestSQLiteDB(t, dbPath, 1)

	remoteChangelog := `# Changelog

## [0.3.0-beta.1] - 2026-12-12

Beta preview.

### Preview
- Beta channel feature

## [0.2.0] - 2026-12-10

Stable release.

### Features
- Stable update feature

## [0.1.0] - 2026-12-02

Initial version.

### Core
- Initial release
`

	assetName := AssetName("0.2.0", runtime.GOOS, runtime.GOARCH)
	goodScript := []byte("#!/bin/sh\necho \"version=0.2.0\"\nexit 0\n")
	goodArchive := makeTarGz(t, "vernier", goodScript)
	goodArchiveSHA := sha256Hex(goodArchive)

	var changelogHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/CHANGELOG.md":
			changelogHits.Add(1)
			_, _ = w.Write([]byte(remoteChangelog))
		case "/v0.2.0/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", goodArchiveSHA, assetName)
		case "/v0.2.0/" + assetName:
			_, _ = w.Write(goodArchive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Seed a fresh auto-rollback notice to test ConsumeFreshRollbackEvent + DismissNoticeOnly.
	if err := SaveManifest(dataDir, &Manifest{
		RolledBack: &RolledBackNotice{
			FailedVersion:   "0.1.9",
			RestoredVersion: "0.1.0",
			Reason:          "boot crash",
			OccurredAt:      time.Now().UTC(),
		},
	}); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	var restartCode atomic.Int32
	restartCh := make(chan int, 2)
	supervised := true
	mgr := NewManager(ManagerConfig{
		DataDir:             dataDir,
		SQLitePath:          dbPath,
		CurrentVersion:      "0.1.0",
		BaseVersion:         "0.1.0",
		Supervised:          &supervised,
		RepoSlug:            "example/vernier",
		EmbeddedChangelog:   remoteChangelog,
		DefaultCheckEnabled: true,
		DefaultChannel:      ChannelStable,
		ChangelogURL:        srv.URL + "/CHANGELOG.md",
		DownloadBaseURL:     srv.URL,
		CheckDebounce:       30 * time.Second,
		HTTPClient:          srv.Client(),
		TriggerRestart: func(code int) {
			restartCode.Store(int32(code))
			restartCh <- code
		},
	})

	// 1. ConsumeFreshRollbackEvent returns notice exactly once, while UI still sees RolledBack until dismissed.
	ev1 := mgr.ConsumeFreshRollbackEvent()
	if ev1 == nil || ev1.FailedVersion != "0.1.9" {
		t.Fatalf("first ConsumeFreshRollbackEvent = %+v", ev1)
	}
	if ev2 := mgr.ConsumeFreshRollbackEvent(); ev2 != nil {
		t.Fatalf("second ConsumeFreshRollbackEvent should be nil, got %+v", ev2)
	}
	info := mgr.GetVersionInfo("none")
	if info.SelfUpdate.RolledBack == nil {
		t.Fatalf("expected RolledBack still visible in GetVersionInfo before dismissal")
	}
	if len(info.WhatsNew) != 0 {
		t.Errorf("expected empty WhatsNew for since=none, got %+v", info.WhatsNew)
	}

	// Dismiss notice only.
	dismissRes, err := mgr.Rollback(RollbackRequest{DismissNoticeOnly: true})
	if err != nil || !dismissRes.OK || dismissRes.Restarting {
		t.Fatalf("DismissNoticeOnly = (%+v, %v)", dismissRes, err)
	}
	if mgr.GetVersionInfo("").SelfUpdate.RolledBack != nil {
		t.Fatalf("RolledBack should be nil after DismissNoticeOnly")
	}

	// 2. CheckNow on stable channel should surface 0.2.0 (not 0.3.0-beta.1), and second call within 30s should debounce.
	checked, err := mgr.CheckNow(ctx)
	if err != nil {
		t.Fatalf("CheckNow: %v", err)
	}
	if !checked.UpdateAvailable || checked.LatestVersion != "0.2.0" {
		t.Fatalf("stable CheckNow = (avail=%v, latest=%q), want (true, 0.2.0)", checked.UpdateAvailable, checked.LatestVersion)
	}
	if _, err := mgr.CheckNow(ctx); err != nil {
		t.Fatalf("second CheckNow: %v", err)
	}
	if hits := changelogHits.Load(); hits != 1 {
		t.Errorf("expected 30s debounce (1 HTTP hit), got %d", hits)
	}

	// 3. Switching channel to prerelease immediately exposes 0.3.0-beta.1 from cached remote changelog!
	pre := ChannelPrerelease
	enabled := false
	prefInfo, err := mgr.UpdatePreferences(&enabled, &pre)
	if err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	if prefInfo.UpdateChannel != ChannelPrerelease || prefInfo.UpdateCheckEnabled {
		t.Fatalf("unexpected preferences: channel=%q enabled=%v", prefInfo.UpdateChannel, prefInfo.UpdateCheckEnabled)
	}
	if prefInfo.LatestVersion != "0.3.0-beta.1" || len(prefInfo.Updates) != 2 {
		t.Fatalf("expected prerelease channel to expose 0.3.0-beta.1 & 0.2.0, got latest=%q len=%d", prefInfo.LatestVersion, len(prefInfo.Updates))
	}

	// 4. StartUpdate downloads, verifies, backs up SQLite, commits slot 0.2.0, and triggers ExitCodeSwitchVersion (42).
	if err := mgr.StartUpdate("0.2.0"); err != nil {
		t.Fatalf("StartUpdate: %v", err)
	}
	if err := mgr.WaitForUpdate(ctx); err != nil {
		t.Fatalf("WaitForUpdate: %v", err)
	}
	select {
	case code := <-restartCh:
		if code != ExitCodeSwitchVersion {
			t.Fatalf("restart code = %d, want %d", code, ExitCodeSwitchVersion)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for TriggerRestart")
	}
	st := mgr.GetVersionInfo("").SelfUpdate
	if st.Phase != PhaseRestarting {
		t.Fatalf("phase = %q, want %q", st.Phase, PhaseRestarting)
	}

	// 5. Simulate running inside the upgraded 0.2.0 slot and performing manual Rollback to base with RestoreDatabase=true.
	mgrV2 := NewManager(ManagerConfig{
		DataDir:           dataDir,
		SQLitePath:        dbPath,
		CurrentVersion:    "0.2.0",
		BaseVersion:       "0.1.0",
		Supervised:        &supervised,
		RepoSlug:          "example/vernier",
		EmbeddedChangelog: remoteChangelog,
		TriggerRestart: func(code int) {
			restartCh <- code
		},
	})
	v2Info := mgrV2.GetVersionInfo("0.1.0")
	if len(v2Info.WhatsNew) != 1 || v2Info.WhatsNew[0].Version != "0.2.0" {
		t.Fatalf("v2Info.WhatsNew(since=0.1.0) = %+v", v2Info.WhatsNew)
	}
	if !v2Info.SelfUpdate.OverrideActive || len(v2Info.SelfUpdate.RollbackTargets) != 1 {
		t.Fatalf("expected 1 rollback target (base), got %+v", v2Info.SelfUpdate)
	}
	if !v2Info.SelfUpdate.RollbackTargets[0].HasDatabaseBackup {
		t.Fatalf("expected rollback target to report HasDatabaseBackup=true: %+v", v2Info.SelfUpdate.RollbackTargets[0])
	}

	rbRes, err := mgrV2.Rollback(RollbackRequest{Target: "base", RestoreDatabase: true})
	if err != nil || !rbRes.OK || !rbRes.Restarting || rbRes.TargetVersion != "0.1.0" {
		t.Fatalf("Rollback(base, restoreDB) = (%+v, %v)", rbRes, err)
	}
	select {
	case code := <-restartCh:
		if code != ExitCodeSwitchVersion {
			t.Fatalf("rollback restart code = %d, want 42", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for rollback TriggerRestart")
	}

	mAfter, _ := LoadManifest(dataDir)
	if mAfter.ActiveVersion != "" || mAfter.PendingRestoreBackup == "" {
		t.Fatalf("expected ActiveVersion=\"\" and PendingRestoreBackup set, got %+v", mAfter)
	}
}

func TestSupervisorHealthTimeoutRingBufferAndHTTPSRedirect(t *testing.T) {
	// 1. Ring buffer caps at 8 KiB tail cleanly even across wrap-around.
	rb := newRingBuffer(64)
	for i := 0; i < 20; i++ {
		_, _ = rb.Write([]byte(fmt.Sprintf("line-%02d\n", i)))
	}
	tail := rb.String()
	if len(tail) > 64 {
		t.Fatalf("ring buffer len = %d, want <= 64", len(tail))
	}
	if !strings.Contains(tail, "line-19") || strings.Contains(tail, "line-00") {
		t.Fatalf("ring buffer tail did not retain latest lines: %q", tail)
	}

	// 2. Default HTTP client rejects redirects to plain HTTP.
	client := defaultSecureHTTPClient()
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/downgraded", nil)
	if err := client.CheckRedirect(req, []*http.Request{req}); err == nil {
		t.Fatalf("expected defaultSecureHTTPClient to reject non-HTTPS redirect")
	}
	httpsReq, _ := http.NewRequest(http.MethodGet, "https://example.com/ok", nil)
	if err := client.CheckRedirect(httpsReq, []*http.Request{httpsReq}); err != nil {
		t.Fatalf("expected HTTPS redirect allowed, got %v", err)
	}

	// 3. Supervisor BootTimeout auto-rollback when child hangs without serving /healthz.
	if runtime.GOOS == "windows" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	addr := freeLocalAddr(t)
	baseExe := writeHelperWrapper(t, filepath.Join(dataDir, "base-vernier"), "0.1.0", "healthy", addr, "")
	hangBin := writeHelperWrapper(t, SlotBinaryPath(dataDir, "0.2.0"), "0.2.0", "health_timeout", addr, "")
	hangSHA, _ := FileSHA256(hangBin)

	if err := SaveManifest(dataDir, &Manifest{
		ActiveVersion: "0.2.0",
		Slots: map[string]SlotMeta{
			"0.2.0": {Version: "0.2.0", SHA256: hangSHA},
		},
	}); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	var logBuf safeBuffer
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- RunSupervisor(ctx, SupervisorConfig{
			DataDir:             dataDir,
			BaseExe:             baseExe,
			BaseVersion:         "0.1.0",
			ListenAddr:          addr,
			ChildArgs:           []string{},
			Stdout:              &logBuf,
			Stderr:              &logBuf,
			BootTimeout:         400 * time.Millisecond,
			StableAfter:         300 * time.Millisecond,
			HealthPollInterval:  80 * time.Millisecond,
			MaxBootAttempts:     2,
			GracefulStopTimeout: 1 * time.Second,
		})
	}()

	waitForHealthVersion(t, addr, "0.1.0", 6*time.Second)

	m, err := LoadManifest(dataDir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if m.RolledBack == nil || m.RolledBack.FailedVersion != "0.2.0" || m.RolledBack.RestoredVersion != "0.1.0" {
		t.Fatalf("expected health-timeout rollback notice, got %+v", m.RolledBack)
	}
	if !strings.Contains(m.RolledBack.Reason, "timed out") {
		t.Errorf("expected timeout reason, got %q", m.RolledBack.Reason)
	}

	cancel()
	if err := <-doneCh; err != nil {
		t.Fatalf("RunSupervisor: %v", err)
	}
}

// --- Test Helpers ---

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func freeLocalAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate free port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func writeHelperWrapper(t *testing.T, dstPath, ver, mode, addr, sqlitePath string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(dstPath), err)
	}
	testBin, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	script := fmt.Sprintf(`#!/bin/sh
export VERNIER_TEST_HELPER=1
export VERNIER_TEST_VERSION=%q
export VERNIER_TEST_MODE=%q
export VERNIER_TEST_ADDR=%q
export VERNIER_TEST_SQLITE=%q
exec %q -test.run='^TestHelperSupervisorChild$'
`, ver, mode, addr, sqlitePath, testBin)
	if err := os.WriteFile(dstPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write wrapper %s: %v", dstPath, err)
	}
	return dstPath
}

func waitForHealthVersion(t *testing.T, addr, wantVersion string, timeout time.Duration) {
	t.Helper()
	client := &http.Client{
		Timeout: 500 * time.Millisecond,
		Transport: &http.Transport{
			DisableKeepAlives: true,
		},
	}
	url := "http://" + addr + "/healthz"
	deadline := time.Now().Add(timeout)
	var lastSeen string
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var p struct {
					Status  string `json:"status"`
					Version string `json:"version"`
				}
				if json.Unmarshal(body, &p) == nil && p.Status == "ok" {
					lastSeen = p.Version
					if p.Version == wantVersion {
						return
					}
				}
			}
		}
		time.Sleep(60 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s to report version %q (last seen: %q)", url, wantVersion, lastSeen)
}

func triggerChildEndpoint(t *testing.T, addr, path string) {
	t.Helper()
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
		},
	}
	resp, err := client.Post("http://"+addr+path, "text/plain", nil)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	_ = resp.Body.Close()
}

func waitForCondition(t *testing.T, timeout time.Duration, pred func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func createTestSQLiteDB(t *testing.T, dbPath string, migrationVer int64) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	stmts := []string{
		`PRAGMA journal_mode = WAL;`,
		`CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY AUTOINCREMENT, version_id INTEGER NOT NULL, is_applied INTEGER NOT NULL);`,
		fmt.Sprintf(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, 1), (%d, 1);`, migrationVer),
		`CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL);`,
		`INSERT INTO items (name) VALUES ('before_upgrade');`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("exec %q: %v", s, err)
		}
	}
}

func makeTarGz(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	hdr := &tar.Header{
		Name:     name,
		Mode:     0o755,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("tar WriteHeader: %v", err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatalf("tar Write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("gzip Close: %v", err)
	}
	return buf.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestGitHubReleasesCheckAndPrereleaseDefaultChannel(t *testing.T) {
	ctx := context.Background()

	// 1. Auto-channel selection when DefaultChannel is empty:
	//    pre-release binary -> "prerelease"; stable binary -> "stable".
	preMgr := NewManager(ManagerConfig{
		DataDir:        t.TempDir(),
		CurrentVersion: "0.1.0-beta.1",
		RepoSlug:       "example/vernier",
	})
	if got := preMgr.GetVersionInfo("").UpdateChannel; got != ChannelPrerelease {
		t.Fatalf("pre-release binary default UpdateChannel = %q, want %q", got, ChannelPrerelease)
	}

	stableMgr := NewManager(ManagerConfig{
		DataDir:        t.TempDir(),
		CurrentVersion: "0.1.0",
		RepoSlug:       "example/vernier",
	})
	if got := stableMgr.GetVersionInfo("").UpdateChannel; got != ChannelStable {
		t.Fatalf("stable binary default UpdateChannel = %q, want %q", got, ChannelStable)
	}

	// 2. GitHub Releases API filters out drafts, rolling "latest", and releases missing
	//    checksums.txt or current-platform binary archives (preventing 404 during CI builds).
	readyVer := "0.2.0-beta.1"
	readyAsset := AssetName(readyVer, runtime.GOOS, runtime.GOARCH)

	var rateLimitMode atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases":
			if rateLimitMode.Load() {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[
				{
					"tag_name": "v0.2.0-beta.3",
					"draft": true,
					"prerelease": true,
					"published_at": "2026-12-05T00:00:00Z",
					"body": "## [0.2.0-beta.3] - 2026-12-05\n\nDraft still uploading.",
					"assets": [{"name":"checksums.txt"},{"name":%q}]
				},
				{
					"tag_name": "v0.2.0-beta.2",
					"draft": false,
					"prerelease": true,
					"published_at": "2026-12-04T00:00:00Z",
					"body": "## [0.2.0-beta.2] - 2026-12-04\n\nMissing platform binary.",
					"assets": [{"name":"checksums.txt"}]
				},
				{
					"tag_name": "latest",
					"draft": false,
					"prerelease": false,
					"published_at": "2026-12-03T00:00:00Z",
					"body": "Rolling alias",
					"assets": [{"name":"checksums.txt"}]
				},
				{
					"tag_name": "v0.2.0-beta.1",
					"draft": false,
					"prerelease": true,
					"published_at": "2026-12-03T00:00:00Z",
					"body": "## [0.2.0-beta.1] - 2026-12-03\n\nReady beta release.\n\n### Added\n- Verified asset check",
					"assets": [{"name":"checksums.txt"},{"name":%q}]
				}
			]`, AssetName("0.2.0-beta.3", runtime.GOOS, runtime.GOARCH), readyAsset)
		case "/CHANGELOG.md":
			// Even though main's CHANGELOG.md already advertises 0.2.0-beta.3,
			// CheckNow must only use it when /releases hits 403/429 rate-limit!
			_, _ = w.Write([]byte("## [0.2.0-beta.3] - 2026-12-05\n\nFrom changelog fallback.\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := NewManager(ManagerConfig{
		DataDir:        t.TempDir(),
		CurrentVersion: "0.1.0-beta.1",
		RepoSlug:       "example/vernier",
		ReleasesAPIURL: srv.URL + "/releases",
		ChangelogURL:   srv.URL + "/CHANGELOG.md",
		CheckDebounce:  1 * time.Millisecond,
		HTTPClient:     srv.Client(),
	})

	info, err := mgr.CheckNow(ctx)
	if err != nil {
		t.Fatalf("CheckNow via ReleasesAPIURL failed: %v", err)
	}
	if !info.UpdateAvailable || info.LatestVersion != readyVer || len(info.Updates) != 1 {
		t.Fatalf("CheckNow = (avail=%v, latest=%q, updates=%+v), want only %q",
			info.UpdateAvailable, info.LatestVersion, info.Updates, readyVer)
	}
	if info.Updates[0].Summary != "Ready beta release." {
		t.Errorf("parsed release summary = %q, want %q", info.Updates[0].Summary, "Ready beta release.")
	}

	// 3. When GitHub API returns 429 rate-limit, CheckNow gracefully falls back to CHANGELOG.md.
	time.Sleep(5 * time.Millisecond)
	rateLimitMode.Store(true)
	fbInfo, err := mgr.CheckNow(ctx)
	if err != nil {
		t.Fatalf("CheckNow rate-limit fallback failed: %v", err)
	}
	if !fbInfo.UpdateAvailable || fbInfo.LatestVersion != "0.2.0-beta.3" {
		t.Fatalf("fallback CheckNow = (avail=%v, latest=%q), want 0.2.0-beta.3", fbInfo.UpdateAvailable, fbInfo.LatestVersion)
	}
}

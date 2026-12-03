package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/yreidev/vernier/internal/release"
)

const (
	DefaultBootTimeout         = 20 * time.Second
	DefaultStableAfter         = 30 * time.Second
	DefaultHealthPollInterval  = 1 * time.Second
	DefaultMaxBootAttempts     = 2
	DefaultCrashLoopLimit      = 3
	DefaultCrashLoopWindow     = 5 * time.Minute
	DefaultGracefulStopTimeout = 15 * time.Second

	crashLogTailBytes = 8 * 1024 // 8 KiB ring buffer
)

// SupervisorConfig configures the built-in parent Watchdog Supervisor.
type SupervisorConfig struct {
	DataDir     string
	BaseExe     string
	BaseVersion string
	ListenAddr  string
	HealthURL   string // optional; derived from ListenAddr when empty
	SQLitePath  string // empty when using PostgreSQL

	ChildArgs  []string     // nil defaults to os.Args[1:]; non-nil (including empty) is passed as-is
	ChildEnv   []string     // nil defaults to os.Environ()
	Stdout     io.Writer    // defaults to os.Stdout
	Stderr     io.Writer    // defaults to os.Stderr
	HTTPClient *http.Client // optional health probe client
	Logger     *slog.Logger

	BootTimeout         time.Duration
	StableAfter         time.Duration
	HealthPollInterval  time.Duration
	MaxBootAttempts     int
	CrashLoopLimit      int
	CrashLoopWindow     time.Duration
	GracefulStopTimeout time.Duration
}

// RollbackResult describes the outcome of a CLI rollback command.
type RollbackResult struct {
	PreviousActiveVersion string
	TargetVersion         string // "" means base binary
	DatabaseRestored      bool
	DatabaseRestoreQueued bool
	SignaledSupervisor    bool
	SupervisorPID         int
	Message               string
}

func (c SupervisorConfig) withDefaults() SupervisorConfig {
	if c.BootTimeout <= 0 {
		c.BootTimeout = DefaultBootTimeout
	}
	if c.StableAfter <= 0 {
		c.StableAfter = DefaultStableAfter
	}
	if c.HealthPollInterval <= 0 {
		c.HealthPollInterval = DefaultHealthPollInterval
	}
	if c.MaxBootAttempts <= 0 {
		c.MaxBootAttempts = DefaultMaxBootAttempts
	}
	if c.CrashLoopLimit <= 0 {
		c.CrashLoopLimit = DefaultCrashLoopLimit
	}
	if c.CrashLoopWindow <= 0 {
		c.CrashLoopWindow = DefaultCrashLoopWindow
	}
	if c.GracefulStopTimeout <= 0 {
		c.GracefulStopTimeout = DefaultGracefulStopTimeout
	}
	if c.Stdout == nil {
		c.Stdout = os.Stdout
	}
	if c.Stderr == nil {
		c.Stderr = os.Stderr
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	if strings.TrimSpace(c.HealthURL) == "" {
		c.HealthURL = DeriveHealthURL(c.ListenAddr)
	}
	return c
}

// DeriveHealthURL constructs a local http://127.0.0.1:<port>/healthz probe URL
// from a Go HTTP listen address such as ":8080", "0.0.0.0:18080", or "[::]:8080".
func DeriveHealthURL(listenAddr string) string {
	addr := strings.TrimSpace(listenAddr)
	if addr == "" {
		return "http://127.0.0.1:8080/healthz"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		// Handle bare port or unusual format gracefully.
		trimmed := strings.TrimPrefix(addr, ":")
		if _, pErr := strconv.Atoi(trimmed); pErr == nil {
			return fmt.Sprintf("http://127.0.0.1:%s/healthz", trimmed)
		}
		return "http://127.0.0.1:8080/healthz"
	}
	switch strings.TrimSpace(host) {
	case "", "0.0.0.0", "::", "*":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz"
}

// ShouldSupervise determines whether the current process should enter Watchdog
// Supervisor mode instead of serving traffic directly.
//
// Returns false when:
//   - VERNIER_SAFE_MODE=1 (or true)
//   - VERNIER_SUPERVISED=1 (already running as a supervised child)
//   - Platform does not support in-place self-update (e.g. Windows)
//   - manifest.json has no runnable ActiveVersion strictly greater than BaseVersion
//
// When ActiveVersion <= BaseVersion (for example after pulling a newer Docker image
// or upgrading the base binary externally), ShouldSupervise automatically clears the
// outdated override and prunes stale slots before returning false.
func ShouldSupervise(cfg SupervisorConfig) bool {
	if isSafeModeEnv() {
		return false
	}
	if os.Getenv(EnvSupervised) == "1" {
		return false
	}
	if ok, _ := SupportedPlatform(); !ok {
		return false
	}
	if strings.TrimSpace(cfg.DataDir) == "" {
		return false
	}

	m, err := LoadManifest(cfg.DataDir)
	if err != nil || m.ActiveVersion == "" {
		return false
	}

	if release.Valid(cfg.BaseVersion) && release.Valid(m.ActiveVersion) &&
		release.Compare(m.ActiveVersion, cfg.BaseVersion) <= 0 {
		// Base binary is newer than or equal to the active override slot; clean up override.
		m.ActiveVersion = ""
		if m.PreviousStableVersion != "" && release.Valid(m.PreviousStableVersion) &&
			release.Compare(m.PreviousStableVersion, cfg.BaseVersion) <= 0 {
			m.PreviousStableVersion = ""
		}
		_ = PruneSlots(cfg.DataDir, m)
		_ = SaveManifest(cfg.DataDir, m)
		return false
	}

	_, ok := VerifySlotBinary(cfg.DataDir, m, m.ActiveVersion)
	return ok
}

// ApplyPendingRestoreIfNeeded restores manifest.PendingRestoreBackup over sqlitePath
// if scheduled, clearing the pending marker atomically afterward.
func ApplyPendingRestoreIfNeeded(dataDir, sqlitePath string) (bool, error) {
	if strings.TrimSpace(dataDir) == "" || strings.TrimSpace(sqlitePath) == "" {
		return false, nil
	}
	m, err := LoadManifest(dataDir)
	if err != nil {
		return false, err
	}
	backup := strings.TrimSpace(m.PendingRestoreBackup)
	if backup == "" {
		return false, nil
	}

	restoreErr := RestoreSQLiteBackup(sqlitePath, backup)
	m.PendingRestoreBackup = ""
	saveErr := SaveManifest(dataDir, m)
	if restoreErr != nil {
		return false, restoreErr
	}
	if saveErr != nil {
		return true, saveErr
	}
	return true, nil
}

// RunSupervisor runs the built-in parent Watchdog Supervisor loop until ctx is
// cancelled, SIGINT/SIGTERM is received, or a supervised child exits cleanly (code 0).
func RunSupervisor(ctx context.Context, cfg SupervisorConfig) error {
	cfg = cfg.withDefaults()

	baseExe := strings.TrimSpace(cfg.BaseExe)
	if baseExe == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("selfupdate: resolve base executable: %w", err)
		}
		baseExe = exe
	}

	childArgs := cfg.ChildArgs
	if childArgs == nil {
		childArgs = os.Args[1:]
	}

	healthClient := cfg.HTTPClient
	if healthClient == nil {
		healthClient = &http.Client{
			Transport: &http.Transport{
				DisableKeepAlives: true,
			},
		}
	}

	// Write supervisor.pid so CLI --rollback can signal us with SIGUSR2.
	if err := os.MkdirAll(UpdatesDir(cfg.DataDir), 0o755); err != nil {
		return fmt.Errorf("selfupdate: create updates dir: %w", err)
	}
	pidPath := SupervisorPIDPath(cfg.DataDir)
	if err := atomicWriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		cfg.Logger.Warn("selfupdate: failed to write supervisor.pid", "err", err)
	} else {
		defer os.Remove(pidPath)
	}

	sigCh := make(chan os.Signal, 4)
	registerSupervisorSignals(sigCh)
	defer stopSignals(sigCh)

	crashTimes := make(map[string][]time.Time)

	for {
		if ctx.Err() != nil {
			return nil
		}

		// Apply any pending pre-upgrade SQLite restore BEFORE spawning the child.
		if restored, restoreErr := ApplyPendingRestoreIfNeeded(cfg.DataDir, cfg.SQLitePath); restoreErr != nil {
			cfg.Logger.Error("selfupdate: failed to apply pending sqlite restore", "err", restoreErr)
		} else if restored {
			cfg.Logger.Warn("selfupdate: restored pending pre-upgrade sqlite backup before starting child")
		}

		m, err := LoadManifest(cfg.DataDir)
		if err != nil {
			return err
		}

		targetVer := m.ActiveVersion
		targetExe := baseExe
		expectedVer := cfg.BaseVersion
		runningOverride := false
		slotAlreadyStable := false

		if targetVer != "" {
			slotPath, ok := VerifySlotBinary(cfg.DataDir, m, targetVer)
			if !ok {
				cfg.Logger.Error("selfupdate: active slot binary missing or checksum mismatch; auto-rolling back",
					"version", targetVer)
				performAutoRollback(ctx, cfg, targetVer, "active slot binary missing or SHA-256 verification failed", "")
				continue
			}
			targetExe = slotPath
			expectedVer = targetVer
			runningOverride = true
			if meta, exists := m.Slots[targetVer]; exists {
				slotAlreadyStable = meta.Stable
			}
		}

		cmd := exec.Command(targetExe, childArgs...)
		cmd.Env = buildChildEnv(cfg.ChildEnv, baseExe, cfg.BaseVersion)
		ring := newRingBuffer(crashLogTailBytes)
		cmd.Stdout = io.MultiWriter(cfg.Stdout, ring)
		cmd.Stderr = io.MultiWriter(cfg.Stderr, ring)

		cfg.Logger.Info("selfupdate: supervisor launching child",
			"exe", targetExe,
			"expected_version", expectedVer,
			"override", runningOverride,
			"stable", slotAlreadyStable,
		)

		if err := cmd.Start(); err != nil {
			if runningOverride {
				cfg.Logger.Error("selfupdate: failed to start override binary", "version", targetVer, "err", err)
				handleOverrideCrash(ctx, cfg, targetVer, slotAlreadyStable, crashTimes, fmt.Sprintf("failed to start binary: %v", err), ring.String())
				continue
			}
			return fmt.Errorf("selfupdate: start base binary %q: %w", targetExe, err)
		}

		waitCh := make(chan error, 1)
		go func() {
			waitCh <- cmd.Wait()
		}()

		// Phase A: Wait for /healthz readiness within BootTimeout.
		outcome, exitErr, reason := waitForChildReady(ctx, cfg, healthClient, cmd, waitCh, sigCh, expectedVer)
		switch outcome {
		case bootOutcomeShutdown:
			stopChildGracefully(cmd, waitCh, cfg.GracefulStopTimeout)
			return nil
		case bootOutcomeReload:
			stopChildGracefully(cmd, waitCh, cfg.GracefulStopTimeout)
			continue
		case bootOutcomeSwitch:
			continue
		case bootOutcomeCleanExit:
			return nil
		case bootOutcomeFailed:
			if runningOverride {
				cfg.Logger.Warn("selfupdate: child failed boot readiness", "version", targetVer, "reason", reason)
				handleOverrideCrash(ctx, cfg, targetVer, slotAlreadyStable, crashTimes, reason, ring.String())
				continue
			}
			return fmt.Errorf("selfupdate: base binary failed boot (%s): %w", reason, exitErr)
		case bootOutcomeReady:
			cfg.Logger.Info("selfupdate: child passed healthz readiness", "version", expectedVer)
		}

		// Phase B: Stability observation (StableAfter) & steady-state monitoring.
		var stableTimer *time.Timer
		var stableC <-chan time.Time
		if runningOverride && !slotAlreadyStable {
			stableTimer = time.NewTimer(cfg.StableAfter)
			stableC = stableTimer.C
		}

		stopStableTimer := func() {
			if stableTimer != nil {
				if !stableTimer.Stop() {
					select {
					case <-stableTimer.C:
					default:
					}
				}
				stableTimer = nil
				stableC = nil
			}
		}

		steadyLoop := true
		for steadyLoop {
			select {
			case <-stableC:
				stopStableTimer()
				slotAlreadyStable = true
				markSlotStable(cfg.DataDir, targetVer, cfg.Logger)

			case <-ctx.Done():
				stopStableTimer()
				stopChildGracefully(cmd, waitCh, cfg.GracefulStopTimeout)
				return nil

			case sig := <-sigCh:
				stopStableTimer()
				stopChildGracefully(cmd, waitCh, cfg.GracefulStopTimeout)
				if isReloadSignal(sig) {
					cfg.Logger.Info("selfupdate: received reload signal; re-reading manifest")
					steadyLoop = false
					break
				}
				cfg.Logger.Info("selfupdate: received shutdown signal", "signal", sig.String())
				return nil

			case waitErr := <-waitCh:
				stopStableTimer()
				code := exitCodeFromErr(waitErr)
				if code == ExitCodeSwitchVersion {
					cfg.Logger.Info("selfupdate: child requested version switch (exit 42)")
					steadyLoop = false
					break
				}
				if waitErr == nil {
					cfg.Logger.Info("selfupdate: child exited cleanly")
					return nil
				}
				if runningOverride {
					failReason := fmt.Sprintf("child exited unexpectedly with code %d", code)
					if !slotAlreadyStable {
						failReason = fmt.Sprintf("crashed before stability window (exit code %d)", code)
					}
					cfg.Logger.Warn("selfupdate: override child crashed",
						"version", targetVer,
						"stable", slotAlreadyStable,
						"exit_code", code,
					)
					rolledBack := handleOverrideCrash(ctx, cfg, targetVer, slotAlreadyStable, crashTimes, failReason, ring.String())
					if !rolledBack {
						// Brief backoff before restarting the same version.
						select {
						case <-time.After(100 * time.Millisecond):
						case <-ctx.Done():
							return nil
						case sig := <-sigCh:
							if !isReloadSignal(sig) {
								return nil
							}
						}
					}
					steadyLoop = false
					break
				}
				return fmt.Errorf("selfupdate: base binary exited unexpectedly (code %d): %w", code, waitErr)
			}
		}
	}
}

type bootOutcome int

const (
	bootOutcomeReady bootOutcome = iota
	bootOutcomeShutdown
	bootOutcomeReload
	bootOutcomeSwitch
	bootOutcomeCleanExit
	bootOutcomeFailed
)

func waitForChildReady(
	ctx context.Context,
	cfg SupervisorConfig,
	client *http.Client,
	cmd *exec.Cmd,
	waitCh <-chan error,
	sigCh <-chan os.Signal,
	expectedVersion string,
) (bootOutcome, error, string) {
	bootTimer := time.NewTimer(cfg.BootTimeout)
	defer bootTimer.Stop()

	initialDelay := 50 * time.Millisecond
	if cfg.HealthPollInterval < initialDelay {
		initialDelay = cfg.HealthPollInterval
	}
	pollTimer := time.NewTimer(initialDelay)
	defer pollTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			return bootOutcomeShutdown, nil, ""

		case sig := <-sigCh:
			if isReloadSignal(sig) {
				return bootOutcomeReload, nil, ""
			}
			return bootOutcomeShutdown, nil, ""

		case err := <-waitCh:
			code := exitCodeFromErr(err)
			if code == ExitCodeSwitchVersion {
				return bootOutcomeSwitch, nil, ""
			}
			if err == nil {
				return bootOutcomeCleanExit, nil, ""
			}
			return bootOutcomeFailed, err, fmt.Sprintf("exited during boot (exit code %d)", code)

		case <-bootTimer.C:
			killTimeout := cfg.GracefulStopTimeout
			if killTimeout > 3*time.Second {
				killTimeout = 3 * time.Second
			}
			stopChildGracefully(cmd, waitCh, killTimeout)
			return bootOutcomeFailed, context.DeadlineExceeded, fmt.Sprintf("healthz readiness timed out after %s", cfg.BootTimeout)

		case <-pollTimer.C:
			probeTimeout := 2 * time.Second
			if half := cfg.BootTimeout / 2; half > 0 && half < probeTimeout {
				probeTimeout = half
			}
			if probeTimeout < 150*time.Millisecond {
				probeTimeout = 150 * time.Millisecond
			}
			if probeHealthz(ctx, client, cfg.HealthURL, expectedVersion, probeTimeout) {
				return bootOutcomeReady, nil, ""
			}
			pollTimer.Reset(cfg.HealthPollInterval)
		}
	}
}

func probeHealthz(ctx context.Context, client *http.Client, healthURL, expectedVersion string, timeout time.Duration) bool {
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, healthURL, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	if err != nil {
		return false
	}
	var payload struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(payload.Status), "ok") {
		return false
	}
	if expectedVersion != "" && payload.Version != expectedVersion {
		return false
	}
	return true
}

func markSlotStable(dataDir, version string, logger *slog.Logger) {
	m, err := LoadManifest(dataDir)
	if err != nil {
		logger.Warn("selfupdate: reload manifest to mark stable failed", "err", err)
		return
	}
	if m.ActiveVersion != version {
		return
	}
	slot, ok := m.Slots[version]
	if !ok {
		slot = SlotMeta{Version: version}
	}
	slot.Stable = true
	slot.BootAttempts = 0
	m.Slots[version] = slot
	if err := SaveManifest(dataDir, m); err != nil {
		logger.Warn("selfupdate: save manifest after marking stable failed", "err", err)
		return
	}
	logger.Info("selfupdate: slot marked stable", "version", version)
}

// handleOverrideCrash updates boot attempt counters or crash-loop windows and
// triggers automatic rollback when thresholds are reached. Returns true when
// auto-rollback was executed.
func handleOverrideCrash(
	ctx context.Context,
	cfg SupervisorConfig,
	failedVer string,
	slotAlreadyStable bool,
	crashTimes map[string][]time.Time,
	reason string,
	crashLogTail string,
) bool {
	if slotAlreadyStable {
		now := time.Now()
		cutoff := now.Add(-cfg.CrashLoopWindow)
		recent := crashTimes[failedVer][:0]
		for _, ts := range crashTimes[failedVer] {
			if !ts.Before(cutoff) {
				recent = append(recent, ts)
			}
		}
		recent = append(recent, now)
		crashTimes[failedVer] = recent

		if len(recent) >= cfg.CrashLoopLimit {
			loopReason := fmt.Sprintf("crash loop detected (%d crashes within %s; last: %s)", len(recent), cfg.CrashLoopWindow, reason)
			delete(crashTimes, failedVer)
			performAutoRollback(ctx, cfg, failedVer, loopReason, crashLogTail)
			return true
		}
		return false
	}

	// Pre-stability boot failure: increment BootAttempts on manifest.
	m, err := LoadManifest(cfg.DataDir)
	if err != nil {
		cfg.Logger.Error("selfupdate: load manifest during boot failure handling", "err", err)
		performAutoRollback(ctx, cfg, failedVer, reason, crashLogTail)
		return true
	}

	slot := m.Slots[failedVer]
	slot.Version = failedVer
	slot.BootAttempts++
	m.Slots[failedVer] = slot

	if slot.BootAttempts >= cfg.MaxBootAttempts {
		performAutoRollback(ctx, cfg, failedVer, fmt.Sprintf("%s (boot attempt %d/%d)", reason, slot.BootAttempts, cfg.MaxBootAttempts), crashLogTail)
		return true
	}

	if err := SaveManifest(cfg.DataDir, m); err != nil {
		cfg.Logger.Warn("selfupdate: persist boot attempt count failed", "err", err)
	}
	return false
}

func performAutoRollback(ctx context.Context, cfg SupervisorConfig, failedVer, reason, crashLogTail string) {
	m, err := LoadManifest(cfg.DataDir)
	if err != nil {
		m = &Manifest{Slots: make(map[string]SlotMeta)}
	}

	// Choose fallback: PreviousStableVersion (if binary exists & SHA-256 valid) else base binary ("").
	fallbackVer := ""
	restoredVer := cfg.BaseVersion
	if prev := m.PreviousStableVersion; prev != "" && prev != failedVer {
		if _, ok := VerifySlotBinary(cfg.DataDir, m, prev); ok {
			fallbackVer = prev
			restoredVer = prev
		}
	}

	// Smart SQLite DB check: restore pre-upgrade backup only if schema migration advanced
	// or database quick_check fails.
	dbRestored := false
	if failedSlot, ok := m.Slots[failedVer]; ok && cfg.SQLitePath != "" && failedSlot.PreUpgradeBackup != "" {
		if _, statErr := os.Stat(failedSlot.PreUpgradeBackup); statErr == nil {
			needRestore := false
			curMig, migErr := CurrentSQLiteMigrationVersion(ctx, cfg.SQLitePath)
			if migErr != nil {
				needRestore = true
				cfg.Logger.Warn("selfupdate: sqlite migration check failed; will restore backup", "err", migErr)
			} else if curMig > failedSlot.PreUpgradeMigrationVer {
				needRestore = true
				cfg.Logger.Warn("selfupdate: sqlite schema version advanced before crash; will restore backup",
					"before", failedSlot.PreUpgradeMigrationVer, "current", curMig)
			}
			if !needRestore {
				if intErr := CheckSQLiteIntegrity(ctx, cfg.SQLitePath); intErr != nil {
					needRestore = true
					cfg.Logger.Warn("selfupdate: sqlite integrity check failed; will restore backup", "err", intErr)
				}
			}
			if needRestore {
				if restoreErr := RestoreSQLiteBackup(cfg.SQLitePath, failedSlot.PreUpgradeBackup); restoreErr != nil {
					cfg.Logger.Error("selfupdate: automatic sqlite restore failed", "err", restoreErr)
					reason = fmt.Sprintf("%s (auto DB restore failed: %v)", reason, restoreErr)
				} else {
					dbRestored = true
					cfg.Logger.Warn("selfupdate: restored pre-upgrade sqlite backup during auto-rollback",
						"backup", failedSlot.PreUpgradeBackup)
				}
			}
		}
	}

	m.ActiveVersion = fallbackVer
	if fallbackVer != "" && m.PreviousStableVersion == fallbackVer {
		m.PreviousStableVersion = ""
	}
	m.PendingRestoreBackup = ""
	m.RolledBack = &RolledBackNotice{
		FailedVersion:    failedVer,
		RestoredVersion:  restoredVer,
		Reason:           reason,
		CrashLogTail:     strings.TrimSpace(crashLogTail),
		DatabaseRestored: dbRestored,
		OccurredAt:       time.Now().UTC(),
		EventConsumed:    false,
	}

	if err := SaveManifest(cfg.DataDir, m); err != nil {
		cfg.Logger.Error("selfupdate: save manifest after auto-rollback failed", "err", err)
	}
	cfg.Logger.Error("selfupdate: automatic rollback completed",
		"failed_version", failedVer,
		"restored_version", restoredVer,
		"database_restored", dbRestored,
		"reason", reason,
	)
}

// RunCLIRollback updates manifest.json to switch to target ("previous", "base", or
// an explicit slot version), optionally restores or queues restoration of the
// pre-upgrade SQLite backup, and sends SIGUSR2 to a running supervisor if detected.
func RunCLIRollback(dataDir, sqlitePath, target string, restoreDB bool) (RollbackResult, error) {
	if strings.TrimSpace(dataDir) == "" {
		return RollbackResult{}, errors.New("selfupdate: dataDir is required")
	}
	m, err := LoadManifest(dataDir)
	if err != nil {
		return RollbackResult{}, err
	}

	prevActive := m.ActiveVersion
	normTarget := strings.TrimSpace(target)
	if normTarget == "" {
		normTarget = "previous"
	}

	var nextActive string
	switch strings.ToLower(normTarget) {
	case "base":
		nextActive = ""
	case "previous":
		if m.PreviousStableVersion != "" && m.PreviousStableVersion != m.ActiveVersion {
			if _, ok := VerifySlotBinary(dataDir, m, m.PreviousStableVersion); ok {
				nextActive = m.PreviousStableVersion
			} else {
				nextActive = ""
			}
		} else {
			nextActive = ""
		}
	default:
		if !release.Valid(normTarget) {
			return RollbackResult{}, fmt.Errorf("%w: %q", ErrInvalidTarget, target)
		}
		if _, ok := VerifySlotBinary(dataDir, m, normTarget); !ok {
			return RollbackResult{}, fmt.Errorf("%w: slot %q is not installed or failed checksum verification", ErrInvalidTarget, normTarget)
		}
		nextActive = normTarget
	}

	supPID := readRunningSupervisorPID(dataDir)
	res := RollbackResult{
		PreviousActiveVersion: prevActive,
		TargetVersion:         nextActive,
		SupervisorPID:         supPID,
	}

	if restoreDB {
		backupPath, _, _, found := findBackupForRollback(dataDir, m, prevActive, nextActive)
		if !found {
			// Fallback to newest pre-upgrade backup in backups directory when requested explicitly via CLI.
			backupPath, _, _, found = findNewestMatchingBackup(BackupsDir(dataDir), "")
		}
		if !found {
			return RollbackResult{}, errors.New("selfupdate: no pre-upgrade SQLite backup available to restore")
		}
		if supPID > 0 {
			m.PendingRestoreBackup = backupPath
			res.DatabaseRestoreQueued = true
		} else if strings.TrimSpace(sqlitePath) != "" {
			if err := RestoreSQLiteBackup(sqlitePath, backupPath); err != nil {
				return RollbackResult{}, err
			}
			m.PendingRestoreBackup = ""
			res.DatabaseRestored = true
		} else {
			m.PendingRestoreBackup = backupPath
			res.DatabaseRestoreQueued = true
		}
	}

	m.ActiveVersion = nextActive
	if nextActive != "" && m.PreviousStableVersion == nextActive {
		m.PreviousStableVersion = ""
	}
	m.RolledBack = nil

	if err := SaveManifest(dataDir, m); err != nil {
		return RollbackResult{}, err
	}

	if supPID > 0 {
		if sigErr := signalReloadSupervisor(supPID); sigErr != nil {
			return res, fmt.Errorf("selfupdate: manifest updated, but signaling supervisor pid %d failed: %w", supPID, sigErr)
		}
		res.SignaledSupervisor = true
	}

	targetDesc := nextActive
	if targetDesc == "" {
		targetDesc = "base"
	}
	res.Message = fmt.Sprintf("rollback target set to %s", targetDesc)
	return res, nil
}

func readRunningSupervisorPID(dataDir string) int {
	raw, err := os.ReadFile(SupervisorPIDPath(dataDir))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0
	}
	if !isProcessAlive(pid) {
		return 0
	}
	return pid
}

func stopChildGracefully(cmd *exec.Cmd, waitCh <-chan error, timeout time.Duration) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = signalGracefulStop(cmd.Process)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-waitCh:
		return
	case <-timer.C:
		_ = cmd.Process.Kill()
		<-waitCh
	}
}

func exitCodeFromErr(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func buildChildEnv(baseEnv []string, baseExe, baseVersion string) []string {
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	out := make([]string, 0, len(baseEnv)+3)
	for _, kv := range baseEnv {
		if strings.HasPrefix(kv, EnvSupervised+"=") ||
			strings.HasPrefix(kv, EnvBaseExe+"=") ||
			strings.HasPrefix(kv, EnvBaseVersion+"=") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		EnvSupervised+"=1",
		EnvBaseExe+"="+baseExe,
		EnvBaseVersion+"="+baseVersion,
	)
	return out
}

func isSafeModeEnv() bool {
	v := strings.TrimSpace(os.Getenv(EnvSafeMode))
	return v == "1" || strings.EqualFold(v, "true")
}

func stopSignals(ch chan os.Signal) {
	signal.Stop(ch)
}

type ringBuffer struct {
	mu      sync.Mutex
	buf     []byte
	pos     int
	wrapped bool
}

func newRingBuffer(size int) *ringBuffer {
	if size <= 0 {
		size = crashLogTailBytes
	}
	return &ringBuffer{
		buf: make([]byte, size),
	}
}

func (r *ringBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	n := len(p)
	if n == 0 {
		return 0, nil
	}
	capN := len(r.buf)
	if n >= capN {
		copy(r.buf, p[n-capN:])
		r.pos = 0
		r.wrapped = true
		return n, nil
	}
	first := capN - r.pos
	if n <= first {
		copy(r.buf[r.pos:], p)
		r.pos += n
		if r.pos == capN {
			r.pos = 0
			r.wrapped = true
		}
		return n, nil
	}
	copy(r.buf[r.pos:], p[:first])
	rem := n - first
	copy(r.buf[:rem], p[first:])
	r.pos = rem
	r.wrapped = true
	return n, nil
}

func (r *ringBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var out []byte
	if !r.wrapped {
		out = make([]byte, r.pos)
		copy(out, r.buf[:r.pos])
	} else {
		out = make([]byte, len(r.buf))
		tail := len(r.buf) - r.pos
		copy(out[:tail], r.buf[r.pos:])
		copy(out[tail:], r.buf[:r.pos])
		// Drop any partial leading UTF-8 byte sequence caused by wrap-around.
		i := 0
		for i < len(out) && !utf8.RuneStart(out[i]) {
			i++
		}
		out = out[i:]
	}
	return string(out)
}

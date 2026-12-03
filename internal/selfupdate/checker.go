package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yreidev/vernier/internal/release"
)

const (
	DefaultCheckInterval     = 6 * time.Hour
	DefaultInitialCheckDelay = 30 * time.Second
	DefaultCheckDebounce     = 30 * time.Second
	DefaultGraceSec          = 15
	maxRemoteChangelogBytes  = 2 * 1024 * 1024 // 2 MiB
)

// SelfUpdateStatus mirrors the OpenAPI SelfUpdateStatus payload.
type SelfUpdateStatus struct {
	Supported             bool              `json:"supported"`
	UnsupportedReason     string            `json:"unsupportedReason,omitempty"`
	Supervised            bool              `json:"supervised"`
	BaseVersion           string            `json:"baseVersion"`
	RunningVersion        string            `json:"runningVersion"`
	OverrideActive        bool              `json:"overrideActive"`
	PreviousStableVersion string            `json:"previousStableVersion,omitempty"`
	Phase                 string            `json:"phase"`
	TargetVersion         string            `json:"targetVersion,omitempty"`
	DoneBytes             int64             `json:"doneBytes"`
	TotalBytes            int64             `json:"totalBytes"`
	Error                 string            `json:"error,omitempty"`
	GraceSec              int               `json:"graceSec"`
	RolledBack            *RolledBackNotice `json:"rolledBack,omitempty"`
	RollbackTargets       []RollbackTarget  `json:"rollbackTargets"`
}

// VersionInfo mirrors the OpenAPI SystemVersionResponse payload.
type VersionInfo struct {
	Version            string            `json:"version"`
	RepoSlug           string            `json:"repoSlug,omitempty"`
	ReleaseBaseURL     string            `json:"releaseBaseUrl,omitempty"`
	UpdateCheckEnabled bool              `json:"updateCheckEnabled"`
	UpdateChannel      string            `json:"updateChannel"`
	LatestVersion      string            `json:"latestVersion,omitempty"`
	UpdateAvailable    bool              `json:"updateAvailable"`
	Updates            []release.Release `json:"updates"`
	WhatsNew           []release.Release `json:"whatsNew"`
	ReleaseURL         string            `json:"releaseUrl,omitempty"`
	CheckedAt          *time.Time        `json:"checkedAt,omitempty"`
	CheckError         string            `json:"checkError,omitempty"`
	SelfUpdate         SelfUpdateStatus  `json:"selfUpdate"`
}

// RollbackRequest mirrors RollbackSystemUpdateRequest.
type RollbackRequest struct {
	Target            string `json:"target,omitempty"`
	RestoreDatabase   bool   `json:"restoreDatabase,omitempty"`
	DismissNoticeOnly bool   `json:"dismissNoticeOnly,omitempty"`
}

// RollbackActionResult mirrors SystemUpdateActionResponse.
type RollbackActionResult struct {
	OK            bool   `json:"ok"`
	Restarting    bool   `json:"restarting"`
	TargetVersion string `json:"targetVersion,omitempty"`
	Message       string `json:"message,omitempty"`
}

// ManagerConfig configures the unified Checker + Updater Manager.
type ManagerConfig struct {
	DataDir             string
	SQLitePath          string // empty when PostgreSQL is active
	CurrentVersion      string
	BaseVersion         string // defaults to VERNIER_BASE_VERSION or CurrentVersion
	BaseExe             string // defaults to VERNIER_BASE_EXE or os.Executable()
	Supervised          *bool  // nil auto-detects from VERNIER_SUPERVISED=1
	RepoSlug            string
	EmbeddedChangelog   string
	DefaultCheckEnabled bool
	DefaultChannel      string // "stable" or "prerelease" (empty auto-follows prerelease when CurrentVersion is a pre-release)
	DownloadBaseURL     string // optional test override for release asset downloads
	ReleasesAPIURL      string // optional test override for GitHub Releases API JSON
	ChangelogURL        string // optional test override for remote CHANGELOG.md
	MirrorPrefix        string // optional mirror prefix e.g. "https://ghfast.top/"
	GraceSec            int
	CheckInterval       time.Duration
	InitialCheckDelay   time.Duration
	CheckDebounce       time.Duration
	SelfTestTimeout     time.Duration
	HTTPClient          *http.Client
	TriggerRestart      func(exitCode int)
	Logger              *slog.Logger
}

// Manager combines remote version checking, channel preference management,
// in-place update staging, manual rollback, and first-time base re-exec.
type Manager struct {
	cfg              ManagerConfig
	runningVersion   string
	baseVersion      string
	baseExe          string
	supervised       bool
	embeddedReleases []release.Release

	mu             sync.Mutex
	remoteReleases []release.Release
	checkedAt      time.Time
	checkError     string

	phase         string
	targetVersion string
	doneBytes     int64
	totalBytes    int64
	updateError   string
	updateDoneCh  chan struct{}
	updateCancel  context.CancelFunc
}

// NewManager creates a Manager ready to serve version queries, periodic update
// checks, in-place upgrades, and rollbacks.
func NewManager(cfg ManagerConfig) *Manager {
	if cfg.CurrentVersion == "" {
		cfg.CurrentVersion = release.DefaultVersion
	}
	baseVer := strings.TrimSpace(cfg.BaseVersion)
	if baseVer == "" {
		if envBase := strings.TrimSpace(os.Getenv(EnvBaseVersion)); envBase != "" {
			baseVer = envBase
		} else {
			baseVer = cfg.CurrentVersion
		}
	}
	baseExe := strings.TrimSpace(cfg.BaseExe)
	if baseExe == "" {
		if envExe := strings.TrimSpace(os.Getenv(EnvBaseExe)); envExe != "" {
			baseExe = envExe
		} else if exe, err := os.Executable(); err == nil {
			baseExe = exe
		}
	}
	supervised := os.Getenv(EnvSupervised) == "1"
	if cfg.Supervised != nil {
		supervised = *cfg.Supervised
	}
	if cfg.DefaultChannel == "" {
		if release.IsPrerelease(cfg.CurrentVersion) {
			cfg.DefaultChannel = ChannelPrerelease
		} else {
			cfg.DefaultChannel = ChannelStable
		}
	}
	if cfg.GraceSec <= 0 {
		cfg.GraceSec = DefaultGraceSec
	}
	if cfg.CheckInterval <= 0 {
		cfg.CheckInterval = DefaultCheckInterval
	}
	if cfg.InitialCheckDelay <= 0 {
		cfg.InitialCheckDelay = DefaultInitialCheckDelay
	}
	if cfg.CheckDebounce <= 0 {
		cfg.CheckDebounce = DefaultCheckDebounce
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}

	return &Manager{
		cfg:              cfg,
		runningVersion:   cfg.CurrentVersion,
		baseVersion:      baseVer,
		baseExe:          baseExe,
		supervised:       supervised,
		embeddedReleases: release.ParseChangelog(cfg.EmbeddedChangelog),
		phase:            PhaseIdle,
	}
}

// RunningVersion returns the currently executing binary's version.
func (m *Manager) RunningVersion() string { return m.runningVersion }

// BaseVersion returns the original base binary's version.
func (m *Manager) BaseVersion() string { return m.baseVersion }

// Supervised reports whether this process is running under the Watchdog Supervisor.
func (m *Manager) Supervised() bool { return m.supervised }

// StartBackgroundCheck runs periodic remote changelog checks (initial delay 30s,
// then every 6h) until ctx is cancelled. No-op if RepoSlug and ChangelogURL are empty.
func (m *Manager) StartBackgroundCheck(ctx context.Context) {
	if !m.hasRemoteSource() {
		return
	}

	initialTimer := time.NewTimer(m.cfg.InitialCheckDelay)
	defer initialTimer.Stop()

	select {
	case <-ctx.Done():
		return
	case <-initialTimer.C:
		m.runBackgroundCheckOnce(ctx)
	}

	ticker := time.NewTicker(m.cfg.CheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.runBackgroundCheckOnce(ctx)
		}
	}
}

func (m *Manager) runBackgroundCheckOnce(ctx context.Context) {
	manifest, err := LoadManifest(m.cfg.DataDir)
	if err != nil {
		return
	}
	if !EffectiveCheckEnabled(manifest, m.cfg.DefaultCheckEnabled) {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, _ = m.fetchRemoteChangelog(checkCtx)
}

// GetVersionInfo returns the current version, cached remote update availability
// filtered by the active channel, offline What's New entries since `since`, and
// self-update/rollback status.
func (m *Manager) GetVersionInfo(since string) VersionInfo {
	manifest, err := LoadManifest(m.cfg.DataDir)
	if err != nil {
		manifest = &Manifest{Slots: make(map[string]SlotMeta)}
	}

	m.mu.Lock()
	remoteRels := make([]release.Release, len(m.remoteReleases))
	copy(remoteRels, m.remoteReleases)
	checkedAt := m.checkedAt
	checkErr := m.checkError
	phase := m.phase
	targetVer := m.targetVersion
	doneBytes := m.doneBytes
	totalBytes := m.totalBytes
	updateErr := m.updateError
	m.mu.Unlock()

	return m.buildVersionInfo(manifest, since, remoteRels, checkedAt, checkErr, phase, targetVer, doneBytes, totalBytes, updateErr)
}

// CheckNow triggers an immediate remote release changelog check (with 30s debounce
// after a successful check).
func (m *Manager) CheckNow(ctx context.Context) (VersionInfo, error) {
	if !m.hasRemoteSource() {
		return m.GetVersionInfo(""), ErrRepoUnbound
	}

	m.mu.Lock()
	shouldSkip := !m.checkedAt.IsZero() && m.checkError == "" && time.Since(m.checkedAt) < m.cfg.CheckDebounce
	m.mu.Unlock()

	if shouldSkip {
		return m.GetVersionInfo(""), nil
	}

	if _, err := m.fetchRemoteChangelog(ctx); err != nil {
		return m.GetVersionInfo(""), err
	}
	return m.GetVersionInfo(""), nil
}

// UpdatePreferences persists the automatic update check toggle and/or release channel
// ("stable" or "prerelease") to manifest.json and returns refreshed VersionInfo.
func (m *Manager) UpdatePreferences(checkEnabled *bool, channel *string) (VersionInfo, error) {
	var normalizedCh string
	if channel != nil {
		var err error
		normalizedCh, err = NormalizeChannel(*channel)
		if err != nil {
			return VersionInfo{}, err
		}
	}

	m.mu.Lock()
	manifest, err := LoadManifest(m.cfg.DataDir)
	if err != nil {
		m.mu.Unlock()
		return VersionInfo{}, err
	}
	if checkEnabled != nil {
		v := *checkEnabled
		manifest.UpdateCheckEnabled = &v
	}
	if channel != nil {
		manifest.UpdateChannel = normalizedCh
	}
	if err := SaveManifest(m.cfg.DataDir, manifest); err != nil {
		m.mu.Unlock()
		return VersionInfo{}, err
	}
	m.mu.Unlock()

	return m.GetVersionInfo(""), nil
}

// StartUpdate begins an asynchronous in-place upgrade to targetVersion.
// Progress and completion/errors are reflected in GetVersionInfo().SelfUpdate.
func (m *Manager) StartUpdate(version string) error {
	version = strings.TrimSpace(version)
	if !release.Valid(version) {
		return fmt.Errorf("%w: %q", ErrInvalidVersion, version)
	}
	if version == m.runningVersion {
		return fmt.Errorf("%w: already running version %s", ErrInvalidVersion, version)
	}
	if ok, reason := m.selfUpdateSupported(); !ok {
		return fmt.Errorf("%w: %s", ErrUnsupported, reason)
	}

	m.mu.Lock()
	if isBusyPhase(m.phase) {
		m.mu.Unlock()
		return ErrUpdateInProgress
	}
	bgCtx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	m.phase = PhaseDownloading
	m.targetVersion = version
	m.doneBytes = 0
	m.totalBytes = 0
	m.updateError = ""
	m.updateDoneCh = doneCh
	m.updateCancel = cancel
	m.mu.Unlock()

	go func() {
		defer close(doneCh)
		defer cancel()

		stageCfg := StageConfig{
			DataDir:         m.cfg.DataDir,
			SQLitePath:      m.cfg.SQLitePath,
			RunningVersion:  m.runningVersion,
			BaseVersion:     m.baseVersion,
			RepoSlug:        m.cfg.RepoSlug,
			DownloadBaseURL: m.cfg.DownloadBaseURL,
			MirrorPrefix:    m.cfg.MirrorPrefix,
			HTTPClient:      m.cfg.HTTPClient,
			SelfTestTimeout: m.cfg.SelfTestTimeout,
			OnPhase: func(p string) {
				m.mu.Lock()
				m.phase = p
				m.mu.Unlock()
			},
			OnProgress: func(done, total int64) {
				m.mu.Lock()
				m.doneBytes = done
				m.totalBytes = total
				m.mu.Unlock()
			},
		}

		_, err := StageAndCommit(bgCtx, stageCfg, version)
		if err != nil {
			m.cfg.Logger.Error("selfupdate: upgrade staging failed", "target_version", version, "err", err)
			m.mu.Lock()
			m.phase = PhaseFailed
			m.updateError = err.Error()
			m.mu.Unlock()
			return
		}

		m.mu.Lock()
		m.phase = PhaseRestarting
		m.updateError = ""
		m.mu.Unlock()

		m.cfg.Logger.Info("selfupdate: staged and committed new version; triggering graceful restart", "target_version", version)
		if m.cfg.TriggerRestart != nil {
			m.cfg.TriggerRestart(ExitCodeSwitchVersion)
		}
	}()

	return nil
}

// WaitForUpdate waits until the currently running asynchronous update finishes
// (or returns immediately if no update is running). Useful for testing and clean shutdown.
func (m *Manager) WaitForUpdate(ctx context.Context) error {
	m.mu.Lock()
	ch := m.updateDoneCh
	m.mu.Unlock()
	if ch == nil {
		return nil
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Rollback handles either dismissing an auto-rollback notice (DismissNoticeOnly)
// or initiating a manual rollback to "previous", "base", or an explicit slot version,
// optionally queuing restoration of its pre-upgrade SQLite snapshot.
func (m *Manager) Rollback(req RollbackRequest) (RollbackActionResult, error) {
	if req.DismissNoticeOnly {
		m.mu.Lock()
		defer m.mu.Unlock()
		manifest, err := LoadManifest(m.cfg.DataDir)
		if err != nil {
			return RollbackActionResult{}, err
		}
		manifest.RolledBack = nil
		if err := SaveManifest(m.cfg.DataDir, manifest); err != nil {
			return RollbackActionResult{}, err
		}
		return RollbackActionResult{
			OK:         true,
			Restarting: false,
			Message:    "auto-rollback notice dismissed",
		}, nil
	}

	m.mu.Lock()
	if isBusyPhase(m.phase) {
		m.mu.Unlock()
		return RollbackActionResult{}, ErrUpdateInProgress
	}

	manifest, err := LoadManifest(m.cfg.DataDir)
	if err != nil {
		m.mu.Unlock()
		return RollbackActionResult{}, err
	}

	overrideActive := m.runningVersion != m.baseVersion
	target := strings.TrimSpace(req.Target)
	if target == "" {
		target = "previous"
	}

	var (
		nextActive       string
		targetDisplayVer string
	)
	switch strings.ToLower(target) {
	case "base":
		if !overrideActive && !req.RestoreDatabase {
			m.mu.Unlock()
			return RollbackActionResult{}, fmt.Errorf("%w: already running base version %s", ErrInvalidTarget, m.baseVersion)
		}
		nextActive = ""
		targetDisplayVer = m.baseVersion

	case "previous":
		if manifest.PreviousStableVersion != "" && manifest.PreviousStableVersion != m.runningVersion {
			if _, ok := VerifySlotBinary(m.cfg.DataDir, manifest, manifest.PreviousStableVersion); ok {
				nextActive = manifest.PreviousStableVersion
				targetDisplayVer = manifest.PreviousStableVersion
			} else if overrideActive {
				nextActive = ""
				targetDisplayVer = m.baseVersion
			} else {
				m.mu.Unlock()
				return RollbackActionResult{}, fmt.Errorf("%w: previous stable slot is unavailable", ErrInvalidTarget)
			}
		} else if overrideActive {
			nextActive = ""
			targetDisplayVer = m.baseVersion
		} else {
			m.mu.Unlock()
			return RollbackActionResult{}, fmt.Errorf("%w: no rollback target available", ErrInvalidTarget)
		}

	default:
		if target == m.baseVersion && overrideActive {
			nextActive = ""
			targetDisplayVer = m.baseVersion
		} else if release.Valid(target) && target != m.runningVersion {
			if _, ok := VerifySlotBinary(m.cfg.DataDir, manifest, target); !ok {
				m.mu.Unlock()
				return RollbackActionResult{}, fmt.Errorf("%w: slot %q is not installed or failed verification", ErrInvalidTarget, target)
			}
			nextActive = target
			targetDisplayVer = target
		} else {
			m.mu.Unlock()
			return RollbackActionResult{}, fmt.Errorf("%w: %q", ErrInvalidTarget, target)
		}
	}

	if req.RestoreDatabase {
		backupPath, _, _, found := findBackupForRollback(m.cfg.DataDir, manifest, m.runningVersion, targetDisplayVer)
		if !found {
			m.mu.Unlock()
			return RollbackActionResult{}, errors.New("selfupdate: no pre-upgrade SQLite backup available for selected rollback target")
		}
		manifest.PendingRestoreBackup = backupPath
	} else {
		manifest.PendingRestoreBackup = ""
	}

	manifest.ActiveVersion = nextActive
	if nextActive != "" && manifest.PreviousStableVersion == nextActive {
		manifest.PreviousStableVersion = ""
	}
	manifest.RolledBack = nil

	if err := SaveManifest(m.cfg.DataDir, manifest); err != nil {
		m.mu.Unlock()
		return RollbackActionResult{}, err
	}

	m.phase = PhaseRestarting
	m.targetVersion = targetDisplayVer
	m.doneBytes = 0
	m.totalBytes = 0
	m.updateError = ""
	trigger := m.cfg.TriggerRestart
	m.mu.Unlock()

	if trigger != nil {
		go trigger(ExitCodeSwitchVersion)
	}

	return RollbackActionResult{
		OK:            true,
		Restarting:    true,
		TargetVersion: targetDisplayVer,
		Message:       fmt.Sprintf("rolling back to v%s", targetDisplayVer),
	}, nil
}

// ReexecBase replaces the current process in-place with baseExe (preserving PID)
// via syscall.Exec on Unix. Used after graceful shutdown on a first-time upgrade
// when the base binary was running unsupervised, so the re-exec'd base binary
// enters Watchdog Supervisor mode cleanly.
func (m *Manager) ReexecBase() error {
	if strings.TrimSpace(m.baseExe) == "" {
		return fmt.Errorf("%w: base executable path unknown", ErrUnsupported)
	}
	argv := make([]string, len(os.Args))
	copy(argv, os.Args)
	if len(argv) == 0 {
		argv = []string{m.baseExe}
	} else {
		argv[0] = m.baseExe
	}

	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, EnvSupervised+"=") {
			continue
		}
		env = append(env, kv)
	}
	return execSelf(m.baseExe, argv, env)
}

// ConsumeFreshRollbackEvent returns a copy of manifest.RolledBack once (marking
// it consumed in manifest.json) so main.go can record a SystemEvent on startup
// without duplicating events on subsequent restarts, while keeping RolledBack
// visible in the UI until explicitly dismissed.
func (m *Manager) ConsumeFreshRollbackEvent() *RolledBackNotice {
	m.mu.Lock()
	defer m.mu.Unlock()

	manifest, err := LoadManifest(m.cfg.DataDir)
	if err != nil || manifest.RolledBack == nil || manifest.RolledBack.EventConsumed {
		return nil
	}
	noticeCopy := *manifest.RolledBack
	manifest.RolledBack.EventConsumed = true
	_ = SaveManifest(m.cfg.DataDir, manifest)
	return &noticeCopy
}

func (m *Manager) hasRemoteSource() bool {
	return strings.TrimSpace(m.cfg.RepoSlug) != "" ||
		strings.TrimSpace(m.cfg.ReleasesAPIURL) != "" ||
		strings.TrimSpace(m.cfg.ChangelogURL) != ""
}

type githubReleaseAsset struct {
	Name string `json:"name"`
}

type githubReleaseEntry struct {
	TagName     string               `json:"tag_name"`
	Name        string               `json:"name"`
	Body        string               `json:"body"`
	Draft       bool                 `json:"draft"`
	Prerelease  bool                 `json:"prerelease"`
	PublishedAt string               `json:"published_at"`
	Assets      []githubReleaseAsset `json:"assets"`
}

func (m *Manager) fetchRemoteChangelog(ctx context.Context) ([]release.Release, error) {
	client := m.cfg.HTTPClient
	enforceHTTPS := false
	if client == nil {
		client = defaultSecureHTTPClient()
		enforceHTTPS = true
	}

	// Preserve direct ChangelogURL mode when explicitly set without ReleasesAPIURL (e.g. offline/custom feeds & tests).
	useReleasesAPI := strings.TrimSpace(m.cfg.ReleasesAPIURL) != "" ||
		(strings.TrimSpace(m.cfg.ChangelogURL) == "" && strings.TrimSpace(m.cfg.RepoSlug) != "")

	if useReleasesAPI {
		parsed, statusCode, apiErr := m.fetchGitHubReleases(ctx, client, enforceHTTPS)
		if apiErr == nil {
			now := time.Now().UTC()
			m.mu.Lock()
			m.remoteReleases = parsed
			m.checkedAt = now
			m.checkError = ""
			m.mu.Unlock()
			return parsed, nil
		}

		// Fall back to CHANGELOG.md ONLY on GitHub API rate-limit (403/429) or when a download mirror is configured
		// in an environment where api.github.com is unreachable.
		canFallback := (statusCode == http.StatusForbidden || statusCode == http.StatusTooManyRequests ||
			strings.TrimSpace(m.cfg.MirrorPrefix) != "") &&
			(strings.TrimSpace(m.cfg.RepoSlug) != "" || strings.TrimSpace(m.cfg.ChangelogURL) != "")
		if !canFallback {
			now := time.Now().UTC()
			m.mu.Lock()
			m.checkedAt = now
			m.checkError = apiErr.Error()
			m.mu.Unlock()
			return nil, fmt.Errorf("selfupdate: fetch github releases: %w", apiErr)
		}
	}

	rawURL, err := m.buildChangelogURL(enforceHTTPS)
	if err != nil {
		m.mu.Lock()
		m.checkedAt = time.Now().UTC()
		m.checkError = err.Error()
		m.mu.Unlock()
		return nil, err
	}

	body, err := downloadSmallFile(ctx, client, rawURL, maxRemoteChangelogBytes)
	now := time.Now().UTC()
	if err != nil {
		m.mu.Lock()
		m.checkedAt = now
		m.checkError = err.Error()
		m.mu.Unlock()
		return nil, fmt.Errorf("selfupdate: fetch remote changelog: %w", err)
	}

	parsed := release.ParseChangelog(string(body))
	m.mu.Lock()
	m.remoteReleases = parsed
	m.checkedAt = now
	m.checkError = ""
	m.mu.Unlock()
	return parsed, nil
}

func (m *Manager) buildReleasesAPIURL(enforceHTTPS bool) (string, error) {
	if u := strings.TrimSpace(m.cfg.ReleasesAPIURL); u != "" {
		if enforceHTTPS && !strings.HasPrefix(strings.ToLower(u), "https://") {
			return "", fmt.Errorf("selfupdate: refusing non-HTTPS releases API URL %q", u)
		}
		return u, nil
	}
	slug := strings.Trim(strings.TrimSpace(m.cfg.RepoSlug), "/")
	if slug == "" || !strings.Contains(slug, "/") {
		return "", ErrRepoUnbound
	}
	return fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=30", slug), nil
}

func (m *Manager) fetchGitHubReleases(ctx context.Context, client *http.Client, enforceHTTPS bool) ([]release.Release, int, error) {
	apiURL, err := m.buildReleasesAPIURL(enforceHTTPS)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Vernier-Updater")

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, apiURL)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteChangelogBytes+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if int64(len(data)) > maxRemoteChangelogBytes {
		return nil, resp.StatusCode, fmt.Errorf("releases payload exceeds limit %d bytes", maxRemoteChangelogBytes)
	}

	var entries []githubReleaseEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("decode github releases JSON: %w", err)
	}

	needPlatformAsset, _ := SupportedPlatform()
	out := make([]release.Release, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, ent := range entries {
		if ent.Draft {
			continue
		}
		tag := strings.TrimSpace(ent.TagName)
		if tag == "" || strings.EqualFold(tag, "latest") {
			continue
		}
		ver := strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")
		if !release.Valid(ver) {
			continue
		}
		if _, dup := seen[ver]; dup {
			continue
		}
		if !releaseAssetsReady(ver, ent.Assets, needPlatformAsset) {
			continue
		}
		seen[ver] = struct{}{}
		out = append(out, releaseFromGitHubEntry(ver, ent))
	}

	sort.Slice(out, func(i, j int) bool {
		return release.Compare(out[i].Version, out[j].Version) > 0
	})
	return out, http.StatusOK, nil
}

func releaseAssetsReady(ver string, assets []githubReleaseAsset, requireCurrentPlatform bool) bool {
	hasChecksums := false
	hasPlatform := !requireCurrentPlatform
	wantArchive := ""
	if requireCurrentPlatform {
		wantArchive = AssetName(ver, runtime.GOOS, runtime.GOARCH)
	}
	for _, a := range assets {
		if a.Name == "checksums.txt" {
			hasChecksums = true
		}
		if requireCurrentPlatform && a.Name == wantArchive {
			hasPlatform = true
		}
	}
	return hasChecksums && hasPlatform
}

func releaseFromGitHubEntry(ver string, ent githubReleaseEntry) release.Release {
	isPre := ent.Prerelease || release.IsPrerelease(ver)
	dateStr := ""
	if len(ent.PublishedAt) >= 10 {
		dateStr = ent.PublishedAt[:10]
	}

	if parsed := release.ParseChangelog(ent.Body); len(parsed) > 0 {
		r := parsed[0]
		r.Version = ver
		r.Prerelease = isPre
		if r.Date == "" {
			r.Date = dateStr
		}
		return r
	}

	summary := ""
	for _, line := range strings.Split(ent.Body, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, ">") || strings.HasPrefix(s, "```") {
			continue
		}
		summary = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "- "), "* "))
		break
	}
	if summary == "" {
		summary = strings.TrimSpace(ent.Name)
	}
	return release.Release{
		Version:    ver,
		Date:       dateStr,
		Prerelease: isPre,
		Summary:    summary,
	}
}

func (m *Manager) buildChangelogURL(enforceHTTPS bool) (string, error) {
	if u := strings.TrimSpace(m.cfg.ChangelogURL); u != "" {
		if enforceHTTPS && !strings.HasPrefix(strings.ToLower(u), "https://") {
			return "", fmt.Errorf("selfupdate: refusing non-HTTPS changelog URL %q", u)
		}
		return u, nil
	}
	slug := strings.Trim(strings.TrimSpace(m.cfg.RepoSlug), "/")
	if slug == "" || !strings.Contains(slug, "/") {
		return "", ErrRepoUnbound
	}
	raw := fmt.Sprintf("https://raw.githubusercontent.com/%s/main/docs/CHANGELOG.md", slug)
	if mirror := strings.TrimRight(strings.TrimSpace(m.cfg.MirrorPrefix), "/"); mirror != "" {
		raw = mirror + "/" + raw
	}
	if enforceHTTPS && !strings.HasPrefix(strings.ToLower(raw), "https://") {
		return "", fmt.Errorf("selfupdate: refusing non-HTTPS changelog URL %q", raw)
	}
	return raw, nil
}

func (m *Manager) buildVersionInfo(
	manifest *Manifest,
	since string,
	remoteRels []release.Release,
	checkedAt time.Time,
	checkErr string,
	phase string,
	targetVer string,
	doneBytes int64,
	totalBytes int64,
	updateErr string,
) VersionInfo {
	channel := EffectiveChannel(manifest, m.cfg.DefaultChannel)
	checkEnabled := EffectiveCheckEnabled(manifest, m.cfg.DefaultCheckEnabled)

	filteredRemote := release.FilterByChannel(remoteRels, channel)
	updates := release.Newer(filteredRemote, m.runningVersion)
	if updates == nil {
		updates = make([]release.Release, 0)
	}

	whatsNew := make([]release.Release, 0)
	trimmedSince := strings.TrimSpace(since)
	if trimmedSince != "" && !strings.EqualFold(trimmedSince, "none") {
		whatsNew = release.Between(m.embeddedReleases, trimmedSince, m.runningVersion)
	}

	slug := strings.Trim(strings.TrimSpace(m.cfg.RepoSlug), "/")
	releaseBaseURL := ""
	if slug != "" {
		releaseBaseURL = fmt.Sprintf("https://github.com/%s/releases", slug)
	}

	latestVersion := ""
	updateAvailable := false
	releaseURL := ""
	if len(updates) > 0 {
		latestVersion = updates[0].Version
		updateAvailable = true
		if slug != "" {
			releaseURL = fmt.Sprintf("https://github.com/%s/releases/tag/v%s", slug, latestVersion)
		}
	}

	var checkedAtPtr *time.Time
	if !checkedAt.IsZero() {
		cp := checkedAt.UTC()
		checkedAtPtr = &cp
	}

	supported, unsupportedReason := m.selfUpdateSupported()
	overrideActive := m.runningVersion != m.baseVersion
	targets := BuildRollbackTargets(m.cfg.DataDir, m.baseVersion, m.runningVersion, manifest)
	if targets == nil {
		targets = make([]RollbackTarget, 0)
	}

	var rolledBack *RolledBackNotice
	if manifest.RolledBack != nil {
		cp := *manifest.RolledBack
		rolledBack = &cp
	}

	return VersionInfo{
		Version:            m.runningVersion,
		RepoSlug:           slug,
		ReleaseBaseURL:     releaseBaseURL,
		UpdateCheckEnabled: checkEnabled,
		UpdateChannel:      channel,
		LatestVersion:      latestVersion,
		UpdateAvailable:    updateAvailable,
		Updates:            updates,
		WhatsNew:           whatsNew,
		ReleaseURL:         releaseURL,
		CheckedAt:          checkedAtPtr,
		CheckError:         checkErr,
		SelfUpdate: SelfUpdateStatus{
			Supported:             supported,
			UnsupportedReason:     unsupportedReason,
			Supervised:            m.supervised,
			BaseVersion:           m.baseVersion,
			RunningVersion:        m.runningVersion,
			OverrideActive:        overrideActive,
			PreviousStableVersion: manifest.PreviousStableVersion,
			Phase:                 phase,
			TargetVersion:         targetVer,
			DoneBytes:             doneBytes,
			TotalBytes:            totalBytes,
			Error:                 updateErr,
			GraceSec:              m.cfg.GraceSec,
			RolledBack:            rolledBack,
			RollbackTargets:       targets,
		},
	}
}

func (m *Manager) selfUpdateSupported() (bool, string) {
	if ok, reason := SupportedPlatform(); !ok {
		return false, reason
	}
	if isSafeModeEnv() {
		return false, "VERNIER_SAFE_MODE=1 is active"
	}
	if strings.TrimSpace(m.cfg.RepoSlug) == "" && strings.TrimSpace(m.cfg.DownloadBaseURL) == "" {
		return false, "update repository is not configured (set UPDATE_REPO)"
	}
	return true, ""
}

func isBusyPhase(p string) bool {
	switch p {
	case PhaseDownloading, PhaseVerifying, PhaseBackingUp, PhaseRestarting:
		return true
	default:
		return false
	}
}

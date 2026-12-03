package selfupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/release"
)

const (
	// ExitCodeSwitchVersion is returned by a supervised child process when it has
	// staged a new active version or rollback target and wants the watchdog
	// supervisor to immediately launch the updated manifest target.
	ExitCodeSwitchVersion = 42

	EnvSupervised  = "VERNIER_SUPERVISED"
	EnvBaseExe     = "VERNIER_BASE_EXE"
	EnvBaseVersion = "VERNIER_BASE_VERSION"
	EnvSafeMode    = "VERNIER_SAFE_MODE"

	ChannelStable     = "stable"
	ChannelPrerelease = "prerelease"

	PhaseIdle        = "idle"
	PhaseDownloading = "downloading"
	PhaseVerifying   = "verifying"
	PhaseBackingUp   = "backing_up"
	PhaseRestarting  = "restarting"
	PhaseFailed      = "failed"

	RollbackKindPreviousStable = "previous_stable"
	RollbackKindBase           = "base"
	RollbackKindSlot           = "slot"

	slotBinaryName = "vernier"
)

// Sentinel errors returned by selfupdate operations.
var (
	ErrUnsupported      = errors.New("selfupdate: unsupported on this platform or configuration")
	ErrUpdateInProgress = errors.New("selfupdate: another update or rollback is already in progress")
	ErrInvalidVersion   = errors.New("selfupdate: invalid semantic version")
	ErrInvalidChannel   = errors.New("selfupdate: invalid update channel")
	ErrInvalidTarget    = errors.New("selfupdate: invalid or unavailable rollback target")
	ErrChecksumMismatch = errors.New("selfupdate: SHA-256 checksum mismatch")
	ErrSelfTestFailed   = errors.New("selfupdate: staged binary failed --self-test")
	ErrRepoUnbound      = errors.New("selfupdate: update repository is not configured")
)

// SlotMeta tracks metadata for a single downloaded version slot under updates/slots/<version>/.
type SlotMeta struct {
	Version                string    `json:"version"`
	SHA256                 string    `json:"sha256"`
	InstalledAt            time.Time `json:"installedAt"`
	Stable                 bool      `json:"stable"`
	BootAttempts           int       `json:"bootAttempts"`
	PreUpgradeBackup       string    `json:"preUpgradeBackup,omitempty"`
	PreUpgradeBackupSize   int64     `json:"preUpgradeBackupSize,omitempty"`
	PreUpgradeBackupAt     time.Time `json:"preUpgradeBackupAt,omitempty"`
	PreUpgradeMigrationVer int64     `json:"preUpgradeMigrationVer,omitempty"`
}

// RolledBackNotice records forensic details of an automatic watchdog rollback.
type RolledBackNotice struct {
	FailedVersion    string    `json:"failedVersion"`
	RestoredVersion  string    `json:"restoredVersion"`
	Reason           string    `json:"reason"`
	CrashLogTail     string    `json:"crashLogTail,omitempty"`
	DatabaseRestored bool      `json:"databaseRestored"`
	OccurredAt       time.Time `json:"occurredAt"`
	EventConsumed    bool      `json:"eventConsumed,omitempty"`
}

// Manifest is persisted atomically at <dataDir>/updates/manifest.json.
type Manifest struct {
	ActiveVersion         string              `json:"activeVersion,omitempty"`
	PreviousStableVersion string              `json:"previousStableVersion,omitempty"`
	UpdateCheckEnabled    *bool               `json:"updateCheckEnabled,omitempty"`
	UpdateChannel         string              `json:"updateChannel,omitempty"`
	Slots                 map[string]SlotMeta `json:"slots,omitempty"`
	PendingRestoreBackup  string              `json:"pendingRestoreBackup,omitempty"`
	RolledBack            *RolledBackNotice   `json:"rolledBack,omitempty"`
}

// RollbackTarget describes an available rollback destination exposed to the UI/CLI.
type RollbackTarget struct {
	ID                string     `json:"id"`
	Version           string     `json:"version"`
	Kind              string     `json:"kind"`
	InstalledAt       *time.Time `json:"installedAt,omitempty"`
	HasDatabaseBackup bool       `json:"hasDatabaseBackup"`
	BackupFileName    string     `json:"backupFileName,omitempty"`
	BackupSizeBytes   int64      `json:"backupSizeBytes,omitempty"`
	BackupCreatedAt   *time.Time `json:"backupCreatedAt,omitempty"`
}

// UpdatesDir returns <dataDir>/updates.
func UpdatesDir(dataDir string) string {
	return filepath.Join(dataDir, "updates")
}

// ManifestPath returns <dataDir>/updates/manifest.json.
func ManifestPath(dataDir string) string {
	return filepath.Join(UpdatesDir(dataDir), "manifest.json")
}

// SupervisorPIDPath returns <dataDir>/updates/supervisor.pid.
func SupervisorPIDPath(dataDir string) string {
	return filepath.Join(UpdatesDir(dataDir), "supervisor.pid")
}

// SlotsDir returns <dataDir>/updates/slots.
func SlotsDir(dataDir string) string {
	return filepath.Join(UpdatesDir(dataDir), "slots")
}

// SlotBinaryPath returns <dataDir>/updates/slots/<version>/vernier.
func SlotBinaryPath(dataDir, version string) string {
	return filepath.Join(SlotsDir(dataDir), version, slotBinaryName)
}

// StagingDir returns <dataDir>/updates/staging.
func StagingDir(dataDir string) string {
	return filepath.Join(UpdatesDir(dataDir), "staging")
}

// BackupsDir returns <dataDir>/updates/backups.
func BackupsDir(dataDir string) string {
	return filepath.Join(UpdatesDir(dataDir), "backups")
}

// LoadManifest loads manifest.json from dataDir, returning an empty initialized
// Manifest when the file does not yet exist.
func LoadManifest(dataDir string) (*Manifest, error) {
	path := ManifestPath(dataDir)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Manifest{Slots: make(map[string]SlotMeta)}, nil
		}
		return nil, fmt.Errorf("selfupdate: read manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("selfupdate: parse manifest: %w", err)
	}
	if m.Slots == nil {
		m.Slots = make(map[string]SlotMeta)
	}
	return &m, nil
}

// SaveManifest atomically writes manifest.json using temp-file + fsync + rename.
func SaveManifest(dataDir string, m *Manifest) error {
	if m == nil {
		m = &Manifest{}
	}
	if m.Slots == nil {
		m.Slots = make(map[string]SlotMeta)
	}
	dir := UpdatesDir(dataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("selfupdate: create updates dir: %w", err)
	}

	payload, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("selfupdate: marshal manifest: %w", err)
	}
	payload = append(payload, '\n')

	if err := atomicWriteFile(ManifestPath(dataDir), payload, 0o644); err != nil {
		return fmt.Errorf("selfupdate: save manifest: %w", err)
	}
	return nil
}

// NormalizeChannel validates and normalizes an update channel name.
func NormalizeChannel(ch string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(ch)) {
	case "", ChannelStable:
		return ChannelStable, nil
	case ChannelPrerelease:
		return ChannelPrerelease, nil
	default:
		return "", fmt.Errorf("%w: %q (expected %q or %q)", ErrInvalidChannel, ch, ChannelStable, ChannelPrerelease)
	}
}

// EffectiveChannel resolves the active update channel from manifest or fallback.
func EffectiveChannel(m *Manifest, fallback string) string {
	if m != nil && strings.TrimSpace(m.UpdateChannel) != "" {
		if ch, err := NormalizeChannel(m.UpdateChannel); err == nil {
			return ch
		}
	}
	if ch, err := NormalizeChannel(fallback); err == nil {
		return ch
	}
	return ChannelStable
}

// EffectiveCheckEnabled resolves whether automatic update checks are enabled.
func EffectiveCheckEnabled(m *Manifest, fallback bool) bool {
	if m != nil && m.UpdateCheckEnabled != nil {
		return *m.UpdateCheckEnabled
	}
	return fallback
}

// PruneSlots removes any slot entries and directories other than ActiveVersion
// and PreviousStableVersion.
func PruneSlots(dataDir string, m *Manifest) error {
	keep := make(map[string]struct{}, 2)
	if m != nil {
		if m.ActiveVersion != "" {
			keep[m.ActiveVersion] = struct{}{}
		}
		if m.PreviousStableVersion != "" {
			keep[m.PreviousStableVersion] = struct{}{}
		}
		for ver := range m.Slots {
			if _, ok := keep[ver]; !ok {
				delete(m.Slots, ver)
			}
		}
	}

	slotsRoot := SlotsDir(dataDir)
	entries, err := os.ReadDir(slotsRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("selfupdate: read slots dir: %w", err)
	}

	var firstErr error
	for _, ent := range entries {
		name := ent.Name()
		if _, ok := keep[name]; ok {
			continue
		}
		if rmErr := os.RemoveAll(filepath.Join(slotsRoot, name)); rmErr != nil && firstErr == nil {
			firstErr = fmt.Errorf("selfupdate: prune slot %q: %w", name, rmErr)
		}
	}
	return firstErr
}

// FileSHA256 computes the lowercase hexadecimal SHA-256 digest of a file.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyFileSHA256 checks that the file at path matches expectedHex.
func VerifyFileSHA256(path, expectedHex string) error {
	want := strings.ToLower(strings.TrimSpace(expectedHex))
	if len(want) != 64 {
		return fmt.Errorf("%w: invalid expected digest length %d", ErrChecksumMismatch, len(want))
	}
	got, err := FileSHA256(path)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, want, got)
	}
	return nil
}

// VerifySlotBinary checks that version is a valid SemVer, its slot binary exists,
// and its SHA-256 matches manifest metadata (when recorded).
func VerifySlotBinary(dataDir string, m *Manifest, version string) (string, bool) {
	if !release.Valid(version) {
		return "", false
	}
	binPath := SlotBinaryPath(dataDir, version)
	info, err := os.Stat(binPath)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return "", false
	}
	if m != nil {
		if meta, ok := m.Slots[version]; ok && strings.TrimSpace(meta.SHA256) != "" {
			if err := VerifyFileSHA256(binPath, meta.SHA256); err != nil {
				return "", false
			}
		}
	}
	return binPath, true
}

// BuildRollbackTargets returns the ordered list of valid manual rollback targets
// for the currently running version.
func BuildRollbackTargets(dataDir, baseVersion, runningVersion string, m *Manifest) []RollbackTarget {
	targets := make([]RollbackTarget, 0)
	if m == nil {
		return targets
	}

	seen := make(map[string]struct{})
	addBackupMeta := func(t *RollbackTarget) {
		if bPath, bSize, bAt, ok := findBackupForRollback(dataDir, m, runningVersion, t.Version); ok {
			t.HasDatabaseBackup = true
			t.BackupFileName = filepath.Base(bPath)
			t.BackupSizeBytes = bSize
			if !bAt.IsZero() {
				cp := bAt.UTC()
				t.BackupCreatedAt = &cp
			}
		}
	}

	// 1. Previous stable slot (recommended).
	if prev := m.PreviousStableVersion; prev != "" && prev != runningVersion {
		if _, ok := VerifySlotBinary(dataDir, m, prev); ok {
			t := RollbackTarget{
				ID:      "previous",
				Version: prev,
				Kind:    RollbackKindPreviousStable,
			}
			if meta, exists := m.Slots[prev]; exists && !meta.InstalledAt.IsZero() {
				cp := meta.InstalledAt.UTC()
				t.InstalledAt = &cp
			}
			addBackupMeta(&t)
			targets = append(targets, t)
			seen[prev] = struct{}{}
		}
	}

	// 2. Any other valid installed slot (sorted newest-first).
	extraVers := make([]string, 0, len(m.Slots))
	for ver := range m.Slots {
		if ver == runningVersion || ver == baseVersion {
			continue
		}
		if _, already := seen[ver]; already {
			continue
		}
		if _, ok := VerifySlotBinary(dataDir, m, ver); ok {
			extraVers = append(extraVers, ver)
		}
	}
	sort.Slice(extraVers, func(i, j int) bool {
		return release.Compare(extraVers[i], extraVers[j]) > 0
	})
	for _, ver := range extraVers {
		t := RollbackTarget{
			ID:      ver,
			Version: ver,
			Kind:    RollbackKindSlot,
		}
		if meta, exists := m.Slots[ver]; exists && !meta.InstalledAt.IsZero() {
			cp := meta.InstalledAt.UTC()
			t.InstalledAt = &cp
		}
		addBackupMeta(&t)
		targets = append(targets, t)
		seen[ver] = struct{}{}
	}

	// 3. Base binary when running an override slot (or active override differs from base).
	if baseVersion != "" && (runningVersion != baseVersion || m.ActiveVersion != "") {
		if runningVersion != baseVersion {
			t := RollbackTarget{
				ID:      "base",
				Version: baseVersion,
				Kind:    RollbackKindBase,
			}
			addBackupMeta(&t)
			targets = append(targets, t)
		}
	}

	return targets
}

// findBackupForRollback locates the best existing pre-upgrade SQLite backup
// corresponding to rolling back from runningVersion to targetVersion.
func findBackupForRollback(dataDir string, m *Manifest, runningVersion, targetVersion string) (string, int64, time.Time, bool) {
	statBackup := func(p string, fallbackSize int64, fallbackAt time.Time) (string, int64, time.Time, bool) {
		if strings.TrimSpace(p) == "" {
			return "", 0, time.Time{}, false
		}
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || info.Size() == 0 {
			return "", 0, time.Time{}, false
		}
		sz := info.Size()
		if sz == 0 {
			sz = fallbackSize
		}
		ts := fallbackAt
		if ts.IsZero() {
			ts = info.ModTime().UTC()
		}
		return p, sz, ts, true
	}

	fromMarker := ""
	if targetVersion != "" {
		fromMarker = "-from-v" + sanitizeFilePart(targetVersion) + "-"
	}

	// Prefer the pre-upgrade backup recorded on the currently running slot if it matches targetVersion.
	if m != nil && runningVersion != "" {
		if slot, ok := m.Slots[runningVersion]; ok && slot.PreUpgradeBackup != "" {
			if fromMarker == "" || strings.Contains(filepath.Base(slot.PreUpgradeBackup), fromMarker) {
				if p, sz, ts, exists := statBackup(slot.PreUpgradeBackup, slot.PreUpgradeBackupSize, slot.PreUpgradeBackupAt); exists {
					return p, sz, ts, true
				}
			}
		}
	}

	// Search backups directory for newest backup matching -from-v<targetVersion>-.
	if fromMarker != "" {
		if p, sz, ts, ok := findNewestMatchingBackup(BackupsDir(dataDir), fromMarker); ok {
			return p, sz, ts, true
		}
	}

	// Fallback: if running slot has an existing pre-upgrade backup and targetVersion is
	// either PreviousStableVersion or base, return it.
	if m != nil && runningVersion != "" {
		if slot, ok := m.Slots[runningVersion]; ok && slot.PreUpgradeBackup != "" {
			if p, sz, ts, exists := statBackup(slot.PreUpgradeBackup, slot.PreUpgradeBackupSize, slot.PreUpgradeBackupAt); exists {
				return p, sz, ts, true
			}
		}
	}

	return "", 0, time.Time{}, false
}

func findNewestMatchingBackup(backupDir, substring string) (string, int64, time.Time, bool) {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return "", 0, time.Time{}, false
	}
	type cand struct {
		path    string
		name    string
		size    int64
		modTime time.Time
	}
	var matches []cand
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !strings.HasPrefix(name, "pre-v") || !strings.HasSuffix(name, ".db") {
			continue
		}
		if substring != "" && !strings.Contains(name, substring) {
			continue
		}
		info, err := ent.Info()
		if err != nil || info.Size() == 0 {
			continue
		}
		matches = append(matches, cand{
			path:    filepath.Join(backupDir, name),
			name:    name,
			size:    info.Size(),
			modTime: info.ModTime().UTC(),
		})
	}
	if len(matches) == 0 {
		return "", 0, time.Time{}, false
	}
	sort.Slice(matches, func(i, j int) bool {
		if !matches[i].modTime.Equal(matches[j].modTime) {
			return matches[i].modTime.After(matches[j].modTime)
		}
		return matches[i].name > matches[j].name
	})
	best := matches[0]
	return best.path, best.size, best.modTime, true
}

func atomicWriteFile(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	syncDirBestEffort(dir)
	return nil
}

func syncDirBestEffort(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

package selfupdate

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/release"
)

const (
	maxChecksumsBytes = 64 * 1024         // 64 KiB
	maxArchiveBytes   = 150 * 1024 * 1024 // 150 MiB
	maxBinaryBytes    = 250 * 1024 * 1024 // 250 MiB
	selfTestTimeout   = 10 * time.Second
)

// PlatformSupported reports whether in-place self-update is supported for goos/goarch.
func PlatformSupported(goos, goarch string) (bool, string) {
	switch goos {
	case "linux", "darwin":
		if goarch == "amd64" || goarch == "arm64" {
			return true, ""
		}
		return false, fmt.Sprintf("in-place self-update is only supported on amd64/arm64 (current: %s/%s)", goos, goarch)
	case "windows":
		return false, "in-place self-update is not supported on Windows because running executables cannot be replaced atomically; please download the release zip manually"
	default:
		return false, fmt.Sprintf("in-place self-update is not supported on %s/%s; please upgrade manually", goos, goarch)
	}
}

// SupportedPlatform reports whether the current runtime OS/architecture supports in-place self-update.
func SupportedPlatform() (bool, string) {
	return PlatformSupported(runtime.GOOS, runtime.GOARCH)
}

// AssetName returns the release archive filename for version, goos, and goarch.
func AssetName(version, goos, goarch string) string {
	return fmt.Sprintf("vernier-v%s-%s-%s.tar.gz", version, goos, goarch)
}

// StageConfig configures staging and committing a target version binary.
type StageConfig struct {
	DataDir         string
	SQLitePath      string
	RunningVersion  string
	BaseVersion     string
	RepoSlug        string
	DownloadBaseURL string // optional test override; URLs become <DownloadBaseURL>/v<version>/<file>
	MirrorPrefix    string // optional mirror prefix (e.g. "https://ghfast.top/")
	HTTPClient      *http.Client
	GOOS            string // defaults to runtime.GOOS
	GOARCH          string // defaults to runtime.GOARCH
	SelfTestTimeout time.Duration

	OnPhase    func(phase string)
	OnProgress func(doneBytes, totalBytes int64)
}

// StageResult describes the committed slot and optional SQLite backup produced by StageAndCommit.
type StageResult struct {
	Version              string
	SlotBinaryPath       string
	BinarySHA256         string
	PreUpgradeBackup     string
	PreUpgradeBackupSize int64
	PreUpgradeMigration  int64
}

// StageAndCommit performs the full 4-step transactional upgrade staging flow:
//  1. PhaseDownloading: fetch checksums.txt (<=64 KiB), stream .tar.gz (<=150 MiB), verify archive SHA-256.
//  2. PhaseVerifying: extract vernier binary (<=250 MiB), hash binary, chmod 0755, run `--self-test` (10s timeout).
//  3. PhaseBackingUp: if SQLitePath != "", snapshot SQLite via VACUUM INTO.
//  4. Commit binary to slots/<version>/vernier, atomically update manifest.json, and prune stale slots.
func StageAndCommit(ctx context.Context, cfg StageConfig, targetVersion string) (*StageResult, error) {
	if !release.Valid(targetVersion) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidVersion, targetVersion)
	}
	goos := cfg.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := cfg.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	if ok, reason := PlatformSupported(goos, goarch); !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnsupported, reason)
	}
	if strings.TrimSpace(cfg.DownloadBaseURL) == "" && strings.TrimSpace(cfg.RepoSlug) == "" {
		return nil, ErrRepoUnbound
	}

	client := cfg.HTTPClient
	enforceHTTPS := false
	if client == nil {
		client = defaultSecureHTTPClient()
		enforceHTTPS = true
	}

	reportPhase := func(p string) {
		if cfg.OnPhase != nil {
			cfg.OnPhase(p)
		}
	}
	reportProgress := func(done, total int64) {
		if cfg.OnProgress != nil {
			cfg.OnProgress(done, total)
		}
	}

	stagingRoot := StagingDir(cfg.DataDir)
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		return nil, fmt.Errorf("selfupdate: create staging dir: %w", err)
	}
	workDir, err := os.MkdirTemp(stagingRoot, "stage-"+sanitizeFilePart(targetVersion)+"-*")
	if err != nil {
		return nil, fmt.Errorf("selfupdate: create temp staging dir: %w", err)
	}
	defer func() {
		_ = os.RemoveAll(workDir)
	}()

	// Phase 1: Downloading
	reportPhase(PhaseDownloading)

	assetFile := AssetName(targetVersion, goos, goarch)
	checksumsURL, err := buildReleaseAssetURL(cfg.DownloadBaseURL, cfg.RepoSlug, cfg.MirrorPrefix, targetVersion, "checksums.txt", enforceHTTPS)
	if err != nil {
		return nil, err
	}
	assetURL, err := buildReleaseAssetURL(cfg.DownloadBaseURL, cfg.RepoSlug, cfg.MirrorPrefix, targetVersion, assetFile, enforceHTTPS)
	if err != nil {
		return nil, err
	}

	checksumData, err := downloadSmallFile(ctx, client, checksumsURL, maxChecksumsBytes)
	if err != nil {
		return nil, fmt.Errorf("selfupdate: download checksums.txt: %w", err)
	}
	expectedArchiveSHA, err := lookupChecksum(checksumData, assetFile)
	if err != nil {
		return nil, err
	}

	archivePath := filepath.Join(workDir, assetFile)
	gotArchiveSHA, err := downloadAndHashArchive(ctx, client, assetURL, archivePath, maxArchiveBytes, reportProgress)
	if err != nil {
		return nil, fmt.Errorf("selfupdate: download %s: %w", assetFile, err)
	}
	if !strings.EqualFold(gotArchiveSHA, expectedArchiveSHA) {
		return nil, fmt.Errorf("%w: archive %s expected %s, got %s", ErrChecksumMismatch, assetFile, expectedArchiveSHA, gotArchiveSHA)
	}

	// Phase 2: Verifying
	reportPhase(PhaseVerifying)

	stagedBin := filepath.Join(workDir, slotBinaryName)
	binarySHA, err := extractBinaryFromTarGz(archivePath, stagedBin, maxBinaryBytes)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(stagedBin, 0o755); err != nil {
		return nil, fmt.Errorf("selfupdate: chmod staged binary: %w", err)
	}

	stTimeout := cfg.SelfTestTimeout
	if stTimeout <= 0 {
		stTimeout = selfTestTimeout
	}
	if err := runBinarySelfTest(ctx, stagedBin, targetVersion, stTimeout); err != nil {
		return nil, err
	}

	// Phase 3: Backing up SQLite (skipped for PostgreSQL when SQLitePath == "")
	var (
		backupPath string
		backupSize int64
		migVer     int64
		backupAt   time.Time
	)
	if strings.TrimSpace(cfg.SQLitePath) != "" {
		reportPhase(PhaseBackingUp)
		backupPath, backupSize, migVer, err = BackupSQLite(ctx, cfg.SQLitePath, BackupsDir(cfg.DataDir), cfg.RunningVersion, targetVersion)
		if err != nil {
			return nil, fmt.Errorf("selfupdate: pre-upgrade sqlite backup failed: %w", err)
		}
		if backupPath != "" {
			backupAt = time.Now().UTC()
		}
	}

	// Commit binary into slots/<targetVersion>/vernier
	slotBinPath := SlotBinaryPath(cfg.DataDir, targetVersion)
	if err := commitBinaryToSlot(stagedBin, slotBinPath); err != nil {
		return nil, fmt.Errorf("selfupdate: commit slot binary: %w", err)
	}

	// Atomically update manifest.json
	m, err := LoadManifest(cfg.DataDir)
	if err != nil {
		return nil, err
	}

	// Preserve current running stable override version as PreviousStableVersion when
	// runningVersion != baseVersion.
	if cfg.RunningVersion != "" && cfg.RunningVersion != cfg.BaseVersion && cfg.RunningVersion != targetVersion {
		if curSlot, exists := m.Slots[cfg.RunningVersion]; exists {
			if curSlot.Stable || m.PreviousStableVersion == "" {
				if _, ok := VerifySlotBinary(cfg.DataDir, m, cfg.RunningVersion); ok {
					m.PreviousStableVersion = cfg.RunningVersion
				}
			}
		} else if _, ok := VerifySlotBinary(cfg.DataDir, m, cfg.RunningVersion); ok {
			m.PreviousStableVersion = cfg.RunningVersion
		}
	}
	if m.PreviousStableVersion == targetVersion {
		m.PreviousStableVersion = ""
	}

	m.ActiveVersion = targetVersion
	m.PendingRestoreBackup = ""
	m.RolledBack = nil
	m.Slots[targetVersion] = SlotMeta{
		Version:                targetVersion,
		SHA256:                 binarySHA,
		InstalledAt:            time.Now().UTC(),
		Stable:                 false,
		BootAttempts:           0,
		PreUpgradeBackup:       backupPath,
		PreUpgradeBackupSize:   backupSize,
		PreUpgradeBackupAt:     backupAt,
		PreUpgradeMigrationVer: migVer,
	}

	// Prune obsolete slots from manifest map before saving, then clean disk directories.
	keep := map[string]struct{}{targetVersion: {}}
	if m.PreviousStableVersion != "" {
		keep[m.PreviousStableVersion] = struct{}{}
	}
	for ver := range m.Slots {
		if _, ok := keep[ver]; !ok {
			delete(m.Slots, ver)
		}
	}

	if err := SaveManifest(cfg.DataDir, m); err != nil {
		return nil, err
	}
	_ = PruneSlots(cfg.DataDir, m)

	return &StageResult{
		Version:              targetVersion,
		SlotBinaryPath:       slotBinPath,
		BinarySHA256:         binarySHA,
		PreUpgradeBackup:     backupPath,
		PreUpgradeBackupSize: backupSize,
		PreUpgradeMigration:  migVer,
	}, nil
}

func defaultSecureHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       60 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("selfupdate: stopped after 10 redirects")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return fmt.Errorf("selfupdate: refusing redirect to non-HTTPS URL %q", req.URL.Redacted())
			}
			return nil
		},
	}
}

func buildReleaseAssetURL(downloadBaseURL, repoSlug, mirrorPrefix, version, filename string, enforceHTTPS bool) (string, error) {
	var raw string
	base := strings.TrimRight(strings.TrimSpace(downloadBaseURL), "/")
	if base != "" {
		raw = fmt.Sprintf("%s/v%s/%s", base, version, filename)
	} else {
		slug := strings.Trim(strings.TrimSpace(repoSlug), "/")
		if slug == "" || !strings.Contains(slug, "/") {
			return "", fmt.Errorf("%w: %q", ErrRepoUnbound, repoSlug)
		}
		raw = fmt.Sprintf("https://github.com/%s/releases/download/v%s/%s", slug, version, filename)
	}

	mirror := strings.TrimRight(strings.TrimSpace(mirrorPrefix), "/")
	if mirror != "" && base == "" {
		raw = mirror + "/" + raw
	}

	if enforceHTTPS && !strings.HasPrefix(strings.ToLower(raw), "https://") {
		return "", fmt.Errorf("selfupdate: refusing non-HTTPS download URL %q", raw)
	}
	return raw, nil
}

func downloadSmallFile(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Vernier-Updater")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, rawURL)
	}
	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("response size %d exceeds limit %d bytes", resp.ContentLength, maxBytes)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response exceeds limit %d bytes", maxBytes)
	}
	return data, nil
}

func lookupChecksum(checksumsData []byte, assetFilename string) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(checksumsData))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		digest := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		name = strings.TrimPrefix(name, "./")
		if filepath.Base(name) == assetFilename {
			if len(digest) != 64 {
				return "", fmt.Errorf("%w: malformed digest for %s", ErrChecksumMismatch, assetFilename)
			}
			if _, err := hex.DecodeString(digest); err != nil {
				return "", fmt.Errorf("%w: non-hex digest for %s", ErrChecksumMismatch, assetFilename)
			}
			return digest, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("%w: asset %q not found in checksums.txt", ErrChecksumMismatch, assetFilename)
}

func downloadAndHashArchive(ctx context.Context, client *http.Client, rawURL, dstPath string, maxBytes int64, onProgress func(done, total int64)) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Vernier-Updater")

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, rawURL)
	}
	if resp.ContentLength > maxBytes {
		return "", fmt.Errorf("archive size %d exceeds limit %d bytes", resp.ContentLength, maxBytes)
	}

	total := resp.ContentLength
	if total < 0 {
		total = 0
	}
	if onProgress != nil {
		onProgress(0, total)
	}

	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer out.Close()

	h := sha256.New()
	limited := io.LimitReader(resp.Body, maxBytes+1)
	buf := make([]byte, 32*1024)
	var done int64
	for {
		n, readErr := limited.Read(buf)
		if n > 0 {
			done += int64(n)
			if done > maxBytes {
				return "", fmt.Errorf("archive exceeds limit %d bytes", maxBytes)
			}
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				return "", wErr
			}
			_, _ = h.Write(buf[:n])
			if onProgress != nil {
				onProgress(done, total)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return "", readErr
		}
	}
	if err := out.Sync(); err != nil {
		return "", err
	}
	if onProgress != nil {
		if total == 0 {
			total = done
		}
		onProgress(done, total)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func extractBinaryFromTarGz(archivePath, dstBinaryPath string, maxBytes int64) (string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", fmt.Errorf("selfupdate: open archive: %w", err)
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return "", fmt.Errorf("selfupdate: open gzip stream: %w", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("selfupdate: read tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		if filepath.Base(hdr.Name) != slotBinaryName {
			continue
		}
		if hdr.Size > maxBytes {
			return "", fmt.Errorf("selfupdate: extracted binary size %d exceeds limit %d bytes", hdr.Size, maxBytes)
		}

		out, err := os.OpenFile(dstBinaryPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return "", fmt.Errorf("selfupdate: create staged binary: %w", err)
		}

		h := sha256.New()
		written, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(tr, maxBytes+1))
		syncErr := out.Sync()
		closeErr := out.Close()
		if copyErr != nil {
			return "", fmt.Errorf("selfupdate: extract binary: %w", copyErr)
		}
		if written > maxBytes {
			return "", fmt.Errorf("selfupdate: extracted binary exceeds limit %d bytes", maxBytes)
		}
		if written == 0 {
			return "", errors.New("selfupdate: extracted binary is empty")
		}
		if syncErr != nil {
			return "", fmt.Errorf("selfupdate: sync staged binary: %w", syncErr)
		}
		if closeErr != nil {
			return "", fmt.Errorf("selfupdate: close staged binary: %w", closeErr)
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}

	return "", fmt.Errorf("selfupdate: archive does not contain %q binary", slotBinaryName)
}

func runBinarySelfTest(ctx context.Context, binPath, expectedVersion string, timeout time.Duration) error {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, binPath, "--self-test")
	out, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(out))
	if err != nil {
		return fmt.Errorf("%w: %v (output: %s)", ErrSelfTestFailed, err, truncateForError(trimmed, 512))
	}
	if !verifySelfTestOutput(trimmed, expectedVersion) {
		return fmt.Errorf("%w: output did not report version %q (output: %s)", ErrSelfTestFailed, expectedVersion, truncateForError(trimmed, 512))
	}
	return nil
}

func verifySelfTestOutput(output, expectedVersion string) bool {
	if expectedVersion == "" {
		return false
	}

	// 1. Check key=value token "version=<expectedVersion>" with clean boundary.
	needle := "version=" + expectedVersion
	search := output
	for {
		idx := strings.Index(search, needle)
		if idx < 0 {
			break
		}
		afterIdx := idx + len(needle)
		if afterIdx == len(search) || isVersionDelimiter(search[afterIdx]) {
			return true
		}
		search = search[afterIdx:]
	}

	// 2. Check structured JSON lines containing {"version": "<expectedVersion>"}.
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var payload struct {
			Version string `json:"version"`
		}
		if json.Unmarshal([]byte(line), &payload) == nil && payload.Version == expectedVersion {
			return true
		}
	}
	return false
}

func isVersionDelimiter(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', ',', ';', '"', '\'', ')', ']', '}':
		return true
	default:
		return false
	}
}

func commitBinaryToSlot(stagedBin, slotBinPath string) error {
	slotDir := filepath.Dir(slotBinPath)
	if err := os.MkdirAll(slotDir, 0o755); err != nil {
		return err
	}
	// Remove any existing file first or atomically rename over it.
	if err := os.Rename(stagedBin, slotBinPath); err == nil {
		syncDirBestEffort(slotDir)
		return nil
	}
	// Cross-device fallback: copy into temp file in slotDir + fsync + chmod + rename.
	tmp, err := os.CreateTemp(slotDir, ".vernier.tmp-*")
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

	src, err := os.Open(stagedBin)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	_, copyErr := io.Copy(tmp, src)
	_ = src.Close()
	if copyErr != nil {
		_ = tmp.Close()
		return copyErr
	}
	if err := tmp.Chmod(0o755); err != nil {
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
	if err := os.Rename(tmpName, slotBinPath); err != nil {
		return err
	}
	cleanup = false
	syncDirBestEffort(slotDir)
	return nil
}

func truncateForError(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

package manager

// Self-update: checks github.com/jamesplotts/switchyard for newer Switchyard
// releases and, when asked by the user, downloads the matching platform binary,
// verifies its executable header, atomically swaps it into place, and signals
// main() to restart cleanly on the same port.

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"switchyard/internal/forge"
	"switchyard/internal/modinfo"
)

const (
	switchyardRepoURL      = "https://github.com/jamesplotts/switchyard"
	switchyardMinBinaryLen = 512 * 1024  // 512 KB sanity floor (real binary is ~7-8 MB)
	switchyardMaxAssetLen  = 100 << 20   // 100 MB safety cap
)

// SelfUpdateStatus describes whether a newer Switchyard release is available.
type SelfUpdateStatus struct {
	CurrentVersion  string `json:"currentVersion"`
	LatestVersion   string `json:"latestVersion,omitempty"`
	UpdateAvailable bool   `json:"updateAvailable"`
	ReleaseURL      string `json:"releaseUrl,omitempty"`
	ReleaseNotes    string `json:"releaseNotes,omitempty"`
	PublishedAt     string `json:"publishedAt,omitempty"`
	AssetName       string `json:"assetName,omitempty"`
	AssetSize       int64  `json:"assetSize,omitempty"`
	DownloadURL     string `json:"downloadUrl,omitempty"`
	CanSelfUpdate   bool   `json:"canSelfUpdate"`
	Updating        bool   `json:"updating,omitempty"`
	CheckedAt       string `json:"checkedAt,omitempty"`
	Error           string `json:"error,omitempty"`
}

type selfUpdateState struct {
	mu       sync.Mutex
	status   SelfUpdateStatus
	updating bool
}

var selfUpdateClient = &http.Client{
	Timeout: 3 * time.Minute,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("too many redirects")
		}
		if req.URL.Scheme != "https" {
			return fmt.Errorf("refusing non-HTTPS redirect to %s", req.URL.Scheme)
		}
		return nil
	},
}

// CleanupOldSelfUpdate removes any leftover .old executable left behind by a
// Windows self-update once the previous process has exited.
func CleanupOldSelfUpdate() {
	exePath, err := os.Executable()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	_ = os.Remove(exePath + ".old")
}

// StartSelfUpdateCheck kicks off a single background check shortly after startup.
func (m *Manager) StartSelfUpdateCheck(ctx context.Context, currentVersion string) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		checkCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		m.CheckSelfUpdate(checkCtx, currentVersion)
	}()
}

// SelfUpdateStatus returns the latest cached Switchyard self-update check result.
func (m *Manager) SelfUpdateStatus(currentVersion string) SelfUpdateStatus {
	m.selfUpd.mu.Lock()
	defer m.selfUpd.mu.Unlock()
	st := m.selfUpd.status
	if st.CurrentVersion == "" {
		st.CurrentVersion = currentVersion
	}
	st.Updating = m.selfUpd.updating
	return st
}

// CheckSelfUpdate queries github.com/jamesplotts/switchyard for the latest stable
// release and compares it against currentVersion.
func (m *Manager) CheckSelfUpdate(ctx context.Context, currentVersion string) SelfUpdateStatus {
	token := m.store.Settings().GitHubToken
	rel, err := forge.FetchLatest(ctx, switchyardRepoURL, forge.Options{
		Provider:    forge.ProviderGitHub,
		Channel:     forge.ChannelRelease,
		GitHubToken: token,
	})
	now := time.Now().UTC().Format(time.RFC3339)

	st := SelfUpdateStatus{
		CurrentVersion: currentVersion,
		CheckedAt:      now,
	}
	if err != nil {
		st.Error = err.Error()
		m.selfUpd.mu.Lock()
		prev := m.selfUpd.status
		if prev.LatestVersion != "" {
			prev.Error = st.Error
			prev.CheckedAt = now
			m.selfUpd.status = prev
			st = prev
		} else {
			m.selfUpd.status = st
		}
		st.Updating = m.selfUpd.updating
		m.selfUpd.mu.Unlock()
		return st
	}

	st.LatestVersion = rel.Version
	st.ReleaseURL = rel.ReleaseURL
	if st.ReleaseURL == "" {
		st.ReleaseURL = switchyardRepoURL + "/releases/latest"
	}
	st.ReleaseNotes = rel.Notes
	st.PublishedAt = rel.PublishedAt
	if currentVersion != "" && currentVersion != "dev" && rel.Version != "" {
		st.UpdateAvailable = modinfo.CompareVersions(rel.Version, currentVersion) > 0
	}

	if asset := selectSwitchyardAsset(rel.AllAssets, runtime.GOOS, runtime.GOARCH); asset != nil {
		st.AssetName = asset.Name
		st.AssetSize = asset.Size
		st.DownloadURL = asset.DownloadURL
		st.CanSelfUpdate = true
	}

	m.selfUpd.mu.Lock()
	prevAvail := m.selfUpd.status.UpdateAvailable
	prevLatest := m.selfUpd.status.LatestVersion
	m.selfUpd.status = st
	st.Updating = m.selfUpd.updating
	m.selfUpd.mu.Unlock()

	if st.UpdateAvailable && (!prevAvail || prevLatest != st.LatestVersion) {
		m.logEvent("info", "", fmt.Sprintf("Switchyard update available: %s (current: v%s)", st.LatestVersion, strings.TrimPrefix(currentVersion, "v")))
		m.notifyChanged("")
	}
	return st
}

// ApplySelfUpdate downloads the latest Switchyard release asset for this OS/arch,
// verifies it is a valid executable, and atomically replaces the current binary.
// The caller should shut down the HTTP server and relaunch the binary on success.
func (m *Manager) ApplySelfUpdate(ctx context.Context, currentVersion string) (SelfUpdateStatus, error) {
	m.selfUpd.mu.Lock()
	if m.selfUpd.updating {
		m.selfUpd.mu.Unlock()
		return m.SelfUpdateStatus(currentVersion), fmt.Errorf("Switchyard update is already in progress")
	}
	m.selfUpd.updating = true
	cached := m.selfUpd.status
	m.selfUpd.mu.Unlock()

	defer func() {
		m.selfUpd.mu.Lock()
		m.selfUpd.updating = false
		m.selfUpd.mu.Unlock()
	}()

	// Refresh release metadata if we haven't checked or don't have a download URL yet.
	if cached.DownloadURL == "" || !cached.UpdateAvailable {
		cached = m.CheckSelfUpdate(ctx, currentVersion)
		if cached.Error != "" && cached.DownloadURL == "" {
			return cached, fmt.Errorf("could not check for Switchyard updates: %s", cached.Error)
		}
	}
	if !cached.UpdateAvailable {
		return cached, fmt.Errorf("Switchyard is already up to date (%s)", currentVersion)
	}
	if !cached.CanSelfUpdate || cached.DownloadURL == "" {
		return cached, fmt.Errorf("no prebuilt Switchyard binary found for %s/%s in release %s", runtime.GOOS, runtime.GOARCH, cached.LatestVersion)
	}
	if !isTrustedSwitchyardAssetURL(cached.DownloadURL) {
		return cached, fmt.Errorf("refusing untrusted update URL: %s", cached.DownloadURL)
	}

	exePath, err := os.Executable()
	if err != nil {
		return cached, fmt.Errorf("cannot locate current Switchyard executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}

	m.logEvent("info", "", fmt.Sprintf("Downloading Switchyard %s (%s)...", cached.LatestVersion, cached.AssetName))
	rawAsset, err := downloadSelfUpdateAsset(ctx, cached.DownloadURL, m.store.Settings().GitHubToken)
	if err != nil {
		return cached, fmt.Errorf("download failed: %w", err)
	}

	if err := replaceExecutableFromAsset(exePath, cached.AssetName, rawAsset, runtime.GOOS, switchyardMinBinaryLen); err != nil {
		return cached, err
	}

	m.logEvent("success", "", fmt.Sprintf("Updated Switchyard to %s — restarting...", cached.LatestVersion))
	return cached, nil
}

func isTrustedSwitchyardAssetURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" {
		return false
	}
	if !strings.EqualFold(u.Host, "github.com") {
		return false
	}
	return strings.HasPrefix(strings.ToLower(u.Path), "/jamesplotts/switchyard/releases/download/")
}

func selectSwitchyardAsset(assets []forge.ReleaseAsset, goos, goarch string) *forge.ReleaseAsset {
	goos = strings.ToLower(goos)
	goarch = strings.ToLower(goarch)

	var fallback *forge.ReleaseAsset
	for i := range assets {
		a := &assets[i]
		if a.IsSourceZip || !isTrustedSwitchyardAssetURL(a.DownloadURL) {
			continue
		}
		low := strings.ToLower(a.Name)
		if !strings.Contains(low, "-"+goos+"-"+goarch) {
			continue
		}
		if goos == "windows" {
			if strings.HasSuffix(low, ".exe") {
				return a
			}
			if strings.HasSuffix(low, ".zip") && fallback == nil {
				fallback = a
			}
		} else if strings.HasSuffix(low, ".tar.gz") {
			return a
		}
	}
	return fallback
}

func downloadSelfUpdateAsset(ctx context.Context, assetURL, ghToken string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", assetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Switchyard-Railroader-ModManager")
	if strings.TrimSpace(ghToken) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(ghToken))
	}
	resp, err := selfUpdateClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, switchyardMaxAssetLen+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > switchyardMaxAssetLen {
		return nil, fmt.Errorf("release asset exceeds safety limit")
	}
	return data, nil
}

func extractBinaryFromAsset(assetName string, raw []byte, goos string) ([]byte, error) {
	low := strings.ToLower(assetName)
	switch {
	case strings.HasSuffix(low, ".tar.gz"):
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("corrupt gzip archive: %w", err)
		}
		defer gr.Close()
		tr := tar.NewReader(gr)
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("corrupt tar archive: %w", err)
			}
			if hdr.Typeflag != tar.TypeReg {
				continue
			}
			base := strings.ToLower(filepath.Base(hdr.Name))
			if strings.HasPrefix(base, "switchyard") {
				return io.ReadAll(io.LimitReader(tr, switchyardMaxAssetLen))
			}
		}
		return nil, fmt.Errorf("switchyard binary not found inside %s", assetName)

	case strings.HasSuffix(low, ".zip"):
		zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			return nil, fmt.Errorf("corrupt zip archive: %w", err)
		}
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			base := strings.ToLower(filepath.Base(f.Name))
			if strings.HasPrefix(base, "switchyard") && (goos != "windows" || strings.HasSuffix(base, ".exe")) {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				bin, err := io.ReadAll(io.LimitReader(rc, switchyardMaxAssetLen))
				rc.Close()
				return bin, err
			}
		}
		return nil, fmt.Errorf("switchyard binary not found inside %s", assetName)

	default:
		return raw, nil
	}
}

func verifyExecutableMagic(bin []byte, goos string, minLen int) error {
	if len(bin) < minLen || len(bin) < 4 {
		return fmt.Errorf("downloaded binary is unexpectedly small (%d bytes)", len(bin))
	}
	switch goos {
	case "linux":
		if bin[0] != 0x7f || bin[1] != 'E' || bin[2] != 'L' || bin[3] != 'F' {
			return fmt.Errorf("downloaded file is not a valid Linux ELF executable")
		}
	case "windows":
		if bin[0] != 'M' || bin[1] != 'Z' {
			return fmt.Errorf("downloaded file is not a valid Windows PE executable")
		}
	case "darwin":
		isMachO := (bin[0] == 0xcf && bin[1] == 0xfa && bin[2] == 0xed && bin[3] == 0xfe) ||
			(bin[0] == 0xfe && bin[1] == 0xed && bin[2] == 0xfa && bin[3] == 0xcf) ||
			(bin[0] == 0xce && bin[1] == 0xfa && bin[2] == 0xed && bin[3] == 0xfe) ||
			(bin[0] == 0xfe && bin[1] == 0xed && bin[2] == 0xfa && bin[3] == 0xce) ||
			(bin[0] == 0xca && bin[1] == 0xfe && bin[2] == 0xba && bin[3] == 0xbe) ||
			(bin[0] == 0xbe && bin[1] == 0xba && bin[2] == 0xfe && bin[3] == 0xca)
		if !isMachO {
			return fmt.Errorf("downloaded file is not a valid macOS Mach-O executable")
		}
	}
	return nil
}

func replaceExecutableFromAsset(exePath, assetName string, rawAsset []byte, goos string, minLen int) error {
	bin, err := extractBinaryFromAsset(assetName, rawAsset, goos)
	if err != nil {
		return err
	}
	if err := verifyExecutableMagic(bin, goos, minLen); err != nil {
		return err
	}

	dir := filepath.Dir(exePath)
	tmpFile, err := os.CreateTemp(dir, ".switchyard-update-*")
	if err != nil {
		return fmt.Errorf("cannot write update in %s (check folder permissions): %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(bin); err != nil {
		tmpFile.Close()
		return fmt.Errorf("failed writing new binary: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("failed closing new binary: %w", err)
	}
	if goos != "windows" {
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			return fmt.Errorf("chmod failed: %w", err)
		}
	}

	backupPath := exePath + ".old"
	_ = os.Remove(backupPath)

	// Move current binary aside first (works on Windows even while running!).
	if err := os.Rename(exePath, backupPath); err != nil {
		return fmt.Errorf("cannot replace running binary %s: %w", exePath, err)
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		// Roll back so the user is never left without a binary.
		_ = os.Rename(backupPath, exePath)
		return fmt.Errorf("failed installing new binary: %w", err)
	}
	cleanupTmp = false
	if goos != "windows" {
		_ = os.Remove(backupPath)
	}
	return nil
}

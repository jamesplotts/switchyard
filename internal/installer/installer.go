package installer

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"switchyard/internal/forge"
	"switchyard/internal/modinfo"
	"switchyard/internal/procutil"
)

// ProgressFunc reports installation progress (phase, 0-100 percent, human message).
type ProgressFunc func(phase string, percent int, message string)

// InstallRequest describes what to download/clone and where to install it.
type InstallRequest struct {
	ModID             string
	RepoName          string
	Provider          string
	CloneURL          string
	DownloadURL       string
	FallbackURL       string // tried if DownloadURL fails (the forge's own asset when DownloadURL is the site's copy)
	AssetName         string
	GitRef            string
	Version           string
	ModsDir           string
	DisabledDir       string
	BackupsDir        string
	MaxBackups        int
	ExistingFolder    string
	ExistingVersion   string
	PreviousFiles     []string
	PreserveUserFiles bool
	CurrentlyDisabled bool
	GitHubToken       string
	GitLabToken       string
	GiteaToken        string
}

// InstallResult describes the completed installation on disk.
type InstallResult struct {
	FolderName     string       `json:"folderName"`
	InstallPath    string       `json:"installPath"`
	Info           modinfo.Info `json:"info"`
	InstalledFiles []string     `json:"installedFiles"`
	BackupID       string       `json:"backupId,omitempty"`
}

// BackupEntry represents a restorable snapshot of a previous mod version.
type BackupEntry struct {
	ID         string `json:"id"`
	Version    string `json:"version"`
	FolderName string `json:"folderName"`
	CreatedAt  string `json:"createdAt"`
	FileCount  int    `json:"fileCount"`
	SizeBytes  int64  `json:"sizeBytes"`
}

type backupMeta struct {
	Version    string `json:"version"`
	FolderName string `json:"folderName"`
	CreatedAt  string `json:"createdAt"`
}

var downloadClient = &http.Client{
	Timeout: 10 * time.Minute,
}

// Install downloads (or clones) a mod release, validates its Railroader Info.json layout,
// backs up any previous version, and installs it cleanly into ModsDir (or DisabledDir if disabled).
func Install(ctx context.Context, req InstallRequest, progress ProgressFunc) (*InstallResult, error) {
	report := func(phase string, pct int, msg string) {
		if progress != nil {
			progress(phase, pct, msg)
		}
	}

	if strings.TrimSpace(req.ModsDir) == "" {
		return nil, fmt.Errorf("Railroader Mods directory is not configured")
	}

	tmpDir, err := os.MkdirTemp("", "switchyard-install-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	extractDir := filepath.Join(tmpDir, "extracted")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return nil, err
	}

	if req.DownloadURL != "" {
		zipPath := filepath.Join(tmpDir, "download.zip")
		report("downloading", 0, "Downloading "+fallbackStr(req.AssetName, "archive")+"...")
		progress := func(pct int, downloaded, total int64) {
			if total > 0 {
				report("downloading", pct, fmt.Sprintf("Downloading %s (%d%%)", fallbackStr(req.AssetName, "archive"), pct))
			} else {
				report("downloading", 50, fmt.Sprintf("Downloading %s (%s)", fallbackStr(req.AssetName, "archive"), formatBytes(downloaded)))
			}
		}
		err := downloadFile(ctx, req, zipPath, progress)
		if err != nil && req.FallbackURL != "" && req.FallbackURL != req.DownloadURL {
			report("downloading", 0, "Site download failed ("+err.Error()+"); trying the release directly...")
			alt := req
			alt.DownloadURL = req.FallbackURL
			err = downloadFile(ctx, alt, zipPath, progress)
		}
		if err != nil {
			return nil, fmt.Errorf("download failed: %w", err)
		}
		report("extracting", 70, "Extracting archive...")
		if err := extractZip(zipPath, extractDir); err != nil {
			return nil, fmt.Errorf("extract failed: %w", err)
		}
	} else if req.CloneURL != "" {
		report("downloading", 20, "Cloning repository...")
		if err := shallowClone(ctx, req.CloneURL, req.GitRef, extractDir); err != nil {
			return nil, err
		}
	} else {
		return nil, fmt.Errorf("no downloadable release asset or git clone URL available for this repository")
	}

	report("installing", 82, "Inspecting mod manifest...")
	return installFromExtractedDir(extractDir, req, report)
}

// InstallFromZipFile installs directly from a local zip file (also used by unit tests).
func InstallFromZipFile(zipPath string, req InstallRequest, progress ProgressFunc) (*InstallResult, error) {
	report := func(phase string, pct int, msg string) {
		if progress != nil {
			progress(phase, pct, msg)
		}
	}
	tmpDir, err := os.MkdirTemp("", "switchyard-local-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	extractDir := filepath.Join(tmpDir, "extracted")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return nil, err
	}
	if err := extractZip(zipPath, extractDir); err != nil {
		return nil, err
	}
	return installFromExtractedDir(extractDir, req, report)
}

// ZipModCandidate describes a viable Railroader 0.6+ mod found inside a zip archive
// without extracting the archive to disk.
type ZipModCandidate struct {
	RelDir     string       `json:"relDir"`     // slash-separated directory inside zip ("" for zip root)
	FolderName string       `json:"folderName"` // target folder name under Railroader/Mods
	Info       modinfo.Info `json:"info"`
	HasDLL     bool         `json:"hasDll"`
}

// InspectZipMods reads only the Info.json manifests and file listing of a zip archive
// to determine whether it contains one or more viable Railroader 0.6+ (MoW) mods.
func InspectZipMods(zipPath string) ([]ZipModCandidate, error) {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("invalid zip archive: %w", err)
	}
	defer r.Close()

	// Build a set of normalized entry paths (lowercase) to verify DLL presence fast.
	entrySet := make(map[string]bool, len(r.File))
	var infoFiles []*zip.File
	for _, f := range r.File {
		name := strings.TrimPrefix(strings.ReplaceAll(f.Name, `\`, "/"), "./")
		if name == "" || strings.HasPrefix(name, "__MACOSX/") {
			continue
		}
		if !f.FileInfo().IsDir() {
			entrySet[strings.ToLower(name)] = true
		}
		if f.FileInfo().IsDir() {
			continue
		}
		parts := strings.Split(name, "/")
		skip := false
		for _, p := range parts[:len(parts)-1] {
			low := strings.ToLower(p)
			if low == ".git" || low == "__macosx" || low == "node_modules" || low == "obj" {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		if strings.EqualFold(parts[len(parts)-1], "Info.json") {
			infoFiles = append(infoFiles, f)
		}
	}

	if len(infoFiles) == 0 {
		return nil, fmt.Errorf("no Info.json manifest found inside archive")
	}

	var candidates []ZipModCandidate
	var lastReject string
	for _, f := range infoFiles {
		rc, err := f.Open()
		if err != nil {
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(rc, 2<<20))
		rc.Close()
		if readErr != nil {
			continue
		}
		if reason := rejectLegacyManifest(raw); reason != "" {
			lastReject = reason
			continue
		}
		info, parseErr := modinfo.ParseBytes(raw)
		if parseErr != nil {
			lastReject = "invalid Info.json JSON"
			continue
		}
		if strings.TrimSpace(info.EffectiveID()) == "" && strings.TrimSpace(info.Name) == "" {
			lastReject = "Info.json missing identifier and name"
			continue
		}

		normName := strings.TrimPrefix(strings.ReplaceAll(f.Name, `\`, "/"), "./")
		relDir := ""
		if idx := strings.LastIndex(normName, "/"); idx >= 0 {
			relDir = normName[:idx]
		}

		// Verify all declared DLL assemblies exist next to Info.json inside the zip.
		if len(info.Assemblies) > 0 {
			var missing []string
			for _, asm := range info.Assemblies {
				asmNorm := strings.TrimPrefix(strings.ReplaceAll(asm, `\`, "/"), "./")
				want := asmNorm
				if relDir != "" {
					want = relDir + "/" + asmNorm
				}
				if !entrySet[strings.ToLower(want)] {
					missing = append(missing, asm)
				}
			}
			if len(missing) > 0 {
				lastReject = fmt.Sprintf("missing compiled DLL(s): %s", strings.Join(missing, ", "))
				continue
			}
		}

		// Check if any .dll exists directly in relDir.
		hasDLL := info.IsDLL()
		if !hasDLL {
			prefix := strings.ToLower(relDir)
			if prefix != "" {
				prefix += "/"
			}
			for ep := range entrySet {
				if strings.HasPrefix(ep, prefix) {
					rest := strings.TrimPrefix(ep, prefix)
					if !strings.Contains(rest, "/") && strings.HasSuffix(rest, ".dll") {
						hasDLL = true
						break
					}
				}
			}
		}

		folderName := chooseZipCandidateFolder(relDir, info, zipPath)
		candidates = append(candidates, ZipModCandidate{
			RelDir:     relDir,
			FolderName: folderName,
			Info:       info,
			HasDLL:     hasDLL,
		})
	}

	if len(candidates) == 0 {
		if lastReject != "" {
			return nil, fmt.Errorf("%s", lastReject)
		}
		return nil, fmt.Errorf("no viable Railroader 0.6+ mod found inside archive")
	}

	// Sort shallowest first and drop nested Info.json candidates that sit inside an already-accepted mod root.
	sort.Slice(candidates, func(i, j int) bool {
		di := dirDepth(candidates[i].RelDir)
		dj := dirDepth(candidates[j].RelDir)
		if di != dj {
			return di < dj
		}
		return strings.ToLower(candidates[i].RelDir) < strings.ToLower(candidates[j].RelDir)
	})
	var top []ZipModCandidate
	for _, c := range candidates {
		nested := false
		for _, parent := range top {
			if parent.RelDir == "" || strings.HasPrefix(strings.ToLower(c.RelDir), strings.ToLower(parent.RelDir)+"/") {
				nested = true
				break
			}
		}
		if !nested {
			top = append(top, c)
		}
	}
	return top, nil
}

// InstallZipCandidate extracts zipPath and installs a specific ZipModCandidate into ModsDir.
func InstallZipCandidate(zipPath string, cand ZipModCandidate, req InstallRequest, progress ProgressFunc) (*InstallResult, error) {
	report := func(phase string, pct int, msg string) {
		if progress != nil {
			progress(phase, pct, msg)
		}
	}
	if strings.TrimSpace(req.ModsDir) == "" {
		return nil, fmt.Errorf("Railroader Mods directory is not configured")
	}

	tmpDir, err := os.MkdirTemp("", "switchyard-watch-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	extractDir := filepath.Join(tmpDir, "extracted")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return nil, err
	}
	report("extracting", 35, "Extracting "+filepath.Base(zipPath)+"...")
	if err := extractZip(zipPath, extractDir); err != nil {
		return nil, fmt.Errorf("extract failed: %w", err)
	}

	modRoot := extractDir
	if cand.RelDir != "" {
		modRoot = filepath.Join(extractDir, filepath.FromSlash(cand.RelDir))
	}
	infoPath := filepath.Join(modRoot, "Info.json")
	info, err := modinfo.ParseFile(infoPath)
	if err != nil {
		// Fallback to case-insensitive match inside modRoot.
		if entries, rErr := os.ReadDir(modRoot); rErr == nil {
			for _, e := range entries {
				if !e.IsDir() && strings.EqualFold(e.Name(), "Info.json") {
					info, err = modinfo.ParseFile(filepath.Join(modRoot, e.Name()))
					break
				}
			}
		}
		if err != nil {
			return nil, fmt.Errorf("cannot read Info.json from extracted archive: %w", err)
		}
	}
	return installModRoot(extractDir, modRoot, info, req, report)
}

func rejectLegacyManifest(raw []byte) string {
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		raw = raw[3:]
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "invalid Info.json JSON"
	}
	hasKey := func(k string) bool {
		for fk := range fields {
			if strings.EqualFold(fk, k) {
				return true
			}
		}
		return false
	}
	// Legacy UnityModManager / pre-0.6 Railloader manifests use EntryMethod / ManagerVersion / AssemblyName
	// and do not have a Railroader 0.6 MoW "identifier" field.
	if !hasKey("identifier") && (hasKey("EntryMethod") || hasKey("ManagerVersion") || hasKey("AssemblyName")) {
		return "legacy pre-0.6 UnityModManager/Railloader mod (not Railroader 0.6+ MoW)"
	}
	return ""
}

func dirDepth(relDir string) int {
	if relDir == "" {
		return 0
	}
	return len(strings.Split(relDir, "/"))
}

func chooseZipCandidateFolder(relDir string, info modinfo.Info, zipPath string) string {
	if relDir != "" {
		base := relDir
		if idx := strings.LastIndex(relDir, "/"); idx >= 0 {
			base = relDir[idx+1:]
		}
		if !strings.EqualFold(base, "Mods") &&
			!strings.EqualFold(base, "ModDev") &&
			!githubZipRootRe.MatchString(base) {
			if clean := sanitizeFolderName(base); clean != "" {
				return clean
			}
		}
	}
	if name := sanitizeFolderName(info.Name); name != "" {
		return name
	}
	if id := info.EffectiveID(); id != "" {
		parts := strings.Split(id, "/")
		if clean := sanitizeFolderName(parts[len(parts)-1]); clean != "" {
			return clean
		}
	}
	base := strings.TrimSuffix(filepath.Base(zipPath), filepath.Ext(zipPath))
	if clean := sanitizeFolderName(base); clean != "" {
		return clean
	}
	return "RailroaderMod"
}

func installFromExtractedDir(extractDir string, req InstallRequest, report ProgressFunc) (*InstallResult, error) {
	modRoot, info, err := locateModRoot(extractDir)
	if err != nil {
		return nil, err
	}
	return installModRoot(extractDir, modRoot, info, req, report)
}

func installModRoot(extractDir, modRoot string, info modinfo.Info, req InstallRequest, report ProgressFunc) (*InstallResult, error) {

	// Verify DLL assemblies actually exist next to Info.json (catches source-only zips of C# DLL mods).
	if len(info.Assemblies) > 0 {
		var missing []string
		for _, asm := range info.Assemblies {
			asmPath := filepath.Join(modRoot, asm)
			if _, statErr := os.Stat(asmPath); statErr != nil {
				missing = append(missing, asm)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf(
				"this download appears to be a source archive — required compiled DLL(s) are missing (%s). Publish a compiled release .zip on the repository or adjust the asset filter",
				strings.Join(missing, ", "),
			)
		}
	}

	folderName := chooseFolderName(req.ExistingFolder, extractDir, modRoot, info, req.RepoName)

	// Target parent directory is ModsDir when enabled, or DisabledDir/<modID> when disabled.
	targetParent := req.ModsDir
	if req.CurrentlyDisabled && req.DisabledDir != "" {
		targetParent = filepath.Join(req.DisabledDir, req.ModID)
	}
	if err := os.MkdirAll(targetParent, 0o755); err != nil {
		return nil, fmt.Errorf("cannot create target directory %s: %w", targetParent, err)
	}
	destDir := filepath.Join(targetParent, folderName)

	// Create backup if an existing installation is present.
	var backupID string
	if st, err := os.Stat(destDir); err == nil && st.IsDir() {
		report("installing", 86, "Backing up previous version...")
		if req.BackupsDir != "" {
			if id, bErr := createBackup(destDir, folderName, req.ModID, fallbackStr(req.ExistingVersion, "previous"), req.BackupsDir, req.MaxBackups); bErr == nil {
				backupID = id
			}
		}
		if req.PreserveUserFiles && len(req.PreviousFiles) > 0 {
			removeTrackedFiles(destDir, req.PreviousFiles)
		} else {
			if err := os.RemoveAll(destDir); err != nil {
				return nil, fmt.Errorf("failed to remove previous mod folder: %w", err)
			}
		}
	}

	report("installing", 92, "Copying mod files to "+folderName+"...")
	installedFiles, err := copyModTree(modRoot, destDir)
	if err != nil {
		return nil, fmt.Errorf("failed to install mod files: %w", err)
	}

	// If Info.json had a valid version (not a template placeholder), keep it; otherwise fallback to release tag.
	if strings.Contains(info.Version, "__VERSION__") || strings.TrimSpace(info.Version) == "" {
		info.Version = req.Version
	}

	report("done", 100, "Installed "+fallbackStr(info.Name, folderName))
	return &InstallResult{
		FolderName:     folderName,
		InstallPath:    destDir,
		Info:           info,
		InstalledFiles: installedFiles,
		BackupID:       backupID,
	}, nil
}

// DisableMod moves an installed mod out of Railroader's Mods directory into Switchyard's disabled staging folder.
func DisableMod(modsDir, disabledDir, modID, folderName string) error {
	if folderName == "" {
		return fmt.Errorf("mod is not installed")
	}
	src := filepath.Join(modsDir, folderName)
	dst := filepath.Join(disabledDir, modID, folderName)
	if _, err := os.Stat(src); err != nil {
		if _, dErr := os.Stat(dst); dErr == nil {
			return nil // already disabled
		}
		return fmt.Errorf("installed mod folder not found at %s", src)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	_ = os.RemoveAll(dst)
	return moveDir(src, dst)
}

// EnableMod moves a disabled mod from staging back into Railroader's Mods directory.
func EnableMod(modsDir, disabledDir, modID, folderName string) error {
	if folderName == "" {
		return fmt.Errorf("mod is not installed")
	}
	src := filepath.Join(disabledDir, modID, folderName)
	dst := filepath.Join(modsDir, folderName)
	if _, err := os.Stat(src); err != nil {
		if _, dErr := os.Stat(dst); dErr == nil {
			return nil // already enabled
		}
		return fmt.Errorf("disabled mod staging folder not found at %s", src)
	}
	if err := os.MkdirAll(modsDir, 0o755); err != nil {
		return err
	}
	_ = os.RemoveAll(dst)
	return moveDir(src, dst)
}

// UninstallMod removes the mod from both ModsDir and DisabledDir.
func UninstallMod(modsDir, disabledDir, modID, folderName string) error {
	if folderName == "" {
		return nil
	}
	if modsDir != "" {
		if err := os.RemoveAll(filepath.Join(modsDir, folderName)); err != nil {
			return err
		}
	}
	if disabledDir != "" && modID != "" {
		if err := os.RemoveAll(filepath.Join(disabledDir, modID)); err != nil {
			return err
		}
	}
	return nil
}

// ListBackups returns all saved backups for a mod, newest first.
func ListBackups(backupsDir, modID string) ([]BackupEntry, error) {
	modBackupDir := filepath.Join(backupsDir, modID)
	entries, err := os.ReadDir(modBackupDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []BackupEntry{}, nil
		}
		return nil, err
	}
	var out []BackupEntry
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(modBackupDir, e.Name())
		var meta backupMeta
		if raw, err := os.ReadFile(filepath.Join(dir, ".switchyard-backup.json")); err == nil {
			_ = json.Unmarshal(raw, &meta)
		}
		contentDir := filepath.Join(dir, "content")
		files, size := countDir(contentDir)
		out = append(out, BackupEntry{
			ID:         e.Name(),
			Version:    fallbackStr(meta.Version, "unknown"),
			FolderName: meta.FolderName,
			CreatedAt:  meta.CreatedAt,
			FileCount:  files,
			SizeBytes:  size,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID > out[j].ID
	})
	return out, nil
}

// RestoreBackup restores a saved backup into ModsDir (or DisabledDir if disabled).
func RestoreBackup(backupsDir, modsDir, disabledDir, modID, backupID, currentFolder string, currentlyDisabled bool) (*InstallResult, error) {
	if strings.Contains(backupID, "..") || strings.ContainsAny(backupID, `/\`) {
		return nil, fmt.Errorf("invalid backup id")
	}
	backupPath := filepath.Join(backupsDir, modID, backupID)
	contentDir := filepath.Join(backupPath, "content")
	if st, err := os.Stat(contentDir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("backup %q not found", backupID)
	}
	var meta backupMeta
	if raw, err := os.ReadFile(filepath.Join(backupPath, ".switchyard-backup.json")); err == nil {
		_ = json.Unmarshal(raw, &meta)
	}
	folderName := fallbackStr(currentFolder, meta.FolderName)
	if folderName == "" {
		folderName = modID
	}

	targetParent := modsDir
	if currentlyDisabled && disabledDir != "" {
		targetParent = filepath.Join(disabledDir, modID)
	}
	if err := os.MkdirAll(targetParent, 0o755); err != nil {
		return nil, err
	}
	destDir := filepath.Join(targetParent, folderName)
	if err := os.RemoveAll(destDir); err != nil {
		return nil, err
	}
	files, err := copyModTree(contentDir, destDir)
	if err != nil {
		return nil, err
	}
	info, _ := modinfo.ParseFile(filepath.Join(destDir, "Info.json"))
	if info.Version == "" {
		info.Version = meta.Version
	}
	return &InstallResult{
		FolderName:     folderName,
		InstallPath:    destDir,
		Info:           info,
		InstalledFiles: files,
	}, nil
}

func createBackup(srcDir, folderName, modID, version, backupsDir string, maxBackups int) (string, error) {
	if maxBackups <= 0 {
		maxBackups = 5
	}
	now := time.Now().UTC()
	safeVer := sanitizeFolderName(version)
	if safeVer == "" {
		safeVer = "unknown"
	}
	id := fmt.Sprintf("%s_%s", now.Format("20060102-150405"), safeVer)
	backupDir := filepath.Join(backupsDir, modID, id)
	contentDir := filepath.Join(backupDir, "content")
	if _, err := copyModTree(srcDir, contentDir); err != nil {
		return "", err
	}
	meta := backupMeta{
		Version:    version,
		FolderName: folderName,
		CreatedAt:  now.Format(time.RFC3339),
	}
	raw, _ := json.MarshalIndent(meta, "", "  ")
	_ = os.WriteFile(filepath.Join(backupDir, ".switchyard-backup.json"), raw, 0o600)

	// Prune older backups.
	all, err := ListBackups(backupsDir, modID)
	if err == nil && len(all) > maxBackups {
		for _, old := range all[maxBackups:] {
			_ = os.RemoveAll(filepath.Join(backupsDir, modID, old.ID))
		}
	}
	return id, nil
}

func downloadFile(ctx context.Context, req InstallRequest, destPath string, onProgress func(pct int, downloaded, total int64)) error {
	httpReq, err := http.NewRequestWithContext(ctx, "GET", req.DownloadURL, nil)
	if err != nil {
		return err
	}
	httpReq.Header.Set("User-Agent", "Switchyard-Railroader-ModManager/1.0")
	// Access tokens go only to the forge they belong to, never to railroadermods.com.
	provider := req.Provider
	if IsSiteURL(req.DownloadURL) {
		provider = ""
	}
	switch provider {
	case forge.ProviderGitHub:
		if strings.TrimSpace(req.GitHubToken) != "" {
			httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(req.GitHubToken))
		}
	case forge.ProviderGitLab:
		if strings.TrimSpace(req.GitLabToken) != "" {
			httpReq.Header.Set("PRIVATE-TOKEN", strings.TrimSpace(req.GitLabToken))
		}
	case forge.ProviderGitea:
		if strings.TrimSpace(req.GiteaToken) != "" {
			httpReq.Header.Set("Authorization", "token "+strings.TrimSpace(req.GiteaToken))
		}
	}

	resp, err := downloadClient.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d downloading %s", resp.StatusCode, req.DownloadURL)
	}

	out, err := os.Create(destPath)
	if err != nil {
		return err
	}
	defer out.Close()

	total := resp.ContentLength
	buf := make([]byte, 64*1024)
	var downloaded int64
	lastPct := -1

	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				return wErr
			}
			downloaded += int64(n)
			if onProgress != nil {
				pct := 0
				if total > 0 {
					pct = int(float64(downloaded) / float64(total) * 70) // download is 0..70%
					if pct > 70 {
						pct = 70
					}
				}
				if pct != lastPct {
					lastPct = pct
					onProgress(pct, downloaded, total)
				}
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return rErr
		}
	}
	return nil
}

func shallowClone(ctx context.Context, cloneURL, gitRef, destDir string) error {
	args := []string{"clone", "--depth", "1"}
	if strings.TrimSpace(gitRef) != "" {
		args = append(args, "--branch", strings.TrimSpace(gitRef))
	}
	args = append(args, cloneURL, destDir)
	cmd := exec.CommandContext(ctx, "git", args...)
	procutil.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git clone failed: %s", strings.TrimSpace(string(out)))
	}
	// Strip .git metadata so it's never copied into Railroader Mods/.
	_ = os.RemoveAll(filepath.Join(destDir, ".git"))
	return nil
}

func extractZip(zipPath, destDir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("invalid zip archive: %w", err)
	}
	defer r.Close()

	cleanDest := filepath.Clean(destDir)
	var totalBytes int64
	const maxTotalBytes int64 = 8 << 30 // 8 GB safety cap (covers large asset packs)

	for _, f := range r.File {
		name := strings.ReplaceAll(f.Name, `\`, "/")
		if strings.HasPrefix(name, "__MACOSX/") || strings.HasSuffix(name, "/.DS_Store") || name == ".DS_Store" {
			continue
		}
		targetPath := filepath.Join(cleanDest, filepath.FromSlash(name))
		cleanTarget := filepath.Clean(targetPath)
		rel, relErr := filepath.Rel(cleanDest, cleanTarget)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
			return fmt.Errorf("unsafe zip entry path: %q", f.Name)
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(cleanTarget, 0o755); err != nil {
				return err
			}
			continue
		}

		if err := os.MkdirAll(filepath.Dir(cleanTarget), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		outFile, err := os.OpenFile(cleanTarget, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			rc.Close()
			return err
		}
		written, copyErr := io.Copy(outFile, io.LimitReader(rc, maxTotalBytes-totalBytes+1))
		outFile.Close()
		rc.Close()
		if copyErr != nil {
			return copyErr
		}
		totalBytes += written
		if totalBytes > maxTotalBytes {
			return fmt.Errorf("zip archive exceeds maximum allowed extracted size")
		}
	}
	return nil
}

// locateModRoot walks extractDir to find the Railroader mod root directory containing Info.json.
func locateModRoot(extractDir string) (string, modinfo.Info, error) {
	type candidate struct {
		dir   string
		depth int
		info  modinfo.Info
		score int
	}
	var candidates []candidate

	_ = filepath.WalkDir(extractDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			low := strings.ToLower(d.Name())
			if low == ".git" || low == "__macosx" || low == "node_modules" || low == "obj" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(d.Name(), "Info.json") {
			return nil
		}
		info, parseErr := modinfo.ParseFile(p)
		if parseErr != nil {
			return nil
		}
		dir := filepath.Dir(p)
		rel, _ := filepath.Rel(extractDir, dir)
		depth := 0
		if rel != "." {
			depth = len(strings.Split(filepath.ToSlash(rel), "/"))
		}
		score := 100 - depth*10
		if info.EffectiveID() != "" {
			score += 20
		}
		// Prefer directories where declared DLLs actually exist.
		if len(info.Assemblies) > 0 {
			allPresent := true
			for _, asm := range info.Assemblies {
				if _, sErr := os.Stat(filepath.Join(dir, asm)); sErr != nil {
					allPresent = false
					break
				}
			}
			if allPresent {
				score += 50
			}
		}
		candidates = append(candidates, candidate{dir: dir, depth: depth, info: info, score: score})
		return nil
	})

	if len(candidates) == 0 {
		return "", modinfo.Info{}, fmt.Errorf("no Railroader Info.json manifest found inside archive")
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].depth < candidates[j].depth
	})
	return candidates[0].dir, candidates[0].info, nil
}

var githubZipRootRe = regexp.MustCompile(`^.+-[0-9a-f]{7,40}$`)
var unsafeFolderChars = regexp.MustCompile(`[^A-Za-z0-9._ -]+`)

func chooseFolderName(existing, extractDir, modRoot string, info modinfo.Info, repoName string) string {
	if strings.TrimSpace(existing) != "" {
		return strings.TrimSpace(existing)
	}
	rel, err := filepath.Rel(extractDir, modRoot)
	if err == nil && rel != "." {
		base := filepath.Base(modRoot)
		// Avoid generic container names or GitHub zipball hash roots like "jamesplotts-conductor-a1b2c3d".
		if !strings.EqualFold(base, "Mods") &&
			!strings.EqualFold(base, "ModDev") &&
			!githubZipRootRe.MatchString(base) &&
			!isArchiveVersionDir(base, repoName) {
			clean := sanitizeFolderName(base)
			if clean != "" {
				return clean
			}
		}
	}
	if name := sanitizeFolderName(strings.ReplaceAll(info.Name, " ", "")); name != "" {
		return name
	}
	if name := sanitizeFolderName(repoName); name != "" {
		return name
	}
	return "RailroaderMod"
}

func isArchiveVersionDir(base, repoName string) bool {
	if repoName == "" {
		return false
	}
	lowBase := strings.ToLower(base)
	lowRepo := strings.ToLower(repoName)
	return strings.HasPrefix(lowBase, lowRepo+"-")
}

func sanitizeFolderName(s string) string {
	s = strings.TrimSpace(s)
	s = unsafeFolderChars.ReplaceAllString(s, "")
	s = strings.Trim(s, ". ")
	return s
}

func removeTrackedFiles(root string, files []string) {
	dirs := map[string]struct{}{}
	for _, rel := range files {
		cleanRel := filepath.FromSlash(rel)
		if strings.Contains(cleanRel, "..") || filepath.IsAbs(cleanRel) {
			continue
		}
		full := filepath.Join(root, cleanRel)
		_ = os.Remove(full)
		dir := filepath.Dir(full)
		for dir != root && strings.HasPrefix(dir, root) {
			dirs[dir] = struct{}{}
			dir = filepath.Dir(dir)
		}
	}
	// Sort deepest directories first and remove if empty.
	dirList := make([]string, 0, len(dirs))
	for d := range dirs {
		dirList = append(dirList, d)
	}
	sort.Slice(dirList, func(i, j int) bool {
		return len(dirList[i]) > len(dirList[j])
	})
	for _, d := range dirList {
		_ = os.Remove(d) // fails silently if non-empty (preserving user files!)
	}
}

func copyModTree(srcDir, dstDir string) ([]string, error) {
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return nil, err
	}
	var files []string
	err := filepath.WalkDir(srcDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == srcDir {
			return nil
		}
		name := d.Name()
		if d.IsDir() && (name == ".git" || name == "__MACOSX") {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if err := copyFile(p, target); err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(files)
	return files, err
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cErr := out.Close(); err == nil {
		err = cErr
	}
	return err
}

func moveDir(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Cross-device fallback: copy then remove.
	if _, err := copyModTree(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

func countDir(dir string) (int, int64) {
	var count int
	var total int64
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		count++
		if fi, e := d.Info(); e == nil {
			total += fi.Size()
		}
		return nil
	})
	return count, total
}

func fallbackStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func formatBytes(b int64) string {
	switch {
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

// SiteBase is railroadermods.com; downloads from it get no forge tokens.
const SiteBase = "https://railroadermods.com/"

// IsSiteURL reports whether u is on railroadermods.com.
func IsSiteURL(u string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(u)), SiteBase)
}

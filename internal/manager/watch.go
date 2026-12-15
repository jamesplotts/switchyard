package manager

// Watch folder: monitors a user-configured downloads folder for newly dropped
// Railroader 0.6+ mod .zip files. Existing files at startup (or when the folder
// is first set) are baselined so older archives aren't auto-installed; newly
// arriving .zip files wait for their size/mtime to settle, are inspected via
// Info.json without full extraction, and are either auto-installed or surfaced
// in the UI for 1-click installation.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"switchyard/internal/config"
	"switchyard/internal/forge"
	"switchyard/internal/installer"
	"switchyard/internal/modinfo"
)

const (
	watchPollInterval = 2 * time.Second
	watchMaxRetries   = 5
)

// WatchModSummary is a brief summary of one viable mod found inside a watched zip.
type WatchModSummary struct {
	Identifier string `json:"identifier"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	Author     string `json:"author,omitempty"`
	IsDLL      bool   `json:"isDll"`
	FolderName string `json:"folderName"`
}

// WatchPendingZip describes a viable mod zip waiting in the watch folder.
type WatchPendingZip struct {
	FileName   string            `json:"fileName"`
	Path       string            `json:"path"`
	SizeBytes  int64             `json:"sizeBytes"`
	DetectedAt string            `json:"detectedAt"`
	Mods       []WatchModSummary `json:"mods"`
	Note       string            `json:"note,omitempty"`
	Queued     bool              `json:"queued,omitempty"`
}

// WatchStatus reports the current watch folder configuration and pending zips.
type WatchStatus struct {
	WatchDir           string            `json:"watchDir"`
	ResolvedDir        string            `json:"resolvedDir,omitempty"`
	Active             bool              `json:"active"`
	DirExists          bool              `json:"dirExists"`
	AutoInstall        bool              `json:"autoInstall"`
	DeleteAfterInstall bool              `json:"deleteAfterInstall"`
	Pending            []WatchPendingZip `json:"pending"`
}

type fileSig struct {
	size    int64
	modTime int64
}

type watchFolder struct {
	mu          sync.Mutex
	activeDir   string
	initialized bool
	seen        map[string]fileSig
	settling    map[string]fileSig
	retries     map[string]int
	installing  map[string]bool
	pending     map[string]WatchPendingZip
}

func (w *watchFolder) initMapsLocked() {
	if w.seen == nil {
		w.seen = make(map[string]fileSig)
	}
	if w.settling == nil {
		w.settling = make(map[string]fileSig)
	}
	if w.retries == nil {
		w.retries = make(map[string]int)
	}
	if w.installing == nil {
		w.installing = make(map[string]bool)
	}
	if w.pending == nil {
		w.pending = make(map[string]WatchPendingZip)
	}
}

// ResolveWatchDir expands a leading "~" and cleans the configured watch directory.
func ResolveWatchDir(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	return filepath.Clean(p)
}

// StartWatchFolder starts the background poller that watches Settings.WatchDir.
func (m *Manager) StartWatchFolder(ctx context.Context) {
	// Take initial baseline synchronously so files dropped right after startup are caught.
	m.watchTick(ctx)

	go func() {
		t := time.NewTicker(watchPollInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.watchTick(ctx)
			}
		}
	}()
}

// ResetWatchBaseline clears tracked watch state and baselines the newly configured folder.
func (m *Manager) ResetWatchBaseline() {
	dir := ResolveWatchDir(m.store.Settings().WatchDir)
	w := &m.watch
	w.mu.Lock()
	w.initMapsLocked()
	w.activeDir = dir
	w.seen = make(map[string]fileSig)
	w.settling = make(map[string]fileSig)
	w.retries = make(map[string]int)
	w.pending = make(map[string]WatchPendingZip)
	w.initialized = true
	if dir != "" {
		for name, sig := range listZipSigs(dir) {
			w.seen[name] = sig
		}
	}
	w.mu.Unlock()
	if dir != "" {
		m.logEvent("info", "", fmt.Sprintf("Watching mod download folder: %s", dir))
	}
	m.notifyChanged("")
}

// WatchStatus returns the live status of the mod download watch folder.
func (m *Manager) WatchStatus() WatchStatus {
	st := m.store.Settings()
	resolved := ResolveWatchDir(st.WatchDir)
	dirExists := false
	if resolved != "" {
		if info, err := os.Stat(resolved); err == nil && info.IsDir() {
			dirExists = true
		}
	}
	queuedSet := make(map[string]bool)
	for _, q := range m.store.PendingWatchZips() {
		queuedSet[q] = true
	}
	w := &m.watch
	w.mu.Lock()
	pending := make([]WatchPendingZip, 0, len(w.pending))
	for _, p := range w.pending {
		p.Queued = queuedSet[p.FileName]
		pending = append(pending, p)
	}
	w.mu.Unlock()
	sort.Slice(pending, func(i, j int) bool {
		if pending[i].DetectedAt != pending[j].DetectedAt {
			return pending[i].DetectedAt > pending[j].DetectedAt
		}
		return strings.ToLower(pending[i].FileName) < strings.ToLower(pending[j].FileName)
	})
	return WatchStatus{
		WatchDir:           st.WatchDir,
		ResolvedDir:        resolved,
		Active:             resolved != "",
		DirExists:          dirExists,
		AutoInstall:        st.WatchAutoInstall,
		DeleteAfterInstall: st.WatchDeleteAfterInstall,
		Pending:            pending,
	}
}

// ScanWatchFolder scans all existing .zip files in WatchDir and surfaces viable
// Railroader 0.6+ mod zips in the Pending list (without auto-installing).
func (m *Manager) ScanWatchFolder(ctx context.Context) (int, error) {
	dir := ResolveWatchDir(m.store.Settings().WatchDir)
	if dir == "" {
		return 0, fmt.Errorf("no watch folder is configured")
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return 0, fmt.Errorf("watch folder does not exist: %s", dir)
	}

	sigs := listZipSigs(dir)
	found := 0
	for name, sig := range sigs {
		if ctx.Err() != nil {
			break
		}
		fullPath := filepath.Join(dir, name)
		cands, err := installer.InspectZipMods(fullPath)
		if err != nil {
			continue
		}
		entry := buildPendingEntry(name, fullPath, sig.size, cands, "")
		w := &m.watch
		w.mu.Lock()
		w.initMapsLocked()
		w.seen[name] = sig
		w.pending[name] = entry
		w.mu.Unlock()
		found++
	}
	m.logEvent("info", "", fmt.Sprintf("Scanned watch folder %s: found %d viable mod zip(s).", dir, found))
	m.notifyChanged("")
	return found, nil
}

// DismissWatchedZip removes one pending zip (or all if fileName == "") from the pending list
// and takes it off the install-on-quit queue if queued.
func (m *Manager) DismissWatchedZip(fileName string) {
	clean := strings.TrimSpace(fileName)
	w := &m.watch
	w.mu.Lock()
	w.initMapsLocked()
	if clean == "" {
		w.pending = make(map[string]WatchPendingZip)
	} else {
		delete(w.pending, clean)
	}
	w.mu.Unlock()

	queued := m.store.PendingWatchZips()
	if len(queued) > 0 {
		_, relaunch := m.store.PendingUpdates()
		if clean == "" {
			_ = m.store.SetPendingWatchZips(nil, relaunch)
		} else {
			var next []string
			for _, q := range queued {
				if q != clean {
					next = append(next, q)
				}
			}
			_ = m.store.SetPendingWatchZips(next, relaunch)
		}
	}
	m.notifyChanged("")
}

// QueueWatchZip queues (or unqueues) a pending watch-folder .zip file to install when
// Railroader closes. When all is true, every currently pending watch zip is queued (or
// cleared when queue is false).
func (m *Manager) QueueWatchZip(fileName string, all, queue, relaunch bool) error {
	dir := ResolveWatchDir(m.store.Settings().WatchDir)
	if dir == "" {
		return fmt.Errorf("no watch folder is configured")
	}

	cur := m.store.PendingWatchZips()
	keep := make(map[string]bool, len(cur))
	for _, q := range cur {
		keep[q] = true
	}

	if all {
		if !queue {
			keep = map[string]bool{}
		} else {
			w := &m.watch
			w.mu.Lock()
			for name := range w.pending {
				keep[name] = true
			}
			w.mu.Unlock()
		}
	} else {
		cleanName := filepath.Base(strings.TrimSpace(fileName))
		if cleanName == "" || cleanName == "." || cleanName == ".." || cleanName != strings.TrimSpace(fileName) {
			return fmt.Errorf("invalid zip filename")
		}
		if !strings.EqualFold(filepath.Ext(cleanName), ".zip") {
			return fmt.Errorf("only .zip files can be queued")
		}
		if queue {
			fullPath := filepath.Join(dir, cleanName)
			if _, err := os.Stat(fullPath); err != nil {
				return fmt.Errorf("zip file no longer exists: %s", cleanName)
			}
			keep[cleanName] = true
		} else {
			delete(keep, cleanName)
		}
	}

	next := make([]string, 0, len(keep))
	for name := range keep {
		next = append(next, name)
	}
	sort.Strings(next)

	if err := m.store.SetPendingWatchZips(next, relaunch); err != nil {
		return err
	}
	if queue && len(next) > 0 {
		m.logEvent("info", "", fmt.Sprintf("Queued %d watch-folder mod zip(s) from in game; they install when Railroader closes.", len(next)))
	}
	m.notifyChanged("")
	return nil
}

// InstallWatchedZip installs a single .zip file from the configured watch folder.
func (m *Manager) InstallWatchedZip(ctx context.Context, fileName string) ([]*ModView, error) {
	dir := ResolveWatchDir(m.store.Settings().WatchDir)
	if dir == "" {
		return nil, fmt.Errorf("no watch folder is configured")
	}
	cleanName := filepath.Base(strings.TrimSpace(fileName))
	if cleanName == "" || cleanName == "." || cleanName == ".." || cleanName != strings.TrimSpace(fileName) {
		return nil, fmt.Errorf("invalid zip filename")
	}
	if !strings.EqualFold(filepath.Ext(cleanName), ".zip") {
		return nil, fmt.Errorf("only .zip files can be installed")
	}
	fullPath := filepath.Join(dir, cleanName)
	if _, err := os.Stat(fullPath); err != nil {
		m.DismissWatchedZip(cleanName)
		return nil, fmt.Errorf("zip file no longer exists: %s", cleanName)
	}

	deleteAfter := m.store.Settings().WatchDeleteAfterInstall
	views, err := m.installWatchZipFile(ctx, cleanName, fullPath, deleteAfter)
	return views, err
}

// watchTick performs one poll cycle of Settings.WatchDir.
func (m *Manager) watchTick(ctx context.Context) {
	st := m.store.Settings()
	dir := ResolveWatchDir(st.WatchDir)

	w := &m.watch
	w.mu.Lock()
	w.initMapsLocked()
	if dir == "" {
		w.activeDir = ""
		w.initialized = false
		w.seen = make(map[string]fileSig)
		w.settling = make(map[string]fileSig)
		w.retries = make(map[string]int)
		if len(w.pending) > 0 {
			w.pending = make(map[string]WatchPendingZip)
			w.mu.Unlock()
			m.notifyChanged("")
			return
		}
		w.mu.Unlock()
		return
	}

	sigs := listZipSigs(dir)

	// First time seeing this directory: baseline existing zips so old archives aren't auto-installed.
	if !w.initialized || w.activeDir != dir {
		w.activeDir = dir
		w.initialized = true
		w.seen = make(map[string]fileSig, len(sigs))
		w.settling = make(map[string]fileSig)
		w.retries = make(map[string]int)
		w.pending = make(map[string]WatchPendingZip)
		for name, sig := range sigs {
			w.seen[name] = sig
		}
		w.mu.Unlock()
		return
	}

	// Prune deleted/moved files from seen/settling/pending.
	pendingChanged := false
	for name := range w.seen {
		if _, ok := sigs[name]; !ok {
			delete(w.seen, name)
		}
	}
	for name := range w.settling {
		if _, ok := sigs[name]; !ok {
			delete(w.settling, name)
			delete(w.retries, name)
		}
	}
	for name := range w.pending {
		if _, ok := sigs[name]; !ok {
			delete(w.pending, name)
			pendingChanged = true
		}
	}

	// Detect newly arrived or updated .zip files whose size/mtime have settled across a tick.
	type readyItem struct {
		name string
		sig  fileSig
	}
	var ready []readyItem
	for name, sig := range sigs {
		if sig.size <= 0 || w.installing[name] {
			continue
		}
		if prev, ok := w.seen[name]; ok && prev == sig {
			continue
		}
		if prevSettle, ok := w.settling[name]; ok && prevSettle == sig {
			ready = append(ready, readyItem{name: name, sig: sig})
		} else {
			w.settling[name] = sig
		}
	}
	w.mu.Unlock()

	if pendingChanged {
		m.notifyChanged("")
	}

	for _, item := range ready {
		if ctx.Err() != nil {
			return
		}
		m.processWatchedZip(ctx, dir, item.name, item.sig, st.WatchAutoInstall, st.WatchDeleteAfterInstall)
	}
}

func (m *Manager) processWatchedZip(ctx context.Context, dir, name string, sig fileSig, autoInstall, deleteAfter bool) {
	fullPath := filepath.Join(dir, name)
	cands, err := installer.InspectZipMods(fullPath)
	if err != nil {
		// If the archive failed to open, the browser may still be finalizing it — retry briefly.
		if strings.Contains(err.Error(), "invalid zip archive") {
			w := &m.watch
			w.mu.Lock()
			w.retries[name]++
			tries := w.retries[name]
			if tries >= watchMaxRetries {
				w.seen[name] = sig
				delete(w.settling, name)
				delete(w.retries, name)
				w.mu.Unlock()
				m.logEvent("info", "", fmt.Sprintf("Watch folder: skipped %s (%v)", name, err))
			} else {
				w.mu.Unlock()
			}
			return
		}
		w := &m.watch
		w.mu.Lock()
		w.seen[name] = sig
		delete(w.settling, name)
		delete(w.retries, name)
		w.mu.Unlock()
		m.logEvent("info", "", fmt.Sprintf("Watch folder: skipped %s (not a viable Railroader 0.6+ mod: %v)", name, err))
		return
	}

	w := &m.watch
	w.mu.Lock()
	w.seen[name] = sig
	delete(w.settling, name)
	delete(w.retries, name)
	w.mu.Unlock()

	// Safety check: never overwrite an already-installed DLL mod while Railroader is running.
	if autoInstall && m.IsGameRunning() && m.wouldReplaceInstalledDLL(cands) {
		note := "Railroader is running — close the game, then click Install so loaded DLLs aren't overwritten."
		entry := buildPendingEntry(name, fullPath, sig.size, cands, note)
		w.mu.Lock()
		w.pending[name] = entry
		w.mu.Unlock()
		m.logEvent("warn", "", fmt.Sprintf("Watch folder: held %s (%s)", name, note))
		m.sendDesktopNotification("Switchyard: mod zip held", fmt.Sprintf("%s contains a DLL update; close Railroader to install.", name))
		m.notifyChanged("")
		return
	}

	if autoInstall {
		views, err := m.installWatchZipFile(ctx, name, fullPath, deleteAfter)
		if err != nil {
			entry := buildPendingEntry(name, fullPath, sig.size, cands, err.Error())
			w.mu.Lock()
			w.pending[name] = entry
			w.mu.Unlock()
			m.logEvent("warn", "", fmt.Sprintf("Watch folder: could not auto-install %s: %v", name, err))
			m.notifyChanged("")
			return
		}
		names := make([]string, 0, len(views))
		for _, v := range views {
			names = append(names, v.DisplayName)
		}
		m.sendDesktopNotification("Switchyard: installed mod", fmt.Sprintf("Installed %s from watch folder.", strings.Join(names, ", ")))
		return
	}

	entry := buildPendingEntry(name, fullPath, sig.size, cands, "")
	w.mu.Lock()
	w.pending[name] = entry
	w.mu.Unlock()
	modNames := make([]string, 0, len(entry.Mods))
	for _, ms := range entry.Mods {
		modNames = append(modNames, ms.Name)
	}
	m.logEvent("info", "", fmt.Sprintf("Watch folder: found %s (%s) — ready to install.", name, strings.Join(modNames, ", ")))
	m.sendDesktopNotification("Switchyard: mod download ready", fmt.Sprintf("%s is ready to install.", strings.Join(modNames, ", ")))
	m.notifyChanged("")
}

func (m *Manager) installWatchZipFile(ctx context.Context, name, fullPath string, deleteAfter bool) ([]*ModView, error) {
	w := &m.watch
	w.mu.Lock()
	w.initMapsLocked()
	if w.installing[name] {
		w.mu.Unlock()
		return nil, fmt.Errorf("%s is already being installed", name)
	}
	w.installing[name] = true
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.installing, name)
		w.mu.Unlock()
	}()

	views, err := m.InstallLocalZip(ctx, fullPath, deleteAfter)
	if err != nil {
		return nil, err
	}

	w.mu.Lock()
	delete(w.pending, name)
	if deleteAfter {
		delete(w.seen, name)
	} else if st, sErr := os.Stat(fullPath); sErr == nil {
		w.seen[name] = fileSig{size: st.Size(), modTime: st.ModTime().UnixNano()}
	}
	w.mu.Unlock()
	m.notifyChanged("")
	return views, nil
}

// InstallLocalZip validates and installs all viable Railroader 0.6+ mods inside a local
// .zip file, registering or updating them in Switchyard. When deleteAfter is true and
// every mod in the zip installs cleanly, the .zip file is removed from disk.
func (m *Manager) InstallLocalZip(ctx context.Context, zipPath string, deleteAfter bool) ([]*ModView, error) {
	settings := m.store.Settings()
	if strings.TrimSpace(settings.ModsDir) == "" {
		return nil, fmt.Errorf("Railroader Mods directory is not configured")
	}

	cands, err := installer.InspectZipMods(zipPath)
	if err != nil {
		return nil, err
	}

	// Pre-check downgrade protection before modifying anything on disk.
	for _, cand := range cands {
		if existing, ok := m.findExistingForCandidate(cand); ok && existing.InstalledVersion != "" && cand.Info.Version != "" {
			if modinfo.CompareVersions(existing.InstalledVersion, cand.Info.Version) > 0 {
				return nil, fmt.Errorf("%s %s is already installed (newer than zip version %s)",
					fallbackName(existing.Name, cand.Info.Name), existing.InstalledVersion, cand.Info.Version)
			}
		}
	}

	var views []*ModView
	for _, cand := range cands {
		existing, matched := m.findExistingForCandidate(cand)
		modID := newID()
		if matched {
			modID = existing.ID
		}
		if err := m.lockMod(modID); err != nil {
			return views, err
		}

		req := installer.InstallRequest{
			ModID:             modID,
			RepoName:          cand.FolderName,
			Version:           cand.Info.Version,
			ModsDir:           settings.ModsDir,
			DisabledDir:       m.store.DisabledDir(),
			BackupsDir:        m.store.BackupsDir(),
			MaxBackups:        settings.MaxBackupsPerMod,
			PreserveUserFiles: true,
		}
		if matched {
			req.ExistingFolder = existing.InstalledFolder
			req.ExistingVersion = existing.InstalledVersion
			req.PreviousFiles = existing.InstalledFiles
			req.PreserveUserFiles = existing.PreserveUserFiles
			req.CurrentlyDisabled = !existing.Enabled && existing.InstalledVersion != ""
		}

		res, installErr := installer.InstallZipCandidate(zipPath, cand, req, func(phase string, pct int, msg string) {
			m.emit(Event{
				Type:    "progress",
				ModID:   modID,
				Phase:   phase,
				Percent: pct,
				Message: msg,
			})
		})
		if installErr != nil {
			m.unlockMod(modID)
			return views, fmt.Errorf("%s: %w", fallbackName(cand.Info.Name, cand.FolderName), installErr)
		}

		name := strings.TrimSpace(res.Info.Name)
		if name == "" {
			name = res.FolderName
		}
		ver := strings.TrimSpace(res.Info.Version)
		if ver == "" {
			ver = "local"
		}
		now := time.Now().UTC().Format(time.RFC3339)

		if matched {
			_, _, err = m.store.UpdateMod(modID, func(cur *config.ModSource) {
				if name != "" {
					cur.Name = name
				}
				if id := res.Info.EffectiveID(); id != "" {
					cur.Identifier = id
				}
				if res.Info.Author != "" {
					cur.Author = res.Info.Author
				}
				if res.Info.Description != "" {
					cur.Description = res.Info.Description
				}
				cur.IsDLL = res.Info.IsDLL() || cand.HasDLL
				cur.Dependencies = res.Info.Dependencies.Required
				cur.OptionalDeps = res.Info.Dependencies.Optional
				cur.IncompatibleDeps = res.Info.Dependencies.Incompatible
				cur.InstalledFolder = res.FolderName
				cur.InstalledVersion = ver
				cur.InstalledFiles = res.InstalledFiles
				cur.InstalledAt = now
				cur.LastError = ""
			})
		} else {
			provider := forge.ProviderLocal
			repoURL := ""
			if u := strings.TrimSpace(res.Info.URL); u != "" {
				if ref, pErr := forge.ParseRepoURL(u, forge.ProviderAuto); pErr == nil &&
					(ref.Provider == forge.ProviderGitHub || ref.Provider == forge.ProviderGitLab || ref.Provider == forge.ProviderGitea) {
					provider = forge.ProviderAuto
					repoURL = ref.CanonicalURL
				}
			}
			mod := config.ModSource{
				ID:                modID,
				RepoURL:           repoURL,
				Provider:          provider,
				Channel:           forge.ChannelRelease,
				PreserveUserFiles: true,
				Name:              name,
				Identifier:        res.Info.EffectiveID(),
				Author:            res.Info.Author,
				Description:       res.Info.Description,
				IsDLL:             res.Info.IsDLL() || cand.HasDLL,
				Dependencies:      res.Info.Dependencies.Required,
				OptionalDeps:      res.Info.Dependencies.Optional,
				IncompatibleDeps:  res.Info.Dependencies.Incompatible,
				Enabled:           true,
				InstalledFolder:   res.FolderName,
				InstalledVersion:  ver,
				InstalledFiles:    res.InstalledFiles,
				InstalledAt:       now,
				AddedAt:           now,
			}
			err = m.store.UpsertMod(mod)
		}
		m.unlockMod(modID)
		if err != nil {
			return views, err
		}

		actionWord := "Installed"
		if matched && existing.InstalledVersion != "" {
			actionWord = "Updated"
		}
		m.logEvent("success", modID, fmt.Sprintf("%s %s (%s) from %s", actionWord, name, ver, filepath.Base(zipPath)))
		if v, vErr := m.GetModView(modID); vErr == nil {
			views = append(views, v)
		}
	}

	if deleteAfter {
		if rmErr := os.Remove(zipPath); rmErr != nil && !os.IsNotExist(rmErr) {
			m.logEvent("warn", "", fmt.Sprintf("Installed from %s, but could not delete zip: %v", filepath.Base(zipPath), rmErr))
		} else {
			m.logEvent("info", "", fmt.Sprintf("Deleted %s after install.", filepath.Base(zipPath)))
		}
	}

	m.notifyChanged("")
	return views, nil
}

func (m *Manager) findExistingForCandidate(cand installer.ZipModCandidate) (config.ModSource, bool) {
	candID := strings.ToLower(strings.TrimSpace(cand.Info.EffectiveID()))
	candFolder := strings.ToLower(strings.TrimSpace(cand.FolderName))
	for _, mod := range m.store.ListMods() {
		if candID != "" && strings.EqualFold(strings.TrimSpace(mod.Identifier), candID) {
			return mod, true
		}
		if candFolder != "" && strings.EqualFold(strings.TrimSpace(mod.InstalledFolder), candFolder) {
			return mod, true
		}
	}
	return config.ModSource{}, false
}

func (m *Manager) wouldReplaceInstalledDLL(cands []installer.ZipModCandidate) bool {
	for _, cand := range cands {
		if !cand.HasDLL && !cand.Info.IsDLL() {
			continue
		}
		if existing, ok := m.findExistingForCandidate(cand); ok && existing.InstalledVersion != "" && existing.Enabled {
			return true
		}
	}
	return false
}

func (m *Manager) sendDesktopNotification(title, body string) {
	m.game.mu.Lock()
	notify := m.game.notify
	m.game.mu.Unlock()
	if notify != nil {
		_ = notify(title, body)
	}
}

func listZipSigs(dir string) map[string]fileSig {
	out := make(map[string]fileSig)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") || !strings.EqualFold(filepath.Ext(name), ".zip") {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		out[name] = fileSig{size: info.Size(), modTime: info.ModTime().UnixNano()}
	}
	return out
}

func buildPendingEntry(name, fullPath string, size int64, cands []installer.ZipModCandidate, note string) WatchPendingZip {
	mods := make([]WatchModSummary, 0, len(cands))
	for _, c := range cands {
		mods = append(mods, WatchModSummary{
			Identifier: c.Info.EffectiveID(),
			Name:       fallbackName(c.Info.Name, c.FolderName),
			Version:    c.Info.Version,
			Author:     c.Info.Author,
			IsDLL:      c.HasDLL || c.Info.IsDLL(),
			FolderName: c.FolderName,
		})
	}
	return WatchPendingZip{
		FileName:   name,
		Path:       fullPath,
		SizeBytes:  size,
		DetectedAt: time.Now().UTC().Format(time.RFC3339),
		Mods:       mods,
		Note:       note,
	}
}

func fallbackName(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

package manager

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"switchyard/internal/config"
	"switchyard/internal/forge"
	"switchyard/internal/installer"
	"switchyard/internal/modinfo"
)

// Event is pushed over SSE to keep the UI live during checks, downloads, and installs.
type Event struct {
	Type      string `json:"type"` // "progress", "log", "state_changed"
	ModID     string `json:"modId,omitempty"`
	Level     string `json:"level,omitempty"` // "info", "success", "warn", "error"
	Phase     string `json:"phase,omitempty"` // "checking", "downloading", "extracting", "installing", "done", "error"
	Percent   int    `json:"percent,omitempty"`
	Message   string `json:"message,omitempty"`
	Timestamp string `json:"timestamp"`
}

// ModView is the enriched view returned to the UI for each registered mod source.
type ModView struct {
	config.ModSource
	DisplayName          string                   `json:"displayName"`
	Status               string                   `json:"status"` // "up_to_date", "update_available", "not_installed", "disabled", "error"
	HasUpdate            bool                     `json:"hasUpdate"`
	RepoDisplayPath      string                   `json:"repoDisplayPath"`
	RepoCanonicalURL     string                   `json:"repoCanonicalUrl"`
	ResolvedProvider     string                   `json:"resolvedProvider"`
	SiteSlug             string                   `json:"siteSlug,omitempty"`
	SiteURL              string                   `json:"siteUrl,omitempty"`
	SuggestedRepoURL     string                   `json:"suggestedRepoUrl,omitempty"`
	SuggestedAssetFilter string                   `json:"suggestedAssetFilter,omitempty"`
	NoGitRepo             bool                     `json:"noGitRepo,omitempty"`
	NexusURL              string                   `json:"nexusUrl,omitempty"`
	ExternalPageURL       string                   `json:"externalPageUrl,omitempty"`
	ExternalLatestVersion string                   `json:"externalLatestVersion,omitempty"`
	ManualUpdateAvailable bool                     `json:"manualUpdateAvailable,omitempty"`
	InSiteIndex           bool                     `json:"inSiteIndex,omitempty"`
	InstallPath          string                   `json:"installPath,omitempty"`
	DependenciesStatus   []modinfo.DepStatus      `json:"dependenciesStatus,omitempty"`
	OptionalDepsStatus   []modinfo.DepStatus      `json:"optionalDepsStatus,omitempty"`
	Conflicts            []modinfo.ConflictStatus `json:"conflicts,omitempty"`
	RequiredBy           []modinfo.ReverseDep     `json:"requiredBy,omitempty"`
	MissingDepsCount     int                      `json:"missingDepsCount"`
	ActiveConflictsCount int                      `json:"activeConflictsCount"`
	UpdateBreaksDeps     bool                     `json:"updateBreaksDeps"`
	BackupCount          int                      `json:"backupCount"`
}

// RegisterRequest is used to register a new Git repository as a mod source.
type RegisterRequest struct {
	RepoURL           string `json:"repoUrl"`
	Provider          string `json:"provider,omitempty"`
	Channel           string `json:"channel,omitempty"`
	Branch            string `json:"branch,omitempty"`
	AssetFilter       string `json:"assetFilter,omitempty"`
	CustomName        string `json:"customName,omitempty"`
	InstallNow        bool   `json:"installNow,omitempty"`
	PreserveUserFiles *bool  `json:"preserveUserFiles,omitempty"`
}

// ModConfigPatch updates per-mod tracking options.
type ModConfigPatch struct {
	Provider          *string `json:"provider,omitempty"`
	Channel           *string `json:"channel,omitempty"`
	Branch            *string `json:"branch,omitempty"`
	AssetFilter       *string `json:"assetFilter,omitempty"`
	CustomName        *string `json:"customName,omitempty"`
	PreserveUserFiles *bool   `json:"preserveUserFiles,omitempty"`
}

// PackExport is a shareable JSON list of registered Git mod repositories.
type PackExport struct {
	Format     string       `json:"format"`
	ExportedAt string       `json:"exportedAt"`
	Sources    []PackSource `json:"sources"`
}

// PackSource is a single repository entry inside a PackExport.
type PackSource struct {
	Name        string `json:"name,omitempty"`
	RepoURL     string `json:"repoUrl"`
	Provider    string `json:"provider,omitempty"`
	Channel     string `json:"channel,omitempty"`
	Branch      string `json:"branch,omitempty"`
	AssetFilter string `json:"assetFilter,omitempty"`
}

// Manager coordinates store, forge lookups, installation, staging, and live events.
type Manager struct {
	store *config.Store

	subMu       sync.RWMutex
	subscribers map[chan Event]struct{}

	logMu sync.RWMutex
	logs  []Event

	opMu   sync.Mutex
	busyID map[string]bool

	game    gameLink
	watch   watchFolder
	selfUpd selfUpdateState
}

// New creates a Manager backed by store and reconciles persisted mod state with Railroader/Mods on disk.
func New(store *config.Store) *Manager {
	m := &Manager{
		store:       store,
		subscribers: make(map[chan Event]struct{}),
		logs:        make([]Event, 0, 128),
		busyID:      make(map[string]bool),
	}
	m.ReconcileWithDisk()
	return m
}

// ReconcileWithDisk syncs persisted Enabled / InstalledFolder / InstalledVersion fields
// against what is actually present in Railroader/Mods and disabled staging on disk,
// healing any drift (e.g. after manual edits or switching between Switchyard copies).
func (m *Manager) ReconcileWithDisk() {
	st := m.store.Snapshot()
	modsDir := strings.TrimSpace(st.Settings.ModsDir)
	if modsDir == "" {
		return
	}
	info, err := os.Stat(modsDir)
	if err != nil || !info.IsDir() {
		return
	}
	installed, err := modinfo.ScanModsDir(modsDir)
	if err != nil {
		return
	}
	byFolder, byID := indexInstalledMods(installed)
	disabledDir := m.store.DisabledDir()
	changedAny := false
	for _, mod := range st.Mods {
		healed := reconcileModWithDisk(mod, st.Settings, byFolder, byID, disabledDir, true)
		if healed.Enabled == mod.Enabled &&
			healed.InstalledFolder == mod.InstalledFolder &&
			healed.InstalledVersion == mod.InstalledVersion &&
			healed.Identifier == mod.Identifier {
			continue
		}
		_, _, err := m.store.UpdateMod(mod.ID, func(cur *config.ModSource) {
			cur.Enabled = healed.Enabled
			cur.InstalledFolder = healed.InstalledFolder
			cur.InstalledVersion = healed.InstalledVersion
			if cur.Identifier == "" && healed.Identifier != "" {
				cur.Identifier = healed.Identifier
			}
			if len(cur.Dependencies) == 0 && len(healed.Dependencies) > 0 {
				cur.Dependencies = healed.Dependencies
			}
			if len(cur.OptionalDeps) == 0 && len(healed.OptionalDeps) > 0 {
				cur.OptionalDeps = healed.OptionalDeps
			}
			if len(cur.IncompatibleDeps) == 0 && len(healed.IncompatibleDeps) > 0 {
				cur.IncompatibleDeps = healed.IncompatibleDeps
			}
		})
		if err == nil {
			changedAny = true
			stateStr := "enabled"
			if !healed.Enabled {
				stateStr = "disabled"
			} else if healed.InstalledVersion == "" {
				stateStr = "not installed"
			}
			label := mod.Name
			if label == "" {
				label = healed.InstalledFolder
			}
			m.logEvent("info", mod.ID, fmt.Sprintf("Synced %s with Railroader/Mods on disk (%s %s).", label, stateStr, healed.InstalledVersion))
		}
	}
	if changedAny {
		m.notifyChanged("")
	}
}

func indexInstalledMods(installed []modinfo.InstalledMod) (map[string]modinfo.InstalledMod, map[string]modinfo.InstalledMod) {
	byFolder := make(map[string]modinfo.InstalledMod, len(installed))
	byID := make(map[string]modinfo.InstalledMod, len(installed))
	for _, im := range installed {
		byFolder[strings.ToLower(im.FolderName)] = im
		if id := strings.ToLower(im.Info.EffectiveID()); id != "" {
			byID[id] = im
		}
	}
	return byFolder, byID
}

func reconcileModWithDisk(
	mod config.ModSource,
	settings config.Settings,
	byFolder map[string]modinfo.InstalledMod,
	byID map[string]modinfo.InstalledMod,
	disabledDir string,
	modsDirExists bool,
) config.ModSource {
	// Match the live folder in Railroader/Mods by folder name first, then by mod identifier.
	var (
		im    modinfo.InstalledMod
		found bool
	)
	if mod.InstalledFolder != "" {
		im, found = byFolder[strings.ToLower(mod.InstalledFolder)]
	}
	if !found && mod.Identifier != "" {
		im, found = byID[strings.ToLower(mod.Identifier)]
	}
	if found {
		mod.Enabled = true
		mod.InstalledFolder = im.FolderName
		diskVer := strings.TrimSpace(im.Info.Version)
		if diskVer != "" && !strings.Contains(diskVer, "__VERSION__") {
			if mod.InstalledVersion == "" || (mod.Channel != forge.ChannelBranch && modinfo.CompareVersions(diskVer, mod.InstalledVersion) != 0) {
				mod.InstalledVersion = diskVer
			}
		}
		if mod.Identifier == "" && im.Info.EffectiveID() != "" {
			mod.Identifier = im.Info.EffectiveID()
		}
		if mod.ExternalPageURL == "" && isNonForgeExternalURL(im.Info.URL) {
			mod.ExternalPageURL = strings.TrimSpace(im.Info.URL)
		}
		if len(mod.Dependencies) == 0 && len(im.Info.Dependencies.Required) > 0 {
			mod.Dependencies = im.Info.Dependencies.Required
		}
		if len(mod.OptionalDeps) == 0 && len(im.Info.Dependencies.Optional) > 0 {
			mod.OptionalDeps = im.Info.Dependencies.Optional
		}
		if len(mod.IncompatibleDeps) == 0 && len(im.Info.Dependencies.Incompatible) > 0 {
			mod.IncompatibleDeps = im.Info.Dependencies.Incompatible
		}
		return mod
	}

	// Not found in Railroader/Mods: check disabled staging if we know the folder.
	if mod.InstalledFolder != "" && settings.ModsDir != "" && modsDirExists {
		disabledPath := filepath.Join(disabledDir, mod.ID, mod.InstalledFolder)
		if _, err := os.Stat(disabledPath); err == nil {
			mod.Enabled = false
			if info, perr := modinfo.ParseFile(filepath.Join(disabledPath, "Info.json")); perr == nil {
				diskVer := strings.TrimSpace(info.Version)
				if diskVer != "" && !strings.Contains(diskVer, "__VERSION__") && mod.InstalledVersion == "" {
					mod.InstalledVersion = diskVer
				}
			}
		} else {
			// Mod folder is neither in Mods/ nor in disabled staging.
			mod.InstalledVersion = ""
		}
	}
	return mod
}

func (m *Manager) Store() *config.Store {
	return m.store
}

// Subscribe returns a channel receiving live Events and an unsubscribe function.
func (m *Manager) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	m.subMu.Lock()
	m.subscribers[ch] = struct{}{}
	m.subMu.Unlock()
	return ch, func() {
		m.subMu.Lock()
		delete(m.subscribers, ch)
		close(ch)
		m.subMu.Unlock()
	}
}

// Logs returns recent activity log events, newest first.
func (m *Manager) Logs() []Event {
	m.logMu.RLock()
	defer m.logMu.RUnlock()
	out := make([]Event, len(m.logs))
	for i := range m.logs {
		out[i] = m.logs[len(m.logs)-1-i]
	}
	return out
}

func (m *Manager) emit(ev Event) {
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	if ev.Type == "log" {
		m.logMu.Lock()
		m.logs = append(m.logs, ev)
		if len(m.logs) > 200 {
			m.logs = m.logs[len(m.logs)-200:]
		}
		m.logMu.Unlock()
	}
	m.subMu.RLock()
	for ch := range m.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
	m.subMu.RUnlock()
}

func (m *Manager) logEvent(level, modID, msg string) {
	m.emit(Event{
		Type:    "log",
		ModID:   modID,
		Level:   level,
		Message: msg,
	})
}

func (m *Manager) notifyChanged(modID string) {
	m.emit(Event{
		Type:  "state_changed",
		ModID: modID,
	})
}

func (m *Manager) lockMod(id string) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if m.busyID[id] {
		return fmt.Errorf("another operation is already running for this mod")
	}
	m.busyID[id] = true
	return nil
}

func (m *Manager) unlockMod(id string) {
	m.opMu.Lock()
	delete(m.busyID, id)
	m.opMu.Unlock()
}

func (m *Manager) forgeOptions(mod config.ModSource) forge.Options {
	st := m.store.Settings()
	return forge.Options{
		Provider:    mod.Provider,
		Channel:     mod.Channel,
		Branch:      mod.Branch,
		AssetFilter: mod.AssetFilter,
		GitHubToken: st.GitHubToken,
		GitLabToken: st.GitLabToken,
		GiteaToken:  st.GiteaToken,
	}
}

// ListModViews returns all registered mod sources enriched with live disk state, dependency checks, and status.
func (m *Manager) ListModViews() []ModView {
	st := m.store.Snapshot()
	installed, _ := modinfo.ScanModsDir(st.Settings.ModsDir)
	return m.buildViews(st, installed)
}

func (m *Manager) buildViews(st config.State, installed []modinfo.InstalledMod) []ModView {
	byFolder, byID := indexInstalledMods(installed)
	modsDirExists := false
	if d := strings.TrimSpace(st.Settings.ModsDir); d != "" {
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			modsDirExists = true
		}
	}
	regByID := make(map[string]config.ModSource, len(st.Mods))
	for _, src := range st.Mods {
		if id := strings.ToLower(strings.TrimSpace(src.Identifier)); id != "" {
			regByID[id] = src
		}
	}

	views := make([]ModView, 0, len(st.Mods))
	for _, mod := range st.Mods {
		views = append(views, m.buildOneView(mod, st.Settings, installed, byFolder, byID, regByID, modsDirExists))
	}
	return views
}

func (m *Manager) buildOneView(
	mod config.ModSource,
	settings config.Settings,
	installed []modinfo.InstalledMod,
	byFolder map[string]modinfo.InstalledMod,
	byID map[string]modinfo.InstalledMod,
	regByID map[string]config.ModSource,
	modsDirExists bool,
) ModView {
	isLocal := mod.Provider == forge.ProviderLocal || strings.TrimSpace(mod.RepoURL) == ""
	var ref forge.RepoRef
	var refErr error
	displayPath := mod.RepoURL
	canonicalURL := mod.RepoURL
	resolvedProv := mod.Provider
	if isLocal {
		displayPath = "Local (no Git repo linked)"
		canonicalURL = ""
		resolvedProv = forge.ProviderLocal
	} else {
		ref, refErr = forge.ParseRepoURL(mod.RepoURL, mod.Provider)
		if refErr == nil {
			displayPath = ref.DisplayPath
			canonicalURL = ref.CanonicalURL
			resolvedProv = ref.Provider
		}
	}

	// Sync live disk presence so manually moved, enabled, updated, or deleted folders are always reflected.
	mod = reconcileModWithDisk(mod, settings, byFolder, byID, m.store.DisabledDir(), modsDirExists)

	displayName := mod.CustomName
	if displayName == "" {
		displayName = mod.Name
	}
	if displayName == "" && !isLocal && refErr == nil {
		displayName = ref.Repo
	}
	if displayName == "" {
		displayName = mod.InstalledFolder
	}
	if displayName == "" {
		displayName = mod.RepoURL
	}

	hasUpdate := false
	if !isLocal && mod.InstalledVersion != "" && mod.LatestVersion != "" {
		hasUpdate = modinfo.IsNewer(mod.InstalledVersion, mod.LatestVersion)
	}

	status := "not_installed"
	switch {
	case mod.LastError != "" && mod.InstalledVersion == "":
		status = "error"
	case mod.InstalledVersion == "":
		status = "not_installed"
	case !mod.Enabled:
		status = "disabled"
	case isLocal:
		status = "local"
	case hasUpdate:
		status = "update_available"
	case mod.LastError != "":
		status = "error"
	default:
		status = "up_to_date"
	}

	var installPath string
	if mod.InstalledFolder != "" && mod.InstalledVersion != "" {
		if mod.Enabled && settings.ModsDir != "" {
			installPath = filepath.Join(settings.ModsDir, mod.InstalledFolder)
		} else if !mod.Enabled {
			installPath = filepath.Join(m.store.DisabledDir(), mod.ID, mod.InstalledFolder)
		}
	}

	depsStatus := enrichDepActions(modinfo.EvaluateDependencies(mod.Dependencies, installed), regByID)
	optStatus := enrichDepActions(modinfo.EvaluateDependencies(mod.OptionalDeps, installed), regByID)
	conflicts := modinfo.EvaluateIncompatible(mod.IncompatibleDeps, installed)

	proposedNew := ""
	if hasUpdate {
		proposedNew = mod.LatestVersion
	}
	requiredBy := modinfo.FindReverseDependencies(mod.Identifier, proposedNew, installed)

	missingDeps := 0
	for _, d := range depsStatus {
		if !d.Satisfied {
			missingDeps++
		}
	}
	activeConflicts := 0
	for _, c := range conflicts {
		if c.Active {
			activeConflicts++
		}
	}
	updateBreaksDeps := false
	for _, r := range requiredBy {
		if r.WouldBreakOnUpdate {
			updateBreaksDeps = true
			break
		}
	}

	backups, _ := installer.ListBackups(m.store.BackupsDir(), mod.ID)
	siteSlug, siteURL := sitePageFor(canonicalURL, mod.Identifier)
	suggestedRepoURL := ""
	suggestedAssetFilter := ""
	noGitRepo := false
	nexusURL := ""
	externalLatestVersion := ""
	manualUpdateAvailable := false
	inSiteIndex := siteURL != ""

	if isLocal {
		if sm, ok := siteMatchMod(mod.Identifier, mod.InstalledFolder, mod.Name); ok {
			inSiteIndex = true
			if siteSlug == "" {
				siteSlug, siteURL = sm.Slug, sm.URL
			}
			if strings.TrimSpace(sm.Repo) != "" {
				if sref, err := forge.ParseRepoURL(sm.Repo, forge.ProviderAuto); err == nil && sref.Provider != forge.ProviderGit {
					suggestedRepoURL = sref.CanonicalURL
				}
			}
		}
	}
	if entry, ok := repoMapMatch(mod.Identifier, mod.InstalledFolder); ok {
		if entry.NexusURL != "" || entry.Repo != "" || entry.NoRepo {
			inSiteIndex = true
		}
		if isLocal && suggestedRepoURL == "" {
			if entry.Repo != "" {
				if sref, err := forge.ParseRepoURL(entry.Repo, forge.ProviderAuto); err == nil && sref.Provider != forge.ProviderGit {
					suggestedRepoURL = sref.CanonicalURL
					suggestedAssetFilter = entry.AssetFilter
				}
			} else if entry.NoRepo {
				noGitRepo = true
			}
		}
		if entry.NexusURL != "" {
			nexusURL = entry.NexusURL
		}
		if isLocal && entry.Repo == "" && entry.LatestVersion != "" {
			externalLatestVersion = strings.TrimSpace(entry.LatestVersion)
			if mod.InstalledVersion != "" && modinfo.IsNewer(mod.InstalledVersion, externalLatestVersion) {
				manualUpdateAvailable = true
			}
		}
	}
	if nexusURL == "" {
		// Fall back to a Nexus URL declared in the user's local Info.json or Watch Folder zip filename.
		if im, ok := byFolder[strings.ToLower(mod.InstalledFolder)]; ok && isNexusPageURL(im.Info.URL) {
			nexusURL = strings.TrimSpace(im.Info.URL)
		} else if im, ok := byID[strings.ToLower(mod.Identifier)]; ok && isNexusPageURL(im.Info.URL) {
			nexusURL = strings.TrimSpace(im.Info.URL)
		} else if isNexusPageURL(mod.NexusURL) {
			nexusURL = strings.TrimSpace(mod.NexusURL)
		}
	}

	externalPageURL := nexusURL
	if externalPageURL == "" {
		if ext, ok := externalDirectoryMatch(mod.Identifier); ok {
			externalPageURL = ext.ExternalURL
			inSiteIndex = true
		}
	}
	if externalPageURL == "" && isLocal {
		if im, ok := byFolder[strings.ToLower(mod.InstalledFolder)]; ok && isNonForgeExternalURL(im.Info.URL) {
			externalPageURL = strings.TrimSpace(im.Info.URL)
		} else if im, ok := byID[strings.ToLower(mod.Identifier)]; ok && isNonForgeExternalURL(im.Info.URL) {
			externalPageURL = strings.TrimSpace(im.Info.URL)
		} else if isNonForgeExternalURL(mod.ExternalPageURL) {
			externalPageURL = strings.TrimSpace(mod.ExternalPageURL)
		}
	}

	return ModView{
		ModSource:            mod,
		DisplayName:          displayName,
		Status:               status,
		HasUpdate:            hasUpdate,
		RepoDisplayPath:      displayPath,
		RepoCanonicalURL:     canonicalURL,
		ResolvedProvider:     resolvedProv,
		SiteSlug:             siteSlug,
		SiteURL:              siteURL,
		SuggestedRepoURL:     suggestedRepoURL,
		SuggestedAssetFilter: suggestedAssetFilter,
		NoGitRepo:             noGitRepo,
		NexusURL:              nexusURL,
		ExternalPageURL:       externalPageURL,
		ExternalLatestVersion: externalLatestVersion,
		ManualUpdateAvailable: manualUpdateAvailable,
		InSiteIndex:           inSiteIndex,
		InstallPath:          installPath,
		DependenciesStatus:   depsStatus,
		OptionalDepsStatus:   optStatus,
		Conflicts:            conflicts,
		RequiredBy:           requiredBy,
		MissingDepsCount:     missingDeps,
		ActiveConflictsCount: activeConflicts,
		UpdateBreaksDeps:     updateBreaksDeps,
		BackupCount:          len(backups),
	}
}

func enrichDepActions(deps []modinfo.DepStatus, regByID map[string]config.ModSource) []modinfo.DepStatus {
	for i := range deps {
		if deps[i].IsGame || deps[i].Satisfied {
			deps[i].Action = "none"
			continue
		}
		if src, ok := regByID[strings.ToLower(deps[i].Identifier)]; ok {
			deps[i].TargetModID = src.ID
			switch {
			case src.InstalledVersion == "":
				deps[i].Action = "install"
				continue
			case !src.Enabled:
				deps[i].Action = "enable"
				continue
			case src.LatestVersion != "" && modinfo.IsNewer(src.InstalledVersion, src.LatestVersion):
				deps[i].Action = "update"
				continue
			}
		}

		// Check railroadermods.com catalog and repo-map index so missing (or outdated local)
		// dependencies can be installed in 1 click or opened directly on their download page.
		if sm, ok := siteMatchMod(deps[i].Identifier, "", ""); ok {
			deps[i].TargetName = sm.Title
			deps[i].TargetSiteURL = sm.URL
			if strings.TrimSpace(sm.Repo) != "" {
				if ref, err := forge.ParseRepoURL(sm.Repo, forge.ProviderAuto); err == nil && ref.Provider != forge.ProviderGit {
					deps[i].TargetRepoURL = ref.CanonicalURL
					deps[i].Action = "install_repo"
				}
			}
		}
		if entry, ok := repoMapMatch(deps[i].Identifier, ""); ok {
			if deps[i].TargetName == "" && entry.Name != "" {
				deps[i].TargetName = entry.Name
			}
			if deps[i].TargetRepoURL == "" && entry.Repo != "" {
				if ref, err := forge.ParseRepoURL(entry.Repo, forge.ProviderAuto); err == nil && ref.Provider != forge.ProviderGit {
					deps[i].TargetRepoURL = ref.CanonicalURL
					deps[i].TargetAssetFilter = entry.AssetFilter
					deps[i].Action = "install_repo"
				}
			}
			if entry.NexusURL != "" {
				deps[i].TargetNexusURL = entry.NexusURL
				if deps[i].Action == "" && entry.NoRepo {
					deps[i].Action = "nexus"
				}
			}
		}
		if deps[i].Action == "" {
			deps[i].Action = "search"
		}
	}
	return deps
}

// ProbeRepo parses a repo URL and fetches its latest release metadata without registering it.
func (m *Manager) ProbeRepo(ctx context.Context, req RegisterRequest) (*forge.ReleaseInfo, error) {
	st := m.store.Settings()
	opts := forge.Options{
		Provider:    req.Provider,
		Channel:     req.Channel,
		Branch:      req.Branch,
		AssetFilter: req.AssetFilter,
		GitHubToken: st.GitHubToken,
		GitLabToken: st.GitLabToken,
		GiteaToken:  st.GiteaToken,
	}
	return forge.FetchLatest(ctx, req.RepoURL, opts)
}

// RegisterMod registers a new Git repo mod source, checks its latest release, matches any already-installed copy,
// and optionally installs it immediately.
func (m *Manager) RegisterMod(ctx context.Context, req RegisterRequest) (*ModView, error) {
	ref, err := forge.ParseRepoURL(req.RepoURL, req.Provider)
	if err != nil {
		return nil, err
	}

	// Prevent duplicate registration of the same canonical repo URL.
	for _, existing := range m.store.ListMods() {
		if existing.Provider == forge.ProviderLocal || strings.TrimSpace(existing.RepoURL) == "" {
			continue
		}
		if eRef, err := forge.ParseRepoURL(existing.RepoURL, existing.Provider); err == nil {
			if strings.EqualFold(eRef.CanonicalURL, ref.CanonicalURL) {
				return nil, fmt.Errorf("repository %s is already registered", ref.DisplayPath)
			}
		}
	}

	channel := req.Channel
	if channel == "" {
		channel = forge.ChannelRelease
	}
	provider := req.Provider
	if provider == "" {
		provider = forge.ProviderAuto
	}
	preserve := true
	if req.PreserveUserFiles != nil {
		preserve = *req.PreserveUserFiles
	}

	mod := config.ModSource{
		ID:                newID(),
		RepoURL:           ref.CanonicalURL,
		Provider:          provider,
		Channel:           channel,
		Branch:            strings.TrimSpace(req.Branch),
		AssetFilter:       strings.TrimSpace(req.AssetFilter),
		CustomName:        strings.TrimSpace(req.CustomName),
		PreserveUserFiles: preserve,
		Name:              ref.Repo,
		Author:            ref.Owner,
		Enabled:           true,
		AddedAt:           time.Now().UTC().Format(time.RFC3339),
	}
	if ref.Provider == forge.ProviderGit {
		mod.RepoURL = ref.CloneURL
	}

	// Auto-detect if this mod is already installed in Railroader's Mods folder (matching Info.json URL or repo name).
	if installed, err := modinfo.ScanModsDir(m.store.Settings().ModsDir); err == nil {
		for _, im := range installed {
			matched := false
			if im.Info.URL != "" {
				if uRef, err := forge.ParseRepoURL(im.Info.URL, forge.ProviderAuto); err == nil {
					if strings.EqualFold(uRef.CanonicalURL, ref.CanonicalURL) {
						matched = true
					}
				}
			}
			if !matched && strings.EqualFold(strings.ReplaceAll(im.FolderName, "-", ""), strings.ReplaceAll(ref.Repo, "-", "")) {
				// Also verify author matches if present to avoid false matches.
				if im.Info.Author == "" || strings.EqualFold(im.Info.Author, ref.Owner) {
					matched = true
				}
			}
			if matched {
				mod.InstalledFolder = im.FolderName
				mod.InstalledVersion = im.Info.Version
				mod.Identifier = im.Info.EffectiveID()
				if im.Info.Name != "" {
					mod.Name = im.Info.Name
				}
				if im.Info.Author != "" {
					mod.Author = im.Info.Author
				}
				if im.Info.Description != "" {
					mod.Description = im.Info.Description
				}
				mod.IsDLL = im.HasDLL
				mod.Dependencies = im.Info.Dependencies.Required
				mod.OptionalDeps = im.Info.Dependencies.Optional
				mod.IncompatibleDeps = im.Info.Dependencies.Incompatible
				mod.Enabled = true
				break
			}
		}
	}

	// Probe latest release immediately.
	if rel, err := forge.FetchLatest(ctx, mod.RepoURL, m.forgeOptions(mod)); err == nil {
		applyReleaseInfo(&mod, rel)
	} else {
		mod.LastError = err.Error()
		mod.LastCheckedAt = time.Now().UTC().Format(time.RFC3339)
	}

	if err := m.store.UpsertMod(mod); err != nil {
		return nil, err
	}
	m.logEvent("info", mod.ID, fmt.Sprintf("Registered repository %s", ref.DisplayPath))
	m.notifyChanged(mod.ID)

	if req.InstallNow {
		return m.InstallOrUpdate(ctx, mod.ID)
	}
	return m.GetModView(mod.ID)
}

// GetModView returns the enriched view for one mod ID.
func (m *Manager) GetModView(id string) (*ModView, error) {
	st := m.store.Snapshot()
	var target *config.ModSource
	regByID := make(map[string]config.ModSource, len(st.Mods))
	for i := range st.Mods {
		if mid := strings.ToLower(strings.TrimSpace(st.Mods[i].Identifier)); mid != "" {
			regByID[mid] = st.Mods[i]
		}
		if st.Mods[i].ID == id {
			cp := st.Mods[i]
			target = &cp
		}
	}
	if target == nil {
		return nil, fmt.Errorf("mod %q not found", id)
	}
	installed, _ := modinfo.ScanModsDir(st.Settings.ModsDir)
	byFolder, byID := indexInstalledMods(installed)
	modsDirExists := false
	if d := strings.TrimSpace(st.Settings.ModsDir); d != "" {
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			modsDirExists = true
		}
	}
	v := m.buildOneView(*target, st.Settings, installed, byFolder, byID, regByID, modsDirExists)
	return &v, nil
}

// UpdateModConfig updates a mod's tracking configuration and re-checks the repo.
func (m *Manager) UpdateModConfig(ctx context.Context, id string, patch ModConfigPatch) (*ModView, error) {
	_, ok, err := m.store.UpdateMod(id, func(mod *config.ModSource) {
		if patch.Provider != nil {
			mod.Provider = *patch.Provider
		}
		if patch.Channel != nil {
			mod.Channel = *patch.Channel
		}
		if patch.Branch != nil {
			mod.Branch = strings.TrimSpace(*patch.Branch)
		}
		if patch.AssetFilter != nil {
			mod.AssetFilter = strings.TrimSpace(*patch.AssetFilter)
		}
		if patch.CustomName != nil {
			mod.CustomName = strings.TrimSpace(*patch.CustomName)
		}
		if patch.PreserveUserFiles != nil {
			mod.PreserveUserFiles = *patch.PreserveUserFiles
		}
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("mod %q not found", id)
	}
	m.notifyChanged(id)
	return m.CheckOne(ctx, id)
}

// CheckOne checks a single registered repo for its latest version.
func (m *Manager) CheckOne(ctx context.Context, id string) (*ModView, error) {
	return m.checkOne(ctx, id, true)
}

func (m *Manager) checkOne(ctx context.Context, id string, hintSite bool) (*ModView, error) {
	mod, ok := m.store.GetMod(id)
	if !ok {
		return nil, fmt.Errorf("mod %q not found", id)
	}
	if mod.Provider == forge.ProviderLocal || strings.TrimSpace(mod.RepoURL) == "" {
		return m.GetModView(id)
	}
	m.emit(Event{
		Type:    "progress",
		ModID:   id,
		Phase:   "checking",
		Percent: 30,
		Message: "Checking " + mod.Name + "...",
	})

	rel, err := forge.FetchLatest(ctx, mod.RepoURL, m.forgeOptions(mod))
	now := time.Now().UTC().Format(time.RFC3339)

	_, _, saveErr := m.store.UpdateMod(id, func(cur *config.ModSource) {
		cur.LastCheckedAt = now
		if err != nil {
			cur.LastError = err.Error()
			return
		}
		cur.LastError = ""
		applyReleaseInfo(cur, rel)
	})
	if saveErr != nil {
		return nil, saveErr
	}

	if err != nil {
		m.logEvent("error", id, fmt.Sprintf("Check failed for %s: %v", mod.Name, err))
		m.emit(Event{Type: "progress", ModID: id, Phase: "error", Percent: 100, Message: err.Error()})
	} else {
		m.emit(Event{Type: "progress", ModID: id, Phase: "done", Percent: 100, Message: "Checked " + rel.Version})
		if hintSite && rel != nil {
			hintSiteRelease(mod.RepoURL, mod.Channel, rel.Version, rel.IsPrerelease)
		}
	}
	m.notifyChanged(id)
	return m.GetModView(id)
}

// CheckAll checks all registered Git repositories concurrently (bounded worker pool).
func (m *Manager) CheckAll(ctx context.Context) []ModView {
	m.ReconcileWithDisk()
	// railroadermods.com is read alongside the repositories; see site.go.
	siteDone := make(chan struct{})
	go func() {
		defer close(siteDone)
		m.CheckSite(ctx)
	}()

	mods := m.store.ListMods()
	var gitMods []config.ModSource
	for _, mod := range mods {
		if mod.Provider != forge.ProviderLocal && strings.TrimSpace(mod.RepoURL) != "" {
			gitMods = append(gitMods, mod)
		}
	}
	if len(gitMods) == 0 {
		<-siteDone
		return m.ListModViews()
	}
	m.logEvent("info", "", fmt.Sprintf("Checking %d registered repositories for updates...", len(gitMods)))

	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, mod := range gitMods {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			_, _ = m.checkOne(ctx, id, false)
		}(mod.ID)
	}
	wg.Wait()
	<-siteDone

	for _, mod := range m.store.ListMods() {
		if mod.Provider != forge.ProviderLocal && mod.LastError == "" && mod.LatestVersion != "" {
			hintSiteRelease(mod.RepoURL, mod.Channel, mod.LatestVersion, mod.LatestIsPrerelease)
		}
	}

	views := m.ListModViews()
	updates := 0
	for _, v := range views {
		if v.HasUpdate {
			updates++
		}
	}
	if updates > 0 {
		m.logEvent("success", "", fmt.Sprintf("Check complete: %d update(s) available.", updates))
	} else {
		m.logEvent("info", "", "Check complete: all installed mods are up to date.")
	}
	return views
}

// InstallOrUpdate downloads and installs (or updates) the latest release of a registered mod.
func (m *Manager) InstallOrUpdate(ctx context.Context, id string) (*ModView, error) {
	if err := m.lockMod(id); err != nil {
		return nil, err
	}
	defer m.unlockMod(id)

	mod, ok := m.store.GetMod(id)
	if !ok {
		return nil, fmt.Errorf("mod %q not found", id)
	}
	if mod.Provider == forge.ProviderLocal || strings.TrimSpace(mod.RepoURL) == "" {
		return nil, fmt.Errorf("this is a local mod with no Git repository linked yet — link a Git repo first to check or install updates")
	}

	// Refresh latest release metadata first if missing or stale.
	rel, err := forge.FetchLatest(ctx, mod.RepoURL, m.forgeOptions(mod))
	if err != nil {
		_, _, _ = m.store.UpdateMod(id, func(cur *config.ModSource) {
			cur.LastError = err.Error()
			cur.LastCheckedAt = time.Now().UTC().Format(time.RFC3339)
		})
		m.logEvent("error", id, fmt.Sprintf("Failed to resolve release for %s: %v", mod.Name, err))
		m.notifyChanged(id)
		return nil, err
	}

	_, _, _ = m.store.UpdateMod(id, func(cur *config.ModSource) {
		cur.LastError = ""
		cur.LastCheckedAt = time.Now().UTC().Format(time.RFC3339)
		applyReleaseInfo(cur, rel)
	})
	mod, _ = m.store.GetMod(id)

	st := m.store.Settings()

	// Never "update" to an older version: the copy on disk may be newer than Switchyard's record
	// (installed by hand, or by a build that hasn't been released yet).
	if !mod.Enabled || mod.InstalledFolder == "" {
		// disabled or never installed: nothing on disk in Mods to compare
	} else if info, perr := modinfo.ParseFile(filepath.Join(st.ModsDir, mod.InstalledFolder, "Info.json")); perr == nil {
		disk := strings.TrimSpace(info.Version)
		if disk != "" && !strings.Contains(disk, "__VERSION__") && rel.Version != "" && modinfo.CompareVersions(disk, rel.Version) > 0 {
			_, _, _ = m.store.UpdateMod(id, func(cur *config.ModSource) {
				cur.InstalledVersion = disk
				cur.LastError = ""
			})
			m.logEvent("info", id, fmt.Sprintf("%s %s is already installed, newer than the latest release %s; left as it is.", mod.Name, disk, rel.Version))
			m.notifyChanged(id)
			return m.GetModView(id)
		}
	}

	var dlURL, assetName, fallbackURL string
	if rel.Asset != nil {
		dlURL = rel.Asset.DownloadURL
		assetName = rel.Asset.Name
		repoForSite := rel.Repo.CanonicalURL
		if repoForSite == "" {
			repoForSite = mod.RepoURL
		}
		if site := siteZipFor(ctx, repoForSite, rel.Version); site != "" {
			fallbackURL, dlURL = dlURL, site
		}
	}

	req := installer.InstallRequest{
		ModID:             mod.ID,
		RepoName:          rel.Repo.Repo,
		Provider:          rel.Repo.Provider,
		CloneURL:          rel.Repo.CloneURL,
		DownloadURL:       dlURL,
		FallbackURL:       fallbackURL,
		AssetName:         assetName,
		GitRef:            rel.GitRef,
		Version:           rel.Version,
		ModsDir:           st.ModsDir,
		DisabledDir:       m.store.DisabledDir(),
		BackupsDir:        m.store.BackupsDir(),
		MaxBackups:        st.MaxBackupsPerMod,
		ExistingFolder:    mod.InstalledFolder,
		ExistingVersion:   mod.InstalledVersion,
		PreviousFiles:     mod.InstalledFiles,
		PreserveUserFiles: mod.PreserveUserFiles,
		CurrentlyDisabled: !mod.Enabled && mod.InstalledVersion != "",
		GitHubToken:       st.GitHubToken,
		GitLabToken:       st.GitLabToken,
		GiteaToken:        st.GiteaToken,
	}

	m.logEvent("info", id, fmt.Sprintf("Installing %s %s...", mod.Name, rel.Version))
	res, err := installer.Install(ctx, req, func(phase string, pct int, msg string) {
		m.emit(Event{
			Type:    "progress",
			ModID:   id,
			Phase:   phase,
			Percent: pct,
			Message: msg,
		})
	})
	if err != nil {
		_, _, _ = m.store.UpdateMod(id, func(cur *config.ModSource) {
			cur.LastError = err.Error()
		})
		m.logEvent("error", id, fmt.Sprintf("Install failed for %s: %v", mod.Name, err))
		m.emit(Event{Type: "progress", ModID: id, Phase: "error", Percent: 100, Message: err.Error()})
		m.notifyChanged(id)
		return nil, err
	}

	installedVer := rel.Version
	if res.Info.Version != "" && !strings.Contains(res.Info.Version, "__VERSION__") {
		// Keep semantic version aligned if release tag matches Info.json version (e.g. v0.2.13 vs 0.2.13).
		if modinfo.CompareVersions(res.Info.Version, rel.Version) == 0 {
			installedVer = rel.Version
		} else if rel.Version != "" {
			installedVer = rel.Version
		} else {
			installedVer = res.Info.Version
		}
	}

	_, _, err = m.store.UpdateMod(id, func(cur *config.ModSource) {
		cur.LastError = ""
		cur.InstalledFolder = res.FolderName
		cur.InstalledVersion = installedVer
		cur.InstalledFiles = res.InstalledFiles
		cur.InstalledAt = time.Now().UTC().Format(time.RFC3339)
		if cur.InstalledVersion != "" && !req.CurrentlyDisabled {
			cur.Enabled = true
		}
		if res.Info.Name != "" {
			cur.Name = res.Info.Name
		}
		if res.Info.EffectiveID() != "" {
			cur.Identifier = res.Info.EffectiveID()
		}
		if res.Info.Author != "" {
			cur.Author = res.Info.Author
		}
		if res.Info.Description != "" {
			cur.Description = res.Info.Description
		}
		cur.IsDLL = res.Info.IsDLL()
		cur.Dependencies = res.Info.Dependencies.Required
		cur.OptionalDeps = res.Info.Dependencies.Optional
		cur.IncompatibleDeps = res.Info.Dependencies.Incompatible
	})
	if err != nil {
		return nil, err
	}

	m.logEvent("success", id, fmt.Sprintf("Installed %s %s → %s", res.Info.Name, installedVer, res.FolderName))
	m.notifyChanged(id)
	return m.GetModView(id)
}

// UpdateAllResult summarizes an UpdateAll batch run.
type UpdateAllResult struct {
	Updated       int      `json:"updated"`
	Failed        int      `json:"failed"`
	SkippedPinned []string `json:"skippedPinned,omitempty"`
	Errors        []string `json:"errors,omitempty"`
}

// UpdateAll updates every installed mod that has a newer version available,
// skipping any mod whose update would break another enabled mod's strict version pin.
func (m *Manager) UpdateAll(ctx context.Context) UpdateAllResult {
	var res UpdateAllResult
	views := m.ListModViews()
	for _, v := range views {
		if !v.HasUpdate {
			continue
		}
		if v.UpdateBreaksDeps {
			res.SkippedPinned = append(res.SkippedPinned, v.DisplayName)
			m.logEvent("warn", v.ID, fmt.Sprintf("Skipped updating %s during Update All because another enabled mod pins its current version.", v.DisplayName))
			continue
		}
		if _, err := m.InstallOrUpdate(ctx, v.ID); err != nil {
			res.Failed++
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", v.DisplayName, err))
		} else {
			res.Updated++
		}
	}
	return res
}

// DiscoverGitHub searches railroadermods.com and GitHub repositories for Railroader mods
// and annotates already-registered repos.
func (m *Manager) DiscoverGitHub(ctx context.Context, query, mode, sortBy string, page int) (*forge.SearchResponse, error) {
	if page < 1 {
		page = 1
	}
	normMode := strings.ToLower(strings.TrimSpace(mode))

	// Dedicated railroadermods.com catalog view (instant, zero GitHub API calls).
	if normMode == "site" || normMode == "external" {
		const perPage = 24
		var all []forge.SearchResult
		if normMode == "external" {
			all = SearchExternalCatalog(ctx, query)
		} else {
			all = SearchSiteCatalog(ctx, query)
		}
		start := (page - 1) * perPage
		if start > len(all) {
			start = len(all)
		}
		end := start + perPage
		if end > len(all) {
			end = len(all)
		}
		resp := &forge.SearchResponse{
			TotalCount: len(all),
			Page:       page,
			PerPage:    perPage,
			Query:      strings.TrimSpace(query),
			Items:      all[start:end],
		}
		m.markRegisteredSearchResults(resp)
		return resp, nil
	}

	token := m.store.Settings().GitHubToken
	resp, err := forge.SearchGitHubMods(ctx, query, mode, sortBy, page, token)

	// In "all" and "mow" modes on page 1, also merge matching railroadermods.com catalog entries
	// (all curated railroadermods.com mods target 0.6 / MoW) so mods whose GitHub repo lacks a
	// description/topic (like Quick Tab) are always found.
	if (normMode == "" || normMode == "all" || normMode == "mow") && page == 1 {
		siteItems := SearchSiteCatalog(ctx, query)
		if err != nil {
			if len(siteItems) > 0 {
				fallback := &forge.SearchResponse{
					TotalCount: len(siteItems),
					Page:       1,
					PerPage:    24,
					Query:      strings.TrimSpace(query),
					Items:      siteItems,
				}
				m.markRegisteredSearchResults(fallback)
				return fallback, nil
			}
			return nil, err
		}
		if len(siteItems) > 0 {
			mergeSiteDiscoverResults(resp, siteItems, strings.TrimSpace(query) != "")
		}
	} else if err != nil {
		return nil, err
	}

	m.markRegisteredSearchResults(resp)
	return resp, nil
}

func mergeSiteDiscoverResults(resp *forge.SearchResponse, siteItems []forge.SearchResult, prioritizeSite bool) {
	if resp == nil || len(siteItems) == 0 {
		return
	}
	idxByURL := make(map[string]int, len(resp.Items))
	for i, it := range resp.Items {
		idxByURL[strings.ToLower(strings.TrimRight(it.HTMLURL, "/"))] = i
	}
	var extras []forge.SearchResult
	for _, sm := range siteItems {
		key := strings.ToLower(strings.TrimRight(sm.HTMLURL, "/"))
		if idx, exists := idxByURL[key]; exists {
			if strings.TrimSpace(resp.Items[idx].Description) == "" && sm.Description != "" {
				resp.Items[idx].Description = sm.Description
			}
			hasSiteTopic := false
			for _, t := range resp.Items[idx].Topics {
				if strings.EqualFold(t, "railroadermods.com") {
					hasSiteTopic = true
					break
				}
			}
			if !hasSiteTopic {
				resp.Items[idx].Topics = append([]string{"railroadermods.com"}, resp.Items[idx].Topics...)
			}
			continue
		}
		extras = append(extras, sm)
	}
	if len(extras) == 0 {
		return
	}
	if prioritizeSite {
		resp.Items = append(extras, resp.Items...)
	} else {
		resp.Items = append(resp.Items, extras...)
	}
	if resp.TotalCount < len(resp.Items) {
		resp.TotalCount = len(resp.Items)
	}
}

// DiscoverDependency searches railroadermods.com and GitHub for a Railroader mod identifier.
func (m *Manager) DiscoverDependency(ctx context.Context, identifier string) (*forge.SearchResponse, error) {
	id := strings.TrimSpace(identifier)
	var siteMatches []forge.SearchResult
	for _, sm := range siteCatalogSnapshot(ctx) {
		if sm.Identifier != "" && strings.EqualFold(sm.Identifier, id) {
			if sr, ok := siteModToSearchResult(sm); ok {
				siteMatches = append(siteMatches, sr)
			}
		}
	}

	token := m.store.Settings().GitHubToken
	resp, err := forge.SearchGitHubDependency(ctx, identifier, token)
	if err != nil {
		if len(siteMatches) > 0 {
			fallback := &forge.SearchResponse{
				TotalCount: len(siteMatches),
				Page:       1,
				PerPage:    12,
				Query:      id,
				Items:      siteMatches,
			}
			m.markRegisteredSearchResults(fallback)
			return fallback, nil
		}
		return nil, err
	}
	if len(siteMatches) > 0 {
		mergeSiteDiscoverResults(resp, siteMatches, true)
	}
	m.markRegisteredSearchResults(resp)
	return resp, nil
}

func (m *Manager) markRegisteredSearchResults(resp *forge.SearchResponse) {
	if resp == nil {
		return
	}
	byCanonical := map[string]string{}
	byIdent := map[string]string{}
	byExternal := map[string]string{}
	for _, src := range m.store.ListMods() {
		if ref, err := forge.ParseRepoURL(src.RepoURL, src.Provider); err == nil {
			byCanonical[strings.ToLower(ref.CanonicalURL)] = src.ID
		}
		if id := strings.ToLower(strings.TrimSpace(src.Identifier)); id != "" {
			byIdent[id] = src.ID
		}
		if ext := strings.ToLower(strings.TrimRight(strings.TrimSpace(src.NexusURL), "/")); ext != "" {
			byExternal[ext] = src.ID
		}
		if ext := strings.ToLower(strings.TrimRight(strings.TrimSpace(src.ExternalPageURL), "/")); ext != "" {
			byExternal[ext] = src.ID
		}
	}
	for i := range resp.Items {
		key := strings.ToLower(strings.TrimRight(resp.Items[i].HTMLURL, "/"))
		if id, ok := byCanonical[key]; ok {
			resp.Items[i].AlreadyRegistered = true
			resp.Items[i].RegisteredModID = id
			continue
		}
		if resp.Items[i].ExternalOnly {
			if ident := strings.ToLower(strings.TrimSpace(resp.Items[i].Identifier)); ident != "" {
				if id, ok := byIdent[ident]; ok {
					resp.Items[i].AlreadyRegistered = true
					resp.Items[i].RegisteredModID = id
					continue
				}
			}
			if id, ok := byExternal[key]; ok {
				resp.Items[i].AlreadyRegistered = true
				resp.Items[i].RegisteredModID = id
			}
		}
	}
}

// SetEnabled enables or disables an installed mod by moving it between Railroader's Mods folder and staging.
func (m *Manager) SetEnabled(id string, enabled bool) (*ModView, error) {
	if err := m.lockMod(id); err != nil {
		return nil, err
	}
	defer m.unlockMod(id)

	mod, ok := m.store.GetMod(id)
	if !ok {
		return nil, fmt.Errorf("mod %q not found", id)
	}
	if mod.InstalledVersion == "" || mod.InstalledFolder == "" {
		return nil, fmt.Errorf("mod is not installed")
	}

	modsDir := m.store.Settings().ModsDir
	var err error
	if enabled {
		err = installer.EnableMod(modsDir, m.store.DisabledDir(), mod.ID, mod.InstalledFolder)
	} else {
		err = installer.DisableMod(modsDir, m.store.DisabledDir(), mod.ID, mod.InstalledFolder)
	}
	if err != nil {
		m.logEvent("error", id, fmt.Sprintf("Failed to change enabled state for %s: %v", mod.Name, err))
		return nil, err
	}

	_, _, err = m.store.UpdateMod(id, func(cur *config.ModSource) {
		cur.Enabled = enabled
	})
	if err != nil {
		return nil, err
	}
	stateWord := "Enabled"
	if !enabled {
		stateWord = "Disabled"
	}
	m.logEvent("info", id, fmt.Sprintf("%s %s", stateWord, mod.Name))
	m.notifyChanged(id)
	return m.GetModView(id)
}

// Uninstall removes a mod's files from disk while keeping its repository registered.
func (m *Manager) Uninstall(id string) (*ModView, error) {
	if err := m.lockMod(id); err != nil {
		return nil, err
	}
	defer m.unlockMod(id)

	mod, ok := m.store.GetMod(id)
	if !ok {
		return nil, fmt.Errorf("mod %q not found", id)
	}
	if err := installer.UninstallMod(m.store.Settings().ModsDir, m.store.DisabledDir(), mod.ID, mod.InstalledFolder); err != nil {
		return nil, err
	}
	_, _, err := m.store.UpdateMod(id, func(cur *config.ModSource) {
		cur.InstalledVersion = ""
		cur.InstalledFiles = nil
		cur.InstalledAt = ""
		cur.Enabled = true
	})
	if err != nil {
		return nil, err
	}
	m.logEvent("info", id, fmt.Sprintf("Uninstalled %s", mod.Name))
	m.notifyChanged(id)
	return m.GetModView(id)
}

// RemoveSource removes a registered Git source (and optionally deletes its installed files).
func (m *Manager) RemoveSource(id string, deleteFiles bool) error {
	if err := m.lockMod(id); err != nil {
		return err
	}
	defer m.unlockMod(id)

	mod, ok := m.store.GetMod(id)
	if !ok {
		return fmt.Errorf("mod %q not found", id)
	}
	if deleteFiles && mod.InstalledFolder != "" {
		if err := installer.UninstallMod(m.store.Settings().ModsDir, m.store.DisabledDir(), mod.ID, mod.InstalledFolder); err != nil {
			return err
		}
	}
	if _, _, err := m.store.DeleteMod(id); err != nil {
		return err
	}
	m.logEvent("info", id, fmt.Sprintf("Removed repository source %s", mod.Name))
	m.notifyChanged(id)
	return nil
}

// ListBackups returns restorable backups for a mod.
func (m *Manager) ListBackups(id string) ([]installer.BackupEntry, error) {
	if _, ok := m.store.GetMod(id); !ok {
		return nil, fmt.Errorf("mod %q not found", id)
	}
	return installer.ListBackups(m.store.BackupsDir(), id)
}

// RestoreBackup rolls a mod back to a previously saved backup snapshot.
func (m *Manager) RestoreBackup(id, backupID string) (*ModView, error) {
	if err := m.lockMod(id); err != nil {
		return nil, err
	}
	defer m.unlockMod(id)

	mod, ok := m.store.GetMod(id)
	if !ok {
		return nil, fmt.Errorf("mod %q not found", id)
	}
	res, err := installer.RestoreBackup(
		m.store.BackupsDir(),
		m.store.Settings().ModsDir,
		m.store.DisabledDir(),
		mod.ID,
		backupID,
		mod.InstalledFolder,
		!mod.Enabled && mod.InstalledVersion != "",
	)
	if err != nil {
		return nil, err
	}
	_, _, err = m.store.UpdateMod(id, func(cur *config.ModSource) {
		cur.InstalledFolder = res.FolderName
		cur.InstalledVersion = res.Info.Version
		cur.InstalledFiles = res.InstalledFiles
		cur.InstalledAt = time.Now().UTC().Format(time.RFC3339)
		cur.LastError = ""
	})
	if err != nil {
		return nil, err
	}
	m.logEvent("success", id, fmt.Sprintf("Rolled back %s to %s", mod.Name, res.Info.Version))
	m.notifyChanged(id)
	return m.GetModView(id)
}

// DetectedModView adds registerability metadata to a scanned mod from Railroader's Mods folder.
type DetectedModView struct {
	modinfo.InstalledMod
	CanRegisterRepo      bool   `json:"canRegisterRepo"`
	DetectedRepoURL      string `json:"detectedRepoUrl,omitempty"`
	SuggestedAssetFilter string `json:"suggestedAssetFilter,omitempty"`
	SuggestedSiteURL     string `json:"suggestedSiteUrl,omitempty"`
	SuggestedFromSite    bool   `json:"suggestedFromSite,omitempty"`
	NoGitRepo            bool   `json:"noGitRepo,omitempty"`
	NexusURL             string `json:"nexusUrl,omitempty"`
}

// ScanInstalledMods returns all mods currently present in Railroader's Mods folder.
func (m *Manager) ScanInstalledMods() ([]DetectedModView, error) {
	st := m.store.Snapshot()
	mods, err := modinfo.ScanModsDir(st.Settings.ModsDir)
	if err != nil {
		return nil, err
	}
	managedByFolder := map[string]string{}
	managedByID := map[string]string{}
	for _, src := range st.Mods {
		if src.InstalledFolder != "" {
			managedByFolder[strings.ToLower(src.InstalledFolder)] = src.ID
		}
		if src.Identifier != "" {
			managedByID[strings.ToLower(src.Identifier)] = src.ID
		}
	}

	out := make([]DetectedModView, 0, len(mods))
	for _, im := range mods {
		if id, ok := managedByFolder[strings.ToLower(im.FolderName)]; ok {
			im.ManagedBy = id
		} else if id, ok := managedByID[strings.ToLower(im.Info.EffectiveID())]; ok {
			im.ManagedBy = id
		}
		dv := DetectedModView{InstalledMod: im}
		if im.ManagedBy == "" {
			if strings.TrimSpace(im.Info.URL) != "" {
				if ref, err := forge.ParseRepoURL(im.Info.URL, forge.ProviderAuto); err == nil && ref.Provider != forge.ProviderGit {
					dv.CanRegisterRepo = true
					dv.DetectedRepoURL = ref.CanonicalURL
				} else if isNexusPageURL(im.Info.URL) {
					dv.NexusURL = strings.TrimSpace(im.Info.URL)
				}
			}
			if !dv.CanRegisterRepo {
				if sm, ok := siteMatchMod(im.Info.EffectiveID(), im.FolderName, im.Info.Name); ok {
					dv.SuggestedSiteURL = sm.URL
					if strings.TrimSpace(sm.Repo) != "" {
						if ref, err := forge.ParseRepoURL(sm.Repo, forge.ProviderAuto); err == nil && ref.Provider != forge.ProviderGit {
							dv.CanRegisterRepo = true
							dv.DetectedRepoURL = ref.CanonicalURL
							dv.SuggestedFromSite = true
						}
					}
				}
			}
			if entry, ok := repoMapMatch(im.Info.EffectiveID(), im.FolderName); ok {
				if !dv.CanRegisterRepo {
					if entry.Repo != "" {
						if ref, err := forge.ParseRepoURL(entry.Repo, forge.ProviderAuto); err == nil && ref.Provider != forge.ProviderGit {
							dv.CanRegisterRepo = true
							dv.DetectedRepoURL = ref.CanonicalURL
							dv.SuggestedAssetFilter = entry.AssetFilter
							dv.SuggestedFromSite = true
						}
					} else if entry.NoRepo {
						dv.NoGitRepo = true
					}
				}
				if entry.NexusURL != "" {
					dv.NexusURL = entry.NexusURL
				}
			}
		}
		out = append(out, dv)
	}
	return out, nil
}

// DeleteDetectedFolder permanently deletes an unmanaged mod folder directly inside
// Railroader/Mods. Managed folders must be removed via RemoveSource instead.
func (m *Manager) DeleteDetectedFolder(folderName string) error {
	clean := strings.TrimSpace(folderName)
	if clean == "" || clean == "." || clean == ".." || strings.ContainsAny(clean, `/\`) || filepath.Base(clean) != clean {
		return fmt.Errorf("invalid mod folder name %q", folderName)
	}
	st := m.store.Snapshot()
	modsDir := strings.TrimSpace(st.Settings.ModsDir)
	if modsDir == "" {
		return fmt.Errorf("Railroader Mods directory is not configured")
	}
	detected, err := m.ScanInstalledMods()
	if err != nil {
		return err
	}
	var target *DetectedModView
	for i := range detected {
		if detected[i].FolderName == clean {
			target = &detected[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("mod folder %q not found in Railroader/Mods", clean)
	}
	if target.ManagedBy != "" {
		return fmt.Errorf("mod folder %q is managed by Switchyard; remove it from the Mods list instead", clean)
	}
	fullPath := filepath.Join(modsDir, clean)
	if filepath.Dir(filepath.Clean(fullPath)) != filepath.Clean(modsDir) {
		return fmt.Errorf("invalid mod folder path %q", clean)
	}
	if err := os.RemoveAll(fullPath); err != nil {
		return fmt.Errorf("delete folder %s: %w", clean, err)
	}
	name := target.Info.Name
	if name == "" {
		name = clean
	}
	m.logEvent("info", "", fmt.Sprintf("Deleted unmanaged mod folder %s (Mods/%s)", name, clean))
	m.notifyChanged("")
	return nil
}

// ImportDetectedResult summarizes scanning Railroader's Mods folder and importing mods into Switchyard.
type ImportDetectedResult struct {
	ImportedGit   int      `json:"importedGit"`
	ImportedLocal int      `json:"importedLocal"`
	Skipped       int      `json:"skipped"`
	Errors        []string `json:"errors,omitempty"`
}

// ImportFromModsFolder scans Railroader's Mods directory and adds unmanaged mods to Switchyard.
// Mods whose Info.json contains a GitHub/GitLab/Codeberg URL are registered as Git-tracked mods;
// when includeLocal is true, remaining mods without a Git URL are added as managed Local mods
// (supporting Enable/Disable, dependency checks, and linking a Git repo later).
// If singleFolder is non-empty, only that folder is imported.
func (m *Manager) ImportFromModsFolder(ctx context.Context, includeLocal bool, singleFolder string) (ImportDetectedResult, error) {
	var res ImportDetectedResult
	detected, err := m.ScanInstalledMods()
	if err != nil {
		return res, err
	}

	singleFolder = strings.TrimSpace(singleFolder)
	for _, dm := range detected {
		if singleFolder != "" && !strings.EqualFold(dm.FolderName, singleFolder) {
			continue
		}
		if dm.ManagedBy != "" {
			res.Skipped++
			continue
		}

		// If Info.json declares a supported Git repository URL, register and track it directly.
		if dm.CanRegisterRepo && dm.DetectedRepoURL != "" {
			_, err := m.RegisterMod(ctx, RegisterRequest{
				RepoURL:     dm.DetectedRepoURL,
				AssetFilter: dm.SuggestedAssetFilter,
				InstallNow:  false,
			})
			if err != nil {
				if strings.Contains(err.Error(), "already registered") {
					res.Skipped++
				} else {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", dm.FolderName, err))
				}
				continue
			}
			res.ImportedGit++
			continue
		}

		if !includeLocal {
			res.Skipped++
			continue
		}

		// Import as a managed Local mod (no Git repo linked yet).
		name := strings.TrimSpace(dm.Info.Name)
		if name == "" {
			name = dm.FolderName
		}
		ver := strings.TrimSpace(dm.Info.Version)
		if ver == "" {
			ver = "local"
		}
		mod := config.ModSource{
			ID:                newID(),
			Provider:          forge.ProviderLocal,
			RepoURL:           "",
			Channel:           forge.ChannelRelease,
			PreserveUserFiles: true,
			Name:              name,
			Identifier:        dm.Info.EffectiveID(),
			Author:            dm.Info.Author,
			Description:       dm.Info.Description,
			IsDLL:             dm.HasDLL,
			Dependencies:      dm.Info.Dependencies.Required,
			OptionalDeps:      dm.Info.Dependencies.Optional,
			IncompatibleDeps:  dm.Info.Dependencies.Incompatible,
			Enabled:           true,
			InstalledVersion:  ver,
			InstalledFolder:   dm.FolderName,
			InstalledAt:       time.Now().UTC().Format(time.RFC3339),
			AddedAt:           time.Now().UTC().Format(time.RFC3339),
		}
		if err := m.store.UpsertMod(mod); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", dm.FolderName, err))
			continue
		}
		res.ImportedLocal++
	}

	if res.ImportedGit > 0 || res.ImportedLocal > 0 {
		m.logEvent("success", "", fmt.Sprintf("Imported %d Git-tracked and %d local mod(s) from Railroader Mods folder.", res.ImportedGit, res.ImportedLocal))
		m.notifyChanged("")
	}
	return res, nil
}

// LinkRepo attaches a Git repository URL to an existing local/unlinked mod so Switchyard
// can check and install updates for it going forward.
func (m *Manager) LinkRepo(ctx context.Context, id string, req RegisterRequest) (*ModView, error) {
	if _, ok := m.store.GetMod(id); !ok {
		return nil, fmt.Errorf("mod %q not found", id)
	}
	ref, err := forge.ParseRepoURL(req.RepoURL, req.Provider)
	if err != nil {
		return nil, err
	}

	// Prevent duplicating another registered repo.
	for _, existing := range m.store.ListMods() {
		if existing.ID == id || existing.Provider == forge.ProviderLocal || strings.TrimSpace(existing.RepoURL) == "" {
			continue
		}
		if eRef, err := forge.ParseRepoURL(existing.RepoURL, existing.Provider); err == nil {
			if strings.EqualFold(eRef.CanonicalURL, ref.CanonicalURL) {
				return nil, fmt.Errorf("repository %s is already registered by %s", ref.DisplayPath, existing.Name)
			}
		}
	}

	provider := req.Provider
	if provider == "" {
		provider = forge.ProviderAuto
	}
	channel := req.Channel
	if channel == "" {
		channel = forge.ChannelRelease
	}
	repoURL := ref.CanonicalURL
	if ref.Provider == forge.ProviderGit {
		repoURL = ref.CloneURL
	}

	_, _, err = m.store.UpdateMod(id, func(cur *config.ModSource) {
		cur.RepoURL = repoURL
		cur.Provider = provider
		cur.Channel = channel
		cur.Branch = strings.TrimSpace(req.Branch)
		cur.AssetFilter = strings.TrimSpace(req.AssetFilter)
		cur.LastError = ""
	})
	if err != nil {
		return nil, err
	}
	m.logEvent("info", id, fmt.Sprintf("Linked local mod to repository %s", ref.DisplayPath))
	return m.CheckOne(ctx, id)
}

// ExportPack produces a portable JSON pack of all registered Git sources.
func (m *Manager) ExportPack() PackExport {
	mods := m.store.ListMods()
	sources := make([]PackSource, 0, len(mods))
	for _, mod := range mods {
		if mod.Provider == forge.ProviderLocal || strings.TrimSpace(mod.RepoURL) == "" {
			continue
		}
		sources = append(sources, PackSource{
			Name:        mod.Name,
			RepoURL:     mod.RepoURL,
			Provider:    mod.Provider,
			Channel:     mod.Channel,
			Branch:      mod.Branch,
			AssetFilter: mod.AssetFilter,
		})
	}
	return PackExport{
		Format:     "switchyard-pack-v1",
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		Sources:    sources,
	}
}

// BulkImportResult summarizes a batch import of repo URLs or pack entries.
type BulkImportResult struct {
	Added   int      `json:"added"`
	Skipped int      `json:"skipped"`
	Errors  []string `json:"errors,omitempty"`
}

// BulkImport registers multiple repository sources at once.
func (m *Manager) BulkImport(ctx context.Context, sources []PackSource) BulkImportResult {
	var res BulkImportResult
	for _, src := range sources {
		u := strings.TrimSpace(src.RepoURL)
		if u == "" || strings.HasPrefix(u, "#") {
			continue
		}
		_, err := m.RegisterMod(ctx, RegisterRequest{
			RepoURL:     u,
			Provider:    src.Provider,
			Channel:     src.Channel,
			Branch:      src.Branch,
			AssetFilter: src.AssetFilter,
		})
		if err != nil {
			if strings.Contains(err.Error(), "already registered") {
				res.Skipped++
			} else {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", u, err))
			}
			continue
		}
		res.Added++
	}
	return res
}

// SystemInfo exposes platform, paths, and GitHub rate limit to the UI.
type SystemInfo struct {
	OS            string                `json:"os"`
	Arch          string                `json:"arch"`
	DataDir       string                `json:"dataDir"`
	DetectedPaths []config.DetectedPath `json:"detectedPaths"`
	GitHubRate    forge.RateLimitInfo   `json:"githubRate"`
}

func (m *Manager) SystemInfo() SystemInfo {
	return SystemInfo{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		DataDir:       m.store.DataDir(),
		DetectedPaths: config.DetectRailroaderModsPaths(),
		GitHubRate:    forge.GitHubRateLimit(),
	}
}

func applyReleaseInfo(mod *config.ModSource, rel *forge.ReleaseInfo) {
	mod.LatestVersion = rel.Version
	mod.LatestReleaseName = rel.ReleaseName
	mod.LatestReleaseURL = rel.ReleaseURL
	mod.LatestNotes = rel.Notes
	mod.LatestPublishedAt = rel.PublishedAt
	mod.LatestIsPrerelease = rel.IsPrerelease
	if rel.Asset != nil {
		mod.LatestAssetName = rel.Asset.Name
		mod.LatestAssetSize = rel.Asset.Size
		mod.LatestDownloadURL = rel.Asset.DownloadURL
		mod.LatestIsSourceZip = rel.Asset.IsSourceZip
	} else {
		mod.LatestAssetName = ""
		mod.LatestAssetSize = 0
		mod.LatestDownloadURL = ""
		mod.LatestIsSourceZip = false
	}
	if mod.Description == "" && rel.RepoDescription != "" {
		mod.Description = rel.RepoDescription
	}
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

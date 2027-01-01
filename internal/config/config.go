package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Settings holds user-configurable Switchyard settings.
type Settings struct {
	ModsDir                 string `json:"modsDir"`
	WatchDir                string `json:"watchDir,omitempty"`
	WatchAutoInstall        bool   `json:"watchAutoInstall,omitempty"`
	WatchDeleteAfterInstall bool   `json:"watchDeleteAfterInstall,omitempty"`
	WatchAutoSuggestLinks   bool   `json:"watchAutoSuggestLinks,omitempty"`
	WatchAutoSuggestAsked   bool   `json:"watchAutoSuggestAsked,omitempty"`
	GitHubToken             string `json:"githubToken,omitempty"`
	GitLabToken             string `json:"gitlabToken,omitempty"`
	GiteaToken              string `json:"giteaToken,omitempty"`
	CheckOnStartup          bool   `json:"checkOnStartup"`
	MaxBackupsPerMod        int    `json:"maxBackupsPerMod"`
}

// ModSource represents a registered Git repository mod source and its local install state.
type ModSource struct {
	ID                 string   `json:"id"`
	RepoURL            string   `json:"repoUrl"`
	Provider           string   `json:"provider"`                     // "auto", "github", "gitlab", "gitea", "git"
	Channel            string   `json:"channel"`                      // "release", "prerelease", "branch"
	Branch             string   `json:"branch,omitempty"`             // used when channel == "branch"
	AssetFilter        string   `json:"assetFilter,omitempty"`        // optional substring/glob for multi-asset releases
	CustomName         string   `json:"customName,omitempty"`         // optional user override
	PreserveUserFiles  bool     `json:"preserveUserFiles"`            // preserve untracked user files during update

	// Discovered / cached metadata from repo & Info.json
	Name               string   `json:"name"`
	Identifier         string   `json:"identifier,omitempty"`
	Author             string   `json:"author,omitempty"`
	Description        string   `json:"description,omitempty"`
	NexusURL           string   `json:"nexusUrl,omitempty"`
	ExternalPageURL    string   `json:"externalPageUrl,omitempty"`
	IsDLL              bool     `json:"isDll"`
	Dependencies       []string `json:"dependencies,omitempty"`
	OptionalDeps       []string `json:"optionalDeps,omitempty"`
	IncompatibleDeps   []string `json:"incompatibleDeps,omitempty"`

	// Install state
	Enabled            bool     `json:"enabled"`
	InstalledVersion   string   `json:"installedVersion,omitempty"`
	InstalledFolder    string   `json:"installedFolder,omitempty"`
	InstalledFiles     []string `json:"installedFiles,omitempty"`
	InstalledAt        string   `json:"installedAt,omitempty"`

	// Latest remote release state
	LatestVersion      string   `json:"latestVersion,omitempty"`
	LatestReleaseName  string   `json:"latestReleaseName,omitempty"`
	LatestReleaseURL   string   `json:"latestReleaseUrl,omitempty"`
	LatestNotes        string   `json:"latestNotes,omitempty"`
	LatestPublishedAt  string   `json:"latestPublishedAt,omitempty"`
	LatestAssetName    string   `json:"latestAssetName,omitempty"`
	LatestAssetSize    int64    `json:"latestAssetSize,omitempty"`
	LatestDownloadURL  string   `json:"latestDownloadUrl,omitempty"`
	LatestIsSourceZip  bool     `json:"latestIsSourceZip,omitempty"`
	LatestIsPrerelease bool     `json:"latestIsPrerelease,omitempty"`
	LastCheckedAt      string   `json:"lastCheckedAt,omitempty"`
	LastError          string   `json:"lastError,omitempty"`

	AddedAt            string   `json:"addedAt"`
}

// State is the complete persisted Switchyard state saved to state.json.
type State struct {
	Version  int         `json:"version"`
	Settings Settings    `json:"settings"`
	Mods     []ModSource `json:"mods"`

	// Updates the in-game Switchyard Link mod asked for; installed once Railroader closes.
	PendingUpdates   []string `json:"pendingUpdates,omitempty"`
	PendingWatchZips []string `json:"pendingWatchZips,omitempty"`
	RelaunchAfter    bool     `json:"relaunchAfterUpdates,omitempty"`

	// railroadermods.com: the mods seen there at the last check, and the new ones
	// not yet dismissed. SiteCheckedAt is empty until the first check.
	SiteKnownMods []string  `json:"siteKnownMods,omitempty"`
	SiteNewMods   []SiteMod `json:"siteNewMods,omitempty"`
	SiteCheckedAt string    `json:"siteCheckedAt,omitempty"`
}

// SiteMod is a mod listed on railroadermods.com (hosted or external directory link).
type SiteMod struct {
	EntryType   string `json:"entryType,omitempty"` // "hosted" (or "") or "external"
	Slug        string `json:"slug,omitempty"`
	Identifier  string `json:"identifier,omitempty"`
	Title       string `json:"title"`
	Author      string `json:"author,omitempty"`
	Category    string `json:"category,omitempty"`
	Tagline     string `json:"tagline,omitempty"`
	Repo        string `json:"repo,omitempty"`
	URL         string `json:"url"`
	ExternalURL string `json:"externalUrl,omitempty"`
	FoundAt     string `json:"foundAt,omitempty"` // when a check first saw it
}

// Store manages thread-safe access and atomic persistence of Switchyard state.
type Store struct {
	mu      sync.RWMutex
	dataDir string
	path    string
	state   State
}

// OpenStore initializes or loads Switchyard state from dataDir.
func OpenStore(dataDir, modsDirOverride string) (*Store, error) {
	if dataDir == "" {
		dataDir = DefaultDataDir()
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{
		dataDir: dataDir,
		path:    filepath.Join(dataDir, "state.json"),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	if modsDirOverride != "" {
		s.state.Settings.ModsDir = modsDirOverride
	} else if s.state.Settings.ModsDir == "" {
		s.state.Settings.ModsDir = BestModsDir()
	}
	if s.state.Settings.MaxBackupsPerMod <= 0 {
		s.state.Settings.MaxBackupsPerMod = 5
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) DataDir() string {
	return s.dataDir
}

func (s *Store) DisabledDir() string {
	return filepath.Join(s.dataDir, "disabled")
}

func (s *Store) BackupsDir() string {
	return filepath.Join(s.dataDir, "backups")
}

func (s *Store) load() error {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			s.state = State{
				Version: 1,
				Settings: Settings{
					ModsDir:          BestModsDir(),
					CheckOnStartup:   true,
					MaxBackupsPerMod: 5,
				},
				Mods: []ModSource{},
			}
			return nil
		}
		return err
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	if st.Mods == nil {
		st.Mods = []ModSource{}
	}
	s.state = st
	return nil
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		// Windows fallback if an antivirus/indexer briefly holds the target file.
		_ = os.Remove(s.path)
		if err2 := os.Rename(tmp, s.path); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	return nil
}

// Snapshot returns a deep copy of the current state.
func (s *Store) Snapshot() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := s.state
	cp.Mods = make([]ModSource, len(s.state.Mods))
	for i, m := range s.state.Mods {
		m.Dependencies = append([]string(nil), m.Dependencies...)
		m.OptionalDeps = append([]string(nil), m.OptionalDeps...)
		m.IncompatibleDeps = append([]string(nil), m.IncompatibleDeps...)
		m.InstalledFiles = append([]string(nil), m.InstalledFiles...)
		cp.Mods[i] = m
	}
	cp.PendingUpdates = append([]string(nil), s.state.PendingUpdates...)
	cp.PendingWatchZips = append([]string(nil), s.state.PendingWatchZips...)
	return cp
}

// Settings returns a copy of current settings.
func (s *Store) Settings() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Settings
}

// UpdateSettings updates settings and saves to disk.
func (s *Store) UpdateSettings(fn func(*Settings)) (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.state.Settings)
	if s.state.Settings.MaxBackupsPerMod <= 0 {
		s.state.Settings.MaxBackupsPerMod = 5
	}
	if err := s.saveLocked(); err != nil {
		return Settings{}, err
	}
	return s.state.Settings, nil
}

// GetMod returns a copy of a mod source by ID.
func (s *Store) GetMod(id string) (ModSource, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.state.Mods {
		if m.ID == id {
			m.Dependencies = append([]string(nil), m.Dependencies...)
			m.OptionalDeps = append([]string(nil), m.OptionalDeps...)
			m.IncompatibleDeps = append([]string(nil), m.IncompatibleDeps...)
			m.InstalledFiles = append([]string(nil), m.InstalledFiles...)
			return m, true
		}
	}
	return ModSource{}, false
}

// ListMods returns copies of all registered mod sources.
func (s *Store) ListMods() []ModSource {
	return s.Snapshot().Mods
}

// UpsertMod adds or replaces a mod source by ID.
func (s *Store) UpsertMod(mod ModSource) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if mod.AddedAt == "" {
		mod.AddedAt = time.Now().UTC().Format(time.RFC3339)
	}
	for i, existing := range s.state.Mods {
		if existing.ID == mod.ID {
			s.state.Mods[i] = mod
			return s.saveLocked()
		}
	}
	s.state.Mods = append(s.state.Mods, mod)
	return s.saveLocked()
}

// UpdateMod modifies an existing mod in place under lock and persists.
func (s *Store) UpdateMod(id string, fn func(*ModSource)) (ModSource, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Mods {
		if s.state.Mods[i].ID == id {
			fn(&s.state.Mods[i])
			if err := s.saveLocked(); err != nil {
				return ModSource{}, true, err
			}
			cp := s.state.Mods[i]
			cp.Dependencies = append([]string(nil), cp.Dependencies...)
			cp.OptionalDeps = append([]string(nil), cp.OptionalDeps...)
			cp.IncompatibleDeps = append([]string(nil), cp.IncompatibleDeps...)
			cp.InstalledFiles = append([]string(nil), cp.InstalledFiles...)
			return cp, true, nil
		}
	}
	return ModSource{}, false, nil
}

// DeleteMod removes a mod source by ID.
func (s *Store) DeleteMod(id string) (ModSource, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, m := range s.state.Mods {
		if m.ID == id {
			s.state.Mods = append(s.state.Mods[:i], s.state.Mods[i+1:]...)
			return m, true, s.saveLocked()
		}
	}
	return ModSource{}, false, nil
}

// PendingUpdates returns the queued mod IDs and whether to relaunch the game afterwards.
func (s *Store) PendingUpdates() ([]string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.state.PendingUpdates...), s.state.RelaunchAfter
}

// SetPendingUpdates replaces the update queue and persists it.
func (s *Store) SetPendingUpdates(ids []string, relaunch bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.PendingUpdates = append([]string(nil), ids...)
	s.state.RelaunchAfter = relaunch && (len(ids) > 0 || len(s.state.PendingWatchZips) > 0)
	return s.saveLocked()
}

// PendingWatchZips returns the watch-folder zip filenames queued to install when the game closes.
func (s *Store) PendingWatchZips() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.state.PendingWatchZips...)
}

// SetPendingWatchZips replaces the queued watch-folder zip list and persists it.
func (s *Store) SetPendingWatchZips(names []string, relaunch bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.PendingWatchZips = append([]string(nil), names...)
	s.state.RelaunchAfter = relaunch && (len(names) > 0 || len(s.state.PendingUpdates) > 0)
	return s.saveLocked()
}

// SiteCatalog returns the railroadermods.com mods seen at the last check, the ones
// that check found new, and when it ran ("" = never).
func (s *Store) SiteCatalog() (known []string, fresh []SiteMod, checkedAt string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.state.SiteKnownMods...), append([]SiteMod(nil), s.state.SiteNewMods...), s.state.SiteCheckedAt
}

// SetSiteCatalog records a railroadermods.com check.
func (s *Store) SetSiteCatalog(known []string, fresh []SiteMod, checkedAt string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.SiteKnownMods = append([]string(nil), known...)
	s.state.SiteNewMods = append([]SiteMod(nil), fresh...)
	s.state.SiteCheckedAt = checkedAt
	return s.saveLocked()
}

package manager

// New mods on railroadermods.com: every update check also reads the site's mod
// list and compares it with the one seen at the previous check. Mods that weren't
// there before are reported (log and desktop notification) and stay listed on the
// web page and in game until dismissed, installed, or a week old.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
	siteNewsKeep = 7 * 24 * time.Hour
	siteModPage  = "https://railroadermods.com/mod/"
)

var (
	siteCatalogURL         = "https://railroadermods.com/mods.json"
	siteRepoMapURL         = "https://railroadermods.com/repo-map.json"
	siteSuggestURL         = "https://railroadermods.com/api/v1/repo-map/suggest"
	siteVersionSightingURL = "https://railroadermods.com/api/v1/repo-map/version-sighting"
	siteHintURL            = "https://railroadermods.com/api/v1/mods/"
)

// SiteNews is the result of the last railroadermods.com check.
type SiteNews struct {
	NewMods   []SiteNewMod     `json:"newMods"`
	ModCount  int              `json:"modCount"`
	CheckedAt string           `json:"checkedAt,omitempty"`
}

// SiteNewMod is a new mod as shown to the player; Queued means it installs when the game closes.
type SiteNewMod struct {
	config.SiteMod
	Queued bool `json:"queued"`
}

// SiteModDetail is a railroadermods.com catalog entry enriched with local Switchyard state.
type SiteModDetail struct {
	config.SiteMod
	IsNew            bool   `json:"isNew"`
	Queued           bool   `json:"queued"`
	Installed        bool   `json:"installed"`
	InstalledVersion string `json:"installedVersion,omitempty"`
	ModID            string `json:"modId,omitempty"`
}

var siteClient = &http.Client{Timeout: 20 * time.Second}

// SiteNews returns the new mods not yet dismissed, leaving out ones already
// installed (a mod queued to install when the game closes stays, marked Queued).
func (m *Manager) SiteNews() SiteNews {
	known, fresh, at := m.store.SiteCatalog()
	out := []SiteNewMod{}
	for _, mod := range fresh {
		reg, ok := m.findRegistered(mod)
		if ok && reg.InstalledVersion != "" {
			continue
		}
		out = append(out, SiteNewMod{SiteMod: mod, Queued: ok && m.isQueued(reg.ID)})
	}
	return SiteNews{NewMods: out, ModCount: len(known), CheckedAt: at}
}

// findRegistered finds the Switchyard entry for a site mod, by identifier or repository.
func (m *Manager) findRegistered(mod config.SiteMod) (config.ModSource, bool) {
	for _, reg := range m.store.ListMods() {
		if (mod.Identifier != "" && strings.EqualFold(reg.Identifier, mod.Identifier)) ||
			(mod.Repo != "" && reg.RepoURL != "" && normRepo(reg.RepoURL) == normRepo(mod.Repo)) {
			return reg, true
		}
	}
	return config.ModSource{}, false
}

func (m *Manager) isQueued(id string) bool {
	q, _ := m.store.PendingUpdates()
	for _, x := range q {
		if x == id {
			return true
		}
	}
	return false
}

// QueueNewMod adds a new railroadermods.com mod (by slug) to Switchyard and queues it
// to install when the game closes. queue=false takes it off the queue again.
func (m *Manager) QueueNewMod(ctx context.Context, slug string, queue, relaunch bool) error {
	_, fresh, _ := m.store.SiteCatalog()
	var mod *config.SiteMod
	for i := range fresh {
		if fresh[i].Slug == slug {
			mod = &fresh[i]
		}
	}
	if mod == nil {
		return fmt.Errorf("%q isn't in the new-mods list", slug)
	}
	if strings.TrimSpace(mod.Repo) == "" {
		return fmt.Errorf("%s has no linked Git repository; view it on railroadermods.com to download", mod.Title)
	}
	reg, ok := m.findRegistered(*mod)
	if !ok && queue {
		v, err := m.RegisterMod(ctx, RegisterRequest{RepoURL: mod.Repo})
		if err != nil {
			return err
		}
		reg = v.ModSource
		ok = true
	}
	if !ok {
		return nil
	}
	q, _ := m.store.PendingUpdates()
	var next []string
	for _, id := range q {
		if id != reg.ID {
			next = append(next, id)
		}
	}
	if queue {
		next = append(next, reg.ID)
		m.logEvent("info", reg.ID, fmt.Sprintf("Queued new mod %s from in game; it installs when Railroader closes.", mod.Title))
	}
	err := m.store.SetPendingUpdates(next, relaunch)
	m.notifyChanged("")
	return err
}

// DismissSiteNews clears the new-mods list (the player has seen it).
func (m *Manager) DismissSiteNews() error {
	known, _, at := m.store.SiteCatalog()
	err := m.store.SetSiteCatalog(known, nil, at)
	m.notifyChanged("")
	return err
}

func normRepo(u string) string {
	return strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u)), "/"), ".git")
}

// CheckSite reads the railroadermods.com mod list and records which mods are new
// since the last check. The first check only remembers the list.
func (m *Manager) CheckSite(ctx context.Context) {
	_ = fetchRepoMap(ctx)
	mods, err := fetchSiteCatalog(ctx)
	if err != nil {
		m.logEvent("warn", "", "Couldn't read the railroadermods.com mod list: "+err.Error())
		return
	}
	known, kept, checkedAt := m.store.SiteCatalog()
	seen := make(map[string]bool, len(known))
	for _, slug := range known {
		seen[slug] = true
	}
	now := time.Now().UTC()
	onSite := make(map[string]config.SiteMod, len(mods))
	slugs := make([]string, 0, len(mods))
	var fresh []config.SiteMod // found by this check
	for _, mod := range mods {
		slugs = append(slugs, mod.Slug)
		onSite[mod.Slug] = mod
		if checkedAt != "" && !seen[mod.Slug] {
			mod.FoundAt = now.Format(time.RFC3339)
			fresh = append(fresh, mod)
		}
	}
	// Earlier news stays until dismissed or a week old, refreshed from the site.
	var news []config.SiteMod
	for _, old := range kept {
		cur, ok := onSite[old.Slug]
		found, err := time.Parse(time.RFC3339, old.FoundAt)
		if !ok || err != nil || now.Sub(found) > siteNewsKeep {
			continue
		}
		cur.FoundAt = old.FoundAt
		news = append(news, cur)
	}
	news = append(news, fresh...)
	if err := m.store.SetSiteCatalog(slugs, news, now.Format(time.RFC3339)); err != nil {
		m.logEvent("warn", "", "Couldn't save the railroadermods.com mod list: "+err.Error())
		return
	}
	if len(fresh) == 0 {
		return
	}
	names := make([]string, 0, len(fresh))
	for _, mod := range fresh {
		names = append(names, mod.Title)
	}
	msg := fmt.Sprintf("%d new mod%s on railroadermods.com since the last check: %s.",
		len(fresh), plural(len(fresh)), strings.Join(names, ", "))
	m.logEvent("success", "", msg)
	m.game.mu.Lock()
	notify := m.game.notify
	m.game.mu.Unlock()
	if notify != nil {
		_ = notify("Switchyard: new mods", msg)
	}
	m.notifyChanged("")
}

func fetchSiteCatalog(ctx context.Context) ([]config.SiteMod, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", siteCatalogURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Switchyard-Railroader-ModManager/1.0")
	resp, err := siteClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var raw []struct {
		EntryType   string `json:"entryType"`
		Slug        string `json:"slug"`
		Identifier  string `json:"identifier"`
		Title       string `json:"title"`
		Author      string `json:"author"`
		Category    string `json:"category"`
		Tagline     string `json:"tagline"`
		Repo        string `json:"repo"`
		Version     string `json:"version"`
		ZipURL      string `json:"zipUrl"`
		ExternalURL string `json:"externalUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	zips := map[string]siteZip{}
	bySlug := map[string]config.SiteMod{}
	byID := map[string]config.SiteMod{}
	out := make([]config.SiteMod, 0, len(raw))
	var ext []config.SiteMod
	for _, r := range raw {
		slug := strings.TrimSpace(r.Slug)
		extURL := strings.TrimSpace(r.ExternalURL)
		if strings.EqualFold(strings.TrimSpace(r.EntryType), "external") || (slug == "" && extURL != "") {
			title := strings.TrimSpace(r.Title)
			if title == "" || !isValidExternalPageURL(extURL) {
				continue
			}
			ext = append(ext, config.SiteMod{
				EntryType:   "external",
				Identifier:  strings.TrimSpace(r.Identifier),
				Title:       title,
				Author:      strings.TrimSpace(r.Author),
				Category:    strings.TrimSpace(r.Category),
				URL:         extURL,
				ExternalURL: extURL,
			})
			continue
		}
		if r.Repo != "" && slug != "" {
			zipURL := ""
			if installer.IsSiteURL(r.ZipURL) {
				zipURL = r.ZipURL
			}
			zips[siteRepoKey(r.Repo)] = siteZip{slug: slug, version: normVersion(r.Version), url: zipURL}
		}
		if slug == "" {
			continue
		}
		title := r.Title
		if title == "" {
			title = slug
		}
		sm := config.SiteMod{
			EntryType:  "hosted",
			Slug:       slug,
			Identifier: r.Identifier,
			Title:      title,
			Author:     strings.TrimSpace(r.Author),
			Category:   strings.TrimSpace(r.Category),
			Tagline:    r.Tagline,
			Repo:       r.Repo,
			URL:        siteModPage + slug,
		}
		bySlug[strings.ToLower(slug)] = sm
		if id := strings.ToLower(strings.TrimSpace(r.Identifier)); id != "" {
			byID[id] = sm
		}
		out = append(out, sm)
	}
	siteZips.mu.Lock()
	siteZips.byRepo, siteZips.bySlug, siteZips.byID, siteZips.external, siteZips.at = zips, bySlug, byID, ext, time.Now()
	siteZips.mu.Unlock()
	if len(out) == 0 && len(ext) == 0 {
		// An empty list is more likely a site problem than every mod being removed.
		return nil, fmt.Errorf("the list was empty")
	}
	return out, nil
}

func isValidExternalPageURL(u string) bool {
	parsed, err := url.Parse(strings.TrimSpace(u))
	if err != nil {
		return false
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host != "" && strings.Contains(host, ".") && host != "localhost"
}

// isNonForgeExternalURL returns true for a valid external mod page URL (e.g. Nexus Mods,
// an author's website like railroader.alinanova.dev, itch.io) that is not a Git forge
// repository or railroadermods.com itself.
func isNonForgeExternalURL(u string) bool {
	s := strings.TrimSpace(u)
	if !isValidExternalPageURL(s) {
		return false
	}
	if installer.IsSiteURL(s) {
		return false
	}
	if ref, err := forge.ParseRepoURL(s, forge.ProviderAuto); err == nil &&
		(ref.Provider == forge.ProviderGitHub || ref.Provider == forge.ProviderGitLab || ref.Provider == forge.ProviderGitea) {
		return false
	}
	return true
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// Mods listed on railroadermods.com are downloaded from the site's copy of the release (the one
// it has virus-scanned and reviewed) when the site has the same version; the site counts the
// download, and Switchyard falls back to the forge's own release asset if the site can't serve it.
type siteZip struct {
	slug    string
	version string
	url     string
}

var siteZips struct {
	mu       sync.Mutex
	byRepo   map[string]siteZip
	bySlug   map[string]config.SiteMod
	byID     map[string]config.SiteMod
	external []config.SiteMod
	hinted   map[string]string // slug -> normalized version already hinted this session
	at       time.Time
}

// RepoMapEntry is a curated railroadermods.com/repo-map.json record mapping
// third-party/Nexus mod identifiers to known Git repos (or noRepo: true) and
// passive Nexus links. Switchyard never contacts NexusMods directly.
type RepoMapEntry struct {
	Identifier      string   `json:"identifier"`
	Folders         []string `json:"folders,omitempty"`
	Name            string   `json:"name,omitempty"`
	Author          string   `json:"author,omitempty"`
	Repo            string   `json:"repo,omitempty"`
	AssetFilter     string   `json:"assetFilter,omitempty"`
	NoRepo          bool     `json:"noRepo,omitempty"`
	NexusURL        string   `json:"nexusUrl,omitempty"`
	LatestVersion   string   `json:"latestVersion,omitempty"`
	LatestVersionAt string   `json:"latestVersionAt,omitempty"`
	Note            string   `json:"note,omitempty"`
}

var siteRepoMap struct {
	mu       sync.Mutex
	byID     map[string]RepoMapEntry
	byFolder map[string]RepoMapEntry
	at       time.Time
}

func fetchRepoMap(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", siteRepoMapURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Switchyard-Railroader-ModManager/1.0")
	resp, err := siteClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var raw []RepoMapEntry
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return err
	}
	byID := make(map[string]RepoMapEntry, len(raw))
	byFolder := make(map[string]RepoMapEntry, len(raw))
	for _, e := range raw {
		e.Identifier = strings.TrimSpace(e.Identifier)
		e.Repo = strings.TrimSpace(e.Repo)
		e.AssetFilter = strings.TrimSpace(e.AssetFilter)
		e.NexusURL = strings.TrimSpace(e.NexusURL)
		e.LatestVersion = strings.TrimSpace(e.LatestVersion)
		if e.NexusURL != "" && !isNexusPageURL(e.NexusURL) {
			e.NexusURL = ""
		}
		if e.Identifier != "" {
			byID[strings.ToLower(e.Identifier)] = e
		}
		for _, f := range e.Folders {
			if fl := strings.ToLower(strings.TrimSpace(f)); fl != "" {
				byFolder[fl] = e
			}
		}
	}
	siteRepoMap.mu.Lock()
	siteRepoMap.byID = byID
	siteRepoMap.byFolder = byFolder
	siteRepoMap.at = time.Now()
	siteRepoMap.mu.Unlock()
	return nil
}

func repoMapMatch(identifier, folderName string) (RepoMapEntry, bool) {
	siteRepoMap.mu.Lock()
	defer siteRepoMap.mu.Unlock()
	if id := strings.ToLower(strings.TrimSpace(identifier)); id != "" && siteRepoMap.byID != nil {
		if e, ok := siteRepoMap.byID[id]; ok {
			return e, true
		}
	}
	if fl := strings.ToLower(strings.TrimSpace(folderName)); fl != "" && siteRepoMap.byFolder != nil {
		if e, ok := siteRepoMap.byFolder[fl]; ok && compatibleModAuthors(identifier, e.Identifier) {
			return e, true
		}
	}
	return RepoMapEntry{}, false
}

// RepoMapSuggestionRequest is sent to railroadermods.com to suggest a community link
// (Nexus Mods number and/or Git repository) for moderator review.
type RepoMapSuggestionRequest struct {
	Identifier      string `json:"identifier"`
	FolderName      string `json:"folderName,omitempty"`
	ModName         string `json:"modName,omitempty"`
	Author          string `json:"author,omitempty"`
	RepoURL         string `json:"repoUrl,omitempty"`
	AssetFilter     string `json:"assetFilter,omitempty"`
	NoRepo          bool   `json:"noRepo,omitempty"`
	NexusInput      string `json:"nexusInput,omitempty"`
	ObservedVersion string `json:"observedVersion,omitempty"`
	Note            string `json:"note,omitempty"`
}

// reportRepoMapVersionSighting notifies railroadermods.com that an opt-in user
// installed a newer version of an already-indexed manual/Nexus mod from their Watch Folder.
// Best-effort; never contacts NexusMods.
func reportRepoMapVersionSighting(ctx context.Context, ident string, nexusModID int, version string) {
	ident = strings.TrimSpace(ident)
	version = strings.TrimSpace(version)
	if ident == "" || version == "" {
		return
	}
	payload := struct {
		Identifier string `json:"identifier"`
		NexusModID int    `json:"nexusModId,omitempty"`
		Version    string `json:"version"`
	}{
		Identifier: ident,
		NexusModID: nexusModID,
		Version:    version,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, siteVersionSightingURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Switchyard-Railroader-ModManager/1.0")
	resp, err := siteClient.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
}

// SubmitRepoMapSuggestion forwards a user's link suggestion to railroadermods.com
// for moderator review. Never contacts NexusMods.
func (m *Manager) SubmitRepoMapSuggestion(ctx context.Context, req RepoMapSuggestionRequest) (string, error) {
	req.Identifier = strings.TrimSpace(req.Identifier)
	req.RepoURL = strings.TrimSpace(req.RepoURL)
	req.NexusInput = strings.TrimSpace(req.NexusInput)
	req.Note = strings.TrimSpace(req.Note)
	if req.Identifier == "" {
		return "", fmt.Errorf("mod identifier is required")
	}
	if req.RepoURL == "" && req.NexusInput == "" && !req.NoRepo {
		return "", fmt.Errorf("enter a Nexus Mods number, a Git repo URL, or check No public Git repo")
	}
	body, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, siteSuggestURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("User-Agent", "Switchyard-Railroader-ModManager/1.0")
	resp, err := siteClient.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("could not reach railroadermods.com: %w", err)
	}
	defer resp.Body.Close()

	var parsed struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&parsed)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if parsed.Error != "" {
			return "", errors.New(parsed.Error)
		}
		return "", fmt.Errorf("railroadermods.com returned HTTP %d", resp.StatusCode)
	}
	msg := parsed.Message
	if msg == "" {
		msg = "Submitted to railroadermods.com for moderator review. Thank you!"
	}
	name := req.ModName
	if name == "" {
		name = req.Identifier
	}
	m.logEvent("info", "", fmt.Sprintf("Suggested link for %s on railroadermods.com.", name))
	return msg, nil
}

// isNexusPageURL validates that u is a clean https://(www.)nexusmods.com/... page link.
// Switchyard never sends requests to NexusMods; this URL is only rendered as a passive
// external hyperlink for the user to open in their browser.
func isNexusPageURL(u string) bool {
	parsed, err := url.Parse(strings.TrimSpace(u))
	if err != nil {
		return false
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "nexusmods.com" || host == "www.nexusmods.com"
}

// StartSiteCatalogWarmup fetches the railroadermods.com catalog and repo-map index
// in the background on startup so mods get their site links, suggestions, and Nexus
// links even if Check All on startup is turned off.
func (m *Manager) StartSiteCatalogWarmup(ctx context.Context) {
	go func() {
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		changed := false

		siteZips.mu.Lock()
		catReady := siteZips.bySlug != nil && time.Since(siteZips.at) <= 10*time.Minute
		siteZips.mu.Unlock()
		if !catReady {
			if _, err := fetchSiteCatalog(reqCtx); err == nil {
				changed = true
			}
		}

		siteRepoMap.mu.Lock()
		mapReady := siteRepoMap.byID != nil && time.Since(siteRepoMap.at) <= 10*time.Minute
		siteRepoMap.mu.Unlock()
		if !mapReady {
			if err := fetchRepoMap(reqCtx); err == nil {
				changed = true
			}
		}

		if changed {
			m.notifyChanged("")
		}
	}()
}

// EnsureSiteCatalog populates the railroadermods.com catalog and repo-map caches if
// they haven't been loaded yet or are stale, using a short timeout so callers remain
// responsive offline.
func (m *Manager) EnsureSiteCatalog(ctx context.Context) {
	siteZips.mu.Lock()
	catFresh := siteZips.bySlug != nil && time.Since(siteZips.at) <= 10*time.Minute
	siteZips.mu.Unlock()

	siteRepoMap.mu.Lock()
	mapFresh := siteRepoMap.byID != nil && time.Since(siteRepoMap.at) <= 10*time.Minute
	siteRepoMap.mu.Unlock()

	if catFresh && mapFresh {
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !catFresh {
		_, _ = fetchSiteCatalog(reqCtx)
	}
	if !mapFresh {
		_ = fetchRepoMap(reqCtx)
	}
}

func modAuthorPrefix(identifier string) string {
	id := strings.ToLower(strings.TrimSpace(identifier))
	if i := strings.IndexByte(id, '/'); i > 0 {
		return id[:i]
	}
	if i := strings.IndexByte(id, '.'); i > 0 {
		return id[:i]
	}
	return ""
}

func compatibleModAuthors(idA, idB string) bool {
	a, b := modAuthorPrefix(idA), modAuthorPrefix(idB)
	return a == "" || b == "" || a == b
}

// externalDirectoryMatch finds a cached external directory-link entry by exact identifier.
func externalDirectoryMatch(identifier string) (config.SiteMod, bool) {
	id := strings.ToLower(strings.TrimSpace(identifier))
	if id == "" {
		return config.SiteMod{}, false
	}
	siteZips.mu.Lock()
	defer siteZips.mu.Unlock()
	for _, ext := range siteZips.external {
		if strings.EqualFold(strings.TrimSpace(ext.Identifier), id) && ext.ExternalURL != "" {
			return ext, true
		}
	}
	return config.SiteMod{}, false
}

// siteMatchMod looks up a mod in the cached railroadermods.com catalog by exact
// identifier first, then by slug/folder name or exact title (guarding against
// author mismatches when both identifiers carry an author prefix).
func siteMatchMod(identifier, folderName, name string) (config.SiteMod, bool) {
	siteZips.mu.Lock()
	defer siteZips.mu.Unlock()
	if len(siteZips.bySlug) == 0 && len(siteZips.byID) == 0 {
		return config.SiteMod{}, false
	}
	if id := strings.ToLower(strings.TrimSpace(identifier)); id != "" && siteZips.byID != nil {
		if sm, ok := siteZips.byID[id]; ok && sm.Slug != "" {
			if sm.URL == "" {
				sm.URL = siteModPage + sm.Slug
			}
			return sm, true
		}
	}
	if folder := strings.ToLower(strings.TrimSpace(folderName)); folder != "" && siteZips.bySlug != nil {
		if sm, ok := siteZips.bySlug[folder]; ok && sm.Slug != "" && compatibleModAuthors(identifier, sm.Identifier) {
			if sm.URL == "" {
				sm.URL = siteModPage + sm.Slug
			}
			return sm, true
		}
	}
	if want := strings.TrimSpace(name); want != "" && siteZips.bySlug != nil {
		for _, sm := range siteZips.bySlug {
			if strings.EqualFold(strings.TrimSpace(sm.Title), want) && compatibleModAuthors(identifier, sm.Identifier) {
				if sm.URL == "" {
					sm.URL = siteModPage + sm.Slug
				}
				return sm, true
			}
		}
	}
	return config.SiteMod{}, false
}

// sitePageFor returns the railroadermods.com slug and mod page URL for a mod if it
// is present in the cached site catalog (matched by normalized repo URL or mod identifier).
func sitePageFor(repoURL, identifier string) (string, string) {
	siteZips.mu.Lock()
	defer siteZips.mu.Unlock()
	if repoURL != "" && siteZips.byRepo != nil {
		if z, ok := siteZips.byRepo[siteRepoKey(repoURL)]; ok && z.slug != "" {
			if sm, ok := siteZips.bySlug[strings.ToLower(z.slug)]; ok && sm.URL != "" {
				return sm.Slug, sm.URL
			}
			return z.slug, siteModPage + z.slug
		}
	}
	if id := strings.ToLower(strings.TrimSpace(identifier)); id != "" && siteZips.byID != nil {
		if sm, ok := siteZips.byID[id]; ok && sm.Slug != "" {
			u := sm.URL
			if u == "" {
				u = siteModPage + sm.Slug
			}
			return sm.Slug, u
		}
	}
	return "", ""
}

// LookupSiteMod finds a railroadermods.com mod by slug from stored new mods or the
// cached site catalog, refreshing the catalog if needed.
func (m *Manager) LookupSiteMod(ctx context.Context, slug string) SiteModDetail {
	slug = strings.TrimSpace(slug)
	_, fresh, _ := m.store.SiteCatalog()
	var mod *config.SiteMod
	isNew := false
	for i := range fresh {
		if strings.EqualFold(fresh[i].Slug, slug) {
			cp := fresh[i]
			mod = &cp
			isNew = true
			break
		}
	}
	if mod == nil {
		siteZips.mu.Lock()
		stale := siteZips.bySlug == nil || time.Since(siteZips.at) > 10*time.Minute
		siteZips.mu.Unlock()
		if stale {
			_, _ = fetchSiteCatalog(ctx)
		}
		siteZips.mu.Lock()
		if sm, ok := siteZips.bySlug[strings.ToLower(slug)]; ok {
			cp := sm
			mod = &cp
		}
		siteZips.mu.Unlock()
	}
	if mod == nil {
		mod = &config.SiteMod{
			Slug:  slug,
			Title: slug,
			URL:   siteModPage + slug,
		}
	} else if mod.URL == "" {
		mod.URL = siteModPage + mod.Slug
	}
	detail := SiteModDetail{
		SiteMod: *mod,
		IsNew:   isNew,
	}
	if reg, ok := m.findRegistered(*mod); ok {
		detail.ModID = reg.ID
		detail.Queued = m.isQueued(reg.ID)
		if reg.InstalledVersion != "" {
			detail.Installed = true
			detail.InstalledVersion = reg.InstalledVersion
		}
	}
	return detail
}

// siteCatalogSnapshot returns the cached railroadermods.com catalog (both hosted mods
// and external directory-link mods, refreshing if stale), sorted alphabetically by title.
func siteCatalogSnapshot(ctx context.Context) []config.SiteMod {
	siteZips.mu.Lock()
	stale := (siteZips.bySlug == nil && len(siteZips.external) == 0) || time.Since(siteZips.at) > 10*time.Minute
	siteZips.mu.Unlock()
	if stale {
		_, _ = fetchSiteCatalog(ctx)
	}
	siteZips.mu.Lock()
	out := make([]config.SiteMod, 0, len(siteZips.bySlug)+len(siteZips.external))
	for _, sm := range siteZips.bySlug {
		out = append(out, sm)
	}
	out = append(out, siteZips.external...)
	siteZips.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title)
	})
	return out
}

// siteExternalSnapshot returns only the cached external directory-link entries, sorted by title.
func siteExternalSnapshot(ctx context.Context) []config.SiteMod {
	siteZips.mu.Lock()
	stale := (siteZips.bySlug == nil && len(siteZips.external) == 0) || time.Since(siteZips.at) > 10*time.Minute
	siteZips.mu.Unlock()
	if stale {
		_, _ = fetchSiteCatalog(ctx)
	}
	siteZips.mu.Lock()
	out := append([]config.SiteMod(nil), siteZips.external...)
	siteZips.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title)
	})
	return out
}

func siteModToSearchResult(sm config.SiteMod) (forge.SearchResult, bool) {
	if strings.EqualFold(sm.EntryType, "external") {
		extURL := strings.TrimSpace(sm.ExternalURL)
		if extURL == "" {
			extURL = strings.TrimSpace(sm.URL)
		}
		if strings.TrimSpace(sm.Title) == "" || !isValidExternalPageURL(extURL) {
			return forge.SearchResult{}, false
		}
		return forge.SearchResult{
			FullName:     strings.TrimSpace(sm.Title),
			Owner:        strings.TrimSpace(sm.Author),
			Name:         strings.TrimSpace(sm.Title),
			HTMLURL:      extURL,
			Category:     strings.TrimSpace(sm.Category),
			Identifier:   strings.TrimSpace(sm.Identifier),
			ExternalOnly: true,
			Topics:       []string{"railroadermods.com"},
		}, true
	}
	if strings.TrimSpace(sm.Repo) == "" {
		return forge.SearchResult{}, false
	}
	ref, err := forge.ParseRepoURL(sm.Repo, "")
	if err != nil || ref.CanonicalURL == "" {
		return forge.SearchResult{}, false
	}
	desc := strings.TrimSpace(sm.Tagline)
	if sm.Title != "" && compactSearchText(sm.Title) != compactSearchText(ref.Repo) {
		if desc != "" {
			desc = sm.Title + " — " + desc
		} else {
			desc = sm.Title
		}
	}
	name := sm.Title
	if strings.TrimSpace(name) == "" {
		name = ref.Repo
	}
	return forge.SearchResult{
		FullName:    ref.Owner + "/" + ref.Repo,
		Owner:       ref.Owner,
		Name:        name,
		HTMLURL:     ref.CanonicalURL,
		Description: desc,
		Category:    strings.TrimSpace(sm.Category),
		Identifier:  strings.TrimSpace(sm.Identifier),
		Topics:      []string{"railroadermods.com"},
	}, true
}

func compactSearchText(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func matchesSiteQuery(sm config.SiteMod, query string) bool {
	q := strings.TrimSpace(query)
	if q == "" {
		return true
	}
	hay := strings.ToLower(sm.Title + " " + sm.Author + " " + sm.Category + " " + sm.Slug + " " + sm.Identifier + " " + sm.Tagline + " " + sm.Repo + " " + sm.ExternalURL)
	compactHay := compactSearchText(sm.Title + " " + sm.Author + " " + sm.Category + " " + sm.Slug + " " + sm.Identifier + " " + sm.Repo)

	// Match either full compact query (e.g. "quicktab" <-> "Quick Tab") or every space-separated term.
	if cq := compactSearchText(q); cq != "" && strings.Contains(compactHay, cq) {
		return true
	}
	terms := strings.Fields(strings.ToLower(q))
	if len(terms) == 0 {
		return true
	}
	for _, term := range terms {
		if strings.Contains(hay, term) {
			continue
		}
		if ct := compactSearchText(term); ct != "" && strings.Contains(compactHay, ct) {
			continue
		}
		return false
	}
	return true
}

// SearchSiteCatalog returns railroadermods.com catalog mods (hosted and external directory links)
// matching query as Discover SearchResults.
func SearchSiteCatalog(ctx context.Context, query string) []forge.SearchResult {
	all := siteCatalogSnapshot(ctx)
	var items []forge.SearchResult
	for _, sm := range all {
		if !matchesSiteQuery(sm, query) {
			continue
		}
		if sr, ok := siteModToSearchResult(sm); ok {
			items = append(items, sr)
		}
	}
	return items
}

// SearchExternalCatalog returns only external directory-link mods matching query as Discover SearchResults.
func SearchExternalCatalog(ctx context.Context, query string) []forge.SearchResult {
	all := siteExternalSnapshot(ctx)
	var items []forge.SearchResult
	for _, sm := range all {
		if !matchesSiteQuery(sm, query) {
			continue
		}
		if sr, ok := siteModToSearchResult(sm); ok {
			items = append(items, sr)
		}
	}
	return items
}

func siteRepoKey(u string) string {
	u = strings.TrimSpace(u)
	if ref, err := forge.ParseRepoURL(u, ""); err == nil && ref.CanonicalURL != "" {
		u = ref.CanonicalURL
	}
	u = strings.ToLower(strings.TrimSpace(u))
	u = strings.TrimSuffix(strings.TrimSuffix(u, "/"), ".git")
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	return strings.TrimPrefix(u, "www.")
}

func normVersion(v string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(v)), "v")
}

// siteZipFor returns the site's download link for this repo at this version, or "".
func siteZipFor(ctx context.Context, repoURL, version string) string {
	if repoURL == "" || version == "" {
		return ""
	}
	key := siteRepoKey(repoURL)
	want := normVersion(version)

	siteZips.mu.Lock()
	stale := siteZips.byRepo == nil || time.Since(siteZips.at) > 10*time.Minute
	// If this repo is known to railroadermods.com, its cached version is behind what we're
	// about to install, and we haven't refreshed in the last 15s, refresh once now so a
	// freshly-synced release (e.g. triggered by /release-hint) is picked up from the site.
	if !stale {
		if z, ok := siteZips.byRepo[key]; ok && z.version != want && time.Since(siteZips.at) > 15*time.Second {
			stale = true
		}
	}
	siteZips.mu.Unlock()
	if stale && ctx != nil {
		_, _ = fetchSiteCatalog(ctx)
	}
	siteZips.mu.Lock()
	defer siteZips.mu.Unlock()
	z, ok := siteZips.byRepo[key]
	if !ok || z.url == "" || z.version != want {
		return ""
	}
	return z.url
}

// selectSiteReleaseHint decides whether a freshly checked repo release is newer
// than what railroadermods.com currently lists and has not already been hinted
// in this session. Returns the site slug to ping, or "".
func selectSiteReleaseHint(repoURL, channel, version string, isPrerelease bool) string {
	if repoURL == "" || version == "" || isPrerelease {
		return ""
	}
	if channel != "" && channel != "release" {
		return ""
	}
	siteZips.mu.Lock()
	defer siteZips.mu.Unlock()
	if siteZips.byRepo == nil || time.Since(siteZips.at) > 15*time.Minute {
		return ""
	}
	z, ok := siteZips.byRepo[siteRepoKey(repoURL)]
	if !ok || z.slug == "" {
		return ""
	}
	if z.version != "" && modinfo.CompareVersions(version, z.version) <= 0 {
		return ""
	}
	nv := normVersion(version)
	if siteZips.hinted == nil {
		siteZips.hinted = make(map[string]string)
	}
	if siteZips.hinted[z.slug] == nv {
		return ""
	}
	siteZips.hinted[z.slug] = nv
	return z.slug
}

// hintSiteRelease pings railroadermods.com in the background when Switchyard
// spots a newer stable release on a repository the site already lists.
func hintSiteRelease(repoURL, channel, version string, isPrerelease bool) {
	slug := selectSiteReleaseHint(repoURL, channel, version, isPrerelease)
	if slug == "" {
		return
	}
	go sendSiteReleaseHint(slug)
}

func sendSiteReleaseHint(slug string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	endpoint := siteHintURL + url.PathEscape(slug) + "/release-hint"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", "Switchyard-Railroader-ModManager/1.0")
	resp, err := siteClient.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
}

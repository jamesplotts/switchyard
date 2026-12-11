package manager

// New mods on railroadermods.com: every update check also reads the site's mod
// list and compares it with the one seen at the previous check. Mods that weren't
// there before are reported (log, desktop notification, web page and in game).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"switchyard/internal/config"
)

const (
	siteCatalogURL = "https://railroadermods.com/mods.json"
	siteModPage    = "https://railroadermods.com/mod/"
)

// SiteNews is the result of the last railroadermods.com check.
type SiteNews struct {
	NewMods   []config.SiteMod `json:"newMods"`
	ModCount  int              `json:"modCount"`
	CheckedAt string           `json:"checkedAt,omitempty"`
}

var siteClient = &http.Client{Timeout: 20 * time.Second}

// SiteNews returns what the last railroadermods.com check found.
func (m *Manager) SiteNews() SiteNews {
	known, fresh, at := m.store.SiteCatalog()
	if fresh == nil {
		fresh = []config.SiteMod{}
	}
	return SiteNews{NewMods: fresh, ModCount: len(known), CheckedAt: at}
}

// CheckSite reads the railroadermods.com mod list and records which mods are new
// since the last check. The first check only remembers the list.
func (m *Manager) CheckSite(ctx context.Context) {
	mods, err := fetchSiteCatalog(ctx)
	if err != nil {
		m.logEvent("warn", "", "Couldn't read the railroadermods.com mod list: "+err.Error())
		return
	}
	known, _, checkedAt := m.store.SiteCatalog()
	seen := make(map[string]bool, len(known))
	for _, slug := range known {
		seen[slug] = true
	}
	slugs := make([]string, 0, len(mods))
	var fresh []config.SiteMod
	for _, mod := range mods {
		slugs = append(slugs, mod.Slug)
		if checkedAt != "" && !seen[mod.Slug] {
			fresh = append(fresh, mod)
		}
	}
	if err := m.store.SetSiteCatalog(slugs, fresh, time.Now().UTC().Format(time.RFC3339)); err != nil {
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
		Slug       string `json:"slug"`
		Identifier string `json:"identifier"`
		Title      string `json:"title"`
		Tagline    string `json:"tagline"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	out := make([]config.SiteMod, 0, len(raw))
	for _, r := range raw {
		if strings.TrimSpace(r.Slug) == "" {
			continue
		}
		title := r.Title
		if title == "" {
			title = r.Slug
		}
		out = append(out, config.SiteMod{
			Slug: r.Slug, Identifier: r.Identifier, Title: title, Tagline: r.Tagline,
			URL: siteModPage + r.Slug,
		})
	}
	if len(out) == 0 {
		// An empty list is more likely a site problem than every mod being removed.
		return nil, fmt.Errorf("the list was empty")
	}
	return out, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

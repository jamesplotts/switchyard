package manager

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"switchyard/internal/config"
	"switchyard/internal/installer"
	"switchyard/internal/modinfo"
)

func TestSiteZipMatching(t *testing.T) {
	if siteRepoKey("https://github.com/JamesPlotts/Cruisin.git/") != siteRepoKey("http://www.github.com/jamesplotts/cruisin") {
		t.Fatal("repo URLs should match regardless of case, scheme, www, .git and trailing slash")
	}
	if siteRepoKey("jamesplotts/cruisin") != siteRepoKey("https://github.com/jamesplotts/cruisin") {
		t.Fatal("shorthand owner/repo should match canonical GitHub URL")
	}
	if siteRepoKey("git@github.com:jamesplotts/cruisin.git") != siteRepoKey("https://github.com/jamesplotts/cruisin") {
		t.Fatal("SSH git URL should match canonical GitHub URL")
	}
	if siteRepoKey("https://github.com/jamesplotts/cruisin/releases/tag/v0.2.8") != siteRepoKey("https://github.com/jamesplotts/cruisin") {
		t.Fatal("release URL should match canonical GitHub URL")
	}
	if normVersion("v0.2.8") != normVersion("0.2.8") {
		t.Fatal("v prefix should not matter")
	}
	if !installer.IsSiteURL("https://railroadermods.com/api/v1/download/12") || installer.IsSiteURL("https://github.com/x/y/releases/download/v1/a.zip") {
		t.Fatal("IsSiteURL")
	}
	siteZips.mu.Lock()
	siteZips.byRepo = map[string]siteZip{siteRepoKey("https://github.com/jamesplotts/cruisin"): {slug: "cruisin", version: "0.2.8", url: "https://railroadermods.com/api/v1/download/330"}}
	siteZips.at = time.Now()
	siteZips.mu.Unlock()
	if got := siteZipFor(nil, "https://github.com/jamesplotts/cruisin", "v0.2.8"); got == "" {
		t.Fatal("same version should use the site copy")
	}
	if got := siteZipFor(nil, "https://github.com/jamesplotts/cruisin", "v0.2.9"); got != "" {
		t.Fatal("a different version must not use the site copy")
	}
}

func TestSiteZipRefreshesWhenCachedVersionBehind(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"slug":"cruisin","title":"Cruisin","repo":"https://github.com/jamesplotts/cruisin","version":"v0.2.9","zipUrl":"https://railroadermods.com/api/v1/download/400"}]`))
	}))
	defer srv.Close()

	prev := siteCatalogURL
	siteCatalogURL = srv.URL
	defer func() { siteCatalogURL = prev }()

	// Seed stale cache with old version from 30 seconds ago (well under 10m TTL, > 15s cooldown).
	siteZips.mu.Lock()
	siteZips.byRepo = map[string]siteZip{
		siteRepoKey("https://github.com/jamesplotts/cruisin"): {slug: "cruisin", version: "0.2.8", url: "https://railroadermods.com/api/v1/download/330"},
	}
	siteZips.at = time.Now().Add(-30 * time.Second)
	siteZips.mu.Unlock()

	got := siteZipFor(context.Background(), "jamesplotts/cruisin", "v0.2.9")
	if got != "https://railroadermods.com/api/v1/download/400" {
		t.Fatalf("expected refreshed site download URL, got %q (hits=%d)", got, hits)
	}
	if hits != 1 {
		t.Fatalf("expected exactly 1 catalog refresh, got %d", hits)
	}
}

func TestSiteReleaseHintSelectionAndSend(t *testing.T) {
	const repo = "https://github.com/jamesplotts/hotbar"
	siteZips.mu.Lock()
	siteZips.byRepo = map[string]siteZip{
		siteRepoKey(repo): {slug: "hotbar", version: "0.1.3", url: "https://railroadermods.com/api/v1/download/100"},
	}
	siteZips.hinted = nil
	siteZips.at = time.Now()
	siteZips.mu.Unlock()

	// Same or older version must not hint.
	if got := selectSiteReleaseHint(repo, "release", "v0.1.3", false); got != "" {
		t.Fatalf("same version hinted %q", got)
	}
	if got := selectSiteReleaseHint(repo, "release", "0.1.2", false); got != "" {
		t.Fatalf("older version hinted %q", got)
	}
	// Prereleases, branch channels, and unlisted repos must not hint.
	if got := selectSiteReleaseHint(repo, "release", "v0.1.4", true); got != "" {
		t.Fatalf("prerelease hinted %q", got)
	}
	if got := selectSiteReleaseHint(repo, "branch", "v0.1.4", false); got != "" {
		t.Fatalf("branch channel hinted %q", got)
	}
	if got := selectSiteReleaseHint("https://github.com/someone/unlisted", "release", "v1.0.0", false); got != "" {
		t.Fatalf("unlisted repo hinted %q", got)
	}
	// Strictly newer stable release should hint once, then deduplicate for that version.
	if got := selectSiteReleaseHint(repo, "release", "v0.1.4", false); got != "hotbar" {
		t.Fatalf("newer release: got %q, want hotbar", got)
	}
	if got := selectSiteReleaseHint(repo, "release", "0.1.4", false); got != "" {
		t.Fatalf("duplicate hint for same version: got %q, want empty", got)
	}
	// A subsequent newer release should hint again.
	if got := selectSiteReleaseHint(repo, "", "v0.1.5", false); got != "hotbar" {
		t.Fatalf("next newer release: got %q, want hotbar", got)
	}

	// Verify HTTP POST shape of sendSiteReleaseHint.
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	prev := siteHintURL
	siteHintURL = srv.URL + "/api/v1/mods/"
	defer func() { siteHintURL = prev }()

	sendSiteReleaseHint("hotbar")
	if gotMethod != http.MethodPost || gotPath != "/api/v1/mods/hotbar/release-hint" {
		t.Fatalf("unexpected hint request: %s %s", gotMethod, gotPath)
	}
}

func TestSitePageForLookup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"slug":"cruisin","identifier":"JamesPlotts.Cruisin","title":"Cruisin","repo":"https://github.com/jamesplotts/cruisin","version":"0.2.9"},
			{"slug":"local-only","identifier":"Someone.LocalPack","title":"Local Pack","repo":"","version":"1.0.0"}
		]`))
	}))
	defer srv.Close()

	prev := siteCatalogURL
	siteCatalogURL = srv.URL
	defer func() { siteCatalogURL = prev }()

	if _, err := fetchSiteCatalog(context.Background()); err != nil {
		t.Fatalf("fetchSiteCatalog failed: %v", err)
	}

	// Match by repo URL (including shorthand/case variations).
	slug, pageURL := sitePageFor("JamesPlotts/Cruisin", "")
	if slug != "cruisin" || pageURL != "https://railroadermods.com/mod/cruisin" {
		t.Fatalf("by repo: got (%q, %q)", slug, pageURL)
	}

	// Match by mod identifier when no repo URL is linked (e.g. local mod from site zip).
	slug, pageURL = sitePageFor("", "someone.localpack")
	if slug != "local-only" || pageURL != "https://railroadermods.com/mod/local-only" {
		t.Fatalf("by identifier: got (%q, %q)", slug, pageURL)
	}

	// Unlisted mod returns empty.
	slug, pageURL = sitePageFor("https://github.com/other/unlisted", "Other.Unlisted")
	if slug != "" || pageURL != "" {
		t.Fatalf("unlisted mod should return empty, got (%q, %q)", slug, pageURL)
	}

	// siteMatchMod matches by identifier, folder/slug, or exact title, and guards against author mismatches.
	if sm, ok := siteMatchMod("jamesplotts/cruisin", "Cruisin", "Cruisin"); !ok || sm.Slug != "cruisin" {
		t.Fatalf("siteMatchMod by folder/title failed: ok=%v sm=%+v", ok, sm)
	}
	if sm, ok := siteMatchMod("", "Cruisin", ""); !ok || sm.Slug != "cruisin" {
		t.Fatalf("siteMatchMod by folder slug failed: ok=%v sm=%+v", ok, sm)
	}
	if sm, ok := siteMatchMod("differentauthor/cruisin", "Cruisin", "Cruisin"); ok {
		t.Fatalf("siteMatchMod should reject conflicting author prefix, got %+v", sm)
	}
}

func TestRepoMapLookupAndNexusValidation(t *testing.T) {
	if !isNexusPageURL("https://www.nexusmods.com/railroader/mods/1967") {
		t.Fatal("valid nexus URL rejected")
	}
	if isNexusPageURL("https://evil.example.com/nexusmods.com/railroader/mods/1") || isNexusPageURL("javascript:alert(1)") {
		t.Fatal("non-nexus URL should be rejected")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"identifier":"chilly/east-whitter-sawmill","folders":["EastSawmill"],"noRepo":true,"nexusUrl":"https://www.nexusmods.com/railroader/mods/1967"},
			{"identifier":"qbanrambo/goto","repo":"https://github.com/paladin2005/qbanrambo-railroader-mods","assetFilter":"*goto*.zip","nexusUrl":"https://www.nexusmods.com/railroader/mods/1887"}
		]`))
	}))
	defer srv.Close()

	prev := siteRepoMapURL
	siteRepoMapURL = srv.URL
	defer func() { siteRepoMapURL = prev }()

	if err := fetchRepoMap(context.Background()); err != nil {
		t.Fatalf("fetchRepoMap failed: %v", err)
	}

	e, ok := repoMapMatch("chilly/east-whitter-sawmill", "")
	if !ok || !e.NoRepo || e.NexusURL != "https://www.nexusmods.com/railroader/mods/1967" {
		t.Fatalf("unexpected entry for noRepo mod: ok=%v %+v", ok, e)
	}
	// Folder fallback works when identifier isn't supplied.
	if e2, ok := repoMapMatch("", "eastsawmill"); !ok || !e2.NoRepo {
		t.Fatalf("folder fallback failed: ok=%v %+v", ok, e2)
	}
	// Repo + assetFilter match.
	e3, ok := repoMapMatch("qbanrambo/goto", "")
	if !ok || e3.Repo == "" || e3.AssetFilter != "*goto*.zip" {
		t.Fatalf("unexpected entry for repo mod: ok=%v %+v", ok, e3)
	}
}

func TestEnrichDepActionsWithCatalogAndRepoMap(t *testing.T) {
	siteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"slug":"cruisin","identifier":"jamesplotts/cruisin","title":"Cruisin'","repo":"https://github.com/jamesplotts/cruisin","version":"0.2.9"}]`))
	}))
	defer siteSrv.Close()
	mapSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"identifier":"scold/scold","name":"SCOLD LOAD ID","noRepo":true,"nexusUrl":"https://www.nexusmods.com/railroader/mods/434"},
			{"identifier":"qbanrambo/goto","name":"QbanRambo's Goto","repo":"https://github.com/paladin2005/qbanrambo-railroader-mods","assetFilter":"*goto*.zip","nexusUrl":"https://www.nexusmods.com/railroader/mods/1887"}
		]`))
	}))
	defer mapSrv.Close()

	prevCat, prevMap := siteCatalogURL, siteRepoMapURL
	siteCatalogURL, siteRepoMapURL = siteSrv.URL, mapSrv.URL
	defer func() { siteCatalogURL, siteRepoMapURL = prevCat, prevMap }()

	if _, err := fetchSiteCatalog(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := fetchRepoMap(context.Background()); err != nil {
		t.Fatal(err)
	}

	deps := []modinfo.DepStatus{
		{Raw: "jamesplotts/cruisin", Identifier: "jamesplotts/cruisin"},
		{Raw: "qbanrambo/goto >=1.9.0", Identifier: "qbanrambo/goto"},
		{Raw: "scold/scold >=1.1.1", Identifier: "scold/scold"},
		{Raw: "unknown/mod", Identifier: "unknown/mod"},
	}
	got := enrichDepActions(deps, map[string]config.ModSource{})

	if got[0].Action != "install_repo" || got[0].TargetRepoURL != "https://github.com/jamesplotts/cruisin" || got[0].TargetName != "Cruisin'" {
		t.Fatalf("site catalog dep mismatch: %+v", got[0])
	}
	if got[1].Action != "install_repo" || got[1].TargetAssetFilter != "*goto*.zip" || got[1].TargetNexusURL == "" {
		t.Fatalf("repo-map git dep mismatch: %+v", got[1])
	}
	if got[2].Action != "nexus" || got[2].TargetNexusURL != "https://www.nexusmods.com/railroader/mods/434" || got[2].TargetName != "SCOLD LOAD ID" {
		t.Fatalf("repo-map nexus-only dep mismatch: %+v", got[2])
	}
	if got[3].Action != "search" {
		t.Fatalf("unknown dep should fall back to search, got %+v", got[3])
	}
}

func TestSubmitRepoMapSuggestion(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST, got %s", r.Method)
		}
		var req RepoMapSuggestionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode failed: %v", err)
		}
		gotBody = req.Identifier + "|" + req.NexusInput
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true,"message":"Queued for review!"}`))
	}))
	defer srv.Close()

	prev := siteSuggestURL
	siteSuggestURL = srv.URL
	defer func() { siteSuggestURL = prev }()

	tmp := t.TempDir()
	store, err := config.OpenStore(tmp, "")
	if err != nil {
		t.Fatal(err)
	}
	mgr := New(store)

	if _, err := mgr.SubmitRepoMapSuggestion(context.Background(), RepoMapSuggestionRequest{Identifier: "a/b"}); err == nil {
		t.Fatal("expected validation error when no link/noRepo provided")
	}

	msg, err := mgr.SubmitRepoMapSuggestion(context.Background(), RepoMapSuggestionRequest{
		Identifier: "malidene/mm-vehicles-pack",
		ModName:    "MM Vehicles Pack",
		NexusInput: "2123",
		NoRepo:     true,
	})
	if err != nil {
		t.Fatalf("SubmitRepoMapSuggestion failed: %v", err)
	}
	if msg != "Queued for review!" || gotBody != "malidene/mm-vehicles-pack|2123" {
		t.Fatalf("unexpected response msg=%q body=%q", msg, gotBody)
	}
}

func TestExternalDirectoryLinksCatalogAndDiscover(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{
				"entryType": "hosted",
				"slug": "conductor",
				"identifier": "JamesPlotts.Conductor",
				"title": "Conductor",
				"author": "James Plotts",
				"category": "Operations & Automation",
				"tagline": "Crew automation",
				"repo": "https://github.com/jamesplotts/conductor",
				"version": "1.2.0"
			},
			{
				"entryType": "external",
				"slug": "",
				"identifier": "alw/alwengineservicestructures",
				"title": "ALW Engine Service Structures",
				"author": "Autism Locomotive Works",
				"category": "Scenery & Map",
				"externalUrl": "https://www.nexusmods.com/railroader/mods/2705"
			},
			{
				"entryType": "external",
				"slug": "",
				"title": "Alina Test Pack",
				"author": "Alina Nova",
				"category": "Industries & Track",
				"externalUrl": "https://railroader.alinanova.dev/mods/test-pack"
			},
			{
				"entryType": "external",
				"slug": "",
				"title": "Invalid Localhost Link",
				"author": "Bad",
				"category": "Scenery & Map",
				"externalUrl": "http://localhost:8080/mod"
			}
		]`))
	}))
	defer srv.Close()

	prevURL := siteCatalogURL
	siteCatalogURL = srv.URL
	t.Cleanup(func() {
		siteCatalogURL = prevURL
		siteZips.mu.Lock()
		siteZips.byRepo, siteZips.bySlug, siteZips.byID, siteZips.external, siteZips.at = nil, nil, nil, nil, time.Time{}
		siteZips.mu.Unlock()
	})

	hosted, err := fetchSiteCatalog(context.Background())
	if err != nil {
		t.Fatalf("fetchSiteCatalog failed: %v", err)
	}
	// External links must not enter the hosted CheckSite slug list or sitePageFor (Rate Mod).
	if len(hosted) != 1 || hosted[0].Slug != "conductor" {
		t.Fatalf("expected only hosted mod in CheckSite list, got %+v", hosted)
	}
	if slug, page := sitePageFor("", "alw/alwengineservicestructures"); slug != "" || page != "" {
		t.Fatalf("expected external link not to match sitePageFor, got slug=%q page=%q", slug, page)
	}

	// SearchSiteCatalog returns both hosted and valid external directory links (skipping invalid localhost URL).
	all := SearchSiteCatalog(context.Background(), "")
	if len(all) != 3 {
		t.Fatalf("expected 3 results in SearchSiteCatalog, got %d: %+v", len(all), all)
	}

	// SearchExternalCatalog returns only external entries and matches by author & category.
	extByAuthor := SearchExternalCatalog(context.Background(), "Autism Locomotive")
	if len(extByAuthor) != 1 {
		t.Fatalf("expected 1 external match by author, got %+v", extByAuthor)
	}
	if !extByAuthor[0].ExternalOnly || extByAuthor[0].Description != "" || extByAuthor[0].Category != "Scenery & Map" || extByAuthor[0].HTMLURL != "https://www.nexusmods.com/railroader/mods/2705" {
		t.Fatalf("unexpected external SearchResult: %+v", extByAuthor[0])
	}
	extByCat := SearchExternalCatalog(context.Background(), "Scenery")
	if len(extByCat) != 1 {
		t.Fatalf("expected 1 external match by category, got %+v", extByCat)
	}

	// DiscoverGitHub(mode="external") should mark locally installed mods via Identifier or NexusURL.
	tmp := t.TempDir()
	store, err := config.OpenStore(filepath.Join(tmp, "data"), filepath.Join(tmp, "Mods"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertMod(config.ModSource{
		ID:               "local-alw",
		Provider:         "local",
		Name:             "ALW Engine Service Structures",
		Identifier:       "alw/alwengineservicestructures",
		InstalledVersion: "1.0.0",
		InstalledFolder:  "alwengineservicestructures",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertMod(config.ModSource{
		ID:               "local-alina",
		Provider:         "local",
		Name:             "Alina Test Pack",
		ExternalPageURL:  "https://railroader.alinanova.dev/mods/test-pack",
		InstalledVersion: "1.0.0",
		InstalledFolder:  "AlinaTestPack",
	}); err != nil {
		t.Fatal(err)
	}
	mgr := New(store)
	views := mgr.ListModViews()
	for _, v := range views {
		if v.ID == "local-alina" && v.ExternalPageURL != "https://railroader.alinanova.dev/mods/test-pack" {
			t.Fatalf("expected ExternalPageURL for non-Nexus mod, got %+v", v)
		}
		if v.ID == "local-alw" && v.ExternalPageURL != "https://www.nexusmods.com/railroader/mods/2705" {
			t.Fatalf("expected ExternalPageURL from external directory match, got %+v", v)
		}
	}
	resp, err := mgr.DiscoverGitHub(context.Background(), "", "external", "", 1)
	if err != nil {
		t.Fatalf("DiscoverGitHub(external) failed: %v", err)
	}
	if resp.TotalCount != 2 || len(resp.Items) != 2 {
		t.Fatalf("expected 2 external items, got %+v", resp)
	}
	for _, it := range resp.Items {
		if !it.AlreadyRegistered || it.RegisteredModID == "" {
			t.Fatalf("expected both external items (Nexus by id + Alina by url) to match locally installed mods, got %+v", it)
		}
	}
}

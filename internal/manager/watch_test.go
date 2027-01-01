package manager

import (
	"archive/zip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"switchyard/internal/config"
)

func writeWatchTestZip(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWatchFolderManualAndDeleteAndAutoInstall(t *testing.T) {
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	modsDir := filepath.Join(base, "Mods")
	watchDir := filepath.Join(base, "Downloads")
	if err := os.MkdirAll(modsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(watchDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Pre-existing old zip before watching starts (must be baselined and NOT auto-installed).
	oldZip := filepath.Join(watchDir, "OldMod.zip")
	writeWatchTestZip(t, oldZip, map[string]string{
		"OldMod/Info.json": `{"identifier":"test/oldmod","name":"Old Mod","version":"0.1.0"}`,
	})

	store, err := config.OpenStore(dataDir, modsDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateSettings(func(st *config.Settings) {
		st.WatchDir = watchDir
		st.WatchAutoInstall = false
		st.WatchDeleteAfterInstall = true
	}); err != nil {
		t.Fatal(err)
	}

	mgr := New(store)
	ctx := context.Background()

	// Tick 1: baseline snapshot ignores OldMod.zip.
	mgr.watchTick(ctx)
	if st := mgr.WatchStatus(); len(st.Pending) != 0 {
		t.Fatalf("expected 0 pending after baseline, got %+v", st.Pending)
	}

	// Drop a non-mod zip and a valid new mod zip.
	writeWatchTestZip(t, filepath.Join(watchDir, "NotAMod.zip"), map[string]string{
		"notes.txt": "just notes",
	})
	trucksZip := filepath.Join(watchDir, "SaltysFreightTrucks.zip")
	writeWatchTestZip(t, trucksZip, map[string]string{
		"Saltys Freight Trucks/Info.json":        `{"identifier":"scdn/freight-trucks","name":"Saltys Freight Trucks","version":"1.0.3","author":"Salty Canadian"}`,
		"Saltys Freight Trucks/Definitions.json": `{}`,
	})

	// Tick 2: records settling signatures; Tick 3: processes settled zips.
	mgr.watchTick(ctx)
	mgr.watchTick(ctx)

	st := mgr.WatchStatus()
	if len(st.Pending) != 1 || st.Pending[0].FileName != "SaltysFreightTrucks.zip" {
		t.Fatalf("expected SaltysFreightTrucks.zip pending (and NotAMod.zip skipped), got %+v", st.Pending)
	}

	// Manual install via InstallWatchedZip should install into ModsDir and delete the zip (WatchDeleteAfterInstall=true).
	views, err := mgr.InstallWatchedZip(ctx, "SaltysFreightTrucks.zip")
	if err != nil || len(views) != 1 {
		t.Fatalf("InstallWatchedZip failed: views=%+v err=%v", views, err)
	}
	if views[0].InstalledVersion != "1.0.3" || views[0].InstalledFolder != "Saltys Freight Trucks" {
		t.Fatalf("unexpected installed view: %+v", views[0])
	}
	if _, err := os.Stat(filepath.Join(modsDir, "Saltys Freight Trucks", "Info.json")); err != nil {
		t.Fatalf("expected mod files installed in ModsDir: %v", err)
	}
	if _, err := os.Stat(trucksZip); !os.IsNotExist(err) {
		t.Fatalf("expected zip to be deleted after install when WatchDeleteAfterInstall=true")
	}

	// Downgrade protection: trying to install 1.0.1 over 1.0.3 must fail and keep the zip.
	olderTrucksZip := filepath.Join(watchDir, "SaltysFreightTrucks_old.zip")
	writeWatchTestZip(t, olderTrucksZip, map[string]string{
		"Saltys Freight Trucks/Info.json": `{"identifier":"scdn/freight-trucks","name":"Saltys Freight Trucks","version":"1.0.1"}`,
	})
	if _, err := mgr.InstallWatchedZip(ctx, "SaltysFreightTrucks_old.zip"); err == nil || !strings.Contains(err.Error(), "newer than zip") {
		t.Fatalf("expected downgrade refusal, got %v", err)
	}
	if _, err := os.Stat(olderTrucksZip); err != nil {
		t.Fatalf("zip should not be deleted when install fails")
	}
	_ = os.Remove(olderTrucksZip)

	// Enable AutoInstall=true and DeleteAfterInstall=false, then drop a second mod zip.
	if _, err := store.UpdateSettings(func(st *config.Settings) {
		st.WatchAutoInstall = true
		st.WatchDeleteAfterInstall = false
	}); err != nil {
		t.Fatal(err)
	}
	logCarZip := filepath.Join(watchDir, "AmericanLiveries.zip")
	writeWatchTestZip(t, logCarZip, map[string]string{
		"Saltys Ortner FS-139 Log Car American/Info.json": `{"identifier":"scdn/ortnerlogcar-american","name":"Ortner FS-139 Log Car American Roadnames","version":"1.0.1","dependencies":{"required":["scdn/freight-trucks"]}}`,
		"Saltys Ortner FS-139 Log Car American/Bundle":    "assetdata",
	})
	mgr.watchTick(ctx)
	mgr.watchTick(ctx)

	if _, err := os.Stat(filepath.Join(modsDir, "Saltys Ortner FS-139 Log Car American", "Info.json")); err != nil {
		t.Fatalf("expected auto-installed mod in ModsDir: %v", err)
	}
	if _, err := os.Stat(logCarZip); err != nil {
		t.Fatalf("expected zip to be kept when WatchDeleteAfterInstall=false: %v", err)
	}
	if len(mgr.WatchStatus().Pending) != 0 {
		t.Fatalf("expected 0 pending after auto-install, got %+v", mgr.WatchStatus().Pending)
	}

	// Safety check: DLL update while Railroader is running is held in Pending instead of overwriting DLL.
	dllZipV1 := filepath.Join(watchDir, "TestDLL_v1.zip")
	writeWatchTestZip(t, dllZipV1, map[string]string{
		"TestDLL/Info.json":   `{"identifier":"test/dllmod","name":"TestDLL","version":"1.0.0","assemblies":["TestDLL.dll"]}`,
		"TestDLL/TestDLL.dll": "dll-v1",
	})
	if _, err := mgr.InstallLocalZip(ctx, dllZipV1, true); err != nil {
		t.Fatalf("initial DLL install failed: %v", err)
	}
	mgr.GameHeartbeat() // simulate Railroader running

	dllZipV2 := filepath.Join(watchDir, "TestDLL_v2.zip")
	writeWatchTestZip(t, dllZipV2, map[string]string{
		"TestDLL/Info.json":   `{"identifier":"test/dllmod","name":"TestDLL","version":"1.1.0","assemblies":["TestDLL.dll"]}`,
		"TestDLL/TestDLL.dll": "dll-v2",
	})
	mgr.watchTick(ctx)
	mgr.watchTick(ctx)

	st = mgr.WatchStatus()
	if len(st.Pending) != 1 || st.Pending[0].FileName != "TestDLL_v2.zip" || !strings.Contains(st.Pending[0].Note, "Railroader is running") {
		t.Fatalf("expected DLL update held while Railroader running, got %+v", st.Pending)
	}
	raw, _ := os.ReadFile(filepath.Join(modsDir, "TestDLL", "TestDLL.dll"))
	if string(raw) != "dll-v1" {
		t.Fatalf("DLL was overwritten while game running: got %q", string(raw))
	}

	// Queue the held DLL zip from in-game Switchyard Link and simulate Railroader closing.
	if _, err := store.UpdateSettings(func(s *config.Settings) {
		s.WatchDeleteAfterInstall = true
	}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.QueueWatchZip("TestDLL_v2.zip", false, true, false); err != nil {
		t.Fatalf("QueueWatchZip failed: %v", err)
	}
	st = mgr.WatchStatus()
	if len(st.Pending) != 1 || !st.Pending[0].Queued {
		t.Fatalf("expected TestDLL_v2.zip marked queued, got %+v", st.Pending)
	}
	if gs := mgr.GameStatus(); len(gs.QueuedWatch) != 1 || gs.QueuedWatch[0] != "TestDLL_v2.zip" {
		t.Fatalf("expected QueuedWatch to contain TestDLL_v2.zip, got %+v", gs.QueuedWatch)
	}

	// Apply queued updates (as happens when Railroader exits): should install v2 and delete the zip.
	mgr.applyQueuedUpdates(ctx)
	raw, _ = os.ReadFile(filepath.Join(modsDir, "TestDLL", "TestDLL.dll"))
	if string(raw) != "dll-v2" {
		t.Fatalf("expected dll-v2 after applyQueuedUpdates, got %q", string(raw))
	}
	if _, err := os.Stat(dllZipV2); !os.IsNotExist(err) {
		t.Fatalf("expected TestDLL_v2.zip deleted after queued install")
	}
	if gs := mgr.GameStatus(); len(gs.QueuedWatch) != 0 {
		t.Fatalf("expected QueuedWatch cleared, got %+v", gs.QueuedWatch)
	}
}

func TestParseNexusModIDFromFilenameAndAskOnceFlow(t *testing.T) {
	cases := []struct {
		name string
		want int
		ok   bool
	}{
		{"American Liveries 1946 1.0.1 2026-11-04T06-13Z 3aykgngTP.zip", 1946, true},
		{"Saltys Freight Trucks 1948 1.0.3 2026-11-22T07-04Z aoigWOWf1.zip", 1948, true},
		{"Purchaseable PS2 2850 1 2026-12-31T22-20Z VT7fQgAbV.zip", 2850, true},
		{"BonChoi'SGovIslandEngineService 2843 5 2027-01-01T02-48Z QXZc9KF8m.zip", 2843, true},
		{"Alwgenericroundhouse 2705 3.0.0 2026-12-18T16-36Z DBw1ClCrw.zip", 2705, true},
		{"V100dr 0.8.65 2851 2 2027-01-01T02-26Z 8MqYUAL6m.zip", 2851, true},
		{"Black Gold-Bunker C Supply 2854 1.21 2027-01-01T03-23Z oYhWtmyDX.zip", 2854, true},
		{"EastWhittierSawmill-1967-1-1-8-1735689000.zip", 1967, true},
		{"Conductor-0.2.33.zip", 0, false},
		{"WaypointQueuePlus-0.1.5.zip", 0, false},
		{"MyCustomPack.zip", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseNexusModIDFromFilename(tc.name)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("parseNexusModIDFromFilename(%q) = (%d, %v), want (%d, %v)", tc.name, got, ok, tc.want, tc.ok)
		}
	}

	// End-to-end ask-once + auto-suggest test.
	var submitted []RepoMapSuggestionRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req RepoMapSuggestionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			submitted = append(submitted, req)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true,"message":"Submitted!"}`))
	}))
	defer srv.Close()

	prevSuggest := siteSuggestURL
	siteSuggestURL = srv.URL
	defer func() { siteSuggestURL = prevSuggest }()

	// Ensure caches are empty so this mod is unrecognized on railroadermods.com.
	siteZips.mu.Lock()
	siteZips.bySlug = nil
	siteZips.byID = nil
	siteZips.mu.Unlock()
	siteRepoMap.mu.Lock()
	siteRepoMap.byID = nil
	siteRepoMap.byFolder = nil
	siteRepoMap.mu.Unlock()

	tmp := t.TempDir()
	modsDir := filepath.Join(tmp, "Mods")
	watchDir := filepath.Join(tmp, "Watch")
	if err := os.MkdirAll(modsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(watchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := config.OpenStore(filepath.Join(tmp, "data"), modsDir)
	if err != nil {
		t.Fatal(err)
	}
	mgr := New(store)

	zp := filepath.Join(watchDir, "Purchaseable PS2 2850 1 2026-12-31T22-20Z VT7fQgAbV.zip")
	writeWatchTestZip(t, zp, map[string]string{
		"Purchaseable PS2/Info.json": `{"identifier":"roof-asian/purchaseable-ps2","name":"Purchasable PS2","version":"1.0.0","author":"Roof Asian"}`,
	})

	views, err := mgr.InstallLocalZip(context.Background(), zp, false)
	if err != nil || len(views) != 1 {
		t.Fatalf("InstallLocalZip failed: err=%v views=%d", err, len(views))
	}
	if views[0].NexusURL != "https://www.nexusmods.com/railroader/mods/2850" {
		t.Fatalf("expected local NexusURL captured from filename, got %q", views[0].NexusURL)
	}

	// Should surface the one-time ask prompt (and NOT have submitted yet).
	if len(submitted) != 0 {
		t.Fatalf("must not submit before user opts in, got %d", len(submitted))
	}
	ws := mgr.WatchStatus()
	if ws.SuggestPrompt == nil || ws.SuggestPrompt.NexusModID != 2850 {
		t.Fatalf("expected SuggestPrompt for #2850, got %+v", ws.SuggestPrompt)
	}

	// User clicks "Yes — Share #2850 & Enable": submits once, marks asked=true & enabled=true, clears prompt.
	if _, err := mgr.HandleWatchSuggestChoice(context.Background(), "enable"); err != nil {
		t.Fatalf("HandleWatchSuggestChoice failed: %v", err)
	}
	if len(submitted) != 1 || submitted[0].NexusInput != "2850" || submitted[0].Identifier != "roof-asian/purchaseable-ps2" {
		t.Fatalf("unexpected submitted payload: %+v", submitted)
	}
	st := store.Settings()
	if !st.WatchAutoSuggestAsked || !st.WatchAutoSuggestLinks {
		t.Fatalf("expected WatchAutoSuggestAsked=true and WatchAutoSuggestLinks=true, got %+v", st)
	}
	if mgr.WatchStatus().SuggestPrompt != nil {
		t.Fatal("SuggestPrompt should be cleared after user answers")
	}
	if submitted[0].ObservedVersion != "1.0.0" {
		t.Fatalf("expected ObservedVersion 1.0.0, got %q", submitted[0].ObservedVersion)
	}
}

func TestParseNexusZipMetaAndVersionSighting(t *testing.T) {
	id, ver, ok := parseNexusZipMeta("American Liveries 1946 1.0.1 2026-11-04T06-13Z 3aykgngTP.zip")
	if !ok || id != 1946 || ver != "1.0.1" {
		t.Fatalf("modern parse mismatch: id=%d ver=%q ok=%v", id, ver, ok)
	}
	id, ver, ok = parseNexusZipMeta("MyMod-2843-1-2-0-1735000000.zip")
	if !ok || id != 2843 || ver != "1.2.0" {
		t.Fatalf("classic parse mismatch: id=%d ver=%q ok=%v", id, ver, ok)
	}

	gotCh := make(chan struct {
		Identifier string `json:"identifier"`
		NexusModID int    `json:"nexusModId"`
		Version    string `json:"version"`
	}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Identifier string `json:"identifier"`
			NexusModID int    `json:"nexusModId"`
			Version    string `json:"version"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			gotCh <- body
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	prevSight := siteVersionSightingURL
	siteVersionSightingURL = srv.URL
	defer func() { siteVersionSightingURL = prevSight }()

	siteRepoMap.mu.Lock()
	siteRepoMap.byID = map[string]RepoMapEntry{
		"scdn/freight-trucks": {
			Identifier:    "scdn/freight-trucks",
			Name:          "Saltys Freight Trucks",
			NoRepo:        true,
			NexusURL:      "https://www.nexusmods.com/railroader/mods/1948",
			LatestVersion: "1.0.3",
		},
	}
	siteRepoMap.byFolder = map[string]RepoMapEntry{}
	siteRepoMap.mu.Unlock()
	t.Cleanup(func() {
		siteRepoMap.mu.Lock()
		siteRepoMap.byID = nil
		siteRepoMap.byFolder = nil
		siteRepoMap.mu.Unlock()
	})

	tmp := t.TempDir()
	modsDir := filepath.Join(tmp, "Mods")
	watchDir := filepath.Join(tmp, "Watch")
	_ = os.MkdirAll(modsDir, 0o755)
	_ = os.MkdirAll(watchDir, 0o755)
	store, err := config.OpenStore(filepath.Join(tmp, "data"), modsDir)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = store.UpdateSettings(func(st *config.Settings) {
		st.WatchAutoSuggestLinks = true
		st.WatchAutoSuggestAsked = true
	})
	mgr := New(store)

	// Installing an older version (1.0.1) when repo-map knows 1.0.3 should flag ManualUpdateAvailable.
	oldZip := filepath.Join(watchDir, "Saltys Freight Trucks 1948 1.0.1 2026-11-01T00-00Z abcdef12.zip")
	writeWatchTestZip(t, oldZip, map[string]string{
		"Saltys Freight Trucks/Info.json": `{"identifier":"scdn/freight-trucks","name":"Saltys Freight Trucks","version":"1.0.1"}`,
	})
	views, err := mgr.InstallLocalZip(context.Background(), oldZip, false)
	if err != nil || len(views) != 1 {
		t.Fatalf("InstallLocalZip(1.0.1) failed: %v", err)
	}
	if !views[0].ManualUpdateAvailable || views[0].ExternalLatestVersion != "1.0.3" {
		t.Fatalf("expected ManualUpdateAvailable=true ExternalLatestVersion=1.0.3, got %+v", views[0])
	}

	// Installing a newer version (1.0.4) when opted in should report a version sighting.
	newZip := filepath.Join(watchDir, "Saltys Freight Trucks 1948 1.0.4 2026-12-01T00-00Z zyxwv987.zip")
	writeWatchTestZip(t, newZip, map[string]string{
		"Saltys Freight Trucks/Info.json": `{"identifier":"scdn/freight-trucks","name":"Saltys Freight Trucks","version":"1.0.4"}`,
	})
	views, err = mgr.InstallLocalZip(context.Background(), newZip, false)
	if err != nil || len(views) != 1 {
		t.Fatalf("InstallLocalZip(1.0.4) failed: %v", err)
	}
	if views[0].ManualUpdateAvailable {
		t.Fatalf("expected ManualUpdateAvailable=false on 1.0.4 >= 1.0.3, got %+v", views[0])
	}

	got := <-gotCh
	if got.Identifier != "scdn/freight-trucks" || got.NexusModID != 1948 || got.Version != "1.0.4" {
		t.Fatalf("unexpected version sighting payload: %+v", got)
	}

	// Unasked user installing a newer version of an already-indexed mod should see the
	// one-time prompt with IsVersionSighting=true and send the sighting when accepting.
	_, _ = store.UpdateSettings(func(st *config.Settings) {
		st.WatchAutoSuggestLinks = false
		st.WatchAutoSuggestAsked = false
	})
	newerZip := filepath.Join(watchDir, "Saltys Freight Trucks 1948 1.0.5 2026-12-10T00-00Z zyxwv999.zip")
	writeWatchTestZip(t, newerZip, map[string]string{
		"Saltys Freight Trucks/Info.json": `{"identifier":"scdn/freight-trucks","name":"Saltys Freight Trucks","version":"1.0.5"}`,
	})
	if _, err := mgr.InstallLocalZip(context.Background(), newerZip, false); err != nil {
		t.Fatalf("InstallLocalZip(1.0.5) failed: %v", err)
	}
	ws := mgr.WatchStatus()
	if ws.SuggestPrompt == nil || !ws.SuggestPrompt.IsVersionSighting || ws.SuggestPrompt.ObservedVersion != "1.0.5" {
		t.Fatalf("expected version-sighting SuggestPrompt, got %+v", ws.SuggestPrompt)
	}
	if _, err := mgr.HandleWatchSuggestChoice(context.Background(), "once"); err != nil {
		t.Fatalf("HandleWatchSuggestChoice(once) failed: %v", err)
	}
	got2 := <-gotCh
	if got2.Identifier != "scdn/freight-trucks" || got2.Version != "1.0.5" {
		t.Fatalf("unexpected version sighting payload after prompt: %+v", got2)
	}
}

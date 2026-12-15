package manager

import (
	"archive/zip"
	"context"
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

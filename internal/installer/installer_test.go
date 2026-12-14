package installer

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestZip(t *testing.T, files map[string]string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mod.zip")
	f, err := os.Create(p)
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
	return p
}

func TestInstallUpdatePreserveDisableRollback(t *testing.T) {
	base := t.TempDir()
	modsDir := filepath.Join(base, "Mods")
	disabledDir := filepath.Join(base, "disabled")
	backupsDir := filepath.Join(base, "backups")

	zipV1 := makeTestZip(t, map[string]string{
		"Conductor/Info.json":     `{"identifier":"jamesplotts/conductor","version":"0.2.12","name":"Conductor","assemblies":["Conductor.dll"]}`,
		"Conductor/Conductor.dll": "dll-v1",
		"Conductor/old_file.txt":  "obsolete",
	})

	res1, err := InstallFromZipFile(zipV1, InstallRequest{
		ModID:             "mod1",
		RepoName:          "conductor",
		Version:           "v0.2.12",
		ModsDir:           modsDir,
		DisabledDir:       disabledDir,
		BackupsDir:        backupsDir,
		MaxBackups:        5,
		PreserveUserFiles: true,
	}, nil)
	if err != nil {
		t.Fatalf("v1 install failed: %v", err)
	}
	if res1.FolderName != "Conductor" {
		t.Fatalf("expected folder Conductor, got %q", res1.FolderName)
	}

	// Simulate user dropping a custom file inside Mods/Conductor/Custom/user.png
	userFile := filepath.Join(modsDir, "Conductor", "Custom", "user.png")
	if err := os.MkdirAll(filepath.Dir(userFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userFile, []byte("custom-art"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Update to v0.2.13 (removes old_file.txt, updates Conductor.dll, must keep user.png and create backup!)
	zipV2 := makeTestZip(t, map[string]string{
		"Conductor/Info.json":     `{"identifier":"jamesplotts/conductor","version":"0.2.13","name":"Conductor","assemblies":["Conductor.dll"]}`,
		"Conductor/Conductor.dll": "dll-v2",
	})

	res2, err := InstallFromZipFile(zipV2, InstallRequest{
		ModID:             "mod1",
		RepoName:          "conductor",
		Version:           "v0.2.13",
		ModsDir:           modsDir,
		DisabledDir:       disabledDir,
		BackupsDir:        backupsDir,
		MaxBackups:        5,
		ExistingFolder:    res1.FolderName,
		ExistingVersion:   "v0.2.12",
		PreviousFiles:     res1.InstalledFiles,
		PreserveUserFiles: true,
	}, nil)
	if err != nil {
		t.Fatalf("v2 update failed: %v", err)
	}
	if res2.BackupID == "" {
		t.Fatalf("expected backup to be created during update")
	}

	// Verify old_file.txt was removed, user.png preserved, Conductor.dll updated.
	if _, err := os.Stat(filepath.Join(modsDir, "Conductor", "old_file.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected stale tracked file old_file.txt to be deleted")
	}
	if data, err := os.ReadFile(userFile); err != nil || string(data) != "custom-art" {
		t.Fatalf("expected untracked user file to be preserved, err=%v", err)
	}
	if data, err := os.ReadFile(filepath.Join(modsDir, "Conductor", "Conductor.dll")); err != nil || string(data) != "dll-v2" {
		t.Fatalf("expected updated dll-v2")
	}

	// Test staged Disable and Re-enable.
	if err := DisableMod(modsDir, disabledDir, "mod1", "Conductor"); err != nil {
		t.Fatalf("disable failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(modsDir, "Conductor")); !os.IsNotExist(err) {
		t.Fatalf("expected Conductor removed from ModsDir while disabled")
	}
	if err := EnableMod(modsDir, disabledDir, "mod1", "Conductor"); err != nil {
		t.Fatalf("enable failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(modsDir, "Conductor", "Conductor.dll")); err != nil {
		t.Fatalf("expected Conductor restored to ModsDir on enable")
	}

	// Test Rollback to v0.2.12.
	backups, err := ListBackups(backupsDir, "mod1")
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 backup, got %d (err=%v)", len(backups), err)
	}
	rb, err := RestoreBackup(backupsDir, modsDir, disabledDir, "mod1", backups[0].ID, "Conductor", false)
	if err != nil {
		t.Fatalf("rollback failed: %v", err)
	}
	if rb.Info.Version != "0.2.12" {
		t.Fatalf("expected rolled back version 0.2.12, got %q", rb.Info.Version)
	}
	if data, err := os.ReadFile(filepath.Join(modsDir, "Conductor", "Conductor.dll")); err != nil || string(data) != "dll-v1" {
		t.Fatalf("expected dll-v1 after rollback")
	}
}

func TestFlatAndWrappedAndSourceArchiveLayouts(t *testing.T) {
	base := t.TempDir()
	modsDir := filepath.Join(base, "Mods")

	// 1. Flat zip (Info.json at root)
	flatZip := makeTestZip(t, map[string]string{
		"Info.json":         `{"identifier":"user/flat-mod","version":"1.0.0","name":"Flat Data Mod"}`,
		"Data/patches.json": `{}`,
	})
	res, err := InstallFromZipFile(flatZip, InstallRequest{
		ModID:    "m-flat",
		RepoName: "flat-mod",
		Version:  "v1.0.0",
		ModsDir:  modsDir,
	}, nil)
	if err != nil {
		t.Fatalf("flat zip install failed: %v", err)
	}
	if res.FolderName != "FlatDataMod" {
		t.Fatalf("expected FlatDataMod, got %q", res.FolderName)
	}

	// 2. Wrapped under Mods/ folder
	wrappedZip := makeTestZip(t, map[string]string{
		"Mods/WhittierFix/Info.json": `{"identifier":"jamesplotts/whittier","version":"0.1.0","name":"Whittier Fix"}`,
		"Mods/WhittierFix/Data/a":    "ok",
	})
	res2, err := InstallFromZipFile(wrappedZip, InstallRequest{
		ModID:    "m-wrap",
		RepoName: "whittier-fix",
		Version:  "v0.1.0",
		ModsDir:  modsDir,
	}, nil)
	if err != nil {
		t.Fatalf("wrapped zip install failed: %v", err)
	}
	if res2.FolderName != "WhittierFix" {
		t.Fatalf("expected WhittierFix, got %q", res2.FolderName)
	}

	// 3. Reject source-only archive of a DLL mod (missing DLL)
	sourceDLLZip := makeTestZip(t, map[string]string{
		"conductor-0.2.13/Conductor/Info.json": `{"identifier":"jamesplotts/conductor","version":"__VERSION__","name":"Conductor","assemblies":["Conductor.dll"]}`,
	})
	_, err = InstallFromZipFile(sourceDLLZip, InstallRequest{
		ModID:    "m-srcdll",
		RepoName: "conductor",
		Version:  "v0.2.13",
		ModsDir:  modsDir,
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "compiled DLL") {
		t.Fatalf("expected missing compiled DLL error, got %v", err)
	}

	// 4. Reject zip-slip path traversal
	evilZip := makeTestZip(t, map[string]string{
		"../../evil.txt": "pwned",
		"Info.json":      `{"identifier":"evil/mod","version":"1.0.0","name":"Evil"}`,
	})
	_, err = InstallFromZipFile(evilZip, InstallRequest{
		ModID:    "m-evil",
		RepoName: "evil",
		Version:  "1.0.0",
		ModsDir:  modsDir,
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "unsafe zip entry") {
		t.Fatalf("expected zip-slip error, got %v", err)
	}
}

func TestInspectZipMods(t *testing.T) {
	// 1. Valid MoW data mod
	dataZip := makeTestZip(t, map[string]string{
		"Saltys Freight Trucks/Info.json":        `{"identifier":"scdn/freight-trucks","name":"Saltys Freight Trucks","version":"1.0.3","author":"Salty Canadian"}`,
		"Saltys Freight Trucks/Definitions.json": `{}`,
	})
	cands, err := InspectZipMods(dataZip)
	if err != nil || len(cands) != 1 || cands[0].Info.EffectiveID() != "scdn/freight-trucks" || cands[0].FolderName != "Saltys Freight Trucks" || cands[0].HasDLL {
		t.Fatalf("unexpected data mod inspect: cands=%+v err=%v", cands, err)
	}

	// 2. Valid MoW DLL mod
	dllZip := makeTestZip(t, map[string]string{
		"MyMod/Info.json": `{"identifier":"user/mymod","name":"MyMod","version":"0.2.0","assemblies":["MyMod.dll"]}`,
		"MyMod/MyMod.dll": "binary",
	})
	cands, err = InspectZipMods(dllZip)
	if err != nil || len(cands) != 1 || !cands[0].HasDLL {
		t.Fatalf("unexpected dll mod inspect: cands=%+v err=%v", cands, err)
	}

	// 3. Reject C# source zip missing declared DLL
	srcZip := makeTestZip(t, map[string]string{
		"MyMod/Info.json":  `{"identifier":"user/mymod","name":"MyMod","version":"0.2.0","assemblies":["MyMod.dll"]}`,
		"MyMod/ModEntry.cs": "class X {}",
	})
	if _, err := InspectZipMods(srcZip); err == nil || !strings.Contains(err.Error(), "missing compiled DLL") {
		t.Fatalf("expected missing compiled DLL rejection, got %v", err)
	}

	// 4. Reject legacy UMM / pre-0.6 Railloader manifest
	ummZip := makeTestZip(t, map[string]string{
		"LegacyMod/Info.json":     `{"Id":"LegacyMod","DisplayName":"Legacy","Version":"1.0.0","AssemblyName":"Legacy.dll","EntryMethod":"Legacy.Main.Load"}`,
		"LegacyMod/Legacy.dll":    "old",
	})
	if _, err := InspectZipMods(ummZip); err == nil || !strings.Contains(err.Error(), "legacy") {
		t.Fatalf("expected legacy UMM rejection, got %v", err)
	}

	// 5. Reject non-mod zip
	nonModZip := makeTestZip(t, map[string]string{
		"README.txt": "hello world",
	})
	if _, err := InspectZipMods(nonModZip); err == nil {
		t.Fatalf("expected non-mod zip to be rejected")
	}

	// 6. Multi-mod zip returns both side-by-side mods
	multiZip := makeTestZip(t, map[string]string{
		"ModA/Info.json": `{"identifier":"user/moda","name":"Mod A","version":"1.0.0"}`,
		"ModB/Info.json": `{"identifier":"user/modb","name":"Mod B","version":"2.0.0"}`,
	})
	cands, err = InspectZipMods(multiZip)
	if err != nil || len(cands) != 2 {
		t.Fatalf("expected 2 candidates from multi-mod zip, got %+v err=%v", cands, err)
	}
}

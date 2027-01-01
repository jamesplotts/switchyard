package manager

import (
	"os"
	"path/filepath"
	"testing"

	"switchyard/internal/config"
)

func TestReconcileWithDiskHealsDisabledAndStaleVersion(t *testing.T) {
	dataDir := t.TempDir()
	modsDir := t.TempDir()

	// Create live Conductor mod in Railroader/Mods at v0.2.33.
	condDir := filepath.Join(modsDir, "Conductor")
	if err := os.MkdirAll(condDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(condDir, "Info.json"), []byte(`{
		"identifier": "jamesplotts/conductor",
		"name": "Conductor",
		"version": "0.2.33"
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a genuinely disabled mod in disabled staging (NOT in ModsDir).
	store, err := config.OpenStore(dataDir, modsDir)
	if err != nil {
		t.Fatal(err)
	}
	disDir := filepath.Join(store.DisabledDir(), "mod-dis", "DisabledMod")
	if err := os.MkdirAll(disDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(disDir, "Info.json"), []byte(`{
		"identifier": "someone/disabled",
		"name": "DisabledMod",
		"version": "1.0.0"
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Seed stale state.json claiming Conductor is DISABLED and on older v0.2.28,
	// while DisabledMod is wrongly marked ENABLED.
	if err := store.UpsertMod(config.ModSource{
		ID:               "mod-cond",
		Name:             "Conductor",
		Identifier:       "jamesplotts/conductor",
		RepoURL:          "https://github.com/jamesplotts/conductor",
		Provider:         "github",
		InstalledFolder:  "Conductor",
		InstalledVersion: "0.2.28",
		LatestVersion:    "v0.2.33",
		Enabled:          false,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertMod(config.ModSource{
		ID:               "mod-dis",
		Name:             "DisabledMod",
		Identifier:       "someone/disabled",
		RepoURL:          "https://github.com/someone/disabled",
		Provider:         "github",
		InstalledFolder:  "DisabledMod",
		InstalledVersion: "1.0.0",
		Enabled:          true,
	}); err != nil {
		t.Fatal(err)
	}

	// manager.New runs ReconcileWithDisk() automatically and heals state.json.
	mgr := New(store)

	cond, ok := store.GetMod("mod-cond")
	if !ok {
		t.Fatal("missing mod-cond")
	}
	if !cond.Enabled {
		t.Fatalf("expected Conductor to be healed to Enabled=true, got false")
	}
	if cond.InstalledVersion != "0.2.33" {
		t.Fatalf("expected Conductor InstalledVersion healed to 0.2.33, got %q", cond.InstalledVersion)
	}

	dis, ok := store.GetMod("mod-dis")
	if !ok {
		t.Fatal("missing mod-dis")
	}
	if dis.Enabled {
		t.Fatalf("expected DisabledMod in disabled staging to be healed to Enabled=false, got true")
	}

	// Also verify ListModViews reflects Conductor as up_to_date (not disabled / not update_available).
	views := mgr.ListModViews()
	for _, v := range views {
		if v.ID == "mod-cond" && v.Status != "up_to_date" {
			t.Fatalf("expected Conductor status up_to_date, got %q (enabled=%v installed=%q latest=%q)",
				v.Status, v.Enabled, v.InstalledVersion, v.LatestVersion)
		}
		if v.ID == "mod-dis" && v.Status != "disabled" {
			t.Fatalf("expected DisabledMod status disabled, got %q", v.Status)
		}
	}
}

func TestDeleteDetectedFolder(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	modsDir := filepath.Join(tmp, "Mods")

	// Create one managed mod folder and one unmanaged mod folder.
	managedDir := filepath.Join(modsDir, "ManagedMod")
	unmanagedDir := filepath.Join(modsDir, "MowOrders")
	if err := os.MkdirAll(managedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(unmanagedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managedDir, "Info.json"), []byte(`{"identifier":"test/managed","name":"Managed Mod","version":"1.0.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unmanagedDir, "Info.json"), []byte(`{"identifier":"jamesplotts/moworders","name":"MoW Orders","version":"0.1.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := config.OpenStore(dataDir, modsDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertMod(config.ModSource{
		ID:               "mod-managed",
		Name:             "Managed Mod",
		Identifier:       "test/managed",
		RepoURL:          "https://github.com/test/managed",
		InstalledFolder:  "ManagedMod",
		InstalledVersion: "1.0.0",
		Enabled:          true,
	}); err != nil {
		t.Fatal(err)
	}

	mgr := New(store)

	// Path traversal and invalid names must be rejected.
	for _, bad := range []string{"", ".", "..", "../Mods", "foo/bar", `foo\bar`} {
		if err := mgr.DeleteDetectedFolder(bad); err == nil {
			t.Fatalf("expected error for invalid folder %q", bad)
		}
	}

	// Managed folder must be rejected (must remove via Mods list instead).
	if err := mgr.DeleteDetectedFolder("ManagedMod"); err == nil {
		t.Fatal("expected error when deleting a managed mod folder")
	}
	if _, err := os.Stat(managedDir); err != nil {
		t.Fatalf("managed folder should still exist: %v", err)
	}

	// Unmanaged folder should delete cleanly.
	if err := mgr.DeleteDetectedFolder("MowOrders"); err != nil {
		t.Fatalf("DeleteDetectedFolder(MowOrders) failed: %v", err)
	}
	if _, err := os.Stat(unmanagedDir); !os.IsNotExist(err) {
		t.Fatalf("expected MowOrders to be deleted, stat err=%v", err)
	}
}

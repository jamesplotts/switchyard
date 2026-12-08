package modinfo

import "testing"

func TestCompareAndIsNewer(t *testing.T) {
	if CompareVersions("v0.2.13", "0.2.13") != 0 {
		t.Fatalf("expected v0.2.13 == 0.2.13")
	}
	if !IsNewer("0.2.12", "v0.2.13") {
		t.Fatalf("expected v0.2.13 newer than 0.2.12")
	}
	if IsNewer("0.2.13", "v0.2.13") {
		t.Fatalf("did not expect v0.2.13 newer than 0.2.13")
	}
	if !IsNewer("1.0.0-beta.1", "1.0.0") {
		t.Fatalf("expected 1.0.0 newer than 1.0.0-beta.1")
	}
	if !IsNewer("main@a1b2c3d", "main@9999999") {
		t.Fatalf("expected different commit SHA to be detected as update")
	}
}

func TestEvaluateDependencies(t *testing.T) {
	installed := []InstalledMod{
		{FolderName: "BMR", Info: Info{Identifier: "bmr/east-whittier-yard", Version: "0.2.16"}},
		{FolderName: "Chilly", Info: Info{Identifier: "chilly/east-whitter-sawmill", Version: "1.1.4"}},
	}
	deps := []string{
		"rr/game >=0.6.0",
		"bmr/east-whittier-yard ==0.2.16",
		"chilly/east-whitter-sawmill ==1.1.5",
		"scold/scold",
	}
	res := EvaluateDependencies(deps, installed)
	if len(res) != 4 {
		t.Fatalf("expected 4 dep statuses, got %d", len(res))
	}
	if !res[0].IsGame || !res[0].Satisfied {
		t.Errorf("expected rr/game to be satisfied")
	}
	if !res[1].Satisfied {
		t.Errorf("expected exact pinned BMR 0.2.16 to be satisfied")
	}
	if res[2].Satisfied || res[2].InstalledVer != "1.1.4" {
		t.Errorf("expected Chilly 1.1.4 to fail ==1.1.5, got %+v", res[2])
	}
	if res[3].Satisfied {
		t.Errorf("expected missing scold/scold to be unsatisfied")
	}
}

func TestIncompatibleAndReverseDeps(t *testing.T) {
	installed := []InstalledMod{
		{
			FolderName: "BMR",
			Info:       Info{Identifier: "bmr/east-whittier-yard", Name: "BMR East Whittier Yard", Version: "0.2.16"},
		},
		{
			FolderName: "WhittierFix",
			Info: Info{
				Identifier: "jamesplotts/whittier-sawmill-bmr-fix",
				Name:       "East Whittier Sawmill + BMR Fix",
				Version:    "0.1.0",
				Dependencies: Dependencies{
					Required: []string{"bmr/east-whittier-yard ==0.2.16"},
				},
			},
		},
		{
			FolderName: "PassengerHelper",
			Info:       Info{Identifier: "other/passenger-helper", Name: "Passenger Helper", Version: "2.2.0"},
		},
	}

	conflicts := EvaluateIncompatible([]string{"other/passenger-helper", "other/not-installed"}, installed)
	if len(conflicts) != 2 || !conflicts[0].Active || conflicts[1].Active {
		t.Fatalf("unexpected conflicts: %+v", conflicts)
	}

	// Updating BMR to 0.2.17 should be flagged as breaking WhittierFix's ==0.2.16 pin.
	rev := FindReverseDependencies("bmr/east-whittier-yard", "0.2.17", installed)
	if len(rev) != 1 || !rev[0].WouldBreakOnUpdate || rev[0].Constraint != "==0.2.16" {
		t.Fatalf("expected pin-break warning for BMR 0.2.17, got %+v", rev)
	}

	// Staying at 0.2.16 does not break the pin.
	revSame := FindReverseDependencies("bmr/east-whittier-yard", "0.2.16", installed)
	if len(revSame) != 1 || revSame[0].WouldBreakOnUpdate {
		t.Fatalf("did not expect pin-break for BMR 0.2.16, got %+v", revSame)
	}
}

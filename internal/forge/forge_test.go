package forge

import "testing"

func TestParseRepoURL(t *testing.T) {
	cases := []struct {
		raw      string
		override string
		provider string
		owner    string
		repo     string
		display  string
	}{
		{"https://github.com/jamesplotts/conductor", "auto", ProviderGitHub, "jamesplotts", "conductor", "jamesplotts/conductor"},
		{"https://github.com/jamesplotts/conductor.git", "auto", ProviderGitHub, "jamesplotts", "conductor", "jamesplotts/conductor"},
		{"https://github.com/jamesplotts/conductor/releases/tag/v0.2.13", "auto", ProviderGitHub, "jamesplotts", "conductor", "jamesplotts/conductor"},
		{"git@github.com:jamesplotts/conductor.git", "auto", ProviderGitHub, "jamesplotts", "conductor", "jamesplotts/conductor"},
		{"jamesplotts/ela-meat-packing", "auto", ProviderGitHub, "jamesplotts", "ela-meat-packing", "jamesplotts/ela-meat-packing"},
		{"https://gitlab.com/team/sub/my-mod/-/releases", "auto", ProviderGitLab, "team/sub", "my-mod", "team/sub/my-mod"},
		{"https://codeberg.org/railfan/signal-pack", "auto", ProviderGitea, "railfan", "signal-pack", "railfan/signal-pack"},
		{"https://git.example.org/railfan/depot-mod.git", "gitea", ProviderGitea, "railfan", "depot-mod", "railfan/depot-mod"},
		{"https://git.example.org/railfan/depot-mod.git", "auto", ProviderGit, "railfan", "depot-mod", "railfan/depot-mod"},
	}

	for _, tc := range cases {
		ref, err := ParseRepoURL(tc.raw, tc.override)
		if err != nil {
			t.Fatalf("ParseRepoURL(%q, %q) unexpected error: %v", tc.raw, tc.override, err)
		}
		if ref.Provider != tc.provider || ref.Owner != tc.owner || ref.Repo != tc.repo || ref.DisplayPath != tc.display {
			t.Errorf("ParseRepoURL(%q) = {%s %s %s %s}, want {%s %s %s %s}",
				tc.raw, ref.Provider, ref.Owner, ref.Repo, ref.DisplayPath,
				tc.provider, tc.owner, tc.repo, tc.display)
		}
	}
}

func TestSelectBestAsset(t *testing.T) {
	assets := []ReleaseAsset{
		{Name: "checksums.txt", DownloadURL: "https://example.com/checksums.txt"},
		{Name: "Conductor_0.2.13.zip", DownloadURL: "https://example.com/Conductor_0.2.13.zip"},
		{Name: "conductor-v0.2.13-source.zip", DownloadURL: "https://example.com/src.zip", IsSourceZip: true},
	}

	best := SelectBestAsset(assets, "")
	if best == nil || best.Name != "Conductor_0.2.13.zip" {
		t.Fatalf("expected Conductor_0.2.13.zip, got %+v", best)
	}

	filtered := SelectBestAsset(assets, "*source*")
	if filtered == nil || filtered.Name != "conductor-v0.2.13-source.zip" {
		t.Fatalf("expected source zip with filter, got %+v", filtered)
	}
}

func TestBuildGitHubModQuery(t *testing.T) {
	if got := BuildGitHubModQuery("", "all"); got != "railroader mod" {
		t.Errorf("empty all query = %q", got)
	}
	if got := BuildGitHubModQuery("passenger", "all"); got != "railroader mod passenger" {
		t.Errorf("keyword all query = %q", got)
	}
	if got := BuildGitHubModQuery("railroader conductor", "all"); got != "railroader conductor" {
		t.Errorf("avoid duplicate railroader = %q", got)
	}
	if got := BuildGitHubModQuery("", "topic"); got != "topic:railroader-mod OR topic:railroader" {
		t.Errorf("topic query = %q", got)
	}
	if got := BuildGitHubModQuery("whittier", "mow"); got != `railroader ("0.6" OR "MoW" OR "Maintenance of Way") whittier` {
		t.Errorf("mow query = %q", got)
	}
}

func TestIsDiscoverResultRelevant(t *testing.T) {
	cases := []struct {
		name string
		item SearchResult
		want bool
	}{
		{
			name: "real railroader mod",
			item: SearchResult{FullName: "jamesplotts/brakeman", Description: "Railroader mod: a brakeman on the radio"},
			want: true,
		},
		{
			name: "railroader in repo name only",
			item: SearchResult{FullName: "SgtMoloch/RailroaderNativeModSettings", Description: ""},
			want: true,
		},
		{
			name: "railroader topic only",
			item: SearchResult{FullName: "someone/cool-ui", Description: "Better HUD", Topics: []string{"railroader"}},
			want: true,
		},
		{
			name: "explicitly hidden legacy catalog",
			item: SearchResult{FullName: "jamesplotts/railroader-mods", Description: "Open-source Railroader 0.6+ mods catalog"},
			want: false,
		},
		{
			name: "minecraft Swe-Signal",
			item: SearchResult{FullName: "VenomiXeD/Swe-Signal", Description: "A mod for Minecraft Forge, 1.20.1 & 1.21.1 that adds interactive animated Signals"},
			want: false,
		},
		{
			name: "derail valley",
			item: SearchResult{FullName: "Specter242/DVRailroadContracts", Description: "Railroad Contracts for Derail Valley's stock map"},
			want: false,
		},
		{
			name: "garrys mod",
			item: SearchResult{FullName: "SirMetaladon/railmancer", Description: "Python script for railroad route VMF's for use in Garry's Mod"},
			want: false,
		},
		{
			name: "project zomboid railroader mod",
			item: SearchResult{FullName: "EthereumWorks/railroader-translations", Description: "Translations for Railroader, a working railroad for Project Zomboid B42", Topics: []string{"project-zomboid"}},
			want: false,
		},
		{
			name: "model railroad hardware",
			item: SearchResult{FullName: "gar-codespace/Model_Railroad_Lighting_Interface-MRLI-", Description: "Granular control of model railroad or diorama lighting."},
			want: false,
		},
		{
			name: "railroads online",
			item: SearchResult{FullName: "Railroads-Online-Modding/RROML", Description: "Mod loader for Railroads Online"},
			want: false,
		},
	}

	for _, tc := range cases {
		if got := IsDiscoverResultRelevant(tc.item); got != tc.want {
			t.Errorf("%s (%s): got %v, want %v", tc.name, tc.item.FullName, got, tc.want)
		}
	}
}

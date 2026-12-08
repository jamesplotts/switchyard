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

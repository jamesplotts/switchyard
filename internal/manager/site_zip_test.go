package manager

import (
	"testing"
	"time"

	"switchyard/internal/installer"
)

func TestSiteZipMatching(t *testing.T) {
	if siteRepoKey("https://github.com/JamesPlotts/Cruisin.git/") != siteRepoKey("http://www.github.com/jamesplotts/cruisin") {
		t.Fatal("repo URLs should match regardless of case, scheme, www, .git and trailing slash")
	}
	if normVersion("v0.2.8") != normVersion("0.2.8") {
		t.Fatal("v prefix should not matter")
	}
	if !installer.IsSiteURL("https://railroadermods.com/api/v1/download/12") || installer.IsSiteURL("https://github.com/x/y/releases/download/v1/a.zip") {
		t.Fatal("IsSiteURL")
	}
	siteZips.mu.Lock()
	siteZips.byRepo = map[string]siteZip{siteRepoKey("https://github.com/jamesplotts/cruisin"): {version: "0.2.8", url: "https://railroadermods.com/api/v1/download/330"}}
	siteZips.at = time.Now()
	siteZips.mu.Unlock()
	if got := siteZipFor(nil, "https://github.com/jamesplotts/cruisin", "v0.2.8"); got == "" {
		t.Fatal("same version should use the site copy")
	}
	if got := siteZipFor(nil, "https://github.com/jamesplotts/cruisin", "v0.2.9"); got != "" {
		t.Fatal("a different version must not use the site copy")
	}
}

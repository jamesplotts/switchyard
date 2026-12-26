package manager

import (
	"testing"

	"switchyard/internal/config"
	"switchyard/internal/forge"
)

func TestMatchesSiteQuery(t *testing.T) {
	quickTab := config.SiteMod{
		Slug:       "quicktab",
		Identifier: "jamesplotts/quicktab",
		Title:      "Quick Tab",
		Tagline:    "Right-click a car and open its window straight on the tab you came for.",
		Repo:       "https://github.com/jamesplotts/quicktab",
	}

	for _, q := range []string{"", "quicktab", "Quick Tab", "quick tab", "right-click", "jamesplotts/quicktab"} {
		if !matchesSiteQuery(quickTab, q) {
			t.Errorf("expected matchesSiteQuery(quickTab, %q) == true", q)
		}
	}
	if matchesSiteQuery(quickTab, "locomotive horn") {
		t.Errorf("expected matchesSiteQuery(quickTab, 'locomotive horn') == false")
	}
}

func TestMergeSiteDiscoverResults(t *testing.T) {
	resp := &forge.SearchResponse{
		TotalCount: 1,
		Page:       1,
		PerPage:    24,
		Items: []forge.SearchResult{
			{
				FullName:    "jamesplotts/conductor",
				Owner:       "jamesplotts",
				Name:        "conductor",
				HTMLURL:     "https://github.com/jamesplotts/conductor",
				Description: "",
			},
		},
	}

	siteItems := []forge.SearchResult{
		{
			FullName:    "jamesplotts/conductor",
			Owner:       "jamesplotts",
			Name:        "Conductor",
			HTMLURL:     "https://github.com/jamesplotts/conductor",
			Description: "Passenger train automation",
			Topics:      []string{"railroadermods.com"},
		},
		{
			FullName:    "jamesplotts/quicktab",
			Owner:       "jamesplotts",
			Name:        "Quick Tab",
			HTMLURL:     "https://github.com/jamesplotts/quicktab",
			Description: "Right-click a car and open its window straight on the tab you came for.",
			Topics:      []string{"railroadermods.com"},
		},
	}

	mergeSiteDiscoverResults(resp, siteItems, true)

	if len(resp.Items) != 2 {
		t.Fatalf("expected 2 merged items, got %d", len(resp.Items))
	}
	// Missing site item (Quick Tab) should be prepended when query is non-empty.
	if resp.Items[0].FullName != "jamesplotts/quicktab" {
		t.Errorf("expected quicktab first, got %s", resp.Items[0].FullName)
	}
	// Existing GitHub item should get its empty description enriched and railroadermods.com topic added.
	if resp.Items[1].Description != "Passenger train automation" {
		t.Errorf("expected conductor description enriched, got %q", resp.Items[1].Description)
	}
	if len(resp.Items[1].Topics) == 0 || resp.Items[1].Topics[0] != "railroadermods.com" {
		t.Errorf("expected railroadermods.com topic on conductor, got %v", resp.Items[1].Topics)
	}
}

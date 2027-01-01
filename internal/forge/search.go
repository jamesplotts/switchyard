package forge

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// SearchResult describes a GitHub repository or external directory link returned by Discovery or Dependency search.
type SearchResult struct {
	FullName          string   `json:"fullName"`
	Owner             string   `json:"owner"`
	Name              string   `json:"name"`
	HTMLURL           string   `json:"htmlUrl"`
	Description       string   `json:"description,omitempty"`
	Stars             int      `json:"stargazersCount"`
	UpdatedAt         string   `json:"updatedAt,omitempty"`
	PushedAt          string   `json:"pushedAt,omitempty"`
	Language          string   `json:"language,omitempty"`
	Topics            []string `json:"topics,omitempty"`
	Archived          bool     `json:"archived,omitempty"`
	MatchPath         string   `json:"matchPath,omitempty"`
	ExternalOnly      bool     `json:"externalOnly,omitempty"`
	Category          string   `json:"category,omitempty"`
	Identifier        string   `json:"identifier,omitempty"`
	AlreadyRegistered bool     `json:"alreadyRegistered"`
	RegisteredModID   string   `json:"registeredModId,omitempty"`
}

// SearchResponse holds paginated GitHub search results.
type SearchResponse struct {
	TotalCount     int            `json:"totalCount"`
	Page           int            `json:"page"`
	PerPage        int            `json:"perPage"`
	Query          string         `json:"query"`
	UsedCodeSearch bool           `json:"usedCodeSearch,omitempty"`
	Items          []SearchResult `json:"items"`
}

type ghRepoSearchResp struct {
	TotalCount int `json:"total_count"`
	Items      []struct {
		FullName        string   `json:"full_name"`
		Name            string   `json:"name"`
		HTMLURL         string   `json:"html_url"`
		Description     string   `json:"description"`
		StargazersCount int      `json:"stargazers_count"`
		UpdatedAt       string   `json:"updated_at"`
		PushedAt        string   `json:"pushed_at"`
		Language        string   `json:"language"`
		Topics          []string `json:"topics"`
		Archived        bool     `json:"archived"`
		Owner           struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"items"`
}

type ghCodeSearchResp struct {
	TotalCount int `json:"total_count"`
	Items      []struct {
		Path       string `json:"path"`
		Repository struct {
			FullName    string `json:"full_name"`
			Name        string `json:"name"`
			HTMLURL     string `json:"html_url"`
			Description string `json:"description"`
			Owner       struct {
				Login string `json:"login"`
			} `json:"owner"`
		} `json:"repository"`
	} `json:"items"`
}

// mowCutoffDate is the earliest push date for Railroader 0.6 (Maintenance of Way / native mod loader)
// repositories; pre-0.6 Railloader/StrangeCustoms/UMM repos abandoned before this date cannot run on 0.6+.
const mowCutoffDate = "2026-10-15"

// BuildGitHubModQuery constructs a GitHub repository search query string for Railroader mods.
func BuildGitHubModQuery(keyword, mode string) string {
	kw := strings.TrimSpace(keyword)
	low := strings.ToLower(kw)

	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "mow":
		// Avoid parenthesized OR groups, which break qualifiers like pushed:>= in GitHub repo search.
		qualifiers := "pushed:>=" + mowCutoffDate + " archived:false"
		if kw == "" {
			return "railroader mod " + qualifiers
		}
		if strings.Contains(low, "railroader") {
			return kw + " " + qualifiers
		}
		return "railroader mod " + kw + " " + qualifiers
	case "topic":
		base := "topic:railroader-mod OR topic:railroader"
		if kw == "" {
			return base
		}
		return "(" + base + ") " + kw
	default: // "all"
		if kw == "" {
			return "railroader mod"
		}
		if strings.Contains(low, "railroader") {
			return kw
		}
		return "railroader mod " + kw
	}
}

// hiddenDiscoverRepos are repositories explicitly excluded from Discover results.
var hiddenDiscoverRepos = map[string]bool{
	"jamesplotts/railroader-mods": true,
}

// irrelevantDiscoverTerms identify repositories for other games or physical model
// railroading that GitHub matches because it stems "railroader" to "railroad".
var irrelevantDiscoverTerms = []string{
	"minecraft", "forge-mod", "fabricmc", "neoforge", "immersive railroading", "create: steam",
	"derail valley", "railroads online", "garry's mod", "garrys mod", "gmod",
	"project zomboid", "projectzomboid", "pz-mod", "railroad tycoon",
	"factorio", "satisfactory", "rimworld", "stardew", "cities: skylines",
	"transport fever", "train sim world", "openrails", "trainz", "roblox",
	"stormworks", "beamng", "farming simulator", "euro truck", "american truck", "openttd",
	"model railroad", "model-railroad", "model railway", "model-railway",
	"modeltrain", "model-trains", "dcc-ex", "loconet", "marklin", "jmri",
	"esphome", "arduino", "diorama", "hobbyist supply",
}

// railroaderPositiveTerms confirm a GitHub repo is actually for the Railroader game
// (rather than matching stemmed "railroad" / "railroading").
var railroaderPositiveTerms = []string{
	"railroader", "railloader", "strangecustoms", "strange customs",
}

// IsDiscoverResultRelevant reports whether a GitHub repository search hit belongs in
// Switchyard's Discover tab (filtering out explicitly hidden repos and non-Railroader
// projects matched via GitHub's "railroad" stemming).
func IsDiscoverResultRelevant(it SearchResult) bool {
	fn := strings.ToLower(strings.TrimSpace(it.FullName))
	if hiddenDiscoverRepos[fn] {
		return false
	}
	var b strings.Builder
	b.WriteString(fn)
	b.WriteByte(' ')
	b.WriteString(strings.ToLower(it.Description))
	for _, topic := range it.Topics {
		b.WriteByte(' ')
		b.WriteString(strings.ToLower(topic))
	}
	hay := b.String()
	for _, bad := range irrelevantDiscoverTerms {
		if strings.Contains(hay, bad) {
			return false
		}
	}
	for _, good := range railroaderPositiveTerms {
		if strings.Contains(hay, good) {
			return true
		}
	}
	return false
}

// legacyPreMoWTerms identify repositories explicitly targeting pre-0.6 loaders or marked defunct.
var legacyPreMoWTerms = []string{
	"railloader", "strangecustoms", "strange customs", "defunct", "deprecated", "discontinued",
}

// mowExplicitTerms confirm a repository explicitly targets Railroader 0.6 / MoW.
var mowExplicitTerms = []string{
	"0.6", "mow", "maintenance of way", "native mod", "built-in mod",
}

// IsMoWDiscoverResult reports whether a relevant Discover hit is compatible with the
// Railroader 0.6 / MoW filter (excluding archived repos, pre-0.6 repos pushed before
// mowCutoffDate, and explicitly legacy/defunct Railloader/StrangeCustoms-only repos).
func IsMoWDiscoverResult(it SearchResult) bool {
	if it.Archived {
		return false
	}
	if p := strings.TrimSpace(it.PushedAt); p != "" {
		if len(p) >= len(mowCutoffDate) && p[:len(mowCutoffDate)] < mowCutoffDate {
			return false
		}
	}
	hay := strings.ToLower(it.FullName + " " + it.Description + " " + strings.Join(it.Topics, " "))
	for _, legacy := range legacyPreMoWTerms {
		if strings.Contains(hay, legacy) {
			for _, mow := range mowExplicitTerms {
				if strings.Contains(hay, mow) {
					return true
				}
			}
			return false
		}
	}
	return true
}

// SearchGitHubMods queries GitHub's official Repository Search API for Railroader mod repos.
// Works unauthenticated (10 req/min) or authenticated with a GitHub token (30 req/min).
func SearchGitHubMods(ctx context.Context, keyword, mode, sortBy string, page int, token string) (*SearchResponse, error) {
	if page < 1 {
		page = 1
	}
	const perPage = 24
	isMoW := strings.EqualFold(strings.TrimSpace(mode), "mow")
	q := BuildGitHubModQuery(keyword, mode)

	params := url.Values{}
	params.Set("q", q)
	params.Set("per_page", fmt.Sprintf("%d", perPage))
	params.Set("page", fmt.Sprintf("%d", page))
	switch strings.ToLower(strings.TrimSpace(sortBy)) {
	case "updated":
		params.Set("sort", "updated")
		params.Set("order", "desc")
	case "stars":
		params.Set("sort", "stars")
		params.Set("order", "desc")
	default:
		// GitHub default best-match relevance
	}

	endpoint := "https://api.github.com/search/repositories?" + params.Encode()
	req, err := newGitHubReq(endpoint, token)
	if err != nil {
		return nil, err
	}

	var raw ghRepoSearchResp
	if _, err := doJSON(ctx, req, &raw, true); err != nil {
		return nil, err
	}

	items := make([]SearchResult, 0, len(raw.Items))
	for _, it := range raw.Items {
		sr := SearchResult{
			FullName:    it.FullName,
			Owner:       it.Owner.Login,
			Name:        it.Name,
			HTMLURL:     it.HTMLURL,
			Description: it.Description,
			Stars:       it.StargazersCount,
			UpdatedAt:   it.UpdatedAt,
			PushedAt:    it.PushedAt,
			Language:    it.Language,
			Topics:      it.Topics,
			Archived:    it.Archived,
		}
		if !IsDiscoverResultRelevant(sr) {
			continue
		}
		if isMoW && !IsMoWDiscoverResult(sr) {
			continue
		}
		items = append(items, sr)
	}

	return &SearchResponse{
		TotalCount: raw.TotalCount,
		Page:       page,
		PerPage:    perPage,
		Query:      q,
		Items:      items,
	}, nil
}

// SearchGitHubDependency looks up a Railroader mod identifier (e.g. "jamesplotts/conductor" or "bmr/east-whittier-yard")
// on GitHub. When a GitHub token is available, it first uses Code Search for Info.json containing the exact identifier,
// then falls back to public Repository Search.
func SearchGitHubDependency(ctx context.Context, identifier, token string) (*SearchResponse, error) {
	id := strings.TrimSpace(identifier)
	if id == "" {
		return nil, fmt.Errorf("dependency identifier is required")
	}

	// 1. If authenticated, Code Search can pinpoint the exact Info.json declaring this identifier.
	if strings.TrimSpace(token) != "" {
		q := fmt.Sprintf(`filename:Info.json "%s"`, strings.ReplaceAll(id, `"`, ""))
		params := url.Values{}
		params.Set("q", q)
		params.Set("per_page", "12")
		req, err := newGitHubReq("https://api.github.com/search/code?"+params.Encode(), token)
		if err == nil {
			var raw ghCodeSearchResp
			if _, err := doJSON(ctx, req, &raw, true); err == nil && len(raw.Items) > 0 {
				seen := map[string]bool{}
				items := make([]SearchResult, 0, len(raw.Items))
				for _, it := range raw.Items {
					key := strings.ToLower(it.Repository.FullName)
					if seen[key] || hiddenDiscoverRepos[key] {
						continue
					}
					seen[key] = true
					items = append(items, SearchResult{
						FullName:    it.Repository.FullName,
						Owner:       it.Repository.Owner.Login,
						Name:        it.Repository.Name,
						HTMLURL:     it.Repository.HTMLURL,
						Description: it.Repository.Description,
						MatchPath:   it.Path,
					})
				}
				return &SearchResponse{
					TotalCount:     len(items),
					Page:           1,
					PerPage:        12,
					Query:          q,
					UsedCodeSearch: true,
					Items:          items,
				}, nil
			}
		}
	}

	// 2. Public fallback: convert "author/mod-slug" into clean keywords for Repository Search.
	cleaned := strings.NewReplacer("/", " ", "-", " ", "_", " ", ".", " ").Replace(id)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	return SearchGitHubMods(ctx, cleaned, "all", "best", 1, token)
}

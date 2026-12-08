package forge

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// SearchResult describes a GitHub repository returned by Discovery or Dependency search.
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

// BuildGitHubModQuery constructs a GitHub repository search query string for Railroader mods.
func BuildGitHubModQuery(keyword, mode string) string {
	kw := strings.TrimSpace(keyword)
	low := strings.ToLower(kw)

	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "mow":
		base := `railroader ("0.6" OR "MoW" OR "Maintenance of Way")`
		if kw == "" {
			return base + " mod"
		}
		if strings.Contains(low, "railroader") {
			return kw + ` ("0.6" OR "MoW")`
		}
		return base + " " + kw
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

// SearchGitHubMods queries GitHub's official Repository Search API for Railroader mod repos.
// Works unauthenticated (10 req/min) or authenticated with a GitHub token (30 req/min).
func SearchGitHubMods(ctx context.Context, keyword, mode, sortBy string, page int, token string) (*SearchResponse, error) {
	if page < 1 {
		page = 1
	}
	const perPage = 24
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
		items = append(items, SearchResult{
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
		})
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
					if seen[key] {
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

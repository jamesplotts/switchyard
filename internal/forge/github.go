package forge

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

type ghRepo struct {
	Description   string `json:"description"`
	DefaultBranch string `json:"default_branch"`
	HTMLURL       string `json:"html_url"`
}

type ghAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
	URL                string `json:"url"`
}

type ghRelease struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt string    `json:"published_at"`
	HTMLURL     string    `json:"html_url"`
	ZipballURL  string    `json:"zipball_url"`
	Assets      []ghAsset `json:"assets"`
}

type ghTag struct {
	Name       string `json:"name"`
	ZipballURL string `json:"zipball_url"`
	Commit     struct {
		SHA string `json:"sha"`
	} `json:"commit"`
}

type ghCommit struct {
	SHA     string `json:"sha"`
	HTMLURL string `json:"html_url"`
	Commit  struct {
		Message   string `json:"message"`
		Committer struct {
			Date string `json:"date"`
		} `json:"committer"`
	} `json:"commit"`
}

func newGitHubReq(urlStr, token string) (*http.Request, error) {
	req, err := http.NewRequest("GET", urlStr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	}
	return req, nil
}

func fetchGitHub(ctx context.Context, ref RepoRef, opts Options) (*ReleaseInfo, error) {
	apiBase := "https://api.github.com"
	if ref.Host != "github.com" && ref.Host != "www.github.com" {
		apiBase = fmt.Sprintf("%s://%s/api/v3", ref.Scheme, ref.Host)
	}

	// 1. If tracking a branch directly, skip releases and inspect branch HEAD.
	if opts.Channel == ChannelBranch {
		return fetchGitHubBranch(ctx, apiBase, ref, opts)
	}

	// 2. Fetch releases list (up to 15) so we can filter drafts & prereleases cleanly.
	relURL := fmt.Sprintf("%s/repos/%s/%s/releases?per_page=15", apiBase, ref.Owner, ref.Repo)
	req, err := newGitHubReq(relURL, opts.GitHubToken)
	if err != nil {
		return nil, err
	}
	var releases []ghRelease
	status, err := doJSON(ctx, req, &releases, true)
	if err != nil {
		if IsRateLimit(err) && apiBase == "https://api.github.com" && opts.Channel != ChannelPrerelease {
			if rel, webErr := fetchGitHubWeb(ctx, ref, opts); webErr == nil {
				return rel, nil
			}
		}
		if status == 404 {
			return nil, fmt.Errorf("GitHub repository %s not found (if private, add a GitHub Token in Settings)", ref.DisplayPath)
		}
		return nil, err
	}

	var chosen *ghRelease
	for i := range releases {
		r := &releases[i]
		if r.Draft {
			continue
		}
		if r.Prerelease && opts.Channel != ChannelPrerelease {
			continue
		}
		chosen = r
		break
	}

	if chosen != nil {
		allAssets := make([]ReleaseAsset, 0, len(chosen.Assets)+1)
		for _, a := range chosen.Assets {
			allAssets = append(allAssets, ReleaseAsset{
				Name:        a.Name,
				Size:        a.Size,
				DownloadURL: a.BrowserDownloadURL,
				IsSourceZip: false,
			})
		}
		// Add tag archive zip as fallback asset.
		sourceURL := chosen.ZipballURL
		if sourceURL == "" {
			sourceURL = fmt.Sprintf("%s/archive/refs/tags/%s.zip", ref.CanonicalURL, chosen.TagName)
		}
		allAssets = append(allAssets, ReleaseAsset{
			Name:        fmt.Sprintf("%s-%s-source.zip", ref.Repo, chosen.TagName),
			Size:        0,
			DownloadURL: sourceURL,
			IsSourceZip: true,
		})

		best := SelectBestAsset(allAssets, opts.AssetFilter)
		return &ReleaseInfo{
			Repo:         ref,
			Version:      chosen.TagName,
			ReleaseName:  chosen.Name,
			ReleaseURL:   chosen.HTMLURL,
			Notes:        chosen.Body,
			PublishedAt:  chosen.PublishedAt,
			IsPrerelease: chosen.Prerelease,
			Asset:        best,
			AllAssets:    allAssets,
		}, nil
	}

	// 3. No GitHub Releases published — fall back to tags.
	tagsURL := fmt.Sprintf("%s/repos/%s/%s/tags?per_page=10", apiBase, ref.Owner, ref.Repo)
	tagReq, err := newGitHubReq(tagsURL, opts.GitHubToken)
	if err == nil {
		var tags []ghTag
		if _, err := doJSON(ctx, tagReq, &tags, true); err == nil && len(tags) > 0 {
			t := tags[0]
			dl := t.ZipballURL
			if dl == "" {
				dl = fmt.Sprintf("%s/archive/refs/tags/%s.zip", ref.CanonicalURL, t.Name)
			}
			asset := ReleaseAsset{
				Name:        fmt.Sprintf("%s-%s.zip", ref.Repo, t.Name),
				DownloadURL: dl,
				IsSourceZip: true,
			}
			return &ReleaseInfo{
				Repo:        ref,
				Version:     t.Name,
				ReleaseName: "Tag " + t.Name,
				ReleaseURL:  fmt.Sprintf("%s/releases/tag/%s", ref.CanonicalURL, t.Name),
				Asset:       &asset,
				AllAssets:   []ReleaseAsset{asset},
			}, nil
		}
	}

	// 4. No releases or tags — fall back to default branch HEAD archive.
	return fetchGitHubBranch(ctx, apiBase, ref, opts)
}

func fetchGitHubBranch(ctx context.Context, apiBase string, ref RepoRef, opts Options) (*ReleaseInfo, error) {
	branch := strings.TrimSpace(opts.Branch)
	var repoMeta ghRepo
	metaURL := fmt.Sprintf("%s/repos/%s/%s", apiBase, ref.Owner, ref.Repo)
	req, err := newGitHubReq(metaURL, opts.GitHubToken)
	if err != nil {
		return nil, err
	}
	if _, err := doJSON(ctx, req, &repoMeta, true); err != nil {
		return nil, err
	}
	if branch == "" {
		branch = repoMeta.DefaultBranch
		if branch == "" {
			branch = "main"
		}
	}

	commitURL := fmt.Sprintf("%s/repos/%s/%s/commits/%s", apiBase, ref.Owner, ref.Repo, branch)
	cReq, err := newGitHubReq(commitURL, opts.GitHubToken)
	if err != nil {
		return nil, err
	}
	var commit ghCommit
	if _, err := doJSON(ctx, cReq, &commit, true); err != nil {
		return nil, err
	}

	shortSHA := commit.SHA
	if len(shortSHA) > 7 {
		shortSHA = shortSHA[:7]
	}
	dl := fmt.Sprintf("%s/repos/%s/%s/zipball/%s", apiBase, ref.Owner, ref.Repo, commit.SHA)
	asset := ReleaseAsset{
		Name:        fmt.Sprintf("%s-%s-%s.zip", ref.Repo, branch, shortSHA),
		DownloadURL: dl,
		IsSourceZip: true,
	}
	return &ReleaseInfo{
		Repo:            ref,
		Version:         fmt.Sprintf("%s@%s", branch, shortSHA),
		ReleaseName:     fmt.Sprintf("Branch %s (%s)", branch, shortSHA),
		ReleaseURL:      commit.HTMLURL,
		Notes:           commit.Commit.Message,
		PublishedAt:     commit.Commit.Committer.Date,
		DefaultBranch:   repoMeta.DefaultBranch,
		RepoDescription: repoMeta.Description,
		Asset:           &asset,
		AllAssets:       []ReleaseAsset{asset},
	}, nil
}

// fetchGitHubWeb finds the latest release through github.com itself rather than the API, for when
// the API's hourly limit is used up: /releases/latest redirects to the newest release's tag, and
// /releases/expanded_assets/<tag> lists its downloads. Neither counts against the API limit.
func fetchGitHubWeb(ctx context.Context, ref RepoRef, opts Options) (*ReleaseInfo, error) {
	base := fmt.Sprintf("https://github.com/%s/%s", ref.Owner, ref.Repo)
	noFollow := &http.Client{
		Timeout:       httpClient.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, "HEAD", base+"/releases/latest", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Switchyard-Railroader-ModManager/1.0")
	resp, err := noFollow.Do(req)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	i := strings.Index(loc, "/releases/tag/")
	if resp.StatusCode/100 != 3 || i < 0 {
		return nil, fmt.Errorf("no latest release on github.com")
	}
	tag, err := url.PathUnescape(loc[i+len("/releases/tag/"):])
	if err != nil || tag == "" {
		return nil, fmt.Errorf("bad release redirect %q", loc)
	}

	areq, err := http.NewRequestWithContext(ctx, "GET", base+"/releases/expanded_assets/"+url.PathEscape(tag), nil)
	if err != nil {
		return nil, err
	}
	areq.Header.Set("User-Agent", "Switchyard-Railroader-ModManager/1.0")
	aresp, err := httpClient.Do(areq)
	if err != nil {
		return nil, err
	}
	defer aresp.Body.Close()
	if aresp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d listing release assets", aresp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(aresp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	prefix := fmt.Sprintf("/%s/%s/releases/download/", ref.Owner, ref.Repo)
	seen := map[string]bool{}
	var assets []ReleaseAsset
	for _, m := range webAssetHref.FindAllStringSubmatch(string(body), -1) {
		href := html.UnescapeString(m[1])
		if !strings.HasPrefix(strings.ToLower(href), strings.ToLower(prefix)) || seen[href] {
			continue
		}
		seen[href] = true
		name, _ := url.PathUnescape(href[strings.LastIndex(href, "/")+1:])
		assets = append(assets, ReleaseAsset{Name: name, DownloadURL: "https://github.com" + href})
	}
	assets = append(assets, ReleaseAsset{
		Name:        fmt.Sprintf("%s-%s-source.zip", ref.Repo, tag),
		DownloadURL: fmt.Sprintf("%s/archive/refs/tags/%s.zip", ref.CanonicalURL, tag),
		IsSourceZip: true,
	})
	return &ReleaseInfo{
		Repo:        ref,
		Version:     tag,
		ReleaseName: tag,
		ReleaseURL:  base + "/releases/tag/" + url.PathEscape(tag),
		Asset:       SelectBestAsset(assets, opts.AssetFilter),
		AllAssets:   assets,
	}, nil
}

var webAssetHref = regexp.MustCompile(`href="([^"]*/releases/download/[^"]*)"`)

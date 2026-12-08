package forge

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

type gtRepo struct {
	Description   string `json:"description"`
	DefaultBranch string `json:"default_branch"`
	HTMLURL       string `json:"html_url"`
}

type gtRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	Body        string `json:"body"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	PublishedAt string `json:"published_at"`
	HTMLURL     string `json:"html_url"`
	ZipballURL  string `json:"zipball_url"`
	Assets      []struct {
		Name               string `json:"name"`
		Size               int64  `json:"size"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

type gtTag struct {
	Name       string `json:"name"`
	ZipballURL string `json:"zipball_url"`
}

type gtBranch struct {
	Name   string `json:"name"`
	Commit struct {
		ID        string `json:"id"`
		Message   string `json:"message"`
		Timestamp string `json:"timestamp"`
		URL       string `json:"url"`
	} `json:"commit"`
}

func newGiteaReq(urlStr, token string) (*http.Request, error) {
	req, err := http.NewRequest("GET", urlStr, nil)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "token "+strings.TrimSpace(token))
	}
	return req, nil
}

func fetchGitea(ctx context.Context, ref RepoRef, opts Options) (*ReleaseInfo, error) {
	apiBase := fmt.Sprintf("%s://%s/api/v1/repos/%s/%s", ref.Scheme, ref.Host, ref.Owner, ref.Repo)

	if opts.Channel == ChannelBranch {
		return fetchGiteaBranch(ctx, apiBase, ref, opts)
	}

	req, err := newGiteaReq(apiBase+"/releases?limit=15", opts.GiteaToken)
	if err != nil {
		return nil, err
	}
	var releases []gtRelease
	status, err := doJSON(ctx, req, &releases, false)
	if err != nil {
		if status == 404 {
			return nil, fmt.Errorf("Gitea/Codeberg repository %s not found", ref.DisplayPath)
		}
		return nil, err
	}

	var chosen *gtRelease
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
		assets := make([]ReleaseAsset, 0, len(chosen.Assets)+1)
		for _, a := range chosen.Assets {
			assets = append(assets, ReleaseAsset{
				Name:        a.Name,
				Size:        a.Size,
				DownloadURL: a.BrowserDownloadURL,
				IsSourceZip: false,
			})
		}
		zipURL := chosen.ZipballURL
		if zipURL == "" {
			zipURL = fmt.Sprintf("%s/archive/%s.zip", ref.CanonicalURL, chosen.TagName)
		}
		assets = append(assets, ReleaseAsset{
			Name:        fmt.Sprintf("%s-%s-source.zip", ref.Repo, chosen.TagName),
			DownloadURL: zipURL,
			IsSourceZip: true,
		})
		best := SelectBestAsset(assets, opts.AssetFilter)
		return &ReleaseInfo{
			Repo:         ref,
			Version:      chosen.TagName,
			ReleaseName:  chosen.Name,
			ReleaseURL:   chosen.HTMLURL,
			Notes:        chosen.Body,
			PublishedAt:  chosen.PublishedAt,
			IsPrerelease: chosen.Prerelease,
			Asset:        best,
			AllAssets:    assets,
		}, nil
	}

	// Fallback to tags.
	tReq, err := newGiteaReq(apiBase+"/tags?limit=10", opts.GiteaToken)
	if err == nil {
		var tags []gtTag
		if _, err := doJSON(ctx, tReq, &tags, false); err == nil && len(tags) > 0 {
			t := tags[0]
			dl := t.ZipballURL
			if dl == "" {
				dl = fmt.Sprintf("%s/archive/%s.zip", ref.CanonicalURL, t.Name)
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

	return fetchGiteaBranch(ctx, apiBase, ref, opts)
}

func fetchGiteaBranch(ctx context.Context, apiBase string, ref RepoRef, opts Options) (*ReleaseInfo, error) {
	var repo gtRepo
	req, err := newGiteaReq(apiBase, opts.GiteaToken)
	if err != nil {
		return nil, err
	}
	if _, err := doJSON(ctx, req, &repo, false); err != nil {
		return nil, err
	}
	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		branch = repo.DefaultBranch
		if branch == "" {
			branch = "main"
		}
	}

	bReq, err := newGiteaReq(apiBase+"/branches/"+branch, opts.GiteaToken)
	if err != nil {
		return nil, err
	}
	var br gtBranch
	if _, err := doJSON(ctx, bReq, &br, false); err != nil {
		return nil, err
	}
	short := br.Commit.ID
	if len(short) > 7 {
		short = short[:7]
	}
	dl := fmt.Sprintf("%s/archive/%s.zip", ref.CanonicalURL, br.Commit.ID)
	asset := ReleaseAsset{
		Name:        fmt.Sprintf("%s-%s-%s.zip", ref.Repo, branch, short),
		DownloadURL: dl,
		IsSourceZip: true,
	}
	return &ReleaseInfo{
		Repo:            ref,
		Version:         fmt.Sprintf("%s@%s", branch, short),
		ReleaseName:     fmt.Sprintf("Branch %s (%s)", branch, short),
		ReleaseURL:      br.Commit.URL,
		Notes:           br.Commit.Message,
		PublishedAt:     br.Commit.Timestamp,
		DefaultBranch:   repo.DefaultBranch,
		RepoDescription: repo.Description,
		Asset:           &asset,
		AllAssets:       []ReleaseAsset{asset},
	}, nil
}

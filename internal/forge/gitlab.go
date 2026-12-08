package forge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
)

type glProject struct {
	Description   string `json:"description"`
	DefaultBranch string `json:"default_branch"`
	WebURL        string `json:"web_url"`
}

type glRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	Description string `json:"description"`
	ReleasedAt  string `json:"released_at"`
	Links       struct {
		Self string `json:"self"`
	} `json:"_links"`
	Assets struct {
		Sources []struct {
			Format string `json:"format"`
			URL    string `json:"url"`
		} `json:"sources"`
		Links []struct {
			Name           string `json:"name"`
			URL            string `json:"url"`
			DirectAssetURL string `json:"direct_asset_url"`
		} `json:"links"`
	} `json:"assets"`
}

type glTag struct {
	Name   string `json:"name"`
	Commit struct {
		ID            string `json:"id"`
		CommittedDate string `json:"committed_date"`
		Message       string `json:"message"`
	} `json:"commit"`
}

type glCommit struct {
	ID            string `json:"id"`
	ShortID       string `json:"short_id"`
	Message       string `json:"message"`
	CommittedDate string `json:"committed_date"`
	WebURL        string `json:"web_url"`
}

func newGitLabReq(urlStr, token string) (*http.Request, error) {
	req, err := http.NewRequest("GET", urlStr, nil)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(token) != "" {
		req.Header.Set("PRIVATE-TOKEN", strings.TrimSpace(token))
	}
	return req, nil
}

func fetchGitLab(ctx context.Context, ref RepoRef, opts Options) (*ReleaseInfo, error) {
	projectPath := url.PathEscape(ref.DisplayPath)
	apiBase := fmt.Sprintf("%s://%s/api/v4/projects/%s", ref.Scheme, ref.Host, projectPath)

	if opts.Channel == ChannelBranch {
		return fetchGitLabBranch(ctx, apiBase, ref, opts)
	}

	req, err := newGitLabReq(apiBase+"/releases?per_page=10", opts.GitLabToken)
	if err != nil {
		return nil, err
	}
	var releases []glRelease
	status, err := doJSON(ctx, req, &releases, false)
	if err != nil {
		if status == 404 {
			return nil, fmt.Errorf("GitLab repository %s not found (if private, add a GitLab Token in Settings)", ref.DisplayPath)
		}
		return nil, err
	}

	if len(releases) > 0 {
		r := releases[0]
		var assets []ReleaseAsset
		for _, l := range r.Assets.Links {
			dl := l.DirectAssetURL
			if dl == "" {
				dl = l.URL
			}
			name := l.Name
			if name == "" {
				name = path.Base(dl)
			}
			assets = append(assets, ReleaseAsset{
				Name:        name,
				DownloadURL: dl,
				IsSourceZip: false,
			})
		}
		for _, s := range r.Assets.Sources {
			if strings.EqualFold(s.Format, "zip") {
				assets = append(assets, ReleaseAsset{
					Name:        fmt.Sprintf("%s-%s-source.zip", ref.Repo, r.TagName),
					DownloadURL: s.URL,
					IsSourceZip: true,
				})
				break
			}
		}
		best := SelectBestAsset(assets, opts.AssetFilter)
		relURL := r.Links.Self
		if relURL == "" {
			relURL = fmt.Sprintf("%s/-/releases/%s", ref.CanonicalURL, r.TagName)
		}
		return &ReleaseInfo{
			Repo:        ref,
			Version:     r.TagName,
			ReleaseName: r.Name,
			ReleaseURL:  relURL,
			Notes:       r.Description,
			PublishedAt: r.ReleasedAt,
			Asset:       best,
			AllAssets:   assets,
		}, nil
	}

	// Fallback to GitLab tags.
	tagReq, err := newGitLabReq(apiBase+"/repository/tags?per_page=5", opts.GitLabToken)
	if err == nil {
		var tags []glTag
		if _, err := doJSON(ctx, tagReq, &tags, false); err == nil && len(tags) > 0 {
			t := tags[0]
			dl := fmt.Sprintf("%s/repository/archive.zip?sha=%s", apiBase, url.QueryEscape(t.Name))
			asset := ReleaseAsset{
				Name:        fmt.Sprintf("%s-%s.zip", ref.Repo, t.Name),
				DownloadURL: dl,
				IsSourceZip: true,
			}
			return &ReleaseInfo{
				Repo:        ref,
				Version:     t.Name,
				ReleaseName: "Tag " + t.Name,
				ReleaseURL:  fmt.Sprintf("%s/-/tags/%s", ref.CanonicalURL, t.Name),
				Notes:       t.Commit.Message,
				PublishedAt: t.Commit.CommittedDate,
				Asset:       &asset,
				AllAssets:   []ReleaseAsset{asset},
			}, nil
		}
	}

	return fetchGitLabBranch(ctx, apiBase, ref, opts)
}

func fetchGitLabBranch(ctx context.Context, apiBase string, ref RepoRef, opts Options) (*ReleaseInfo, error) {
	var proj glProject
	req, err := newGitLabReq(apiBase, opts.GitLabToken)
	if err != nil {
		return nil, err
	}
	if _, err := doJSON(ctx, req, &proj, false); err != nil {
		return nil, err
	}
	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		branch = proj.DefaultBranch
		if branch == "" {
			branch = "main"
		}
	}

	cReq, err := newGitLabReq(apiBase+"/repository/commits/"+url.PathEscape(branch), opts.GitLabToken)
	if err != nil {
		return nil, err
	}
	var commit glCommit
	if _, err := doJSON(ctx, cReq, &commit, false); err != nil {
		return nil, err
	}
	short := commit.ShortID
	if short == "" && len(commit.ID) >= 7 {
		short = commit.ID[:7]
	}
	dl := fmt.Sprintf("%s/repository/archive.zip?sha=%s", apiBase, url.QueryEscape(commit.ID))
	asset := ReleaseAsset{
		Name:        fmt.Sprintf("%s-%s-%s.zip", ref.Repo, branch, short),
		DownloadURL: dl,
		IsSourceZip: true,
	}
	return &ReleaseInfo{
		Repo:            ref,
		Version:         fmt.Sprintf("%s@%s", branch, short),
		ReleaseName:     fmt.Sprintf("Branch %s (%s)", branch, short),
		ReleaseURL:      commit.WebURL,
		Notes:           commit.Message,
		PublishedAt:     commit.CommittedDate,
		DefaultBranch:   proj.DefaultBranch,
		RepoDescription: proj.Description,
		Asset:           &asset,
		AllAssets:       []ReleaseAsset{asset},
	}, nil
}

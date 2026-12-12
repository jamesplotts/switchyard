package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Provider constants.
const (
	ProviderAuto   = "auto"
	ProviderGitHub = "github"
	ProviderGitLab = "gitlab"
	ProviderGitea  = "gitea"
	ProviderGit    = "git"
	ProviderLocal  = "local"
)

// Channel constants.
const (
	ChannelRelease    = "release"
	ChannelPrerelease = "prerelease"
	ChannelBranch     = "branch"
)

// RepoRef is a normalized parsed Git repository reference.
type RepoRef struct {
	Provider     string `json:"provider"`     // github, gitlab, gitea, git
	Scheme       string `json:"scheme"`       // https, http, ssh, file
	Host         string `json:"host"`         // github.com, gitlab.com, codeberg.org, ...
	Owner        string `json:"owner"`        // user or org (may include subgroups for GitLab)
	Repo         string `json:"repo"`         // repository name
	CloneURL     string `json:"cloneUrl"`     // canonical HTTPS/git URL
	CanonicalURL string `json:"canonicalUrl"` // human-facing web URL
	DisplayPath  string `json:"displayPath"`  // e.g. "jamesplotts/conductor"
}

// ReleaseAsset describes a downloadable file attached to a release.
type ReleaseAsset struct {
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	DownloadURL string `json:"downloadUrl"`
	IsSourceZip bool   `json:"isSourceZip"`
}

// ReleaseInfo describes the latest resolved version/release from a Git repository.
type ReleaseInfo struct {
	Repo            RepoRef        `json:"repo"`
	Version         string         `json:"version"`
	ReleaseName     string         `json:"releaseName,omitempty"`
	ReleaseURL      string         `json:"releaseUrl,omitempty"`
	Notes           string         `json:"notes,omitempty"`
	PublishedAt     string         `json:"publishedAt,omitempty"`
	IsPrerelease    bool           `json:"isPrerelease,omitempty"`
	DefaultBranch   string         `json:"defaultBranch,omitempty"`
	RepoDescription string         `json:"repoDescription,omitempty"`
	Asset           *ReleaseAsset  `json:"asset,omitempty"`
	AllAssets       []ReleaseAsset `json:"allAssets,omitempty"`
	GitRef          string         `json:"gitRef,omitempty"` // populated for generic git clone fallback
}

// Options controls release discovery and authentication.
type Options struct {
	Provider    string // auto, github, gitlab, gitea, git
	Channel     string // release, prerelease, branch
	Branch      string // optional branch name when channel == branch
	AssetFilter string // optional substring or glob to pick a specific zip asset
	GitHubToken string
	GitLabToken string
	GiteaToken  string
}

// RateLimitInfo tracks the latest GitHub API rate limit status.
type RateLimitInfo struct {
	Limit     int    `json:"limit"`
	Remaining int    `json:"remaining"`
	ResetAt   string `json:"resetAt,omitempty"`
}

var (
	rateMu     sync.RWMutex
	ghRate     RateLimitInfo
	httpClient = &http.Client{
		Timeout: 30 * time.Second,
	}
)

// GitHubRateLimit returns the last observed GitHub API rate limit header values.
func GitHubRateLimit() RateLimitInfo {
	rateMu.RLock()
	defer rateMu.RUnlock()
	return ghRate
}

func updateGitHubRateLimit(h http.Header) {
	lim := h.Get("X-RateLimit-Limit")
	rem := h.Get("X-RateLimit-Remaining")
	rst := h.Get("X-RateLimit-Reset")
	if lim == "" && rem == "" {
		return
	}
	var info RateLimitInfo
	fmt.Sscanf(lim, "%d", &info.Limit)
	fmt.Sscanf(rem, "%d", &info.Remaining)
	var unixSec int64
	if _, err := fmt.Sscanf(rst, "%d", &unixSec); err == nil && unixSec > 0 {
		info.ResetAt = time.Unix(unixSec, 0).UTC().Format(time.RFC3339)
	}
	rateMu.Lock()
	ghRate = info
	rateMu.Unlock()
}

var (
	sshScpRe    = regexp.MustCompile(`^(?:[^@]+@)?([^:/]+):(.+)$`)
	shorthandRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

// ParseRepoURL normalizes user-entered Git repo strings into a RepoRef.
// Accepts HTTPS URLs, SSH URLs (git@github.com:owner/repo.git), GitHub shorthand (owner/repo),
// release/tree subpaths (github.com/owner/repo/releases), GitLab nested groups, Codeberg/Gitea, and generic git URLs.
func ParseRepoURL(raw string, providerOverride string) (RepoRef, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return RepoRef{}, fmt.Errorf("repository URL is required")
	}

	providerOverride = strings.ToLower(strings.TrimSpace(providerOverride))
	if providerOverride == "" {
		providerOverride = ProviderAuto
	}

	// Handle local file:// or filesystem path for generic git repos.
	if strings.HasPrefix(s, "file://") || strings.HasPrefix(s, "/") {
		name := strings.TrimSuffix(filepath.Base(strings.TrimRight(s, "/")), ".git")
		if name == "" || name == "/" {
			name = "local-mod"
		}
		return RepoRef{
			Provider:     ProviderGit,
			Scheme:       "file",
			Host:         "local",
			Owner:        "local",
			Repo:         name,
			CloneURL:     s,
			CanonicalURL: s,
			DisplayPath:  name,
		}, nil
	}

	// Shorthand "owner/repo" -> GitHub.
	if shorthandRe.MatchString(s) && !strings.Contains(s, ":") {
		parts := strings.SplitN(s, "/", 2)
		repoName := strings.TrimSuffix(parts[1], ".git")
		owner := parts[0]
		prov := ProviderGitHub
		if providerOverride != ProviderAuto {
			prov = providerOverride
		}
		host := "github.com"
		if prov == ProviderGitLab {
			host = "gitlab.com"
		} else if prov == ProviderGitea {
			host = "codeberg.org"
		}
		return buildRepoRef(prov, "https", host, owner, repoName), nil
	}

	// SCP-style SSH URL: git@github.com:owner/repo.git
	if !strings.Contains(s, "://") {
		if m := sshScpRe.FindStringSubmatch(s); m != nil {
			host := strings.ToLower(strings.TrimSpace(m[1]))
			pathPart := strings.Trim(strings.TrimSpace(m[2]), "/")
			return parseHostAndPath("https", host, pathPart, s, providerOverride)
		}
		// Bare host/owner/repo without scheme (e.g. github.com/owner/repo)
		if strings.Contains(s, ".") && strings.Contains(s, "/") {
			s = "https://" + s
		}
	}

	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return RepoRef{}, fmt.Errorf("invalid repository URL: %q", raw)
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme == "ssh" || scheme == "git" || scheme == "git+ssh" {
		scheme = "https"
	}
	if scheme != "http" && scheme != "https" {
		scheme = "https"
	}

	host := strings.ToLower(u.Host)
	pathPart := strings.Trim(u.Path, "/")
	return parseHostAndPath(scheme, host, pathPart, s, providerOverride)
}

func parseHostAndPath(scheme, host, pathPart, rawURL, providerOverride string) (RepoRef, error) {
	if pathPart == "" {
		return RepoRef{}, fmt.Errorf("repository URL is missing owner/repo path: %q", rawURL)
	}
	segs := strings.Split(pathPart, "/")
	// Strip GitHub/GitLab/Gitea web UI suffixes like /releases, /tree/main, /blob/..., /-/releases
	cleaned := make([]string, 0, len(segs))
	for i, seg := range segs {
		if seg == "" {
			continue
		}
		if seg == "-" && i >= 2 {
			break
		}
		if i >= 2 && (seg == "releases" || seg == "tree" || seg == "blob" || seg == "tags" || seg == "commits" || seg == "issues" || seg == "pulls" || seg == "actions") {
			break
		}
		cleaned = append(cleaned, seg)
	}
	if len(cleaned) < 2 {
		return RepoRef{}, fmt.Errorf("repository URL must include owner and repo name: %q", rawURL)
	}

	prov := providerOverride
	if prov == "" || prov == ProviderAuto {
		prov = detectProvider(host)
	}

	// GitHub and Gitea always use owner/repo (first 2 segments).
	// GitLab supports nested groups (everything except last segment is owner/namespace).
	var owner, repo string
	if prov == ProviderGitHub || prov == ProviderGitea {
		owner = cleaned[0]
		repo = strings.TrimSuffix(cleaned[1], ".git")
	} else {
		owner = strings.Join(cleaned[:len(cleaned)-1], "/")
		repo = strings.TrimSuffix(cleaned[len(cleaned)-1], ".git")
	}
	if owner == "" || repo == "" {
		return RepoRef{}, fmt.Errorf("could not extract owner/repo from %q", rawURL)
	}

	ref := buildRepoRef(prov, scheme, host, owner, repo)
	if prov == ProviderGit {
		// Preserve exact clone URL if user passed a custom .git URL.
		ref.CloneURL = rawURL
	}
	return ref, nil
}

func detectProvider(host string) string {
	h := strings.ToLower(host)
	// Strip port if any for matching.
	if idx := strings.IndexByte(h, ':'); idx >= 0 {
		h = h[:idx]
	}
	switch {
	case h == "github.com" || h == "www.github.com" || strings.HasSuffix(h, ".github.com"):
		return ProviderGitHub
	case h == "gitlab.com" || h == "www.gitlab.com" || strings.HasPrefix(h, "gitlab.") || strings.Contains(h, "gitlab"):
		return ProviderGitLab
	case h == "codeberg.org" || h == "gitea.com" || strings.HasPrefix(h, "gitea.") || strings.HasPrefix(h, "git.") && strings.Contains(h, "forgejo"):
		return ProviderGitea
	default:
		return ProviderGit
	}
}

func buildRepoRef(provider, scheme, host, owner, repo string) RepoRef {
	display := owner + "/" + repo
	canonical := fmt.Sprintf("%s://%s/%s", scheme, host, display)
	clone := canonical + ".git"
	return RepoRef{
		Provider:     provider,
		Scheme:       scheme,
		Host:         host,
		Owner:        owner,
		Repo:         repo,
		CloneURL:     clone,
		CanonicalURL: canonical,
		DisplayPath:  display,
	}
}

// FetchLatest resolves the latest release (or tag/branch fallback) for a repository URL.
func FetchLatest(ctx context.Context, rawURL string, opts Options) (*ReleaseInfo, error) {
	ref, err := ParseRepoURL(rawURL, opts.Provider)
	if err != nil {
		return nil, err
	}
	if opts.Channel == "" {
		opts.Channel = ChannelRelease
	}

	switch ref.Provider {
	case ProviderGitHub:
		return fetchGitHub(ctx, ref, opts)
	case ProviderGitLab:
		return fetchGitLab(ctx, ref, opts)
	case ProviderGitea:
		return fetchGitea(ctx, ref, opts)
	default:
		return fetchGenericGit(ctx, ref, opts)
	}
}

// SelectBestAsset picks the most appropriate downloadable zip asset from a release.
func SelectBestAsset(assets []ReleaseAsset, filter string) *ReleaseAsset {
	if len(assets) == 0 {
		return nil
	}
	filter = strings.TrimSpace(filter)
	if filter != "" {
		lowFilter := strings.ToLower(filter)
		for i := range assets {
			nameLow := strings.ToLower(assets[i].Name)
			if matched, _ := filepath.Match(lowFilter, nameLow); matched || strings.Contains(nameLow, lowFilter) {
				cp := assets[i]
				return &cp
			}
		}
	}

	// Prefer non-source .zip assets first.
	for i := range assets {
		if !assets[i].IsSourceZip && strings.HasSuffix(strings.ToLower(assets[i].Name), ".zip") {
			cp := assets[i]
			return &cp
		}
	}
	// Fallback to any .zip (including source zipball).
	for i := range assets {
		if strings.HasSuffix(strings.ToLower(assets[i].Name), ".zip") || assets[i].IsSourceZip {
			cp := assets[i]
			return &cp
		}
	}
	return nil
}

// ErrGitHubRateLimit is returned when the GitHub API refuses a request for the hourly limit.
// Release lookups on github.com fall back to the website (which isn't limited) before giving up.
var ErrGitHubRateLimit = errors.New("GitHub API rate limit exceeded (add a GitHub Personal Access Token in Settings to raise the limit from 60/hr to 5,000/hr)")

// IsRateLimit reports whether err is (or wraps) the GitHub API rate limit.
func IsRateLimit(err error) bool { return errors.Is(err, ErrGitHubRateLimit) }

func doJSON(ctx context.Context, req *http.Request, out any, isGitHub bool) (int, error) {
	req = req.WithContext(ctx)
	req.Header.Set("User-Agent", "Switchyard-Railroader-ModManager/1.0")
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if isGitHub {
		updateGitHubRateLimit(resp.Header)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := extractAPIError(body)
		if (resp.StatusCode == 403 || resp.StatusCode == 429) && isGitHub && resp.Header.Get("X-RateLimit-Remaining") == "0" {
			return resp.StatusCode, ErrGitHubRateLimit
		}
		if msg != "" {
			return resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
		}
		return resp.StatusCode, fmt.Errorf("HTTP %d from %s", resp.StatusCode, req.URL.Host)
	}

	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return resp.StatusCode, fmt.Errorf("failed to parse API response: %w", err)
		}
	}
	return resp.StatusCode, nil
}

func extractAPIError(body []byte) string {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err == nil {
		if s, ok := m["message"].(string); ok && s != "" {
			return s
		}
		if s, ok := m["error"].(string); ok && s != "" {
			return s
		}
	}
	txt := strings.TrimSpace(string(body))
	if len(txt) > 180 {
		txt = txt[:180] + "..."
	}
	return txt
}

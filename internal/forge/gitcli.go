package forge

import (
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"switchyard/internal/modinfo"
	"switchyard/internal/procutil"
)

// fetchGenericGit uses the system `git` binary (`git ls-remote`) to resolve the latest tag or branch HEAD
// for any generic Git repository that isn't GitHub, GitLab, or Gitea.
func fetchGenericGit(ctx context.Context, ref RepoRef, opts Options) (*ReleaseInfo, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, fmt.Errorf("generic Git repository requires `git` to be installed on PATH (GitHub, GitLab, and Codeberg/Gitea work without git)")
	}

	if opts.Channel != ChannelBranch {
		cmd := exec.CommandContext(ctx, "git", "ls-remote", "--tags", "--refs", ref.CloneURL)
		procutil.HideWindow(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("git ls-remote failed: %s", strings.TrimSpace(string(out)))
		}
		var tags []string
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			tagName := strings.TrimPrefix(fields[1], "refs/tags/")
			if tagName != "" {
				tags = append(tags, tagName)
			}
		}
		if len(tags) > 0 {
			sort.Slice(tags, func(i, j int) bool {
				return modinfo.CompareVersions(tags[i], tags[j]) > 0
			})
			latestTag := tags[0]
			return &ReleaseInfo{
				Repo:        ref,
				Version:     latestTag,
				ReleaseName: "Git Tag " + latestTag,
				ReleaseURL:  ref.CanonicalURL,
				GitRef:      latestTag,
			}, nil
		}
	}

	// Fallback to branch or HEAD.
	targetRef := "HEAD"
	branchLabel := "HEAD"
	if strings.TrimSpace(opts.Branch) != "" {
		targetRef = "refs/heads/" + strings.TrimSpace(opts.Branch)
		branchLabel = strings.TrimSpace(opts.Branch)
	}
	cmd := exec.CommandContext(ctx, "git", "ls-remote", ref.CloneURL, targetRef)
	procutil.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git ls-remote failed: %s", strings.TrimSpace(string(out)))
	}
	line := strings.TrimSpace(string(out))
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return nil, fmt.Errorf("no matching ref %q found in %s", targetRef, ref.CloneURL)
	}
	sha := fields[0]
	short := sha
	if len(short) > 7 {
		short = short[:7]
	}
	return &ReleaseInfo{
		Repo:        ref,
		Version:     fmt.Sprintf("%s@%s", branchLabel, short),
		ReleaseName: fmt.Sprintf("Git %s (%s)", branchLabel, short),
		ReleaseURL:  ref.CanonicalURL,
		GitRef:      opts.Branch,
	}, nil
}

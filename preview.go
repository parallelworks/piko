package code

import (
	"context"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
)

// previewServiceName returns the banner name; \x1b[0m resets dim styling so "(Preview)" renders as bright green.
func previewServiceName() string {
	tag := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("2")).Render("(Preview)")
	return "Code \x1b[0m" + tag
}

// platformBanner returns a one-line descriptor of the platform the session
// talks to, so a connection that never comes up names the host it was trying.
func platformBanner(host string) string {
	if host == "" {
		return ""
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color("4")).Render("  ↳ " + host)
}

// gitRepoBanner returns a one-line "repo (branch)" descriptor for the workspace,
// styled to sit under the logo banner the way Claude Code shows the current git
// repo. It returns an empty string when the workspace is not a git repository.
func gitRepoBanner(ctx context.Context, workspace string) string {
	repo := gitRemoteRepo(ctx, workspace)
	if repo == "" {
		repo = filepath.Base(workspace)
	}
	branch := gitBranch(ctx, workspace)
	if repo == "" && branch == "" {
		return ""
	}

	repoStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("6"))   // cyan
	branchStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("5")) // magenta

	line := repoStyle.Render("  ↳ " + repo)
	if branch != "" {
		line += " " + branchStyle.Render(branch)
	}
	return line
}

// gitRemoteRepo returns the repository name from the configured "origin"
// remote (e.g. "parallelworks/core" or "core" for bare local repos), or "" if
// unavailable. Falls back to the top-level directory name when inside a repo
// with no origin.
func gitRemoteRepo(ctx context.Context, dir string) string {
	out, err := runGitCmd(ctx, dir, "remote", "get-url", "origin")
	if err == nil {
		name := cleanRepoURL(strings.TrimSpace(out))
		if name != "" {
			return name
		}
	}
	if root, err := runGitCmd(ctx, dir, "rev-parse", "--show-toplevel"); err == nil {
		return filepath.Base(strings.TrimSpace(root))
	}
	return ""
}

// gitBranch returns the current branch name (or short SHA in detached HEAD),
// or "" when dir is not a git repository.
func gitBranch(ctx context.Context, dir string) string {
	out, err := runGitCmd(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return ""
	}
	b := strings.TrimSpace(out)
	if b == "" || b == "HEAD" {
		sha, err := runGitCmd(ctx, dir, "rev-parse", "--short", "HEAD")
		if err != nil {
			return ""
		}
		sha = strings.TrimSpace(sha)
		if sha == "" {
			return ""
		}
		return "(" + sha + ")"
	}
	return b
}

// cleanRepoURL reduces a remote URL (SSH, HTTPS, or local path) to an
// "owner/name" style identifier, matching the way GitHub and similar hosts
// refer to repositories.
func cleanRepoURL(url string) string {
	// git@github.com:owner/name.git
	if i := strings.Index(url, ":"); strings.HasPrefix(url, "git@") && i >= 0 {
		path := url[i+1:]
		return strings.TrimSuffix(path, ".git")
	}
	// https://host/owner/name.git or ssh://git@host/owner/name.git
	if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "ssh://") {
		path := url
		if i := strings.Index(path, "://"); i >= 0 {
			path = path[i+3:]
		}
		if i := strings.Index(path, "/"); i >= 0 {
			path = path[i+1:]
		}
		return strings.TrimSuffix(path, ".git")
	}
	// /abs/path/to/name or ~/name
	if base := filepath.Base(url); base != "." && base != "/" && base != "" {
		return strings.TrimSuffix(base, ".git")
	}
	return ""
}

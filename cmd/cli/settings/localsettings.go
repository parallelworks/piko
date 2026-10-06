package settings

import (
	"os"
	"path/filepath"
	"strings"
)

// localSettingsRoot is the repository root, through a linked worktree to the
// main checkout, as Claude Code keeps .claude/settings.local.json; outside git
// it is the workspace.
func localSettingsRoot(workspace string) string {
	for dir := workspace; ; {
		gitPath := filepath.Join(dir, ".git")
		if info, err := os.Stat(gitPath); err == nil {
			if info.IsDir() {
				return dir
			}
			return mainCheckout(dir, gitPath)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return workspace
		}
		dir = parent
	}
}

// A .git file is followed only when its gitdir sits in the worktrees list of a
// non-bare repository, so a stray one cannot aim the file elsewhere.
func mainCheckout(dir, gitFile string) string {
	data, err := os.ReadFile(gitFile)
	if err != nil {
		return dir
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok {
		return dir
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(dir, gitdir)
	}
	gitdir = filepath.Clean(gitdir)
	common, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return dir
	}
	commonDir := strings.TrimSpace(string(common))
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(gitdir, commonDir)
	}
	commonDir = filepath.Clean(commonDir)
	if filepath.Base(commonDir) != ".git" || filepath.Dir(gitdir) != filepath.Join(commonDir, "worktrees") {
		return dir
	}
	if info, err := os.Stat(commonDir); err != nil || !info.IsDir() {
		return dir
	}
	return filepath.Dir(commonDir)
}

// settingsBoundary is the directory a workspace settings path must resolve
// within; the local file and its directory answer to the root they live under.
func settingsBoundary(workspace, path string) string {
	local := ProjectSettingsPath(workspace, localSettingsFileName)
	if path == local || path == filepath.Dir(local) {
		return localSettingsBoundary(local)
	}
	return workspaceTrustBoundary(workspace)
}

func localSettingsBoundary(local string) string {
	return canonicalDir(filepath.Dir(filepath.Dir(local)))
}

func canonicalDir(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return filepath.Clean(dir)
}

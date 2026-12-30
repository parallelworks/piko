package settings

import (
	"cmp"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var (
	lastRepositories sync.Map // of a workspace's repositoryRoot
	lastLocalRoots   sync.Map // of a workspace's localSettingsRoot
)

// repositoryRoot is the nearest folder from workspace up that holds a .git, or "" when none does. With an err, it is where that was last found. When it never was, it is the first folder whose .git can't be looked at, as going on to its parent would take in more than the repository.
func repositoryRoot(workspace string) (string, error) {
	for dir := workspace; ; dir = filepath.Dir(dir) {
		_, err := os.Stat(filepath.Join(dir, ".git"))
		switch {
		case err == nil:
			lastRepositories.Store(filepath.Clean(workspace), dir)
			return dir, nil
		case cantTell(err):
			if was, known := last[string](&lastRepositories, workspace); known {
				return was, err
			}
			return dir, err
		case filepath.Dir(dir) == dir:
			lastRepositories.Store(filepath.Clean(workspace), "")
			return "", nil
		}
	}
}

func localSettingsRoot(workspace string) string {
	root, _ := new(pass).localSettingsRoot(workspace)
	return root
}

// localSettingsRoot is the repository root (the main checkout for a linked worktree), or the workspace outside git. With an err, it is where that was last found, or a guess when it never was.
func (p *pass) localSettingsRoot(workspace string) (string, error) {
	root, err := repositoryRoot(workspace)
	if err == nil && root != "" {
		root, err = mainCheckout(root)
	}
	root = cmp.Or(root, workspace)
	if err != nil {
		was, known := last[string](&lastLocalRoots, workspace)
		p.noteHeld(err, known)
		return cmp.Or(was, root), err
	}
	lastLocalRoots.Store(filepath.Clean(workspace), root)
	return root, nil
}

// mainCheckout is the checkout whose repository dir, which holds a .git, belongs to. A .git file is followed only when its gitdir sits in a non-bare repository's worktrees list, so a stray one cannot aim the file elsewhere.
func mainCheckout(dir string) (string, error) {
	gitFile := filepath.Join(dir, ".git")
	if info, err := os.Stat(gitFile); err != nil || info.IsDir() {
		return dir, err
	}
	data, err := readGitLink(gitFile)
	if err != nil {
		return dir, err
	}
	gitdir, ok := strings.CutPrefix(data, "gitdir: ")
	if !ok {
		return dir, nil
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(dir, gitdir)
	}
	gitdir = filepath.Clean(gitdir)
	commonDir, err := readGitLink(filepath.Join(gitdir, "commondir"))
	if err != nil || commonDir == "" {
		return dir, err
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(gitdir, commonDir)
	}
	commonDir = filepath.Clean(commonDir)
	if filepath.Base(commonDir) != ".git" || filepath.Dir(gitdir) != filepath.Join(commonDir, "worktrees") {
		return dir, nil
	}
	info, err := os.Stat(commonDir)
	if err != nil || !info.IsDir() {
		if !cantTell(err) {
			err = nil
		}
		return dir, err
	}
	return filepath.Dir(commonDir), nil
}

// readGitLink is the text of a file that names a git directory, or "" when there is no such file. An err is one that is there and can't be read.
func readGitLink(path string) (string, error) {
	if info, err := os.Stat(path); err != nil || !mayHoldText(info.Mode()) {
		if !cantTell(err) {
			err = nil
		}
		return "", err
	}
	data, err := readRegular(path)
	if isMissing(err) {
		return "", nil
	}
	return strings.TrimSpace(string(data)), err
}

// mayHoldText is false for what can only be something else than a file. Windows calls one irregular that a sync client keeps in the cloud, and reading it fetches it.
func mayHoldText(mode fs.FileMode) bool { return mode.Type()&^fs.ModeIrregular == 0 }

// settingsBoundary is where a workspace settings path must resolve; the local file and its directory answer to the root they live under.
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

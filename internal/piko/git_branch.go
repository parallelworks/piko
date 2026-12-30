package piko

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/serverapi"
)

// workspaceBranch reads the branch checked out at workspace from the git HEAD
// file, without running git: the agents list asks for every session on each
// poll. A detached HEAD reports its short commit; no repository reports "".
func workspaceBranch(workspace string) string {
	if workspace == "" {
		return ""
	}
	for dir := filepath.Clean(workspace); ; {
		if gitDir, ok := resolveGitDir(filepath.Join(dir, ".git")); ok {
			return headBranch(gitDir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// fillBranches sets each row's Branch from where it works, reading each directory once.
func fillBranches(rows []serverapi.Session) {
	branches := map[string]string{}
	for i := range rows {
		dir := cmp.Or(rows[i].Worktree, rows[i].Workspace)
		branch, ok := branches[dir]
		if !ok {
			branch = workspaceBranch(dir)
			branches[dir] = branch
		}
		rows[i].Branch = branch
	}
}

// resolveGitDir follows a linked worktree's `.git` file to its git directory.
func resolveGitDir(dotGit string) (string, bool) {
	info, err := os.Stat(dotGit)
	if err != nil {
		return "", false
	}
	if info.IsDir() {
		return dotGit, true
	}
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return "", false
	}
	paths := gitrepo.LinkPaths(string(data))
	if len(paths) == 0 {
		return "", false
	}
	target := paths[len(paths)-1]
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(dotGit), target)
	}
	return target, true
}

func headBranch(gitDir string) string {
	data, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(data))
	if ref, ok := strings.CutPrefix(head, "ref:"); ok {
		return strings.TrimPrefix(strings.TrimSpace(ref), "refs/heads/")
	}
	if len(head) > 7 {
		return head[:7]
	}
	return head
}

package code

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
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

// fillBranches sets each row's Branch, reading each workspace once.
func fillBranches(rows []serverapi.Session) {
	branches := map[string]string{}
	for i := range rows {
		ws := rows[i].Workspace
		branch, ok := branches[ws]
		if !ok {
			branch = workspaceBranch(ws)
			branches[ws] = branch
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
	target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return "", false
	}
	target = strings.TrimSpace(target)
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

// Package statedirs locates the sessions, plans, worktrees, agy folders and daemon sockets in piko's state directory, for the code that keeps them there and the checks that guard them.
package statedirs

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/fspath"
)

// SessionsName is the folder holding saved sessions.
const SessionsName = "code-sessions"

// Sessions resolves the sessions directory without creating it, for readers and removals.
func Sessions() (string, error) {
	return appdirs.StatePath(SessionsName)
}

// Plans returns the directory holding saved plans, without creating it: every
// agent asks for the path to pre-approve it, and only a saved plan needs the
// directory to exist. The final segment must stay "plans":
// permissions.IsPlanFile recognizes a plan file by that path segment, which is
// what lets plan mode write here without an allow rule.
func Plans() (string, error) {
	return appdirs.StatePath("plans")
}

// AntigravityName is the folder holding agy's folders: one for each session and one for its runs without tools.
const AntigravityName = "antigravity"

// Sockets lists the piko sockets in the state dir, whoever bound them.
func Sockets() []string {
	dir, err := appdirs.StatePath()
	if err != nil {
		return nil
	}
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, entry := range entries {
		if name := entry.Name(); strings.HasPrefix(name, "code-") && strings.HasSuffix(name, ".sock") {
			out = append(out, filepath.Join(dir, name))
		}
	}
	return out
}

// SessionWorktrees is where earlier releases' agents list w made worktrees; sessions made then still work there.
func SessionWorktrees() (string, error) {
	return appdirs.StatePath("code-worktrees")
}

// SubagentWorktreesName is the folder holding isolated subagents' worktrees.
const SubagentWorktreesName = "code-subagents"

// WorktreesHolding is the folder of piko's own worktrees in its state directory holding ws, resolved, or "".
func WorktreesHolding(ws string) string {
	sessions, err := SessionWorktrees()
	if err != nil {
		return ""
	}
	subagents, err := appdirs.StatePath(SubagentWorktreesName)
	if err != nil {
		return ""
	}
	for _, dir := range []string{fspath.CanonicalizeAncestor(sessions), fspath.CanonicalizeAncestor(subagents)} {
		if fspath.UnderRoot(ws, dir) {
			return dir
		}
	}
	return ""
}

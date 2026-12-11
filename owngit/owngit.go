// Package owngit holds the options piko passes to the git it runs for itself, which nobody approved: what a repository's config names that the command doesn't need never runs, and a folder only shaped like a bare repository isn't taken for one. Claude Code passes the same to its own git.
package owngit

import (
	"os"
	"slices"
)

var (
	// safety switches off an fsmonitor, which git status runs, and the gpg program log.showSignature has git log run, and has git refuse a bare repository it finds on its own.
	safety = []string{"-c", "core.fsmonitor=", "-c", "log.showSignature=false", "-c", "safe.bareRepository=explicit"}
	// readOnly also switches off hooks, which nothing that only reads git state needs: core.hooksPath doesn't reach one config sets (hook.<name>.command), which git status and git diff run as they refresh the index.
	readOnly = slices.Concat(safety, []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "hook.post-index-change.enabled=false"})
)

// Args puts the options ahead of args, for git that changes a repository the user asked for, such as adding a worktree, whose hooks keep running as they would for the user.
func Args(args ...string) []string {
	return slices.Concat(safety, args)
}

// ReadArgs puts the options ahead of args with hooks switched off too, for git that only reads.
func ReadArgs(args ...string) []string {
	return slices.Concat(readOnly, args)
}

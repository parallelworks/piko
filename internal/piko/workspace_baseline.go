package piko

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/internal/textutil"
)

// workspaceRepositoryChangedReason confirms a command once the workspace's own repository names a program for git to run that it didn't when the session started, such as config an archive unpacked over it brought: git that the command runs, itself or through make or a script, would run it.
const workspaceRepositoryChangedReason = "runs in a workspace whose repository now names a program for git to run that it didn't when the session started"

// repositoryProgram is one thing the workspace's own repository names for git to run: a setting, in the file that sets it, a hook, or what keeps piko from reading them all.
type repositoryProgram struct {
	File  string `json:"file"`
	Key   string `json:"key,omitempty"`
	Value string `json:"value,omitempty"`
	// Hook is a hook's content, hashed, or where a link into the working tree leads.
	Hook string `json:"hook,omitempty"`
	// Problem is why piko couldn't read File.
	Problem string `json:"problem,omitempty"`
}

func (p repositoryProgram) String() string {
	switch {
	case p.Problem != "":
		return p.File + " " + p.Problem
	case p.Hook != "":
		return p.File + " is a hook git may run"
	}
	return fmt.Sprintf("%s sets %s to %q", p.File, p.Key, textutil.Clip(p.Value, 200))
}

func compareRepositoryPrograms(a, b repositoryProgram) int {
	return cmp.Or(strings.Compare(a.File, b.File), strings.Compare(a.Key, b.Key), strings.Compare(a.Value, b.Value), strings.Compare(a.Hook, b.Hook), strings.Compare(a.Problem, b.Problem))
}

const (
	// maxIncludedConfigs caps the config files read for one repository, its includes included.
	maxIncludedConfigs = 32
	// maxHookBytes caps what is hashed of one hook.
	maxHookBytes = 1 << 20
)

// workspaceRepositoryPrograms are what the repository workspace lies in, and each submodule kept in its git directory, name for git to run: the settings gitguard.ConfigRunsProgram counts in the config files git reads for it and every file they include, whatever its condition, and the hooks in its hooks folder and each one core.hooksPath names. A submodule with its own repository in the working tree is another repository, which the guard and the switch-off cover.
func workspaceRepositoryPrograms(workspace string) []repositoryProgram {
	trusted := gitguard.WorkspaceGitRoots(workspace)
	repo, _ := gitguard.DiscoveredRepository(workspace, trusted)
	if repo.GitDir == "" || !fspath.UnderAnyRoot(fspath.CanonicalizeAncestor(repo.GitDir), trusted) {
		return nil
	}
	var out []repositoryProgram
	pending, seen := []gitguard.Repository{repo}, map[string]bool{}
	for len(pending) > 0 {
		next := pending[0]
		pending = pending[1:]
		if seen[next.GitDir] {
			continue
		}
		if len(seen) == gitguard.MaxSubmodules {
			out = append(out, repositoryProgram{File: repo.GitDir, Problem: "has more submodules than piko reads"})
			break
		}
		seen[next.GitDir] = true
		out = append(out, repositoryProgramsOf(next)...)
		subs, ok := gitguard.ModuleRepositories(gitrepo.CommonDir(next.GitDir))
		if !ok {
			out = append(out, repositoryProgram{File: next.GitDir, Problem: "has more submodules than piko reads"})
			continue
		}
		pending = append(pending, subs...)
	}
	slices.SortFunc(out, compareRepositoryPrograms)
	return slices.Compact(out)
}

// repositoryProgramsOf are what one repository's config files and hooks name.
func repositoryProgramsOf(repo gitguard.Repository) []repositoryProgram {
	common := gitrepo.CommonDir(repo.GitDir)
	hookDirs := []string(nil)
	files := []string{filepath.Join(common, "config"), filepath.Join(repo.GitDir, "config.worktree")}
	var out []repositoryProgram
	read := map[string]bool{}
	for i := 0; i < len(files); i++ {
		file := fspath.CanonicalizeAncestor(files[i])
		if read[file] {
			continue
		}
		if len(read) == maxIncludedConfigs {
			out = append(out, repositoryProgram{File: file, Problem: "is one more included config file than piko reads"})
			break
		}
		read[file] = true
		entries, complete := gitguard.ConfigEntries(file)
		if !complete {
			out = append(out, repositoryProgram{File: file, Problem: "is larger than piko reads"})
			continue
		}
		for _, e := range entries {
			switch {
			case e.Key == "core.hookspath":
				hookDirs = append(hookDirs, gitguard.HooksPath(e.Value, repo))
				// Recorded as a setting, so moving the hooks asks even when they lie in the working tree.
				out = append(out, repositoryProgram{File: file, Key: e.Key, Value: e.Value})
			case e.Key == "include.path" || strings.HasPrefix(e.Key, "includeif.") && strings.HasSuffix(e.Key, ".path"):
				files = append(files, gitguard.IncludePath(e.Value, file))
			}
			if gitguard.ConfigRunsProgram(e.Key, e.Value) {
				out = append(out, repositoryProgram{File: file, Key: e.Key, Value: e.Value})
			}
		}
	}
	// A linked worktree counts the main checkout too, as git names it, so a hook linked there keeps the identity the main checkout records.
	trees := []string{repo.WorkTree}
	if filepath.Base(common) == ".git" {
		trees = append(trees, filepath.Dir(common))
	}
	out = append(out, repositoryHooks(filepath.Join(common, "hooks"), trees, false)...)
	for _, dir := range hookDirs {
		out = append(out, repositoryHooks(dir, trees, true)...)
	}
	return out
}

// repositoryHooks are the hooks in dir that git may run, each with its content hashed. One in a folder core.hooksPath (named) places in one of workTrees, such as husky's, is left out: an edit to it is reviewed as any file's, as a Makefile make runs is, and the setting is what counts. One git's own hooks folder holds that leads into one of workTrees, by a link to it or the folder itself linked there, is recorded by where it leads, as nothing reviewed the link but its target's edits are.
func repositoryHooks(dir string, workTrees []string, named bool) []repositoryProgram {
	var out []repositoryProgram
	var tree []string
	for _, workTree := range workTrees {
		if workTree != "" {
			tree = append(tree, fspath.CanonicalizeAncestor(workTree))
		}
	}
	inTree := func(path string) bool {
		return len(tree) > 0 && !gitguard.InGitDir(path) && fspath.UnderAnyRoot(path, tree)
	}
	at := fspath.CanonicalizeAncestor(dir)
	for name := range gitguard.HookNames() {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		// git ignores a hook it can't execute, but on Windows.
		if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			continue
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		real = fspath.CanonicalizeAncestor(real)
		hook := "link to " + real
		switch {
		case named && inTree(at):
			continue
		case !inTree(real):
			data, _ := regularfile.ReadCapped(real, maxHookBytes)
			sum := sha256.Sum256(data)
			hook = fmt.Sprintf("%s:%d", hex.EncodeToString(sum[:12]), info.Size())
		}
		out = append(out, repositoryProgram{File: filepath.Join(at, name), Hook: hook})
	}
	return out
}

// ownGitRefused is why piko doesn't run its own git in dir that could run a program the repository names, such as a filter git status refreshes the index through; "" when unaccepted is nil or names nothing.
func ownGitRefused(unaccepted func(dir string) string, dir string) string {
	if unaccepted == nil {
		return ""
	}
	return unaccepted(dir)
}

// recordedRepositoryChange checks dir against the saved baseline; only a local caller may proceed without a record.
func recordedRepositoryChange(s *Session, dir string, remote bool) string {
	if s.repositoryBaseline == nil {
		if remote {
			return "runs where the session has no record of what it accepted for git to run"
		}
		return ""
	}
	if mode, ok := permissions.ParseMode(s.PermissionMode); ok && mode == permissions.ModeBypass && !remote {
		return ""
	}
	var b repositoryBaseline
	b.restore(s.repositoryBaseline.Programs, true)
	reason, _ := b.check(dir)
	return reason
}

// savedRepositoryChange checks a session that isn't loaded against the baseline its file recorded, as recordedRepositoryChange does, read once git would run; one that can't be read refuses.
func savedRepositoryChange(id string, remote bool) func(dir string) string {
	return func(dir string) string {
		s, _, _, err := LoadSession(id)
		if err != nil {
			return "runs where piko couldn't read what the session accepted for git to run: " + err.Error()
		}
		return recordedRepositoryChange(s, dir, remote)
	}
}

// baselineOf is the baseline get gives, nil when there is no get, as in a tool built without a session.
func baselineOf(get func() *repositoryBaseline) *repositoryBaseline {
	if get == nil {
		return nil
	}
	return get()
}

// repositoryBaseline is what the workspace's own repository named for git to run when the session started, with what was approved or made by a command the user ran since. It is kept in the session file, so a resume keeps it.
type repositoryBaseline struct {
	mu       sync.Mutex
	taken    bool
	programs map[repositoryProgram]bool
	// expected are settings, as key and value, an approved git config wrote; one found with that value joins the baseline, wherever it is.
	expected map[[2]string]bool
	// recorded is set once the session file holds what programs holds.
	recorded bool
	// record writes it to the session file, reporting whether it did.
	record func([]repositoryProgram) bool
}

// capture takes the initial snapshot without accepting changes to a restored or shared baseline.
func (b *repositoryBaseline) capture(workspace string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.taken {
		b.addLocked(workspaceRepositoryPrograms(workspace))
	}
}

// check takes the baseline on its first call if needed, and says what workspace's repository names that it doesn't hold; current is what it names now.
func (b *repositoryBaseline) check(workspace string) (reason string, current []repositoryProgram) {
	if b == nil {
		return "", nil
	}
	current = workspaceRepositoryPrograms(workspace)
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.taken {
		b.addLocked(current)
		return "", current
	}
	var added []string
	var approved []repositoryProgram
	for _, p := range current {
		switch {
		case b.programs[p]:
		case p.Key != "" && b.expected[[2]string{p.Key, p.Value}]:
			approved = append(approved, p)
		default:
			added = append(added, p.String())
		}
	}
	b.addLocked(approved)
	switch len(added) {
	case 0:
		return "", current
	case 1:
		return workspaceRepositoryChangedReason + ": " + added[0], current
	}
	return fmt.Sprintf("%s: %s, and %d more", workspaceRepositoryChangedReason, added[0], len(added)-1), current
}

// expect has settings an approved git config writes join the baseline once found, with the value it wrote.
func (b *repositoryBaseline) expect(settings [][2]string) {
	if b == nil || len(settings) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.expected == nil {
		b.expected = map[[2]string]bool{}
	}
	for _, s := range settings {
		b.expected[s] = true
	}
}

// adopt adds programs to the baseline.
func (b *repositoryBaseline) adopt(programs []repositoryProgram) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.addLocked(programs)
}

// adoptMade adds what workspace's repository names now that it didn't in before to the baseline: what a command the user ran made.
func (b *repositoryBaseline) adoptMade(workspace string, before []repositoryProgram) {
	if b == nil {
		return
	}
	var made []repositoryProgram
	for _, p := range workspaceRepositoryPrograms(workspace) {
		if !slices.Contains(before, p) {
			made = append(made, p)
		}
	}
	b.adopt(made)
}

func (b *repositoryBaseline) addLocked(programs []repositoryProgram) {
	if b.programs == nil {
		b.programs = map[repositoryProgram]bool{}
	}
	changed := !b.taken
	b.taken = true
	for _, p := range programs {
		if !b.programs[p] {
			b.programs[p], changed = true, true
		}
	}
	if changed {
		b.recorded = false
	}
	b.recordLocked()
}

func (b *repositoryBaseline) recordLocked() {
	if !b.taken || b.recorded || b.record == nil {
		return
	}
	programs := make([]repositoryProgram, 0, len(b.programs))
	for p := range b.programs {
		programs = append(programs, p)
	}
	slices.SortFunc(programs, compareRepositoryPrograms)
	b.recorded = b.record(programs)
}

// rerecord has the baseline written again, for a session that moved to a new file; flush writes it.
func (b *repositoryBaseline) rerecord() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.recorded = false
}

// flush writes the baseline to the session file if it doesn't hold it yet.
func (b *repositoryBaseline) flush() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.recordLocked()
}

// restore adopts what a loaded session recorded; one without a record needs a fresh snapshot.
func (b *repositoryBaseline) restore(programs []repositoryProgram, recorded bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.taken, b.recorded, b.programs, b.expected = recorded, recorded, nil, nil
	if recorded {
		b.programs = make(map[repositoryProgram]bool, len(programs))
		for _, p := range programs {
			b.programs[p] = true
		}
	}
}

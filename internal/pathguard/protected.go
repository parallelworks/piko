// Package pathguard says which paths a tool may not touch unasked, or at all: piko's configuration, the user's settings, repository metadata and what the deny and ask rules cover. It judges the path a file tool is given and those a Bash command names.
package pathguard

import (
	"iter"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/parallelworks/foundation/xdg"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/settings"
	"mvdan.cc/sh/v3/pattern"
)

const (
	ProtectedConfigReason         = "edits a piko configuration file"
	ProtectedConfigDenied         = "editing a piko configuration file"
	ProtectedMetadataReason       = "edits repository metadata"
	protectedMetadataDenied       = "editing repository metadata"
	protectedConfigScriptReason   = "runs a script from piko's configuration"
	protectedMetadataScriptReason = "runs a script from repository metadata"
	// Inline code is read as text, so these say only what it names; unlike the reasons above, the reviewer may answer them on a remote turn.
	ProtectedConfigCodeReason   = "runs inline code naming a piko configuration file"
	ProtectedMetadataCodeReason = "runs inline code naming repository metadata"
	// The user's settings hold the remote ceiling, their rules and hooks, and which workspaces they trust, and no launch prompt re-approves them, so a remote turn may not change them.
	UserSettingsReason       = "edits the user's piko settings"
	userSettingsDenied       = "editing the user's piko settings"
	userSettingsCodeReason   = "runs inline code naming the user's piko settings"
	userSettingsScriptReason = "runs a script from the user's piko settings"
	RemoteSettingsRefusal    = "a remote turn can't change the user's piko settings; make this change on the machine hosting the session"
)

type Access uint8

const (
	Read Access = iota
	Write
)

func (k Access) Verb() string {
	if k == Write {
		return "writing"
	}
	return "read"
}

// ProtectedPathReason says why a write to resolved needs confirmation ahead of any grant, with the denial wording; "" when it doesn't.
func ProtectedPathReason(workspace, resolved string) (reason, denied string) {
	switch {
	case fspath.UnderAnyRoot(resolved, UserSettingsRoots(workspace)) && !fspath.UnderAnyRoot(resolved, userSettingsExempt()):
		return UserSettingsReason, userSettingsDenied
	case fspath.UnderAnyRoot(resolved, protectedConfigRoots(workspace)) && !fspath.UnderAnyRoot(resolved, ProtectedConfigExempt(workspace)):
		return ProtectedConfigReason, ProtectedConfigDenied
	case fspath.UnderAnyRoot(resolved, protectedMetadataRoots(workspace)) || gitguard.InGitDir(resolved):
		return ProtectedMetadataReason, protectedMetadataDenied
	}
	return "", ""
}

// protectedMetadataRoots are the repository's .git and the workspace's .aws: a hook, an fsmonitor or a credential written there runs or is used later without review.
func protectedMetadataRoots(workspace string) []string {
	return append(gitguard.WorkspaceGitRoots(workspace), fspath.CanonicalizeAncestor(filepath.Join(fspath.Canonicalize(workspace), ".aws")))
}

// A workspace kept under a user root, such as ~/.agents/proj, keeps only its own roots; otherwise every file in it would confirm.
func protectedConfigRoots(workspace string) []string {
	return append(WorkspaceConfigRoots(workspace), UserConfigRoots(workspace)...)
}

// WorkspaceConfigRoots are the workspace's own configuration: its .mcp.json and .agents, and what is loaded from above a subdirectory or worktree workspace, its ancestors' skills and the repository-root local file.
func WorkspaceConfigRoots(workspace string) []string {
	workspace = fspath.Canonicalize(workspace)
	roots := []string{fspath.CanonicalizeAncestor(filepath.Join(workspace, ".mcp.json")), fspath.CanonicalizeAncestor(filepath.Join(workspace, ".agents"))}
	for _, loaded := range append(settings.WorkspaceSkillRoots(workspace), settings.ProjectSettingsPath(workspace, "settings.local.json")) {
		if resolved := fspath.CanonicalizeAncestor(loaded); !fspath.UnderAnyRoot(resolved, roots) {
			roots = append(roots, resolved)
		}
	}
	return roots
}

func productConfigPaths() []string {
	var paths []string
	if dir, err := appdirs.ConfigPath(); err == nil {
		paths = append(paths, dir)
	}
	if dir, err := appdirs.OtherConfigPath(); err == nil {
		paths = append(paths, dir)
	}
	return paths
}

// UserConfigRoots are the user's own pw, piko and agents configuration, apart from one holding the workspace.
func UserConfigRoots(workspace string) []string {
	return RootsAroundWorkspace(fspath.Canonicalize(workspace), UserConfigPaths())
}

func UserConfigPaths() []string {
	user := productConfigPaths()
	if base, err := xdg.ConfigBase(); err == nil {
		user = append(user, filepath.Join(base, "agents"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		user = append(user, filepath.Join(home, ".agents"))
	}
	return user
}

func UserSettingsRoots(workspace string) []string {
	return RootsAroundWorkspace(fspath.Canonicalize(workspace), UserSettingsPaths())
}

func UserSettingsPaths() []string {
	user := productConfigPaths()
	if p, err := configdirs.UserSettings(); err == nil {
		user = append(user, p)
	}
	return append(user, userStatePaths()...)
}

// userStatePaths are the daemon's sockets, whose API changes the user's settings, the hooks the user trusted, the git config that keeps nested repositories' programs switched off, the session store, whose transcripts and records the reviewer trusts, and Antigravity's folders, whose agent, rules, hooks and conversations agy runs outside the sandbox and reads as the session's own.
func userStatePaths() []string {
	out := statedirs.Sockets()
	// Only the active product has worktrees or tool output this turn needs.
	if dir, err := appdirs.OtherStatePath(); err == nil {
		out = append(out, dir)
	}
	if p, err := hooks.TrustPath(); err == nil {
		out = append(out, p)
	}
	if p, err := appdirs.StatePath(gitguard.SwitchOffDir); err == nil {
		out = append(out, p)
	}
	if p, err := statedirs.Sessions(); err == nil {
		out = append(out, p)
	}
	if p, err := appdirs.StatePath(statedirs.AntigravityName); err == nil {
		out = append(out, p)
	}
	return out
}

// A move, copy or extraction into a parent directory can change either product's settings, even without naming the file.
func userSettingsHolders(workspace string) []string {
	var homes []string
	if home, err := os.UserHomeDir(); err == nil {
		homes = []string{home, fspath.CanonicalizeAncestor(home)}
	}
	workspace = fspath.Canonicalize(workspace)
	// piko's own worktrees are in its state directory, so the exception would open it to every session started in one.
	if statedirs.WorktreesHolding(workspace) != "" {
		workspace = ""
	}
	var out []string
	add := func(dir string) {
		for ; filepath.IsAbs(dir); dir = filepath.Dir(dir) {
			resolved := fspath.CanonicalizeAncestor(dir)
			if fspath.UnderRoot(workspace, resolved) {
				return
			}
			if !slices.Contains(out, resolved) {
				out = append(out, resolved)
			}
			parent := filepath.Dir(dir)
			if !slices.ContainsFunc(homes, func(home string) bool { return !strings.EqualFold(parent, home) && fspath.UnderRoot(parent, home) }) {
				return
			}
		}
	}
	dirs := productConfigPaths()
	if dir, err := appdirs.StatePath(); err == nil {
		dirs = append(dirs, dir)
	}
	if dir, err := appdirs.OtherStatePath(); err == nil {
		dirs = append(dirs, dir)
	}
	if p, err := configdirs.UserSettings(); err == nil {
		dirs = append(dirs, filepath.Dir(p))
	}
	// Walked as spelled and as resolved: a link on either path moves what it holds when it is moved.
	for _, dir := range dirs {
		add(dir)
		add(fspath.CanonicalizeAncestor(dir))
	}
	return out
}

// userSettingsExempt is the session data Claude accounts keep in pw's directory, such as the tool output a session parses back; a refusal there would have no way past it.
func userSettingsExempt() []string {
	p, err := settings.ReadPath()
	if err != nil {
		return nil
	}
	exempt, _ := filepath.Glob(filepath.Join(filepath.Dir(p), "claude-code", "accounts", "*", "projects"))
	for i, dir := range exempt {
		exempt[i] = fspath.CanonicalizeAncestor(dir)
	}
	return exempt
}

func RootsAroundWorkspace(workspace string, user []string) []string {
	var roots []string
	for _, root := range user {
		if root = fspath.CanonicalizeAncestor(root); filepath.IsAbs(root) && !fspath.UnderRoot(workspace, root) {
			roots = append(roots, root)
		}
	}
	return roots
}

// Inspections keep the ordinary shell confirm; other commands naming piko's config confirm ahead of any rule, except in bypass, which a remote turn has only under a bypass ceiling.
func ProtectedConfigWrite(engine *permissions.Engine, v permissions.BashValidationResult, command, workspace, workdir string, overrides map[string]string) string {
	if engine.TurnMode() == permissions.ModeBypass {
		return ""
	}
	return ChangesProtectedConfig(v, command, workspace, workdir, overrides)
}

func ChangesProtectedConfig(v permissions.BashValidationResult, command, workspace, workdir string, overrides map[string]string) string {
	if onlyInspects(v, command, overrides) {
		return ""
	}
	if reason := NamesProtectedConfig(command, workspace, workdir, overrides); reason != "" {
		return reason
	}
	// git writes a repository's config or hooks without naming a .git path.
	return withoutOverridesToo(overrides, func(env map[string]string) string { return gitguard.SetsProgram(command, workdir, env) })
}

// withoutOverridesToo answers check for the command run with its environment overrides and, when that finds nothing, without them: an override takes away no question the command's text raises alone, as ${X:?} or $XDG_CONFIG_HOME/pw/code.json does.
func withoutOverridesToo(overrides map[string]string, check func(env map[string]string) string) string {
	if reason := check(overrides); reason != "" || len(overrides) == 0 {
		return reason
	}
	return check(nil)
}

// ChangesUserSettings reports a command, read with its environment overrides, that names the user's settings for more than inspecting them.
func ChangesUserSettings(v permissions.BashValidationResult, command, workspace, workdir string, overrides map[string]string) bool {
	if onlyInspects(v, command, overrides) {
		return false
	}
	read := readWithOverrides(command, workdir, overrides)
	words := read.Without(read.Programs)
	return namesRoot(words, workdir, UserSettingsRoots(workspace), userSettingsExempt()...) || namesDir(words, workdir, userSettingsHolders(workspace))
}

// readWithOverrides reads command as bash does, run with these environment overrides, and names each override's value as the same assignment written in the command does.
func readWithOverrides(command, workdir string, overrides map[string]string) shellscan.Reading {
	read := shellscan.Read(command, workdir, overrides)
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		read.Named = append(read.Named, overrides[name])
	}
	return read
}

// onlyInspects reports a command that only inspects, its environment overrides read as the same assignments written ahead of it.
func onlyInspects(v permissions.BashValidationResult, command string, overrides map[string]string) bool {
	_, inspects := permissions.InspectsOnly(command)
	return inspects && permissions.InspectionOverrides(overrides) && v.Risk == permissions.BashRiskReadOnly
}

// UncheckedPathsReason confirms a command whose paths the guard can't all read.
const UncheckedPathsReason = "names paths piko can't check against its own configuration"

const (
	// maxOptionCluster caps the letters of a short-option cluster such as -sSo whose value may follow any of them.
	maxOptionCluster = 8
)

// NamesProtectedConfig reads command as bash does, run with these environment overrides and without them, and answers why it may touch piko's configuration; "" when it doesn't.
func NamesProtectedConfig(command, workspace, workdir string, overrides map[string]string) string {
	return withoutOverridesToo(overrides, func(env map[string]string) string {
		return protectedConfigNamed(readWithOverrides(command, workdir, env), workspace, workdir)
	})
}

// protectedConfigNamed answers why a command's reading may touch piko's configuration; "" when it doesn't.
func protectedConfigNamed(read shellscan.Reading, workspace, workdir string) string {
	protections := []struct {
		roots, exempt []string
		// anyGitDir counts a path in any repository's .git too, not only the workspace's.
		anyGitDir bool
		// reasons say how the command names a path: as a word of its own, as the script an interpreter runs, or in inline code.
		reasons [3]string
	}{
		{UserSettingsRoots(workspace), userSettingsExempt(), false, [3]string{UserSettingsReason, userSettingsScriptReason, userSettingsCodeReason}},
		{protectedConfigRoots(workspace), ProtectedConfigExempt(workspace), false, [3]string{ProtectedConfigReason, protectedConfigScriptReason, ProtectedConfigCodeReason}},
		{protectedMetadataRoots(workspace), nil, true, [3]string{ProtectedMetadataReason, protectedMetadataScriptReason, ProtectedMetadataCodeReason}},
	}
	for i, words := range []shellscan.Reading{
		read.Without(read.Programs, read.Scripts, read.InlineCode),
		read.Without(read.Programs, read.InlineCode),
		read.Without(read.Programs),
	} {
		// A word the guard couldn't read may name more than a script or inline code does.
		if i > 0 && !read.Complete {
			return UncheckedPathsReason
		}
		for _, protected := range protections {
			if namesRoot(words, workdir, protected.roots, protected.exempt...) || protected.anyGitDir && namesGitDir(words, workdir) {
				return protected.reasons[i]
			}
		}
	}
	return ""
}

// ProtectedConfigExempt is the folder inside .agents that holds no configuration: the worktrees EnterWorktree makes.
func ProtectedConfigExempt(workspace string) []string {
	return []string{fspath.CanonicalizeAncestor(filepath.Join(fspath.Canonicalize(workspace), ".agents", "worktrees"))}
}

// namesRoot reports a command naming a path in roots, leaving out what lies in exempt.
func namesRoot(read shellscan.Reading, workdir string, roots []string, exempt ...string) bool {
	for resolved := range namedPaths(read, workdir) {
		if fspath.UnderAnyRoot(resolved, roots) && !fspath.UnderAnyRoot(resolved, exempt) {
			return true
		}
	}
	return slices.ContainsFunc(read.Globs, func(p string) bool {
		return slices.ContainsFunc(read.Dirs, func(dir string) bool {
			return patternNamesRoot(dir, p, roots, read.DotGlob, false) && !globWithin(dir, p, exempt)
		})
	})
}

// namesDir reports a command naming one of dirs itself, or a glob that can match one.
func namesDir(read shellscan.Reading, workdir string, dirs []string) bool {
	if len(dirs) == 0 {
		return false
	}
	for resolved := range namedPaths(read, workdir) {
		if slices.ContainsFunc(dirs, func(dir string) bool { return strings.EqualFold(resolved, dir) }) {
			return true
		}
	}
	return slices.ContainsFunc(read.Globs, func(p string) bool {
		return slices.ContainsFunc(read.Dirs, func(dir string) bool {
			return patternNamesRoot(dir, p, dirs, read.DotGlob, true)
		})
	})
}

// namesGitDir reports a command naming a path in any repository's .git, or a glob that could name one.
func namesGitDir(read shellscan.Reading, workdir string) bool {
	for resolved := range namedPaths(read, workdir) {
		if gitguard.InGitDir(resolved) {
			return true
		}
	}
	return slices.ContainsFunc(read.Globs, func(p string) bool {
		return slices.ContainsFunc(read.Dirs, func(dir string) bool {
			return slices.ContainsFunc(globComponents(absoluteGlob(dir, p)), func(c string) bool {
				return componentsMatch([]string{strings.ToLower(c)}, []string{".git"}, read.DotGlob)
			})
		})
	})
}

// globWithin reports a glob whose literal leading directories lie in one of roots, with no .. after them, so it matches nothing outside them.
func globWithin(workdir, glob string, roots []string) bool {
	if len(roots) == 0 {
		return false
	}
	comps := rootParts(absoluteGlob(workdir, glob))
	var prefix []string
	for i, c := range comps {
		if pattern.HasMeta(c, 0) {
			if slices.Contains(comps[i:], "..") {
				return false
			}
			break
		}
		prefix = append(prefix, unescapeGlob(c))
	}
	return fspath.UnderAnyRoot(resolveParts(prefix), roots)
}

// absoluteGlob is glob read from dir, slash-separated from /, where a Windows drive is its first part, as in /C:/Users/*.
func absoluteGlob(dir, glob string) string {
	onDrive := false
	if runtime.GOOS == "windows" {
		glob = fspath.GlobSlashes(glob)
		_, _, onDrive = fspath.CutDrive(glob)
	}
	if !strings.HasPrefix(glob, "/") && !onDrive {
		dir = strings.TrimPrefix(filepath.ToSlash(dir), "/")
		glob = strings.TrimSuffix("/"+pattern.QuoteMeta(dir, 0), "/") + "/" + glob
	}
	if runtime.GOOS == "windows" {
		if drive, rest, ok := fspath.CutDrive(fspath.Climb(glob)); ok {
			return "/" + drive + rest
		}
	}
	return glob
}

// rootParts are the parts below / of a slash-separated absolute path or glob, a Windows drive the first.
func rootParts(p string) []string {
	return strings.Split(strings.TrimPrefix(p, "/"), "/")
}

// resolveParts is the path rootParts split into parts, its links resolved.
func resolveParts(parts []string) string {
	return fspath.CanonicalizeAncestor(fspath.Native("/" + strings.Join(parts, "/")))
}

// namedPaths are the paths a command's reading names, resolved, each once.
func namedPaths(read shellscan.Reading, workdir string) iter.Seq[string] {
	return func(yield func(string) bool) {
		seen := map[string]bool{}
		for _, path := range read.Named {
			for _, value := range optionValues(path) {
				for _, candidate := range read.Under(value) {
					if seen[candidate] {
						continue
					}
					seen[candidate] = true
					if !yield(read.Resolve(workdir, candidate)) {
						return
					}
				}
			}
		}
	}
}

// optionValues adds the path an option or an address carries, as in `--output=.mcp.json`, `cp -t.agents`, `curl -sSo.mcp.json` or socat's `UNIX-CONNECT:/path`.
func optionValues(field string) []string {
	values := []string{field}
	if _, value, ok := strings.Cut(field, "="); ok {
		values = append(values, value)
	}
	// UNIX-CONNECT://path and file:///path name the path they say, and another URL's //host reads as a path under /host, where no protected root lies; an address's options follow a comma, as in UNIX-CONNECT:/path,retry=3.
	if kind, value, ok := strings.Cut(field, ":"); ok && (strings.HasPrefix(value, "/") || socatFileAddress(kind)) {
		value, _, _ = strings.Cut(value, ",")
		values = append(values, value)
		// curl reads file://localhost/path as the local path.
		if rest, ok := strings.CutPrefix(value, "//"); ok && strings.EqualFold(kind, "file") {
			if _, path, ok := strings.Cut(rest, "/"); ok {
				values = append(values, "/"+path)
			}
		}
	}
	if len(field) > 2 && field[0] == '-' && field[1] != '-' {
		for i := 2; i < len(field) && i <= maxOptionCluster+1; i++ {
			values = append(values, field[i:])
			if c := field[i]; (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
				break
			}
		}
	}
	return values
}

// socatFileAddress reports a socat address type whose value is a file name, which a relative one names under the working directory, as in UNIX-CONNECT:code.sock.
func socatFileAddress(kind string) bool {
	kind = strings.ToLower(kind)
	for _, family := range []string{"unix", "local"} {
		if kind == family || strings.HasPrefix(kind, family+"-") {
			return true
		}
	}
	return slices.Contains([]string{"create", "gopen", "open", "pipe"}, kind)
}

// patternNamesRoot matches a glob by name against the roots, so a file it would create, or one globbing left unread, still counts.
func patternNamesRoot(workdir, glob string, roots []string, dotGlob, whole bool) bool {
	comps := globComponents(strings.TrimRight(absoluteGlob(workdir, glob), "/"))
	return slices.ContainsFunc(roots, func(root string) bool {
		names := rootParts(filepath.ToSlash(root))
		// whole matches the root itself, not a path under it.
		return (len(comps) == len(names) || !whole && len(comps) > len(names)) && componentsMatch(comps[:len(names)], names, dotGlob)
	})
}

// globComponents splits an absolute glob, resolving its literal leading directories so they compare with the canonical roots.
func globComponents(glob string) []string {
	comps := rootParts(glob)
	literal := 0
	for literal < len(comps) && !pattern.HasMeta(comps[literal], 0) {
		literal++
	}
	var prefix, out []string
	for _, c := range comps[:literal] {
		prefix = append(prefix, unescapeGlob(c))
	}
	for _, c := range rootParts(filepath.ToSlash(resolveParts(prefix))) {
		if c != "" {
			out = append(out, pattern.QuoteMeta(c, 0))
		}
	}
	return append(out, comps[literal:]...)
}

// componentsMatch matches glob components to path names as bash does, where a wildcard matches a leading dot only under dotglob.
func componentsMatch(globs, names []string, dotGlob bool) bool {
	for i, name := range names {
		if !dotGlob && strings.HasPrefix(name, ".") && !strings.HasPrefix(unescapeGlob(globs[i]), ".") {
			return false
		}
		expr, err := pattern.Regexp(globs[i], pattern.EntireString)
		if err != nil {
			return false
		}
		if ok, _ := regexp.MatchString(expr, name); !ok {
			return false
		}
	}
	return true
}

func unescapeGlob(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

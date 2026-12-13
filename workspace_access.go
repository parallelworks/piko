package code

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/configdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/parallelworks/foundation/xdg"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

const outsideFileConfirmReason = serverapi.OutsideFileConfirmReason

const (
	protectedConfigReason         = "edits a piko configuration file"
	protectedConfigDenied         = "editing a piko configuration file"
	protectedMetadataReason       = "edits repository metadata"
	protectedMetadataDenied       = "editing repository metadata"
	protectedConfigScriptReason   = "runs a script from piko's configuration"
	protectedMetadataScriptReason = "runs a script from repository metadata"
	// Inline code is read as text, so these say only what it names; unlike the reasons above, the reviewer may answer them on a remote turn.
	protectedConfigCodeReason   = "runs inline code naming a piko configuration file"
	protectedMetadataCodeReason = "runs inline code naming repository metadata"
	// The user's settings hold the remote ceiling, their rules and hooks, and which workspaces they trust, and no launch prompt re-approves them, so a remote turn may not change them.
	userSettingsReason       = "edits the user's piko settings"
	userSettingsDenied       = "editing the user's piko settings"
	userSettingsCodeReason   = "runs inline code naming the user's piko settings"
	userSettingsScriptReason = "runs a script from the user's piko settings"
	remoteSettingsRefusal    = "a remote turn can't change the user's piko settings; make this change on the machine hosting the session"
	changedAgentDefReason    = "runs an agent definition added or changed since this session started"
	changedAgentDefDenied    = "running an agent definition added or changed since this session started"
	// Every piko client reaches the daemon over its socket as a local caller, so the session one opens may change what a remote turn can't.
	remoteSessionRefusal   = "a remote turn can't run piko, pw piko, pw agents or pw ai chats new, which open a session the daemon takes as local; run it on the machine hosting the session"
	remoteUncheckedRefusal = "a remote turn can't run a command too long for piko to check for one that opens a piko session; split it up"
)

type accessKind uint8

const (
	accessRead accessKind = iota
	accessWrite
)

func (k accessKind) verb() string {
	if k == accessWrite {
		return "writing"
	}
	return "read"
}

type workspaceAccess struct {
	engine  *permissions.Engine
	confirm ConfirmFunc // nil fails closed
	review  *autoReviewer
	hooks   *hooks.Engine
	notify  func(notices ...string)
	// Children share the root's read set but own their write set, so none inherits the plan-directory write grant.
	read         *approvedDirectories
	write        *approvedDirectories
	sessionFiles func(path string) bool
	isolation    *worktreeIsolation
}

func (w *workspaceAccess) set(kind accessKind) *approvedDirectories {
	if kind == accessWrite {
		return w.write
	}
	return w.read
}

func (w *workspaceAccess) allows(kind accessKind, path string) bool {
	return w.set(kind).contains(path) || (kind == accessRead && w.write.contains(path))
}

func (w *workspaceAccess) grant(kind accessKind, target string) {
	w.set(kind).add(grantRoot(target))
}

// target is canonical (ResolveSandboxedPath's result); a trailing separator marks a directory, as in Bash approvals.
func (w *workspaceAccess) authorize(ctx context.Context, tool string, rawArgs json.RawMessage, target string, kind accessKind) (deny string, err error) {
	path := filepath.Clean(target)
	if w == nil {
		return failClosed(target), nil
	}
	if kind == accessRead && w.sessionFiles != nil && w.sessionFiles(path) {
		return "", nil
	}
	// Directories added to the session open to every turn; the saved allowlist is the local owner's authority and never pre-approves a remote origin, and bypass does only up to the remote ceiling, as in Engine.Decide.
	remote := w.engine != nil && w.engine.RemoteTurn()
	if w.allows(kind, path) {
		return "", nil
	}
	if w.engine != nil && !w.engine.PlanGated() {
		mode, session := w.engine.Mode(), w.engine.SessionMode()
		if remote {
			ceiling := w.engine.RemoteCeiling()
			mode, session = permissions.Clamp(mode, ceiling), permissions.Clamp(session, ceiling)
		}
		// A child of a bypass session asks no one, but a read-only child still never writes.
		if mode == permissions.ModeBypass || (session == permissions.ModeBypass && (kind == accessRead || mode != permissions.ModeReadOnly)) {
			return "", nil
		}
		// Auto mode reads anywhere unreviewed, its narrowed children too; where the data goes next is what the reviewer judges.
		if kind == accessRead && session == permissions.ModeAuto {
			return "", nil
		}
		// Only a path-scoped entry such as ReadFile(/data/**) widens the scope; a bare tool entry must not.
		if !remote && mode != permissions.ModePlan && w.engine.Allowlist().MatchesResolvedPath(tool, path) {
			return "", nil
		}
	}
	outside := kind.verb() + " outside the workspace"
	if w.review.applies() {
		return "", w.review.settle(ctx, tool, rawArgs, outsideFileConfirmReason)
	}
	if deny, settled := w.hookDecision(ctx, tool, rawArgs, outsideFileConfirmReason, outside); settled {
		return deny, nil
	}
	if w.confirm == nil {
		return failClosed(target), nil
	}
	set := w.set(kind)
	root, _ := grantRoot(target)
	for {
		pending, owner := set.begin(root)
		if pending == nil {
			return "", nil
		}
		if !owner {
			select {
			case <-pending.done:
				if set.contains(path) {
					return "", nil
				}
				continue
			case <-ctx.Done():
				return "Error: " + outside + " was interrupted by user", nil
			}
		}
		err := w.prompt(ctx, tool, target, outsideFileConfirmReason)
		// An AllowDir answer already reached the set through ApprovePathsFromCommand during the confirm.
		set.finish(root, pending)
		return "", err
	}
}

// hookDecision reports whether a PermissionRequest hook settled the call, with the denial text when it refused.
func (w *workspaceAccess) hookDecision(ctx context.Context, tool string, rawArgs json.RawMessage, reason, denied string) (deny string, settled bool) {
	allowed, feedback, resolved, notices := resolvePermissionRequest(ctx, w.hooks, tool, rawArgs, reason)
	if w.notify != nil {
		w.notify(notices...)
	}
	if !resolved {
		return "", false
	}
	if !allowed {
		return "Error: PermissionRequest hook denied " + denied + ": " + feedback, true
	}
	return "", true
}

func (w *workspaceAccess) prompt(ctx context.Context, tool, target, reason string) error {
	notifyPermissionPrompt(w.hooks, tool, reason)
	command := tool + " " + target
	if rej := refusal(w.confirm(ctx, tool, command, reason), command, reason); rej != nil {
		return rej
	}
	return nil
}

// The config check runs ahead of the outside-workspace ladder so a standing grant never reaches a settings file.
func (w *workspaceAccess) authorizeFileWrite(ctx context.Context, tool string, rawArgs json.RawMessage, workspace, resolved string, escaped error) (string, error) {
	if reason, denied := protectedPathReason(workspace, resolved); reason != "" {
		return w.authorizeProtected(ctx, tool, rawArgs, workspace, resolved, reason, denied)
	}
	if escaped != nil {
		return w.authorize(ctx, tool, rawArgs, resolved, accessWrite)
	}
	return "", nil
}

// Grants and allow rules are what the workspace settings files decide, so nothing standing lifts a write into them.
func (w *workspaceAccess) authorizeProtected(ctx context.Context, tool string, rawArgs json.RawMessage, workspace, target, reason, denied string) (string, error) {
	if w == nil {
		return failClosedProtected(target, denied), nil
	}
	if reason == userSettingsReason && w.engine != nil && w.engine.RemoteTurn() {
		return remoteSettingsRefused(w.hooks, tool, rawArgs), nil
	}
	if w.engine != nil && w.engine.TurnMode() == permissions.ModeBypass {
		// Except in a file ask and deny rules load from while one is set, since the write could drop it.
		if !hasAskOrDenyRules(w.engine) || !underAnyRoot(target, ruleFiles(workspace)) {
			return "", nil
		}
		reason, denied = ruleFileReason, ruleFileDenied
	}
	if w.review.applies() {
		return "", w.review.settle(ctx, tool, rawArgs, reason)
	}
	if deny, settled := w.hookDecision(ctx, tool, rawArgs, reason, denied); settled {
		return deny, nil
	}
	if w.confirm == nil {
		return failClosedProtected(target, denied), nil
	}
	return "", w.prompt(ctx, tool, target, reason)
}

// remoteSettingsRefused answers a remote turn changing the user's settings, as PATCH /v1/remote-policy and a remote ! command are; no person, reviewer, hook or mode lifts it.
func remoteSettingsRefused(engine *hooks.Engine, tool string, args json.RawMessage) string {
	return remoteRefused(engine, tool, args, remoteSettingsRefusal)
}

func remoteRefused(engine *hooks.Engine, tool string, args json.RawMessage, refusal string) string {
	engine.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(tool, "", args, refusal, "mode"))
	return "Error: " + refusal + "."
}

// opensLocalSession is why a remote turn may not run command, which runs piko, pw piko, pw agents or pw ai chats new however it is wrapped or spelled, or sets a variable to piko; "" when it doesn't.
func opensLocalSession(command string) string {
	calls, assigns, complete := permissions.CommandCalls(command)
	if !complete {
		return remoteUncheckedRefusal
	}
	// A program may run a variable's value, as git log does GIT_PAGER, so an inspection doesn't vouch for it.
	if slices.ContainsFunc(calls, runsPwSession) || slices.ContainsFunc(assigns, namesPiko) {
		return remoteSessionRefusal
	}
	return ""
}

// runsPwSession reports a call running pw's session commands as its program or after one, since a program such as caffeinate or srun runs the words after it; one the read-only check takes as an inspection, such as grep or echo, runs none of them.
func runsPwSession(words []string) bool {
	for i, word := range words {
		args := words[i+1:]
		switch {
		case pwWord(word):
		// With pw as the program, piko is one of pw's arguments, which pw's case reads (a pw elsewhere, as in env -u pw, may be an option's value).
		// A folder or package git, make, go or pnpm only reads runs nothing either, when that program comes first by name; any other piko counts.
		case namesPiko(word) && !pwWord(words[0]) && !pikoOperand(words, i):
			// The piko link beside pw runs pw piko, or pw itself when its arguments start with piko or code, which open a session too.
			args = append([]string{"piko"}, args...)
		default:
			continue
		}
		// xargs adds the words it reads after pw's, and find puts each path it finds in place of {}.
		after := func(program string) bool {
			return slices.ContainsFunc(words[:i], func(w string) bool { return strings.EqualFold(filepath.Base(w), program) })
		}
		xargs := after("xargs")
		if pwSessionCommand(args, i == 0 || xargs || after("find"), xargs) {
			return !callInspects(words)
		}
	}
	return false
}

func pwWord(word string) bool {
	name := strings.ToLower(filepath.Base(word))
	return name == "pw" || name == "pw.exe"
}

// namesPiko reports a word naming piko, or holding a value that starts with it, such as -exec=piko or core.pager=piko, or a git alias's !line that runs it.
func namesPiko(word string) bool {
	if host.Current().NamesPiko(word) || runsShellLine(word) {
		return true
	}
	for _, value, found := strings.Cut(word, "="); found; _, value, found = strings.Cut(value, "=") {
		if fields := strings.Fields(value); len(fields) > 0 && host.Current().NamesPiko(fields[0]) || runsShellLine(value) {
			return true
		}
	}
	return false
}

func runsShellLine(value string) bool {
	line, ok := strings.CutPrefix(value, "!")
	return ok && opensLocalSession(line) != ""
}

// pikoOperand reports words[i] as a folder or package its program only reads: git's or make's -C, a package go builds, tests, vets, lists or installs, or the packages pnpm's --filter selects and the folder its --dir names, before its command. The program must be words[0] by bare name, as the read-only check trusts only such a name.
func pikoOperand(words []string, i int) bool {
	switch words[0] {
	case "git":
		return dirOption(words, i, []string{"-C"}, nil, func(w string) bool { return slices.Contains(gitSwitches, w) }, false)
	case "make":
		// -j8 and -l2 hold their number.
		makeSwitch := func(w string) bool {
			return slices.Contains(makeSwitches, w) || len(w) > 2 && (w[1] == 'j' || w[1] == 'l') && strings.Trim(w[2:], "0123456789") == ""
		}
		return dirOption(words, i, []string{"-C", "--directory"}, []string{"-C", "--directory="}, makeSwitch, true)
	case "go":
		return goPackage(words, i)
	case "pnpm":
		// After its command, pnpm runs a word it doesn't know as a program and hands the rest to the script it runs.
		return dirOption(words, i, []string{"-F", "--filter", "--filter-prod", "-C", "--dir"}, []string{"--filter=", "--filter-prod=", "--dir="}, func(w string) bool { return slices.Contains(pnpmSwitches, w) }, false)
	}
	return false
}

var (
	// gitSwitches are git's options before its command that take no value.
	gitSwitches = []string{"-p", "-P", "--paginate", "--no-pager", "--bare", "--no-replace-objects", "--no-lazy-fetch", "--literal-pathspecs", "--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs", "--no-optional-locks", "--no-advice"}
	// makeSwitches are make's options that take no value.
	makeSwitches = []string{"-B", "-d", "-e", "-i", "-k", "-n", "-p", "-q", "-r", "-R", "-s", "-S", "-t", "-v", "-w", "-L", "--always-make", "--environment-overrides", "--ignore-errors", "--keep-going", "--just-print", "--dry-run", "--recon", "--print-data-base", "--question", "--no-builtin-rules", "--no-builtin-variables", "--silent", "--quiet", "--no-silent", "--stop", "--no-keep-going", "--touch", "--trace", "--print-directory", "--no-print-directory", "--warn-undefined-variables", "--check-symlink-times"}
	// goSwitches are the flags of go build, test, vet, list and install that take no value, without their dash.
	goSwitches = []string{"a", "n", "x", "v", "race", "msan", "asan", "cover", "work", "trimpath", "linkshared", "modcacherw", "json", "c", "failfast", "fullpath", "short", "benchmem", "m", "u", "e", "deps", "test", "find", "export", "compiled", "retracted", "versions"}
	// pnpmSwitches are pnpm's options before its command that take no value; -s stands for --reporter=silent.
	pnpmSwitches = []string{"-r", "--recursive", "-w", "--workspace-root", "-s", "--silent", "--aggregate-output", "--include-workspace-root"}
)

// dirOption reports words[i] as the folder an option in dirs names, or one in attached holds in its own word. A switch or an option with = stands alone and any other takes the next word, so one it doesn't know never turns a value into a folder; permute reads options past other arguments, as make does, where git stops at its command.
func dirOption(words []string, i int, dirs, attached []string, isSwitch func(string) bool, permute bool) bool {
	for j := 1; j <= i; j++ {
		switch w := words[j]; {
		case w == "--":
			return false
		case slices.Contains(dirs, w):
			if j+1 == i {
				return true
			}
			j++
		case j == i:
			return slices.ContainsFunc(attached, func(prefix string) bool { return strings.HasPrefix(w, prefix) })
		case !strings.HasPrefix(w, "-") || w == "-":
			if !permute {
				return false
			}
		case strings.Contains(w, "=") || isSwitch(w):
		default:
			j++
		}
	}
	return false
}

// goPackage reports words[i] as a package go builds, tests, vets, lists or installs: no flag's value, and before -args, which hands the rest to the test binary. A flag not known to take none takes the next word.
func goPackage(words []string, i int) bool {
	if !slices.Contains([]string{"build", "test", "vet", "list", "install"}, words[1]) {
		return false
	}
	for j := 2; j <= i; j++ {
		w := words[j]
		if !strings.HasPrefix(w, "-") || w == "-" {
			if j == i {
				return true
			}
			continue
		}
		switch name := strings.TrimPrefix(strings.TrimPrefix(w, "-"), "-"); {
		case w == "--" || name == "args":
			return false
		case strings.Contains(w, "=") || slices.Contains(goSwitches, name):
		default:
			j++
		}
	}
	return false
}

// callInspects reports a call the read-only check takes as an inspection, its words quoted back as bash reads them; a word that can't be quoted counts as running something.
func callInspects(words []string) bool {
	command, err := shellJoin(words)
	if err != nil {
		return false
	}
	_, ok := permissions.InspectsOnly(command)
	return ok
}

// shellJoin quotes words back into a command bash reads as those words.
func shellJoin(words []string) (string, error) {
	quoted := make([]string, len(words))
	for i, word := range words {
		q, err := syntax.Quote(word, syntax.LangBash)
		if err != nil {
			return "", fmt.Errorf("can't quote %q for bash: %w", word, err)
		}
		quoted[i] = q
	}
	return strings.Join(quoted, " "), nil
}

// pwSwitches are pw's flags cobra knows take no value while it looks for a subcommand.
var pwSwitches = []string{"-v", "--verbose", "--version"}

// pwSessionCommand reports pw's arguments naming a command that opens a session, read past flags as cobra finds a subcommand: a flag without = takes the word after it unless it is a switch. When open, a word only known as it runs may name one, and when more, so may words added after args.
func pwSessionCommand(args []string, open, more bool) bool {
	var named []string
	for i := 0; i < len(args) && pwSessionPrefix(named); i++ {
		switch word := args[i]; {
		case word == "" || word == "--" || strings.HasPrefix(word, "-") && strings.Contains(word, "="):
		case open && strings.ContainsAny(word, "$`*?[{("):
			return true
		case strings.HasPrefix(word, "--") || len(word) == 2 && word[0] == '-':
			if !slices.Contains(pwSwitches, word) {
				i++
			}
		case !strings.HasPrefix(word, "-"):
			named = append(named, word)
		}
	}
	switch {
	case len(named) > 0 && (named[0] == "piko" || named[0] == "code" || named[0] == "agents"):
		return true
	case len(named) == 3:
		return named[0] == "ai" && (named[1] == "chats" || named[1] == "conversations") && named[2] == "new"
	}
	return more && pwSessionPrefix(named)
}

// pwSessionPrefix reports pw's subcommand words so far as the start of one that opens a session.
func pwSessionPrefix(named []string) bool {
	switch len(named) {
	case 0:
		return true
	case 1:
		return named[0] == "ai"
	case 2:
		return named[0] == "ai" && (named[1] == "chats" || named[1] == "conversations")
	}
	return false
}

func failClosedProtected(target, denied string) string {
	hint := " Re-run with --permission-mode bypass-permissions to allow."
	if denied == ruleFileDenied {
		hint = ""
	}
	return "Error: " + denied + " (" + target + ") requires confirmation but cannot prompt in this mode." + hint
}

// protectedPathReason says why a write to resolved needs confirmation ahead of any grant, with the denial wording; "" when it doesn't.
func protectedPathReason(workspace, resolved string) (reason, denied string) {
	switch {
	case underAnyRoot(resolved, userSettingsRoots(workspace)) && !underAnyRoot(resolved, userSettingsExempt()):
		return userSettingsReason, userSettingsDenied
	case underAnyRoot(resolved, protectedConfigRoots(workspace)) && !underAnyRoot(resolved, protectedConfigExempt(workspace)):
		return protectedConfigReason, protectedConfigDenied
	case underAnyRoot(resolved, protectedMetadataRoots(workspace)) || inGitDir(resolved):
		return protectedMetadataReason, protectedMetadataDenied
	}
	return "", ""
}

// inGitDir reports a path with a .git component, the metadata of any repository, nested or not: git runs its hooks and the programs its config names later without review.
func inGitDir(path string) bool {
	for c := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		if runtime.GOOS == "windows" {
			// NTFS reads .git::$INDEX_ALLOCATION as .git.
			c, _, _ = strings.Cut(c, ":")
		}
		// Windows drops trailing dots and spaces, and a case-insensitive filesystem makes .GIT the same folder.
		if strings.EqualFold(strings.TrimRight(c, ". "), ".git") {
			return true
		}
	}
	return false
}

// protectedMetadataRoots are the repository's .git and the workspace's .aws: a hook, an fsmonitor or a credential written there runs or is used later without review.
func protectedMetadataRoots(workspace string) []string {
	return append(workspaceGitRoots(workspace), canonicalizeAncestor(filepath.Join(canonicalizePath(workspace), ".aws")))
}

// workspaceGitRoots are the git directories of the repository the workspace is in, from the nearest .git above it.
func workspaceGitRoots(workspace string) []string {
	if dotGit := dotGitAbove(workspace); dotGit != "" {
		return gitMetadataRoots(dotGit)
	}
	return nil
}

// dotGitAbove is the .git of the repository holding dir, under dir's resolved path, or "".
func dotGitAbove(dir string) string {
	for dir = canonicalizePath(dir); ; dir = filepath.Dir(dir) {
		dotGit := filepath.Join(dir, ".git")
		if _, err := os.Lstat(dotGit); err == nil {
			return dotGit
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

// gitMetadataRoots are .git and, when it is a file as in a linked worktree, the git directory it names and the common one holding the hooks and config.
func gitMetadataRoots(dotGit string) []string {
	roots := []string{canonicalizeAncestor(dotGit)}
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return roots
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return roots
	}
	gitDir = strings.TrimSpace(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(filepath.Dir(dotGit), gitDir)
	}
	roots = append(roots, canonicalizeAncestor(gitDir))
	if common, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		commonDir := strings.TrimSpace(string(common))
		if !filepath.IsAbs(commonDir) {
			commonDir = filepath.Join(gitDir, commonDir)
		}
		roots = append(roots, canonicalizeAncestor(commonDir))
	}
	return roots
}

// A workspace kept under a user root, such as ~/.agents/proj, keeps only its own roots; otherwise every file in it would confirm.
func protectedConfigRoots(workspace string) []string {
	return append(workspaceConfigRoots(workspace), userConfigRoots(workspace)...)
}

// workspaceConfigRoots are the workspace's own configuration: its .mcp.json and .agents, and what is loaded from above a subdirectory or worktree workspace, its ancestors' skills and the repository-root local file.
func workspaceConfigRoots(workspace string) []string {
	workspace = canonicalizePath(workspace)
	roots := []string{canonicalizeAncestor(filepath.Join(workspace, ".mcp.json")), canonicalizeAncestor(filepath.Join(workspace, ".agents"))}
	for _, loaded := range append(settings.WorkspaceSkillRoots(workspace), settings.ProjectSettingsPath(workspace, "settings.local.json")) {
		if resolved := canonicalizeAncestor(loaded); !underAnyRoot(resolved, roots) {
			roots = append(roots, resolved)
		}
	}
	return roots
}

// userConfigRoots are the user's own pw and agents configuration, apart from one holding the workspace.
func userConfigRoots(workspace string) []string {
	return rootsAroundWorkspace(canonicalizePath(workspace), userConfigPaths())
}

// userConfigPaths are the user's own pw and agents configuration folders, as pw spells them.
func userConfigPaths() []string {
	var user []string
	if base, err := xdg.ConfigBase(); err == nil {
		user = append(user, filepath.Join(base, "pw"), filepath.Join(base, "agents"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		user = append(user, filepath.Join(home, ".agents"))
	}
	return user
}

func userSettingsRoots(workspace string) []string {
	return rootsAroundWorkspace(canonicalizePath(workspace), userSettingsPaths())
}

// userSettingsPaths are pw's directory, with code.json and the credentials beside it, the file the user's hooks load from, and what of pw's state directory widens a turn's reach, as the shell names them.
func userSettingsPaths() []string {
	var user []string
	if p, err := settings.ReadPath(); err == nil {
		user = append(user, filepath.Dir(p))
	}
	if p, err := configdirs.UserSettings(); err == nil {
		user = append(user, p)
	}
	return append(user, userStatePaths()...)
}

// userStatePaths are the daemon's sockets, whose API changes the user's settings, the hooks the user trusted, the git config that keeps nested repositories' programs switched off, and the session store, whose transcripts and records the reviewer trusts.
func userStatePaths() []string {
	out := stateDirSockets()
	if p, err := hooksTrustPath(); err == nil {
		out = append(out, p)
	}
	if p, err := appdirs.StatePath(gitSwitchOffDir); err == nil {
		out = append(out, p)
	}
	if p, err := sessionDirPath(); err == nil {
		out = append(out, p)
	}
	return out
}

// userSettingsHolders are pw's state and config directories, the folder of the user's hooks file, and their parents below the home directory, which hold the user's settings: a move, copy or extraction into one reaches them, and moving one moves them. One holding the workspace is left out, as rootsAroundWorkspace leaves out a root, or every command naming it would be refused.
func userSettingsHolders(workspace string) []string {
	var homes []string
	if home, err := os.UserHomeDir(); err == nil {
		homes = []string{home, canonicalizeAncestor(home)}
	}
	workspace = canonicalizePath(workspace)
	// piko's own worktrees are in its state directory, so the exception would open it to every session started in one.
	if pwWorktreesDir(workspace) != "" {
		workspace = ""
	}
	var out []string
	add := func(dir string) {
		for ; filepath.IsAbs(dir); dir = filepath.Dir(dir) {
			resolved := canonicalizeAncestor(dir)
			if underRoot(workspace, resolved) {
				return
			}
			if !slices.Contains(out, resolved) {
				out = append(out, resolved)
			}
			parent := filepath.Dir(dir)
			if !slices.ContainsFunc(homes, func(home string) bool { return !strings.EqualFold(parent, home) && underRoot(parent, home) }) {
				return
			}
		}
	}
	var dirs []string
	if dir, err := appdirs.StatePath(); err == nil {
		dirs = append(dirs, dir)
	}
	if p, err := settings.ReadPath(); err == nil {
		dirs = append(dirs, filepath.Dir(p))
	}
	if p, err := configdirs.UserSettings(); err == nil {
		dirs = append(dirs, filepath.Dir(p))
	}
	// Walked as spelled and as resolved: a link on either path moves what it holds when it is moved.
	for _, dir := range dirs {
		add(dir)
		add(canonicalizeAncestor(dir))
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
		exempt[i] = canonicalizeAncestor(dir)
	}
	return exempt
}

func rootsAroundWorkspace(workspace string, user []string) []string {
	var roots []string
	for _, root := range user {
		if root = canonicalizeAncestor(root); filepath.IsAbs(root) && !underRoot(workspace, root) {
			roots = append(roots, root)
		}
	}
	return roots
}

func underAnyRoot(path string, roots []string) bool {
	return slices.ContainsFunc(roots, func(root string) bool { return underRoot(path, root) })
}

// Case is folded because a case-insensitive filesystem makes .Agents the same directory.
func underRoot(path, root string) bool {
	if len(path) < len(root) || !strings.EqualFold(path[:len(root)], root) {
		return false
	}
	return len(path) == len(root) || path[len(root)] == filepath.Separator
}

// Inspections keep the ordinary shell confirm; other commands naming piko's config confirm ahead of any rule, except in bypass, which a remote turn has only under a bypass ceiling.
func protectedConfigWrite(engine *permissions.Engine, v permissions.BashValidationResult, command, workspace, workdir string) string {
	if engine.TurnMode() == permissions.ModeBypass {
		return ""
	}
	return changesProtectedConfig(v, command, workspace, workdir)
}

func changesProtectedConfig(v permissions.BashValidationResult, command, workspace, workdir string) string {
	if onlyInspects(v, command) {
		return ""
	}
	if reason := namesProtectedConfig(command, workspace, workdir); reason != "" {
		return reason
	}
	// git writes a repository's config or hooks without naming a .git path.
	return setsGitProgram(command, workdir)
}

// changesUserSettings reports a command, read with its environment overrides, that names the user's settings for more than inspecting them.
func changesUserSettings(v permissions.BashValidationResult, command, workspace, workdir string, env map[string]string) bool {
	if onlyInspects(v, command) {
		return false
	}
	read := shellPaths(command, workdir, env)
	words := read.without(read.programs)
	return namesRoot(words, workdir, userSettingsRoots(workspace), userSettingsExempt()...) || namesDir(words, workdir, userSettingsHolders(workspace))
}

func onlyInspects(v permissions.BashValidationResult, command string) bool {
	_, inspects := permissions.InspectsOnly(command)
	return inspects && v.Risk == permissions.BashRiskReadOnly
}

// uncheckedPathsReason confirms a command whose paths the guard can't all read.
const uncheckedPathsReason = "names paths piko can't check against its own configuration"

const (
	// maxPathFields caps the paths, and the word expansions, read from one command.
	maxPathFields = 4096
	// maxGlobEntries caps the directory entries globbing reads, so a glob over a network filesystem stays cheap.
	maxGlobEntries = 4096
	// maxWordBraces caps a word's unquoted braces; splitting them costs memory quadratic in their number.
	maxWordBraces = 256
	// maxShellSources caps the commands read from one, counting each eval or sh -c argument it runs.
	maxShellSources = 16
	// maxOptionCluster caps the letters of a short-option cluster such as -sSo whose value may follow any of them.
	maxOptionCluster = 8
	// maxVarBytes caps a value the guard tracks: the guard expands in the daemon's own memory, and x=$x$x doubles x each time.
	maxVarBytes = 4096
	// maxWordParams caps a word's parameter expansions, each of which adds up to a tracked value.
	maxWordParams = 64
	// maxReplBytes caps the literal replacement of a ${x//pat/repl}, which can stand in for every character of x.
	maxReplBytes = 16
	// maxExpandedBytes caps what all of one command's words expand to.
	maxExpandedBytes = 16 << 20
	// maxShellDirs caps the directories a command's relative paths are read under.
	maxShellDirs = 8
)

var (
	errTooManyBraces = errors.New("too many braces to expand")
	errValueTooLong  = errors.New("value too long to track")
)

// namesProtectedConfig reads command as bash does and answers why it may touch piko's configuration; "" when it doesn't.
func namesProtectedConfig(command, workspace, workdir string) string {
	read := shellPaths(command, workdir, nil)
	protections := []struct {
		roots, exempt []string
		// anyGitDir counts a path in any repository's .git too, not only the workspace's.
		anyGitDir bool
		// reasons say how the command names a path: as a word of its own, as the script an interpreter runs, or in inline code.
		reasons [3]string
	}{
		{userSettingsRoots(workspace), userSettingsExempt(), false, [3]string{userSettingsReason, userSettingsScriptReason, userSettingsCodeReason}},
		{protectedConfigRoots(workspace), protectedConfigExempt(workspace), false, [3]string{protectedConfigReason, protectedConfigScriptReason, protectedConfigCodeReason}},
		{protectedMetadataRoots(workspace), nil, true, [3]string{protectedMetadataReason, protectedMetadataScriptReason, protectedMetadataCodeReason}},
	}
	for i, words := range []shellReading{
		read.without(read.programs, read.scripts, read.inlineCode),
		read.without(read.programs, read.inlineCode),
		read.without(read.programs),
	} {
		// A word the guard couldn't read may name more than a script or inline code does.
		if i > 0 && !read.complete {
			return uncheckedPathsReason
		}
		for _, protected := range protections {
			if namesRoot(words, workdir, protected.roots, protected.exempt...) || protected.anyGitDir && namesGitDir(words, workdir) {
				return protected.reasons[i]
			}
		}
	}
	return ""
}

// protectedConfigExempt is the folder inside .agents that holds no configuration: the worktrees EnterWorktree makes.
func protectedConfigExempt(workspace string) []string {
	return []string{canonicalizeAncestor(filepath.Join(canonicalizePath(workspace), ".agents", "worktrees"))}
}

// namesRoot reports a command naming a path in roots, leaving out what lies in exempt.
func namesRoot(read shellReading, workdir string, roots []string, exempt ...string) bool {
	for resolved := range namedPaths(read, workdir) {
		if underAnyRoot(resolved, roots) && !underAnyRoot(resolved, exempt) {
			return true
		}
	}
	return slices.ContainsFunc(read.globs, func(p string) bool {
		return slices.ContainsFunc(read.dirs, func(dir string) bool {
			return patternNamesRoot(dir, p, roots, read.dotGlob, false) && !globWithin(dir, p, exempt)
		})
	})
}

// namesDir reports a command naming one of dirs itself, or a glob that can match one.
func namesDir(read shellReading, workdir string, dirs []string) bool {
	if len(dirs) == 0 {
		return false
	}
	for resolved := range namedPaths(read, workdir) {
		if slices.ContainsFunc(dirs, func(dir string) bool { return strings.EqualFold(resolved, dir) }) {
			return true
		}
	}
	return slices.ContainsFunc(read.globs, func(p string) bool {
		return slices.ContainsFunc(read.dirs, func(dir string) bool {
			return patternNamesRoot(dir, p, dirs, read.dotGlob, true)
		})
	})
}

// namesGitDir reports a command naming a path in any repository's .git, or a glob that could name one.
func namesGitDir(read shellReading, workdir string) bool {
	for resolved := range namedPaths(read, workdir) {
		if inGitDir(resolved) {
			return true
		}
	}
	return slices.ContainsFunc(read.globs, func(p string) bool {
		return slices.ContainsFunc(read.dirs, func(dir string) bool {
			glob := p
			if !strings.HasPrefix(glob, "/") {
				glob = pattern.QuoteMeta(dir, 0) + "/" + glob
			}
			return slices.ContainsFunc(globComponents(glob), func(c string) bool {
				return componentsMatch([]string{strings.ToLower(c)}, []string{".git"}, read.dotGlob)
			})
		})
	})
}

// globWithin reports a glob whose literal leading directories lie in one of roots, with no .. after them, so it matches nothing outside them.
func globWithin(workdir, glob string, roots []string) bool {
	if len(roots) == 0 {
		return false
	}
	if !strings.HasPrefix(glob, "/") {
		glob = pattern.QuoteMeta(workdir, 0) + "/" + glob
	}
	comps := strings.Split(strings.TrimPrefix(glob, "/"), "/")
	prefix := []string{"/"}
	for i, c := range comps {
		if pattern.HasMeta(c, 0) {
			if slices.Contains(comps[i:], "..") {
				return false
			}
			break
		}
		prefix = append(prefix, unescapeGlob(c))
	}
	return underAnyRoot(canonicalizeAncestor(filepath.Join(prefix...)), roots)
}

// namedPaths are the paths a command's reading names, resolved, each once.
func namedPaths(read shellReading, workdir string) iter.Seq[string] {
	return func(yield func(string) bool) {
		seen := map[string]bool{}
		for _, path := range read.named {
			for _, value := range optionValues(path) {
				for _, candidate := range read.under(value) {
					if seen[candidate] {
						continue
					}
					seen[candidate] = true
					if !yield(read.resolve(workdir, candidate)) {
						return
					}
				}
			}
		}
	}
}

// resolve is candidate resolved against workdir, read from the filesystem once per reading.
func (r shellReading) resolve(workdir, candidate string) string {
	key := [2]string{workdir, candidate}
	if resolved, ok := r.resolved[key]; ok {
		return resolved
	}
	resolved, _ := ResolveSandboxedPath(workdir, candidate)
	if r.resolved != nil {
		r.resolved[key] = resolved
	}
	return resolved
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

// shellEnv is the environment a command starts with and what it assigns on the way, in order, as bash runs straight-line code.
type shellEnv struct {
	expand.Environ
	set map[string]expand.Variable
	// overflow is set once a value went untracked for its size.
	overflow bool
}

func (e *shellEnv) Get(name string) expand.Variable {
	if vr, ok := e.set[name]; ok {
		return vr
	}
	return e.Environ.Get(name)
}

// Each lists the assigned variables after the inherited ones they shadow, as ${!prefix*} reads them.
func (e *shellEnv) Each(f func(name string, vr expand.Variable) bool) {
	more := true
	e.Environ.Each(func(name string, vr expand.Variable) bool {
		more = f(name, vr)
		return more
	})
	for name, vr := range e.set {
		if !more || !f(name, vr) {
			return
		}
	}
}

// Set takes what the command assigns, and what an expansion such as ${x:=v} or $((x=1)) does.
func (e *shellEnv) Set(name string, vr expand.Variable) error {
	size := len(vr.Str)
	for _, s := range vr.List {
		size += len(s)
	}
	if size > maxVarBytes {
		e.overflow = true
		return errValueTooLong
	}
	e.set[name] = vr
	return nil
}

// shellReading is what the guard reads from a command.
type shellReading struct {
	named, globs []string
	// programs index the entries of named that a call only runs.
	programs []int
	// scripts index the entries of named that an interpreter runs as its script.
	scripts []int
	// inlineCode index the entries of named read as text from an interpreter's code.
	inlineCode []int
	// dirs are where a relative path may resolve: the workdir first, then each directory the command changes to.
	dirs []string
	// gitDirs are where a git call is pointed with -C, --git-dir, --work-tree, GIT_DIR or GIT_WORK_TREE.
	gitDirs []string
	// gitCalls are the git calls, by where each looks for its repository.
	gitCalls []gitCall
	// unknownDir is set when the command moves to a directory the guard can't read.
	unknownDir bool
	// opaque says why the guard can't tell from the text what the command runs, or where it points git.
	opaque string
	// dotGlob is set once the command lets a wildcard match a leading dot.
	dotGlob bool
	// unboundVars is set when the command reads a variable neither it nor its environment sets, as a for loop's, read's or printf -v's, which holds a value only known when it runs.
	unboundVars bool
	complete    bool
	// resolved holds the paths resolved so far, by workdir and path; the copies without makes share it, so a guard resolves each path once.
	resolved map[[2]string]string
}

// without leaves out the entries of named at these indexes, for a guard on what the command changes; a deny rule covers running a file too, so it reads them all.
func (r shellReading) without(indexes ...[]int) shellReading {
	drop := map[int]bool{}
	for _, at := range slices.Concat(indexes...) {
		drop[at] = true
	}
	var kept []string
	for i, path := range r.named {
		if !drop[i] {
			kept = append(kept, path)
		}
	}
	r.named = kept
	return r
}

// under is path as each directory the command may run from reads it.
func (r shellReading) under(path string) []string {
	if filepath.IsAbs(path) || len(r.dirs) < 2 {
		return []string{path}
	}
	out := []string{path}
	for _, dir := range r.dirs[1:] {
		out = append(out, filepath.Join(dir, path))
	}
	return out
}

// shellPaths expands command's words as bash would, run with these environment overrides: the paths they name, the globs among them, where the command moves, and whether every word was read.
func shellPaths(command, workdir string, overrides map[string]string) shellReading {
	home, _ := os.UserHomeDir()
	pairs := os.Environ()
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		pairs = append(pairs, name+"="+overrides[name])
	}
	// mvdan reads ~+ and ~- as the homes of users named + and -.
	pairs = append(pairs, "PWD="+workdir, "HOME="+home, "HOME +="+workdir)
	if old := env.OldPWD(); old != "" {
		pairs = append(pairs, "HOME -="+old)
	}
	env := &shellEnv{Environ: expand.ListEnviron(pairs...), set: map[string]expand.Variable{}}
	budget := maxGlobEntries
	// exhausted is set once a glob may have matched less than bash would, past the budget.
	exhausted := false
	cfg := &expand.Config{
		Env: env,
		// A substitution's output is unknown until it runs; the words inside it are read where they stand.
		CmdSubst:  func(io.Writer, *syntax.CmdSubst) error { return nil },
		ProcSubst: func(*syntax.ProcSubst) (string, error) { return os.DevNull, nil },
		// Bash matches nothing in a directory it can't read. Only a directory is opened: opening a FIFO blocks until a writer comes.
		ReadDir2: func(dir string) ([]fs.DirEntry, error) {
			if budget <= 0 {
				exhausted = true
				return nil, nil
			}
			if info, err := os.Stat(dir); err != nil || !info.IsDir() {
				return nil, nil
			}
			f, err := os.Open(dir)
			if err != nil {
				return nil, nil
			}
			defer f.Close()
			entries, _ := f.ReadDir(budget)
			if budget -= len(entries); budget <= 0 {
				exhausted = true
			}
			return entries, nil
		},
	}
	// What names a call, an assignment's value and a -c argument are read unglobbed; Literal would keep unquoted backslashes.
	whole := *cfg
	whole.ReadDir2 = nil
	read := shellReading{dirs: []string{workdir}, complete: true, resolved: map[[2]string]string{}}
	spent := 0
	// fields expands words, counting what they expand to against maxExpandedBytes.
	fields := func(cfg *expand.Config, words ...*syntax.Word) ([]string, error) {
		if spent > maxExpandedBytes || slices.ContainsFunc(words, unboundedWord) {
			return nil, errValueTooLong
		}
		out, err := expand.Fields(cfg, words...)
		for _, f := range out {
			spent += len(f)
		}
		if spent > maxExpandedBytes {
			return nil, errValueTooLong
		}
		return out, err
	}
	// value is an assignment's value, whose word already met maxPathFields as it was read, since bash expands no braces in it.
	value := func(words ...*syntax.Word) (string, bool) {
		out, err := fields(&whole, words...)
		return strings.Join(out, " "), err == nil
	}
	// argFields expands a word read ahead of its turn, as a call's argument or an array's element, under a brace cap of its own.
	aheadExpansions := 0
	argFields := func(cfg *expand.Config, word *syntax.Word) ([]string, bool) {
		var out []string
		for alt, err := range wordAlternatives(cfg, word) {
			if aheadExpansions++; err != nil || aheadExpansions > maxPathFields {
				read.complete = false
				return nil, false
			}
			f, err := fields(cfg, alt)
			if spent > maxExpandedBytes {
				read.complete = false
				return nil, false
			}
			if err != nil {
				read.complete = false
				continue
			}
			out = append(out, f...)
		}
		return out, true
	}
	setString := func(name, v string) {
		_ = env.Set(name, expand.Variable{Set: true, Kind: expand.String, Str: v})
	}
	opaque := func(why string) {
		if read.opaque == "" {
			read.opaque = why
		}
	}
	// unknown reports a word whose value is only known when the command runs: a substitution, or a variable nothing sets.
	unknown := func(word *syntax.Word) bool {
		found := false
		syntax.Walk(word, func(node syntax.Node) bool {
			switch n := node.(type) {
			case *syntax.CmdSubst, *syntax.ProcSubst:
				found = true
			case *syntax.ParamExp:
				found = n.Param == nil || n.Excl || !env.Get(n.Param.Value).IsSet()
			}
			return !found
		})
		return found
	}
	// gitOptionUnknown reports a word the guard can't read where git takes the options that point it somewhere: before its subcommand.
	gitOptionUnknown := func(words []*syntax.Word, fields [][]string) bool {
		value := false
		for i, word := range words {
			if unknown(word) {
				return true
			}
			for _, f := range fields[i] {
				switch {
				case value:
					value = false
				case f == "--" || !strings.HasPrefix(f, "-"):
					return false
				default:
					value = !strings.Contains(f, "=") && permissions.GitGlobalFlagTakesValue(f)
				}
			}
		}
		return false
	}
	pwd := workdir
	var pushed []string
	sources := []string{command}
	for _, name := range []string{"BASH_ENV", "ENV"} {
		// Bash reads the file these name, expanded as a word.
		if v := overrides[name]; v != "" {
			sources = append(sources, ": "+v)
		}
	}
	// moveTo follows a cd or pushd, so $PWD, ~+ and globs read the new directory and relative paths are read under it too.
	moveTo := func(dir string) {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(pwd, dir)
		}
		setString("HOME -", pwd)
		setString("OLDPWD", pwd)
		pwd = dir
		setString("PWD", pwd)
		setString("HOME +", pwd)
		if slices.Contains(read.dirs, pwd) {
			return
		}
		if len(read.dirs) == maxShellDirs {
			// A directory left unread is one a later git call could run in unchecked.
			read.complete, read.unknownDir = false, true
			return
		}
		read.dirs = append(read.dirs, pwd)
	}
	// readGit reads where a git call with these arguments points git, with the variables its prefix or a wrapper such as env set for it; unknown is set when the wrapper moves it or fills its arguments in as it runs.
	readGit := func(args, assigned []string, unknown bool) {
		read.gitDirs = append(read.gitDirs, permissions.GitDirectories(args, pwd)...)
		for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE"} {
			if v := env.Get(name); v.IsSet() && v.String() != "" {
				read.gitDirs = append(read.gitDirs, absPath(pwd, v.String()))
			}
		}
		for _, a := range assigned {
			if k, v, ok := strings.Cut(a, "="); ok && v != "" && (k == "GIT_DIR" || k == "GIT_WORK_TREE") {
				read.gitDirs = append(read.gitDirs, absPath(pwd, v))
			}
		}
		call := gitCallFrom(args, pwd)
		call.unknown = unknown
		// git reads a relative one where it runs, after any -C. An inherited one is the user's own setup; only what this command sets counts: the Bash tool's env, an assignment, its prefix or a wrapper, the last winning.
		base := cmp.Or(call.dir, pwd)
		for _, name := range []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_TEMPLATE_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"} {
			v := overrides[name]
			if set, ok := env.set[name]; ok {
				v = set.String()
			}
			for _, a := range assigned {
				if value, ok := strings.CutPrefix(a, name+"="); ok {
					v = value
				}
			}
			switch {
			case v == "":
			case name == "GIT_TEMPLATE_DIR":
				call.config = append(call.config, "init.templatedir="+v)
			case name == "GIT_INDEX_FILE":
				call.indexFile = v
			case name == "GIT_WORK_TREE":
				// --work-tree overrides it.
				if call.workTree == "" {
					call.workTree = absPath(base, v)
				}
			case name == "GIT_COMMON_DIR":
				call.commonDir = absPath(base, v)
			case call.gitDir == "":
				// --git-dir overrides it.
				call.gitDir = absPath(base, v)
			}
		}
		read.gitCalls = append(read.gitCalls, call)
	}
	readCall := func(args, prefix []string) {
		if at := wrappedGit(args); at > 0 {
			readGit(args[at+1:], append(slices.Clone(prefix), args[1:at]...), slices.ContainsFunc(args[:at], movesOrFills))
		}
		switch name := filepath.Base(args[0]); name {
		case "cd", "pushd":
			dir, known := cdTarget(name, args[1:], home)
			if !known {
				read.complete, read.unknownDir = false, true
				return
			}
			if name == "pushd" {
				pushed = append(pushed, pwd)
			}
			moveTo(cdPathTarget(dir, pwd, env.Get("CDPATH").String()))
		case "popd":
			if n := len(pushed); n > 0 {
				moveTo(pushed[n-1])
				pushed = pushed[:n-1]
			}
		case "git":
			readGit(args[1:], prefix, false)
		case "shopt":
			if slices.Contains(args, "dotglob") {
				read.dotGlob, cfg.DotGlob = true, true
			}
			cfg.GlobStar = cfg.GlobStar || slices.Contains(args, "globstar")
			cfg.NoCaseGlob = cfg.NoCaseGlob || slices.Contains(args, "nocaseglob")
		}
		// zsh's ** matches at any depth unasked.
		if slices.ContainsFunc(args, func(a string) bool { return strings.EqualFold(filepath.Base(a), "zsh") }) {
			cfg.GlobStar = true
		}
		for _, script := range append(permissions.ShellScripts(args), permissions.HeldScripts(args)...) {
			// A line with nothing left to unquote reads back as itself.
			if !slices.Contains(sources, script) {
				sources = append(sources, script)
			}
		}
		for _, code := range interpreterCode(args) {
			for _, token := range splitShellOperators(code) {
				read.inlineCode = append(read.inlineCode, len(read.named))
				read.named = append(read.named, token)
			}
		}
		if len(read.named) > maxPathFields {
			read.named, read.complete = read.named[:maxPathFields], false
		}
	}
	expansions := 0
	programs, scripts := map[*syntax.Word]bool{}, map[*syntax.Word]bool{}
	for i := 0; i < len(sources); i++ {
		if i == maxShellSources {
			read.complete = false
			return read
		}
		parsed := commandWords(sources[i])
		read.named = append(read.named, parsed.unparsed...)
		read.complete = read.complete && parsed.complete
		if len(parsed.unparsed) > 0 {
			opaque("part of it doesn't parse as bash")
		}
		if parsed.opaque != "" {
			opaque(parsed.opaque)
		}
		for _, name := range parsed.unbound {
			read.unboundVars = read.unboundVars || !env.Environ.Get(name).IsSet()
		}
		for _, w := range parsed.words {
			switch {
			case w.call != nil:
				var args []string
				var perWord [][]string
				readAll := true
				for _, word := range w.call {
					out, ok := argFields(&whole, word)
					if !ok {
						readAll = false
						break
					}
					args = append(args, out...)
					perWord = append(perWord, out)
				}
				if !readAll {
					opaque("piko can't expand all of its words")
				}
				if readAll && len(args) > 0 {
					// {tee,.mcp.json} is two words, the second an argument, so only a word that stays one is the program alone.
					programs[w.call[0]] = len(perWord[0]) == 1
					if len(perWord) > 1 && runsScript(perWord[0], perWord[1]) {
						scripts[w.call[1]] = true
					}
					// A substitution reads as empty here, which would turn cd "$(...)" into a cd that stays put.
					name := filepath.Base(args[0])
					if (name == "cd" || name == "pushd") && slices.ContainsFunc(w.call[1:], substitutes) {
						read.unknownDir = true
					}
					switch {
					case name == "git" && gitOptionUnknown(w.call[1:], perWord[1:]):
						opaque("an option git reads before its subcommand is only known when the command runs")
					case name == "eval" && slices.ContainsFunc(w.call[1:], substitutes):
						opaque("eval runs text a substitution produces")
					case len(permissions.ShellScripts(args)) > 0 && slices.ContainsFunc(w.call[1:], substitutes):
						opaque("the script it hands a shell holds a substitution's output")
					}
					var prefix []string
					if name == "git" || wrappedGit(args) > 0 {
						for _, a := range w.prefix {
							if a.Name == nil || a.Value == nil || !slices.Contains([]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_TEMPLATE_DIR", "GIT_INDEX_FILE"}, a.Name.Value) {
								continue
							}
							if v, ok := value(a.Value); ok && v != "" {
								prefix = append(prefix, a.Name.Value+"="+v)
							}
						}
					}
					calls := len(read.gitCalls)
					readCall(args, prefix)
					if slices.ContainsFunc(w.call[1:], computedWord) {
						for i := calls; i < len(read.gitCalls); i++ {
							read.gitCalls[i].computed = true
						}
					}
				}
				continue
			case w.array != nil:
				// Elements are split and globbed as arguments are; an index such as [3]= is read as the next element.
				var list []string
				for _, el := range w.array.Array.Elems {
					if el.Value == nil {
						continue
					}
					if out, ok := argFields(cfg, el.Value); ok {
						list = append(list, out...)
					}
				}
				if w.array.Append {
					list = append(slices.Clone(env.Get(w.array.Name.Value).List), list...)
				}
				_ = env.Set(w.array.Name.Value, expand.Variable{Set: true, Kind: expand.Indexed, List: list})
				continue
			}
			if unboundedWord(w.word) {
				read.named = append(read.named, splitShellOperators(printWord(w.word))...)
				read.complete = false
				continue
			}
			for alt, err := range wordAlternatives(cfg, w.word) {
				if expansions++; err != nil || expansions > maxPathFields {
					read.complete = false
					return read
				}
				out, err := fields(cfg, alt)
				if errors.Is(err, errValueTooLong) {
					read.complete = false
					return read
				}
				if err != nil {
					// A word the guard can't expand is read as typed, and may name more.
					read.named = append(read.named, splitShellOperators(printWord(alt))...)
					read.complete = false
					continue
				}
				if programs[w.word] && len(out) == 1 {
					read.programs = append(read.programs, len(read.named))
				}
				if scripts[w.word] && len(out) == 1 {
					read.scripts = append(read.scripts, len(read.named))
				}
				if read.named = append(read.named, out...); len(read.named) > maxPathFields {
					read.complete = false
					return read
				}
				if p, err := expand.Pattern(cfg, alt); err == nil && pattern.HasMeta(p, 0) {
					read.globs = append(read.globs, p)
				}
			}
			if a := w.assign; a != nil {
				if a.Name.Value == "GLOBIGNORE" {
					// Bash turns dotglob on with it.
					read.dotGlob, cfg.DotGlob = true, true
				}
				if a.Index != nil {
					// Which element a[i]= sets is arithmetic the guard doesn't follow.
					read.complete = false
					continue
				}
				if v, ok := value(w.word); ok {
					if a.Append {
						v = env.Get(a.Name.Value).String() + v
					}
					setString(a.Name.Value, v)
				}
			}
		}
	}
	read.complete = read.complete && !env.overflow && !exhausted
	return read
}

// substitutes reports a word holding a command or process substitution, whose output is only known when it runs.
func substitutes(word *syntax.Word) bool {
	found := false
	syntax.Walk(word, func(node syntax.Node) bool {
		switch node.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			found = true
		}
		return !found
	})
	return found
}

// unboundedWord reports a word whose expansion the guard can't keep small: too many parameters, or a ${x//pat/repl} whose replacement isn't a short literal, which multiplies one value by another.
func unboundedWord(word *syntax.Word) bool {
	params, unbounded := 0, false
	syntax.Walk(word, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			return false
		case *syntax.ParamExp:
			params++
			if r := n.Repl; r != nil && r.With != nil && len(r.With.Parts) > 0 {
				if lit := r.With.Lit(); lit == "" || len(lit) > maxReplBytes {
					unbounded = true
				}
			}
		}
		return !unbounded && params <= maxWordParams
	})
	return unbounded || params > maxWordParams
}

// shellWord is a word the guard reads, with the assignment it is the value of; or, read ahead of their words, a simple command or an array assignment.
type shellWord struct {
	word   *syntax.Word
	assign *syntax.Assign
	call   []*syntax.Word
	// prefix are the call's own assignments, as in GIT_DIR=x git log, which are read after it.
	prefix []*syntax.Assign
	array  *syntax.Assign
}

// parsedCommand is a command's words in the order bash reads them, and any lines the parser couldn't read, split as typed.
type parsedCommand struct {
	words    []shellWord
	unparsed []string
	// unbound are the variables the command reads that nothing in it assigns, which hold a path only known when it runs unless the environment sets them.
	unbound  []string
	complete bool
	// opaque says why the text doesn't spell out what the command runs: a command name computed when it runs, or an expansion that can run one.
	opaque string
}

// gitWrappers run the command their arguments name, as env, nice or sudo do.
var gitWrappers = map[string]bool{
	"env": true, "command": true, "exec": true, "builtin": true, "nohup": true, "nice": true, "time": true,
	"timeout": true, "stdbuf": true, "setsid": true, "ionice": true, "sudo": true, "doas": true, "flock": true,
	"taskset": true, "chrt": true, "noglob": true, "xargs": true,
}

// wrappedGit is where git stands in a call a wrapper runs it from, or 0.
func wrappedGit(args []string) int {
	if !gitWrappers[filepath.Base(args[0])] {
		return 0
	}
	for i, a := range args[1:] {
		if filepath.Base(a) == "git" {
			return i + 1
		}
	}
	return 0
}

// computedWord reports a word holding an expansion, whose value is only known when the command runs.
func computedWord(word *syntax.Word) bool {
	found := false
	syntax.Walk(word, func(node syntax.Node) bool {
		switch node.(type) {
		case *syntax.ParamExp, *syntax.CmdSubst, *syntax.ProcSubst, *syntax.ArithmExp:
			found = true
		}
		return !found
	})
	return found
}

// commandWords parses command as bash, a line at a time when the whole fails, since bash runs the lines before a syntax error.
func commandWords(command string) parsedCommand {
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	var parsed parsedCommand
	assigns := map[*syntax.Word]*syntax.Assign{}
	// mvdan skips ${x@P}, @K and @k and differs from bash on @Q and @E, so a command using any of them is unchecked.
	transforms := false
	// refs are the variables read outside heredoc text; a whole one is a word to itself, as "$f" is.
	var refs []*syntax.ParamExp
	whole := map[*syntax.ParamExp]bool{}
	bound, loops := map[string]bool{}, map[string]bool{}
	inHeredoc := false
	var visit func(syntax.Node) bool
	visit = func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.ParamExp:
			transforms = transforms || n.Exp != nil && n.Exp.Op == syntax.OtherParamOps
			if !inHeredoc {
				refs = append(refs, n)
			}
			if n.Excl && n.Names == 0 && n.Index == nil && parsed.opaque == "" {
				parsed.opaque = "a ${!name} expansion reads a variable another one names, whose subscript can run a command"
			}
		case *syntax.CmdSubst:
			if (n.TempFile || n.ReplyVar) && parsed.opaque == "" {
				parsed.opaque = "a ${ command; } substitution runs a command in the shell itself"
			}
		case *syntax.Word:
			parsed.words = append(parsed.words, shellWord{word: n, assign: assigns[n]})
			if p := wholeParam(n); p != nil {
				whole[p] = true
			}
		case *syntax.WordIter:
			loops[n.Name.Value] = true
		case *syntax.BinaryArithm:
			if w, ok := n.X.(*syntax.Word); ok && (n.Op == syntax.Assgn || n.Op >= syntax.AddAssgn && n.Op <= syntax.PowAssgn) {
				bound[w.Lit()] = true
			}
		case *syntax.UnaryArithm:
			if w, ok := n.X.(*syntax.Word); ok && (n.Op == syntax.Inc || n.Op == syntax.Dec) {
				bound[w.Lit()] = true
			}
		case *syntax.Assign:
			if n.Name != nil {
				bound[n.Name.Value] = true
			}
			if n.Name != nil && n.Value != nil {
				assigns[n.Value] = n
			}
			if n.Name != nil && n.Array != nil {
				parsed.words = append(parsed.words, shellWord{array: n})
			}
		case *syntax.CallExpr:
			if len(n.Args) > 0 {
				parsed.words = append(parsed.words, shellWord{call: n.Args, prefix: n.Assigns})
				if computedWord(n.Args[0]) && parsed.opaque == "" {
					parsed.opaque = "its command name is only known when it runs"
				}
			}
		case *syntax.Redirect:
			if n.Hdoc == nil {
				return true
			}
			// A heredoc's text is not paths, but an unquoted one runs the substitutions in it.
			inHeredoc = true
			for _, part := range n.Hdoc.Parts {
				if _, text := part.(*syntax.Lit); !text {
					syntax.Walk(part, visit)
				}
			}
			inHeredoc = false
			return false
		}
		return true
	}
	collect := func(src string) bool {
		file, err := parser.Parse(strings.NewReader(src), "")
		if err != nil {
			return false
		}
		syntax.Walk(file, visit)
		return true
	}
	unbound := func() []string {
		var out []string
		for _, p := range refs {
			if p.Param == nil {
				out = append(out, "")
				continue
			}
			name := p.Param.Value
			switch {
			case p.Length || len(name) == 1 && strings.Contains("?$!#-_0", name):
				// A count or a special parameter can't spell a path.
			case name == "@" || name[0] >= '1' && name[0] <= '9' || loops[name] && !bound[name]:
				// Each is a word the command names, read where it stands, unless something is made of it.
				if !whole[p] {
					out = append(out, name)
				}
			case name == "*" || p.Excl || !bound[name]:
				out = append(out, name)
			}
		}
		return out
	}
	if collect(command) {
		parsed.complete = !transforms
		parsed.unbound = unbound()
		return parsed
	}
	// The parser refuses some lines bash runs, so a line it can't read leaves the command unchecked.
	for line := range strings.SplitSeq(command, "\n") {
		if !collect(line) {
			parsed.unparsed = append(parsed.unparsed, splitShellOperators(line)...)
		}
	}
	parsed.unbound = unbound()
	return parsed
}

// wholeParam is the variable a word is made of alone, as $f or "$f" are, read with nothing done to it.
func wholeParam(word *syntax.Word) *syntax.ParamExp {
	if len(word.Parts) != 1 {
		return nil
	}
	part := word.Parts[0]
	if dq, ok := part.(*syntax.DblQuoted); ok && len(dq.Parts) == 1 {
		part = dq.Parts[0]
	}
	p, ok := part.(*syntax.ParamExp)
	if !ok || p.Param == nil || p.Excl || p.Length || p.Width || p.Index != nil || p.Slice != nil || p.Repl != nil || p.Names != 0 || p.Exp != nil {
		return nil
	}
	return p
}

// cdTarget is where a cd or pushd with args moves, or false when that is only known once it runs (cd -, pushd +1, a bare pushd).
func cdTarget(name string, args []string, home string) (string, bool) {
	for i, a := range args {
		switch {
		case a == "--":
			if i+1 < len(args) {
				return args[i+1], true
			}
			return home, name == "cd"
		case a == "-" || name == "pushd" && strings.HasPrefix(a, "+"):
			return "", false
		case len(a) > 1 && a[0] == '-':
			continue
		}
		return a, true
	}
	return home, name == "cd"
}

// cdPathTarget is where cd finds a relative directory: under the first CDPATH entry holding it, else under the working directory.
func cdPathTarget(dir, pwd, cdpath string) string {
	first, _, _ := strings.Cut(dir, "/")
	if cdpath == "" || filepath.IsAbs(dir) || first == "." || first == ".." {
		return dir
	}
	for _, entry := range filepath.SplitList(cdpath) {
		base := cmp.Or(entry, ".")
		if !filepath.IsAbs(base) {
			base = filepath.Join(pwd, base)
		}
		if info, err := os.Stat(filepath.Join(base, dir)); err == nil && info.IsDir() {
			return filepath.Join(base, dir)
		}
	}
	return dir
}

// interpreters run code passed as an argument, whose quoted text the shell's own reading leaves whole.
var interpreters = []string{"python", "node", "nodejs", "deno", "bun", "perl", "ruby", "php", "lua", "awk", "gawk", "mawk", "nawk", "sed", "osascript", "Rscript"}

// interpreterCode is the arguments an interpreter in a call runs as code, such as python3 -c's or perl -e's; a path in one confirms as it did before the guard parsed commands.
func interpreterCode(args []string) []string {
	for i, arg := range args {
		if slices.Contains(interpreters, strings.TrimRight(filepath.Base(arg), "0123456789.")) {
			return args[i+1:]
		}
	}
	return nil
}

// scriptRunners run the file their first argument names. sed and awk are left out: theirs is the program text, and the files after it are what they edit.
var scriptRunners = []string{"sh", "bash", "zsh", "dash", "ksh", "source", "python", "node", "nodejs", "bun", "perl", "ruby", "php", "lua", "Rscript", "osascript"}

// runsScript reports a call handing an interpreter one file to run, as `bash run.sh` does; after an option, the next word may be the option's value.
func runsScript(program, next []string) bool {
	if len(program) != 1 || len(next) != 1 || strings.HasPrefix(next[0], "-") {
		return false
	}
	name := filepath.Base(program[0])
	return name == "." || slices.Contains(scriptRunners, strings.TrimRight(name, "0123456789."))
}

func splitShellOperators(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(`;&|<>()"'=`, r) })
}

// wordAlternatives is a word's brace expansions, or the word itself; the expansion stops with an error past bash's practical size.
func wordAlternatives(cfg *expand.Config, word *syntax.Word) iter.Seq2[*syntax.Word, error] {
	braces := 0
	for _, part := range word.Parts {
		if lit, ok := part.(*syntax.Lit); ok {
			braces += strings.Count(lit.Value, "{")
		}
	}
	if braces > maxWordBraces {
		return func(yield func(*syntax.Word, error) bool) { yield(nil, errTooManyBraces) }
	}
	split := *word
	if !syntax.SplitBraces(&split) {
		return func(yield func(*syntax.Word, error) bool) { yield(word, nil) }
	}
	return braceProduct(cfg, split.Parts)
}

// braceProduct yields expand.BracesSeq's words in its order, but expands each group once and joins one word per expansion, where BracesSeq copies a word once for each group in it.
func braceProduct(cfg *expand.Config, parts []syntax.WordPart) iter.Seq2[*syntax.Word, error] {
	return func(yield func(*syntax.Word, error) bool) {
		groups := make([][][]syntax.WordPart, len(parts))
		for i, part := range parts {
			if _, ok := part.(*syntax.BraceExp); !ok {
				groups[i] = [][]syntax.WordPart{{part}}
				continue
			}
			for alt, err := range expand.BracesSeq(cfg, &syntax.Word{Parts: []syntax.WordPart{part}}) {
				if err != nil {
					yield(nil, err)
					return
				}
				// A reader stops past maxPathFields words, and those use no more of any group than this.
				if groups[i] = append(groups[i], alt.Parts); len(groups[i]) > maxPathFields {
					break
				}
			}
			if len(groups[i]) == 0 {
				return
			}
		}
		at := make([]int, len(groups))
		for {
			n := 0
			for i, group := range groups {
				n += len(group[at[i]])
			}
			word := make([]syntax.WordPart, 0, n)
			for i, group := range groups {
				word = append(word, group[at[i]]...)
			}
			if !yield(&syntax.Word{Parts: word}, nil) {
				return
			}
			i := len(at) - 1
			for ; i >= 0; i-- {
				if at[i]++; at[i] < len(groups[i]) {
					break
				}
				at[i] = 0
			}
			if i < 0 {
				return
			}
		}
	}
}

func printWord(word *syntax.Word) string {
	var b strings.Builder
	_ = syntax.NewPrinter().Print(&b, word)
	return b.String()
}

// patternNamesRoot matches a glob by name against the roots, so a file it would create, or one globbing left unread, still counts.
func patternNamesRoot(workdir, glob string, roots []string, dotGlob, whole bool) bool {
	if !strings.HasPrefix(glob, "/") {
		glob = pattern.QuoteMeta(workdir, 0) + "/" + glob
	}
	comps := globComponents(strings.TrimRight(glob, "/"))
	return slices.ContainsFunc(roots, func(root string) bool {
		names := strings.Split(strings.TrimPrefix(root, "/"), "/")
		// whole matches the root itself, not a path under it.
		return (len(comps) == len(names) || !whole && len(comps) > len(names)) && componentsMatch(comps[:len(names)], names, dotGlob)
	})
}

// globComponents splits an absolute glob, resolving its literal leading directories so they compare with the canonical roots.
func globComponents(glob string) []string {
	comps := strings.Split(strings.TrimPrefix(glob, "/"), "/")
	literal := 0
	for literal < len(comps) && !pattern.HasMeta(comps[literal], 0) {
		literal++
	}
	prefix := []string{"/"}
	for _, c := range comps[:literal] {
		prefix = append(prefix, unescapeGlob(c))
	}
	var out []string
	for c := range strings.SplitSeq(strings.TrimPrefix(canonicalizeAncestor(filepath.Join(prefix...)), "/"), "/") {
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

func failClosed(target string) string {
	path := filepath.Clean(target)
	root := path
	if !strings.HasSuffix(target, string(filepath.Separator)) {
		root = filepath.Dir(path)
	}
	return fmt.Sprintf("Error: %s is outside the workspace and requires confirmation but cannot prompt in this mode. Pass --add-dir %s or re-run with --permission-mode bypass-permissions to allow.", path, root)
}

// A missing path keeps the file shape: its parent is a directory that can exist, and whether the path exists must not leak before authorization.
func searchTarget(path string) string {
	if info, err := os.Stat(path); err == nil && info.IsDir() && !strings.HasSuffix(path, string(filepath.Separator)) {
		return path + string(filepath.Separator)
	}
	return path
}

func parseFileConfirm(command, reason string) (target string, kind accessKind, ok bool) {
	tool, target, ok := serverapi.SplitFileConfirm(command, reason)
	if !ok {
		return "", 0, false
	}
	if permissions.CapabilityFor(tool) == permissions.CapEdit {
		kind = accessWrite
	}
	return target, kind, true
}

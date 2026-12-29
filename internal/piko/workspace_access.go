package piko

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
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
	confirm approval.ConfirmFunc // nil fails closed
	review  *approval.Reviewer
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

// target is canonical (fspath.ResolveSandboxed's result); a trailing separator marks a directory, as in Bash approvals.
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
	if w.review.Applies() {
		return "", w.review.Settle(ctx, tool, rawArgs, outsideFileConfirmReason)
	}
	if deny, settled := w.hookDecision(ctx, tool, rawArgs, outsideFileConfirmReason, outside); settled {
		return deny, nil
	}
	if w.confirm == nil {
		return failClosed(target), nil
	}
	set := w.set(kind)
	root, _ := grantRoot(target)
	// The prompt may be another agent's, whose answer this call waits for too.
	defer turnstop.HoldStall(ctx)()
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
	allowed, feedback, resolved, notices := hooks.ResolvePermissionRequest(ctx, w.hooks, tool, rawArgs, reason)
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
	hooks.NotifyPermissionPrompt(w.hooks, tool, reason)
	command := tool + " " + target
	if rej := approval.Refusal(w.confirm(ctx, tool, command, reason), command, reason); rej != nil {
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
		if !hasAskOrDenyRules(w.engine) || !fspath.UnderAnyRoot(target, ruleFiles(workspace)) {
			return "", nil
		}
		reason, denied = ruleFileReason, ruleFileDenied
	}
	if w.review.Applies() {
		return "", w.review.Settle(ctx, tool, rawArgs, reason)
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
		// A folder or package the program only reads runs nothing either; any other piko counts.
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

// pikoOperand reports words[i] as a folder, package or repository its program only reads. The program must be words[0] by bare name, as the read-only check trusts only such a name.
func pikoOperand(words []string, i int) bool {
	switch words[0] {
	case "git":
		return dirOption(words, i, []string{"-C"}, nil, func(w string) bool { return slices.Contains(gitSwitches, w) }, false) || gitCloneSource(words, i)
	case "gh":
		return ghRepository(words, i)
	case "make":
		// -j8 and -l2 hold their number.
		makeSwitch := func(w string) bool {
			return slices.Contains(makeSwitches, w) || len(w) > 2 && (w[1] == 'j' || w[1] == 'l') && strings.Trim(w[2:], "0123456789") == ""
		}
		return dirOption(words, i, []string{"-C", "--directory"}, []string{"-C", "--directory="}, makeSwitch, true)
	case "go":
		return goPackage(words, i)
	case "npm":
		return (i == 2 || i == 3 && words[2] == "--json") &&
			slices.Contains([]string{"view", "info", "show", "v"}, words[1]) && npmPackageName.MatchString(words[i])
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
	// Only a registry name, not a path or an option such as --git=piko, is a package operand here.
	npmPackageName = regexp.MustCompile(`^(?:@[a-zA-Z0-9][a-zA-Z0-9._-]*/)?[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	// pnpmSwitches are pnpm's options before its command that take no value; -s stands for --reporter=silent.
	pnpmSwitches = []string{"-r", "--recursive", "-w", "--workspace-root", "-s", "--silent", "--aggregate-output", "--include-workspace-root"}
	// ghGroups are gh's own commands that take --repo and run none of their arguments. gh lets no alias or extension replace one; an alias it lets add a subcommand, such as pr x, can start piko without naming it here.
	ghGroups = []string{"cache", "issue", "label", "pr", "release", "ruleset", "run", "secret", "variable", "workflow"}
	// gitCloneSwitches are git clone's options that take no value.
	gitCloneSwitches = []string{"-q", "--quiet", "-v", "--verbose", "--progress", "-n", "--no-checkout", "--bare", "--mirror", "--single-branch", "--no-single-branch", "--no-tags", "--recurse-submodules", "--recursive", "--shallow-submodules", "--sparse"}
	// repositoryName is OWNER/REPO, with a host before it or not, as gh takes one.
	repositoryName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*(?:/[a-zA-Z0-9][a-zA-Z0-9._-]*){1,2}$`)
	// repositoryURL is a repository on another host. Without its colon, git reads git@host/path as a path on this one.
	repositoryURL = regexp.MustCompile(`^(?:(?:https://|ssh://git@)[a-zA-Z0-9][a-zA-Z0-9.-]*(?::[0-9]+)?/|git@[a-zA-Z0-9][a-zA-Z0-9.-]*:)[a-zA-Z0-9._/-]+$`)
)

// ghRepository reports words[i] as the repository gh's --repo names or gh repo clone fetches. Words after -- go to git, which may run one.
func ghRepository(words []string, i int) bool {
	repo := words[i]
	switch {
	case i == 3 && words[1] == "repo" && words[2] == "clone":
	case !slices.Contains(ghGroups, words[1]) || slices.Contains(words[:i], "--"):
		return false
	case words[i-1] == "-R" || words[i-1] == "--repo":
	default:
		var ok bool
		if repo, ok = strings.CutPrefix(repo, "--repo="); !ok {
			return false
		}
	}
	return repositoryName.MatchString(repo) || repositoryURL.MatchString(repo)
}

// gitCloneSource reports words[i] as the URL git clone fetches. One right after an option not known to take no value, or anywhere after a word only known as it runs, may be an option's value, which git runs for --upload-pack.
func gitCloneSource(words []string, i int) bool {
	clone := slices.Index(words[:i], "clone")
	if clone != 1 && (clone != 3 || words[1] != "-C") {
		return false
	}
	if slices.ContainsFunc(words[:i], func(w string) bool { return strings.ContainsAny(w, "$`*?[{(") }) {
		return false
	}
	switch last := words[i-1]; {
	case last == "--" || strings.Contains(last, "=") || slices.Contains(gitCloneSwitches, last):
	case strings.HasPrefix(last, "-"):
		return false
	}
	return repositoryURL.MatchString(words[i])
}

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
	case fspath.UnderAnyRoot(resolved, userSettingsRoots(workspace)) && !fspath.UnderAnyRoot(resolved, userSettingsExempt()):
		return userSettingsReason, userSettingsDenied
	case fspath.UnderAnyRoot(resolved, protectedConfigRoots(workspace)) && !fspath.UnderAnyRoot(resolved, protectedConfigExempt(workspace)):
		return protectedConfigReason, protectedConfigDenied
	case fspath.UnderAnyRoot(resolved, protectedMetadataRoots(workspace)) || gitguard.InGitDir(resolved):
		return protectedMetadataReason, protectedMetadataDenied
	}
	return "", ""
}

// protectedMetadataRoots are the repository's .git and the workspace's .aws: a hook, an fsmonitor or a credential written there runs or is used later without review.
func protectedMetadataRoots(workspace string) []string {
	return append(gitguard.WorkspaceGitRoots(workspace), fspath.CanonicalizeAncestor(filepath.Join(fspath.Canonicalize(workspace), ".aws")))
}

// A workspace kept under a user root, such as ~/.agents/proj, keeps only its own roots; otherwise every file in it would confirm.
func protectedConfigRoots(workspace string) []string {
	return append(workspaceConfigRoots(workspace), userConfigRoots(workspace)...)
}

// workspaceConfigRoots are the workspace's own configuration: its .mcp.json and .agents, and what is loaded from above a subdirectory or worktree workspace, its ancestors' skills and the repository-root local file.
func workspaceConfigRoots(workspace string) []string {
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

// userConfigRoots are the user's own pw, piko and agents configuration, apart from one holding the workspace.
func userConfigRoots(workspace string) []string {
	return rootsAroundWorkspace(fspath.Canonicalize(workspace), userConfigPaths())
}

func userConfigPaths() []string {
	user := productConfigPaths()
	if base, err := xdg.ConfigBase(); err == nil {
		user = append(user, filepath.Join(base, "agents"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		user = append(user, filepath.Join(home, ".agents"))
	}
	return user
}

func userSettingsRoots(workspace string) []string {
	return rootsAroundWorkspace(fspath.Canonicalize(workspace), userSettingsPaths())
}

func userSettingsPaths() []string {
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

func rootsAroundWorkspace(workspace string, user []string) []string {
	var roots []string
	for _, root := range user {
		if root = fspath.CanonicalizeAncestor(root); filepath.IsAbs(root) && !fspath.UnderRoot(workspace, root) {
			roots = append(roots, root)
		}
	}
	return roots
}

// Inspections keep the ordinary shell confirm; other commands naming piko's config confirm ahead of any rule, except in bypass, which a remote turn has only under a bypass ceiling.
func protectedConfigWrite(engine *permissions.Engine, v permissions.BashValidationResult, command, workspace, workdir string, overrides map[string]string) string {
	if engine.TurnMode() == permissions.ModeBypass {
		return ""
	}
	return changesProtectedConfig(v, command, workspace, workdir, overrides)
}

func changesProtectedConfig(v permissions.BashValidationResult, command, workspace, workdir string, overrides map[string]string) string {
	if onlyInspects(v, command, overrides) {
		return ""
	}
	if reason := namesProtectedConfig(command, workspace, workdir, overrides); reason != "" {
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

// changesUserSettings reports a command, read with its environment overrides, that names the user's settings for more than inspecting them.
func changesUserSettings(v permissions.BashValidationResult, command, workspace, workdir string, overrides map[string]string) bool {
	if onlyInspects(v, command, overrides) {
		return false
	}
	read := readWithOverrides(command, workdir, overrides)
	words := read.Without(read.Programs)
	return namesRoot(words, workdir, userSettingsRoots(workspace), userSettingsExempt()...) || namesDir(words, workdir, userSettingsHolders(workspace))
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

// uncheckedPathsReason confirms a command whose paths the guard can't all read.
const uncheckedPathsReason = "names paths piko can't check against its own configuration"

const (
	// maxOptionCluster caps the letters of a short-option cluster such as -sSo whose value may follow any of them.
	maxOptionCluster = 8
)

// namesProtectedConfig reads command as bash does, run with these environment overrides and without them, and answers why it may touch piko's configuration; "" when it doesn't.
func namesProtectedConfig(command, workspace, workdir string, overrides map[string]string) string {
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
		{userSettingsRoots(workspace), userSettingsExempt(), false, [3]string{userSettingsReason, userSettingsScriptReason, userSettingsCodeReason}},
		{protectedConfigRoots(workspace), protectedConfigExempt(workspace), false, [3]string{protectedConfigReason, protectedConfigScriptReason, protectedConfigCodeReason}},
		{protectedMetadataRoots(workspace), nil, true, [3]string{protectedMetadataReason, protectedMetadataScriptReason, protectedMetadataCodeReason}},
	}
	for i, words := range []shellscan.Reading{
		read.Without(read.Programs, read.Scripts, read.InlineCode),
		read.Without(read.Programs, read.InlineCode),
		read.Without(read.Programs),
	} {
		// A word the guard couldn't read may name more than a script or inline code does.
		if i > 0 && !read.Complete {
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

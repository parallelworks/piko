package permissions

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/serverapi"
)

// BashRisk categorizes the risk level of a bash command.
type BashRisk int

const (
	BashRiskNone        BashRisk = iota
	BashRiskReadOnly             // Read-only command safe in any mode
	BashRiskWrite                // Writes files (needs accept-edits)
	BashRiskDestructive          // Could destroy data (needs confirmation)
	BashRiskSystem               // System-level modifications
)

// BashValidationResult holds the result of validating a bash command.
type BashValidationResult struct {
	Risk          BashRisk
	Reason        string
	Blocked       bool
	NeedsConfirm  bool   // true if user should confirm (e.g. out-of-workspace write)
	ConfirmReason string // human-readable reason for confirmation prompt
}

// ReadOnlyMode reports whether the mode forbids all writes.
func ReadOnlyMode(m Mode) bool {
	return m == ModeReadOnly || m == ModePlan
}

// ValidateBashCommand analyzes a command for dangerous patterns under the given mode; pass "" workspace to skip out-of-workspace detection.
func ValidateBashCommand(command string, mode Mode, workspace string) BashValidationResult {
	return ValidateBashCommandInDir(command, mode, workspace, workspace)
}

// ValidateBashCommandInDir resolves relative command paths from workdir while retaining the workspace boundary.
func ValidateBashCommandInDir(command string, mode Mode, workspace, workdir string) BashValidationResult {
	cmd := strings.TrimSpace(command)
	// System-level outranks destroying data: accept-edits blocks it instead of asking.
	if system := firstApplying(cmd, checkSudo, checkSystemCommands, checkStateModifying); system.Risk > BashRiskNone {
		if destructive := checkDestructive(cmd); destructive.Risk > BashRiskNone {
			system.Reason += "; " + destructive.Reason
		}
		return gateSystem(system, mode)
	}
	if destructive := checkDestructive(cmd); destructive.Risk > BashRiskNone {
		destructive.Blocked = ReadOnlyMode(mode)
		return destructive
	}
	if write := firstApplying(cmd, checkWriteCommands, checkSedInPlace, checkRedirections, checkGitCommands); write.Risk > BashRiskNone {
		if ReadOnlyMode(mode) {
			write.Blocked = true
			return write
		}
		// Whichever write is named, another in the same command may land outside the workspace.
		if workspace != "" && (mode == ModeAcceptEdits || mode == ModeAuto) {
			if outside := checkOutsideWorkspace(cmd, workspace, workdir); outside.NeedsConfirm {
				return outside
			}
		}
		return write
	}
	if traversal := checkPathTraversal(cmd); traversal.Risk > BashRiskNone {
		return traversal
	}
	return BashValidationResult{Risk: BashRiskReadOnly}
}

func firstApplying(cmd string, checks ...func(string) BashValidationResult) BashValidationResult {
	for _, check := range checks {
		if result := check(cmd); result.Risk > BashRiskNone {
			return result
		}
	}
	return BashValidationResult{}
}

// gateSystem blocks a system-level command outside bypass, except that auto mode sends it to the reviewer.
func gateSystem(result BashValidationResult, mode Mode) BashValidationResult {
	switch mode {
	case ModeBypass:
	case ModeAuto:
		result.NeedsConfirm, result.ConfirmReason = true, result.Reason
	default:
		result.Blocked = true
	}
	return result
}

// workspaceCodeSubcommands are inspections that compile and run the workspace's own code.
var workspaceCodeSubcommands = map[string]map[string]bool{
	"go": {"test": true, "build": true},
}

// networkSubcommands are inspections that reach the network; go resolves missing modules through its proxy.
var networkSubcommands = map[string]map[string]bool{
	"git": {"fetch": true, "ls-remote": true},
	"go":  {"list": true, "vet": true},
}

// ReachesNetwork reports whether a stage of command is an inspection that talks to the network.
func ReachesNetwork(command string) bool {
	for _, seg := range commandSegments(command) {
		name, rest := segmentCommand(seg)
		if name == "gh" || hasSubcommand(rest, networkSubcommands[name]) {
			return true
		}
	}
	return false
}

// hasSubcommand reports whether one of subs is the verb in rest, which comes first (`go test`) or second (`git -C dir log`).
func hasSubcommand(rest []string, subs map[string]bool) bool {
	checked := 0
	for _, f := range rest {
		if strings.HasPrefix(f, "-") {
			continue
		}
		if subs[f] {
			return true
		}
		if checked++; checked == 2 {
			break
		}
	}
	return false
}

// RunsWorkspaceCode reports whether a stage of command builds or runs the workspace's code.
func RunsWorkspaceCode(command string) bool {
	for _, seg := range commandSegments(command) {
		if name, rest := segmentCommand(seg); hasSubcommand(rest, workspaceCodeSubcommands[name]) {
			return true
		}
	}
	return false
}

// decideNonMutatingBash gates shell in the modes that forbid writes (read-only
// and plan). The line is mutation, not the shell itself: `git log` and
// `gh pr view` are how work gets grounded. A command the deny-list has no
// opinion on goes to the user rather than running on the assumption that
// unrecognized means harmless.
func decideNonMutatingBash(command string, mode Mode) Decision {
	if v := ValidateBashCommand(command, mode, ""); v.Blocked {
		return Decision{Allow: false, Reason: mode.String() + " mode allows only non-mutating shell commands (" + v.Reason + ")"}
	}
	if name, ok := InspectsOnly(command); !ok {
		return Decision{Allow: true, NeedsConfirm: true, Reason: mode.String() + " mode: " + name + notReadOnlySuffix}
	}
	return Decision{Allow: true}
}

// InspectsOnly reports whether every stage of the command is a recognized inspection, naming the first stage that is not.
func InspectsOnly(command string) (string, bool) {
	if name, ok := assignsInspectionEnv(command); !ok {
		return name, false
	}
	for _, seg := range commandSegments(command) {
		if name, ok := segmentInspects(seg); !ok {
			return name, false
		}
	}
	return "", true
}

// ReadOnlyCommand reports whether every stage of a command is an inspection that writes nothing, in any mode.
func ReadOnlyCommand(command string) bool {
	_, inspects := InspectsOnly(command)
	return inspects && ValidateBashCommand(command, ModeBypass, "").Risk == BashRiskReadOnly
}

// segmentInspects names a stage's command as typed and reports whether it only inspects: a bare name that reads whatever its arguments, or whose words its rule or table accepts.
func segmentInspects(seg string) (string, bool) {
	name, _ := splitSegment(seg)
	switch {
	case name == "":
		return "", true
	case strings.Contains(name, "/"):
		return name, false
	case readsAnyArguments[name]:
		return name, true
	}
	call, ok := stageWords(seg, name)
	if !ok {
		return name, false
	}
	if rule, judged := wordRules[name]; judged {
		return name, rule(call)
	}
	return name, tableAccepts(call)
}

// assignsInspectionEnv reads the whole command as bash does, so an assignment anywhere is checked with the value it sets, and names the first variable an inspection may not set.
func assignsInspectionEnv(command string) (string, bool) {
	if !strings.Contains(command, "=") && !strings.Contains(command, "++") && !strings.Contains(command, "--") {
		return "", true
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return strings.Fields(command)[0], false
	}
	name, refused := "", false
	syntax.Walk(file, func(node syntax.Node) bool {
		if !refused {
			name, refused = refusedAssignment(node)
		}
		return !refused
	})
	switch {
	case !refused:
		return "", true
	case name == "":
		return "an assignment", false
	}
	return name + "=", false
}

// stageWords reads a stage as bash does, its words unquoted, when it is one simple command run by the bare name.
func stageWords(seg, name string) (shellCall, bool) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(seg), "")
	if err != nil {
		return shellCall{}, false
	}
	calls, _, extglob, _ := callWords(file)
	if len(calls) != 1 || extglob || calls[0].open[0] || calls[0].words[0] != name {
		return shellCall{}, false
	}
	return calls[0], true
}

// segmentCommand returns a pipeline stage's command name and the tokens after
// it, skipping leading VAR=value assignments and reducing a path to its base.
func segmentCommand(seg string) (string, []string) {
	word, rest := splitSegment(seg)
	if word == "" {
		return "", rest
	}
	return filepath.Base(word), rest
}

// splitSegment returns the word that names a stage's command, past its leading VAR=value assignments, and the tokens after it.
func splitSegment(seg string) (word string, rest []string) {
	fields := strings.Fields(seg)
	for i, f := range fields {
		if !assignmentWord.MatchString(f) {
			return f, fields[i+1:]
		}
	}
	return "", nil
}

// assignmentWord is a word bash reads as an assignment ahead of a command; a quoted 'X=1' is the command's name.
var assignmentWord = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\[[^]]*\])?\+?=`)

// namedAnywhere matches a command name anywhere in a command line, quoted, substituted or wrapped, after a separator, a quote or a path's slash.
func namedAnywhere(names string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[\s;&|(){}<>\x60'"/!])(` + names + `)`)
}

type invocation struct {
	name string
	args []string
}

// invocations reads the words after each use of a name re matches, up to the end of that command.
func invocations(cmd string, re *regexp.Regexp) []invocation {
	var out []invocation
	for _, m := range re.FindAllStringSubmatchIndex(cmd, -1) {
		start, end := m[2], m[3]
		rest := cmd[end:]
		if rest != "" && !strings.ContainsRune(" \t\n;&|()<>`'\"", rune(rest[0])) {
			continue
		}
		// A quote right after the name closes the one it was written in, as in 'rm' -rf or bash -c 'rm'.
		if rest != "" && (rest[0] == '\'' || rest[0] == '"') {
			rest = rest[1:]
		}
		out = append(out, invocation{name: cmd[start:end], args: shellWords(rest)})
	}
	return out
}

// shellWords reads unquoted words up to the first unquoted operator that ends a command; a redirection only separates words.
func shellWords(text string) []string {
	var words []string
	var cur strings.Builder
	inWord := false
	flush := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	var quote byte
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote, inWord = c, true
		case c == '\\' && i+1 < len(text):
			i++
			cur.WriteByte(text[i])
			inWord = true
		case c == ' ' || c == '\t' || c == '<' || c == '>' || c == '&' && i > 0 && text[i-1] == '>':
			flush()
		case strings.IndexByte(";&|()`\n", c) >= 0:
			flush()
			return words
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	flush()
	return words
}

// operands skips options and the value of each one in valued; every word after -- is an operand.
func operands(args []string, valued map[string]bool) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return append(out, args[i+1:]...)
		case len(a) > 1 && a[0] == '-':
			if valued[a] {
				i++
			}
		default:
			out = append(out, a)
		}
	}
	return out
}

// shortOptions reads a cluster such as -rf; a letter of valued takes the rest of it, or the next word when it ends the cluster.
func shortOptions(arg, letters, valued string) (has, takesNext bool) {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return false, false
	}
	for i := 1; i < len(arg); i++ {
		switch {
		case strings.IndexByte(letters, arg[i]) >= 0:
			return true, false
		case strings.IndexByte(valued, arg[i]) >= 0:
			return false, i == len(arg)-1
		}
	}
	return false, false
}

func hasOption(args []string, letters, valued string, longs ...string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return false
		}
		name, _, _ := strings.Cut(a, "=")
		if slices.Contains(longs, name) {
			return true
		}
		has, takesNext := shortOptions(a, letters, valued)
		if has {
			return true
		}
		if takesNext {
			i++
		}
	}
	return false
}

// longPrefix accepts the abbreviations GNU getopt does; min keeps them unambiguous.
func longPrefix(arg, long string, min int) bool {
	name, _, _ := strings.Cut(arg, "=")
	return len(name) >= min && strings.HasPrefix(long, name)
}

func destructive(reason string) BashValidationResult {
	return BashValidationResult{Risk: BashRiskDestructive, Reason: reason}
}

var (
	removalName    = namedAnywhere(`rm`)
	gitName        = namedAnywhere(`git`)
	attributeName  = namedAnywhere(`chmod|chown|chgrp`)
	attributeKinds = map[string]string{"chmod": "permission", "chown": "ownership", "chgrp": "group"}
	ddName         = namedAnywhere(`dd`)
	// erasers destroy what they're pointed at whatever their options.
	erasers = []struct {
		name *regexp.Regexp
		what string
	}{
		{namedAnywhere(`mkfs(?:\.\w+)?|mke2fs|mkswap|mkdosfs|mkntfs|mkexfatfs|newfs(?:_\w+)?`), "filesystem creation"},
		{namedAnywhere(`fdisk|sfdisk|cfdisk|gdisk|sgdisk|cgdisk|parted`), "partition table change"},
		{namedAnywhere(`wipefs|blkdiscard`), "device wipe"},
		{namedAnywhere(`shred`), "unrecoverable overwrite"},
	}
	// rootOrHomeOperand also takes the directory's contents (/*) and its parent (~/..).
	rootOrHomeOperand  = regexp.MustCompile(`^(?:/|~[\w.-]*|\$HOME|\$\{HOME\})[/.*]*$`)
	deviceRedirection  = regexp.MustCompile(`>\s*(/dev/[^\s;&|()<>'"\x60]+)`)
	functionDefinition = regexp.MustCompile(`(?:^|[\s;&|(){}])(?:function\s+([^\s(){};&|<>]+)\s*(?:\(\s*\))?|([^\s(){};&|<>]+)\s*\(\s*\))\s*\{([^}]*)\}`)
)

func checkDestructive(cmd string) BashValidationResult {
	removals := invocations(cmd, removalName)
	for _, rm := range removals {
		if slices.ContainsFunc(operands(rm.args, nil), rootOrHomeOperand.MatchString) {
			return destructive("deletion of the filesystem root or home directory with rm")
		}
	}
	for _, rm := range removals {
		if removesRecursivelyOrByForce(rm.args) {
			return destructive("recursive or forced deletion with rm")
		}
	}
	for _, git := range invocations(cmd, gitName) {
		if reason := gitDestroys(git.args); reason != "" {
			return destructive(reason)
		}
	}
	for _, change := range invocations(cmd, attributeName) {
		if hasOption(change.args, "R", "") || slices.ContainsFunc(change.args, func(a string) bool { return longPrefix(a, "--recursive", 5) }) {
			return destructive("recursive " + attributeKinds[change.name] + " change with " + change.name)
		}
	}
	for _, dd := range invocations(cmd, ddName) {
		for _, a := range dd.args {
			if target, ok := strings.CutPrefix(a, "of="); ok && devicePath(target) {
				return destructive("device overwrite with dd")
			}
		}
	}
	for _, m := range deviceRedirection.FindAllStringSubmatch(cmd, -1) {
		if devicePath(m[1]) {
			return destructive("device overwrite by redirection")
		}
	}
	for _, eraser := range erasers {
		if found := invocations(cmd, eraser.name); len(found) > 0 {
			return destructive(eraser.what + " with " + found[0].name)
		}
	}
	for _, m := range functionDefinition.FindAllStringSubmatch(cmd, -1) {
		if spawnsItself(m[1]+m[2], m[3]) {
			return destructive("fork bomb")
		}
	}
	return BashValidationResult{}
}

func removesRecursivelyOrByForce(args []string) bool {
	for _, a := range args {
		switch {
		case a == "--":
			return false
		case strings.HasPrefix(a, "--"):
			if longPrefix(a, "--recursive", 3) || longPrefix(a, "--force", 3) {
				return true
			}
		default:
			if has, _ := shortOptions(a, "rRf", ""); has {
				return true
			}
		}
	}
	return false
}

var wholesalePathspecs = nameSet(".", "./", "*", ":/", ":(top)")

func gitDestroys(args []string) string {
	sub, rest := "", []string(nil)
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			sub, rest = args[i], args[i+1:]
			break
		}
		if gitGlobalFlagsWithValue[args[i]] {
			i++
		}
	}
	wholesale := slices.ContainsFunc(operands(rest, nil), func(p string) bool { return wholesalePathspecs[p] })
	switch {
	case sub == "push" && (hasOption(rest, "f", "o", "--force", "--force-with-lease", "--force-if-includes", "--mirror") ||
		slices.ContainsFunc(operands(rest, nil), func(r string) bool { return strings.HasPrefix(r, "+") })):
		return "remote history overwrite with git push"
	case sub == "reset" && hasOption(rest, "", "", "--hard"),
		sub == "checkout" && (wholesale || hasOption(rest, "f", "bB", "--force")),
		sub == "switch" && hasOption(rest, "f", "cC", "--force", "--discard-changes"),
		sub == "restore" && wholesale && (!hasOption(rest, "S", "s", "--staged") || hasOption(rest, "W", "s", "--worktree")):
		return "discarding uncommitted changes with git " + sub
	case sub == "clean" && hasOption(rest, "f", "e", "--force") && !hasOption(rest, "n", "e", "--dry-run"):
		return "deletion of untracked files with git clean"
	}
	return ""
}

// devicePath leaves out the streams and memory files commands use in passing, such as /dev/null.
func devicePath(p string) bool {
	return strings.HasPrefix(path.Clean(p), "/dev/") && !pseudoDevice(p)
}

func pseudoDevice(p string) bool {
	p = path.Clean(p)
	switch p {
	case "/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom", "/dev/stdin", "/dev/stdout", "/dev/stderr", "/dev/tty":
		return true
	}
	return strings.HasPrefix(p, "/dev/fd/") || strings.HasPrefix(p, "/dev/shm/")
}

// spawnsItself reports a body that calls its own function twice through a pipe or the background, so each call multiplies the processes.
func spawnsItself(name, body string) bool {
	calls := 0
	for word := range strings.FieldsFuncSeq(body, func(r rune) bool { return strings.ContainsRune(" \t\n;&|", r) }) {
		if word == name {
			calls++
		}
	}
	return calls >= 2 && strings.ContainsAny(body, "&|")
}

func system(reason string) BashValidationResult {
	return BashValidationResult{Risk: BashRiskSystem, Reason: reason}
}

var elevationName = namedAnywhere(`sudo|sudoedit|doas|pkexec|run0`)

func checkSudo(cmd string) BashValidationResult {
	if found := invocations(cmd, elevationName); len(found) > 0 {
		return system("privilege elevation with " + found[0].name)
	}
	// su is short enough to be an ordinary argument, so only its use as a command counts.
	for _, call := range stageCalls(cmd) {
		if call.name == "su" {
			return system("privilege elevation with su")
		}
	}
	return BashValidationResult{}
}

// systemCommands count whatever their arguments, a listing too.
var systemCommands = map[string]string{
	"shutdown": "power state change", "reboot": "power state change", "halt": "power state change",
	"poweroff": "power state change", "init": "runlevel change", "telinit": "runlevel change",

	"systemctl": "service management", "service": "service management", "chkconfig": "service management",
	"update-rc.d": "service management", "rc-service": "service management", "rc-update": "service management",
	"initctl": "service management", "systemd-run": "service management", "launchctl": "service management",

	"useradd": "account management", "userdel": "account management", "usermod": "account management",
	"groupadd": "account management", "groupdel": "account management", "groupmod": "account management",
	"adduser": "account management", "deluser": "account management", "addgroup": "account management",
	"delgroup": "account management", "passwd": "account management", "chpasswd": "account management",
	"chage": "account management", "chsh": "account management", "chfn": "account management",
	"gpasswd": "account management", "newusers": "account management", "vipw": "account management",
	"vigr": "account management", "visudo": "account management", "dscl": "account management",
	"dseditgroup": "account management", "sysadminctl": "account management",

	"iptables": "firewall change", "ip6tables": "firewall change", "iptables-restore": "firewall change",
	"ip6tables-restore": "firewall change", "nft": "firewall change", "ufw": "firewall change",
	"firewall-cmd": "firewall change", "ebtables": "firewall change", "arptables": "firewall change",
	"pfctl": "firewall change", "socketfilterfw": "firewall change",

	"mount": "filesystem mounting", "umount": "filesystem mounting", "swapon": "filesystem mounting",
	"swapoff": "filesystem mounting", "losetup": "filesystem mounting", "fusermount": "filesystem mounting",
	"fusermount3": "filesystem mounting", "diskutil": "filesystem mounting", "hdiutil": "filesystem mounting",

	"crontab": "scheduled job change", "at": "scheduled job change", "batch": "scheduled job change",
	"atrm": "scheduled job change",
}

func checkSystemCommands(cmd string) BashValidationResult {
	for _, call := range stageCalls(cmd) {
		if what, ok := systemCommands[call.name]; ok {
			return system(what + " with " + call.name)
		}
	}
	return BashValidationResult{}
}

type stageCall struct {
	name string
	args []string
	// perMatch marks a command find -exec, fd -x or xargs runs for each item, which the write check leaves to the inspection engine.
	perMatch bool
}

// passThroughWrappers run the rest of their line as a command, each with its options that take a value.
var passThroughWrappers = map[string]map[string]bool{
	"env":     nameSet("-u", "--unset", "-C", "--chdir"),
	"exec":    nameSet("-a"),
	"nice":    nameSet("-n", "--adjustment"),
	"nohup":   nil,
	"setsid":  nil,
	"stdbuf":  nameSet("-i", "-o", "-e", "--input", "--output", "--error"),
	"time":    nameSet("-f", "--format", "-o", "--output"),
	"timeout": nameSet("-k", "--kill-after", "-s", "--signal"),
}

var (
	xargsValued = nameSet("-n", "-P", "-I", "-L", "-d", "-a", "-s", "-E", "-J", "-R", "-S",
		"--max-args", "--max-procs", "--max-lines", "--delimiter", "--arg-file", "--max-chars", "--process-slot-var")
	findRunners = nameSet("-exec", "-execdir", "-ok", "-okdir")
	fdRunners   = nameSet("-x", "--exec", "-X", "--exec-batch")
)

// maxScriptDepth bounds how many shells nested in one another's script are followed, since each level reads its text again.
const maxScriptDepth = 8

// stageCalls is the command each stage runs, past assignments, paths, quotes and passThroughWrappers, followed into a shell's -c script, eval, xargs, find -exec and fd -x.
func stageCalls(cmd string) []stageCall {
	return appendScriptCalls(nil, cmd, 0, false)
}

func appendScriptCalls(calls []stageCall, script string, depth int, perMatch bool) []stageCall {
	for _, seg := range commandSegments(script) {
		calls = appendCall(calls, shellWords(seg), depth, perMatch)
	}
	return calls
}

func appendCall(calls []stageCall, words []string, depth int, perMatch bool) []stageCall {
	for len(words) > 0 && assignmentWord.MatchString(words[0]) {
		words = words[1:]
	}
	if len(words) == 0 {
		return calls
	}
	name, args := filepath.Base(words[0]), words[1:]
	if valued, wraps := passThroughWrappers[name]; wraps {
		return appendCall(calls, wrappedCommand(name, valued, args), depth, perMatch)
	}
	calls = append(calls, stageCall{name: name, args: args, perMatch: perMatch})
	switch {
	case depth >= maxScriptDepth:
	case slices.Contains(shellNames, shellName(name)):
		if script, from := shellCommand(args); from == fromArg {
			calls = appendScriptCalls(calls, script, depth+1, perMatch)
		}
	case name == "eval":
		calls = appendScriptCalls(calls, strings.Join(args, " "), depth+1, perMatch)
	case name == "xargs":
		calls = appendCall(calls, xargsCommand(args), depth, true)
	case name == "find" || name == "fd" || name == "fdfind":
		runners := findRunners
		if name != "find" {
			runners = fdRunners
		}
		for _, run := range perMatchCommands(args, runners) {
			calls = appendCall(calls, run, depth, true)
		}
	}
	return calls
}

// wrappedCommand returns the words of the command a wrapper runs; env -S splits its value into them.
func wrappedCommand(wrapper string, valued map[string]bool, args []string) []string {
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if wrapper == "env" {
			if split, ok := envSplitCommand(args[i:]); ok {
				return split
			}
			if assignmentWord.MatchString(a) {
				continue
			}
		}
		if !strings.HasPrefix(a, "-") {
			break
		}
		if valued[a] {
			i++
		}
	}
	if wrapper == "timeout" {
		i++
	}
	if i >= len(args) {
		return nil
	}
	return args[i:]
}

func envSplitCommand(args []string) ([]string, bool) {
	if split := envSplitString.FindStringSubmatch(args[0]); split != nil {
		return append(shellWords(split[1]), args[1:]...), true
	}
	if (args[0] == "-S" || args[0] == "--split-string") && len(args) > 1 {
		return append(shellWords(args[1]), args[2:]...), true
	}
	return nil, false
}

func xargsCommand(args []string) []string {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			return args[i+1:]
		case a == "-" || !strings.HasPrefix(a, "-"):
			return args[i:]
		case xargsValued[a]:
			i++
		}
	}
	return nil
}

// perMatchCommands are the commands after each runner option, up to its ; or the + that follows {}.
func perMatchCommands(args []string, runners map[string]bool) [][]string {
	var runs [][]string
	for i := 0; i < len(args); i++ {
		if !runners[args[i]] {
			continue
		}
		end := i + 1
		for end < len(args) && args[end] != ";" && (args[end] != "+" || args[end-1] != "{}") {
			end++
		}
		runs = append(runs, args[i+1:end])
		i = end
	}
	return runs
}

// osPackageManagers count whatever the subcommand, a search or listing too.
var osPackageManagers = nameSet(
	"apt", "apt-get", "aptitude", "dpkg", "yum", "dnf", "microdnf", "rpm", "zypper", "pacman", "apk", "emerge",
	"xbps-install", "nix-env", "snap", "flatpak", "brew", "port", "softwareupdate", "installer",
)

// stateRule matches the tool's subcommand, or subcommand pair, in verbs.
type stateRule struct {
	what   string
	verbs  map[string]bool
	valued map[string]bool
	// global marks a tool that installs into the project unless asked to install globally.
	global bool
}

const (
	nodeGlobal = "global packages"
	pythonEnv  = "the active environment's packages"
	programs   = "installed programs"
)

var (
	containers = stateRule{
		what: "containers or images",
		verbs: nameSet("run", "start", "rm", "rmi", "container run", "container start", "container rm", "container prune",
			"image rm", "image prune", "system prune", "volume rm", "volume prune", "network prune", "builder prune",
			"compose up", "compose down"),
		valued: nameSet("-H", "--host", "-c", "--context", "--config", "-l", "--log-level", "--tlscacert", "--tlscert",
			"--tlskey", "-f", "--file", "-p", "--project-name", "--env-file", "--profile", "--project-directory"),
	}
	compose     = stateRule{what: "containers or images", verbs: nameSet("up", "down"), valued: containers.valued}
	condaVerbs  = nameSet("install", "remove", "uninstall", "update", "upgrade", "create", "env create", "env remove", "env update")
	stateChange = map[string]stateRule{
		"npm": {what: nodeGlobal, global: true, verbs: nameSet("install", "i", "in", "ins", "inst", "insta", "instal", "isnt",
			"isnta", "isntal", "isntall", "add", "uninstall", "unlink", "remove", "rm", "r", "un", "update", "up", "upgrade", "udpate")},
		"pnpm":           {what: nodeGlobal, global: true, verbs: nameSet("add", "install", "i", "remove", "rm", "uninstall", "un", "update", "up", "upgrade")},
		"bun":            {what: nodeGlobal, global: true, verbs: nameSet("add", "a", "install", "i", "remove", "rm", "update")},
		"yarn":           {what: nodeGlobal, verbs: nameSet("global add", "global remove", "global upgrade")},
		"pip":            {what: pythonEnv, verbs: nameSet("install", "uninstall")},
		"uv":             {what: pythonEnv, verbs: nameSet("pip install", "pip uninstall", "pip sync", "tool install", "tool uninstall", "tool upgrade")},
		"conda":          {what: pythonEnv, verbs: condaVerbs},
		"mamba":          {what: pythonEnv, verbs: condaVerbs},
		"micromamba":     {what: pythonEnv, verbs: condaVerbs},
		"pipx":           {what: programs, verbs: nameSet("install", "uninstall", "uninstall-all", "reinstall", "reinstall-all", "upgrade", "upgrade-all", "inject", "uninject")},
		"gem":            {what: programs, verbs: nameSet("install", "uninstall", "update")},
		"cargo":          {what: programs, verbs: nameSet("install", "uninstall")},
		"go":             {what: programs, verbs: nameSet("install"), valued: nameSet("-C")},
		"docker":         containers,
		"podman":         containers,
		"docker-compose": compose,
		"podman-compose": compose,
		"kubectl": {what: "cluster resources", verbs: nameSet("apply", "create", "delete", "replace", "patch", "edit", "run", "expose",
			"scale", "autoscale", "set", "label", "annotate", "taint", "drain", "cordon", "uncordon",
			"rollout restart", "rollout undo", "rollout pause", "rollout resume"),
			valued: nameSet("-n", "--namespace", "--context", "--kubeconfig", "-s", "--server", "--cluster", "--user", "--token", "--as", "--as-group")},
		"terraform": {what: "infrastructure", verbs: nameSet("apply", "destroy", "import", "taint", "untaint", "force-unlock",
			"state rm", "state mv", "state push", "state replace-provider")},
	}
)

func checkStateModifying(cmd string) BashValidationResult {
	for _, call := range stageCalls(cmd) {
		if osPackageManagers[call.name] {
			return system("change to system packages with " + call.name)
		}
		if tool, verb, what := changesState(call); verb != "" {
			return system("change to " + what + " with " + tool + " " + verb)
		}
	}
	return BashValidationResult{}
}

func changesState(call stageCall) (tool, verb, what string) {
	tool, args := call.name, call.args
	switch strings.TrimRight(tool, "0123456789.") {
	case "pip":
		tool = "pip"
	case "python":
		if i := slices.Index(args, "-m"); i >= 0 && i+1 < len(args) && args[i+1] == "pip" {
			tool, args = "pip", args[i+2:]
		} else if i := slices.Index(args, "-mpip"); i >= 0 {
			tool, args = "pip", args[i+1:]
		}
	}
	rule, ok := stateChange[tool]
	if !ok || rule.global && !installsGlobally(args) {
		return "", "", ""
	}
	ops := operands(args, rule.valued)
	switch {
	case len(ops) > 0 && rule.verbs[ops[0]]:
		return tool, ops[0], rule.what
	case len(ops) > 1 && rule.verbs[ops[0]+" "+ops[1]]:
		return tool, ops[0] + " " + ops[1], rule.what
	}
	return "", "", ""
}

func installsGlobally(args []string) bool {
	for i, a := range args {
		switch a {
		case "-g", "--global", "--global=true", "--location=global":
			return true
		case "--location":
			if i+1 < len(args) && args[i+1] == "global" {
				return true
			}
		}
	}
	return false
}

var sedName = namedAnywhere(`g?sed`)

// checkSedInPlace takes GNU's -i[SUFFIX] and --in-place[=SUFFIX] and BSD's -i and -I, wherever they come among the arguments.
func checkSedInPlace(cmd string) BashValidationResult {
	for _, sed := range invocations(cmd, sedName) {
		if hasOption(sed.args, "iI", "ef") || slices.ContainsFunc(sed.args, func(a string) bool { return longPrefix(a, "--in-place", 3) }) {
			return BashValidationResult{Risk: BashRiskWrite, Reason: "in-place edit with " + sed.name}
		}
	}
	return BashValidationResult{}
}

func checkGitCommands(cmd string) BashValidationResult {
	for _, seg := range commandSegments(cmd) {
		sub, ok := gitSubcommand(seg)
		if !ok || sub == "" || readingGitSubcommands[sub] {
			continue
		}
		return BashValidationResult{Risk: BashRiskWrite, Reason: "git write operation: git " + sub}
	}
	return BashValidationResult{}
}

// gitGlobalFlagsWithValue take their value as the next token, which would
// otherwise read as the subcommand (`git -C ../other log` looked like a write).
// Bare --exec-path prints git's path and exits, and git before 2.41 took
// --super-prefix's value as the next token.
var gitGlobalFlagsWithValue = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true,
	"--namespace": true, "--exec-path": true, "--super-prefix": true,
	"--config-env": true, "--attr-source": true, "--shallow-file": true,
}

// GitGlobalFlagTakesValue reports a git global option that takes the next argument as its value.
func GitGlobalFlagTakesValue(flag string) bool {
	return gitGlobalFlagsWithValue[flag]
}

// GitDirectories returns where a git call's global options point it, as git resolves them from dir: each -C in turn, then --git-dir and --work-tree. args follow the git name.
func GitDirectories(args []string, dir string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || !strings.HasPrefix(arg, "-") {
			break
		}
		name, value, inline := strings.Cut(arg, "=")
		if !inline {
			if !gitGlobalFlagsWithValue[arg] {
				continue
			}
			if i++; i == len(args) {
				break
			}
			value = args[i]
		}
		switch name {
		case "-C":
			dir = resolveFrom(dir, value)
			out = append(out, dir)
		case "--git-dir", "--work-tree":
			out = append(out, resolveFrom(dir, value))
		}
	}
	return out
}

func resolveFrom(dir, p string) string {
	if p = fspath.Native(p); filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
}

// gitSubcommand returns the first non-flag token after `git`.
func gitSubcommand(segment string) (sub string, ok bool) {
	fields := strings.Fields(segment)
	gitIdx := -1
	for i, f := range fields {
		if f == "git" {
			gitIdx = i
			break
		}
	}
	if gitIdx < 0 {
		return "", false
	}
	skipValue := false
	for _, f := range fields[gitIdx+1:] {
		if skipValue {
			skipValue = false
			continue
		}
		if !strings.HasPrefix(f, "-") {
			return f, true
		}
		skipValue = gitGlobalFlagsWithValue[f]
	}
	return "", true
}

// writeCommands exist to change the filesystem; a tool that writes only through an option (sort -o, gofmt -w) is the inspection engine's to ask about.
var writeCommands = []string{
	"chattr", "chflags", "chgrp", "chmod", "chown", "cp", "ditto", "install", "link", "ln", "mkdir", "mkfifo", "mknod",
	"mv", "patch", "rm", "rmdir", "rsync", "scp", "setfacl", "shred", "tee", "touch", "truncate", "unlink",
}

func checkWriteCommands(cmd string) BashValidationResult {
	for _, call := range stageCalls(cmd) {
		if call.perMatch {
			continue
		}
		if slices.Contains(writeCommands, call.name) ||
			call.name == "dd" && slices.ContainsFunc(call.args, func(a string) bool { return strings.HasPrefix(a, "of=") }) {
			return BashValidationResult{Risk: BashRiskWrite, Reason: "file write with " + call.name}
		}
	}
	return BashValidationResult{}
}

// nonWriteRedirections reach no file: descriptor duplication (`2>&1`, `>&2`)
// and discards to /dev/null, both of which appear on ordinary inspections like
// `go vet ./... 2>&1 | tail`.
var nonWriteRedirections = regexp.MustCompile(`\d*>&\d+|\d*&?>>?\s*/dev/null`)

func hasWriteRedirection(cmd string) bool {
	return strings.Contains(nonWriteRedirections.ReplaceAllString(cmd, ""), ">")
}

func checkRedirections(cmd string) BashValidationResult {
	if hasWriteRedirection(cmd) {
		return BashValidationResult{Risk: BashRiskWrite, Reason: "output redirection"}
	}
	return BashValidationResult{}
}

// systemDirectories are matched under /private too, where macOS keeps etc and var.
var systemDirectories = nameSet(
	"bin", "boot", "dev", "etc", "lib", "lib32", "lib64", "libx32", "opt", "proc", "root", "run", "sbin", "srv", "sys",
	"usr", "var", "Library", "System",
)

var (
	absolutePath = regexp.MustCompile(`(?:^|[\s=:,'"<>(\x60])(/[^\s'"<>()\x60;&|,:]*)`)
	parentClimb  = regexp.MustCompile(`(?:^|[^\w.-])\.\./+\.\.(?:/|$|[^\w.-])`)
)

// checkPathTraversal never blocks or asks: it only keeps the command from counting as a pure inspection.
func checkPathTraversal(cmd string) BashValidationResult {
	for _, m := range absolutePath.FindAllStringSubmatch(cmd, -1) {
		if systemPath(m[1]) {
			return BashValidationResult{Risk: BashRiskWrite, Reason: "system path " + m[1]}
		}
	}
	if parentClimb.MatchString(cmd) {
		return BashValidationResult{Risk: BashRiskWrite, Reason: "climb of several parent directories"}
	}
	return BashValidationResult{}
}

// systemPath leaves out temporary directories, macOS's per-user ones under /var/folders included, since ordinary work reads them.
func systemPath(p string) bool {
	if pseudoDevice(p) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(path.Clean(p), "/"), "/")
	if parts[0] == "private" {
		if len(parts) == 1 {
			return true
		}
		parts = parts[1:]
	}
	if !systemDirectories[parts[0]] {
		return false
	}
	return parts[0] != "var" || len(parts) == 1 || parts[1] != "folders" && parts[1] != "tmp"
}

// checkOutsideWorkspace counts every path, a source too, since a command's words don't say which one it writes.
func checkOutsideWorkspace(cmd, workspace, workdir string) BashValidationResult {
	if !containsWriteOperation(cmd) && checkWriteCommands(cmd).Risk == BashRiskNone {
		return BashValidationResult{}
	}
	if workdir == "" {
		workdir = workspace
	}
	home := ""
	for _, word := range commandLineWords(cmd, 0) {
		word = pathOperand(word)
		switch {
		case homeWord(word):
			if home == "" {
				home = word
			}
		case (filepath.IsAbs(fspath.Native(word)) || strings.Contains(word, "..")) && !pseudoDevice(word) && !within(workspace, resolveFrom(workdir, word)):
			return outsideWrite(fmt.Sprintf("%q is not under %q", word, workspace))
		}
	}
	if home != "" {
		return outsideWrite(fmt.Sprintf("%q is in the home directory, not under %q", home, workspace))
	}
	return BashValidationResult{}
}

// commandLineWords is the words of each stage, with a script handed to a shell read as words of its own instead of one.
func commandLineWords(cmd string, depth int) []string {
	var out []string
	for _, seg := range commandSegments(cmd) {
		words := shellWords(seg)
		var scripts []string
		if depth < maxScriptDepth {
			scripts = ShellScripts(words)
		}
		for _, w := range words {
			if !slices.Contains(scripts, w) {
				out = append(out, w)
			}
		}
		for _, script := range scripts {
			out = append(out, commandLineWords(script, depth+1)...)
		}
	}
	return out
}

func outsideWrite(detail string) BashValidationResult {
	return BashValidationResult{Risk: BashRiskWrite, NeedsConfirm: true, ConfirmReason: serverapi.OutsideWriteConfirmReason + ": " + detail}
}

// pathOperand also reads the value of a name=value word, such as --output=/x or dd's of=/x.
func pathOperand(word string) string {
	if filepath.IsAbs(fspath.Native(word)) || strings.HasPrefix(word, "~") {
		return word
	}
	if _, value, ok := strings.Cut(word, "="); ok {
		return value
	}
	if strings.HasPrefix(word, "-") {
		return ""
	}
	return word
}

func homeWord(word string) bool {
	return strings.HasPrefix(word, "~") || ReferencesHomeDir(word) || strings.Contains(word, "${HOME")
}

func within(root, p string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// CommandPaths pulls path-like tokens (absolute, or relative with ".."
// traversal) from a command string, skipping flags.
func CommandPaths(cmd string) []string {
	var paths []string
	for token := range strings.FieldsSeq(cmd) {
		if strings.HasPrefix(token, "-") {
			continue
		}
		token = strings.TrimRight(token, ";&|>")
		if strings.HasPrefix(token, "/") || strings.Contains(token, "..") {
			paths = append(paths, token)
		}
	}
	return paths
}

// commandSegments splits a command into the stages that each run something: on
// &&, ||, |, ;, newline, and & (background), and on the boundaries of
// substitution — $(…), `…`, <(…), and a (…) subshell — so an inner command is
// classified on its own instead of hiding behind the outer one (`echo $(git
// commit -am wip)` reads as git commit, not echo). An operator inside quotes is
// literal text, so `grep 'a|b' f` stays one stage, but substitution still splits
// inside double quotes because the shell expands it there.
func commandSegments(cmd string) []string {
	var segs []string
	var cur strings.Builder
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			segs = append(segs, s)
		}
		cur.Reset()
	}
	var quote byte
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		// A backslash escapes nothing inside single quotes, so `'a\'` closes the
		// quote and what follows is another stage.
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
			cur.WriteByte(c)
		case c == '\\' && i+1 < len(cmd):
			cur.WriteByte(c)
			i++
			cur.WriteByte(cmd[i])
		// Substitution runs its body inside double quotes too, so these are
		// checked before the quoted-text case: `echo "$(git commit -am wip)"`
		// must classify git commit, not echo.
		case (c == '$' || c == '<' || c == '>') && i+1 < len(cmd) && cmd[i+1] == '(':
			flush()
			i++
		case c == '`':
			flush()
		case quote == '"':
			if c == '"' {
				quote = 0
			}
			cur.WriteByte(c)
		case c == '\'' || c == '"':
			quote = c
			cur.WriteByte(c)
		case c == '&' && strings.HasSuffix(cur.String(), ">"):
			// `2>&1` duplicates a descriptor; it does not background a stage.
			cur.WriteByte(c)
		case strings.IndexByte("&|;\n()", c) >= 0:
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return segs
}

// writeOperationCommands extends writeCommands with the destructive verbs that
// also write, for the out-of-workspace check.
var writeOperationCommands = append(append([]string{}, writeCommands...), "dd")

// containsWriteOperation checks if a command contains any write-like operation.
func containsWriteOperation(cmd string) bool {
	for _, op := range writeOperationCommands {
		if commandContains(cmd, op) {
			return true
		}
	}
	return hasWriteRedirection(cmd) || checkSedInPlace(cmd).Risk > BashRiskNone
}

// ReferencesHomeDir reports whether the command references the home directory
// via ~/ or $HOME, which generally resolves outside the workspace.
func ReferencesHomeDir(cmd string) bool {
	return strings.Contains(cmd, "~/") || strings.Contains(cmd, "$HOME")
}

// commandContains checks if a command starts with or pipes into a given command name.
func commandContains(cmd, target string) bool {
	parts := strings.Fields(target)
	if len(parts) == 1 {
		return commandContainsSingle(cmd, target)
	}
	return strings.Contains(cmd, target)
}

func commandContainsSingle(cmd, target string) bool {
	for _, seg := range commandSegments(cmd) {
		if seg == target || strings.HasPrefix(seg, target+" ") {
			return true
		}
	}
	return false
}

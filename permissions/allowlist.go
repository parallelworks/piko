package permissions

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/parallelworks/piko/problems"
)

type RuleSource string

const (
	SourceCLI     RuleSource = "cli"
	SourceUser    RuleSource = "user"
	SourceProject RuleSource = "project"
	SourceLocal   RuleSource = "local"
)

// RuleKind is the settings key a rule is listed under.
type RuleKind string

const (
	KindAllow RuleKind = "allow"
	KindAsk   RuleKind = "ask"
	KindDeny  RuleKind = "deny"
)

type Rule struct {
	Raw    string
	Source RuleSource
	Kind   RuleKind
}

type allowEntry struct {
	raw     string         // the rule as written, e.g. "Bash(git status *)"
	tool    string         // "Bash", "ReadFile", ...
	pattern string         // inner glob, e.g. "git status *"; empty for whole-tool entries
	whole   bool           // true for plain "ReadFile" entries (whitelist every call)
	broad   bool           // hands out nearly any command: auto mode ignores it, and no skill or suggestion grants it
	site    *regexp.Regexp // the site a browser rule names, as in Browser(domain:example.com)
	source  RuleSource
	kind    RuleKind
}

func (e allowEntry) rule() Rule {
	return Rule{Raw: e.raw, Source: e.source, Kind: e.kind}
}

// Allowlist pre-approves specific tool invocations from --allowedTools or
// settings, so they never prompt. Entries can grow at runtime (skill
// allowed-tools merge in from the TUI and turn goroutines concurrently).
type Allowlist struct {
	mu       sync.RWMutex
	entries  []allowEntry
	entrySet map[Rule]struct{}
}

func NewAllowlist(raw []string) *Allowlist {
	rules := make([]Rule, len(raw))
	for i, s := range raw {
		rules[i] = Rule{Raw: s}
	}
	return NewAllowlistRules(rules)
}

// NewAllowlistRules parses the rules, skipping any that fail to parse.
func NewAllowlistRules(rules []Rule) *Allowlist {
	a := &Allowlist{}
	for _, r := range rules {
		if e, err := ParseEntry(r.Raw); err == nil {
			e.source, e.kind = r.Source, r.Kind
			a.entries = append(a.entries, e)
		}
	}
	return a
}

func ParseEntry(s string) (allowEntry, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return allowEntry{}, problems.RuleInvalid.New("empty permission rule")
	}
	tool := s
	open := strings.IndexByte(s, '(')
	if open >= 0 {
		tool = strings.TrimSpace(s[:open])
	}
	if tool == "" {
		return allowEntry{}, problems.RuleInvalid.Newf("malformed permission rule %q: empty tool name", s)
	}
	if strings.ContainsFunc(tool, unicode.IsSpace) {
		return allowEntry{}, problems.RuleInvalid.Newf("malformed permission rule %q: tool name %q contains whitespace", s, tool)
	}
	if open < 0 {
		return allowEntry{raw: s, tool: s, whole: true, broad: broadRule(s, "", true)}, nil
	}
	if !strings.HasSuffix(s, ")") {
		return allowEntry{}, problems.RuleInvalid.Newf("malformed permission rule %q: missing closing paren", s)
	}
	pattern := s[open+1 : len(s)-1]
	return allowEntry{raw: s, tool: tool, pattern: pattern, broad: broadRule(tool, pattern, false), site: siteRegexp(tool, pattern)}, nil
}

// Entries returns the raw rule strings, in order.
func (a *Allowlist) Entries() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]string, len(a.entries))
	for i, e := range a.entries {
		out[i] = e.raw
	}
	return out
}

func (a *Allowlist) Rules() []Rule {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]Rule, len(a.entries))
	for i, e := range a.entries {
		out[i] = e.rule()
	}
	return out
}

// Narrow entries only, added once, so a skill grant never widens to the whole shell or grows the list.
func (a *Allowlist) AddScoped(raw []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range raw {
		e, err := ParseEntry(s)
		if err != nil || !e.narrowScope() {
			continue
		}
		if a.entrySet == nil {
			a.entrySet = make(map[Rule]struct{}, len(a.entries)+len(raw))
			for _, entry := range a.entries {
				a.entrySet[entry.rule()] = struct{}{}
			}
		}
		key := e.rule()
		if _, exists := a.entrySet[key]; exists {
			continue
		}
		a.entries = append(a.entries, e)
		a.entrySet[key] = struct{}{}
	}
}

// Each runs arbitrary code from its arguments (find via -exec); matched on the version-stripped basename.
var shellInterpreters = map[string]bool{
	"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true, "fish": true,
	"csh": true, "tcsh": true, "env": true, "eval": true, "exec": true, "source": true,
	"xargs": true, "nohup": true, "timeout": true, "setsid": true, "nice": true,
	"stdbuf": true, "watch": true, "sudo": true, "doas": true, "command": true, "ssh": true,
	"time": true, ".": true, "su": true, "parallel": true, "strace": true, "script": true,
	"find": true, "python": true, "perl": true, "ruby": true, "node": true, "nodejs": true,
	"deno": true, "bun": true, "php": true, "lua": true, "awk": true, "gawk": true,
	"mawk": true, "nawk": true, "busybox": true, "toybox": true, "builtin": true, "noglob": true,
	"nocorrect": true, "pkexec": true, "ionice": true, "taskset": true, "chrt": true, "ltrace": true,
	"flock": true, "unshare": true, "nsenter": true,
}

// isShellInterpreter matches name against shellInterpreters by basename with
// any trailing version stripped (python3, /usr/bin/perl5.36).
func isShellInterpreter(name string) bool {
	return shellInterpreters[shellName(name)]
}

// narrowScope reports whether the entry names a concrete command or path, the bar a skill grant or a saved suggestion must clear.
func (e allowEntry) narrowScope() bool {
	if e.whole || e.broad {
		return false
	}
	prefix := scopePrefix(e.pattern)
	if prefix == "" {
		return false
	}
	if e.tool == "Bash" {
		if fields := strings.Fields(prefix); len(fields) > 0 && isShellInterpreter(fields[0]) {
			return false
		}
	}
	return true
}

// scopePrefix returns a pattern's literal anchor — the text before its first
// glob metacharacter, sans trailing ":*"/"/**". Empty means it anchors nothing.
func scopePrefix(pattern string) string {
	p := pattern
	if s, ok := strings.CutSuffix(p, ":*"); ok {
		p = s
	} else if s, ok := strings.CutSuffix(p, "/**"); ok {
		p = s
	}
	if i := strings.IndexAny(p, "*?["); i >= 0 {
		p = p[:i]
	}
	return strings.TrimSpace(p)
}

// Reset drops all entries (used to discard skill grants on /clear).
func (a *Allowlist) Reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = nil
	a.entrySet = nil
}

var (
	// broadCommands run any code or package, or change anything in a repository or on disk.
	broadCommands = map[string]bool{
		"tsx": true, "npx": true, "pnpx": true, "bunx": true, "uvx": true, "py": true, "pypy": true, "pythonw": true, "pyw": true,
		"rscript": true, "julia": true, "osascript": true, "pwsh": true, "powershell": true, "git": true, "rm": true,
	}
	// subcommandRunners run any script or package through these subcommands.
	subcommandRunners = map[string][]string{
		"npm": {"run", "run-script", "exec", "x", "init", "create"}, "pnpm": {"run", "exec", "dlx", "create"},
		"yarn": {"run", "exec", "dlx", "node", "create"}, "bun": {"run", "exec", "x", "create"}, "deno": {"run", "eval", "task"},
		"go": {"run"}, "uv": {"run", "tool run"},
	}
	// scriptInterpreters run the script their first argument names; the other shellInterpreters wrap a command any later word may start.
	scriptInterpreters = map[string]bool{
		"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true, "fish": true, "csh": true, "tcsh": true,
		"source": true, ".": true, "python": true, "perl": true, "ruby": true, "node": true, "nodejs": true, "deno": true,
		"bun": true, "php": true, "lua": true, "awk": true, "gawk": true, "mawk": true, "nawk": true,
	}
	assignment   = regexp.MustCompile(`^[a-z_][a-z0-9_]*=`)
	dottedModule = regexp.MustCompile(`^\w+\.[\w.]+$`)
)

const globChars = "*?["

func hasGlob(word string) bool { return strings.ContainsAny(word, globChars) }

// broadRule reports whether a rule hands out nearly any command.
func broadRule(tool, pattern string, whole bool) bool {
	switch {
	case tool == "NotebookRun":
		return true
	case tool != "Bash":
		return false
	case whole || scopePrefix(pattern) == "":
		return true
	}
	p := strings.ToLower(pattern)
	if s, ok := strings.CutSuffix(p, ":*"); ok {
		p = s + " *"
	}
	return broadCommand(strings.Fields(p))
}

// broadCommand reports whether a Bash rule's words could run nearly any command.
func broadCommand(words []string) bool {
	for len(words) > 0 && assignment.MatchString(words[0]) {
		if hasGlob(words[0]) {
			return true
		}
		words = words[1:]
	}
	if len(words) == 0 {
		return false
	}
	if i := strings.IndexAny(words[0], globChars); i >= 0 {
		return mayNameRunner(words[0][:i])
	}
	name, args := shellName(strings.TrimSuffix(words[0], ".exe")), words[1:]
	if subs, ok := subcommandRunners[name]; ok && (len(args) == 0 || reachesSubcommand(args, subs)) {
		return true
	}
	switch {
	case shellInterpreters[name] && !scriptInterpreters[name]:
		return len(args) == 0 || slices.ContainsFunc(args, hasGlob)
	case shellInterpreters[name] || broadCommands[name]:
		return openArgs(name, args)
	}
	return false
}

// mayNameRunner reports whether a command word whose wildcard follows stem could name a runner.
func mayNameRunner(stem string) bool {
	base := stem[strings.LastIndexAny(stem, `/\`)+1:]
	if unversioned := strings.TrimRight(base, "0123456789."); unversioned != "" {
		base = unversioned
	}
	return keyHasPrefix(shellInterpreters, base) || keyHasPrefix(broadCommands, base) || keyHasPrefix(subcommandRunners, base)
}

func keyHasPrefix[V any](m map[string]V, prefix string) bool {
	for k := range m {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

// reachesSubcommand reports whether a runner's arguments could reach one of subs with its arguments open, past any leading options.
func reachesSubcommand(args, subs []string) bool {
	for k, w := range args {
		if hasGlob(w) {
			return true
		}
		for _, sub := range subs {
			if n := strings.Count(sub, " ") + 1; n <= len(args)-k && strings.Join(args[k:k+n], " ") == sub {
				return openArgs("", args[k+n:])
			}
		}
		// Only an option, or a value the option before it may take, comes before the subcommand.
		if !strings.HasPrefix(w, "-") && (k == 0 || !strings.HasPrefix(args[k-1], "-") || strings.Contains(args[k-1], "=")) {
			return false
		}
	}
	return false
}

// openArgs reports whether a runner's arguments in a rule leave what it runs open: any at all, or a wildcard after a leading option or setting.
func openArgs(name string, args []string) bool {
	switch {
	case len(args) == 0 || hasGlob(args[0]):
		return true
	case !strings.HasPrefix(args[0], "-") && !assignment.MatchString(args[0]), !slices.ContainsFunc(args, hasGlob):
		return false
	}
	// A dotted module such as python -m http.server names the code that runs.
	return name != "python" || len(args) < 2 || args[0] != "-m" || !dottedModule.MatchString(args[1])
}

// matches reports whether any entry pre-approves this tool invocation, skipping broad rules when auto is set. For Bash every sub-command must be individually allowlisted to prevent smuggling via compound commands.
func (a *Allowlist) matches(tool string, args json.RawMessage, auto bool) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if tool == "Bash" {
		return a.matchesBash(commandString(tool, args), auto)
	}
	value := commandString(tool, args)
	for _, e := range a.entries {
		if e.tool != tool || auto && e.broad {
			continue
		}
		if e.whole {
			return true
		}
		if matchPattern(e.pattern, value) {
			return true
		}
	}
	return false
}

// MatchesResolvedPath reports whether a path-scoped entry pre-approves the
// canonical resolved path for this tool. Whole-tool entries deliberately do
// not match: they suppress prompts for in-policy calls but must not widen a
// tool's filesystem scope (e.g. a bare ReadFile entry saved before
// outside-workspace reads existed must not become a filesystem-wide grant).
func (a *Allowlist) MatchesResolvedPath(tool, path string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, e := range a.entries {
		if e.tool != tool || e.whole {
			continue
		}
		if matchPattern(e.pattern, path) {
			return true
		}
	}
	return false
}

func hasSubstitution(command string) bool {
	return strings.Contains(command, "$(") || strings.Contains(command, "`") ||
		strings.Contains(command, "<(") || strings.Contains(command, ">(")
}

// matchesBash requires every sub-command to be individually allowlisted; command and process substitution are never auto-approved. The caller holds the read lock.
func (a *Allowlist) matchesBash(command string, auto bool) bool {
	if hasSubstitution(command) {
		return false
	}
	segments := splitBashSegments(command)
	if len(segments) == 0 {
		return false
	}
	for _, seg := range segments {
		if !a.matchesBashSegment(seg, auto) {
			return false
		}
	}
	return true
}

func (a *Allowlist) matchesBashSegment(seg string, auto bool) bool {
	for _, e := range a.entries {
		if e.tool != "Bash" || auto && e.broad {
			continue
		}
		if e.whole {
			return true
		}
		if matchPattern(e.pattern, seg) {
			return true
		}
	}
	return false
}

// splitBashSegments splits on &&, ||, |, ;, &, and newlines; splitting on & prevents `git status & curl evil` from matching `Bash(git status *)`.
func splitBashSegments(cmd string) []string {
	cmd = strings.ReplaceAll(cmd, "&&", "\n")
	cmd = strings.ReplaceAll(cmd, "||", "\n")
	cmd = strings.ReplaceAll(cmd, "&", "\n")
	cmd = strings.ReplaceAll(cmd, ";", "\n")
	cmd = strings.ReplaceAll(cmd, "|", "\n")
	var segs []string
	for s := range strings.SplitSeq(cmd, "\n") {
		if s = strings.TrimSpace(s); s != "" {
			segs = append(segs, s)
		}
	}
	return segs
}

func commandString(tool string, args json.RawMessage) string {
	if tool == "Bash" {
		var m struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(args, &m)
		return m.Command
	}
	return extractPath(args)
}

// ":*" or a lone trailing " *" matches any arguments; "/**" a directory's contents; otherwise path.Match.
func matchPattern(pattern, value string) bool {
	value = strings.TrimSpace(value)
	if prefix, ok := argsPrefix(pattern); ok {
		return value == prefix || strings.HasPrefix(value, prefix+" ")
	}
	if prefix, ok := strings.CutSuffix(pattern, "/**"); ok {
		return value == prefix || strings.HasPrefix(value, prefix+"/")
	}
	if ok, err := path.Match(pattern, value); err == nil && ok {
		return true
	}
	return pattern == value
}

// "git log *" reads as "git log:*", which also matches a bare "git log".
func argsPrefix(pattern string) (string, bool) {
	if prefix, ok := strings.CutSuffix(pattern, ":*"); ok {
		return prefix, true
	}
	if prefix, ok := strings.CutSuffix(pattern, " *"); ok && !strings.ContainsAny(prefix, "*?[") {
		return prefix, true
	}
	return "", false
}

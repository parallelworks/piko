package permissions

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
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
	KindDeny  RuleKind = "deny"
)

type Rule struct {
	Raw    string
	Source RuleSource
	Kind   RuleKind
}

type allowEntry struct {
	raw     string // the rule as written, e.g. "Bash(git status *)"
	tool    string // "Bash", "ReadFile", ...
	pattern string // inner glob, e.g. "git status *"; empty for whole-tool entries
	whole   bool   // true for plain "ReadFile" entries (whitelist every call)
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
		return allowEntry{raw: s, tool: s, whole: true}, nil
	}
	if !strings.HasSuffix(s, ")") {
		return allowEntry{}, problems.RuleInvalid.Newf("malformed permission rule %q: missing closing paren", s)
	}
	return allowEntry{raw: s, tool: tool, pattern: s[open+1 : len(s)-1]}, nil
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
	base := path.Base(strings.ToLower(name))
	return shellInterpreters[base] || shellInterpreters[unversioned(base)]
}

// unversioned is a command's basename without a trailing version: /usr/bin/python3.12 is python.
func unversioned(name string) string {
	return strings.TrimRight(path.Base(name), "0123456789.")
}

// narrowScope reports whether the entry names a concrete command or path, the bar a skill grant or a saved suggestion must clear.
func (e allowEntry) narrowScope() bool {
	if e.whole || e.broad() {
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
	// broadCommands reach nearly anything beyond what the shell interpreters do: they run any code or package, or change
	// anything in a repository or on disk. Matched on the unversioned name.
	broadCommands = map[string]bool{
		"tsx": true, "npx": true, "bunx": true, "uvx": true, "py": true, "pypy": true, "pythonw": true, "pyw": true,
		"rscript": true, "julia": true, "osascript": true, "pwsh": true, "powershell": true, "git": true, "rm": true,
	}
	// subcommandRunners run any script or package through these subcommands.
	subcommandRunners = map[string][]string{
		"npm": {"run", "run-script", "exec", "x"}, "pnpm": {"run", "exec", "dlx"}, "yarn": {"run", "exec", "dlx"},
		"go": {"run"}, "uv": {"run"},
	}
	leadingSetting = regexp.MustCompile(`^ (-|[a-z_][a-z0-9_]*=)`)
	dottedModule   = regexp.MustCompile(`^-m\s+\w+\.[\w.]+(\s*:|\s+)$`)
)

// broad reports whether the rule hands out nearly any command: auto mode ignores it, and no skill or suggestion grants it.
func (e allowEntry) broad() bool {
	if e.tool == "NotebookRun" {
		return true
	}
	if e.tool != "Bash" {
		return false
	}
	if e.whole || scopePrefix(e.pattern) == "" {
		return true
	}
	p := strings.ToLower(strings.Join(strings.Fields(e.pattern), " "))
	end := strings.IndexAny(p, " :*")
	if end < 0 {
		end = len(p)
	}
	name, rest := unversioned(p[:end]), p[end:]
	if subs, ok := subcommandRunners[name]; ok {
		if anyArgs(rest) {
			return true
		}
		if rest, ok = cutSubcommand(rest, subs); !ok {
			return false
		}
	} else if !isShellInterpreter(name) && !broadCommands[name] {
		return false
	}
	switch {
	case anyArgs(rest):
		return true
	case leadingSetting.MatchString(rest) && strings.HasSuffix(rest, "*"):
		return name != "python" || !dottedModule.MatchString(rest[1:len(rest)-1])
	}
	return false
}

// anyArgs reports whether what follows a command in a rule leaves its arguments open.
func anyArgs(rest string) bool {
	return rest == "" || rest == ":*" || rest == " *" || rest == "*"
}

// cutSubcommand returns what follows the first of subs that rest starts with as a whole word.
func cutSubcommand(rest string, subs []string) (string, bool) {
	for _, sub := range subs {
		after, ok := strings.CutPrefix(rest, " "+sub)
		if ok && (after == "" || strings.ContainsAny(after[:1], " :*")) {
			return after, true
		}
	}
	return "", false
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
		if e.tool != tool || auto && e.broad() {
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
		if e.tool != "Bash" || auto && e.broad() {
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

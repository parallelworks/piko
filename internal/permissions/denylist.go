package permissions

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/idna"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// ruleList matches calls against the rules of one kind, deny or ask, which read a call the same way. It never changes once built.
type ruleList struct {
	entries []ruleEntry
}

// Denylist refuses the calls its rules match, in every permission mode.
type Denylist struct{ ruleList }

type ruleEntry struct {
	rule Rule
	// tool is a tool name, a glob over names such as mcp__*, or an MCP server's prefix such as mcp__github.
	tool     string
	toolGlob *regexp.Regexp
	// content is what the rule names inside a call; empty for a rule on the whole tool.
	content string
	// matches reads content against a call's value; nil when piko reads no such value.
	matches *regexp.Regexp
	// names matches the command names a Bash rule can start with.
	names *regexp.Regexp
}

// NewDenylist parses the rules, skipping any that fail to parse.
func NewDenylist(rules []Rule) *Denylist { return &Denylist{newRuleList(KindDeny, rules)} }

func newRuleList(kind RuleKind, rules []Rule) ruleList {
	var l ruleList
	for _, r := range rules {
		e, err := ParseEntry(r.Raw)
		if err != nil {
			continue
		}
		r.Kind = kind
		entry := ruleEntry{rule: r, tool: e.tool}
		if strings.Contains(e.tool, "*") {
			entry.toolGlob = regexp.MustCompile("^" + wildcardExpr(e.tool) + "$")
		}
		if content := strings.TrimSpace(e.pattern); !e.whole && content != "*" {
			entry.content = content
			entry.matches = contentRegexp(e.tool, content)
			if e.tool == "Bash" {
				entry.names = commandNameRegexp(content)
			}
		}
		l.entries = append(l.entries, entry)
	}
	return l
}

// contentRegexp compiles what a rule on tool names inside a call, or nil when piko reads no such value.
func contentRegexp(tool, content string) *regexp.Regexp {
	switch tool {
	case "Bash":
		return commandRegexp(content)
	case "Task", "Skill":
		return regexp.MustCompile("^" + wildcardExpr(content) + "$")
	case "WebFetch":
		if domain, ok := strings.CutPrefix(content, "domain:"); ok {
			labels := strings.Split(strings.TrimSpace(domain), ".")
			for i, label := range labels {
				if !strings.Contains(label, "*") {
					labels[i] = dialedHost(label)
				}
			}
			return hostRegexp(strings.TrimSuffix(strings.ToLower(strings.Join(labels, ".")), "."))
		}
	}
	return nil
}

// dialedHost is a host as the HTTP client dials it: mapped to ASCII as net/http maps it, so ｅｘａｍｐｌｅ。com is example.com, lowercased and without a trailing dot.
func dialedHost(host string) string {
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// hostRegexp reads *.example.com as every subdomain, at any depth; any other * stays inside one label, so example.* never reaches example.evil.com.
func hostRegexp(pattern string) *regexp.Regexp {
	if pattern == "*" {
		return regexp.MustCompile(".")
	}
	if parent, ok := strings.CutPrefix(pattern, "*."); ok {
		return regexp.MustCompile(`^.+\.` + regexp.QuoteMeta(parent) + "$")
	}
	parts := strings.Split(pattern, "*")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.MustCompile("^" + strings.Join(parts, `[^.]*`) + "$")
}

func (l ruleList) Rules() []Rule {
	out := make([]Rule, len(l.entries))
	for i, e := range l.entries {
		out[i] = e.rule
	}
	return out
}

// wholeTool reports the rule on the whole tool, with nothing inside the call to name.
func (l ruleList) wholeTool(name string) (Rule, bool) {
	for _, e := range l.entries {
		if e.content == "" && e.namesTool(name) {
			return e.rule, true
		}
	}
	return Rule{}, false
}

// overTool reports the rule on the whole tool an allow rule names.
func (l ruleList) overTool(allowRule string) (Rule, bool) {
	e, err := ParseEntry(allowRule)
	if err != nil {
		return Rule{}, false
	}
	return l.wholeTool(e.tool)
}

// DeniesTool reports the rule that takes the whole tool away.
func (d *Denylist) DeniesTool(name string) (Rule, bool) { return d.wholeTool(name) }

// Blocks reports the deny rule that takes away the whole tool an allow rule names, leaving that rule nothing to allow.
func (d *Denylist) Blocks(allowRule string) (Rule, bool) { return d.overTool(allowRule) }

func (e ruleEntry) namesTool(name string) bool {
	switch {
	case e.tool == name:
		return true
	case e.toolGlob != nil:
		return e.toolGlob.MatchString(name)
	case strings.HasPrefix(e.tool, MCPToolPrefix):
		return strings.HasPrefix(name, e.tool+"__")
	}
	return false
}

// Denies says why a deny rule refuses this call, judged on its tool and on the content a rule can name.
func (d *Denylist) Denies(tool string, args json.RawMessage) (string, bool) {
	if _, ok := d.DeniesTool(tool); ok {
		return "Permission to use " + tool + " has been denied.", true
	}
	e, complete, ok := d.matchContent(tool, args)
	switch {
	case !complete:
		return "Permission to use Bash with command " + strings.TrimSpace(extractCommand(args)) + " has been denied: it is too long to check against the deny rules.", true
	case !ok:
		return "", false
	case tool == "Bash":
		return "Permission to use Bash with command " + strings.TrimSpace(extractCommand(args)) + " has been denied.", true
	}
	return "Permission to use " + tool + " with " + e.content + " has been denied.", true
}

// matchContent finds the rule that names content inside this call; complete is false when the call holds more than the caps let it read.
func (l ruleList) matchContent(tool string, args json.RawMessage) (match ruleEntry, complete, ok bool) {
	var values []string
	for _, e := range l.entries {
		if e.tool != tool || e.matches == nil {
			continue
		}
		if values == nil {
			if values, complete = callValues(tool, args); !complete {
				return ruleEntry{}, false, false
			}
			if len(values) == 0 {
				return ruleEntry{}, true, false
			}
		}
		if slices.ContainsFunc(values, e.matches.MatchString) {
			return e, true, true
		}
	}
	return ruleEntry{}, true, false
}

// PathRule is an ask or deny rule's path pattern. Writes marks a rule on a writing tool, which leaves reads alone; a rule on a reading tool covers both.
type PathRule struct {
	Raw     string
	Pattern string
	Writes  bool
}

var (
	readingTools = []string{"ReadFile", "ReadVideo", "NotebookRead", "GlobSearch", "GrepSearch"}
	writingTools = []string{"WriteFile", "EditFile", "NotebookEdit"}
)

func (l ruleList) PathRules() []PathRule {
	var out []PathRule
	for _, e := range l.entries {
		switch {
		case e.content == "":
		case slices.Contains(readingTools, e.tool):
			out = append(out, PathRule{Raw: e.rule.Raw, Pattern: e.content})
		case slices.Contains(writingTools, e.tool):
			out = append(out, PathRule{Raw: e.rule.Raw, Pattern: e.content, Writes: true})
		}
	}
	return out
}

// callValues is what a content rule on tool is matched against: a command's readings, the agent type, the skill or the fetched host. complete is false when a command holds more than the caps let it read.
func callValues(tool string, args json.RawMessage) (values []string, complete bool) {
	if tool == "Bash" {
		return CommandReadings(extractCommand(args))
	}
	var fields struct {
		SubagentType string `json:"subagent_type"`
		Name         string `json:"name"`
		URL          string `json:"url"`
	}
	if json.Unmarshal(args, &fields) != nil {
		return nil, true
	}
	var value string
	switch tool {
	case "Task":
		// An untyped spawn runs the default agent.
		value = cmp.Or(fields.SubagentType, "default")
	case "Skill":
		value = strings.TrimPrefix(strings.TrimSpace(fields.Name), "/")
	case "WebFetch":
		if u, err := url.Parse(strings.TrimSpace(fields.URL)); err == nil {
			value = dialedHost(u.Hostname())
		}
	}
	if value == "" {
		return nil, true
	}
	return []string{value}, true
}

// CommandReadings are the texts of a command a Bash rule is matched against, as normalizeCommand writes them: the whole command, each simple command, its name as a basename, and what follows a wrapper. complete is false when a cap stopped the reading.
func CommandReadings(command string) (readings []string, complete bool) {
	read := readCommand(command, nil)
	return read.candidates, read.complete
}

// CommandCalls are the words, quotes removed, of each simple command a command runs, those in a script, alias or line it hands a shell included, and each variable they set as name=value. complete is false when a cap stopped the reading.
func CommandCalls(command string) (calls [][]string, assigns []string, complete bool) {
	read := readCommand(command, nil)
	return read.runs, read.assigns, read.complete
}

// commandRegexp compiles a Bash rule: X:* and a lone trailing " *" also match the bare X, and any other * matches any text.
func commandRegexp(pattern string) *regexp.Regexp {
	pattern = normalizeCommand(pattern)
	prefix, ok := strings.CutSuffix(pattern, ":*")
	if !ok {
		if p, trailing := strings.CutSuffix(pattern, " *"); trailing && !strings.Contains(p, "*") {
			prefix, ok = p, true
		}
	}
	if ok {
		return regexp.MustCompile("(?s)^" + wildcardExpr(prefix) + "( .*)?$")
	}
	return regexp.MustCompile("(?s)^" + wildcardExpr(pattern) + "$")
}

func wildcardExpr(pattern string) string {
	parts := strings.Split(pattern, "*")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return strings.Join(parts, ".*")
}

// normalizeCommand collapses whitespace and lowercases the command name, which a case-insensitive filesystem runs either way.
func normalizeCommand(command string) string {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return ""
	}
	fields[0] = strings.ToLower(fields[0])
	return strings.Join(fields, " ")
}

const (
	// maxCommandSources caps the texts read as commands from one: it, each script and wrapped line in it, and its quoted code.
	maxCommandSources = 16
	// maxReadingBytes caps the text a command's readings add up to: what follows a wrapper is read from every later word, which grows with the square of the command.
	maxReadingBytes = 4 << 20
)

// commandReading is what piko reads of a command before it runs.
type commandReading struct {
	// candidates is every text a Bash rule refuses: the whole command, each simple command in it, its name as a basename, and what follows a wrapper.
	candidates []string
	// asks are commands in quoted text that only run if something evaluates it, such as a '$(…)' set as PS4: a rule matching one asks first.
	asks []string
	// calls are the simple commands' words, so a rule's command written after a program that may run it asks first.
	calls [][]string
	// runs are the calls outside quoted text that only runs if something evaluates it.
	runs [][]string
	// assigns are the variables those set, as name=value, which a program they run may run in turn, as git does GIT_PAGER.
	assigns []string
	// unread names each reading holding a part only known when it runs, "" when that part is its name.
	unread []string
	// quotedCode is the text of each source that runs only if something evaluates it.
	quotedCode []string
	// complete is false once a cap stops the reading, since a rule could match what is left unread.
	complete bool
}

// readSource is text piko reads as commands. partial marks code that runs with more words than it shows, such as an alias's value; maybe marks quoted text that only runs if something evaluates it.
type readSource struct {
	text           string
	partial, maybe bool
}

func readCommand(command string, env map[string]string) commandReading {
	budget := maxReadingBytes - len(command)
	read := commandReading{candidates: []string{normalizeCommand(command)}}
	unread := func(name string) { read.unread = append(read.unread, name) }
	if env["BASH_ENV"] != "" || env["ENV"] != "" {
		// Each bash in the command first runs the file these name, after expanding them.
		unread("")
	}
	add := func(c shellCall, from, size int, maybe bool, fills []string, filledName bool) bool {
		if budget -= size; budget < 0 {
			return false
		}
		words := c.words[from:]
		texts := []string{normalizeCommand(strings.Join(words, " "))}
		if strings.Contains(words[0], "/") {
			texts = append(texts, normalizeCommand(path.Base(words[0])+" "+strings.Join(words[1:], " ")))
		}
		if maybe {
			read.asks = append(read.asks, texts...)
		} else {
			read.candidates = append(read.candidates, texts...)
		}
		switch {
		case c.open[from] && maybe:
			// Quoted code is expanded, not run, so only the commands in its substitutions count.
		case c.open[from] || filledName || fillsShell(words, fills):
			unread("")
		case fills != nil || slices.Contains(c.open[from:], true):
			unread(strings.ToLower(words[0]))
		}
		return true
	}
	sources := []readSource{{text: command}}
	var code []string
	for _, name := range slices.Sorted(maps.Keys(env)) {
		// A program may run a variable as a command line, as git does GIT_SSH_COMMAND.
		if env[name] != "" {
			code = append(code, env[name])
		}
	}
	if len(code) > 0 {
		sources = append(sources, readSource{text: strings.Join(code, "\n"), maybe: true})
	}
	// later are the lines envSplitLine gives, read once the sources are, so they take no source's place.
	var later []readSource
	for i := 0; i < len(sources); i++ {
		if i == maxCommandSources {
			return read
		}
		src := sources[i]
		if src.maybe {
			read.quotedCode = append(read.quotedCode, src.text)
		}
		calls, quoted, extglob, assigns := simpleCommands(src.text)
		if !src.maybe {
			read.assigns = append(read.assigns, assigns...)
		}
		if extglob {
			// An extended glob can run code: a $(…) in its pattern, or a zsh glob qualifier.
			unread("")
		}
		if quoted != "" {
			sources = append(sources, readSource{text: quoted, maybe: true})
		}
		for _, c := range calls {
			words := c.words
			read.calls = append(read.calls, words)
			if !src.maybe {
				read.runs = append(read.runs, words)
			}
			for _, script := range ShellScripts(words) {
				sources = append(sources, readSource{text: script, maybe: src.maybe})
			}
			held, unknown := heldSources(c, src.maybe)
			line, _, readable := envSplitLine(c)
			if line != "" {
				later = append(later, readSource{text: line, maybe: src.maybe})
			}
			for _, h := range held {
				// A line with nothing left to unquote reads back as itself.
				if h.text != src.text {
					sources = append(sources, h)
				}
			}
			if unknown || !readable || shellReadsInput(words) || rebindsCommand(words) {
				unread("")
			}
			if src.partial {
				unread(callName(c))
			}
			size := len(words) - 1
			for _, w := range words {
				size += len(w)
			}
			if !add(c, 0, size, src.maybe, nil, false) {
				return read
			}
			if !isShellInterpreter(words[0]) {
				continue
			}
			// These fill in words of the command they run: xargs from its input, find with each path it finds. starts are where that command begins.
			var fills []string
			var starts []int
			switch path.Base(strings.ToLower(words[0])) {
			case "parallel":
				// It runs its input as commands when given none, and {= =} as Perl.
				unread("")
			case "find":
				fills = []string{"{}"}
				for j, w := range words {
					if slices.Contains([]string{"-exec", "-execdir", "-ok", "-okdir"}, w) {
						starts = append(starts, j+1)
					}
				}
			case "xargs":
				var start int
				fills, _, start = XargsFills(words[1:])
				starts = []int{start + 1}
			}
			// Options and values can come between a wrapper and what it runs, so any later word may start the command.
			for j := 1; j < len(words); j++ {
				size -= len(words[j-1]) + 1
				if !add(c, j, size, src.maybe, fills, slices.Contains(starts, j) && containsAny(words[j], fills)) {
					return read
				}
			}
		}
		if i == len(sources)-1 {
			sources, later = append(sources, later...), nil
		}
	}
	read.complete = true
	return read
}

func callName(c shellCall) string {
	if c.open[0] {
		return ""
	}
	return strings.ToLower(c.words[0])
}

func containsAny(s string, subs []string) bool {
	return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(s, sub) })
}

// fillsShell reports a shell in a filled-in command whose commands are filled in too: a -c with nothing after it, or a command holding a fill string.
func fillsShell(words, fills []string) bool {
	if fills == nil || !slices.Contains(shellNames, shellName(words[0])) {
		return false
	}
	script, from := shellCommand(words[1:])
	return from == fromNothing || from == fromArg && containsAny(script, fills)
}

// xargsLongOptions are GNU xargs's long options, which it takes abbreviated to any prefix only one of them starts with.
var xargsLongOptions = []string{"arg-file", "delimiter", "eof", "exit", "help", "interactive", "max-args", "max-chars", "max-lines", "max-procs", "no-run-if-empty", "null", "open-tty", "process-slot-var", "replace", "show-limits", "verbose", "version"}

// XargsFills are the strings xargs replaces in the command it runs, from -I, -J, -i or --replace, empty but not nil when it only appends its input, the option that sets each, and where in args, the words after xargs, that command starts.
func XargsFills(args []string) (fills, options []string, start int) {
	fills = []string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return fills, options, i + 1
		}
		if len(a) < 2 || a[0] != '-' {
			return fills, options, i
		}
		if long, ok := strings.CutPrefix(a, "--"); ok {
			name, value, valued := strings.Cut(long, "=")
			if matches := slices.DeleteFunc(slices.Clone(xargsLongOptions), func(o string) bool { return !strings.HasPrefix(o, name) }); len(matches) == 1 && name != "" {
				name = matches[0]
			}
			switch {
			case name == "replace":
				fills, options = append(fills, cmp.Or(value, "{}")), append(options, "--replace")
			case !valued && slices.Contains([]string{"arg-file", "delimiter", "max-args", "max-procs", "max-chars", "process-slot-var"}, name):
				i++
			}
			continue
		}
		for k := 1; k < len(a); k++ {
			c, rest := a[k], a[k+1:]
			if strings.IndexByte("IJi", c) >= 0 {
				if rest == "" && c != 'i' && i+1 < len(args) {
					i++
					rest = args[i]
				}
				fills, options = append(fills, cmp.Or(rest, "{}")), append(options, "-"+string(c))
				break
			}
			// These take a value: in the next argument when nothing follows them, except -e and -l, whose value is optional.
			if strings.IndexByte("adELnPRSsel", c) >= 0 {
				if rest == "" && strings.IndexByte("el", c) < 0 {
					i++
				}
				break
			}
		}
	}
	return fills, options, len(args)
}

// subcommandTools take their own subcommand first: git rm runs git, not rm.
var subcommandTools = []string{"git", "docker", "podman", "npm", "pnpm", "yarn", "bun", "brew", "cargo", "go", "gh", "kubectl", "helm", "pip", "conda", "apt", "apt-get", "dnf", "yum"}

// stringShells hand the words after them to a shell as one command line.
var stringShells = []string{"ssh", "watch", "su", "runuser", "flock", "script", "sudo", "doas"}

// heldSources are commands a call holds as text: an alias's value or a mapfile callback, which run with more words, and the command line a wrapper hands a shell or env -S splits. unknown is set when that line has a part only known when it runs.
func heldSources(c shellCall, maybe bool) (out []readSource, unknown bool) {
	words := c.words
	switch shellName(words[0]) {
	case "alias":
		for _, w := range words[1:] {
			if _, value, ok := strings.Cut(w, "="); ok {
				out = append(out, readSource{text: value, partial: true, maybe: maybe})
			}
		}
		return out, false
	case "mapfile", "readarray":
		for i, a := range words[1:] {
			if callback, ok := strings.CutPrefix(a, "-C"); ok {
				if callback == "" && i+2 < len(words) {
					callback = words[i+2]
				}
				out = append(out, readSource{text: callback, partial: true, maybe: maybe})
			}
		}
		return out, false
	}
	line, unknown := wrappedLine(c)
	if line != "" {
		out = append(out, readSource{text: line, maybe: maybe})
	}
	return out, unknown
}

// HeldScripts are the commands a call holds as text, read from its expanded arguments: an alias's value, a mapfile callback, and the line a wrapper hands a shell or env -S splits.
func HeldScripts(args []string) []string {
	held, _ := heldSources(shellCall{words: args, open: make([]bool, len(args))}, false)
	out := make([]string, 0, len(held))
	for _, h := range held {
		out = append(out, h.text)
	}
	return out
}

// RunTimeCode is what a command run with env holds that only settles as it runs: quoted code that runs if something evaluates it, such as a '$(…)' set as PS4, and whether it runs code whose text piko can't know first, such as a script it reads from its input or a command it names with an expansion.
func RunTimeCode(command string, env map[string]string) (quoted []string, unread bool) {
	read := readCommand(command, env)
	return read.quotedCode, !read.complete || slices.Contains(read.unread, "")
}

// wrappedLine is the command line a wrapper in a call hands a shell, or env -S's string as the command it splits into; unknown is set when that line has a part only known when it runs.
func wrappedLine(c shellCall) (line string, unknown bool) {
	words := c.words
	for i, w := range words {
		if i > 0 && !isShellInterpreter(words[0]) {
			break
		}
		name := shellName(w)
		if slices.Contains(stringShells, name) {
			if slices.Contains(c.open[i+1:], true) {
				return "", true
			}
			if slices.ContainsFunc(words[i+1:], hasShellSyntax) {
				return strings.Join(words[i:], " "), false
			}
		}
		if name != "env" {
			continue
		}
		for k, a := range words[i+1:] {
			if split := envSplitString.FindStringSubmatch(a); split != nil {
				return strings.Join(append([]string{"env", split[1]}, words[i+k+2:]...), " "), false
			}
		}
	}
	return "", false
}

// envSplitString is env's -S or --split-string with its string attached, which env splits into the command it runs.
var envSplitString = regexp.MustCompile(`^(?:-[0iv]*S|--split-string=)(.+)$`)

var (
	// envLongOptions are GNU env's long options, which it takes abbreviated to any prefix only one of them starts with, and envLongValues those that take a value, after = or in the next word.
	envLongOptions = []string{"argv0", "block-signal", "chdir", "debug", "default-signal", "help", "ignore-environment", "ignore-signal", "list-signal-handling", "null", "split-string", "unset", "version"}
	envLongValues  = []string{"argv0", "chdir", "split-string", "unset"}
)

// envShortValues are the short options GNU and BSD env take a value with, the rest of the word or the next one.
const envShortValues = "CLPSUau"

// envSplit is the string env's -S or --split-string, abbreviated or not, gives it to split into the command it runs, attached or in the next word, and where in args, the words after env, the words after it start; false when env's own words, before the command it runs, hold none.
func envSplit(args []string) (split string, after int, ok bool) {
	for k := 0; k < len(args); k++ {
		a := args[k]
		switch {
		case a == "--":
			return "", 0, false
		case a == "-" || assignmentWord.MatchString(a):
		case strings.HasPrefix(a, "--"):
			name, value, inline := strings.Cut(a[2:], "=")
			full := name
			if matches := slices.DeleteFunc(slices.Clone(envLongOptions), func(o string) bool { return !strings.HasPrefix(o, name) }); len(matches) == 1 && name != "" {
				full = matches[0]
			}
			if !slices.Contains(envLongValues, full) {
				continue
			}
			if !inline {
				if k++; k == len(args) {
					return "", 0, false
				}
				value = args[k]
			}
			if full == "split-string" {
				return value, k + 1, true
			}
		case len(a) > 1 && a[0] == '-':
			for j := 1; j < len(a); j++ {
				if strings.IndexByte(envShortValues, a[j]) < 0 {
					continue
				}
				value := a[j+1:]
				if value == "" {
					if k++; k == len(args) {
						return "", 0, false
					}
					value = args[k]
				}
				if a[j] == 'S' {
					return value, k + 1, true
				}
				break
			}
		default:
			return "", 0, false
		}
	}
	return "", 0, false
}

// EnvSplit is the command env runs when a call's first env with a -S among its own words splits that string, with the words after it, which env passes on as they are, quoted; "" when no env has one, and at is where that env stands. A later env's -S is among those words, and is found reading the line. HeldScripts reads a string attached to any word after env instead, and joins the words after it without quotes. readable is false when the string holds a backslash or a line break: GNU and BSD env read a backslash there as a sequence of their own, such as \_ between words or \c ending the string, or refuse it, and take a newline, vertical tab, form feed or carriage return as a space, where bash reads each otherwise.
func EnvSplit(args []string) (line string, at int, readable bool) {
	return envSplitLine(shellCall{words: args, open: make([]bool, len(args))})
}

func envSplitLine(c shellCall) (line string, at int, readable bool) {
	for i, w := range c.words {
		if i > 0 && !isShellInterpreter(c.words[0]) {
			break
		}
		if shellName(w) != "env" {
			continue
		}
		split, after, ok := envSplit(c.words[i+1:])
		if !ok {
			continue
		}
		if strings.ContainsAny(split, "\\\n\v\f\r") {
			return "", i, false
		}
		words := []string{"env", split}
		for k := i + 1 + after; k < len(c.words); k++ {
			word := c.words[k]
			if !c.open[k] {
				var err error
				if word, err = syntax.Quote(word, syntax.LangBash); err != nil {
					return "", i, false
				}
			}
			words = append(words, word)
		}
		return strings.Join(words, " "), i, true
	}
	return "", 0, true
}

func hasShellSyntax(word string) bool {
	return strings.ContainsAny(word, " \t\n;&|<>()$`")
}

// rebindsCommand reports hash -p, which runs a program under another name.
func rebindsCommand(words []string) bool {
	return shellName(words[0]) == "hash" && slices.ContainsFunc(words[1:], func(a string) bool {
		return len(a) > 1 && a[0] == '-' && strings.ContainsRune(a, 'p')
	})
}

// shellCall is a simple command's words with their quotes removed; open marks a word whose value is only known when it runs.
type shellCall struct {
	words []string
	open  []bool
}

// simpleCommands is each simple command, wherever it sits: a pipeline, a list, a subshell, a substitution, a heredoc or a function body. quoted joins the quoted text holding a $(…) or backticks and each value a variable is set to, extglob reports an extended glob, and assigns are those variables as name=value.
func simpleCommands(src string) (calls []shellCall, quoted string, extglob bool, assigns []string) {
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	if file, err := parser.Parse(strings.NewReader(src), ""); err == nil {
		return callWords(file)
	}
	// Bash runs the lines before a syntax error, and a line the parser refuses is split as typed, every word of it open.
	var texts []string
	for line := range strings.SplitSeq(src, "\n") {
		if file, err := parser.Parse(strings.NewReader(line), ""); err == nil {
			lineCalls, lineQuoted, lineGlob, lineAssigns := callWords(file)
			calls, extglob, assigns = append(calls, lineCalls...), extglob || lineGlob, append(assigns, lineAssigns...)
			if lineQuoted != "" {
				texts = append(texts, lineQuoted)
			}
			continue
		}
		for _, seg := range splitBashSegments(line) {
			if words := strings.Fields(seg); len(words) > 0 {
				open := make([]bool, len(words))
				for i := range open {
					open[i] = true
				}
				calls = append(calls, shellCall{words: words, open: open})
			}
		}
	}
	return calls, strings.Join(texts, "\n"), extglob, assigns
}

func callWords(file *syntax.File) (calls []shellCall, quoted string, extglob bool, assigns []string) {
	var texts []string
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.CallExpr:
			if len(n.Args) > 0 {
				c := shellCall{words: make([]string, len(n.Args)), open: make([]bool, len(n.Args))}
				for i, w := range n.Args {
					c.words[i], c.open[i] = wordText(w), wordOpen(w)
				}
				calls = append(calls, c)
			}
		case *syntax.Assign:
			// A program may run a variable as a command line, as git does GIT_SSH_COMMAND='rm -rf x' git fetch.
			if n.Name != nil && n.Value != nil && !n.Naked {
				value := wordText(n.Value)
				texts, assigns = append(texts, value), append(assigns, n.Name.Value+"="+value)
			}
		case *syntax.SglQuoted:
			var b strings.Builder
			writePart(&b, n, false)
			if text := b.String(); runsCode(text) {
				texts = append(texts, text)
			}
		case *syntax.Lit:
			if text := strings.ReplaceAll(n.Value, `\`, ""); runsCode(text) {
				texts = append(texts, text)
			}
		case *syntax.ExtGlob:
			extglob = true
		}
		return true
	})
	return calls, strings.Join(texts, "\n"), extglob, assigns
}

func runsCode(text string) bool {
	return strings.Contains(text, "$(") || strings.Contains(text, "`")
}

// wordOpen reports a word whose value is only known when the command runs: an expansion, or an unquoted glob or brace list.
func wordOpen(word *syntax.Word) bool {
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if hasShellPattern(p.Value) {
				return true
			}
		case *syntax.SglQuoted:
		case *syntax.DblQuoted:
			for _, inner := range p.Parts {
				if _, lit := inner.(*syntax.Lit); !lit {
					return true
				}
			}
		default:
			return true
		}
	}
	return false
}

// hasShellPattern reports an unquoted glob or brace list, which bash turns into other words.
func hasShellPattern(lit string) bool {
	brace, bracket := -1, false
	for i := 0; i < len(lit); i++ {
		switch lit[i] {
		case '\\':
			i++
		case '*', '?':
			return true
		case '[':
			bracket = true
		case ']':
			if bracket {
				return true
			}
		case '{':
			brace = i
		case '}':
			if inner := lit[brace+1 : i]; brace >= 0 && (strings.Contains(inner, ",") || strings.Contains(inner, "..")) {
				return true
			}
		}
	}
	return false
}

// Unchecked is the reason to ask about a command, run with these environment overrides, whose parts only known when it runs could match a Bash rule, naming those rules; "" when there are none.
func (l ruleList) Unchecked(command string, env map[string]string) string {
	var read *commandReading
	var rules []string
	for _, e := range l.entries {
		if e.names == nil || slices.Contains(rules, e.rule.Raw) {
			continue
		}
		if read == nil {
			r := readCommand(command, env)
			read = &r
		}
		if e.couldMatch(*read) {
			rules = append(rules, e.rule.Raw)
		}
	}
	if len(rules) == 0 {
		return ""
	}
	return "has parts piko can't check against " + strings.Join(rules, ", ") + " before it runs"
}

// couldMatch reports a reading this rule could match once it runs: in a part only known then, in quoted text something may run, or after a program that may run what follows it.
func (e ruleEntry) couldMatch(read commandReading) bool {
	named := func(name string) bool { return e.names.MatchString(name) || e.names.MatchString(path.Base(name)) }
	if slices.ContainsFunc(read.unread, func(name string) bool { return name == "" || named(name) }) {
		return true
	}
	if slices.ContainsFunc(read.asks, e.matches.MatchString) {
		return true
	}
	for _, words := range read.calls {
		if e.matchesPastLeadingOptions(words, named) {
			return true
		}
		for j := 1; j < len(words); j++ {
			if j == 1 && slices.Contains(subcommandTools, shellName(words[0])) {
				continue
			}
			rest := words[j:]
			if named(strings.ToLower(rest[0])) && (e.matches.MatchString(normalizeCommand(strings.Join(rest, " "))) ||
				e.matches.MatchString(normalizeCommand(path.Base(rest[0])+" "+strings.Join(rest[1:], " ")))) {
				return true
			}
		}
	}
	return false
}

// matchesPastLeadingOptions reports a call this rule matches once the options after its name are dropped, as git -C dir push runs git push; an option may take the word after it.
func (e ruleEntry) matchesPastLeadingOptions(words []string, named func(string) bool) bool {
	name := shellName(words[0])
	if !named(name) {
		return false
	}
	for k := 2; k < len(words); k++ {
		if !strings.HasPrefix(words[k-1], "-") && !strings.HasPrefix(words[k-2], "-") {
			return false
		}
		if e.matches.MatchString(normalizeCommand(name + " " + strings.Join(words[k:], " "))) {
			return true
		}
	}
	return false
}

// commandNameRegexp matches the command names a Bash rule can start with: its first word, where * matches any text.
func commandNameRegexp(content string) *regexp.Regexp {
	name, _, _ := strings.Cut(normalizeCommand(content), " ")
	return regexp.MustCompile("^" + wildcardExpr(strings.TrimSuffix(name, ":*")) + "$")
}

// wordText is a word with its quotes removed; an expansion stays as typed, since its value is only known when it runs.
func wordText(word *syntax.Word) string {
	var b strings.Builder
	for _, part := range word.Parts {
		writePart(&b, part, false)
	}
	return b.String()
}

func writePart(b *strings.Builder, part syntax.WordPart, quoted bool) {
	switch p := part.(type) {
	case *syntax.Lit:
		b.WriteString(unescapeLit(p.Value, quoted))
	case *syntax.SglQuoted:
		value := p.Value
		if p.Dollar {
			// $'\x72m' is rm once its escapes are read.
			if s, err := expand.Literal(nil, &syntax.Word{Parts: []syntax.WordPart{p}}); err == nil {
				value = s
			}
		}
		b.WriteString(value)
	case *syntax.DblQuoted:
		for _, inner := range p.Parts {
			writePart(b, inner, true)
		}
	default:
		_ = syntax.NewPrinter().Print(b, p)
	}
}

// unescapeLit removes the backslashes bash would: before any character outside quotes, and before $ ` " \ inside double quotes.
func unescapeLit(s string, quoted bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (!quoted || strings.IndexByte("$`\"\\\n", s[i+1]) >= 0) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// toolNames are piko's built-in tools, as rules name them.
var toolNames = []string{
	"ArchiveSession", "AskUserQuestion", "Bash", "BashOutput", "CronCreate", "CronDelete", "CronList", "EditFile",
	"ExitPlanMode", "GlobSearch", "GrepSearch", "KillShell", "Monitor", "NotebookEdit", "NotebookRead",
	"NotebookRun", "ReadFile", "ReadVideo", "ScheduleWakeup", "SendMessage", "Skill", "Task", "TaskStop", "TodoWrite",
	"WebFetch", "WriteFile", "create_goal", "get_goal", "update_goal",
}

// claudeCodeNames are Claude Code's names for piko's tools, which a rule copied from its settings carries.
var claudeCodeNames = map[string]string{
	"Read": "ReadFile", "Write": "WriteFile", "Edit": "EditFile", "MultiEdit": "EditFile",
	"Glob": "GlobSearch", "Grep": "GrepSearch", "LS": "GlobSearch", "Agent": "Task",
}

// Unenforceable says why an ask or deny rule can match no call, or "" when it can. MCP tools connect later, so a name with _ or * passes.
func Unenforceable(raw string) string {
	e, err := ParseEntry(raw)
	if err != nil {
		return ""
	}
	if !slices.Contains(toolNames, e.tool) && !strings.ContainsAny(e.tool, "_*") {
		if hint := toolHint(e.tool); hint != "" {
			return "matches no piko tool; did you mean " + hint + "?"
		}
		return "matches no piko tool"
	}
	if content := strings.TrimSpace(e.pattern); e.whole || content == "*" || contentRegexp(e.tool, content) != nil || slices.Contains(readingTools, e.tool) || slices.Contains(writingTools, e.tool) {
		return ""
	}
	switch {
	case strings.HasPrefix(e.tool, MCPToolPrefix):
		return "matches no call: piko can't read an MCP tool's input"
	case e.tool == "WebFetch":
		return "matches no call: a WebFetch rule names a host, as in WebFetch(domain:example.com)"
	}
	return "matches no call: piko can't read " + e.tool + "'s input"
}

func toolHint(name string) string {
	if hint, ok := claudeCodeNames[name]; ok {
		return hint
	}
	for _, tool := range toolNames {
		if strings.EqualFold(tool, name) {
			return tool
		}
	}
	return ""
}

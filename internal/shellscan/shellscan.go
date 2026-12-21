// Package shellscan reads a shell command's words as bash would expand them: the paths they name, the directories the command moves to and where its git calls look for a repository.
package shellscan

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/permissions"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

const (
	// maxPathFields caps the paths, and the word expansions, read from one command.
	maxPathFields = 4096
	// MaxGlobEntries caps the directory entries globbing reads, so a glob over a network filesystem stays cheap.
	MaxGlobEntries = 4096
	// MaxWordBraces caps a word's unquoted braces; splitting them costs memory quadratic in their number.
	MaxWordBraces = 256
	// maxShellSources caps the commands read from one, counting each eval or sh -c argument it runs.
	maxShellSources = 16
	// maxVarBytes caps a value the guard tracks: the guard expands in the daemon's own memory, and x=$x$x doubles x each time.
	maxVarBytes = 4096
	// MaxWordParams caps a word's parameter expansions, each of which adds up to a tracked value.
	MaxWordParams = 64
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

// Resolve is candidate resolved against workdir, read from the filesystem once per reading; one outside workdir resolves all the same.
func (r Reading) Resolve(workdir, candidate string) string {
	key := [2]string{workdir, candidate}
	if resolved, ok := r.resolved[key]; ok {
		return resolved
	}
	resolved, _ := fspath.ResolveSandboxed(workdir, candidate)
	if r.resolved != nil {
		r.resolved[key] = resolved
	}
	return resolved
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

// Reading is what the guard reads from a command.
type Reading struct {
	Named, Globs []string
	// Programs index the entries of Named that a call only runs.
	Programs []int
	// Scripts index the entries of Named that an interpreter runs as its script.
	Scripts []int
	// InlineCode index the entries of Named read as text from an interpreter's code.
	InlineCode []int
	// Dirs are where a relative path may resolve: the workdir first, then each directory the command changes to.
	Dirs []string
	// GitDirs are where a git call is pointed with -C, --git-dir, --work-tree, GIT_DIR, GIT_WORK_TREE, GIT_COMMON_DIR or GIT_INDEX_FILE, whose entry is the index file, set by the command or inherited and not cleared for the call. A relative one is read as git reads it: GIT_DIR and GIT_WORK_TREE after every -C, and GIT_COMMON_DIR and GIT_INDEX_FILE there or from the working tree's root.
	GitDirs []string
	// GitCalls are the git calls, by where each looks for its repository.
	GitCalls []GitCall
	// UnknownDir is set when the command moves to a directory the guard can't read.
	UnknownDir bool
	// Opaque says why the guard can't tell from the text what the command runs, or where it points git.
	Opaque string
	// DotGlob is set once the command lets a wildcard match a leading dot.
	DotGlob bool
	// UnboundVars is set when the command reads a variable neither it nor its environment sets, as a for loop's, read's or printf -v's, which holds a value only known when it runs.
	UnboundVars bool
	Complete    bool
	// resolved holds the paths resolved so far, by workdir and path; the copies Without makes share it, so a guard resolves each path once.
	resolved map[[2]string]string
}

// Without leaves out the entries of Named at these indexes, for a guard on what the command changes; a deny rule covers running a file too, so it reads them all.
func (r Reading) Without(indexes ...[]int) Reading {
	drop := map[int]bool{}
	for _, at := range slices.Concat(indexes...) {
		drop[at] = true
	}
	var kept []string
	for i, path := range r.Named {
		if !drop[i] {
			kept = append(kept, path)
		}
	}
	r.Named = kept
	return r
}

// Under is path as each directory the command may run from reads it.
func (r Reading) Under(path string) []string {
	if filepath.IsAbs(path) || len(r.Dirs) < 2 {
		return []string{path}
	}
	out := []string{path}
	for _, dir := range r.Dirs[1:] {
		out = append(out, filepath.Join(dir, path))
	}
	return out
}

// Read expands command's words as bash would, run with these environment overrides: the paths they name, the globs among them, where the command moves, and whether every word was read.
func Read(command, workdir string, overrides map[string]string) Reading {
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
	vars := &shellEnv{Environ: expand.ListEnviron(pairs...), set: map[string]expand.Variable{}}
	budget := MaxGlobEntries
	// exhausted is set once a glob may have matched less than bash would, past the budget.
	exhausted := false
	cfg := &expand.Config{
		Env: vars,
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
	read := Reading{Dirs: []string{workdir}, Complete: true, resolved: map[[2]string]string{}}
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
				read.Complete = false
				return nil, false
			}
			f, err := fields(cfg, alt)
			if spent > maxExpandedBytes {
				read.Complete = false
				return nil, false
			}
			if err != nil {
				read.Complete = false
				continue
			}
			out = append(out, f...)
		}
		return out, true
	}
	setString := func(name, v string) {
		_ = vars.Set(name, expand.Variable{Set: true, Kind: expand.String, Str: v})
	}
	opaque := func(why string) {
		if read.Opaque == "" {
			read.Opaque = why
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
				found = n.Param == nil || n.Excl || !vars.Get(n.Param.Value).IsSet()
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
	sources := []shellSource{{text: command}}
	for _, name := range []string{"BASH_ENV", "ENV"} {
		// Bash reads the file these name, expanded as a word.
		if v := overrides[name]; v != "" {
			sources = append(sources, shellSource{text: ": " + v})
		}
	}
	// cleared are the inherited variables an unset that runs before what is read next has removed, "*" for all.
	cleared := map[string]bool{}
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
		if slices.Contains(read.Dirs, pwd) {
			return
		}
		if len(read.Dirs) == maxShellDirs {
			// A directory left unread is one a later git call could run in unchecked.
			read.Complete, read.UnknownDir = false, true
			return
		}
		read.Dirs = append(read.Dirs, pwd)
	}
	// roots keeps what gitrepo.Root found for each start and common directory, since one command can hold many git calls.
	roots := map[[2]string]string{}
	root := func(start, common string) string {
		key := [2]string{start, common}
		found, ok := roots[key]
		if !ok {
			found = gitrepo.Root(start, common)
			roots[key] = found
		}
		return found
	}
	// readGit reads where a git call with these arguments points git, with the variables its prefix or a wrapper such as env set for it and those env clears for it, "*" for all; unknown is set when the wrapper moves it or fills its arguments in as it runs.
	readGit := func(args, assigned, clears []string, unknown bool) {
		first := len(read.GitDirs)
		read.GitDirs = append(read.GitDirs, permissions.GitDirectories(args, pwd)...)
		call := gitCallFrom(args, pwd)
		call.Unknown = unknown
		// set is what the command gives name for this call: the Bash tool's env, an assignment, its prefix or a wrapper, the last winning.
		set := func(name string) string {
			v := overrides[name]
			if s, ok := vars.set[name]; ok {
				v = s.String()
			}
			for _, a := range assigned {
				if value, ok := strings.CutPrefix(a, name+"="); ok {
					v = value
				}
			}
			return v
		}
		// git reads a relative one where it runs, after any -C. An inherited one is the user's own setup, which only GitDirs reads, below.
		for _, name := range []string{"GIT_DIR", "GIT_TEMPLATE_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"} {
			switch v := set(name); {
			case v == "":
			case name == "GIT_TEMPLATE_DIR":
				call.Config = append(call.Config, "init.templatedir="+v)
			case name == "GIT_INDEX_FILE":
				call.IndexFile = v
			case name == "GIT_WORK_TREE":
				// --work-tree overrides it.
				if call.WorkTree == "" {
					call.WorkTree = fspath.Abs(call.Cwd, v)
				}
			case call.GitDir == "":
				// --git-dir overrides it.
				call.GitDir = fspath.Abs(call.Cwd, v)
			}
		}
		// GitDirs reads each of these where git does, what the shell inherits standing in for one the command doesn't set, unless env or an unset clears it first.
		inherited := func(name string) string {
			if cleared["*"] || cleared[name] || slices.Contains(clears, "*") || slices.Contains(clears, name) {
				return ""
			}
			return vars.Environ.Get(name).String()
		}
		gitDir, workTree := call.GitDir, call.WorkTree
		if v := inherited("GIT_DIR"); gitDir == "" && v != "" {
			gitDir = fspath.Abs(call.Cwd, v)
		}
		if v := inherited("GIT_WORK_TREE"); workTree == "" && v != "" {
			workTree = fspath.Abs(call.Cwd, v)
		}
		common := set("GIT_COMMON_DIR")
		seenCommon, index := cmp.Or(common, inherited("GIT_COMMON_DIR")), cmp.Or(call.IndexFile, inherited("GIT_INDEX_FILE"))
		addGitDir := func(dir string) {
			if dir != "" && !slices.Contains(read.GitDirs[first:], dir) {
				read.GitDirs = append(read.GitDirs, dir)
			}
		}
		addGitDir(gitDir)
		addGitDir(workTree)
		if seenCommon != "" || index != "" {
			for _, root := range workTreeRoots(call.Cwd, gitDir, workTree, seenCommon, root) {
				if seenCommon != "" {
					dir := fspath.Abs(root, seenCommon)
					if common != "" && !slices.Contains(call.CommonDirs, dir) {
						call.CommonDirs = append(call.CommonDirs, dir)
					}
					addGitDir(dir)
				}
				if index != "" {
					addGitDir(fspath.Abs(root, index))
				}
			}
		}
		read.GitCalls = append(read.GitCalls, call)
	}
	// readCall reads a call with the assignments its prefix makes; head is set when it runs whenever the command gets this far, as a top-level command at the head of its && or || list does.
	readCall := func(args, prefix []string, head bool) {
		if at := wrappedGit(args); at > 0 {
			readGit(args[at+1:], append(slices.Clone(prefix), args[1:at]...), envClears(args[:at]), slices.ContainsFunc(args[:at], movesOrFills))
		}
		switch name := filepath.Base(args[0]); name {
		case "unset":
			if head && !slices.ContainsFunc(args[1:], func(a string) bool { return strings.HasPrefix(a, "-") && strings.Contains(a, "f") }) {
				for _, a := range args[1:] {
					if !strings.HasPrefix(a, "-") {
						cleared[a] = true
					}
				}
			}
		case "cd", "pushd":
			dir, known := cdTarget(name, args[1:], home)
			if !known {
				read.Complete, read.UnknownDir = false, true
				return
			}
			if name == "pushd" {
				pushed = append(pushed, pwd)
			}
			moveTo(cdPathTarget(dir, pwd, vars.Get("CDPATH").String()))
		case "popd":
			if n := len(pushed); n > 0 {
				moveTo(pushed[n-1])
				pushed = pushed[:n-1]
			}
		case "git":
			readGit(args[1:], prefix, nil, false)
		case "shopt":
			if slices.Contains(args, "dotglob") {
				read.DotGlob, cfg.DotGlob = true, true
			}
			cfg.GlobStar = cfg.GlobStar || slices.Contains(args, "globstar")
			cfg.NoCaseGlob = cfg.NoCaseGlob || slices.Contains(args, "nocaseglob")
		}
		// zsh's ** matches at any depth unasked.
		if slices.ContainsFunc(args, func(a string) bool { return strings.EqualFold(filepath.Base(a), "zsh") }) {
			cfg.GlobStar = true
		}
		// A script runs with the variables its call's prefix and a wrapper such as env give it, without those cleared so far or env clears for it. Only the words before the shell are the wrapper's.
		script := shellSource{env: prefix, clears: slices.Sorted(maps.Keys(cleared))}
		if gitWrappers[filepath.Base(args[0])] {
			own := args
			if at := slices.IndexFunc(args[1:], permissions.IsShell); at >= 0 {
				own = args[:at+1]
			}
			script.env = slices.Concat(prefix, slices.DeleteFunc(slices.Clone(own[1:]), func(a string) bool { return !assignmentWord.MatchString(a) }))
			script.clears = append(script.clears, envClears(own)...)
		}
		for _, text := range append(permissions.ShellScripts(args), permissions.HeldScripts(args)...) {
			script.text = text
			// A line with nothing left to unquote reads back as itself.
			if !slices.ContainsFunc(sources, script.same) {
				sources = append(sources, script)
			}
		}
		for _, code := range interpreterCode(args) {
			for _, token := range splitShellOperators(code) {
				read.InlineCode = append(read.InlineCode, len(read.Named))
				read.Named = append(read.Named, token)
			}
		}
		if len(read.Named) > maxPathFields {
			read.Named, read.Complete = read.Named[:maxPathFields], false
		}
	}
	expansions := 0
	programs, scripts := map[*syntax.Word]bool{}, map[*syntax.Word]bool{}
	for i := 0; i < len(sources); i++ {
		if i == maxShellSources {
			read.Complete = false
			return read
		}
		// A script's variables and clears hold only while it is read, as in the shell that runs it.
		savedVars, savedCleared := vars.set, cleared
		if i > 0 {
			vars.set, cleared = maps.Clone(vars.set), map[string]bool{}
			for _, name := range sources[i].clears {
				cleared[name] = true
			}
		}
		for _, kv := range sources[i].env {
			name, v, _ := strings.Cut(kv, "=")
			setString(name, v)
		}
		parsed := commandWords(sources[i].text)
		read.Named = append(read.Named, parsed.unparsed...)
		read.Complete = read.Complete && parsed.complete
		if len(parsed.unparsed) > 0 {
			opaque("part of it doesn't parse as bash")
		}
		if parsed.opaque != "" {
			opaque(parsed.opaque)
		}
		for _, name := range parsed.unbound {
			read.UnboundVars = read.UnboundVars || !vars.Environ.Get(name).IsSet()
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
						read.UnknownDir = true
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
					for _, a := range w.prefix {
						if a.Name == nil || a.Value == nil {
							continue
						}
						if v, ok := value(a.Value); ok && v != "" {
							prefix = append(prefix, a.Name.Value+"="+v)
						}
					}
					calls := len(read.GitCalls)
					readCall(args, prefix, w.head)
					if slices.ContainsFunc(w.call[1:], computedWord) {
						for i := calls; i < len(read.GitCalls); i++ {
							read.GitCalls[i].Computed = true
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
					list = append(slices.Clone(vars.Get(w.array.Name.Value).List), list...)
				}
				_ = vars.Set(w.array.Name.Value, expand.Variable{Set: true, Kind: expand.Indexed, List: list})
				continue
			}
			if unboundedWord(w.word) {
				read.Named = append(read.Named, splitShellOperators(printWord(w.word))...)
				read.Complete = false
				continue
			}
			for alt, err := range wordAlternatives(cfg, w.word) {
				if expansions++; err != nil || expansions > maxPathFields {
					read.Complete = false
					return read
				}
				out, err := fields(cfg, alt)
				if errors.Is(err, errValueTooLong) {
					read.Complete = false
					return read
				}
				if err != nil {
					// A word the guard can't expand is read as typed, and may name more.
					read.Named = append(read.Named, splitShellOperators(printWord(alt))...)
					read.Complete = false
					continue
				}
				if programs[w.word] && len(out) == 1 {
					read.Programs = append(read.Programs, len(read.Named))
				}
				if scripts[w.word] && len(out) == 1 {
					read.Scripts = append(read.Scripts, len(read.Named))
				}
				if read.Named = append(read.Named, out...); len(read.Named) > maxPathFields {
					read.Complete = false
					return read
				}
				if p, err := expand.Pattern(cfg, alt); err == nil && pattern.HasMeta(p, 0) {
					read.Globs = append(read.Globs, p)
				}
			}
			if a := w.assign; a != nil {
				if a.Name.Value == "GLOBIGNORE" {
					// Bash turns dotglob on with it.
					read.DotGlob, cfg.DotGlob = true, true
				}
				if a.Index != nil {
					// Which element a[i]= sets is arithmetic the guard doesn't follow.
					read.Complete = false
					continue
				}
				if v, ok := value(w.word); ok {
					if a.Append {
						v = vars.Get(a.Name.Value).String() + v
					}
					setString(a.Name.Value, v)
				}
			}
		}
		if i > 0 {
			vars.set, cleared = savedVars, savedCleared
		}
	}
	read.Complete = read.Complete && !vars.overflow && !exhausted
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
		return !unbounded && params <= MaxWordParams
	})
	return unbounded || params > MaxWordParams
}

// shellWord is a word the guard reads, with the assignment it is the value of; or, read ahead of their words, a simple command or an array assignment.
type shellWord struct {
	word   *syntax.Word
	assign *syntax.Assign
	call   []*syntax.Word
	// prefix are the call's own assignments, as in GIT_DIR=x git log, which are read after it.
	prefix []*syntax.Assign
	array  *syntax.Assign
	// head is set for a call that runs whenever the command gets this far: a top-level command, at the head of its && or || list, run in the foreground outside a pipeline.
	head bool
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

// shellSource is a command line the guard reads: the command itself, or a script a call hands a shell, with the NAME=value words the call gives it and the inherited variables cleared for it, "*" for all.
type shellSource struct {
	text        string
	env, clears []string
}

func (s shellSource) same(o shellSource) bool {
	return s.text == o.text && slices.Equal(s.env, o.env) && slices.Equal(s.clears, o.clears)
}

// assignmentWord is a NAME=value word, as env passes on to what it runs.
var assignmentWord = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// envClears are the variables env, among a wrapper's own words, removes for what it runs: those -u or --unset names, and "*" for all after -i, - or --ignore-environment.
func envClears(words []string) []string {
	var out []string
	for i := 0; i < len(words); i++ {
		if filepath.Base(words[i]) != "env" {
			continue
		}
	options:
		for i++; i < len(words); i++ {
			word := words[i]
			switch {
			case word == "-" || word == "--ignore-environment":
				out = append(out, "*")
			case word == "--unset" && i+1 < len(words):
				i++
				out = append(out, words[i])
			case strings.HasPrefix(word, "--unset="):
				out = append(out, strings.TrimPrefix(word, "--unset="))
			case strings.HasPrefix(word, "--") && word != "--":
			case len(word) > 1 && word[0] == '-' && word != "--":
				for j := 1; j < len(word); j++ {
					switch word[j] {
					case 'i':
						out = append(out, "*")
						continue
					case 'u', 'C', 'S', 'P', 'L', 'U', 'a':
					default:
						continue
					}
					// The option's value is the rest of the word, or the next one.
					value := word[j+1:]
					if value == "" && i+1 < len(words) {
						i++
						value = words[i]
					}
					if word[j] == 'u' {
						out = append(out, value)
					}
					break
				}
			case assignmentWord.MatchString(word):
			default:
				break options
			}
		}
		i--
	}
	return out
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
	// heads are the calls that run whenever the command gets this far.
	heads := map[*syntax.CallExpr]bool{}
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
				parsed.words = append(parsed.words, shellWord{call: n.Args, prefix: n.Assigns, head: heads[n]})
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
		for _, stmt := range file.Stmts {
			if stmt.Background || stmt.Coprocess {
				continue
			}
			cmd := stmt.Cmd
			for {
				b, ok := cmd.(*syntax.BinaryCmd)
				if !ok || b.Op != syntax.AndStmt && b.Op != syntax.OrStmt || b.X.Background || b.X.Negated {
					break
				}
				cmd = b.X.Cmd
			}
			if call, ok := cmd.(*syntax.CallExpr); ok {
				heads[call] = true
			}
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
	if braces > MaxWordBraces {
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

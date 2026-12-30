// Package shellscan reads a shell command's words as bash would expand them: the paths they name, the directories the command moves to and where its git calls look for a repository. Join is the reverse and quotes words into a command.
package shellscan

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"iter"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	// maxSourceContexts caps the contexts one script is read in, beyond the reading every script gets.
	maxSourceContexts = 4
	// maxScriptEnvBytes caps what the NAME=value words a command's calls hand their scripts expand to, apart from maxExpandedBytes.
	maxScriptEnvBytes = 1 << 20
	// maxContextBytes caps what the readings of scripts in their calls' contexts expand to, all together, apart from maxExpandedBytes.
	maxContextBytes = 4 << 20
	// maxGitPathBytes caps a path a git call is pointed at: PATH_MAX on Linux, and more than macOS takes, so git can't use a longer one either.
	maxGitPathBytes = 4096
	// maxWalkedParts caps the parts of the paths git is pointed at that one command's reading follows through links, a lookup each.
	maxWalkedParts = 1 << 16
	// maxCommandConfigBytes caps the config files one command's git calls read for their working trees, all together, each counted once.
	maxCommandConfigBytes = 128 << 20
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
	// GitDirs are where a git call is pointed with -C, --git-dir, --work-tree, GIT_DIR, GIT_WORK_TREE, GIT_COMMON_DIR or GIT_INDEX_FILE, whose entry is the index file, set by the command or inherited. A relative one is read as git reads it: GIT_DIR and GIT_WORK_TREE after every -C, and GIT_COMMON_DIR and GIT_INDEX_FILE there or from the working tree's root; each from where git starts as written and through links, and GIT_DIR and GIT_WORK_TREE from where the command runs too.
	GitDirs []string
	// GitCalls are the git calls, by where each looks for its repository.
	GitCalls []GitCall
	// UnknownDir is set when the command moves to a directory the guard can't read.
	UnknownDir bool
	// Opaque says why the guard can't tell from the text what the command runs, or where it points git.
	Opaque string
	// UnreadConfig is set when Opaque says a repository's config holds more than piko reads, which the command's text can't change.
	UnreadConfig bool
	// DotGlob is set once the command lets a wildcard match a leading dot.
	DotGlob bool
	// UnboundVars is set when the command reads a variable neither it nor its environment sets, as a for loop's, read's or printf -v's, which holds a value only known when it runs.
	UnboundVars bool
	Complete    bool
	// returned is set once a subshell that moved has ended, which takes the command back to where it was.
	returned bool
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
	out := []string{path}
	if runtime.GOOS == "windows" && len(r.Dirs) > 0 {
		// bash climbs above a drive where a native program it hands the path to stops at its root, so both count.
		if climbed := fspath.Join(r.Dirs[0], path); climbed != fspath.Abs(r.Dirs[0], path) {
			out = append(out, climbed)
		}
	}
	if filepath.IsAbs(fspath.Native(path)) || len(r.Dirs) < 2 {
		return out
	}
	for _, dir := range r.Dirs[1:] {
		out = append(out, fspath.Join(dir, path))
		if stopped := fspath.Abs(dir, path); stopped != out[len(out)-1] {
			out = append(out, stopped)
		}
	}
	return out
}

// Read expands command's words as bash would, run with these environment overrides: the paths they name, the globs among them, where the command moves, and whether every word was read.
func Read(command, workdir string, overrides map[string]string) Reading {
	read := readCommand(command, workdir, overrides, true)
	if !read.returned {
		return read
	}
	// A script's paths are read only where its last call runs it, and a cap can leave its other calls unread. So what the command does where each subshell moves it for good counts too.
	stays, n := readCommand(command, workdir, overrides, false), len(read.Named)
	read.Named, read.Globs = append(read.Named, stays.Named...), append(read.Globs, stays.Globs...)
	for to, from := range map[*[]int][]int{&read.Programs: stays.Programs, &read.Scripts: stays.Scripts, &read.InlineCode: stays.InlineCode} {
		// A cap may have cut Named short of what an index marks, which would then mark one of stays'.
		*to = slices.DeleteFunc(*to, func(at int) bool { return at >= n })
		for _, at := range from {
			*to = append(*to, n+at)
		}
	}
	for _, dir := range stays.Dirs {
		if !slices.Contains(read.Dirs, dir) {
			read.Dirs = append(read.Dirs, dir)
		}
	}
	read.GitDirs, read.GitCalls = append(read.GitDirs, stays.GitDirs...), append(read.GitCalls, stays.GitCalls...)
	if read.Opaque == "" {
		read.Opaque, read.UnreadConfig = stays.Opaque, stays.UnreadConfig
	}
	read.UnknownDir, read.DotGlob, read.UnboundVars = read.UnknownDir || stays.UnknownDir, read.DotGlob || stays.DotGlob, read.UnboundVars || stays.UnboundVars
	read.Complete = read.Complete && stays.Complete
	return read
}

// readCommand is Read, with a subshell's end taking the command back to where it was only when returns is set.
func readCommand(command, workdir string, overrides map[string]string, returns bool) (read Reading) {
	home, _ := os.UserHomeDir()
	pairs := os.Environ()
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		pairs = append(pairs, name+"="+overrides[name])
	}
	// mvdan reads ~+ and ~- as the homes of users named + and -.
	pairs = append(pairs, "PWD="+fspath.BashPath(workdir), "HOME="+fspath.BashPath(home), "HOME +="+fspath.BashPath(workdir))
	if old := env.OldPWD(); old != "" {
		pairs = append(pairs, "HOME -="+fspath.BashPath(old))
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
			if runtime.GOOS == "windows" {
				dir = fspath.Join("/", dir)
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
	read = Reading{Dirs: []string{workdir}, Complete: true, resolved: map[[2]string]string{}}
	// spent counts what words expand to against spentLimit: maxExpandedBytes for the command's own reading, maxContextBytes while a script is read in a context.
	spent, spentLimit := 0, maxExpandedBytes
	// fields expands words, counting what they expand to against spentLimit.
	fields := func(cfg *expand.Config, words ...*syntax.Word) ([]string, error) {
		if spent > spentLimit || slices.ContainsFunc(words, unboundedWord) {
			return nil, errValueTooLong
		}
		out, err := expand.Fields(cfg, words...)
		for _, f := range out {
			spent += len(f)
		}
		if spent > spentLimit {
			return nil, errValueTooLong
		}
		return out, err
	}
	// value is an assignment's value, whose word already met maxPathFields as it was read, since bash expands no braces in it.
	value := func(words ...*syntax.Word) (string, bool) {
		out, err := fields(&whole, words...)
		return strings.Join(out, " "), err == nil
	}
	// peek is what a word expands to without the assignments its expansion makes, as $((n+=1)) or ${x:=v} do, or its cost, counted apart: false when it makes one, has more brace alternatives than wordAlternatives gives, or is past maxScriptEnvBytes of them.
	peekSpent := 0
	peek := func(word *syntax.Word) ([]string, bool) {
		if unboundedWord(word) {
			return nil, false
		}
		readOnly := whole
		readOnly.Env = struct{ expand.Environ }{vars}
		var out []string
		for alt, err := range wordAlternatives(&readOnly, word) {
			if err != nil || peekSpent > maxScriptEnvBytes {
				return out, false
			}
			fields, err := expand.Fields(&readOnly, alt)
			if err != nil {
				return out, false
			}
			for _, f := range fields {
				peekSpent += len(f)
			}
			out = append(out, fields...)
		}
		return out, true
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
			if spent > spentLimit {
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
	// gitVars says how the command sets a variable git reads to find its repository in a way piko can't read, which matters once it runs git.
	gitVars := ""
	// provisional is set while a script is read without what its calls give it, whose variables read as unset: its readings in their contexts say how it sets git's.
	provisional := false
	setsGitVar := func(why string) {
		if !provisional {
			gitVars = cmp.Or(gitVars, why)
		}
	}
	// named reports a command that names one of gitLocationVars, and one that says GIT, in its text or in a value its environment is given.
	named := sync.OnceValues(func() (one, git bool) {
		for _, text := range append(slices.Collect(maps.Values(overrides)), command) {
			one = one || namesLocationVar(text)
			git = git || strings.Contains(joined.Replace(text), "GIT")
		}
		return one, git
	})
	// cut is set once one of the command's own caps stops its reading short, which could leave a git call in its words unread.
	cut := false
	// scopedDirs are the directories a scoped reading moves to, added to Dirs once the sources and extra are read, ahead of any later adds, or once the reading ends, however it ends.
	var scopedDirs []string
	addScopedDirs := func() {
		for _, dir := range scopedDirs {
			if slices.Contains(read.Dirs, dir) {
				continue
			}
			if len(read.Dirs) == maxShellDirs {
				read.Complete, read.UnknownDir = false, true
				break
			}
			read.Dirs = append(read.Dirs, dir)
		}
		scopedDirs = nil
	}
	// apartOpaque and apartUnread are Opaque and UnreadConfig as the readings apart runs set them.
	apartOpaque, apartUnread := "", false
	defer func() {
		addScopedDirs()
		if cut && (MentionsGit(command) || len(read.GitCalls) > 0) {
			opaque("it is longer than piko reads")
		}
		if read.Opaque == "" {
			read.Opaque, read.UnreadConfig = apartOpaque, apartUnread
		}
		if gitVars != "" && len(read.GitCalls) > 0 {
			opaque(gitVars)
		}
	}()
	// dropped takes a script, or a context to read one in, that a cap leaves unread. Only one whose own text may run git elsewhere makes the command opaque, for why.
	elsewhere := map[string]bool{}
	dropped := func(text, why string) {
		may, ok := elsewhere[text]
		if !ok {
			may = mayRunGitElsewhere(text)
			elsewhere[text] = may
			if !may {
				gitVars = cmp.Or(gitVars, maySetGitVar(text, named))
			}
		}
		if may {
			opaque(why)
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
				found = found || n.Param == nil || n.Excl || !vars.Get(n.Param.Value).IsSet()
			}
			return !found
		})
		return found
	}
	// late says how late the variables are that the command gives a value only known as it runs, or only values that didn't last.
	late := map[string]lateness{}
	// setLate takes a value an assignment gives a variable, and whether it is only known as the command runs.
	setLate := func(name string, is bool) {
		if delete(late, name); is {
			late[name] = lateOutput
		}
	}
	// gives takes what setLate does for an assignment that may pass. A value piko knows that passes hides one it doesn't, and only the run tells which of them the variable has.
	gives := func(name string, is, passes bool) {
		if is || !passes {
			setLate(name, is)
		} else if late[name] == lateOutput {
			late[name] = lateUnseen
		}
	}
	// pass takes a value a call's prefix or a subshell gives a variable, which piko still reads once the shell has back what the variable held. If the command, or the environment it is given, set that to another value, only the run tells which it has. One only the shell inherits is the user's own setup.
	pass := func(name, v string) {
		was, set := overrides[name]
		if held, ok := vars.set[name]; ok {
			was, set = held.String(), true
		}
		if _, ok := late[name]; ok || set && was == v {
			return
		}
		if late[name] = latePassed; set {
			late[name] = lateUnseen
		}
		if definesAlias(name, was) {
			setsGitVar(otherValue(name))
		}
	}
	// callLate says whether a value the call being read gives a variable is only known as it runs: one in its prefix by the variable's name, and one in a NAME=value word that may reach what it runs by that word, as it can give one variable several.
	var callLate map[string]bool
	// unread reports a word any part of which is only known when the command runs: a substitution, or a variable that is late, that nothing sets or that is $_, which bash sets itself, but for one of git's given a default the text spells out, which piko reads as bash does.
	unread := func(word *syntax.Word) bool {
		found := false
		syntax.Walk(word, func(node syntax.Node) bool {
			switch n := node.(type) {
			case *syntax.CmdSubst, *syntax.ProcSubst:
				found = true
			case *syntax.ParamExp:
				found = found || n.Param == nil || n.Excl || late[n.Param.Value] >= lateOutput || n.Param.Value == "_" || !vars.Get(n.Param.Value).IsSet() && !spelledDefault(n)
			}
			return !found
		})
		return found
	}
	// unseen reports a word that takes the value of a lateUnseen variable.
	unseen := func(word *syntax.Word) bool {
		found := false
		syntax.Walk(word, func(node syntax.Node) bool {
			n, ok := node.(*syntax.ParamExp)
			found = found || ok && n.Param != nil && late[n.Param.Value] == lateUnseen
			return !found
		})
		return found
	}
	// gitOptionUnknown reports a word unknown does where git takes the options that point it somewhere: before its subcommand.
	gitOptionUnknown := func(words []*syntax.Word, fields [][]string, unknown func(*syntax.Word) bool) bool {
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
	// sources are the command and the scripts its calls hand a shell, each once by its text, in the order the guard reaches them. Each script is read with the variables and directory as they stand once what comes before it is read, and again in each context its calls gave it.
	sources := []shellSource{{text: command}}
	for _, name := range []string{"BASH_ENV", "ENV"} {
		// Bash reads the file these name, expanded as a word.
		if v := overrides[name]; v != "" {
			sources = append(sources, shellSource{text: ": " + v})
		}
	}
	// extra are scripts given a context only after the guard read them, or found only reading another in a context; each is read in its contexts once the sources are.
	var extra []shellSource
	// later are the scripts permissions.EnvSplit gives, the contexts eachValue adds to a script's, and those that say what moves a script or which of its variables are only known as it runs. They join extra once every source and extra script is read, so they change nothing those are read with, and take nothing from their caps and budgets.
	var later []shellSource
	// current is the source being read, and next the first extra script still to read.
	current, next := 0, 0
	// scoped is set while a script is read in a context its call gave it. That reading adds to where git is pointed and the directories the command moves to, and leaves the paths the command names, its budgets, and the variables and directory the rest of it is read with as they were.
	scoped := false
	// moved says what runs the script being read in a context elsewhere, or fills it in, as it runs.
	moved := ""
	// runTime holds each variable git reads config from whose last assignment gave it a value with an expansion, which is only known as the command runs, with the text that value starts with, up to its first expansion. callRunTime are those the call being read gives such a value, in its prefix or as a wrapper's NAME=value word.
	runTime, callRunTime := map[string]string{}, map[string]string{}
	// moveTo follows a cd or pushd, so $PWD, ~+ and globs read the new directory and relative paths are read under it too.
	moveTo := func(dir string) {
		dir = dirFrom(pwd, dir)
		setString("HOME -", fspath.BashPath(pwd))
		setString("OLDPWD", fspath.BashPath(pwd))
		pwd = dir
		setString("PWD", fspath.BashPath(pwd))
		setString("HOME +", fspath.BashPath(pwd))
		if slices.Contains(read.Dirs, pwd) || slices.Contains(scopedDirs, pwd) {
			return
		}
		if scoped {
			scopedDirs = append(scopedDirs, pwd)
			return
		}
		if len(read.Dirs) == maxShellDirs {
			// A directory left unread is one a later git call could run in unchecked.
			read.Complete, read.UnknownDir = false, true
			return
		}
		read.Dirs = append(read.Dirs, pwd)
	}
	// queue hands over a script a call gives a shell, in the context the call gives it.
	queue := func(text string, ctx sourceContext) {
		if !scoped && !slices.ContainsFunc(sources, func(s shellSource) bool { return s.text == text }) {
			sources = append(sources, shellSource{text: text})
		}
		// A context goes with a source still to be read; one for a script read already, or found only in a context, gets a reading of its own.
		if at := slices.IndexFunc(sources, func(s shellSource) bool { return s.text == text }); at > current {
			if !sources[at].add(ctx) {
				dropped(text, contextsReason)
			}
			return
		}
		at := slices.IndexFunc(extra[next:], func(s shellSource) bool { return s.text == text })
		if at < 0 {
			if len(extra) == maxShellSources {
				dropped(text, scriptsReason)
				return
			}
			extra = append(extra, shellSource{text: text})
			at = len(extra) - 1 - next
		}
		if !extra[next+at].add(ctx) {
			dropped(text, contextsReason)
		}
	}
	// found keeps what gitrepo.Discover found for each start and common directory, since one command can hold many git calls.
	found := map[[2]string][]gitrepo.Found{}
	discover := func(start, common string) []gitrepo.Found {
		key := [2]string{start, common}
		f, ok := found[key]
		if !ok {
			f = gitrepo.Discover(start, common)
			found[key] = f
		}
		return f
	}
	// configured keeps what gitrepo.ConfiguredWorkTrees read for each git and common directory, as found does.
	type workTrees struct {
		dirs   []string
		unread string
	}
	configured := map[[2]string]workTrees{}
	scans := &gitrepo.ConfigScans{Limit: maxCommandConfigBytes}
	configuredWorkTrees := func(gitDir, common string) ([]string, string) {
		key := [2]string{gitDir, common}
		w, ok := configured[key]
		if !ok {
			w.dirs, w.unread = gitrepo.ConfiguredWorkTrees(gitDir, common, scans)
			configured[key] = w
		}
		return w.dirs, w.unread
	}
	// walks keeps what fspath.Walk read for each directory and path, and walked counts the parts of those it read, which cost a lookup each.
	walks := map[[2]string]string{}
	walked := 0
	walk := func(dir, p string) string {
		key := [2]string{dir, p}
		if w, ok := walks[key]; ok {
			return w
		}
		if walked += strings.Count(filepath.ToSlash(p), "/") + 1; walked > maxWalkedParts {
			opaque("the paths it points git at are longer than piko reads")
			return fspath.Abs(dir, p)
		}
		w := fspath.Walk(dir, p)
		walks[key] = w
		return w
	}
	// readGit reads where a git call with these arguments points git, with the variables its prefix or a wrapper such as env set for it; unknown is set when the wrapper moves it or fills its arguments in as it runs.
	readGit := func(args, assigned []string, unknown bool) {
		first := len(read.GitDirs)
		// Where its options point git, and a GIT_DIR or GIT_WORK_TREE, set or inherited, read from where the command runs.
		read.GitDirs = append(read.GitDirs, permissions.GitDirectories(args, pwd)...)
		for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE"} {
			if v := vars.Get(name); v.IsSet() && v.String() != "" {
				read.GitDirs = append(read.GitDirs, fspath.Abs(pwd, v.String()))
			}
		}
		for _, a := range assigned {
			if k, v, ok := strings.Cut(a, "="); ok && v != "" && (k == "GIT_DIR" || k == "GIT_WORK_TREE") {
				read.GitDirs = append(read.GitDirs, fspath.Abs(pwd, v))
			}
		}
		call := gitCallFrom(args, pwd, walk)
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
		// computed reports a variable git reads config from that the command gives this call a value with an expansion, with the text it starts with: in the call's prefix or a wrapper's word, or else in its last assignment.
		computed := func(name string) (start string, ok bool) {
			if start, ok = callRunTime[name]; ok || slices.ContainsFunc(assigned, func(a string) bool { return strings.HasPrefix(a, name+"=") }) {
				return start, ok
			}
			start, ok = runTime[name]
			return start, ok
		}
		// git reads config from GIT_CONFIG_PARAMETERS, and from GIT_CONFIG_KEY_n with GIT_CONFIG_VALUE_n, as from -c. A GIT_CONFIG_PARAMETERS piko can't read all of, or a GIT_CONFIG_PARAMETERS or GIT_CONFIG_KEY_n only known as the command runs, could set anything; a GIT_CONFIG_VALUE_n only known as it runs, or empty, as one the shell inherits reads here, leaves only its own value unknown.
		params, readAll := configParameters(set("GIT_CONFIG_PARAMETERS"))
		for _, p := range params {
			call.Settings = append(call.Settings, Setting{Key: p[0], Value: p[1]})
		}
		if _, ok := computed("GIT_CONFIG_PARAMETERS"); ok || !readAll {
			call.Settings = append(call.Settings, Setting{Unknown: true})
		}
		names := slices.Concat(slices.Collect(maps.Keys(overrides)), slices.Collect(maps.Keys(vars.set)), slices.Collect(maps.Keys(runTime)), slices.Collect(maps.Keys(callRunTime)))
		for _, a := range assigned {
			// A word without = is an option or its value, as in env -u GIT_CONFIG_KEY_0.
			if name, _, ok := strings.Cut(a, "="); ok {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		for _, name := range slices.Compact(names) {
			if late[name] >= lateOutput && slices.Contains(gitLocationVars, name) && !slices.ContainsFunc(assigned, func(a string) bool { return strings.HasPrefix(a, name+"=") }) {
				setsGitVar(otherValue(name))
			}
			n, ok := strings.CutPrefix(name, "GIT_CONFIG_KEY_")
			if !ok {
				continue
			}
			if start, ok := computed(name); ok {
				call.Settings = append(call.Settings, Setting{Key: sectionStart(start), Unknown: true})
				continue
			}
			value := set("GIT_CONFIG_VALUE_" + n)
			_, unknown := computed("GIT_CONFIG_VALUE_" + n)
			call.Settings = append(call.Settings, Setting{Key: set(name), Value: value, Unknown: unknown || strings.TrimSpace(value) == ""})
		}
		call.ShellAlias = shellAlias(call.Sub, call.Settings)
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
					call.WorkTree, call.workTreeValue = fspath.Abs(call.Cwd, v), v
				}
			case call.GitDir == "":
				// --git-dir overrides it.
				call.GitDir, call.gitDirValue = fspath.Abs(call.Cwd, v), v
			}
		}
		addGitDir := func(dir string) {
			if dir != "" && !slices.Contains(read.GitDirs[first:], dir) {
				read.GitDirs = append(read.GitDirs, dir)
			}
		}
		// GitDirs reads each of these where git does, set by the command or inherited from the shell.
		inherited := func(name string) string { return vars.Environ.Get(name).String() }
		gitDirValue, workTreeValue := cmp.Or(call.gitDirValue, inherited("GIT_DIR")), cmp.Or(call.workTreeValue, inherited("GIT_WORK_TREE"))
		common := set("GIT_COMMON_DIR")
		seenCommon, index := cmp.Or(common, inherited("GIT_COMMON_DIR")), cmp.Or(call.IndexFile, inherited("GIT_INDEX_FILE"))
		if call.pastPathMax || slices.ContainsFunc([]string{gitDirValue, workTreeValue, seenCommon, index}, func(v string) bool { return len(v) > maxGitPathBytes }) {
			opaque("a path it points git at is longer than piko reads")
			read.GitCalls = append(read.GitCalls, call)
			return
		}
		// bases are where git starts, as written and as the filesystem reads it through links.
		bases := []string{call.Cwd}
		if call.realCwd != call.Cwd {
			bases = append(bases, call.realCwd)
		}
		if call.Dir != "" {
			addGitDir(call.realCwd)
		}
		// resolved is v as git may read it from where it starts: as written, from the real path, and, when it climbs with .., one part at a time through links.
		resolved := func(v string) []string {
			var out []string
			for _, base := range bases {
				for _, p := range []string{fspath.Abs(base, v), fspath.Abs(fspath.CanonicalizeAncestor(base), v)} {
					if !slices.Contains(out, p) {
						out = append(out, p)
					}
				}
				if !strings.Contains(v, "..") {
					continue
				}
				if p := walk(base, v); !slices.Contains(out, p) {
					out = append(out, p)
				}
			}
			return out
		}
		var gitDirs, workTrees []string
		if gitDirValue != "" {
			gitDirs = resolved(gitDirValue)
		}
		if workTreeValue != "" {
			workTrees = resolved(workTreeValue)
		}
		for _, dir := range slices.Concat(gitDirs, workTrees) {
			addGitDir(dir)
		}
		// commonFrom is the GIT_COMMON_DIR git sees, read from where it starts.
		commonFrom := func(base string) string {
			if seenCommon == "" {
				return ""
			}
			return fspath.Abs(base, seenCommon)
		}
		// Unless given a working tree, git takes it from core.worktree in the repository GIT_DIR names or that it finds, and otherwise takes where it finds one, or where it starts when pointed at one. Each .git folder on the way that a command can make git take counts too.
		roots := slices.Clone(bases)
		if len(workTrees) > 0 {
			roots = append(roots, workTrees...)
		} else {
			for _, base := range bases {
				repos := gitDirs
				if len(gitDirs) == 0 {
					repos = nil
					for _, f := range discover(base, commonFrom(base)) {
						roots = append(roots, f.Root)
						if f.GitDir != "" {
							repos = append(repos, f.GitDir)
						}
					}
				}
				for _, repo := range repos {
					dirs, unread := configuredWorkTrees(repo, commonFrom(base))
					if unread != "" && read.Opaque == "" {
						read.Opaque, read.UnreadConfig = unread, true
					}
					for _, dir := range dirs {
						roots = append(roots, dir)
						addGitDir(dir)
					}
				}
			}
		}
		if seenCommon != "" || index != "" {
			// git reads a relative GIT_COMMON_DIR or GIT_INDEX_FILE where it starts, and from its working tree's root, which it may move to first.
			var seen []string
			for _, root := range roots {
				if slices.Contains(seen, root) {
					continue
				}
				seen = append(seen, root)
				for _, v := range []string{seenCommon, index} {
					if v == "" {
						continue
					}
					dir := fspath.Abs(root, v)
					if v == common && !slices.Contains(call.CommonDirs, dir) {
						call.CommonDirs = append(call.CommonDirs, dir)
					}
					addGitDir(dir)
					if strings.Contains(v, "..") {
						addGitDir(walk(root, v))
					}
				}
			}
		}
		read.GitCalls = append(read.GitCalls, call)
	}
	// envSpent is what the NAME=value words calls hand their scripts expanded to, counted apart from spent.
	envSpent := 0
	// apart runs do, against caps of its own when more is set, for what reads a command further than its sources and the contexts their calls give them: those keep their caps, and why they are opaque, as they were. One can't run inside another.
	apartEnvSpent, apartWalked, apartWalks := 0, 0, map[[2]string]string{}
	apartConfigured, apartScans := map[[2]string]workTrees{}, &gitrepo.ConfigScans{Limit: maxCommandConfigBytes}
	swapCaps := func() {
		envSpent, walked, walks, apartEnvSpent, apartWalked, apartWalks = apartEnvSpent, apartWalked, apartWalks, envSpent, walked, walks
		configured, scans, apartConfigured, apartScans = apartConfigured, apartScans, configured, scans
		read.Opaque, read.UnreadConfig, apartOpaque, apartUnread = apartOpaque, apartUnread, read.Opaque, read.UnreadConfig
	}
	apart := func(more bool, do func()) {
		if more {
			swapCaps()
			defer swapCaps()
		}
		do()
	}
	// queueLater hands over a context of a script, or with plain set a script the calls' words don't give as it stands, to read once the rest are.
	queueLater := func(text string, ctx sourceContext, plain bool) {
		at := slices.IndexFunc(later, func(s shellSource) bool { return s.text == text })
		if at < 0 {
			if len(later) == maxShellSources {
				read.Complete = read.Complete && !plain
				apart(true, func() { dropped(text, scriptsReason) })
				return
			}
			later = append(later, shellSource{text: text, plain: plain})
			at = len(later) - 1
		}
		if !later[at].add(ctx) {
			apart(true, func() { dropped(text, contextsReason) })
		}
	}
	// scriptEnv is what a call's prefix assignments hand the scripts it gives a shell: the variables as they stand once bash expands the assignments, and the NAME=value words. They are expanded on a copy of the variables, so an expansion that assigns, as $((n+=1)) or ${x:=v} does, leaves the rest of the command read as it was.
	scriptEnv := func(assigns []*syntax.Assign) (map[string]expand.Variable, []string) {
		scratch := &shellEnv{Environ: vars.Environ, set: maps.Clone(vars.set)}
		onScratch := whole
		onScratch.Env = scratch
		var env []string
		for _, a := range assigns {
			if a.Name == nil || a.Value == nil || unboundedWord(a.Value) {
				continue
			}
			if envSpent > maxScriptEnvBytes {
				break
			}
			out, err := expand.Fields(&onScratch, a.Value)
			v := strings.Join(out, " ")
			if envSpent += len(v); err == nil && v != "" {
				env = append(env, a.Name.Value+"="+v)
			}
		}
		if envSpent > maxScriptEnvBytes {
			opaque("the variables it hands its scripts are longer than piko reads")
		}
		return scratch.set, env
	}
	// held is the value a variable holds before a call, false for none, or for an empty one git reads as none.
	held := func(name string) (string, bool) {
		if _, ok := runTime[name]; ok {
			// Only known as the command runs, so it differs from any other.
			return "\x00", true
		}
		v := vars.Get(name)
		return v.String(), v.IsSet() && (v.String() != "" || !gitVariable(name))
	}
	readCall := func(args, prefix []string, assigns []*syntax.Assign) {
		// readGitAt reads the git call at args[at], which the wrappers before it run, with the last value they give each variable, apart when more is set, and then, apart, with each of them.
		readGitAt := func(at int, more bool) {
			readAs := func(assigned []string) {
				readGit(args[at+1:], assigned, slices.ContainsFunc(args[:at], movesOrFills))
				call := &read.GitCalls[len(read.GitCalls)-1]
				call.MovedBy = cmp.Or(moved, gitMovedBy(args, at, *call))
			}
			apart(more, func() { readAs(append(slices.Clone(prefix), args[1:at]...)) })
			words := assignmentWords(args[1:at])
			envs, all := eachValue(slices.Concat(prefix, words), prefix, words, sureWords(args, at), "", held)
			if !all {
				apart(true, func() { opaque(valuesReason) })
			}
			for _, env := range envs {
				apart(true, func() { readAs(env) })
			}
		}
		if at := wrappedGit(args); at > 0 {
			readGitAt(at, filepath.Base(args[0]) == "watch")
			// Where the wrappers run their command too, past an option's value named git, as in sudo -u git git -C dir status.
			if next := readWrappers(args).next; next > at && next < len(args) && filepath.Base(args[next]) == "git" {
				readGitAt(next, true)
			}
		}
		switch name := filepath.Base(args[0]); name {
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
			readGit(args[1:], prefix, false)
			read.GitCalls[len(read.GitCalls)-1].MovedBy = moved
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
		split, splitAt, readable := permissions.EnvSplit(args)
		if !readable {
			apart(true, func() {
				opaque("env -S's string holds a backslash or a line break, which env reads otherwise than bash")
			})
		}
		scripts := permissions.ShellScripts(args)
		if texts := append(slices.Clone(scripts), permissions.HeldScripts(args)...); len(texts) > 0 || split != "" {
			// A script runs where its call does, with the variables set as it runs and the NAME=value words its prefix and a wrapper such as env give it.
			var set map[string]expand.Variable
			var env []string
			apart(len(texts) == 0, func() { set, env = scriptEnv(assigns) })
			var w wrappers
			var words, sure, before []string
			plain := env
			if name := filepath.Base(args[0]); gitWrappers[name] {
				w = readWrappers(args)
				var own []string
				// watch hands its words to a shell as text, so its own give that shell nothing.
				if own, words, sure = scriptWords(args); name != "watch" {
					plain = slices.Concat(env, own)
				}
				before = assignmentWords(args[1:max(1, splitAt)])
			}
			// contextOf is the context env, the words a call gives a script, puts it in. A word that isn't in sure may not reach the script, which leaves its variable the value it had, so one only known as the command runs stays so; no reading of its own says that, as it would take the place of one that does.
			contextOf := func(text string, env, sure []string) sourceContext {
				given, unknown, certain := maps.Clone(runTime), maps.Clone(late), valuesOf(sure)
				for _, a := range assigns {
					if a.Name != nil && a.Value != nil {
						unknown[a.Name.Value] = latePassed
						if callLate[a.Name.Value] {
							unknown[a.Name.Value] = lateOutput
						}
					}
				}
				for _, a := range env {
					name, _, _ := strings.Cut(a, "=")
					delete(given, name)
					if is, ok := callLate[a]; ok {
						if certain[name] != nil {
							delete(unknown, name)
						}
						if is {
							unknown[name] = max(unknown[name], lateOutput)
						}
					}
					if unknown[name] < lateOutput {
						// What the call gives lasts as long as the script.
						delete(unknown, name)
					}
				}
				maps.Copy(given, callRunTime)
				return sourceContext{pwd: pwd, vars: set, env: env, moved: cmp.Or(moved, w.scriptMovedBy(text, env)), runTime: given, late: unknown, provisional: provisional}
			}
			// queueEach reads text, which is read with plain already, with whatever else words, those before what runs it, may give it.
			queueEach := func(text string, plain, words, sure []string) {
				envs, all := eachValue(plain, env, words, sure, text, held)
				if !all {
					apart(true, func() { dropped(text, contextsReason) })
				}
				for _, env := range envs {
					ctx := contextOf(text, env, sure)
					// A variable the words leave unset here would read as only known as the command runs, where the reading with plain says what they give it.
					ctx.provisional = ctx.provisional || slices.ContainsFunc(words, func(a string) bool {
						name, _, _ := strings.Cut(a, "=")
						_, holds := held(name)
						return !holds && !slices.ContainsFunc(env, func(b string) bool { return strings.HasPrefix(b, name+"=") })
					})
					queueLater(text, ctx, false)
				}
			}
			for i, text := range texts {
				words, sure := words, sure
				at := lineStart(args, text)
				if i >= len(scripts) && w.next > 0 && at > 0 {
					// The line holds the words from the wrapper that hands it to a shell on, so only those before that one may give it anything else.
					words, sure = assignmentWords(args[1:at]), sureWords(args, at)
				}
				// A line with nothing left to unquote reads back as itself.
				ctx := contextOf(text, plain, sure)
				queue(text, sourceContext{pwd: ctx.pwd, vars: ctx.vars, env: ctx.env, runTime: map[string]string{}, late: maps.Clone(ctx.late), provisional: ctx.provisional})
				// What moves a script, or is only known as it runs, changes no path the script names, so a reading that says so waits in later and takes none of the contexts and budgets the others share.
				if ctx.moved != "" || len(ctx.runTime) > 0 {
					queueLater(text, ctx, false)
				}
				if i < len(scripts) || w.next > 0 && at > 0 {
					queueEach(text, plain, words, sure)
				}
			}
			if split != "" {
				plain := slices.Concat(env, before)
				sure := sureWords(args, max(1, splitAt))
				queueLater(split, contextOf(split, plain, sure), !scoped)
				queueEach(split, plain, before, sure)
			}
		}
		if scoped {
			return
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
	// readSource reads a command's words, false when it stops at a cap; a scoped reading leaves out the paths they name.
	readSource := func(parsed parsedCommand) bool {
		if !scoped {
			read.Named = append(read.Named, parsed.unparsed...)
		}
		read.Complete = read.Complete && parsed.complete
		if len(parsed.unparsed) > 0 {
			opaque("part of it doesn't parse as bash")
		}
		if parsed.opaque != "" {
			opaque(parsed.opaque)
		}
		setsGitVar(parsed.gitVars)
		for _, name := range parsed.unbound {
			read.UnboundVars = read.UnboundVars || !vars.Environ.Get(name).IsSet()
		}
		// ends take the command back to where each subshell the word being read stands in began.
		var ends []func()
		for _, w := range parsed.words {
			switch {
			case w.subshell != 0 && !returns:
				continue
			case w.subshell > 0:
				dir, stack, set := pwd, slices.Clone(pushed), copyDirVars(map[string]expand.Variable{}, vars.set)
				ends = append(ends, func() {
					read.returned = read.returned || pwd != dir || !slices.Equal(pushed, stack) || !reflect.DeepEqual(copyDirVars(map[string]expand.Variable{}, vars.set), set)
					pwd, pushed = dir, stack
					copyDirVars(vars.set, set)
				})
				continue
			case w.subshell < 0:
				ends[len(ends)-1]()
				ends = ends[:len(ends)-1]
				continue
			case w.word == nil && w.assign != nil:
				if setLate(w.assign.Name.Value, true); w.loop {
					late[w.assign.Name.Value] = lateUnseen
				}
				continue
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
				// The words a context's reading can't expand are past the budget those readings share, which readScoped takes up, or fail the reading every script gets too.
				if !readAll && !scoped {
					opaque("piko can't expand all of its words")
				}
				if readAll && len(args) > 0 {
					if !scoped {
						// {tee,.mcp.json} is two words, the second an argument, so only a word that stays one is the program alone.
						programs[w.call[0]] = len(perWord[0]) == 1
						if len(perWord) > 1 && runsScript(perWord[0], perWord[1]) {
							scripts[w.call[1]] = true
						}
					}
					// A substitution reads as empty here, which would turn cd "$(...)" into a cd that stays put.
					name := filepath.Base(args[0])
					if (name == "cd" || name == "pushd") && slices.ContainsFunc(w.call[1:], substitutes) {
						read.UnknownDir = true
					}
					switch {
					case name == "git" && gitOptionUnknown(w.call[1:], perWord[1:], unknown):
						opaque(optionReason)
					case name == "git" && gitOptionUnknown(w.call[1:], perWord[1:], unseen):
						setsGitVar(optionReason)
					case name == "eval" && slices.ContainsFunc(w.call[1:], substitutes):
						opaque("eval runs text a substitution produces")
					case len(permissions.ShellScripts(args)) > 0 && slices.ContainsFunc(w.call[1:], substitutes):
						opaque("the script it hands a shell holds a substitution's output")
					}
					callLate = nil
					if len(w.prefix) > 0 || gitWrappers[name] {
						callLate = map[string]bool{}
					}
					for _, a := range w.prefix {
						if a.Name != nil && a.Value != nil {
							callLate[a.Name.Value] = unread(a.Value)
							// By the time the assignment itself is read, those before it may have given a variable it reads a value, which the call is read without.
							if callLate[a.Name.Value] && slices.Contains(gitLocationVars, a.Name.Value) {
								setsGitVar("it sets " + a.Name.Value + " to a value only known when it runs")
							}
						}
					}
					if gitWrappers[name] {
						own := givingWords(args)
						for i, out := range perWord {
							for _, arg := range out[:min(own, len(out))] {
								if name, _, ok := strings.Cut(arg, "="); ok {
									callLate[arg] = callLate[arg] || unread(w.call[i])
									if callLate[arg] && slices.Contains(gitLocationVars, name) {
										setsGitVar("it sets " + name + " to a value only known when it runs")
									}
								}
							}
							own -= min(own, len(out))
						}
					}
					sets, why := callSets(w.call, perWord, unread, named)
					setsGitVar(why)
					for _, name := range sets {
						// getopts takes what it gives from the arguments.
						if setLate(name, true); args[0] != "getopts" {
							late[name] = lateUnseen
						}
					}
					var prefix []string
					if name == "git" || wrappedGit(args) > 0 {
						var others []*syntax.Assign
						for _, a := range w.prefix {
							if a.Name == nil || a.Value == nil || !gitVariable(a.Name.Value) {
								continue
							}
							if name == "watch" || gitConfigVariable(a.Name.Value) {
								others = append(others, a)
							} else if v, ok := value(a.Value); ok && v != "" {
								prefix = append(prefix, a.Name.Value+"="+v)
							}
						}
						if len(others) > 0 {
							// scriptEnv expands them on a copy of the variables.
							apart(true, func() { _, env := scriptEnv(others); prefix = append(prefix, env...) })
						}
					}
					callRunTime = map[string]string{}
					// One given more than once may keep any of its values, as not every command passes them on, so its text says nothing.
					given := map[string]bool{}
					give := func(name, start string, computed bool) {
						if given[name] {
							start = ""
						}
						if _, was := callRunTime[name]; was || computed {
							callRunTime[name] = start
						}
						given[name] = true
					}
					for _, a := range w.prefix {
						if a.Name != nil && a.Value != nil && gitConfigVariable(a.Name.Value) {
							give(a.Name.Value, assignedStart(a), computedWord(a.Value))
						}
					}
					for i, word := range w.call[1:] {
						for _, f := range perWord[i+1] {
							if name, _, ok := strings.Cut(f, "="); ok && gitConfigVariable(name) {
								start, ok := strings.CutPrefix(literalStart(word), name+"=")
								if !ok || maySplit(word) {
									start = ""
								}
								give(name, start, computedWord(word))
							}
						}
					}
					calls := len(read.GitCalls)
					readCall(args, prefix, w.prefix)
					if slices.ContainsFunc(w.call[1:], computedWord) {
						for i := calls; i < len(read.GitCalls); i++ {
							read.GitCalls[i].Computed = true
						}
					}
				}
				continue
			case w.array != nil:
				if slices.Contains(gitLocationVars, w.array.Name.Value) {
					setsGitVar("it sets " + w.array.Name.Value + " to an array")
				}
				is := w.array.Append && late[w.array.Name.Value] >= lateOutput || slices.ContainsFunc(w.array.Array.Elems, func(el *syntax.ArrayElem) bool { return el.Value != nil && unread(el.Value) })
				if gives(w.array.Name.Value, is, w.passes); w.passes {
					// An array's elements aren't compared with what it hides.
					pass(w.array.Name.Value, "\x00")
				}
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
			if a := w.assign; a != nil && gitConfigVariable(a.Name.Value) {
				switch _, was := runTime[a.Name.Value]; {
				case a.Append && was:
				case w.declared != "" && (scoped || current > 0) && maySplit(w.word):
					// Bash, which runs the command itself, doesn't split it.
					runTime[a.Name.Value] = ""
				case computedWord(w.word):
					runTime[a.Name.Value] = assignedStart(a)
				case !a.Append && a.Index == nil:
					delete(runTime, a.Name.Value)
				}
			}
			if isLet, ok := parsed.arithmWords[w.word]; ok {
				out, ok := peek(w.word)
				v := strings.Join(out, " ")
				if !ok {
					v = printWord(w.word)
				}
				if isLet && letSets(w.word, v, !ok || unread(w.word)) || gitLocationName.MatchString(v) {
					setsGitVar(arithmeticReason)
				}
			}
			if builtin := w.declared; builtin != "" && w.assign == nil {
				setsGitVar(declaresUnseen(builtin, w.word, unread, named))
				args, ok := peek(w.word)
				if !ok {
					args = []string{unquoted.Replace(printWord(w.word))}
					if name, _, _ := strings.Cut(args[0], "="); strings.ContainsAny(name, "$`{") {
						setsGitVar(builtin + " sets a variable whose name piko can't expand")
					}
				}
				for _, arg := range args {
					name, why := declares(builtin, arg)
					setsGitVar(why)
					if name != "" {
						late[name] = lateUnseen
					}
				}
			}
			if a := w.assign; a != nil {
				is := a.Index != nil || a.Append && late[a.Name.Value] >= lateOutput || unboundedWord(w.word) || unread(w.word)
				if is && slices.Contains(gitLocationVars, a.Name.Value) {
					setsGitVar("it sets " + a.Name.Value + " to a value only known when it runs")
				}
				gives(a.Name.Value, is, w.passes)
			}
			if unboundedWord(w.word) {
				if !scoped {
					read.Named = append(read.Named, splitShellOperators(printWord(w.word))...)
				}
				read.Complete = false
				continue
			}
			for alt, err := range wordAlternatives(cfg, w.word) {
				if scoped {
					break
				}
				if expansions++; err != nil || expansions > maxPathFields {
					read.Complete = false
					return false
				}
				out, err := fields(cfg, alt)
				if errors.Is(err, errValueTooLong) {
					read.Complete = false
					return false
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
					return false
				}
				if p, err := expand.Pattern(cfg, alt); err == nil && pattern.HasMeta(p, 0) {
					read.Globs = append(read.Globs, p)
					if rooted, ok := otherDriveGlob(p, vars.Get("PWD").String()); ok {
						out, err := fields(cfg, &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: rooted}}})
						if err != nil || len(read.Named)+len(out) > maxPathFields {
							read.Complete = false
							continue
						}
						read.Named = append(read.Named, out...)
					}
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
					if w.passes {
						pass(a.Name.Value, v)
					}
					setString(a.Name.Value, v)
				}
			}
		}
		return true
	}
	// contextSpent, contextAhead and contextEntries are what the readings in contexts have spent, all together but for those later adds, which start over once, of maxContextBytes, maxPathFields and MaxGlobEntries; contextExhausted is set once a glob in one may have matched less than bash would.
	contextSpent, contextAhead, contextEntries, contextExhausted := 0, 0, MaxGlobEntries, false
	contextsSpent := func() bool { return contextSpent > maxContextBytes || contextAhead > maxPathFields }
	// readScoped reads a script in a context its call gave it, against the budget those readings share, then puts back the variables, directory, glob settings and budgets the rest of the command is read with. It names no paths, so it leaves Complete as it was, unless plain is set, for a script read nowhere else. Once that budget runs out, no more contexts are read.
	readScoped := func(text string, parsed parsedCommand, ctx sourceContext, plain bool) {
		if contextsSpent() {
			read.Complete = read.Complete && !plain
			dropped(text, contextBudgetReason)
			return
		}
		savedVars, savedLate, savedPwd, savedPushed, savedRunTime := vars.set, late, pwd, pushed, runTime
		savedGlobs := [3]bool{cfg.DotGlob, cfg.GlobStar, cfg.NoCaseGlob}
		savedCounts := [5]int{spent, spentLimit, aheadExpansions, expansions, budget}
		savedExhausted, savedComplete, savedOverflow := exhausted, read.Complete, vars.overflow
		spent, spentLimit, aheadExpansions, budget, exhausted = contextSpent, maxContextBytes, contextAhead, contextEntries, contextExhausted
		vars.set, late, pwd, pushed, moved, runTime = maps.Clone(ctx.vars), maps.Clone(ctx.late), ctx.pwd, nil, ctx.moved, maps.Clone(ctx.runTime)
		for _, kv := range ctx.env {
			name, v, _ := strings.Cut(kv, "=")
			setString(name, v)
		}
		scoped, provisional = !plain, ctx.provisional
		if !readSource(parsed) && plain {
			read.Complete = false
		}
		scoped, moved, provisional = false, "", false
		if plain {
			savedComplete = read.Complete && !vars.overflow && !exhausted
		}
		contextSpent, contextAhead, contextEntries, contextExhausted = spent, aheadExpansions, budget, exhausted
		if contextsSpent() {
			dropped(text, contextBudgetReason)
		}
		vars.set, late, pwd, pushed, runTime = savedVars, savedLate, savedPwd, savedPushed, savedRunTime
		cfg.DotGlob, cfg.GlobStar, cfg.NoCaseGlob = savedGlobs[0], savedGlobs[1], savedGlobs[2]
		spent, spentLimit, aheadExpansions, expansions, budget = savedCounts[0], savedCounts[1], savedCounts[2], savedCounts[3], savedCounts[4]
		exhausted, read.Complete, vars.overflow = savedExhausted, savedComplete, savedOverflow
	}
	for i, j, own := 0, 0, true; i < len(sources) || j < len(extra) || len(later) > 0; {
		for ; i < len(sources); i++ {
			if i == maxShellSources {
				read.Complete = false
				// The scripts past the cap, and the contexts still to read, go unread.
				for _, s := range slices.Concat(sources[i:], extra[j:], later) {
					dropped(s.text, scriptsReason)
				}
				return read
			}
			current = i
			parsed := commandWords(sources[i].text)
			if n := len(sources[i].contexts); read.returned && n > 0 {
				// The command may have left the directory its last call runs it in, whose variables are the likeliest to be those it is read with.
				pwd, pushed = sources[i].contexts[n-1].pwd, nil
				copyDirVars(vars.set, sources[i].contexts[n-1].vars)
			}
			// A context alike to the one the script is first read in needs no reading of its own.
			var before sourceContext
			if len(sources[i].contexts) > 0 {
				before = sourceContext{pwd: pwd, vars: maps.Clone(vars.set)}
			}
			provisional = len(sources[i].contexts) > 0
			for _, ctx := range sources[i].contexts {
				if ctx.same(before) {
					provisional = provisional && ctx.provisional
					addLate(late, ctx.late)
				}
			}
			if !readSource(parsed) {
				cut = true
				return read
			}
			provisional = false
			for _, ctx := range sources[i].contexts {
				if !ctx.same(before) {
					readScoped(sources[i].text, parsed, ctx, false)
				}
			}
		}
		// A script one in extra adds to the sources is still to be read.
		current = len(sources) - 1
		for ; j < len(extra); j++ {
			next = j + 1
			parsed := commandWords(extra[j].text)
			for k, ctx := range extra[j].contexts {
				readScoped(extra[j].text, parsed, ctx, extra[j].plain && k == 0)
			}
		}
		if i == len(sources) {
			addScopedDirs()
			if own {
				own, contextSpent, contextAhead, contextEntries, contextExhausted = false, 0, 0, MaxGlobEntries, false
			}
			for _, s := range later {
				if len(extra) == maxShellSources {
					read.Complete = read.Complete && !s.plain
					dropped(s.text, scriptsReason)
					continue
				}
				extra = append(extra, s)
			}
			later = nil
		}
	}
	read.Complete = read.Complete && !vars.overflow && !exhausted
	return read
}

// The reasons a command is opaque when a cap leaves one of its scripts, or a context to read one in, unread.
var (
	scriptsReason       = "it hands shells more scripts than the " + strconv.Itoa(maxShellSources) + " piko reads"
	contextsReason      = "it runs one script in more places than piko reads"
	contextBudgetReason = "its scripts expand to more than piko reads where they run"
	valuesReason        = "it gives git more values of its variables than piko reads"
	optionReason        = "an option git reads before its subcommand is only known when the command runs"
)

// mayRunGitElsewhere reports a script, left unread, whose text may run git, or move what it runs elsewhere, unseen: with its quotes and backslashes dropped, which can spell a word in parts as g""it does, it says git, or a word that moves what runs or where git looks; it runs text it builds as it runs, with eval, source or ., or "$@" or $*; or it doesn't spell out the names of the commands it runs.
func mayRunGitElsewhere(text string) bool {
	plain := unquoted.Replace(text)
	if MentionsGit(plain) || movesWord.MatchString(plain) || runsBuiltWord.MatchString(plain) {
		return true
	}
	parsed := commandWords(text)
	if parsed.opaque != "" || len(parsed.unparsed) > 0 {
		return true
	}
	// A . sources a file where a command's name stands, or after a wrapper such as command.
	for _, w := range parsed.words {
		for _, word := range w.call {
			name := unquoted.Replace(printWord(word))
			if name == "." {
				return true
			}
			if !gitWrappers[filepath.Base(name)] {
				break
			}
		}
	}
	return false
}

var unquoted = strings.NewReplacer(`"`, "", "'", "", `\`, "")

// movesWord matches text that may move what it runs, or where git looks, to another directory: a cd, pushd or popd, a -C, --chdir, --git-dir or --work-tree, or a variable git reads for its repository.
var movesWord = regexp.MustCompile(`(^|[^A-Za-z0-9_.-])(cd|pushd|popd|-C|--chdir|--git-dir|--work-tree)([^A-Za-z0-9_.-]|$)|GIT_(DIR|WORK_TREE|COMMON_DIR|INDEX_FILE)`)

// runsBuiltWord matches text that runs words it builds as it runs: eval or source, or "$@", $* and their ${} forms.
var runsBuiltWord = regexp.MustCompile(`(^|[^A-Za-z0-9_.-])(eval|source)([^A-Za-z0-9_.-]|$)|\$\{?[@*]`)

var gitWord = regexp.MustCompile(`(^|[^A-Za-z0-9_.-])git([^A-Za-z0-9_.-]|$)`)

// MentionsGit reports text that says git as a word of its own, as a command running it would.
func MentionsGit(text string) bool {
	return gitWord.MatchString(text)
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
	word *syntax.Word
	// assign is the assignment word is the value of or, without a word, one of a value only the run decides: each of a loop's words in turn, a default a substitution gives, or what arithmetic assigns.
	assign *syntax.Assign
	// loop is set for each of a loop's words in turn.
	loop bool
	// declared is the export, declare or the like that word is an argument of. Some shells a script is handed to split an assignment there, and a word the parser doesn't read as one, as "NAME=value", sets a variable too.
	declared string
	// passes is set for an assignment in a call's prefix or a subshell, after which the shell has back what its variable held.
	passes bool
	call   []*syntax.Word
	// prefix are the call's own assignments, as in GIT_DIR=x git log, which are read after it.
	prefix []*syntax.Assign
	array  *syntax.Assign
	// subshell is 1 where a subshell begins and -1 where it ends, without a word.
	subshell int
}

// copyDirVars gives to the variables that follow the directory a command is in, as from has them.
func copyDirVars(to, from map[string]expand.Variable) map[string]expand.Variable {
	for _, name := range []string{"PWD", "OLDPWD", "HOME +", "HOME -"} {
		if delete(to, name); from[name].Set {
			to[name] = from[name]
		}
	}
	return to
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
	// gitVars says how the text sets a variable git reads to find its repository to what only the run decides: a loop over it, a default a substitution gives, or arithmetic that assigns it.
	gitVars string
	// arithmWords are words bash evaluates as arithmetic once it expands them: let's arguments, set true, and the operands of a [[ ]] comparison.
	arithmWords map[*syntax.Word]bool
}

// shellSource is a command line the guard reads, the command itself or a script a call hands a shell, with the contexts its calls give it.
type shellSource struct {
	text     string
	contexts []sourceContext
	// plain is set for one that isn't among the sources, whose first context's reading takes the paths it names, as a source's does.
	plain bool
}

// add keeps a context to read the source in, false when it already holds as many as the guard reads.
func (s *shellSource) add(ctx sourceContext) bool {
	if at := slices.IndexFunc(s.contexts, ctx.same); at >= 0 {
		s.contexts[at].merge(ctx)
		return true
	}
	if len(s.contexts) == maxSourceContexts {
		return false
	}
	s.contexts = append(s.contexts, ctx)
	return true
}

// sourceContext is how a call hands a shell a script: the directory it runs in, the variables set as it runs, the NAME=value words its prefix or a wrapper such as env adds, what runs it elsewhere or fills it in as it runs, the variables git reads config from whose value has an expansion, as Read's runTime holds them, and those whose value is only known as the command runs, as its late does. provisional is set for one a script gives while it is itself read without what its call gives it.
type sourceContext struct {
	pwd         string
	vars        map[string]expand.Variable
	env         []string
	moved       string
	runTime     map[string]string
	late        map[string]lateness
	provisional bool
}

// same reports contexts that read a script alike, but for which of its variables are only known as the command runs.
func (c sourceContext) same(o sourceContext) bool {
	return c.pwd == o.pwd && c.moved == o.moved && slices.Equal(c.env, o.env) && maps.Equal(c.runTime, o.runTime) && maps.EqualFunc(c.vars, o.vars, func(a, b expand.Variable) bool {
		return a.Kind == b.Kind && a.Str == b.Str && slices.Equal(a.List, b.List)
	})
}

// merge takes in what a context alike says is only known as the command runs, so the two need one reading.
func (c *sourceContext) merge(o sourceContext) {
	addLate(c.late, o.late)
	c.provisional = c.provisional && o.provisional
}

// assignmentWord is a NAME=value word, as env passes on to what it runs.
var assignmentWord = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// assignmentWords are the NAME=value words among words.
func assignmentWords(words []string) []string {
	return slices.DeleteFunc(slices.Clone(words), func(a string) bool { return !assignmentWord.MatchString(a) })
}

// gitWrappers run the command their arguments name, as env, nice or sudo do.
var gitWrappers = map[string]bool{
	"env": true, "command": true, "exec": true, "builtin": true, "nohup": true, "nice": true, "time": true,
	"timeout": true, "stdbuf": true, "setsid": true, "ionice": true, "sudo": true, "doas": true, "flock": true,
	"taskset": true, "chrt": true, "noglob": true, "xargs": true, "watch": true,
}

// configParameters are the settings GIT_CONFIG_PARAMETERS gives git, read as git reads them: 'key'='value', 'key'= or 'key=value', which git splits at its first =, apart by whitespace, each quoted as git quotes for the shell; false when piko can't read all of it.
func configParameters(text string) ([][2]string, bool) {
	quoted := func(i int) (string, int, bool) {
		if i >= len(text) || text[i] != '\'' {
			return "", i, false
		}
		var b strings.Builder
		for i++; i < len(text); {
			switch {
			case strings.HasPrefix(text[i:], `'\''`), strings.HasPrefix(text[i:], `'\!'`):
				b.WriteByte(text[i+2])
				i += 4
			case text[i] == '\'':
				return b.String(), i + 1, true
			default:
				b.WriteByte(text[i])
				i++
			}
		}
		return "", i, false
	}
	ends := func(i int) bool { return i == len(text) || strings.IndexByte(" \t\n\v\f\r", text[i]) >= 0 }
	var out [][2]string
	for i := 0; i < len(text); {
		if ends(i) {
			i++
			continue
		}
		key, j, ok := quoted(i)
		if !ok {
			return out, false
		}
		value := ""
		switch {
		case ends(j):
			key, value, _ = strings.Cut(key, "=")
		case text[j] != '=':
			return out, false
		case ends(j + 1):
			j++
		default:
			if value, j, ok = quoted(j + 1); !ok {
				return out, false
			}
		}
		out = append(out, [2]string{key, value})
		i = j
	}
	return out, true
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

// literalStart is the text a word starts with as written, up to its first expansion.
func literalStart(word *syntax.Word) string {
	var b strings.Builder
	for _, part := range word.Parts {
		parts := []syntax.WordPart{part}
		if dq, ok := part.(*syntax.DblQuoted); ok {
			parts = dq.Parts
		}
		for _, p := range parts {
			switch p := p.(type) {
			case *syntax.Lit:
				b.WriteString(p.Value)
			case *syntax.SglQuoted:
				b.WriteString(p.Value)
			default:
				return b.String()
			}
		}
	}
	return b.String()
}

// maySplit reports a word that the shell may split into more than one as it runs, each a word of its own to what it calls: one with an expansion outside double quotes, or with "$@", "${a[@]}" or "${!a@}", which give a word for each value inside them too.
func maySplit(word *syntax.Word) bool {
	split := false
	for _, part := range word.Parts {
		if _, quoted := part.(*syntax.DblQuoted); !quoted {
			split = split || computedWord(&syntax.Word{Parts: []syntax.WordPart{part}})
			continue
		}
		syntax.Walk(part, func(node syntax.Node) bool {
			switch n := node.(type) {
			case *syntax.CmdSubst, *syntax.ProcSubst:
				return false
			case *syntax.ParamExp:
				index, _ := n.Index.(*syntax.Word)
				split = split || n.Param != nil && n.Param.Value == "@" || index != nil && index.Lit() == "@" || n.Names == syntax.NamesPrefixWords
			}
			return !split
		})
	}
	return split
}

// assignedStart is literalStart of the value an assignment gives, "" for one that adds to what the variable holds.
func assignedStart(a *syntax.Assign) string {
	if a.Append {
		return ""
	}
	return literalStart(a.Value)
}

// commandWords parses command as bash, a line at a time when the whole fails, since bash runs the lines before a syntax error.
func commandWords(command string) parsedCommand {
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	var parsed parsedCommand
	assigns, declared := map[*syntax.Word]*syntax.Assign{}, map[*syntax.Word]string{}
	// mvdan skips ${x@P}, @K and @k and differs from bash on @Q and @E, so a command using any of them is unchecked.
	transforms := false
	// refs are the variables read outside heredoc text; a whole one is a word to itself, as "$f" is.
	var refs []*syntax.ParamExp
	whole := map[*syntax.ParamExp]bool{}
	bound, loops := map[string]bool{}, map[string]bool{}
	inHeredoc := false
	// passing is where the assignments visited stop being ones that pass.
	var passing syntax.Pos
	setsGitVar := func(why string) {
		parsed.gitVars = cmp.Or(parsed.gitVars, why)
	}
	parsed.arithmWords = map[*syntax.Word]bool{}
	// arithmSets keeps the variable arithmetic assigns, which the parser takes only spelled out.
	arithmSets := func(target syntax.ArithmExpr) {
		name := arithmTarget(target)
		if name == nil {
			return
		}
		parsed.words = append(parsed.words, shellWord{assign: &syntax.Assign{Name: name}})
		if slices.Contains(gitLocationVars, name.Value) {
			setsGitVar("arithmetic sets " + name.Value)
		}
	}
	var visit func(syntax.Node) bool
	// inSubshell visits what a subshell runs, between where it begins and where it ends.
	inSubshell := func(stmts ...*syntax.Stmt) bool {
		parsed.words = append(parsed.words, shellWord{subshell: 1})
		for _, s := range stmts {
			syntax.Walk(s, visit)
		}
		parsed.words = append(parsed.words, shellWord{subshell: -1})
		return false
	}
	visit = func(node syntax.Node) bool {
		if end := passesUntil(node); end.After(passing) {
			passing = end
		}
		switch n := node.(type) {
		case *syntax.ParamExp:
			transforms = transforms || n.Exp != nil && n.Exp.Op == syntax.OtherParamOps
			if !inHeredoc {
				refs = append(refs, n)
			}
			if n.Excl && n.Names == 0 && n.Index == nil && parsed.opaque == "" {
				parsed.opaque = "a ${!name} expansion reads a variable another one names, whose subscript can run a command"
			}
			if n.Param != nil && n.Exp != nil && (n.Exp.Op == syntax.AssignUnset || n.Exp.Op == syntax.AssignUnsetOrNull) && n.Exp.Word != nil && computedWord(n.Exp.Word) {
				parsed.words = append(parsed.words, shellWord{assign: &syntax.Assign{Name: n.Param}})
				if slices.Contains(gitLocationVars, n.Param.Value) {
					setsGitVar("it sets " + n.Param.Value + " to a default only known when it runs")
				}
			}
		case *syntax.LetClause:
			// A quoted argument is arithmetic let reads only once it is expanded, which Read checks.
			for _, e := range n.Exprs {
				if w, ok := e.(*syntax.Word); ok {
					parsed.arithmWords[w] = true
				}
			}
		case *syntax.BinaryTest:
			if arithmComparisons[n.Op] {
				for _, operand := range []syntax.TestExpr{n.X, n.Y} {
					if w, ok := operand.(*syntax.Word); ok {
						parsed.arithmWords[w] = false
					}
				}
			}
		case *syntax.Stmt:
			if n.Background {
				// zsh runs all but the end of an && or || list in the shell itself, which Read's second reading follows unless a subshell moved before it.
				front := *n
				front.Background = false
				return inSubshell(&front)
			}
		case *syntax.Subshell:
			return inSubshell(n.Stmts...)
		case *syntax.ProcSubst:
			return inSubshell(n.Stmts...)
		case *syntax.CmdSubst:
			if !n.TempFile && !n.ReplyVar {
				return inSubshell(n.Stmts...)
			}
			parsed.opaque = cmp.Or(parsed.opaque, "a ${ command; } substitution runs a command in the shell itself")
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				// zsh, ksh and bash with lastpipe run the last stage in the shell itself, which Read's second reading follows unless a subshell moved before it.
				inSubshell(n.X)
				return inSubshell(n.Y)
			}
		case *syntax.Word:
			parsed.words = append(parsed.words, shellWord{word: n, assign: assigns[n], declared: declared[n], passes: passing.After(n.Pos())})
			if p := wholeParam(n); p != nil {
				whole[p] = true
			}
		case *syntax.WordIter:
			loops[n.Name.Value] = true
			parsed.words = append(parsed.words, shellWord{assign: &syntax.Assign{Name: n.Name}, loop: true})
			if slices.Contains(gitLocationVars, n.Name.Value) {
				setsGitVar("a loop sets " + n.Name.Value + " to each of its words in turn")
			}
		case *syntax.BinaryArithm:
			if n.Op == syntax.Assgn || n.Op >= syntax.AddAssgn && n.Op <= syntax.PowAssgn {
				if w, ok := n.X.(*syntax.Word); ok {
					bound[w.Lit()] = true
				}
				arithmSets(n.X)
			}
		case *syntax.UnaryArithm:
			if n.Op == syntax.Inc || n.Op == syntax.Dec {
				if w, ok := n.X.(*syntax.Word); ok {
					bound[w.Lit()] = true
				}
				arithmSets(n.X)
			}
		case *syntax.DeclClause:
			for _, a := range n.Args {
				if a.Value != nil {
					declared[a.Value] = n.Variant.Value
				}
			}
		case *syntax.Assign:
			if n.Name != nil {
				bound[n.Name.Value] = true
			}
			if n.Name != nil && n.Value != nil {
				assigns[n.Value] = n
			}
			if n.Name != nil && n.Array != nil {
				parsed.words = append(parsed.words, shellWord{array: n, passes: passing.After(n.Pos())})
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
			// A heredoc's text is not paths, but an unquoted one runs the substitutions in it. It comes after the rest of its line, so where a subshell in it ends says nothing of that.
			was := passing
			inHeredoc = true
			for _, part := range n.Hdoc.Parts {
				if _, text := part.(*syntax.Lit); !text {
					syntax.Walk(part, visit)
				}
			}
			inHeredoc, passing = false, was
			return false
		}
		return true
	}
	collect := func(src string) bool {
		file, err := parser.Parse(strings.NewReader(src), "")
		if err != nil {
			return false
		}
		// Each text parsed counts its positions from its own start.
		passing = syntax.Pos{}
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
	if cdpath == "" || filepath.IsAbs(fspath.Native(dir)) || strings.HasPrefix(dir, "/") || first == "." || first == ".." {
		return dir
	}
	for entry := range strings.SplitSeq(cdpath, ":") {
		target := fspath.Join(dirFrom(pwd, cmp.Or(entry, ".")), dir)
		if info, err := os.Stat(target); err == nil && info.IsDir() {
			return target
		}
	}
	return dir
}

// braceOrEscape matches an escaped character or a brace that isn't one.
var braceOrEscape = regexp.MustCompile(`(?s)\\.|[{}]`)

// otherDriveGlob is a glob on a Windows drive that mvdan reads as relative, for it takes how paths are spelled from $PWD: C:/* from /c/Users, or /c/* from a server or a $PWD the command set to C:/. It comes back spelled as mvdan reads it, with the braces the word quotes escaped.
func otherDriveGlob(p, pwd string) (string, bool) {
	if runtime.GOOS != "windows" {
		return "", false
	}
	p = fspath.GlobSlashes(p)
	drive, rest, ok := fspath.CutDrive(p)
	fromRoot := strings.HasPrefix(pwd, "/") && filepath.VolumeName(pwd) == ""
	if !ok || strings.HasPrefix(p, "/") == fromRoot {
		return "", false
	}
	if fromRoot {
		// C:/.. is C:/, where /c/.. is /.
		drive, rest = "/"+drive[:1], path.Clean(rest)
	}
	return drive + braceOrEscape.ReplaceAllStringFunc(rest, func(s string) string {
		if s[0] == '\\' {
			return s
		}
		return `\` + s
	}), true
}

// dirFrom is where a shell in pwd finds dir.
func dirFrom(pwd, dir string) string {
	if runtime.GOOS != "windows" && filepath.IsAbs(dir) {
		return dir
	}
	return fspath.Join(pwd, dir)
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

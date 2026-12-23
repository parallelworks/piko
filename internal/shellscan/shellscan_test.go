package shellscan

import (
	"cmp"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
)

// isolate keeps what Read takes from the process environment out of the result: the git variables a call would inherit, the git config piko gives every shell it runs, CDPATH, OLDPWD and the home a bare cd goes to.
func isolate(t *testing.T) (home string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("reads commands as bash")
	}
	home = t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range []string{"CDPATH", "OLDPWD", "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_TEMPLATE_DIR"} {
		t.Setenv(name, "")
	}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name != "GIT_CONFIG_COUNT" && !strings.HasPrefix(name, "GIT_CONFIG_KEY_") && !strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
			continue
		}
		// Setenv puts the variable back once the test ends.
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func TestReadFollowsDirectories(t *testing.T) {
	home := isolate(t)
	wd, other := t.TempDir(), t.TempDir()
	at := func(p ...string) string { return filepath.Join(append([]string{wd}, p...)...) }
	var deep strings.Builder
	for i := range maxShellDirs {
		fmt.Fprintf(&deep, "cd d%d; ", i)
	}
	for _, c := range []struct {
		command           string
		dirs              []string
		complete, unknown bool
	}{
		{"cd a && cd b", []string{wd, at("a"), at("a", "b")}, true, false},
		{"pushd a && popd && cd b", []string{wd, at("a"), at("b")}, true, false},
		{"cd '" + other + "' && cd ..", []string{wd, other, filepath.Dir(other)}, true, false},
		{"cd", []string{wd, home}, true, false},
		{"cd - && cd a", []string{wd, at("a")}, false, true},
		{"pushd +1", []string{wd}, false, true},
		{deep.String(), []string{wd, at("d0"), at("d0", "d1"), at("d0", "d1", "d2"), at("d0", "d1", "d2", "d3"), at("d0", "d1", "d2", "d3", "d4"), at("d0", "d1", "d2", "d3", "d4", "d5"), at("d0", "d1", "d2", "d3", "d4", "d5", "d6")}, false, true},
	} {
		got := Read(c.command, wd, nil)
		if !slices.Equal(got.Dirs, c.dirs) || got.Complete != c.complete || got.UnknownDir != c.unknown {
			t.Errorf("Read(%q): dirs %q, complete %v, unknown dir %v; want %q, %v, %v", c.command, got.Dirs, got.Complete, got.UnknownDir, c.dirs, c.complete, c.unknown)
		}
	}
}

// Past a word's brace or parameter cap, Read leaves the command unchecked rather than expanding it. One whose own reading a cap stops partway, which could leave a git call unread, reads as opaque when its text says git. A script, or a context to read one in, that a cap leaves unread names no paths the command's own reading misses; it makes the command opaque, for a reason of its own, only when its own text says git or may move what it runs elsewhere.
func TestReadCapsWords(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	var scripts strings.Builder
	for i := range maxShellSources {
		fmt.Fprintf(&scripts, "sh -c 'true %d'; ", i)
	}
	var contexts strings.Builder
	for i := range maxSourceContexts {
		fmt.Fprintf(&contexts, "A%d=1 sh -c 'git status'; ", i)
	}
	var splits, computed strings.Builder
	for i := range maxShellSources {
		fmt.Fprintf(&splits, "env -S 'true %d'; ", i)
	}
	for i := range maxSourceContexts + 1 {
		fmt.Fprintf(&computed, "GIT_CONFIG_KEY_%d=''; ", i)
	}
	for i := range maxSourceContexts + 1 {
		fmt.Fprintf(&computed, "GIT_CONFIG_KEY_%d=$U sh -c 'git status'; ", i)
	}
	const own, ownReason = `git -C "$(pwd)" log`, "an option git reads before its subcommand is only known when the command runs"
	// Reading many in four contexts takes more than MaxGlobEntries, and as a command's own array and words less.
	if err := os.Mkdir(filepath.Join(wd, "many"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range MaxGlobEntries / 6 {
		if err := os.WriteFile(filepath.Join(wd, "many", fmt.Sprintf("f%d", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	x := "x=" + strings.Repeat("a", maxVarBytes) + "; "
	word := strings.Repeat("$x", MaxWordParams)
	// padded spends the command's own budget on prefix assignments of calls that aren't git.
	padded := func(tail string) string {
		return x + strings.Repeat("A="+word+" true; ", maxExpandedBytes/(len(word)/2*maxVarBytes)) + tail
	}
	// spending holds a script that spends more than a quarter of maxContextBytes, so four contexts run past it.
	spending := func(tail string) string {
		var s strings.Builder
		s.WriteString(x + "s='" + strings.Repeat("y="+word+"; ", maxContextBytes/4/(MaxWordParams*maxVarBytes)+1) + tail + "'; ")
		for i := range maxSourceContexts {
			fmt.Fprintf(&s, `A%d=1 sh -c "$s"; `, i)
		}
		return s.String()
	}
	// spendingCalls is spending with the words in a call, whose first reading, with x as the command leaves it, is complete.
	spendingCalls := func(tail string) string {
		var s strings.Builder
		s.WriteString(x + "s=': " + strings.Repeat(word+" ", maxContextBytes/4/(MaxWordParams*maxVarBytes)+1) + "; " + tail + "'; ")
		for i := range maxSourceContexts {
			fmt.Fprintf(&s, `A%d=1 sh -c "$s"; `, i)
		}
		return s.String()
	}
	for _, c := range []struct {
		command  string
		complete bool
		opaque   string
	}{
		{"echo " + strings.Repeat("{a}", MaxWordBraces), true, ""},
		{"echo " + strings.Repeat("{a}", MaxWordBraces+1), false, "piko can't expand all of its words"},
		{"echo " + strings.Repeat("$HOME", MaxWordParams), true, ""},
		{"echo " + strings.Repeat("$HOME", MaxWordParams+1), false, ""},
		{`git -C "$(pwd)" log`, true, "an option git reads before its subcommand is only known when the command runs"},
		{`GIT_CONFIG_VALUE_0=${y:=..} git -C $y log`, true, "an option git reads before its subcommand is only known when the command runs"},
		{`env -S 'x\_y'; git -C "$(pwd)" log`, true, "an option git reads before its subcommand is only known when the command runs"},
		// Words past maxPathFields, or past maxExpandedBytes, stop the reading.
		{"a={1..5000}; git -C .. status", false, "it is longer than piko reads"},
		{"a={1..5000}; ls ..", false, ""},
		{padded("git -C .. status"), false, "it is longer than piko reads"},
		{padded("ls .."), false, ""},
		// Scripts past maxShellSources, which the reading every script gets leaves out too.
		{scripts.String() + "sh -c 'git -C .. status'", false, "it hands shells more scripts than the 16 piko reads"},
		{scripts.String() + "env GIT_DIR=../.git sh -c \"sh -c 'git status'\"", false, "it hands shells more scripts than the 16 piko reads"},
		{scripts.String() + "sh -c 'cd .. && make'", false, "it hands shells more scripts than the 16 piko reads"},
		{scripts.String() + "s=gi; sh -c \"${s}t -C .. status\"", false, "it hands shells more scripts than the 16 piko reads"},
		{scripts.String() + "sh -c 'ls ..'", false, ""},
		{"git status; " + strings.ReplaceAll(scripts.String(), "true", "npm test --prefix p"), false, ""},
		// A script's contexts past maxSourceContexts.
		{contexts.String() + "export GIT_DIR=../.git; sh -c 'git status'; GIT_DIR=/tmp/x", true, "it runs one script in more places than piko reads"},
		{contexts.String() + "env GIT_DIR=../.git sh -c 'git status'", true, "it runs one script in more places than piko reads"},
		{strings.ReplaceAll(contexts.String(), "git status", "cd ../.. && make") + "B=1 sh -c 'cd ../.. && make'", true, "it runs one script in more places than piko reads"},
		{strings.ReplaceAll(contexts.String(), "git status", "ls") + "B=1 sh -c 'ls'", true, ""},
		{"mkdir -p a b c d e && cd a && sh -c 'make'; cd ../b && sh -c 'make'; cd ../c && sh -c 'make'; cd ../d && sh -c 'make'; cd ../e && sh -c 'make'; cd .. && git status", true, ""},
		// The same for scripts found only reading another in a context: one that runs itself in one directory after another, and one run in five contexts.
		{`D=.; X='git -C "$D" status; D="$D/a" sh -c "$X"'; D=a sh -c "$X"`, true, "it hands shells more scripts than the 16 piko reads"},
		{`env A=1 sh -c 'B=1 sh -c "${A:+git status}"; B=2 sh -c "${A:+git status}"; B=3 sh -c "${A:+git status}"; B=4 sh -c "${A:+git status}"; B=5 sh -c "${A:+git status}"'`, true, "it runs one script in more places than piko reads"},
		// What contexts expand to counts against no reading of the command's own.
		{"env A=1 sh -c 'true {1..1500}'; env A=2 sh -c 'true {1..1500}'; sh -c 'echo {1..1500}'", true, ""},
		{"env A=1 sh -c 'a=(many/z*)'; env A=2 sh -c 'a=(many/z*)'; env A=3 sh -c 'a=(many/z*)'; env A=4 sh -c 'a=(many/z*)'; sh -c 'ls many/z*'", true, ""},
		{x + "s=': " + strings.Repeat(word+" ", 5) + `'; env A=1 sh -c "$s"; env A=2 sh -c "$s"; env A=3 sh -c "$s"; sh -c ': ` + strings.Repeat(word+" ", 26) + "'", true, ""},
		// Nor do the words of one env -S command against another's.
		{strings.Repeat("env -S 'true >$n"+strings.Repeat("{,}", 11)+"'; ", 2) + strings.Repeat("env -S 'nice true >$n"+strings.Repeat("{,}", 11)+"'; ", 2), true, ""},
		// Contexts past what their readings may expand to, all together.
		{spending("git status"), false, "its scripts expand to more than piko reads where they run"},
		{spending("true"), false, ""},
		{spendingCalls("git status"), true, "its scripts expand to more than piko reads where they run"},
		{spendingCalls("true"), true, ""},
		// A script read again to say which of its variables are only known as it runs spends a budget of its own the second time.
		{fmt.Sprintf("GIT_CONFIG_VALUE_0=$U sh -c 'git add {1..%d}'", maxPathFields/2+100), true, ""},
		{fmt.Sprintf("GIT_CONFIG_VALUE_0=$U sh -c 'git add {1..%d}'", maxPathFields+100), false, "piko can't expand all of its words"},
		{x + "GIT_CONFIG_VALUE_0=$U sh -c ': " + strings.Repeat(word+" ", maxContextBytes/2/(MaxWordParams*maxVarBytes)+1) + "; git status'", true, ""},
		{"env A=1 sh -c 'a=(many/z*)'; env A=2 sh -c 'a=(many/z*)'; env A=3 sh -c 'a=(many/z*)'; env A=4 sh -c 'a=(many/z*)'; env -S 'ls many/z*'", true, ""},
		// That budget is one for all of them, however many env -S strings are inside one another.
		{`B='mkdir -p {1..60}/{1..40}; git status'; Y='A=2 sh -c "$B"'; Z='sh -c "$Y"'; X='A=1 sh -c "$B"; env -S "$Z"'; env -S 'sh -c "$X"'`, true, "its scripts expand to more than piko reads where they run"},
		{"GIT_CONFIG_VALUE_0=$U sh -c 'mkdir -p {1..60}/{1..40}'; GIT_CONFIG_VALUE_1=$U sh -c 'mkdir -p {1..60}/{1..40}'; env -S 'true 1'", false, ""},
		// A command env -S splits that a cap leaves unread is read nowhere else.
		{splits.String() + "env -S 'true'", false, ""},
		// The same for one a context gives first, which on its own leaves nothing of the command unread.
		{"C='true 0'; " + splits.String() + `env C='true x' sh -c 'env -S "$C"'; sh -c 'C="true x"; env -S "$C"'`, false, ""},
		{`env A=1 sh -c 'sh -c "true $A"'; ` + splits.String(), false, ""},
		// A cap on what piko reads a command further for doesn't hide the reason its own reading gives.
		{strings.ReplaceAll(splits.String(), "true", "git log") + "env -S 'git log'; " + own, false, ownReason},
		{"env GIT_DIR=a env GIT_DIR=b env GIT_DIR=c env GIT_DIR=d env GIT_DIR=e env GIT_DIR=f nice git status; " + own, true, ownReason},
		{"env A=1 env A=2 env A=3 env A=4 env A=5 env A=6 nice sh -c 'echo $A; git status'; " + own, true, ownReason},
		// As many values as piko reads a script with, one of them the value held before too, and one more.
		{"export A=1; env A=1 B=1 nice find . A=2 B=2 -exec sh -c 'echo $A$B; git status' \\;", true, ""},
		{"env A=1 find . -name sh A=2 B=1 B=2 -exec sh -c 'echo $A$B; git status' \\;", true, "it runs one script in more places than piko reads"},
		// A script moved in more ways than piko reads it in.
		{"env -C a sh -c 'git status'; env -C a bash -c 'git status'; env -C a zsh -c 'git status'; env -C a dash -c 'git status'; env -C a ksh -c 'git status'", true, "it runs one script in more places than piko reads"},
		{computed.String() + own, true, ownReason},
	} {
		got := Read(c.command, wd, nil)
		if got.Complete != c.complete || got.Opaque != c.opaque {
			t.Errorf("Read(%.40q): complete %v, opaque %q; want %v, %q", c.command, got.Complete, got.Opaque, c.complete, c.opaque)
		}
	}
	// A directory a script moves to in a context counts however the reading ends.
	if got := Read(`D=.. sh -c 'cd "$D" && ls'; D=.; `+scripts.String(), wd, nil); !slices.Contains(got.Dirs, filepath.Dir(wd)) {
		t.Errorf("a context's cd before the reading stops at maxShellSources: dirs %q, want %s among them", got.Dirs, filepath.Dir(wd))
	}
}

func TestMentionsGit(t *testing.T) {
	for text, want := range map[string]bool{
		"git status": true, "cd a && git log": true, "/usr/bin/git -C a status": true, "sh -c 'git status'": true,
		"gitk": false, "legit": false, "git-lfs pull": false, "ls .git": false, "GIT_DIR=x make": false, "": false,
	} {
		if got := MentionsGit(text); got != want {
			t.Errorf("MentionsGit(%q) = %v, want %v", text, got, want)
		}
	}
}

// allocated is what f allocates.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// cost runs f runs times, and returns the shortest time a run took and what the first allocated. Taken in the same test as the cost it is compared with, the shortest of a few runs measures the work more than how busy the machine is.
func cost(runs int, f func()) (time.Duration, uint64) {
	best, first := time.Duration(math.MaxInt64), uint64(0)
	for i := range runs {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		f()
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if i == 0 {
			first = after.TotalAlloc - before.TotalAlloc
		}
		best = min(best, took)
	}
	return best, first
}

// costSlack is what a reading takes that doesn't grow with its work, which a cost bound allows on top of its multiple.
const costSlack = 20 * time.Millisecond

// boundCost fails t when all, the shortest of two runs, takes more than times what one, the shortest of three, does, plus costSlack, and returns what all's first run allocated.
func boundCost(t *testing.T, name string, times int, one, all func()) uint64 {
	t.Helper()
	base, _ := cost(3, one)
	took, alloc := cost(2, all)
	t.Logf("%s: %s, %.1f times the %s one call takes, allocating %d KiB", name, took, float64(took)/float64(base), base, alloc>>10)
	if took > time.Duration(times)*base+costSlack {
		t.Errorf("%s took %s, more than %d times the %s one call takes", name, took, times, base)
	}
	return alloc
}

// The readings of scripts in their calls' contexts share one budget, so a command handing many scripts several contexts each costs about what handing one script one context does.
func TestReadContextsAreBounded(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	x := "x=" + strings.Repeat("a", maxVarBytes) + "; "
	word := strings.Repeat("$x", MaxWordParams)
	// short(n, m) hands n scripts m contexts each, their text in a variable, 9 KB for 15 and 4; long(n, m) writes the scripts' text out, 470 KB for 15 and 4.
	short := func(scripts, contexts int) string {
		var b strings.Builder
		b.WriteString(x + "s=': " + strings.Repeat(word+" ", 30) + "'; ")
		for i := range scripts {
			for j := range contexts {
				fmt.Fprintf(&b, `A%d=1 sh -c "$s #%d"; `, j, i)
			}
		}
		b.WriteString(`x=""`)
		return b.String()
	}
	long := func(scripts, contexts int) string {
		var b strings.Builder
		b.WriteString(x)
		for i := range scripts {
			for j := range contexts {
				fmt.Fprintf(&b, "A%d=1 sh -c ': %s#%d'; ", j, strings.Repeat(word+" ", 60), i)
			}
		}
		b.WriteString(`x=""`)
		return b.String()
	}
	for _, c := range []struct{ name, one, all string }{
		{"a 9 KB command handing 15 scripts 4 contexts each", short(1, 1), short(15, maxSourceContexts)},
		{"a 470 KB command handing 15 scripts 4 contexts each", long(1, 1), long(15, maxSourceContexts)},
	} {
		// One context runs past the budget all of them share, so the rest add little: reading them all costs 2 to 7 times what one does, against about 60 times when each is read against a budget of its own.
		alloc := boundCost(t, c.name, 15, func() { Read(c.one, wd, nil) }, func() { Read(c.all, wd, nil) })
		if alloc > 512<<20 {
			t.Errorf("%s allocated %d MiB", c.name, alloc>>20)
		}
	}
}

// A repository's config is read once for all the git calls that find it, and a path git is pointed at is followed through links one part at a time, from the real path the parts before it led to.
func TestReadGitPathsAreBounded(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	// r's config and config.worktree are just under gitrepo.MaxConfigBytes.
	gitRepository(t, filepath.Join(wd, "r", ".git"))
	config := "[core]\n" + strings.Repeat("\tx = "+strings.Repeat("y", 60)+"\n", (1<<20-100)/66)
	for _, name := range []string{"config", "config.worktree"} {
		if err := os.WriteFile(filepath.Join(wd, "r", ".git", name), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var configured strings.Builder
	for i := range 300 {
		if err := os.MkdirAll(filepath.Join(wd, "r", strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&configured, "git -C r/%d status; ", i)
	}
	// Run 80 folders deep, so the system's temporary folder adds little to the depth on any system, GIT_INDEX_FILE values that climb with .. as long as git takes, a different one for each call. Reading each part through the whole path again costs more than a gigabyte here.
	deep := filepath.Join(wd, strings.Repeat("d/", 80))
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	var climbing strings.Builder
	for i := range 16 {
		fmt.Fprintf(&climbing, "GIT_INDEX_FILE=%si%02d git status; ", strings.Repeat("a/../", (maxGitPathBytes-3)/5), i)
	}
	// w's config sets core.worktree 16 times, each climbing with .. through a folder that exists, as long as git takes.
	gitRepository(t, filepath.Join(wd, "w", ".git"))
	if err := os.MkdirAll(filepath.Join(wd, "w", ".git", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	var walked, worktrees strings.Builder
	walked.WriteString("[core]\n")
	for i := range 16 {
		fmt.Fprintf(&walked, "\tworktree = %st%d\n", strings.Repeat("a/../", (maxGitPathBytes-4)/5), i)
	}
	if err := os.WriteFile(filepath.Join(wd, "w", ".git", "config"), []byte(walked.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		if err := os.MkdirAll(filepath.Join(wd, "w", strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&worktrees, "git -C w/%d status; ", i)
	}
	// A repository's configs, and its core.worktree values, are read once for 300 git calls, which cost 1 to 5 times what one call does; read for each call, they cost 60 to 300 times as much.
	for _, c := range []struct{ name, one, all string }{
		{"300 git calls in a repository with a 1 MB config", "git -C r/0 status", configured.String()},
		{"300 git calls in a repository whose core.worktree values climb with .. 4 KB long", "git -C w/0 status", worktrees.String()},
	} {
		alloc := boundCost(t, c.name, 15, func() { Read(c.one, wd, nil) }, func() { Read(c.all, wd, nil) })
		if alloc > 256<<20 {
			t.Errorf("%s allocated %d MiB", c.name, alloc>>20)
		}
	}
	// Each of these values is read on its own, so what bounds them is what following each part costs, which reading each part through the whole path again would take past this allocation.
	for _, c := range []struct{ name, command string }{
		{"GIT_INDEX_FILE values climbing with .. 4 KB long", climbing.String()},
		{"a GIT_INDEX_FILE value climbing with .. 50 KB long", "GIT_INDEX_FILE=" + strings.Repeat("a/../", 10000) + "i git status"},
	} {
		if alloc := allocated(func() { Read(c.command, deep, nil) }); alloc > 256<<20 {
			t.Errorf("%s allocated %d MiB", c.name, alloc>>20)
		}
	}
}

// git can't use a path longer than maxGitPathBytes, and the reading follows at most maxWalkedParts parts of the paths one command points git at, so a git call given more is opaque.
func TestReadCapsGitPaths(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	gitRepository(t, filepath.Join(wd, ".git"))
	long := strings.Repeat("a/../", maxGitPathBytes/5) + "ii"
	// Each call's GIT_INDEX_FILE is followed from wd, the working tree's root, alone.
	climb := strings.Repeat("a/../", maxGitPathBytes/5-2)
	calls := func(from, to int) string {
		var b strings.Builder
		for i := from; i < to; i++ {
			fmt.Fprintf(&b, "GIT_INDEX_FILE=%s%d git status; ", climb, i)
		}
		return b.String()
	}
	within := maxWalkedParts / (strings.Count(climb, "/") + 1)
	var others strings.Builder
	for i := range within {
		fmt.Fprintf(&others, "env GIT_DIR=%so%d env GIT_DIR=. nice git status; ", climb, i)
	}
	for _, c := range []struct{ command, opaque string }{
		{"GIT_INDEX_FILE=" + long + " git status", "a path it points git at is longer than piko reads"},
		{"git -C " + long + " status", "a path it points git at is longer than piko reads"},
		{"git --git-dir=" + long + " status", "a path it points git at is longer than piko reads"},
		{"GIT_COMMON_DIR=" + long + " git status", "a path it points git at is longer than piko reads"},
		{"GIT_INDEX_FILE=" + long[:maxGitPathBytes] + " git status", ""},
		{calls(0, within), ""},
		{calls(0, within+1), "the paths it points git at are longer than piko reads"},
		// A path followed once is read again for free.
		{calls(0, within) + calls(0, within), ""},
		// Each other value a call may give GIT_DIR counts apart.
		{others.String() + calls(0, within), ""},
		{strings.ReplaceAll(others.String(), "o", "") + calls(0, within+1), "the paths it points git at are longer than piko reads"},
		// So does git run by watch, or past an option's value named git.
		{strings.ReplaceAll(calls(0, within), " git", " watch git") + calls(within, 2*within), ""},
		{strings.ReplaceAll(strings.ReplaceAll(calls(0, within), "GIT_INDEX_FILE", "sudo -u git env GIT_INDEX_FILE"), "nice ", "") + calls(within, 2*within), ""},
		{others.String() + "env GIT_DIR=" + climb + "x env GIT_DIR=. nice git status", "the paths it points git at are longer than piko reads"},
	} {
		if got := Read(c.command, wd, nil); got.Opaque != c.opaque {
			t.Errorf("Read(%.60q): opaque %q, want %q", c.command, got.Opaque, c.opaque)
		}
	}
	t.Setenv("GIT_DIR", long)
	if got := Read("git status", wd, nil); got.Opaque != "a path it points git at is longer than piko reads" {
		t.Errorf("an inherited GIT_DIR %d bytes long: opaque %q", len(long), got.Opaque)
	}
}

// A repository's config is read once for the 200 git calls that find it, and streamed, so none of its 4 MiB stays in memory. A reading counts against maxCommandConfigBytes, and allocates a buffer, so reading it for each call shows in one or the other.
func TestReadLongConfigIsBounded(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	gitRepository(t, filepath.Join(wd, "r", ".git"))
	var config strings.Builder
	for i := 0; config.Len() < 4<<20; i++ {
		fmt.Fprintf(&config, "[branch \"feature/%08d-xxxxxxxxxx\"]\n\tremote = origin\n\tmerge = refs/heads/feature/%08d\n", i, i)
	}
	short := "[core]\n\tworktree = " + wd + "/tree\n"
	config.WriteString(short)
	var calls strings.Builder
	for i := range 200 {
		if err := os.MkdirAll(filepath.Join(wd, "r", strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&calls, "git -C r/%d status; ", i)
	}
	var read Reading
	readWith := func(config string) uint64 {
		if err := os.WriteFile(filepath.Join(wd, "r", ".git", "config"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
		return allocated(func() { read = Read(calls.String(), wd, nil) })
	}
	base := readWith(short)
	alloc := readWith(config.String())
	// Holding the config would add its 4 MiB to what the calls take with a short one, however long the temporary directory's path makes that.
	if alloc > base+2<<20 {
		t.Errorf("200 git calls in a repository with a 4 MiB config allocated %d KiB, and %d KiB with a short one", alloc>>10, base>>10)
	}
	// The buffers of a reading for each call would add about 12 MiB to the 4 to 7 they take, with either config.
	if alloc > 8<<20 {
		t.Errorf("200 git calls in a repository with a 4 MiB config allocated %d MiB", alloc>>20)
	}
	if read.Opaque != "" || !slices.Contains(read.GitDirs, filepath.Join(wd, "tree")) {
		t.Errorf("opaque %q, git dirs %q; want %s among them", read.Opaque, read.GitDirs, filepath.Join(wd, "tree"))
	}
	// The configs of a and b leave room for r's once, and then for none, not even c's one byte.
	left := int64(maxCommandConfigBytes - config.Len())
	for name, size := range map[string]int64{"a": left / 2, "b": left - left/2, "c": 1} {
		gitRepository(t, filepath.Join(wd, name, ".git"))
		file := filepath.Join(wd, name, ".git", "config")
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(file, size); err != nil {
			t.Fatal(err)
		}
	}
	full := "git -C a status; git -C b status; " + calls.String()
	if got := Read(full, wd, nil); got.Opaque != "" {
		t.Errorf("200 git calls with room to read their config once: opaque %q", got.Opaque)
	}
	want := "reading " + filepath.Join(wd, "c", ".git", "config") + " takes piko past the config it reads for one command"
	if got := Read(full+"git -C c status", wd, nil); got.Opaque != want {
		t.Errorf("a config past the room they leave: opaque %q, want %q", got.Opaque, want)
	}
}

// git reads a repository's whole config for its core.worktree, so piko reads one longer than gitrepo.MaxConfigBytes for it too, a line at a time, and a git call that uses a repository whose config is longer than gitrepo.MaxWorkTreeConfigBytes is opaque, naming the config.
func TestReadLongConfigs(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	tree := fspath.Canonicalize(t.TempDir())
	gitRepository(t, filepath.Join(wd, "n", ".git"))
	config := "[x]\n" + strings.Repeat("\ty = "+strings.Repeat("z", 60)+"\n", gitrepo.MaxConfigBytes/66+1) + "[core]\n\tworktree = " + tree + "\n"
	if err := os.WriteFile(filepath.Join(wd, "n", ".git", "config"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRepository(t, filepath.Join(wd, "h", ".git"))
	huge := filepath.Join(wd, "h", ".git", "config")
	if err := os.WriteFile(huge, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(huge, gitrepo.MaxWorkTreeConfigBytes+1); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"git -C %s status", "git -C %s checkout -- .", "cd %s && git status", "GIT_DIR=%s/.git git status"} {
		if got := Read(fmt.Sprintf(command, "n"), wd, nil); got.Opaque != "" || !slices.Contains(got.GitDirs, tree) {
			t.Errorf("Read(%q): opaque %q, git dirs %q; want %s among them", fmt.Sprintf(command, "n"), got.Opaque, got.GitDirs, tree)
		}
		if got := Read(fmt.Sprintf(command, "h"), wd, nil); got.Opaque != huge+" is longer than piko reads" || !got.UnreadConfig {
			t.Errorf("Read(%q): opaque %q, unread config %v", fmt.Sprintf(command, "h"), got.Opaque, got.UnreadConfig)
		}
	}
	if got := Read("git status", wd, nil); got.Opaque != "" {
		t.Errorf("a git call that doesn't use either repository: opaque %q", got.Opaque)
	}
	if got := Read(`env -S 'x\_y'; git -C h status`, wd, nil); got.Opaque != huge+" is longer than piko reads" || !got.UnreadConfig {
		t.Errorf("a long config after an env -S string piko can't read: opaque %q, unread config %v", got.Opaque, got.UnreadConfig)
	}
	if got := Read(`env GIT_DIR=h/.git env GIT_DIR=. nice git status; git -C "$(pwd)" log`, wd, nil); got.Opaque != "an option git reads before its subcommand is only known when the command runs" || got.UnreadConfig {
		t.Errorf("a long config another value of GIT_DIR names, before an option only known as the command runs: opaque %q, unread config %v", got.Opaque, got.UnreadConfig)
	}
}

func TestReadGitCalls(t *testing.T) {
	isolate(t)
	// git reads the real path, so wd is spelled as it resolves.
	wd := fspath.Canonicalize(t.TempDir())
	t.Setenv("V", "x")
	at := func(p ...string) string { return filepath.Join(append([]string{wd}, p...)...) }
	// git finds its repository, and its working tree's root, at the nearest .git it takes for one: here wd, whatever lies above the temporary folder.
	gitRepository(t, at(".git"))
	// wt is a linked worktree's checkout, whose .git is a file.
	if err := os.MkdirAll(at("wt", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at("wt", ".git"), []byte("gitdir: "+at(".git", "worktrees", "wt")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// git passes over a .git folder it doesn't take for a repository: an empty one, and one whose objects it can't search.
	for _, dir := range []string{at("e", ".git"), at("e", "f"), at("n", ".git", "refs"), at("n", "f")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(at("n", ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at("n", ".git", "objects"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// link leads into another repository, whose root git finds from where the link leads.
	other := fspath.Canonicalize(t.TempDir())
	gitRepository(t, filepath.Join(other, ".git"))
	if err := os.MkdirAll(filepath.Join(other, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	symlink(t, filepath.Join(other, "sub"), at("link"))
	// While it looks for its repository, git finds objects and refs in the GIT_COMMON_DIR c, read from where it starts.
	gitRepository(t, at("sub", "c"))
	gitRepository(t, filepath.Join(other, "sub", "c"))
	common, template := at("common"), at("template")
	pointed := GitCall{Dir: at("sub"), GitDir: at("sub", ".g"), WorkTree: at("sub", "tree"), Cwd: at("sub"), Sub: "status"}
	pointedDirs := []string{at("sub"), at(".g"), at("tree"), at("sub", ".g"), at("sub", "tree")}
	commonCall := GitCall{Dir: at("sub"), CommonDirs: []string{at("sub", "c"), at("c")}, Cwd: at("sub"), Sub: "status"}
	for _, c := range []struct {
		command   string
		overrides map[string]string
		want      GitCall
		// dirs are the GitDirs Read returns, checked when not nil.
		dirs []string
	}{
		{"git -C sub --git-dir=.g log -1", nil, GitCall{Dir: at("sub"), GitDir: at("sub", ".g"), Cwd: at("sub"), Sub: "log", Args: []string{"-1"}}, []string{at("sub"), at("sub", ".g")}},
		// git reads GIT_DIR and GIT_WORK_TREE from the -C directory; they are read from where the command runs too.
		{"GIT_DIR=.g GIT_WORK_TREE=tree git -C sub status", nil, pointed, pointedDirs},
		{"env GIT_DIR=.g GIT_WORK_TREE=tree git -C sub status", nil, pointed, pointedDirs},
		{"git -C sub status", map[string]string{"GIT_DIR": ".g", "GIT_WORK_TREE": "tree"}, pointed, pointedDirs},
		// git reads GIT_COMMON_DIR from the -C directory, and from its working tree's root once it moves there.
		{"GIT_COMMON_DIR=c git -C sub status", nil, commonCall, []string{at("sub"), at("sub", "c"), at("c")}},
		{"git -C sub status", map[string]string{"GIT_COMMON_DIR": "c"}, commonCall, []string{at("sub"), at("sub", "c"), at("c")}},
		// Pointed at a repository with no working tree, git takes the -C directory for its working tree's root.
		{"GIT_DIR=.g GIT_COMMON_DIR=c git -C sub status", nil, GitCall{Dir: at("sub"), GitDir: at("sub", ".g"), CommonDirs: []string{at("sub", "c")}, Cwd: at("sub"), Sub: "status"}, []string{at("sub"), at(".g"), at("sub", ".g"), at("sub", "c")}},
		{"GIT_WORK_TREE=tree GIT_COMMON_DIR=c git -C sub status", nil, GitCall{Dir: at("sub"), WorkTree: at("sub", "tree"), CommonDirs: []string{at("sub", "c"), at("sub", "tree", "c")}, Cwd: at("sub"), Sub: "status"}, []string{at("sub"), at("tree"), at("sub", "tree"), at("sub", "c"), at("sub", "tree", "c")}},
		{"GIT_WORK_TREE=tree GIT_INDEX_FILE=idx git -C sub status", nil, GitCall{Dir: at("sub"), WorkTree: at("sub", "tree"), IndexFile: "idx", Cwd: at("sub"), Sub: "status"}, []string{at("sub"), at("tree"), at("sub", "tree"), at("sub", "idx"), at("sub", "tree", "idx")}},
		// A linked worktree's .git file marks its working tree's root.
		{"GIT_INDEX_FILE=idx git -C wt/a status", nil, GitCall{Dir: at("wt", "a"), IndexFile: "idx", Cwd: at("wt", "a"), Sub: "status"}, []string{at("wt", "a"), at("wt", "a", "idx"), at("wt", "idx")}},
		{"GIT_INDEX_FILE=idx git -C e/f status", nil, GitCall{Dir: at("e", "f"), IndexFile: "idx", Cwd: at("e", "f"), Sub: "status"}, []string{at("e", "f"), at("e", "f", "idx"), at("idx")}},
		// git passes over n's .git, but a command that makes its objects searchable makes git take it, so its root counts too.
		{"GIT_INDEX_FILE=idx git -C n/f status", nil, GitCall{Dir: at("n", "f"), IndexFile: "idx", Cwd: at("n", "f"), Sub: "status"}, []string{at("n", "f"), at("n", "f", "idx"), at("n", "idx"), at("idx")}},
		// git starts where the link leads.
		{"GIT_COMMON_DIR=c git -C link status", nil, GitCall{Dir: at("link"), CommonDirs: []string{at("link", "c"), filepath.Join(other, "sub", "c"), filepath.Join(other, "c")}, Cwd: at("link"), Sub: "status"}, []string{at("link"), filepath.Join(other, "sub"), at("link", "c"), filepath.Join(other, "sub", "c"), filepath.Join(other, "c")}},
		{"GIT_DIR=../.g git -C link status", nil, GitCall{Dir: at("link"), GitDir: at(".g"), Cwd: at("link"), Sub: "status"}, []string{at("link"), filepath.Join(filepath.Dir(wd), ".g"), filepath.Join(other, "sub"), at(".g"), filepath.Join(other, ".g")}},
		{"GIT_DIR=link/../.g git status", nil, GitCall{GitDir: at(".g"), Cwd: wd, Sub: "status"}, []string{at(".g"), filepath.Join(other, ".g")}},
		{"GIT_DIR=.g git log", nil, GitCall{GitDir: at(".g"), Cwd: wd, Sub: "log"}, []string{at(".g")}},
		// --work-tree overrides GIT_WORK_TREE, which is read from where the command runs all the same.
		{"GIT_WORK_TREE=other git --work-tree=w status", nil, GitCall{WorkTree: at("w"), Cwd: wd, Sub: "status"}, []string{at("w"), at("other")}},
		{"git init repo", map[string]string{"GIT_COMMON_DIR": common, "GIT_INDEX_FILE": "idx", "GIT_TEMPLATE_DIR": template}, GitCall{CommonDirs: []string{common}, IndexFile: "idx", Config: []string{"init.templatedir=" + template}, Cwd: wd, Sub: "init", Args: []string{"repo"}}, []string{common, at("idx")}},
		{"git status", map[string]string{"GIT_DIR": ".g", "GIT_WORK_TREE": "tree"}, GitCall{GitDir: at(".g"), WorkTree: at("tree"), Cwd: wd, Sub: "status"}, []string{at(".g"), at("tree")}},
		{"git -c core.pager=cat log", nil, GitCall{Config: []string{"core.pager=cat"}, Cwd: wd, Sub: "log"}, []string{}},
		{"git --attr-source HEAD -C sub status", nil, GitCall{Dir: at("sub"), Cwd: at("sub"), Sub: "status"}, []string{at("sub")}},
		{"git --config-env core.pager=P log", nil, GitCall{Config: []string{"core.pager=P"}, Cwd: wd, Sub: "log"}, []string{}},
		{"cd sub && git status", nil, GitCall{Cwd: at("sub"), Sub: "status"}, nil},
		{`git config core.fsmonitor "$V"`, nil, GitCall{Computed: true, Cwd: wd, Sub: "config", Args: []string{"core.fsmonitor", "x"}}, nil},
		{"env GIT_DIR=.g git status", nil, GitCall{GitDir: at(".g"), Cwd: wd, Sub: "status"}, []string{at(".g")}},
		{"nice -n 5 git status", nil, GitCall{Cwd: wd, Sub: "status"}, nil},
		{"xargs git log", nil, GitCall{Unknown: true, Cwd: wd, Sub: "log"}, nil},
		{"sudo -D sub git status", nil, GitCall{Unknown: true, MovedBy: "sudo -D runs git in another directory", Cwd: wd, Sub: "status"}, nil},
	} {
		read := Read(c.command, wd, c.overrides)
		if len(read.GitCalls) != 1 || !sameCall(read.GitCalls[0], c.want) {
			t.Errorf("Read(%q) git calls %+v, want %+v", c.command, read.GitCalls, c.want)
		}
		if c.dirs != nil && !slices.Equal(read.GitDirs, c.dirs) {
			t.Errorf("Read(%q) git dirs %q, want %q", c.command, read.GitDirs, c.dirs)
		}
	}
}

// A wrapper runs git at its command's place, past its own options, their values and the words it takes first. MovedBy says which wrapper word runs git, or the command git is an argument of, elsewhere, which option piko can't read, and which xargs option puts what it reads before git's subcommand or gives git none. A git call is still read wherever a wrapper's later word is git, with Unknown as before.
func TestReadWrappersMoveGit(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	moves := func(word string) string { return word + " runs git in another directory" }
	unknown := func(wrapper, option string) string {
		return "piko doesn't know " + wrapper + "'s option " + option + ", which may set where its command runs"
	}
	fills := func(option, fill string) string {
		return "xargs " + option + " puts what it reads in place of " + fill + " before git's subcommand"
	}
	const noSubcommand = "xargs gives git its subcommand from its input, with any option before it, such as -C"
	for _, c := range []struct {
		command string
		calls   int
		movedBy string
	}{
		{"env -C sub git status", 1, moves("env -C")},
		{"env -Csub git status", 1, moves("env -C")},
		{"env -iC sub git status", 1, moves("env -C")},
		{"env --ch=sub git status", 1, moves("env --chdir")},
		{"sudo -D sub git status", 1, moves("sudo -D")},
		{"sudo -R / git status", 1, moves("sudo -R")},
		{"sudo --chroot=/srv git status", 1, moves("sudo --chroot")},
		{"nice sudo -D sub git status", 1, moves("sudo -D")},
		{"xargs git", 1, noSubcommand},
		{"xargs git -C", 1, noSubcommand},
		{"xargs -I{} git -C {} status", 1, fills("-I", "{}")},
		{"xargs -0I% git % status", 1, fills("-I", "%")},
		{"xargs --repl git -C {} status", 1, fills("--replace", "{}")},
		{"xargs --rep=% git -C % status", 1, fills("--replace", "%")},
		{"xargs -I{} env GIT_DIR={} git status", 1, fills("-I", "{}")},
		{"xargs -J % git -C % status", 1, fills("-J", "%")},
		{"sudo --frobnicate git status", 1, unknown("sudo", "--frobnicate")},
		{"sudo -iZ git status", 1, unknown("sudo", "-Z")},
		{"nice -Z git status", 1, unknown("nice", "-Z")},
		{"xargs -I{} git add {}", 1, ""},
		{"xargs git log", 1, ""},
		{"xargs -0 git update-index --assume-unchanged", 1, ""},
		{"chrt -R 10 git status", 1, ""},
		{"chrt --sched-runtime 5 10 git status", 1, ""},
		{"sudo -C 3 git status", 1, ""},
		{"sudo -u x git status", 1, ""},
		{"sudo -c cls git status", 1, ""},
		{"sudo -a type git status", 1, ""},
		{"doas -a style git status", 1, ""},
		{"watch -C git status", 1, ""},
		{"watch -s x git status", 1, ""},
		{"watch --shotsdir x git status", 1, ""},
		{"timeout 60 git fetch", 1, ""},
		{"env -u HOME git status", 1, ""},
		// The words after env -S's string follow what it splits into: a command's arguments, or env's options.
		{"env -S 'git log' --oneline", 1, ""},
		{"env --split-string 'git log' --oneline", 1, ""},
		{"env -S 'git log' -C x", 1, ""},
		{"env -S '-u X' -C sub git status", 2, moves("env -C")},
		{"nice -n 5 git status", 1, ""},
		// Options that take an optional value attached, and options of each wrapper's GNU, util-linux, procps or BSD version.
		{"xargs -l1 git log -1 --", 1, ""},
		{"xargs -i% git add %", 1, ""},
		{"xargs -i git add {}", 1, ""},
		{"xargs -e git log", 1, ""},
		{"xargs -i% git -C % status", 1, fills("-i", "%")},
		{"/usr/bin/time -l git status", 1, ""},
		{"/usr/bin/time -al git status", 1, ""},
		{"command time -h -o out git status", 1, ""},
		{"timeout -f 30 git fetch", 1, ""},
		{"timeout -p 30 git fetch", 1, ""},
		{"flock --fcntl /tmp/l git status", 1, ""},
		{"nice --5 git log", 1, ""},
		{"nice -+5 git log", 1, ""},
		{"nice -5 git log", 1, ""},
		{"nice --x git log", 1, unknown("nice", "--x")},
		{"watch -dpermanent git status", 1, ""},
		{"chrt -e 0 git status", 1, ""},
		// git named as another program's argument: still a git call, as before, though nothing moves it.
		{"nice rg git src", 1, ""},
		{"git ls-files | xargs grep -l git", 2, ""},
		{"sudo -u git ls", 1, ""},
		{"time echo git", 0, ""},
		// A wrapper that moves its command, or has an option piko can't read, with git among that command's arguments: the command may run git.
		{"env -C a/b/c grep -rn git .", 1, "env -C runs grep in another directory, with git among its arguments"},
		{"sudo --frobnicate rg git", 1, unknown("sudo", "--frobnicate")},
		// A script a wrapper runs elsewhere, or whose text or variables hold the string xargs replaces.
		{"env -C sub sh -c 'git status'", 2, "env -C runs sh in another directory"},
		{"env -u sh -C sub sh -c 'git status'", 2, "env -C runs sh in another directory"},
		{"env -u bash --chdir=sub bash -c 'git status'", 2, "env --chdir runs bash in another directory"},
		{"ls | xargs -I{} sh -c 'git -C {} status'", 2, "xargs -I puts what it reads in place of {} in a script it runs, or in that script's variables"},
		{"xargs -I{} env GIT_DIR={} sh -c 'git status'", 3, "xargs -I puts what it reads in place of {} in a script it runs, or in that script's variables"},
		{"ls | xargs sh -c 'git add \"$@\"' _", 1, ""},
		{"export GIT_CONFIG_VALUE_0=$U; sh -c 'git status'; env -C sub sh -c 'git status'", 3, "env -C runs sh in another directory"},
		{`env -S 'sh -c "git status"'; env -C sub -S 'true'`, 1, ""},
	} {
		read := Read(c.command, wd, nil)
		movedBy := ""
		for _, call := range read.GitCalls {
			movedBy = cmp.Or(movedBy, call.MovedBy)
		}
		if len(read.GitCalls) != c.calls || movedBy != c.movedBy {
			t.Errorf("Read(%q): %d git calls moved by %q, want %d moved by %q", c.command, len(read.GitCalls), movedBy, c.calls, c.movedBy)
		}
	}
}

// git is read where a wrapper runs its command, past an option's value named git, as well as at the first word named git.
func TestReadGitWhereAWrapperRunsIt(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	sub := filepath.Join(wd, "sub")
	for _, c := range []struct {
		command string
		calls   int
		dirs    []string
	}{
		{"sudo -u git git -C sub status", 2, []string{sub}},
		{"sudo -g git git -C sub status", 2, []string{sub}},
		{"doas -u git git -C sub status", 2, []string{sub}},
		{"env -u git git -C sub status", 2, []string{sub}},
		{"sudo -u git git status", 2, nil},
		{"sudo -u git ls", 1, nil},
	} {
		read := Read(c.command, wd, nil)
		if len(read.GitCalls) != c.calls || !slices.Equal(read.GitDirs, c.dirs) {
			t.Errorf("Read(%q): %d git calls pointed at %q, want %d pointed at %q", c.command, len(read.GitCalls), read.GitDirs, c.calls, c.dirs)
		}
	}
}

// The paths an env -S string and the words after it name are read as a command's are.
func TestReadNamesThePathsAnEnvSplitStringNames(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	for _, command := range []string{"env -S 'cat sub/x'", "env -S'cat sub/x'", "env -S 'nice env' -S 'cat sub/x'", "env -S 'sh -c' 'cat sub/x'"} {
		if read := Read(command, wd, nil); !slices.Contains(read.Named, "sub/x") || !read.Complete {
			t.Errorf("Read(%q) names %q, complete %v; want sub/x among them", command, read.Named, read.Complete)
		}
	}
}

// A backslash in env -S's string, which GNU and BSD env read as a sequence of their own, such as \_ between words, or a line break, which they read as a space, leaves the command opaque; a -S after env's command is that command's own, which env doesn't split.
func TestReadEnvSplitStringEnvReadsOtherwise(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	for command, opaque := range map[string]bool{
		`env -S 'git\_-C\_sub\_status'`: true,
		`env -iS'git\_status'`:          true,
		`env --split-string 'a\tb'`:     true,
		"env -S 'git -C sub status'":    false,
		`env FOO=1 git log -S 'a\_b'`:   false,
		`env -u X git grep -S 'a\_b'`:   false,
		`env FOO=1 git log -S'a\_b'`:    false,
		// An env another wrapper, or a command piko doesn't list, runs.
		`env FOO=1 env -S'git\_-C\_sub\_status'`:   true,
		`sudo env -S'git\_-C sub status'`:          true,
		`flock f env -S 'git\_-C sub status'`:      true,
		`flock f -c "env -S 'git\_-C sub status'"`: true,
		`nice arch env -S 'git\_status'`:           true,
		// env takes each of these between words, where bash ends the command or reads on.
		"env -S 'git\n-C sub status'": true,
		"env -S 'git\v-C sub status'": true,
		"env -S 'git\f-C sub status'": true,
		"env -S 'git\r-C sub status'": true,
		"env -S 'git\t-C sub status'": false,
		"env FOO=1 git log -S'a\nb'":  false,
	} {
		if got := Read(command, wd, nil).Opaque != ""; got != opaque {
			t.Errorf("Read(%q) opaque %v, want %v", command, got, opaque)
		}
	}
}

// ShellAlias is set when the subcommand is, or may be, an alias the command defines, while one it defines runs a shell command or has its text in a variable: -c, --config-env, GIT_CONFIG_PARAMETERS matched by key, and GIT_CONFIG_KEY_n with a VALUE_n that starts with ! or is only known as the command runs.
func TestReadShellAliases(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	for _, c := range []struct {
		command   string
		overrides map[string]string
		shell     bool
	}{
		{"git -c alias.z='!true' Z", nil, true},
		{"git --config-env=alias.z=CMD z", nil, true},
		{"git --config-env alias.z=CMD z", nil, true},
		{"git -c alias.z=y -c 'alias.y=!git -C .. status' z", nil, true},
		{"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.z GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.st git st", nil, true},
		{"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.st GIT_CONFIG_VALUE_0=\"$(cat f)\" git st", nil, true},
		{"git z", map[string]string{"GIT_CONFIG_PARAMETERS": "'alias.z'='!true'"}, true},
		{"git z", map[string]string{"GIT_CONFIG_PARAMETERS": "'core.pager'='cat' 'alias.z'='!git -C .. status'"}, true},
		// alias.<name>.command, which git reads from 2.56 on as <name> and before as <name>.command.
		{"git -c 'alias.z.command=!true' z", nil, true},
		{"git -c 'alias.z.command=!true' z.command", nil, true},
		{"git -c alias.z.command=y -c 'alias.y=!true' z", nil, true},
		{"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.z.command GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"git z", map[string]string{"GIT_CONFIG_PARAMETERS": "'alias.z.command'='!true'"}, true},
		{"git -c alias.z.command=status z", nil, false},
		// GIT_CONFIG_PARAMETERS as 'key=value', which git splits at its first =, and with the '\!' git writes for a !.
		{"git z", map[string]string{"GIT_CONFIG_PARAMETERS": "'alias.z=!git -C .. status'"}, true},
		{"git z", map[string]string{"GIT_CONFIG_PARAMETERS": "'core.pager=cat' 'alias.z=!git -C .. status'"}, true},
		{"git z", map[string]string{"GIT_CONFIG_PARAMETERS": "'core.pager'='cat'\t'alias.z=!true'"}, true},
		{"git z", map[string]string{"GIT_CONFIG_PARAMETERS": `'alias.z'=''\!'true'`}, true},
		{"GIT_CONFIG_PARAMETERS=\"'alias.z=!true'\" git z", nil, true},
		{"git z", map[string]string{"GIT_CONFIG_PARAMETERS": "'alias.z=status'"}, false},
		{"git status", map[string]string{"GIT_CONFIG_PARAMETERS": "'alias.statusx=!true'"}, false},
		// A GIT_CONFIG_KEY_n, GIT_CONFIG_VALUE_n or GIT_CONFIG_PARAMETERS with an expansion could define any alias.
		{"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=\"$(printf alias.z)\" GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"GIT_CONFIG_PARAMETERS=\"$(printf x)\" git z", nil, true},
		{"export GIT_CONFIG_PARAMETERS=\"$(printf x)\"; git z", nil, true},
		{"K=$(printf alias.z); GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=$K GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"env GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=\"alias.$(printf z)\" GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.z GIT_CONFIG_VALUE_0=\"x$(printf '!true')\" git z", nil, true},
		{"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.z GIT_CONFIG_VALUE_0=\"$(printf '!')git -C .. status\" git z", nil, true},
		{"GIT_CONFIG_KEY_0=\"$(printf alias.z)\"; GIT_CONFIG_VALUE_0='!true'; git z", nil, true},
		{"GIT_CONFIG_KEY_0=\"alias.$(printf z)\" GIT_CONFIG_VALUE_0='!true' sh -c 'git z'", nil, true},
		{"env GIT_CONFIG_KEY_0=\"alias.$(printf z)\" GIT_CONFIG_VALUE_0='!true' sh -c 'git z'", nil, true},
		// A GIT_CONFIG_VALUE_n only known as the command runs leaves only its own setting unknown, and a computed one for a key that isn't an alias defines none.
		{"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraheader GIT_CONFIG_VALUE_0=\"AUTHORIZATION: bearer $TOKEN\" git fetch", nil, false},
		{"GIT_CONFIG_KEY_0=user.name GIT_CONFIG_VALUE_0=\"$(whoami)\" git commit -m x", nil, false},
		{"V=1; GIT_CONFIG_VALUE_0=$V; git status", nil, false},
		{"GIT_CONFIG_KEY_0=\"$(printf alias.z)\"; GIT_CONFIG_KEY_0=core.pager; git z", nil, false},
		// A computed key whose text names another section before its first expansion defines no alias.
		{"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=\"url.https://x:${TOKEN}@github.com/.insteadOf\" GIT_CONFIG_VALUE_0=https://github.com/ git fetch", nil, false},
		{"env \"GIT_CONFIG_KEY_0=url.https://x:$TOKEN@github.com/.insteadOf\" GIT_CONFIG_VALUE_0=x git fetch", nil, false},
		{"env GIT_CONFIG_KEY_0=url.\"https://x:${TOKEN}@github.com/\".insteadOf GIT_CONFIG_VALUE_0=x git fetch", nil, false},
		{"GIT_CONFIG_KEY_0=url.https://x:$TOKEN@github.com/.insteadOf GIT_CONFIG_VALUE_0=x git fetch", nil, false},
		{"env \"GIT_CONFIG_KEY_0=user.$(printf '%s' \"$@\")\" git z", nil, false},
		{"env \"GIT_CONFIG_KEY_0=user.$*\" git z", nil, false},
		// The shell splits these into more words as it runs, any of which can be another key.
		{"env GIT_CONFIG_KEY_0=url.https://x:$TOKEN@github.com/.insteadOf GIT_CONFIG_VALUE_0=x git fetch", nil, true},
		{"env GIT_CONFIG_KEY_0=user.$(printf 'x GIT_CONFIG_KEY_0=alias.z') git z", nil, true},
		{"env GIT_CONFIG_KEY_0=user.x${IFS}GIT_CONFIG_KEY_0=alias.z git z", nil, true},
		{"env \"GIT_CONFIG_KEY_0=user.\"$E git z", nil, true},
		{"set -- x GIT_CONFIG_KEY_0=alias.z; env \"GIT_CONFIG_KEY_0=user.$@\" git z", nil, true},
		{"a=(x GIT_CONFIG_KEY_0=alias.z); env \"GIT_CONFIG_KEY_0=user.${a[@]}\" git z", nil, true},
		{"env \"GIT_CONFIG_KEY_0=user.${x:-$@}\" git z", nil, true},
		{"env \"GIT_CONFIG_KEY_0=user.${b[@]}\" git z", nil, true},
		{"env \"GIT_CONFIG_KEY_0=user.${!GIT_@}\" git z", nil, true},
		{"sh -c 'export GIT_CONFIG_KEY_0=user.$E GIT_CONFIG_VALUE_0=x; git z'", nil, true},
		{"export GIT_CONFIG_KEY_0=user.$E GIT_CONFIG_VALUE_0=x; git z", nil, false},
		{"export GIT_CONFIG_KEY_0='http'\".$URL.extraheader\" GIT_CONFIG_VALUE_0=x; git fetch", nil, false},
		{"GIT_CONFIG_KEY_0=\"${X}.name\" GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"GIT_CONFIG_KEY_0=\"user${X}.name\" GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"GIT_CONFIG_KEY_0=\"al${X}\" GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"GIT_CONFIG_KEY_0=\"alias.${X}\" GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"GIT_CONFIG_KEY_0=\"ALIAS.${X}\" GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"GIT_CONFIG_KEY_0=al\\ias.$X GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"GIT_CONFIG_KEY_0=~/x.$X GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"GIT_CONFIG_KEY_0=al; GIT_CONFIG_KEY_0+=ias.$X; GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"env GIT_CONFIG_KEY_0=user.$X GIT_CONFIG_KEY_0=alias.$X git z", nil, true},
		{"env GIT_CONFIG_KEY_0=user.$X env GIT_CONFIG_KEY_0=alias.z GIT_CONFIG_VALUE_0='!true' git z", nil, true},
		{"GIT_CONFIG_KEY_0=user.$X env GIT_CONFIG_KEY_0=alias.z GIT_CONFIG_VALUE_0='!true' sh -c 'git z'", nil, true},
		{"env GIT_CONFIG_KEY_0=alias.$X find . GIT_CONFIG_KEY_0=user.$X -exec git z \\;", nil, true},
		{"env \"GIT_CONFIG_KEY_0=alias.$X\" find . \"GIT_CONFIG_KEY_0=user.$X\" -exec git z \\;", nil, true},
		// An option's value isn't a variable the command sets.
		{"env -u GIT_CONFIG_KEY_0 git status", nil, false},
		{"env -u GIT_CONFIG_KEY_0 -u GIT_CONFIG_PARAMETERS sh -c 'git status'", nil, false},
		// What a script's call gives it stays with that script, and what stood as it was called is what it reads.
		{"export GIT_CONFIG_KEY_0=user.name GIT_CONFIG_VALUE_0=me; GIT_CONFIG_KEY_0=user.name$X sh -c true; sh -c 'git status'", nil, false},
		{"export GIT_CONFIG_KEY_0=user.name GIT_CONFIG_VALUE_0=me; env GIT_CONFIG_KEY_0=$X sh -c true; sh -c 'git status'", nil, false},
		{"GIT_CONFIG_KEY_0=$(printf x); env GIT_CONFIG_KEY_0=user.name sh -c 'git z'; GIT_CONFIG_KEY_0=user.name", nil, false},
		{"GIT_CONFIG_KEY_0=alias.$(printf z); sh -c 'git z'; GIT_CONFIG_KEY_0=$(printf x); GIT_CONFIG_KEY_0=user.name", nil, true},
		{"A=1 sh -c 'GIT_CONFIG_KEY_0=$X; git z'", nil, true},
		{"X=user.name; GIT_CONFIG_KEY_0=user.name; GIT_CONFIG_VALUE_0=$X; GIT_CONFIG_KEY_0=user.name sh -c 'git z'; GIT_CONFIG_KEY_0=$X sh -c 'git z'; GIT_CONFIG_KEY_0=user.name", nil, true},
		// What is only known in one env -S command says nothing of a script another one runs.
		{`env -S 'sh -c "git z"'; GIT_CONFIG_KEY_0=$X env -S 'true'; GIT_CONFIG_KEY_0=user.name`, nil, false},
		{"GIT_CONFIG_KEY_0=${y:=user.name} git z", nil, true},
		{"GIT_CONFIG_KEY_0=${y:=user.name} sh -c 'git z'", nil, true},
		{"git -c alias.st=status st", nil, false},
		{"git -c alias.z='!true' status", nil, false},
		{"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.st GIT_CONFIG_VALUE_0=status git st", nil, false},
		{"git status", map[string]string{"GIT_CONFIG_PARAMETERS": "'alias.statusx'='!true'"}, false},
		{"git st", map[string]string{"GIT_CONFIG_PARAMETERS": "'alias.st'='status'"}, false},
	} {
		// A script a call hands a shell is read again in that call's context, so it can hold more than one git call.
		read := Read(c.command, wd, c.overrides)
		shell := slices.ContainsFunc(read.GitCalls, func(call GitCall) bool { return call.ShellAlias })
		if len(read.GitCalls) == 0 || shell != c.shell {
			t.Errorf("Read(%q) with %v: git calls %+v, want ShellAlias %v", c.command, c.overrides, read.GitCalls, c.shell)
		}
	}
}

// GIT_CONFIG_PARAMETERS is read as git reads it: 'key'='value', 'key'= and 'key=value', apart by any whitespace, with the quoting git writes for a quote and a !.
func TestConfigParametersReadsGitsForms(t *testing.T) {
	for _, c := range []struct {
		text string
		want [][2]string
		all  bool
	}{
		{"'a.b'='c'", [][2]string{{"a.b", "c"}}, true},
		{"'a.b=c=d'", [][2]string{{"a.b", "c=d"}}, true},
		{"'a.b'= 'c.d=e'", [][2]string{{"a.b", ""}, {"c.d", "e"}}, true},
		{"'a.b'\n'c.d'='e'", [][2]string{{"a.b", ""}, {"c.d", "e"}}, true},
		{`'a.b'='it'\''s'`, [][2]string{{"a.b", "it's"}}, true},
		{`'a.b'=''\!'x'`, [][2]string{{"a.b", "!x"}}, true},
		{"'a.b'='c' 'd.e'x", [][2]string{{"a.b", "c"}}, false},
		{"'a.b", nil, false},
	} {
		got, all := configParameters(c.text)
		if !slices.Equal(got, c.want) || all != c.all {
			t.Errorf("configParameters(%q) = %q, %v; want %q, %v", c.text, got, all, c.want, c.all)
		}
	}
}

// A script a call hands a shell is read as the command's variables stand once what comes before it is read, and again where its call runs, with the variables set there and the NAME=value words the call's prefix or a wrapper such as env gives it; a script it starts in turn takes that context on.
func TestReadScriptsTakeTheirCallsVariables(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	at := func(p ...string) string { return filepath.Join(append([]string{wd}, p...)...) }
	up := func(p string) string { return filepath.Join(filepath.Dir(wd), p) }
	for _, c := range []struct {
		command string
		dirs    []string
	}{
		{"env GIT_DIR=../.g sh -c 'git -C sub status'", []string{up(".g"), at(".g"), at("sub")}},
		{"nice env GIT_WORK_TREE=../t bash -c 'git -C sub status'", []string{up("t"), at("sub"), at("t")}},
		{"GIT_DIR=a sh -c 'git status'; GIT_DIR=b true", []string{at("a"), at("b")}},
		{"env GIT_DIR=a sh -c 'true'; sh -c 'git -C sub status'", []string{at("sub")}},
		{"sh -c 'export GIT_DIR=x; sh -c \"git status\"'", []string{at("x")}},
		{"env GIT_DIR=x sh -c \"sh -c 'git status'\"", []string{at("x")}},
		{"export GIT_DIR=x; sh -c 'git status'; GIT_DIR=y", []string{at("x"), at("y")}},
		{"cd sub && GIT_DIR=../x sh -c 'git status' && cd ..", []string{up("x"), at("x")}},
		// A shell named as a wrapper option's value isn't where the wrapper's words end.
		{"env -u sh GIT_DIR=x sh -c 'git status'", []string{at("x")}},
		{"env -u bash -u sh GIT_WORK_TREE=t bash -c 'git status'", []string{at("t")}},
		{"exec -a sh env GIT_DIR=x bash -c 'git status'", []string{at("x")}},
		// A command piko doesn't list as a wrapper runs another env, whose words count up to the shell.
		{"nice arch -arm64 env GIT_DIR=x sh -c 'git status'", []string{at("x")}},
		{"env caffeinate env GIT_WORK_TREE=t sh -c 'git status'", []string{at("t")}},
		{"timeout 5 find . -maxdepth 0 -exec env GIT_COMMON_DIR=c bash -c 'git status' \\;", []string{at("c")}},
		{"xargs frobnicate env GIT_INDEX_FILE=i sh -c 'git status'", []string{at("i")}},
		{"env -u sh arch env -u bash GIT_DIR=x sh -c 'git status'", []string{at("x")}},
		// What stands before the shell that runs the script may name one too.
		{"nice find . -name sh -exec env GIT_DIR=x sh -c 'git status' \\;", []string{at("x")}},
		// find doesn't pass a later NAME=value on, and env does, so a variable given again is read with each value, the one held before the call included.
		{"env GIT_DIR=x find . GIT_DIR=y -exec sh -c 'git status' \\;", []string{at("x"), at("y")}},
		{"env GIT_DIR=x find . GIT_DIR=y -exec env -S 'git status' \\;", []string{at("x"), at("y")}},
		// The value held before says nothing of a variable the call's prefix gives one.
		{"export GIT_DIR=a; GIT_DIR=x nice find . GIT_DIR=y -exec sh -c 'git status' \\;; GIT_DIR=b", []string{at("b"), at("x"), at("y")}},
		// None of the words may reach the script but those of the env that runs it.
		{"export GIT_DIR=a; env GIT_INDEX_FILE=i arch env GIT_DIR=y sh -c 'git status'; GIT_DIR=b", []string{at("b"), at("i"), at("y")}},
		{"env GIT_DIR=x sudo GIT_DIR=y sh -c 'git status'", []string{at("x"), at("y")}},
		// A command's name can look like a variable's word, and its folder's file like env.
		{"'A=x/env' GIT_DIR=x sh -c 'git status'; 'A=x/env' B=1 git -C sub status", []string{at("sub"), at("x")}},
		// An env that runs the shell itself passes its own words on, whatever comes before it.
		{"env GIT_DIR=x arch env GIT_DIR=y sh -c 'git status'", []string{at("y")}},
		{"nice arch env GIT_DIR=x env -u sh find . GIT_DIR=y -exec sh -c 'git status' \\;", []string{at("x"), at("y")}},
		{"env GIT_DIR=x env GIT_DIR=y find . GIT_DIR=z -exec sh -c 'git status' \\;", []string{at("x"), at("y"), at("z")}},
		{"env -u sh xargs -E GIT_DIR=y sh -c 'git status'", []string{at("y")}},
		{"env GIT_DIR=x sh -c 'nice find . GIT_DIR=y -exec sh -c \"git status\" \";\"'", []string{at("x"), at("y")}},
		{"env GIT_DIR=x sh -c 'env GIT_DIR=y sh -c \"git status\"'", []string{at("y")}},
		{"env D=sub find . D=x -exec sh -c 'git -C \"$D\" status' \\;", []string{wd, at("sub"), at("x")}},
		{"export D=sub; env E=z find . D=x -exec sh -c 'git -C \"$D/$E\" status' \\;", []string{at("sub"), at("sub", "z"), at("x", "z")}},
		{"env D=sub S='git -C $D status' find . D=x -exec sh -c 'eval \"$S\"' \\;", []string{at("sub"), at("x")}},
		{"export S='git -C \"$D\" status'; env D=sub find . D=x -exec sh -c 'eval \"$S\"' \\;", []string{wd, at("sub"), at("x")}},
		// watch hands its words to a shell as a line, whose own variables that shell expands before the env in it gives one another value.
		{"export D=sub; nice watch env D=x sh -c '\"git -C $D status\"'; D=y", []string{at("sub"), at("x"), at("y")}},
		{"env GIT_INDEX_FILE=i find . GIT_INDEX_FILE=k -exec git status \\;", []string{at("i"), at("k")}},
		{"export GIT_INDEX_FILE=i; exec -a GIT_INDEX_FILE=k nice git status", []string{at("i"), at("k")}},
		{"env GIT_INDEX_FILE=i sh -c 'xargs -n 1 sudo -p GIT_INDEX_FILE=k git status'", []string{at("i"), at("k")}},
		{"env GIT_INDEX_FILE=i sh -c 'nice env GIT_INDEX_FILE=k git status'", []string{at("k")}},
		// A script that runs itself with other variables, which only the context it is read in gives them.
		{`D=.; E=.; X='git -C "$D" status; D="$E" sh -c "$X"'; D=a E=b sh -c "$X"; D=.; E=.`, []string{wd, at("a"), at("b")}},
		// A script runs where its own call does, not where a context read before it did.
		{"cd a; A=1 sh -c 'true'; cd ../b; sh -c 'git -C x status'", []string{at("b", "x")}},
		// The string env -S splits into the command it runs, attached or in the next word.
		{"env -S'git -C sub status'", []string{at("sub")}},
		{"env -S 'git -C sub status'", []string{at("sub")}},
		{"env -iS 'git -C sub status'", []string{at("sub")}},
		{"env --split-string 'git -C sub status'", []string{at("sub")}},
		{"env --sp='git -C sub status'", []string{at("sub")}},
		{"env -u X -S 'git -C sub status'", []string{at("sub")}},
		{"env --un X --split-string 'git -C sub status'", []string{at("sub")}},
		// The words after it, which env passes on as they are.
		{"env -S 'sh -c' 'cd sub && git -C x status'", []string{at("sub", "x")}},
		{"env -S 'arch -arm64 env' -S'sh -c '\\''cd sub && git -C x status'\\'''", []string{at("sub", "x")}},
		{"env -S env -S env -S 'git -C sub status'", []string{at("sub")}},
		{"env -S 'env -u sh GIT_DIR=x env' -S 'nice env' -S 'git status'", []string{at("x")}},
	} {
		read := Read(c.command, wd, nil)
		if dirs := slices.Compact(slices.Sorted(slices.Values(read.GitDirs))); len(read.GitCalls) == 0 || !slices.Equal(dirs, slices.Sorted(slices.Values(c.dirs))) {
			t.Errorf("Read(%q) git dirs %q, calls %+v; want %q", c.command, read.GitDirs, read.GitCalls, c.dirs)
		}
	}
}

// The prefix assignments a call hands its scripts are expanded for them on a copy of the variables: one that assigns, as $((n+=1)) does, changes nothing the rest of the command is read with, and a prefix assignment is expanded for a call only where its git calls read it.
func TestReadScriptVariablesLeaveTheCommandAsItWas(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	up := fspath.Abs(wd, "../../..")
	for _, command := range []string{
		`n=0; A=$((n+=1)) true; d=(a ../../.. a ../../.. a); git -C "${d[$n]}" status`,
		`n=0; A=$((n+=1)) sh -c true; d=(a ../../.. a ../../.. a); git -C "${d[$n]}" status`,
		`n=0; A=$((n+=1)) sh -c 'git status'; d=(a ../../.. a ../../.. a); git -C "${d[$n]}" status`,
		`n=0; GIT_PAGER=$((n+=1)) git log -1; d=(a ../../.. a ../../.. a); git -C "${d[$n]}" status`,
	} {
		read := Read(command, wd, nil)
		if !slices.ContainsFunc(read.GitCalls, func(c GitCall) bool { return c.Dir == up }) {
			t.Errorf("Read(%q) git calls %+v, want one in %s", command, read.GitCalls, up)
		}
	}
	// The script still sees what its call's prefix gives it.
	if read := Read("n=0; GIT_DIR=g$((n+=1)) sh -c 'git status'", wd, nil); !slices.Contains(read.GitDirs, filepath.Join(wd, "g1")) {
		t.Errorf("a script's GIT_DIR from its call's prefix: git dirs %q, want %s", read.GitDirs, filepath.Join(wd, "g1"))
	}
	// Past maxScriptEnvBytes, what the scripts get is unread, so the command is opaque.
	padded := func(calls int) string {
		return "x=" + strings.Repeat("a", maxVarBytes) + "; " + strings.Repeat("A="+strings.Repeat("$x", MaxWordParams)+" sh -c true; ", calls)
	}
	within := maxScriptEnvBytes / (maxVarBytes * MaxWordParams)
	if read := Read(padded(within), wd, nil); read.Opaque != "" {
		t.Errorf("%d calls handing their scripts %d bytes each: opaque %q", within, maxVarBytes*MaxWordParams, read.Opaque)
	}
	if read := Read(padded(within+1), wd, nil); read.Opaque != "the variables it hands its scripts are longer than piko reads" {
		t.Errorf("%d calls handing their scripts %d bytes each: opaque %q", within+1, maxVarBytes*MaxWordParams, read.Opaque)
	}
}

// A script is read with the words before the first that names a shell, and a line an attached env -S string gives with the words after it unquoted, before anything a closer reading of the words adds, which takes nothing from their caps.
func TestReadKeepsItsOwnReadingFirst(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	for _, c := range []struct {
		command string
		first   []string
	}{
		{"env GIT_DIR=x env -u sh GIT_DIR=y sh -c 'git status'", []string{"", "x", "y"}},
		{"env -u sh GIT_DIR=y sh -c 'git status'", []string{"", "y"}},
		{"env GIT_DIR=x sh -c 'watch env GIT_DIR=y sh -c \"git status\"'", []string{"", "x"}},
	} {
		var got []string
		for _, call := range Read(c.command, wd, nil).GitCalls {
			if call.Sub == "status" {
				dir, _ := filepath.Rel(wd, call.GitDir)
				got = append(got, strings.TrimSuffix(dir, "."))
			}
		}
		if got = slices.Compact(got); len(got) < len(c.first) || !slices.Equal(got[:len(c.first)], c.first) {
			t.Errorf("Read(%q) reads git status with GIT_DIR %q, want %q first", c.command, got, c.first)
		}
	}
}

// What piko reads a command further for, as what moves a script, config only known as the command runs, git run by watch and the command env -S splits, adds to its reading and takes nothing from it: with other words in their place, which piko reads no further, the command names the same words in the same order, and moves to the same directories first.
func TestReadFurtherTakesNothing(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	const script, last = `'cd "$D/../.agents"; rm settings.json'`, `; env D=sub sh -c 'cd "$D/../.agents"; rm settings.json'`
	// Two of these run past maxPathFields in contexts.
	const block = "'mkdir -p {1..60}/{1..40}'"
	x := "x=" + strings.Repeat("a", maxVarBytes) + "; "
	var unset, spending, slots strings.Builder
	for i := range maxSourceContexts {
		fmt.Fprintf(&unset, "GIT_CONFIG_VALUE_%d=''; ", i)
		fmt.Fprintf(&spending, "GIT_CONFIG_VALUE_%d=$U sh -c %s; ", i, block)
		fmt.Fprintf(&slots, "GIT_CONFIG_VALUE_%d=$U sh -c %s; ", i, script)
	}
	for _, c := range []struct{ command, further, other string }{
		{"env -C a sh -c " + block + "; env -C a bash -c " + block + last, "-C", "-u"},
		{"env -C a sh -c " + script + "; env -C a bash -c " + script + "; env -C a zsh -c " + script + "; env -C a dash -c " + script + last, "-C", "-u"},
		{"X=" + script + `; A=1 sh -c 'env -C a sh -c "$X"; env -C a bash -c "$X"; env -C a zsh -c "$X"; env -C a dash -c "$X"; env D=sub sh -c "$X"'`, "-C", "-u"},
		{unset.String() + spending.String() + "true" + last, "GIT_CONFIG", "OTHER"},
		{unset.String() + slots.String() + "true" + last, "GIT_CONFIG", "OTHER"},
		{"GIT_CONFIG_VALUE_0=$U; sh -c " + block + "; env A=1 sh -c " + block + last, "GIT_CONFIG", "OTHER"},
		{x + "A=1 sh -c '" + strings.Repeat("GIT_CONFIG_VALUE_0=$x git status; ", 600) + "'" + last, "GIT_CONFIG", "OTHER"},
		{x + "A=1 sh -c '" + strings.Repeat("GIT_DIR=$x watch git status; ", 600) + "'" + last, "watch", "other"},
		{"n=0; GIT_CONFIG_VALUE_0=$((n+=1)) git status; rm $n", "GIT_CONFIG", "OTHER"},
		{"n=0; GIT_DIR=$((n+=1)) watch git status; rm $n", "watch", "other"},
		{x + strings.Repeat("A=$x env -S true; ", 300) + "D=sub sh -c " + script + "; D=.", "-S", "-u"},
		{x + strings.Repeat("GIT_CONFIG_VALUE_0=$x git status; ", 300) + "D=sub sh -c " + script + "; D=.", "GIT_CONFIG", "OTHER"},
		{"env D=sub sh -c " + script + "; env -S 'sh -c \"cd /d0; cd /d1; cd /d2; cd /d3; cd /d4; cd /d5; cd /d6\"'", "-S", "-u"},
	} {
		other := strings.NewReplacer(c.further, c.other)
		got, want := Read(c.command, wd, nil), Read(other.Replace(c.command), wd, nil)
		for i, name := range got.Named {
			got.Named[i] = other.Replace(name)
		}
		if len(got.Named) < len(want.Named) || !slices.Equal(got.Named[:len(want.Named)], want.Named) {
			t.Errorf("Read(%.200q) names other words than with %s for %s", c.command, c.other, c.further)
		}
		if len(got.Dirs) < len(want.Dirs) || !slices.Equal(got.Dirs[:len(want.Dirs)], want.Dirs) {
			t.Errorf("Read(%.200q): dirs %q, want %q first, as with %s for %s", c.command, got.Dirs, want.Dirs, c.other, c.further)
		}
		if strings.Contains(c.command, "$D") && !slices.Contains(want.Dirs, filepath.Join(wd, ".agents")) {
			t.Errorf("Read(%.200q) with %s for %s: dirs %q, want %s among them", c.command, c.other, c.further, want.Dirs, filepath.Join(wd, ".agents"))
		}
	}
}

// GitDirs reads a GIT_DIR, GIT_WORK_TREE, GIT_COMMON_DIR or GIT_INDEX_FILE the shell inherits where git reads it, as it reads one the command sets, which wins, and GIT_DIR and GIT_WORK_TREE from where the command runs too. Nothing the command does to clear one counts: an unset can be redefined or fail, and the text can't show which env runs. The git call itself holds only what the command sets.
func TestReadGitDirsReadInheritedVariablesWhereGitDoes(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	at := func(p ...string) string { return filepath.Join(append([]string{wd}, p...)...) }
	up := func(p string) string { return filepath.Join(filepath.Dir(wd), p) }
	gitRepository(t, at(".git"))
	dir := map[string]string{"GIT_DIR": "../.g"}
	for _, c := range []struct {
		inherited map[string]string
		command   string
		dirs      []string
	}{
		{map[string]string{"GIT_DIR": "../.g", "GIT_WORK_TREE": "../tree"}, "git -C sub status", []string{at("sub"), up(".g"), up("tree"), at(".g"), at("tree")}},
		{dir, "GIT_DIR=.h git -C sub status", []string{at("sub"), up(".g"), at(".h"), at("sub", ".h")}},
		{map[string]string{"GIT_INDEX_FILE": "idx"}, "git -C sub status", []string{at("sub"), at("sub", "idx"), at("idx")}},
		{map[string]string{"GIT_COMMON_DIR": "../c", "GIT_DIR": at(".git")}, "git -C sub status", []string{at("sub"), at(".git"), at("c")}},
		{dir, "env -u GIT_DIR git -C sub status", []string{at("sub"), up(".g"), at(".g")}},
		{dir, "env -i PATH=/bin git -C sub status", []string{at("sub"), up(".g"), at(".g")}},
		{dir, "unset GIT_DIR; git -C sub status", []string{at("sub"), up(".g"), at(".g")}},
		{dir, "unset() { :; }; unset GIT_DIR; git -C sub status", []string{at("sub"), up(".g"), at(".g")}},
	} {
		for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE"} {
			t.Setenv(name, c.inherited[name])
		}
		read := Read(c.command, wd, nil)
		if !slices.Equal(read.GitDirs, c.dirs) || len(read.GitCalls) != 1 {
			t.Errorf("Read(%q) inheriting %v: git dirs %q from %d git calls, want %q from one", c.command, c.inherited, read.GitDirs, len(read.GitCalls), c.dirs)
			continue
		}
		if call := read.GitCalls[0]; c.command == "git -C sub status" && (call.GitDir != "" || call.WorkTree != "" || call.CommonDirs != nil || call.IndexFile != "") {
			t.Errorf("Read(%q) inheriting %v: git call %+v holds what the shell inherits", c.command, c.inherited, call)
		}
	}
}

// GitDirs holds the repository, working tree, common directory and index git itself reports for a command run in a linked worktree under the main checkout, from a subdirectory of it.
func TestReadGitDirsHoldWhatGitReports(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and reads commands as bash")
	}
	isolate(t)
	var environ []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			environ = append(environ, kv)
		}
	}
	environ = append(environ, "GIT_CONFIG_NOSYSTEM=1")
	run := func(dir, script string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
		cmd.Dir, cmd.Env = dir, environ
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", script, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	checkout := fspath.Canonicalize(t.TempDir())
	wt := filepath.Join(checkout, ".agents", "worktrees", "foo")
	run(checkout, "git init -q && git -c user.name=t -c user.email=t@t commit -q --allow-empty -m init && git worktree add -q -b foo .agents/worktrees/foo")
	if err := os.MkdirAll(filepath.Join(wt, "a", "b", "c"), 0o755); err != nil {
		t.Fatal(err)
	}
	// git checks a relative GIT_COMMON_DIR from where it starts while it looks for its repository, then reads it from its working tree's root.
	run(wt, "git init -q --bare a/b/c/x/.g && git init -q --bare x/.g")
	// git passes over p's .git folder, which holds no repository; s leads into another repository, whose root git finds from where the link leads.
	if err := os.MkdirAll(filepath.Join(wt, "p", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wt, "p", "q"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := fspath.Canonicalize(t.TempDir())
	run(other, "git init -q && mkdir sub")
	symlink(t, filepath.Join(other, "sub"), filepath.Join(wt, "s"))
	// n2's core.worktree is the main checkout.
	run(wt, "git init -q n2 && git -C n2 config core.worktree "+checkout)
	// git passes over n's .git folder too: its objects aren't a folder git can search.
	run(wt, "mkdir -p n/.git/refs n/f && touch n/.git/objects && printf 'ref: refs/heads/main\\n' > n/.git/HEAD")
	// From where s leads, and through it, a path that climbs with .. leaves the folder the link leads to.
	fromOther, err := filepath.Rel(other, checkout)
	if err != nil {
		t.Fatal(err)
	}
	// n3's core.worktree climbs through s to the main checkout: git moves into n3/.git, then into it.
	run(wt, "git init -q n3 && git -C n3 config core.worktree ../../s/../"+fromOther)
	for _, c := range []struct{ command, want string }{
		{"git -C n2 rev-parse --show-toplevel", checkout},
		{"GIT_DIR=n2/.git git rev-parse --show-toplevel", checkout},
		{"git -C n3 rev-parse --show-toplevel", checkout},
		{"cd n3 && git rev-parse --show-toplevel", checkout},
		{"GIT_DIR=n3/.git git rev-parse --show-toplevel", checkout},
		{"GIT_DIR=../" + fromOther + "/.git git -C s rev-parse --absolute-git-dir", filepath.Join(checkout, ".git")},
		{"GIT_DIR=s/../" + fromOther + "/.git git rev-parse --absolute-git-dir", filepath.Join(checkout, ".git")},
		{"GIT_INDEX_FILE=../idx git -C n/f rev-parse --path-format=absolute --git-path index", filepath.Join(checkout, ".agents", "worktrees", "idx")},
		{"GIT_INDEX_FILE=../idx git -C p/q rev-parse --path-format=absolute --git-path index", filepath.Join(checkout, ".agents", "worktrees", "idx")},
		{"GIT_INDEX_FILE=idx git -C s rev-parse --path-format=absolute --git-path index", filepath.Join(other, "idx")},
		{"GIT_DIR=../../../../../../.git git -C a/b/c rev-parse --absolute-git-dir", filepath.Join(checkout, ".git")},
		{"GIT_DIR=../../../../../../.git GIT_WORK_TREE=../../../../../.. git -C a/b/c rev-parse --show-toplevel", checkout},
		{"GIT_COMMON_DIR=x/.g git -C a/b/c rev-parse --path-format=absolute --git-common-dir", filepath.Join(wt, "x", ".g")},
		{"GIT_INDEX_FILE=../../../idx git -C a/b/c rev-parse --path-format=absolute --git-path index", filepath.Join(checkout, "idx")},
	} {
		if got := fspath.CanonicalizeAncestor(run(wt, c.command)); got != c.want {
			t.Fatalf("%s: git reports %s, want %s", c.command, got, c.want)
		}
		read := Read(c.command, wt, nil)
		if !slices.ContainsFunc(read.GitDirs, func(dir string) bool { return fspath.CanonicalizeAncestor(dir) == c.want }) {
			t.Errorf("Read(%q) git dirs %q, want them to hold %s", c.command, read.GitDirs, c.want)
		}
	}
}

// Named holds each word a command's paths may be, its redirections' targets too; Globs the patterns among them, and Programs which entries a call only runs, when its name stays one word.
func TestReadNamesPaths(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	for _, name := range []string{"a.go", "b.go"} {
		if err := os.WriteFile(filepath.Join(wd, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		command      string
		named, globs []string
		programs     []int
	}{
		{"echo hi > out.txt", []string{"echo", "hi", "out.txt"}, nil, []int{0}},
		{"ls *.go", []string{"ls", "a.go", "b.go"}, []string{"*.go"}, []int{0}},
		{"./bin/tool --out=x.json && /usr/bin/sort -o sorted names", []string{"./bin/tool", "--out=x.json", "/usr/bin/sort", "-o", "sorted", "names"}, nil, []int{0, 2}},
		{"{tee,.mcp.json} x", []string{"tee", ".mcp.json", "x"}, nil, nil},
	} {
		got := Read(c.command, wd, nil)
		if !slices.Equal(got.Named, c.named) || !slices.Equal(got.Globs, c.globs) || !slices.Equal(got.Programs, c.programs) {
			t.Errorf("Read(%q): named %q, globs %q, programs %v; want %q, %q, %v", c.command, got.Named, got.Globs, got.Programs, c.named, c.globs, c.programs)
		}
	}
}

// gitRepository makes dir the smallest folder git takes for a repository: a HEAD naming a branch, and objects and refs.
func gitRepository(t *testing.T, dir string) {
	t.Helper()
	for _, sub := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// symlink links newname to oldname, or skips the test where the runner can't make links, as on Windows without the privilege.
func symlink(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		t.Skipf("can't make a symbolic link: %v", err)
	}
}

func sameCall(a, b GitCall) bool {
	return a.Dir == b.Dir && a.GitDir == b.GitDir && slices.Equal(a.CommonDirs, b.CommonDirs) && a.Unknown == b.Unknown && a.Computed == b.Computed &&
		a.Cwd == b.Cwd && slices.Equal(a.Config, b.Config) && a.WorkTree == b.WorkTree && a.IndexFile == b.IndexFile && a.Sub == b.Sub && slices.Equal(a.Args, b.Args) &&
		a.MovedBy == b.MovedBy && a.ShellAlias == b.ShellAlias
}

// A script a cap leaves unread makes the command opaque when its text may run git elsewhere, however it spells git or builds what it runs: past maxShellSources, each of these runs git in the parent folder, and is opaque.
func TestReadUnreadScriptsThatMayRunGit(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	var scripts strings.Builder
	for i := range maxShellSources {
		fmt.Fprintf(&scripts, "sh -c 'true %d'; ", i)
	}
	for _, script := range []string{
		`g""it --git-dir=../.git rev-parse --absolute-git-dir`,
		`g""it --work-tree=.. rev-parse --show-toplevel`,
		`env "GIT_DI""R=../.git" g""it rev-parse --absolute-git-dir`,
		`y=DIR; export "GIT_$y=../.git"; g""it rev-parse --absolute-git-dir`,
		`eval "$(printf %s g i t) --git-dir=../.git rev-parse --absolute-git-dir"`,
		`$(echo g""it) --git-dir=../.git rev-parse --absolute-git-dir`,
		`f() { "$@"; }; f g""it --git-dir=../.git rev-parse --absolute-git-dir`,
		`printf -v "GIT_""DIR" %s ../.git; export "GIT_""DIR"; g""it rev-parse --absolute-git-dir`,
		`x=GIT_; export ${x}DIR=../.git; g""it rev-parse --absolute-git-dir`,
	} {
		command := scripts.String() + "sh -c '" + strings.ReplaceAll(script, "'", `'\''`) + "'"
		if got := Read(command, wd, nil); got.Opaque != scriptsReason {
			t.Errorf("Read(%q past the cap): opaque %q, want %q", script, got.Opaque, scriptsReason)
		}
	}
	var npm strings.Builder
	npm.WriteString("git status; ")
	for i := range maxShellSources + 1 {
		fmt.Fprintf(&npm, "bash -c 'npm test --prefix p%d'; ", i)
	}
	if got := Read(npm.String(), wd, nil); got.Opaque != "" {
		t.Errorf("17 scripts running npm test: opaque %q", got.Opaque)
	}
	for text, want := range map[string]bool{
		`eval "$x"`: true, `source ./env.sh`: true, `. ./env.sh`: true, `command . ./env.sh`: true, `"$@"`: true, `$*`: true, `${@}`: true,
		`$cmd --x`: true, "`echo ls` -la": true, `$(echo ls)`: true, `"g"it log`: true, `gi\t log`: true, `cd ..`: true, `make --git-dir=x`: true,
		`npm test --prefix p1`: false, `make`: false, `ls -la`: false, `cp x .`: false, `echo a.b`: false, `npm run eval-tests`: false,
	} {
		if got := mayRunGitElsewhere(text); got != want {
			t.Errorf("mayRunGitElsewhere(%q) = %v, want %v", text, got, want)
		}
	}
}

// The config files one command's git calls read for their working trees count against maxCommandConfigBytes, each once however many calls read it; a git call past it is opaque, naming the file.
func TestReadCapsConfigBytes(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	// Each config sets core.worktree, then runs to 40 MiB of zeros, which git rejects; piko reads on past them.
	for i := range 4 {
		repo := filepath.Join(wd, fmt.Sprintf("r%d", i))
		gitRepository(t, filepath.Join(repo, ".git"))
		config := filepath.Join(repo, ".git", "config")
		if err := os.WriteFile(config, []byte(fmt.Sprintf("[core]\n\tworktree = %s/tree%d\n", wd, i)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(config, 40<<20); err != nil {
			t.Fatal(err)
		}
	}
	// 302 git calls on three 40 MiB configs stay within the total only when each config counts once, which bounds what the command reads at 120 MiB.
	within := strings.Repeat("git -C r0 status; ", 300) + "git -C r1 status; git -C r2 status"
	if got := Read(within, wd, nil); got.Opaque != "" || !slices.Contains(got.GitDirs, filepath.Join(wd, "tree2")) {
		t.Errorf("three configs read by 302 git calls: opaque %q, git dirs %q", got.Opaque, got.GitDirs)
	}
	// The config of each other repository a call may use counts apart.
	apart := "env GIT_DIR=r0/.git env GIT_DIR=r1/.git env GIT_DIR=r2/.git env GIT_DIR=. nice git status; git -C r1 status; git -C r2 status; git -C r3 status"
	if got := Read(apart, wd, nil); got.Opaque != "" || !slices.Contains(got.GitDirs, filepath.Join(wd, "tree0")) || !slices.Contains(got.GitDirs, filepath.Join(wd, "tree3")) {
		t.Errorf("three configs read apart from three others: opaque %q, git dirs %q", got.Opaque, got.GitDirs)
	}
	past := within + "; git -C r3 status"
	want := "reading " + filepath.Join(wd, "r3", ".git", "config") + " takes piko past the config it reads for one command"
	for _, command := range []string{past, "env GIT_DIR=r0/.git env GIT_DIR=r1/.git env GIT_DIR=r2/.git env GIT_DIR=. nice git status; " + past} {
		if got := Read(command, wd, nil); got.Opaque != want || !got.UnreadConfig {
			t.Errorf("Read(%.80q), with a fourth config: opaque %q, unread config %v; want %q", command, got.Opaque, got.UnreadConfig, want)
		}
	}
}

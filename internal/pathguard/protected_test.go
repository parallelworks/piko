package pathguard

import (
	"fmt"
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
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
)

// Running a program leaves it as it was, so only what the command does beyond
// that counts: its arguments, redirects, and words that split into more than one.
func TestRunningAProgramIsNotAConfigEdit(t *testing.T) {
	testhome.Set(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	const script = "~/.agents/skills/a/scripts/run"
	for command, want := range map[string]bool{
		script + " context --target packages/web 2>&1 | sed -n '120,400p'": false,
		"$HOME/.agents/skills/a/scripts/run":                               false,
		`"$HOME/.agents/skills/a/scripts/run" --flag`:                      false,
		".agents/skills/a/scripts/run":                                     false,
		"./.agents/skills/a/scripts/run":                                   false,
		"cd sub && ../.agents/skills/a/scripts/run":                        false,
		"git status; " + script + "; git log":                              false,
		// Named again, or told what to change, it is more than run.
		script + " " + script:                            true,
		script + " ~/.agents/settings.json":              true,
		script + " --output=.mcp.json":                   true,
		script + " -o.mcp.json":                          true,
		script + " > ~/.agents/settings.json":            true,
		script + " 2> .mcp.json":                         true,
		script + "; echo x > .mcp.json":                  true,
		"cat notes.txt | " + script + " | tee .mcp.json": true,
		// A word that becomes several runs the first with the rest as arguments.
		"echo x | {tee,.mcp.json}":                                     true,
		"echo x | {tee,.agents/settings.json}":                         true,
		"echo x | .mcp.json{,}":                                        true,
		"x='tee .mcp.json'; echo y | $x":                               true,
		"shopt -s expand_aliases\nalias c='tee .mcp.json'\necho x | c": true,
		// A glob may match several the same way.
		".agen?s/skills/a/scripts/run":  true,
		"~/.agen*/skills/a/scripts/run": true,
		// Handed to something else, it still confirms.
		"bash " + script:                    true,
		"sh .agents/skills/a/scripts/run":   true,
		"python3 ~/.agents/skills/a/run.py": true,
		"source " + script:                  true,
		"env " + script:                     true,
		"cd ~/.agents && ls":                true,
	} {
		if got := NamesProtectedConfig(command, ws, ws, nil) != ""; got != want {
			t.Errorf("NamesProtectedConfig(%q) names config = %v, want %v", command, got, want)
		}
	}
	// The same holds for repository metadata.
	if err := os.Mkdir(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := NamesProtectedConfig(".git/hooks/pre-commit", ws, ws, nil); got != "" {
		t.Errorf("running a hook: %q", got)
	}
	if got := NamesProtectedConfig("echo x > .git/hooks/pre-commit", ws, ws, nil); got != ProtectedMetadataReason {
		t.Errorf("writing a hook: %q", got)
	}
}

// Inline code is read as text, so a path in it may be a string the code only
// compares; the same path named as a word of the command is read as any other.
func TestInlineCodeOnlyNamesConfig(t *testing.T) {
	testhome.Set(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]string{
		`python3 -c 'print(p.endswith(".git"))'`:         ProtectedMetadataCodeReason,
		`python3 -c "open('.mcp.json','w').write('{}')"`: ProtectedConfigCodeReason,
		`perl -e 'open(F, ">.mcp.json")'`:                ProtectedConfigCodeReason,
		`bash -c "python3 -c 'print(\".git\")'"`:         ProtectedMetadataCodeReason,
		`python3 -c 'print(1)'`:                          "",
		`python3 -c 'print(1)' .mcp.json`:                ProtectedConfigReason,
		"python3 ~/.agents/skills/a/run.py":              protectedConfigScriptReason,
		`python3 -c 'print(1)' > .git/config`:            ProtectedMetadataReason,
		"perl -pi -e s/a/b/ .mcp.json":                   ProtectedConfigReason,
		"sed -i s/a/b/ .git/config":                      ProtectedMetadataReason,
		// A word of the command decides, whichever path the code names.
		`python3 -c 'print(".mcp.json")'; echo x > .git/config`: ProtectedMetadataReason,
		`python3 -c 'print(".git")'; echo x > .mcp.json`:        ProtectedConfigReason,
		// A word the guard can't read could name anything, so the code can't answer for it.
		`python3 -c 'print(".git")'; echo x > notes${x@Q}.txt`: UncheckedPathsReason,
	} {
		if got := NamesProtectedConfig(command, ws, ws, nil); got != want {
			t.Errorf("NamesProtectedConfig(%q) = %q, want %q", command, got, want)
		}
	}
}

// Moving a folder holding the user's settings moves them through a link too, as
// when the settings folder is a link into a dotfiles repository.
func TestRemoteTurnCantReplaceALinkedSettingsHolder(t *testing.T) {
	home := testhome.Set(t)
	ws := t.TempDir()
	codeFile, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	dotfiles := filepath.Join(home, "dotfiles", "pw")
	if err := os.MkdirAll(dotfiles, 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Dir(filepath.Dir(codeFile))
	if err := os.MkdirAll(config, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfiles, filepath.Dir(codeFile)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, command := range []string{
		"mv " + config + " " + filepath.Join(home, "config.bak"),
		"mkdir -p evil/pw && echo x > evil/pw/code.json && mv evil " + config,
		"mv " + filepath.Join(home, "dotfiles") + " " + filepath.Join(home, "dotfiles.bak"),
	} {
		v := permissions.ValidateBashCommandInDir(command, permissions.ModeBypass, ws, ws)
		if !ChangesUserSettings(v, command, ws, ws, nil) {
			t.Errorf("ChangesUserSettings(%q) = false, want true", command)
		}
	}
}

// A glob names config the way bash expands it: what it matches on disk, and
// never a dotfile through a wildcard that doesn't start with a dot.
func TestGlobsNameConfigAsBashExpandsThem(t *testing.T) {
	testhome.Set(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, ".mcp.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(ws, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]bool{
		"echo x > .mcp.js?n":                       true,
		"echo x > .agen?s/settings.json":           true,
		"echo x > .m*":                             true,
		"rm .*.json":                               true,
		"echo x > .mcp.js[!x]n":                    true,
		"echo x > .agen[[:lower:]]s/settings.json": true,
		"echo x > *.json":                          false,
		// Unlike bash, the parser's globbing lets ? and a bracket match a
		// leading dot; that only asks for a confirmation bash wouldn't need.
		"echo x > ?mcp.json":   true,
		"echo x > [.]mcp.json": true,
		"echo x > notes.txt":   false,
		"echo x > {a,b}.json":  false,
		// dotglob, which GLOBIGNORE also turns on, lets a wildcard match a leading dot.
		"shopt -s dotglob; echo x | tee *.json": true,
		"GLOBIGNORE=x; echo x | tee *.json":     true,
	} {
		if got := NamesProtectedConfig(command, ws, ws, nil) != ""; got != want {
			t.Errorf("NamesProtectedConfig(%q) names config = %v, want %v", command, got, want)
		}
	}
}

// A command naming more paths than the guard reads asks for confirmation with
// that reason, not as a config edit, and stays cheap however many groups multiply.
func TestBraceExpansionIsBounded(t *testing.T) {
	testhome.Set(t)
	ws := t.TempDir()
	start := time.Now()
	if got := NamesProtectedConfig("echo "+strings.Repeat("{a,b}", 40), ws, ws, nil); got != UncheckedPathsReason {
		t.Fatalf("an expansion past the cap: %q, want %q", got, UncheckedPathsReason)
	}
	if got := NamesProtectedConfig("echo "+strings.Repeat("{", 200000), ws, ws, nil); got != UncheckedPathsReason {
		t.Fatalf("a word with too many braces to split: %q, want %q", got, UncheckedPathsReason)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %s", took)
	}
	// Copying the word once per group for each expansion would allocate gigabytes at the most groups a word may hold.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := NamesProtectedConfig("echo "+strings.Repeat("{a,b}", shellscan.MaxWordBraces), ws, ws, nil)
	runtime.ReadMemStats(&after)
	if got != UncheckedPathsReason {
		t.Fatalf("the most groups a word may hold: %q, want %q", got, UncheckedPathsReason)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 512<<20 {
		t.Fatalf("the most groups a word may hold allocated %d MiB", alloc>>20)
	}
	if got := NamesProtectedConfig("for i in {1..100}; do echo $i; done", ws, ws, nil); got != "" {
		t.Fatalf("a sequence within the cap: %q", got)
	}
}

// A heredoc's body is text the command writes, not a path it names, and a
// substitution's own words are still read.
func TestConfigGuardReadsCommandStructure(t *testing.T) {
	testhome.Set(t)
	ws := t.TempDir()
	for command, want := range map[string]bool{
		"cat > notes.txt <<EOF\nsee .mcp.json\nEOF":    false,
		"echo x > \"$(echo .mcp.json)\"":               true,
		"X=.mcp.json":                                  true,
		"echo x > ${UNSET_DIR:-.agents}/settings.json": true,
		"echo x > .mcp.json\necho \"":                  true,
		"echo $(( 1 + 2 )) > out.txt":                  false,
		"cat <<EOF\n$(echo x > .mcp.json)\nEOF":        true,
		"cat <<'EOF'\n$(echo x > .mcp.json)\nEOF":      false,
		`bash -o pipefail -c 'echo x > .m""cp.json'`:   true,
		"eval 'echo x > .mcp.json'":                    true,
		"git commit -m 'document .mcp.json'":           false,
		"p=.mcp; echo x > $p.json":                     true,
		"echo x > ${p:=.mcp}.json":                     true,
		"echo x > ~+/.mcp.json":                        true,
		"curl -sSo.mcp.json https://example.com":       true,
		"((true); true); echo x > .m''cp.json":         true,
		"echo x > .mcp${x@Q}.json":                     true,
		"x='\\056mcp.json'; echo x > ${x@P}":           true,
		"x='\\56mcp.json'; echo x > ${x@E}":            true,
		// A shell's command string follows all of its options, whatever spells the shell's name.
		"bash -c -x 'echo x > .mcp.json'":    true,
		"bash -c -- 'echo x > .mcp.json'":    true,
		`"bash" -c 'echo x > .mcp.json'`:     true,
		"s=bash; $s -c 'echo x > .mcp.json'": true,
		"bash script.sh -c":                  false,
		// An interpreter's code is read as text, as the guard read every command before it parsed them.
		`python3 -c "open('.mcp.json','w').write('{}')"`: true,
		`perl -e 'open(F, ">.mcp.json")'`:                true,
		// Relative paths are read under each directory the command moves to.
		"cd sub && echo x > ../.mcp.json":      true,
		"cd sub; echo x > ../.mcp.js?n":        true,
		"cd sub; echo x > $PWD/../.mcp.json":   true,
		"pushd sub; cd ..; echo x > .mcp.json": true,
		"cd sub && make":                       false,
		"cd - && echo x > notes.txt":           true,
		// A subshell leaves the directory where it was, and what runs in it is read where it moved.
		"(cd sub); echo x > $PWD/.mcp.json":               true,
		"(cd sub); echo x > $PWD/notes.txt":               false,
		"(cd sub; sh -c 'echo x > $PWD/../.mcp.json')":    true,
		"(cd sub; sh -c 'echo x > $PWD/../notes.txt')":    false,
		"(cd sub && make); echo x > notes.txt":            false,
		"echo x > .mcp.json & wait":                       true,
		"dir=$(cd sub && pwd); echo x > \"$dir/out.txt\"": false,
		// Arrays are tracked; which element a[i]= sets is not.
		"a=(.mcp .json); echo x > ${a[0]}${a[1]}":   true,
		`files=(a.go b.go); gofmt -l "${files[@]}"`: false,
		"a[1]=x": true,
		// A script read in more places than piko reads names no paths its first reading misses.
		"A0=1 sh -c 'ls'; A1=1 sh -c 'ls'; A2=1 sh -c 'ls'; A3=1 sh -c 'ls'; B=1 sh -c 'ls'":                                       false,
		"cd a && sh -c 'make'; cd ../b && sh -c 'make'; cd ../c && sh -c 'make'; cd ../d && sh -c 'make'; cd ../e && sh -c 'make'": false,
	} {
		if got := NamesProtectedConfig(command, ws, ws, nil) != ""; got != want {
			t.Errorf("NamesProtectedConfig(%q) names config = %v, want %v", command, got, want)
		}
	}
}

// A script run inside a subshell that moved names what it does there, whatever cap leaves that call of it unread.
func TestConfigGuardsReadScriptsWhereASubshellMoved(t *testing.T) {
	testhome.Set(t)
	ws := t.TempDir()
	asks := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	asks.SetRules([]permissions.Rule{{Raw: "EditFile(.agents/settings.json)", Source: permissions.SourceUser, Kind: permissions.KindAsk}})
	for _, guard := range []struct {
		name, dir, script string
		answers           func(command string) bool
	}{
		{"NamesProtectedConfig", "sub", "rm $OLDPWD/.mcp.json", func(c string) bool { return NamesProtectedConfig(c, ws, ws, nil) == ProtectedConfigReason }},
		{"namesRuleFile", "sub", "rm $OLDPWD/.agents/settings.json", func(c string) bool { return namesRuleFile(shellscan.Read(c, ws, nil), ws, ws) }},
		{"ChangesUserSettings", "~", "rm $PWD/.config/pw/code.json", func(c string) bool {
			return ChangesUserSettings(permissions.ValidateBashCommandInDir(c, permissions.ModeAcceptEdits, ws, ws), c, ws, ws, nil)
		}},
		{"shellPathAsk", "sub", "cd ../.agents; rm settings.json", func(c string) bool { return shellPathAsk(asks, c, nil, ws, ws) != "" }},
	} {
		call := "bash -c '" + guard.script + "'; "
		split := `env -S "bash -c '` + strings.ReplaceAll(guard.script, "$", `\$`) + `'"; `
		moved := "(cd " + guard.dir + "; " + call + "); "
		// spent has scripts whose readings where they run expand to more than piko reads, all together.
		var places, spent, scripts strings.Builder
		spent.WriteString("x=" + strings.Repeat("a", 4096) + "; s=': " + strings.Repeat(strings.Repeat("$x", 64)+" ", 5) + "'; ")
		for i := range 4 {
			fmt.Fprintf(&places, "A%d=1 %s", i, call)
			fmt.Fprintf(&spent, `B%d=1 sh -c "$s"; `, i)
		}
		for i := range 16 {
			fmt.Fprintf(&scripts, "env -S 'true %d'; ", i)
		}
		for limit, command := range map[string]string{
			"none":                        moved,
			"none, then where it was":     moved + call,
			"places one script is read":   places.String() + moved,
			"what the readings expand to": spent.String() + moved + call,
			"scripts":                     call + scripts.String() + "(cd " + guard.dir + "; " + split + ")",
		} {
			if !guard.answers(command) {
				t.Errorf("%s misses %q at the cap on %s", guard.name, guard.script, limit)
			}
		}
	}
}

// An address names the absolute path after its colon, or the relative one after a socat file address, without the options after a comma.
// A script that names configuration only with the variables its own call gives it is asked about whatever calls before it have piko read further: what moves a script, config only known as the command runs, git run by watch, and the command env -S splits.
func TestConfigGuardReadsAScriptPastOtherCalls(t *testing.T) {
	home := testhome.Set(t)
	ws := t.TempDir()
	const block = "'mkdir -p {1..60}/{1..40}'"
	x := "x=" + strings.Repeat("a", 4096) + "; "
	var unset, spending, slots strings.Builder
	for i := range 4 {
		fmt.Fprintf(&unset, "GIT_CONFIG_VALUE_%d=''; ", i)
		fmt.Fprintf(&spending, "GIT_CONFIG_VALUE_%d=$U sh -c %s; ", i, block)
		fmt.Fprintf(&slots, "GIT_CONFIG_VALUE_%d=$U sh -c SCRIPT; ", i)
	}
	const last = "; env D=DIR sh -c SCRIPT"
	for name, command := range map[string]string{
		"moved scripts that spend the budget": "env -C a sh -c " + block + "; env -C a bash -c " + block + last,
		"the script moved in four shells":     "env -C a sh -c SCRIPT; env -C a bash -c SCRIPT; env -C a zsh -c SCRIPT; env -C a dash -c SCRIPT" + last,
		"the same in a script":                `X=SCRIPT; A=1 sh -c 'env -C a sh -c "$X"; env -C a bash -c "$X"; env -C a zsh -c "$X"; env -C a dash -c "$X"; env D=DIR sh -c "$X"'`,
		"computed config, spending":           unset.String() + spending.String() + "true" + last,
		"computed config in four contexts":    unset.String() + slots.String() + "true" + last,
		"config prefixes in a context":        x + "A=1 sh -c '" + strings.Repeat("GIT_CONFIG_VALUE_0=$x git status; ", 600) + "'" + last,
		"git under watch in a context":        x + "A=1 sh -c '" + strings.Repeat("GIT_DIR=$x watch git status; ", 600) + "'" + last,
		"prefixes of env -S":                  x + strings.Repeat("A=$x env -S true; ", 300) + "D=DIR sh -c SCRIPT; D=.",
		"directories env -S moves to":         "env D=DIR sh -c SCRIPT; env -S 'sh -c \"cd /d0; cd /d1; cd /d2; cd /d3; cd /d4; cd /d5; cd /d6\"'",
	} {
		workspace := strings.NewReplacer("D=DIR", "D=sub", "SCRIPT", `'cd "$D/../.agents"; rm settings.json'`).Replace(command)
		if got := NamesProtectedConfig(workspace, ws, ws, nil); got != ProtectedConfigReason {
			t.Errorf("%s: NamesProtectedConfig = %q, want %q", name, got, ProtectedConfigReason)
		}
		if !namesRuleFile(shellscan.Read(workspace, ws, nil), ws, ws) {
			t.Errorf("%s: names no rule file", name)
		}
		user := strings.NewReplacer("D=DIR", "D="+home, "SCRIPT", `'cd "$D/.config/pw"; rm code.json'`).Replace(command)
		if !ChangesUserSettings(permissions.ValidateBashCommandInDir(user, permissions.ModeAcceptEdits, ws, ws), user, ws, ws, nil) {
			t.Errorf("%s: doesn't change the user's settings", name)
		}
	}
	// A variable a prefix counts up reaches the same count wherever else piko reads that prefix.
	for _, command := range []string{"GIT_CONFIG_VALUE_0=$((n+=1)) git status", "GIT_DIR=$((n+=1)) watch git status"} {
		plain := strings.NewReplacer("GIT_CONFIG", "OTHER", "watch", "other").Replace(command)
		named := shellscan.Read("n=0; "+plain+"; echo $n", ws, nil).Named
		n, err := strconv.Atoi(named[slices.Index(named, "echo")+1])
		if err != nil {
			t.Fatalf("the words of %q: %q", plain, named)
		}
		elements := slices.Repeat([]string{"x"}, n+3)
		elements[n] = "agents/settings.json"
		if got := NamesProtectedConfig("a=("+strings.Join(elements, " ")+"); n=0; "+command+"; rm .${a[n]}", ws, ws, nil); got != ProtectedConfigReason {
			t.Errorf("%q before a path it counts to: NamesProtectedConfig = %q, want %q", command, got, ProtectedConfigReason)
		}
	}
}

func TestOptionValuesReadsAddresses(t *testing.T) {
	for field, want := range map[string]string{
		"UNIX-CONNECT:/run/pw.sock":         "/run/pw.sock",
		"UNIX-CONNECT:/run/pw.sock,retry=3": "/run/pw.sock",
		"UNIX-CONNECT://run/pw.sock":        "//run/pw.sock",
		"unix-connect:pw.sock":              "pw.sock",
		"GOPEN:./pw.sock,retry=3":           "./pw.sock",
		"file:///etc/passwd":                "///etc/passwd",
		"FILE://localhost/etc/passwd":       "/etc/passwd",
		"host:relative/path":                "",
		"HEAD:.mcp.json":                    "",
	} {
		extra := optionValues(field)[1:]
		if (want == "" && len(extra) != 0) || (want != "" && !slices.Contains(extra, want)) {
			t.Errorf("optionValues(%q) adds paths %q, want %q", field, extra, want)
		}
	}
}

// The guard expands in the daemon's own memory, so a command that would expand
// past what it tracks is unchecked rather than expanded.
func TestConfigGuardStaysSmall(t *testing.T) {
	testhome.Set(t)
	ws := t.TempDir()
	for _, command := range []string{
		"x=a" + strings.Repeat("; x=$x$x", 40) + "; echo $x",
		"x=" + strings.Repeat("a", 200) + "; echo ${x//?/${x//?/${x//?/${x//?/$x}}}}",
		"echo " + strings.Repeat("$HOME", shellscan.MaxWordParams+1),
		"x=" + strings.Repeat("a", 4000) + "; echo " + strings.Repeat("{a,b}", 12) + strings.Repeat("$x", shellscan.MaxWordParams),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		got := NamesProtectedConfig(command, ws, ws, nil)
		runtime.ReadMemStats(&after)
		if got != UncheckedPathsReason {
			t.Errorf("NamesProtectedConfig(%.60q) = %q, want %q", command, got, UncheckedPathsReason)
		}
		if took, alloc := time.Since(start), after.TotalAlloc-before.TotalAlloc; took > 5*time.Second || alloc > 256<<20 {
			t.Errorf("NamesProtectedConfig(%.60q) took %s and %d MiB", command, took, alloc>>20)
		}
	}
}

// Globbing never opens a FIFO: opening one blocks until a writer comes.
func TestConfigGuardSkipsFIFOs(t *testing.T) {
	testhome.Set(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := exec.CommandContext(t.Context(), "mkfifo", filepath.Join(ws, "sub", "pipe")).Run(); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan string, 1)
	go func() { done <- NamesProtectedConfig("cat s?b/pipe", ws, ws, nil) }()
	select {
	case got := <-done:
		if got != "" {
			t.Fatalf("a glob over a FIFO: %q", got)
		}
	case <-time.After(5 * time.Second):
		// Release the blocked open so the goroutine ends with the test.
		if f, err := os.OpenFile(filepath.Join(ws, "sub", "pipe"), os.O_WRONLY, 0); err == nil {
			f.Close()
		}
		t.Fatal("globbing blocked on a FIFO")
	}
}

func TestProtectedConfigPath(t *testing.T) {
	home := fspath.Canonicalize(testhome.Set(t))
	ws := t.TempDir()
	root := fspath.Canonicalize(ws)
	for path, want := range map[string]bool{
		filepath.Join(home, ".config", "pw", "code.json"):            true,
		filepath.Join(home, ".config", "agents", "commands", "x.md"): true,
		filepath.Join(home, ".agents", "skills", "a", "SKILL.md"):    true,
		filepath.Join(home, "notes.txt"):                             false,
	} {
		if got := isProtectedConfig(ws, path); got != want {
			t.Errorf("protected config (%s) = %v, want %v", path, got, want)
		}
	}
	nested := filepath.Join(home, ".agents", "proj")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if isProtectedConfig(nested, filepath.Join(nested, "src", "main.go")) || !isProtectedConfig(nested, filepath.Join(nested, ".agents", "settings.json")) {
		t.Fatal("a workspace under ~/.agents must protect only its own config")
	}
	for path, want := range map[string]bool{
		".mcp.json":                      true,
		".agents":                        true,
		".agents/settings.local.json":    true,
		".agents/commands/deploy.md":     true,
		".Agents/settings.local.json":    true,
		".MCP.json":                      true,
		".mcp.json.bak":                  false,
		".agentsx/settings.json":         false,
		"src/.agents/settings.json":      false,
		"../other/.agents/settings.json": false,
	} {
		if got := isProtectedConfig(ws, filepath.Join(root, path)); got != want {
			t.Errorf("protected config (%s) = %v, want %v", path, got, want)
		}
	}

	t.Run("a subdirectory workspace protects what it loads from its ancestors", func(t *testing.T) {
		repo := t.TempDir()
		for _, dir := range []string{".git", "sub"} {
			if err := os.Mkdir(filepath.Join(repo, dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		ws := filepath.Join(repo, "sub")
		root := fspath.Canonicalize(repo)
		for path, want := range map[string]bool{
			".agents/settings.local.json":     true,
			".agents/skills/x/SKILL.md":       true,
			".agents/settings.json":           false,
			".mcp.json":                       false,
			"sub/.agents/settings.local.json": true,
		} {
			if got := isProtectedConfig(ws, filepath.Join(root, path)); got != want {
				t.Errorf("protected config (%s) = %v, want %v", path, got, want)
			}
		}
	})

	t.Run("a symlinked .agents protects the directory it points to", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need privileges on Windows")
		}
		ws := t.TempDir()
		if err := os.Mkdir(filepath.Join(ws, "cfg"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("cfg", filepath.Join(ws, ".agents")); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{".agents/settings.local.json", "cfg/settings.local.json"} {
			resolved, _ := fspath.ResolveSandboxed(ws, path)
			if !isProtectedConfig(ws, resolved) {
				t.Errorf("%s resolved to %s and was not protected", path, resolved)
			}
		}
	})
}

func TestProtectedConfigReasonOffersNoGrantOrRule(t *testing.T) {
	for _, reason := range []string{ProtectedConfigReason, ProtectedMetadataReason, UserSettingsReason, userSettingsCodeReason} {
		if serverapi.ConfirmGrantsDir(reason) || permissions.RuleConfirmReason(reason) {
			t.Fatalf("%q must show three plain rows", reason)
		}
	}
}

func isProtectedConfig(workspace, resolved string) bool {
	reason, _ := ProtectedPathReason(workspace, resolved)
	return reason == ProtectedConfigReason || reason == UserSettingsReason
}

// The session data Claude accounts keep in pw's directory isn't the user's settings, which a web turn can't change, whatever characters the directory's path has.
func TestClaudeSessionDataIsNotTheUsersSettingsWhateverItsPath(t *testing.T) {
	names := []string{"plain", "a[1]"}
	if runtime.GOOS != "windows" {
		names = append(names, `a\b`)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			home := filepath.Join(testhome.Set(t), name)
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
			account := filepath.Join(home, ".config", "pw", "claude-code", "accounts", "work")
			if err := os.MkdirAll(filepath.Join(account, "projects"), 0o700); err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string]string{filepath.Join(account, "projects", "output.txt"): ProtectedConfigReason, filepath.Join(account, "settings.json"): UserSettingsReason} {
				if got, _ := ProtectedPathReason(t.TempDir(), fspath.CanonicalizeAncestor(path)); got != want {
					t.Errorf("a write to %s confirms with %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestRepositoryMetadataIsProtected(t *testing.T) {
	repo := fspath.Canonicalize(t.TempDir())
	if err := os.MkdirAll(filepath.Join(repo, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(repo, "svc")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(repo, ".git", "config"):              ProtectedMetadataReason,
		filepath.Join(repo, ".git", "hooks", "pre-commit"): ProtectedMetadataReason,
		filepath.Join(ws, ".aws", "credentials"):           ProtectedMetadataReason,
		filepath.Join(ws, "main.go"):                       "",
		filepath.Join(ws, ".agents", "settings.json"):      ProtectedConfigReason,
	} {
		if got, _ := ProtectedPathReason(ws, path); got != want {
			t.Errorf("ProtectedPathReason(%s) = %q, want %q", path, got, want)
		}
	}
	if got := NamesProtectedConfig("printf x > ../.git/hooks/pre-commit", ws, ws, nil); got != ProtectedMetadataReason {
		t.Errorf("a shell write into .git = %q, want %q", got, ProtectedMetadataReason)
	}
	if got := NamesProtectedConfig("git commit -m wip", ws, ws, nil); got != "" {
		t.Errorf("git itself writing .git = %q, want nothing to confirm", got)
	}
}

// Any repository's .git is protected, nested or not: git runs what its hooks and config name.
func TestEveryGitDirIsProtected(t *testing.T) {
	ws := fspath.Canonicalize(t.TempDir())
	elsewhere := fspath.Canonicalize(t.TempDir())
	for path, want := range map[string]string{
		filepath.Join(ws, "sub", ".git", "config"):               ProtectedMetadataReason,
		filepath.Join(ws, "a", "b", ".git", "hooks", "pre-push"): ProtectedMetadataReason,
		filepath.Join(ws, "sub", ".git"):                         ProtectedMetadataReason,
		filepath.Join(ws, "sub", ".GIT", "config"):               ProtectedMetadataReason,
		filepath.Join(elsewhere, ".git", "config"):               ProtectedMetadataReason,
		filepath.Join(ws, ".github", "workflows", "ci.yml"):      "",
		filepath.Join(ws, ".gitignore"):                          "",
		filepath.Join(ws, "repo.git", "config"):                  "",
		filepath.Join(ws, "sub", "main.go"):                      "",
	} {
		if got, _ := ProtectedPathReason(ws, path); got != want {
			t.Errorf("ProtectedPathReason(%s) = %q, want %q", path, got, want)
		}
	}
	for command, want := range map[string]string{
		"printf x > sub/.git/config":                          ProtectedMetadataReason,
		"cp hook a/b/.GIT/hooks/pre-commit":                   ProtectedMetadataReason,
		"printf x | tee */.g?t/config":                        ProtectedMetadataReason,
		"ln -s ../evil sub/.git":                              ProtectedMetadataReason,
		"printf x > " + filepath.Join(elsewhere, ".git/HEAD"): ProtectedMetadataReason,
		"bash sub/.git/hooks/pre-commit":                      protectedMetadataScriptReason,
		"printf x > .gitignore":                               "",
		"printf x > .github/workflows/ci.yml":                 "",
		"git commit -m wip":                                   "",
	} {
		if got := NamesProtectedConfig(command, ws, ws, nil); got != want {
			t.Errorf("NamesProtectedConfig(%q) = %q, want %q", command, got, want)
		}
	}
	if got := ChangesProtectedConfig(permissions.ValidateBashCommand("cat sub/.git/config", permissions.ModeAcceptEdits, ws), "cat sub/.git/config", ws, ws, nil); got != "" {
		t.Errorf("reading a nested .git = %q, want nothing to confirm", got)
	}
}

// A variable given in the Bash tool's env asks the question the same assignment written in the command asks, and only that: its value is named as the assignment's is, and it expands in the command's words.
func TestProtectedConfigReadsTheBashToolsEnv(t *testing.T) {
	testhome.Set(t)
	ws := fspath.Canonicalize(t.TempDir())
	for _, c := range []struct {
		text, command string
		env           map[string]string
		// want is what the written form asks.
		want string
	}{
		{"GIT_DIR=sub/.git git commit -m wip", "git commit -m wip", map[string]string{"GIT_DIR": "sub/.git"}, ProtectedMetadataReason},
		{"GIT_WORK_TREE=sub/.git git checkout -- .", "git checkout -- .", map[string]string{"GIT_WORK_TREE": "sub/.git"}, ProtectedMetadataReason},
		{"GIT_COMMON_DIR=sub/.git git commit -m wip", "git commit -m wip", map[string]string{"GIT_COMMON_DIR": "sub/.git"}, ProtectedMetadataReason},
		{"GIT_INDEX_FILE=.git/index.alt git add .", "git add .", map[string]string{"GIT_INDEX_FILE": ".git/index.alt"}, ProtectedMetadataReason},
		{"GIT_OBJECT_DIRECTORY=sub/.git/objects git add .", "git add .", map[string]string{"GIT_OBJECT_DIRECTORY": "sub/.git/objects"}, ProtectedMetadataReason},
		{"OUT=.git/hooks/pre-commit make", "make", map[string]string{"OUT": ".git/hooks/pre-commit"}, ProtectedMetadataReason},
		{"CFG=.agents/settings.json make", "make", map[string]string{"CFG": ".agents/settings.json"}, ProtectedConfigReason},
		{"D=sub/.git/hooks; printf x > $D/pre-commit", "printf x > $D/pre-commit", map[string]string{"D": "sub/.git/hooks"}, ProtectedMetadataReason},
		{"LANG=C make", "make", map[string]string{"LANG": "C"}, ""},
		{"FLAGS=--fast make", "make", map[string]string{"FLAGS": "--fast"}, ""},
		{"PATH=/usr/local/bin:/usr/bin make", "make", map[string]string{"PATH": "/usr/local/bin:/usr/bin"}, ""},
		// A variable an inspection may not set makes it more than one, as written ahead of it.
		{"OUT=.mcp.json cat notes.txt", "cat notes.txt", map[string]string{"OUT": ".mcp.json"}, ProtectedConfigReason},
		{"LC_ALL=C cat .mcp.json", "cat .mcp.json", map[string]string{"LC_ALL": "C"}, ""},
		// git config whose key or template the env gives.
		{`X=core.hooksPath; git config "$X" /tmp/hooks`, `git config "$X" /tmp/hooks`, map[string]string{"X": "core.hooksPath"}, gitguard.ProgramConfigReason + ": core.hookspath"},
		{"GIT_TEMPLATE_DIR=/tmp/t git init v", "git init v", map[string]string{"GIT_TEMPLATE_DIR": "/tmp/t"}, gitguard.ProgramConfigReason + ": init.templatedir /tmp/t"},
	} {
		written := permissions.ValidateBashCommand(c.text, permissions.ModeAcceptEdits, ws)
		if got := ChangesProtectedConfig(written, c.text, ws, ws, nil); got != c.want {
			t.Fatalf("ChangesProtectedConfig(%q) = %q, want %q", c.text, got, c.want)
		}
		v := permissions.ValidateBashCommand(c.command, permissions.ModeAcceptEdits, ws)
		if got := ChangesProtectedConfig(v, c.command, ws, ws, c.env); got != c.want {
			t.Errorf("ChangesProtectedConfig(%q) with env %v = %q, want %q as %q gets", c.command, c.env, got, c.want, c.text)
		}
		if got := ChangesProtectedConfig(v, c.command, ws, ws, nil); got != "" {
			t.Errorf("ChangesProtectedConfig(%q) with no env = %q, want nothing to confirm", c.command, got)
		}
	}
	// An empty value names the directory the command runs in, as X='' does.
	hooks := filepath.Join(ws, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := NamesProtectedConfig("X='' make", ws, hooks, nil); got != ProtectedMetadataReason {
		t.Fatalf("NamesProtectedConfig(X='' make) in .git/hooks = %q, want %q", got, ProtectedMetadataReason)
	}
	if got := NamesProtectedConfig("make", ws, hooks, map[string]string{"X": ""}); got != ProtectedMetadataReason {
		t.Errorf("NamesProtectedConfig(make) with an empty X in .git/hooks = %q, want %q", got, ProtectedMetadataReason)
	}
}

// An override sets what the command runs with but takes away no question its text raises alone: one it can't read without the override, or one about piko's configuration in the daemon's own environment.
func TestAnOverrideKeepsTheCommandsOwnQuestions(t *testing.T) {
	testhome.Set(t)
	ws := fspath.Canonicalize(t.TempDir())
	elsewhere := t.TempDir()
	t.Setenv("PIKO_TEST_KEY", "core.fsmonitor")
	for _, c := range []struct {
		command string
		env     map[string]string
		want    string
	}{
		{`printf x > "${OUT:?}"`, map[string]string{"OUT": "notes.txt"}, UncheckedPathsReason},
		{`echo x > "$XDG_CONFIG_HOME/pw/code.json"`, map[string]string{"XDG_CONFIG_HOME": elsewhere}, UserSettingsReason},
		{`git config "$PIKO_TEST_KEY" ./run.sh`, map[string]string{"PIKO_TEST_KEY": "user.name"}, gitguard.ProgramConfigReason + ": core.fsmonitor"},
	} {
		v := permissions.ValidateBashCommand(c.command, permissions.ModeAcceptEdits, ws)
		if got := ChangesProtectedConfig(v, c.command, ws, ws, nil); got != c.want {
			t.Fatalf("ChangesProtectedConfig(%q) with no env = %q, want %q", c.command, got, c.want)
		}
		if got := ChangesProtectedConfig(v, c.command, ws, ws, c.env); got != c.want {
			t.Errorf("ChangesProtectedConfig(%q) with env %v = %q, want %q as with no env", c.command, c.env, got, c.want)
		}
	}
}

func TestLinkedWorktreeMetadataIsProtected(t *testing.T) {
	main := fspath.Canonicalize(t.TempDir())
	gitDir := filepath.Join(main, ".git", "worktrees", "wt")
	if err := os.MkdirAll(filepath.Join(main, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := fspath.Canonicalize(t.TempDir())
	if err := os.WriteFile(filepath.Join(ws, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(ws, ".git"),
		filepath.Join(gitDir, "config.worktree"),
		filepath.Join(main, ".git", "hooks", "pre-commit"),
		filepath.Join(main, ".git", "config"),
	} {
		if got, _ := ProtectedPathReason(ws, path); got != ProtectedMetadataReason {
			t.Errorf("ProtectedPathReason(%s) = %q, want %q", path, got, ProtectedMetadataReason)
		}
	}
}

func TestAgentsWorktreesFolderIsNotProtectedConfig(t *testing.T) {
	testhome.Set(t)
	repo := fspath.Canonicalize(t.TempDir())
	if reason, _ := ProtectedPathReason(repo, filepath.Join(repo, ".agents", "worktrees", "x", "a.go")); reason != "" {
		t.Errorf("a file in a worktree under .agents/worktrees reads as protected: %s", reason)
	}
	if reason, _ := ProtectedPathReason(repo, filepath.Join(repo, ".agents", "settings.json")); reason == "" {
		t.Error(".agents/settings.json is no longer protected")
	}
	for command, protected := range map[string]bool{
		"rm -rf .agents/worktrees/x":                  false,
		"touch .agents/worktrees/x/a.go":              false,
		"ls .agents/worktrees/*/src":                  false,
		"cat .agents/worktrees/*/../../settings.json": true,
		"rm .agents/settings.json":                    true,
		"ls .agents/*":                                true,
	} {
		if got := NamesProtectedConfig(command, repo, repo, nil); (got != "") != protected {
			t.Errorf("%q: %q, want protected=%v", command, got, protected)
		}
	}
}

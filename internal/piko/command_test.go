package piko

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// Repo-controlled text must not redraw the prompt, forge a list entry, or show a different rule.
func TestPromptLineCannotForgePromptContent(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
	}{
		{"escape", "Bash(ls:*)\x1b[2J\x1b[H", "Bash(ls:*)[2J[H"},
		{"newline", "Bash(ls:*)\n  /repo/.agents/settings.json", "Bash(ls:*) /repo/.agents/settings.json"},
		{"carriage return", "Bash(ls:*)\rBash(rm:*)", "Bash(ls:*) Bash(rm:*)"},
		{"bidi override", "Bash(\u202ednuora-nrut\u202c:*)", "Bash(dnuora-nrut:*)"},
		{"zero-width joiner cannot hide a different rule", "Bash(git\u200Dstatus:*)", "Bash(gitstatus:*)"},
		{"one long rule cannot scroll the question away",
			strings.Repeat("a", maxPromptedLineBytes+50),
			strings.Repeat("a", maxPromptedLineBytes) + "\u2026"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := promptLine(tc.in); got != tc.want {
				t.Errorf("promptLine(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseCommandFile(t *testing.T) {
	content := "---\ndescription: Review the diff\nargument-hint: <focus area>\n---\nReview $ARGUMENTS focusing on $1.\n"
	cmd := parseCommandFile("review", content, "review.md")
	if cmd.Description != "Review the diff" {
		t.Errorf("description = %q", cmd.Description)
	}
	if cmd.ArgumentHint != "<focus area>" {
		t.Errorf("argument-hint = %q", cmd.ArgumentHint)
	}
	if cmd.Body != "Review $ARGUMENTS focusing on $1." {
		t.Errorf("body = %q", cmd.Body)
	}

	// Without a declared description the body's first line is the description;
	// an empty file falls back to the generic label.
	noFM := parseCommandFile("plain", "Just $ARGS here", "plain.md")
	if noFM.Body != "Just $ARGS here" || noFM.Description != "Just $ARGS here" {
		t.Errorf("no-frontmatter parse = %+v", noFM)
	}
	empty := parseCommandFile("empty", "", "empty.md")
	if empty.Description != "Custom command" {
		t.Errorf("empty-file description = %q", empty.Description)
	}

	withTools := parseCommandFile("ctx", "---\ndescription: d\nallowed-tools: Bash(git status:*), ReadFile\n---\n!`git status`", "ctx.md")
	if want := []string{"Bash(git status:*)", "ReadFile"}; !slices.Equal(withTools.AllowedTools, want) {
		t.Errorf("allowed-tools = %v, want %v", withTools.AllowedTools, want)
	}
	listTools := parseCommandFile("ctx", "---\nallowed-tools:\n  - Bash(git log:*)\n---\nb", "ctx.md")
	if want := []string{"Bash(git log:*)"}; !slices.Equal(listTools.AllowedTools, want) {
		t.Errorf("sequence allowed-tools = %v, want %v", listTools.AllowedTools, want)
	}
}

func TestLoadCustomCommandsSourceAndHash(t *testing.T) {
	home := setTestHome(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	ws := t.TempDir()
	writeCommand := func(dir, name, body string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeCommand(filepath.Join(ws, ".agents", "commands"), "repo", "repo body")
	writeCommand(filepath.Join(ws, ".agents", "commands"), "dup", "repo dup")
	writeCommand(filepath.Join(home, ".claude", "commands"), "mine", "user body")
	writeCommand(filepath.Join(home, ".claude", "commands"), "dup", "user dup")

	cmds := LoadCustomCommands(ws)
	repo, mine, dup := cmds["repo"], cmds["mine"], cmds["dup"]
	if repo.Source != SkillSourceProject || repo.ContentHash == "" {
		t.Errorf("repo command source/hash = %q/%q", repo.Source, repo.ContentHash)
	}
	if mine.Source != SkillSourceUser || mine.ContentHash == "" {
		t.Errorf("user command source/hash = %q/%q", mine.Source, mine.ContentHash)
	}
	// Project dirs stay first in precedence, so a repo command wins the name —
	// and is therefore untrusted until the user approves it.
	if dup.Source != SkillSourceProject || dup.Body != "repo dup" {
		t.Errorf("dup = %q from %q, want the project copy", dup.Body, dup.Source)
	}
}

func TestResolveCommandTemplate(t *testing.T) {
	// wantFull is true only when an unescaped $ARGUMENTS/$ARGS expanded: indexed
	// and named placeholders leave the fallback on so extra text is never dropped.
	tests := []struct {
		name       string
		body, args string
		argNames   []string
		want       string
		wantFull   bool
	}{
		// $N is 0-based: $0 is the first argument, matching $ARGUMENTS[N].
		{"positional-and-full", "Review $ARGUMENTS focusing on $0 and $1.", "bugs perf", nil, "Review bugs perf focusing on bugs and perf.", true},
		// A missing indexed argument leaves the placeholder literal.
		{"empty-args", "only $0 set", "", nil, "only $0 set", false},
		// $N inside a larger number is prose, not a placeholder.
		{"prose-number", "The budget is $100 for this task.", "prod", nil, "The budget is $100 for this task.", false},
		{"out-of-range", "Costs $5, see $1.", "a b", nil, "Costs $5, see b.", false},
		{"adjacent", "adjacent $0$1 pair", "a b", nil, "adjacent ab pair", false},
		{"trailing", "ends with $2", "a b c", nil, "ends with c", false},
		{"none", "no placeholders", "args", nil, "no placeholders", false},
		// Explicit indexed form.
		{"indexed", "first=$ARGUMENTS[0] third=$ARGUMENTS[2]", "a b c", nil, "first=a third=c", false},
		{"indexed-oob", "x=$ARGUMENTS[9]", "a b", nil, "x=$ARGUMENTS[9]", false},
		// An index too large for int is out of range, so it stays literal too.
		{"indexed-overflow", "x=$ARGUMENTS[99999999999999999999]", "a b", nil, "x=$ARGUMENTS[99999999999999999999]", false},
		// Unclosed or non-numeric brackets fall back to a bare $ARGUMENTS match.
		{"indexed-unclosed", "x=$ARGUMENTS[0", "a b", nil, "x=a b[0", true},
		{"indexed-non-numeric", "x=$ARGUMENTS[foo]", "a b", nil, "x=a b[foo]", true},
		// Shell-style quoting: a quoted value is a single argument.
		{"quoted", "component=$0 from=$1", `"search bar" React`, nil, "component=search bar from=React", false},
		{"escaped-space", "component=$0 from=$1", `search\ bar React`, nil, "component=search bar from=React", false},
		{"escaped-quote", "component=$0 from=$1", `"say \"hello\"" React`, nil, `component=say "hello" from=React`, false},
		{"single-quoted", "component=$0 from=$1", `'search bar' React`, nil, "component=search bar from=React", false},
		{"empty-quoted", "first=[$0] second=[$1]", `"" value`, nil, "first=[] second=[value]", false},
		{"unicode", "first=$0 second=$1", `café "snow ☃"`, nil, "first=café second=snow ☃", false},
		{"path-flags-punctuation", "path=$0 flag=$1 note=$2", `./dir/file.go --fix "why?! #42"`, nil, "path=./dir/file.go flag=--fix note=why?! #42", false},
		{"multiline", "first=$0 second=$1 raw=$ARGS", "first\nsecond", nil, "first=first second=second raw=first\nsecond", true},
		// Named arguments map to positions in argNames order.
		{"named", "Migrate $comp from $src", "SearchBar React", []string{"comp", "src"}, "Migrate SearchBar from React", false},
		// A declared name with no matching argument expands to empty; only
		// undeclared names stay literal.
		{"named-missing", "Migrate $comp from $src", "SearchBar", []string{"comp", "src"}, "Migrate SearchBar from ", false},
		{"named-undeclared", "keep $unknown literal", "a b", []string{"comp"}, "keep $unknown literal", false},
		// $ARGUMENTS is the raw string; indexed reads the split fields.
		{"full-is-verbatim", "raw=$ARGUMENTS idx=$0", `"a b" c`, nil, `raw="a b" c idx=a b`, true},
		// Escaping: a single backslash makes a placeholder literal and is
		// dropped. An escaped placeholder never injected the args, so the
		// ARGUMENTS: fallback still fires.
		{"escaped-digit", `price is \$1.00`, "x y", nil, "price is $1.00", false},
		{"escaped-arguments", `literal \$ARGUMENTS here`, "x", nil, "literal $ARGUMENTS here", false},
		{"escaped-named", `keep \$comp`, "x", []string{"comp"}, "keep $comp", false},
		// A backslash before a non-placeholder $ is left unchanged.
		{"backslash-before-nonplaceholder", `path \$HOME/bin`, "x", nil, `path \$HOME/bin`, false},
		// Doubled backslash keeps both and the placeholder still expands.
		{"doubled-backslash-expands", `esc \\$ARGS done`, "arg", nil, `esc \\arg done`, true},
		// An escaped placeholder alongside a real one: only the unescaped expands.
		{"mixed-escaped-and-real", `\$ARGS vs $ARGS`, "hit", nil, "$ARGS vs hit", true},
		{"doubled-backslash-indexed", `esc \\$0 done`, "arg", nil, `esc \\arg done`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, full := ResolveCommandTemplate(tt.body, tt.args, tt.argNames)
			if got != tt.want || full != tt.wantFull {
				t.Errorf("ResolveCommandTemplate(%q, %q, %v) = (%q, %v), want (%q, %v)",
					tt.body, tt.args, tt.argNames, got, full, tt.want, tt.wantFull)
			}
		})
	}
}

func TestParseCommandArgsRejectsMalformedQuoting(t *testing.T) {
	for _, args := range []string{`"unterminated`, `'unterminated`, `trailing\`} {
		if _, err := parseCommandArgs(args); err == nil {
			t.Errorf("parseCommandArgs(%q) succeeded, want an error", args)
		}
	}
}

// A committed filename with control bytes or whitespace can't be typed as
// /name and would render escapes in the palette, so it never loads.
func TestLoadCustomCommandsRejectsUnrenderableNames(t *testing.T) {
	setTestHome(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	ws := t.TempDir()
	dir := filepath.Join(ws, ".agents", "commands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The 0x9b name is invalid UTF-8 (raw 8-bit CSI): it decodes as U+FFFD, so
	// only the utf8.ValidString check catches it.
	for _, name := range []string{"good.md", "evil\x1b]0;pwned\x07.md", "has space.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("body"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if validCommandName(string([]byte{'c', 's', 'i', 0x9b})) {
		t.Error("invalid UTF-8 command name was accepted")
	}
	cmds := LoadCustomCommands(ws)
	if len(cmds) != 1 {
		t.Errorf("LoadCustomCommands = %d commands (%v), want just good", len(cmds), cmds)
	}
	if _, ok := cmds["good"]; !ok {
		t.Error("good command missing")
	}
}

func TestPlausibleSlashName(t *testing.T) {
	for name, want := range map[string]bool{
		"lint":            true,
		"my-skill":        true,
		"scope:command":   true,
		"mcp__gh__review": true,
		"etc/passwd":      false, // slash-leading path, not a command
		"home/x/f.go":     false,
		"":                false,
		"foo.bar":         false,
	} {
		if got := plausibleSlashName(name); got != want {
			t.Errorf("plausibleSlashName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSlashCommandInfosSkills(t *testing.T) {
	skills := map[string]Skill{
		"deploy":           {Name: "deploy", Description: "Deploy it.", ArgumentHint: "<env>", UserInvocable: true},
		"hidden":           {Name: "hidden", Description: "Not in palette.", UserInvocable: false},
		"hidden-collision": {Name: "hidden-collision", Description: "Model only.", UserInvocable: false},
		"shadow":           {Name: "shadow", Description: "Skill wins.", UserInvocable: true},
		// Collide with built-ins: every built-in name is reserved, so the
		// built-in wins and the skill is not offered.
		"compact": {Name: "compact", Description: "Compact skill.", UserInvocable: true},
		"resume":  {Name: "resume", Description: "Resume skill.", UserInvocable: true},
		"clear":   {Name: "clear", Description: "Clear skill.", UserInvocable: true},
	}
	custom := map[string]CustomCommand{
		"shadow":           {Name: "shadow", Description: "Command loses."},
		"other":            {Name: "other", Description: "Still listed."},
		"hidden-collision": {Name: "hidden-collision", Description: "Must stay shadowed."},
		// Collides with the built-in /permissions: reserved, not offered.
		"permissions": {Name: "permissions", Description: "Command loses."},
	}
	infos := slashCommandInfos(custom, skills)

	byName := map[string]int{}
	descByName := map[string]string{}
	for _, info := range infos {
		byName[info.Name]++
		descByName[info.Name] = info.Description
	}
	if byName["shadow"] != 1 {
		t.Errorf("shadow listed %d times, want 1 (skill shadows command)", byName["shadow"])
	}
	if byName["hidden"] != 0 {
		t.Error("non-user-invocable skill appeared in palette")
	}
	if byName["hidden-collision"] != 0 {
		t.Error("custom command escaped a model-only skill collision")
	}
	if byName["other"] != 1 || byName["deploy"] != 1 {
		t.Errorf("expected deploy and other listed once: %v", byName)
	}
	// A skill or custom command named after a built-in is not offered; the
	// built-in remains the only entry.
	for _, name := range []string{"compact", "resume", "clear", "permissions"} {
		if byName[name] != 1 {
			t.Errorf("%s listed %d times, want 1 (built-in only)", name, byName[name])
		}
		if descByName[name] != SlashCommands()[name].Description {
			t.Errorf("reserved name %s should list only the built-in, got %q", name, descByName[name])
		}
	}
	for _, info := range infos {
		switch info.Name {
		case "deploy":
			if info.Usage != "/deploy <env>" {
				t.Errorf("deploy usage = %q", info.Usage)
			}
			if info.Description != "Deploy it." {
				t.Errorf("deploy description = %q", info.Description)
			}
		case "shadow":
			if info.Description != "Skill wins." {
				t.Errorf("shadow description = %q, want the skill's", info.Description)
			}
		}
	}
}

func TestPaletteMarksShellDeclaringEntries(t *testing.T) {
	shellSkill := Skill{Name: "s", Description: "Deploys.", Source: SkillSourceProject, Body: "x !`git status`"}
	if got := skillPaletteDescription(shellSkill); got != "Deploys. (runs shell)" {
		t.Errorf("shell-declaring skill not marked: %q", got)
	}
	grantSkill := Skill{Name: "s", Description: "Deploys.", Source: SkillSourceUser, AllowedTools: []string{"Bash(git status:*)"}}
	if got := skillPaletteDescription(grantSkill); got != "Deploys. (runs shell)" {
		t.Errorf("grant-declaring skill not marked: %q", got)
	}
	plainSkill := Skill{Name: "s", Description: "Prose only.", Source: SkillSourceUser}
	if got := skillPaletteDescription(plainSkill); got != "Prose only." {
		t.Errorf("plain skill wrongly marked: %q", got)
	}

	shellCmd := CustomCommand{Name: "c", Description: "Sets up.", Source: SkillSourceProject, Body: "x !`git status`"}
	if got := commandPaletteDescription(shellCmd); got != "Sets up. (runs shell)" {
		t.Errorf("shell-declaring command not marked: %q", got)
	}
	plainCmd := CustomCommand{Name: "c", Description: "Prose only.", Source: SkillSourceProject}
	if got := commandPaletteDescription(plainCmd); got != "Prose only." {
		t.Errorf("plain command description changed: %q", got)
	}
}

func TestResolveWorkspace(t *testing.T) {
	dir := t.TempDir()

	t.Run("valid dir", func(t *testing.T) {
		got, err := resolveWorkspace(dir)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !filepath.IsAbs(got) {
			t.Errorf("expected absolute path, got %q", got)
		}
	})

	t.Run("empty defaults to cwd", func(t *testing.T) {
		// Resolving the package directory would stat the checkout up to its root,
		// whose mtime CI derives from the root tree, so no cached result would survive a commit.
		t.Chdir(dir)
		got, err := resolveWorkspace("")
		if want := fspath.Canonicalize(dir); err != nil || got != want {
			t.Fatalf("empty workspace = %q err=%v, want the cwd %q", got, err, want)
		}
	})

	t.Run("missing dir errors", func(t *testing.T) {
		if _, err := resolveWorkspace(filepath.Join(dir, "nope")); err == nil {
			t.Error("expected error for non-existent workspace")
		}
	})

	t.Run("file is not a directory", func(t *testing.T) {
		f := filepath.Join(dir, "file.txt")
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := resolveWorkspace(f); err == nil {
			t.Error("expected error when workspace is a file")
		}
	})
}

func TestResolveAddDirs(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Mkdir(filepath.Join(dir, "sibling"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("relative becomes absolute", func(t *testing.T) {
		got, err := resolveAddDirs([]string{"sibling"})
		if err != nil || len(got) != 1 || !filepath.IsAbs(got[0]) || filepath.Base(got[0]) != "sibling" {
			t.Fatalf("resolveAddDirs = %q, %v", got, err)
		}
	})
	t.Run("missing dir errors", func(t *testing.T) {
		if _, err := resolveAddDirs([]string{filepath.Join(dir, "nope")}); err == nil || !strings.Contains(err.Error(), "--add-dir") {
			t.Fatalf("expected an --add-dir error for a missing directory, got %v", err)
		}
	})
	t.Run("file is not a directory", func(t *testing.T) {
		f := filepath.Join(dir, "file.txt")
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := resolveAddDirs([]string{f}); err == nil {
			t.Error("expected error when --add-dir names a file")
		}
	})
}

func TestIsSessionRef(t *testing.T) {
	// --resume runs this ref through the check before it becomes a path in the
	// session store, so traversal must not survive it.
	cases := map[string]bool{
		"20260601-143156-96c3":            true,
		"20260601-143156-96C3":            true,
		"latest":                          true,
		"me:provider/model":               false,
		"org:glmzai/glm-5.1":              false,
		"20260601-143156":                 false,
		"random":                          false,
		"":                                false,
		"../../../tmp/x":                  false,
		"../20260601-143156-96c3":         false,
		"20260601-143156-96c3/../../evil": false,
		"sub/20260601-143156-96c3":        false,
	}
	for in, want := range cases {
		if got := isSessionRef(in); got != want {
			t.Errorf("isSessionRef(%q) = %v, want %v", in, got, want)
		}
	}
}

// -p diagnostic rendering: color only when stderr is a terminal, and the
// transcript's ●/⎿ glyphs (never a bare "Task" for a subagent).
func TestOneShotToolRendering(t *testing.T) {
	oneShotColor = false
	// The header table is process-wide and any attached runner fills it.
	tui.SetToolHeaders(nil)
	t.Cleanup(func() { tui.SetToolHeaders(nil) })
	if got := oneShotToolHeader("Task", `{"description":"count files","subagent_type":"scout"}`); got != "● scout(count files)" {
		t.Errorf("Task header = %q", got)
	}
	// No headers installed: an unmapped tool keeps its wire name and key: "value".
	if got := oneShotToolHeader("ReadFile", `{"path":"x.go"}`); got != `● ReadFile(path: "x.go")` {
		t.Errorf("ReadFile header = %q", got)
	}
	if got := oneShotToolResult("WriteFile", `{"file_path":"x.go"}`, "wrote 3 bytes\nextra\nlines", false); got != "  ⎿ wrote 3 bytes  (+2 lines)" {
		t.Errorf("result = %q", got)
	}
	// Read-only tools get the semantic line the collapsed transcript block shows.
	if got := oneShotToolResult("ReadFile", `{"file_path":"x.go"}`, "     1\tpackage main\n     2\t\n", false); got != "  ⎿ Read 2 lines" {
		t.Errorf("ReadFile result = %q", got)
	}
	// No-TTY output must carry no escape codes so a redirected log stays clean.
	if h := oneShotToolHeader("Bash", `{"command":"ls"}`); h != ansi.Strip(h) {
		t.Errorf("non-tty header has escape codes: %q", h)
	}

	oneShotColor = true
	if h := oneShotToolHeader("Bash", `{"command":"ls"}`); h == ansi.Strip(h) {
		t.Error("tty header should carry color codes")
	}
	oneShotColor = false
}

// -p heads its blocks from the same declarations as the transcript.
func TestOneShotToolHeaderUsesRegistryHeaders(t *testing.T) {
	oneShotColor = false
	reg := NewToolRegistry(ToolRegistryConfig{
		Workspace: t.TempDir(),
		Engine:    permissions.NewEngine(permissions.ModeBypass, nil),
	})
	tui.SetToolHeaders(reg.ToolHeaders())
	t.Cleanup(func() { tui.SetToolHeaders(nil) })

	if got := oneShotToolHeader("ReadFile", `{"path":"x.go"}`); got != "● Read(x.go)" {
		t.Errorf("ReadFile header = %q, want ● Read(x.go)", got)
	}
	if got := oneShotToolHeader("EditFile", `{"path":"x.go"}`); got != "● Update(x.go)" {
		t.Errorf("EditFile header = %q, want ● Update(x.go)", got)
	}
}

func TestTurnResultReportsActivatedSkills(t *testing.T) {
	runtime := NewSkillRuntime("", "", nil)
	if !runtime.Activate("review", "instructions", t.TempDir(), false) {
		t.Fatal("activate review skill")
	}
	agent := &Agent{
		model:        "test-model",
		sessionId:    "session-1",
		usage:        &UsageTracker{},
		skillRuntime: runtime,
	}
	ls := &liveSession{agent: agent}

	turn := ls.turnResult(AgentStreamEvent{Type: "done", Iters: 3})
	if !slices.Equal(turn.Skills, []string{"review"}) {
		t.Fatalf("activated skills = %v, want [review]", turn.Skills)
	}
	if turn.Model != "test-model" || turn.Iters != 3 {
		t.Fatalf("turn result = %+v", turn)
	}
}

// A background subagent rolls its spend into the parent's tracker while the parent's turn ends.
func TestTurnResultReadsUsageWhileASubagentRollsUp(t *testing.T) {
	parent, child := &UsageTracker{}, &UsageTracker{}
	child.SetRollup(parent)
	ls := &liveSession{agent: &Agent{model: "test-model", usage: parent}}

	const calls = 200
	var wg sync.WaitGroup
	wg.Go(func() {
		for range calls {
			child.AddUsage("test-model", &parallelworks.Usage{PromptTokens: 10, CompletionTokens: 1})
		}
	})
	for range calls {
		ls.turnResult(AgentStreamEvent{Type: "done"})
	}
	wg.Wait()

	if turn := ls.turnResult(AgentStreamEvent{Type: "done"}); turn.InputTokens != 10*calls || turn.OutputTokens != calls {
		t.Fatalf("turn tokens = %d in, %d out, want %d in, %d out", turn.InputTokens, turn.OutputTokens, 10*calls, calls)
	}
}

func TestExitHintLeavesNothingToResumeUnsaid(t *testing.T) {
	rig := newClientTestRig(t)
	conn := newDaemonConn(rig.dial)
	if got := exitHint(t.Context(), conn, rig.newSession(t), sessionSpec{}, false, ""); got != "" {
		t.Errorf("a session nothing was said in got a hint: %q", got)
	}
	if got := exitHint(t.Context(), conn, "20240101-000000-9999", sessionSpec{}, false, ""); got != "" {
		t.Errorf("a discarded session got a hint: %q", got)
	}
	if got := exitHint(t.Context(), conn, "", sessionSpec{}, false, ""); got != "" {
		t.Errorf("a launch that never created a session got a hint: %q", got)
	}
}

// A session picked from the launch picker gets the line like one named with -r, without a turn run here.
func TestExitHintResumesAnIdleSession(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	drainTurn(t, rig.runner(t, id).RunTurnStreaming(t.Context(), "hello", nil))
	conn := newDaemonConn(rig.dial)
	testwait.Within(t, 5*time.Second, "the turn settles", func() bool {
		d, err := conn.sessionDetail(t.Context(), id)
		return err == nil && d.Status == serverapi.SessionStatusIdle
	})

	want := "\nResume this conversation:  " + host.Current().PikoCommand() + " -r " + id + "\n"
	if got := exitHint(t.Context(), conn, id, sessionSpec{}, false, ""); got != want {
		t.Errorf("hint = %q, want %q", got, want)
	}
}

// Leaving a `!` running in the background names it, on one line however it was typed.
func TestExitHintNamesTheCommandLeftRunning(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	drainTurn(t, rig.runner(t, id).RunTurnStreaming(t.Context(), "hello", nil))
	conn := newDaemonConn(rig.dial)
	testwait.Within(t, 5*time.Second, "the turn settles", func() bool {
		d, err := conn.sessionDetail(t.Context(), id)
		return err == nil && d.Status == serverapi.SessionStatusIdle
	})

	want := "\nLeft \"sleep 30 && make\" running in the background. The agent is notified when it finishes.\n" +
		"Resume this conversation:  " + host.Current().PikoCommand() + " -r " + id + "\n"
	if got := exitHint(t.Context(), conn, id, sessionSpec{}, false, "sleep 30 &&\n  make"); got != want {
		t.Errorf("hint = %q, want %q", got, want)
	}
}

func TestExitHintSaysRunningWorkContinues(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	ls.mu.Lock()
	ls.turnActive = true
	ls.turnStartedAt = time.Now()
	ls.mu.Unlock()

	want := "\nDisconnected from this session. The agent will continue to work in the background.\n" +
		"Resume this conversation:  " + host.Current().PikoCommand() + " -r " + id + "\n" +
		"To stop the current turn, resume it and press esc.\n"
	conn := newDaemonConn(rig.dial)
	if got := exitHint(t.Context(), conn, id, sessionSpec{}, false, ""); got != want {
		t.Errorf("hint = %q, want %q", got, want)
	}
	if got := exitHint(t.Context(), conn, id, sessionSpec{}, true, ""); got != want {
		t.Errorf("after a stop the turn outlived, hint = %q, want %q", got, want)
	}
}

// The interrupt lands after the TUI has quit, so quitting reads the session once the turn ends.
func TestAwaitTurnEndWaitsForTheStoppedTurn(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	drainTurn(t, rig.runner(t, id).RunTurnStreaming(t.Context(), "hello", nil))
	conn := newDaemonConn(rig.dial)
	testwait.Within(t, 5*time.Second, "the turn settles", func() bool {
		d, err := conn.sessionDetail(t.Context(), id)
		return err == nil && d.Status == serverapi.SessionStatusIdle
	})
	ls := rig.server.get(id)
	ls.mu.Lock()
	ls.turnActive = true
	ls.turnStartedAt = time.Now()
	ls.mu.Unlock()

	reads := make(chan struct{}, 64)
	counted := newDaemonConn(func(ctx context.Context) (net.Conn, error) {
		c, err := rig.dial(ctx)
		return sessionReadsConn{c, reads}, err
	})
	done := make(chan struct{})
	go func() { awaitTurnEnd(t.Context(), counted, id); close(done) }()
	// A third read means it kept waiting after finding the turn running.
	for range 3 {
		select {
		case <-reads:
		case <-done:
			t.Fatal("stopped waiting while the turn still ran")
		}
	}
	ls.finishTurn()
	<-done

	want := "\nStopped the current turn.\nResume this conversation:  " + host.Current().PikoCommand() + " -r " + id + "\n"
	if got := exitHint(t.Context(), conn, id, sessionSpec{}, true, ""); got != want {
		t.Errorf("hint = %q, want %q", got, want)
	}
}

func TestExitHintOffersNoStopWhenOnlyAChildRuns(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	child := NewAgent(AgentConfig{Workspace: t.TempDir()})
	child.turnDone = make(chan struct{}) // never closed: the child never settles
	ls.agent.subagents = map[string]*Agent{"task-1": child}
	// Unblock the fake child so shutdown's settle wait doesn't ride the clock.
	t.Cleanup(func() { close(child.turnDone) })

	want := "\nDisconnected from this session. The agent will continue to work in the background.\n" +
		"Resume this conversation:  " + host.Current().PikoCommand() + " -r " + id + "\n"
	if got := exitHint(t.Context(), newDaemonConn(rig.dial), id, sessionSpec{}, false, ""); got != want {
		t.Errorf("hint = %q, want %q", got, want)
	}
}

// sessionReadsConn reports each session read sent over it.
type sessionReadsConn struct {
	net.Conn
	reads chan<- struct{}
}

func (c sessionReadsConn) Write(b []byte) (int, error) {
	if bytes.HasPrefix(b, []byte("GET /v1/sessions/")) {
		select {
		case c.reads <- struct{}{}:
		default:
		}
	}
	return c.Conn.Write(b)
}

func TestExitHintAfterAStopSaysWhatKeepsRunning(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	child := NewAgent(AgentConfig{Workspace: t.TempDir()})
	child.turnDone = make(chan struct{}) // never closed: the child never settles
	ls.agent.subagents = map[string]*Agent{"task-1": child}
	t.Cleanup(func() { close(child.turnDone) })

	want := "\nStopped the current turn.\nDisconnected from this session. The agent will continue to work in the background.\n" +
		"Resume this conversation:  " + host.Current().PikoCommand() + " -r " + id + "\n"
	if got := exitHint(t.Context(), newDaemonConn(rig.dial), id, sessionSpec{}, true, ""); got != want {
		t.Errorf("hint = %q, want %q", got, want)
	}
}

func TestExitHintStillResumesWhenTheDaemonIsUnreachable(t *testing.T) {
	down := newDaemonConn(func(context.Context) (net.Conn, error) { return nil, errors.New("connection refused") })
	id := "20240101-000000-1234"
	want := "\nResume this conversation:  " + host.Current().PikoCommand() + " -r " + id + "\n"
	if got := exitHint(t.Context(), down, id, sessionSpec{}, false, ""); got != want {
		t.Errorf("hint = %q, want %q", got, want)
	}
}

func TestExitHintSaysAnApprovalWaits(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go ls.requestApproval(ctx, serverapi.ApprovalRequest{Kind: serverapi.ApprovalKindConfirm, Command: "rm -rf build"}, nil)
	conn := newDaemonConn(rig.dial)
	testwait.Within(t, 5*time.Second, "the approval is pending", func() bool {
		d, err := conn.sessionDetail(t.Context(), id)
		return err == nil && d.Status == serverapi.SessionStatusAwaitingApproval
	})

	want := "\nDisconnected from this session. It's waiting for your approval.\n" +
		"Resume this conversation:  " + host.Current().PikoCommand() + " -r " + id + "\n"
	if got := exitHint(t.Context(), conn, id, sessionSpec{}, false, ""); got != want {
		t.Errorf("hint = %q, want %q", got, want)
	}
	if got, want := exitHint(t.Context(), conn, id, sessionSpec{}, true, ""), "\nStopped the current turn.\n"+want[1:]; got != want {
		t.Errorf("after a stop, hint = %q, want %q", got, want)
	}
}

func TestExitHintAndListingSayAQuestionWaitsForAnAnswer(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ask := serverapi.ApprovalRequest{Kind: serverapi.ApprovalKindAsk, Questions: []serverapi.AskQuestion{{Question: "Which database?"}}}
	go ls.requestApproval(ctx, ask, nil)
	conn := newDaemonConn(rig.dial)
	testwait.Within(t, 5*time.Second, "the question is pending", func() bool {
		d, err := conn.sessionDetail(t.Context(), id)
		return err == nil && d.Status == serverapi.SessionStatusAwaitingApproval
	})

	want := "\nDisconnected from this session. It's waiting for your answer.\n" +
		"Resume this conversation:  " + host.Current().PikoCommand() + " -r " + id + "\n"
	if got := exitHint(t.Context(), conn, id, sessionSpec{}, false, ""); got != want {
		t.Errorf("hint = %q, want %q", got, want)
	}
	sessions, err := rig.runner(t, rig.newSession(t)).AgentSessions()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(sessions, func(s tui.SessionInfo) bool { return s.Id == id })
	if i < 0 || !sessions[i].WantsAnswer {
		t.Fatalf("the listing should mark the session as wanting an answer: %+v", sessions)
	}
}

// A plan turned down with feedback would send -p back to replan until the context is spent.
func TestOneShotAnswerDismissesAsksAndPlans(t *testing.T) {
	for _, kind := range []string{serverapi.ApprovalKindAsk, serverapi.ApprovalKindPlan} {
		if got := oneShotAnswer(kind); !reflect.DeepEqual(got, serverapi.ApprovalAnswer{}) {
			t.Errorf("oneShotAnswer(%q) = %+v, want an empty answer", kind, got)
		}
	}
}

func TestOneShotConfirmReachesTheAgentUnattended(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	conn := newDaemonConn(rig.dial)
	cases := []struct {
		name       string
		answer     serverapi.ApprovalAnswer
		unattended bool
	}{
		{"-p's answer", oneShotAnswer(serverapi.ApprovalKindConfirm), true},
		{"a person's denial", serverapi.ApprovalAnswer{DenyMessage: "not now"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := make(chan ConfirmResult, 1)
			go ls.bridgeConfirm(confirmRequestMsg{Tool: "Bash", Command: "touch hello.txt", Reason: permissions.ShellConfirmReason, Result: result})
			var pending []serverapi.ApprovalRequest
			testwait.Within(t, 5*time.Second, "an approval to be pending", func() bool {
				pending = ls.pendingApprovals()
				return len(pending) > 0
			})
			if err := conn.answerApproval(t.Context(), id, pending[0].Id, tc.answer); err != nil {
				t.Fatal(err)
			}
			if r := <-result; r.Allowed || r.Unattended != tc.unattended || r.DenyMessage != tc.answer.DenyMessage {
				t.Errorf("the agent got %+v, want denied with unattended %v", r, tc.unattended)
			}
		})
	}
}

func TestResumeCommandAttachesWhereTheSessionRuns(t *testing.T) {
	id := "20240101-000000-1234"
	if got, want := (sessionSpec{}).resumeCommand(id), host.Current().PikoCommand()+" -r "+id; got != want {
		t.Errorf("local = %q, want %q", got, want)
	}
	if got, want := (sessionSpec{resource: "my-cluster"}).resumeCommand(id), host.Current().PikoCommand()+" attach my-cluster/"+id; got != want {
		t.Errorf("attach = %q, want %q", got, want)
	}
}

// An alias runs its command, so a skill must not take it.
func TestSlashCommandAliasIsReserved(t *testing.T) {
	if !isReservedSlashName("rc") {
		t.Error("the /rc alias is not reserved, so a skill could take it")
	}
}

func TestWebCommandRequiresInteractiveConsent(t *testing.T) {
	if !isReservedSlashName("web") {
		t.Fatal("a skill could take /web")
	}
	agent := &Agent{}
	for _, args := range []string{"", "on"} {
		result, err := SlashCommands()["web"].Handler(t.Context(), agent, args)
		if err != nil || !strings.Contains(result, "terminal") || agent.RemoteControl() {
			t.Fatalf("noninteractive /web %s: %q, %v, enabled=%v", args, result, err, agent.RemoteControl())
		}
	}
}

func TestRemoteControlCommandRunsWithNoDaemon(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	for _, tc := range []struct {
		args, want string
		enabled    bool
	}{
		{"on", "Remote control is on", true},
		{"status", "Remote control is on", true},
		{"off", "Remote control is off", false},
	} {
		out, err := SlashCommands()["remote-control"].Handler(t.Context(), agent, tc.args)
		if err != nil || !strings.Contains(out, tc.want) {
			t.Fatalf("/remote-control %s = %q, %v; want %q", tc.args, out, err, tc.want)
		}
		if got := agent.RemoteControlStatus(); got.Enabled != tc.enabled || got.Tunnel != nil {
			t.Fatalf("status after /remote-control %s = %+v, want enabled=%v and no tunnel", tc.args, got, tc.enabled)
		}
	}
}

type fakeRemoteControlLink struct {
	nudges []bool
	status serverapi.RemoteTunnel
}

func (l *fakeRemoteControlLink) nudge(explicit bool) { l.nudges = append(l.nudges, explicit) }

func (l *fakeRemoteControlLink) snapshot() *serverapi.RemoteTunnel { return &l.status }

func TestRemoteControlNudgesAndReportsTheDaemonsLink(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	link := &fakeRemoteControlLink{status: serverapi.RemoteTunnel{State: serverapi.RemoteTunnelConnecting, Detail: "reconnecting"}}
	agent.remoteLink = link
	agent.SetRemoteControl(true)
	agent.SetRemoteControl(false)
	if want := []bool{true, false}; !slices.Equal(link.nudges, want) {
		t.Errorf("nudges = %v, want %v", link.nudges, want)
	}
	if got := agent.RemoteControlStatus().Tunnel; got == nil || *got != link.status {
		t.Errorf("tunnel = %+v, want %+v", got, link.status)
	}
}

func TestPaletteListsAnAliasOnItsCommandsRow(t *testing.T) {
	var rows []tui.SlashCommandInfo
	for _, c := range slashCommandInfos(nil, nil) {
		if c.Name == "rc" || c.Name == "remote-control" {
			rows = append(rows, c)
		}
	}
	if len(rows) != 1 || !slices.Equal(rows[0].Aliases, []string{"rc"}) {
		t.Errorf("palette rows for remote control = %+v, want one remote-control row with alias rc", rows)
	}
}

// Leaving the first turn of a new session running quits before the turn stages
// its prompt, so the working session must not look unused.
func TestQuittingKeepsASessionWhoseFirstTurnIsRunning(t *testing.T) {
	rig := newClientTestRig(t)
	conn := newDaemonConn(rig.dial)
	id := rig.newSession(t)
	ls := rig.server.get(id)
	ls.mu.Lock()
	ls.turnActive = true
	ls.mu.Unlock()
	t.Cleanup(ls.finishTurn)

	discardUnusedSession(t.Context(), conn, id)
	if _, err := conn.sessionDetail(t.Context(), id); err != nil {
		t.Fatalf("quitting deleted a session whose first turn was running: %v", err)
	}
}

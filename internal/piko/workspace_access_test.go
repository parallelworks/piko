package piko

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
)

func testAccess(engine *permissions.Engine, confirm approval.ConfirmFunc, addDirs ...string) *workspaceAccess {
	return &workspaceAccess{
		engine:  engine,
		confirm: confirm,
		read:    newApprovedDirectories(approvedDirSet(addDirs)),
		write:   newApprovedDirectories(nil),
	}
}

// authorized folds authorize's two refusals, a deny text and a declined prompt, for assertions on whether it let the call through.
func authorized(deny string, err error) (string, bool) {
	if err != nil {
		return err.Error(), false
	}
	return deny, deny == ""
}

func decisionHooks(t *testing.T, event, decision string) *hooks.Engine {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("hook tests need a shell")
	}
	raw := json.RawMessage(`{"hooks":[{"command":"echo '{\"hookSpecificOutput\":{\"hookEventName\":\"` + event + `\",\"permissionDecision\":\"` + decision + `\"}}'"}]}`)
	cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{event: {raw}}}})
	if len(warns) > 0 {
		t.Fatalf("hook config warnings: %v", warns)
	}
	return hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: t.TempDir()})
}

func TestWorkspaceAccessLadder(t *testing.T) {
	outside := fspath.Canonicalize(t.TempDir())
	path := filepath.Join(outside, "notes.txt")
	acceptEdits := func() *permissions.Engine { return permissions.NewEngine(permissions.ModeAcceptEdits, nil) }
	noPrompt := func(_ context.Context, _, command, reason string) approval.Answer {
		t.Errorf("unexpected prompt: %s | %s", command, reason)
		return approval.Answer{}
	}
	read := func(w *workspaceAccess) (string, bool) {
		return authorized(w.authorize(t.Context(), "ReadFile", nil, path, accessRead))
	}
	write := func(w *workspaceAccess) (string, bool) {
		return authorized(w.authorize(t.Context(), "WriteFile", nil, path, accessWrite))
	}

	t.Run("remote turn uses added directories but prompts despite bypass", func(t *testing.T) {
		e := permissions.NewEngine(permissions.ModeBypass, nil)
		e.SetRemoteTurn(true)
		e.SetRemoteCeiling(permissions.ModeAcceptEdits)
		prompts := 0
		w := testAccess(e, func(context.Context, string, string, string) approval.Answer {
			prompts++
			return approval.Answer{Allowed: true}
		}, outside)
		w.write.add(outside, true)
		if deny, ok := read(w); !ok || prompts != 0 {
			t.Fatalf("remote read in an added directory = %v %q after %d prompts, want no prompt", ok, deny, prompts)
		}
		if deny, ok := write(w); !ok || prompts != 0 {
			t.Fatalf("remote write in an added directory = %v %q after %d prompts, want no prompt", ok, deny, prompts)
		}
		elsewhere := filepath.Join(fspath.Canonicalize(t.TempDir()), "x.txt")
		if deny, ok := authorized(w.authorize(t.Context(), "ReadFile", nil, elsewhere, accessRead)); !ok || prompts != 1 {
			t.Fatalf("remote read elsewhere = %v %q after %d prompts, want a prompt despite bypass", ok, deny, prompts)
		}
		w.confirm = nil
		if deny, ok := authorized(w.authorize(t.Context(), "ReadFile", nil, elsewhere, accessRead)); ok || !strings.Contains(deny, "cannot prompt") {
			t.Fatalf("remote read elsewhere without confirm = %v %q", ok, deny)
		}
	})
	t.Run("remote bypass turn under the default auto ceiling reads anywhere unasked, as auto does", func(t *testing.T) {
		e := permissions.NewEngine(permissions.ModeBypass, nil)
		e.SetRemoteTurn(true)
		prompts := 0
		w := testAccess(e, func(context.Context, string, string, string) approval.Answer {
			prompts++
			return approval.Answer{Allowed: true}
		}, outside)
		elsewhere := filepath.Join(fspath.Canonicalize(t.TempDir()), "x.txt")
		if deny, ok := authorized(w.authorize(t.Context(), "ReadFile", nil, elsewhere, accessRead)); !ok || prompts != 0 {
			t.Fatalf("remote read elsewhere under auto = %v %q after %d prompts, want no prompt", ok, deny, prompts)
		}
	})
	t.Run("remote turn ignores a path-scoped allow rule", func(t *testing.T) {
		e := permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"ReadFile(" + outside + "/**)"}))
		e.SetRemoteTurn(true)
		w := testAccess(e, nil)
		if deny, ok := read(w); ok || !strings.Contains(deny, "cannot prompt") {
			t.Fatalf("remote read on a saved rule = %v %q, want it withheld", ok, deny)
		}
	})
	t.Run("remote turn under a bypass ceiling skips the prompt", func(t *testing.T) {
		e := permissions.NewEngine(permissions.ModeBypass, nil)
		e.SetRemoteCeiling(permissions.ModeBypass)
		e.SetRemoteTurn(true)
		w := testAccess(e, noPrompt)
		if deny, ok := read(w); !ok {
			t.Fatalf("remote read = %v %q, want allowed", ok, deny)
		}
		if deny, ok := write(w); !ok {
			t.Fatalf("remote write = %v %q, want allowed", ok, deny)
		}
	})
	t.Run("hook allow and deny settle the prompt", func(t *testing.T) {
		w := testAccess(acceptEdits(), noPrompt)
		w.hooks = decisionHooks(t, "PermissionRequest", "allow")
		if deny, ok := write(w); !ok {
			t.Fatalf("hook allow refused: %s", deny)
		}
		w.hooks = decisionHooks(t, "PermissionRequest", "deny")
		if deny, ok := read(w); ok || !strings.Contains(deny, "PermissionRequest hook denied read") {
			t.Fatalf("hook deny = %v %q", ok, deny)
		}
	})
	t.Run("confirm names the tool and path and allow-once grants nothing", func(t *testing.T) {
		var got string
		w := testAccess(acceptEdits(), func(_ context.Context, _, command, reason string) approval.Answer {
			got = command + " | " + reason
			return approval.Answer{Allowed: true}
		})
		if deny, ok := write(w); !ok {
			t.Fatalf("confirm allow refused: %s", deny)
		}
		if want := "WriteFile " + path + " | " + outsideFileConfirmReason; got != want {
			t.Errorf("confirm = %q, want %q", got, want)
		}
		if w.allows(accessWrite, path) {
			t.Error("allow-once recorded a grant")
		}
	})
	t.Run("read-only child of a bypass session reads but does not write", func(t *testing.T) {
		child := permissions.NewEngine(permissions.ModeReadOnly, nil)
		child.Follow(permissions.NewEngine(permissions.ModeBypass, nil), permissions.ModeReadOnly)
		w := testAccess(child, nil)
		if deny, ok := read(w); !ok {
			t.Fatalf("read refused: %s", deny)
		}
		if _, ok := write(w); ok {
			t.Fatal("a bypass root widened its read-only child to outside writes")
		}
	})
	t.Run("accept-edits child of a bypass session writes without asking", func(t *testing.T) {
		child := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
		child.Follow(permissions.NewEngine(permissions.ModeBypass, nil), permissions.ModeAcceptEdits)
		w := testAccess(child, nil)
		if deny, ok := write(w); !ok {
			t.Fatalf("write refused: %s", deny)
		}
	})
	t.Run("read-only child of an auto session reads but does not write", func(t *testing.T) {
		child := permissions.NewEngine(permissions.ModeReadOnly, nil)
		child.Follow(permissions.NewEngine(permissions.ModeAuto, nil), permissions.ModeReadOnly)
		w := testAccess(child, nil)
		if deny, ok := read(w); !ok {
			t.Fatalf("read refused: %s", deny)
		}
		if _, ok := write(w); ok {
			t.Fatal("an auto root widened its read-only child to outside writes")
		}
	})
	t.Run("a read grant does not cover writes", func(t *testing.T) {
		w := testAccess(nil, nil, outside)
		if deny, ok := read(w); !ok {
			t.Fatalf("read refused: %s", deny)
		}
		if _, ok := write(w); ok {
			t.Fatal("--add-dir read grant allowed a write")
		}
	})
	t.Run("a write grant covers reads", func(t *testing.T) {
		w := testAccess(nil, nil)
		w.grant(accessWrite, path)
		if deny, ok := read(w); !ok {
			t.Fatalf("read under a write grant refused: %s", deny)
		}
		if deny, ok := write(w); !ok {
			t.Fatalf("write under a write grant refused: %s", deny)
		}
	})
	t.Run("a directory target prompts with a trailing separator and grants itself", func(t *testing.T) {
		var got string
		var w *workspaceAccess
		w = testAccess(acceptEdits(), func(_ context.Context, _, command, reason string) approval.Answer {
			got = command
			if target, kind, ok := parseFileConfirm(command, reason); ok {
				w.grant(kind, target)
			}
			return approval.Answer{Allowed: true}
		})
		dirTarget := outside + string(filepath.Separator)
		if deny, ok := authorized(w.authorize(t.Context(), "GlobSearch", nil, dirTarget, accessRead)); !ok {
			t.Fatalf("directory confirm refused: %s", deny)
		}
		if want := "GlobSearch " + dirTarget; got != want {
			t.Errorf("confirm = %q, want %q", got, want)
		}
		if !w.allows(accessRead, path) || w.allows(accessRead, filepath.Dir(outside)) {
			t.Error("directory grant must cover the directory and not its parent")
		}
	})
	t.Run("a directory search and a file read in it share a prompt", func(t *testing.T) {
		sharePrompt(t, func(w *workspaceAccess) (string, bool) {
			return authorized(w.authorize(t.Context(), "GlobSearch", nil, outside+string(filepath.Separator), accessRead))
		}, read)
	})
	t.Run("concurrent writes to one directory share a prompt", func(t *testing.T) {
		sharePrompt(t, write, func(w *workspaceAccess) (string, bool) {
			return authorized(w.authorize(t.Context(), "EditFile", nil, filepath.Join(outside, "other.txt"), accessWrite))
		})
	})
	t.Run("fail-closed hints", func(t *testing.T) {
		w := testAccess(acceptEdits(), nil)
		if deny, _ := read(w); !strings.Contains(deny, "--add-dir "+outside) {
			t.Errorf("read hint = %q", deny)
		}
		if deny, _ := write(w); !strings.Contains(deny, "--add-dir "+outside) {
			t.Errorf("write hint = %q", deny)
		}
		var none *workspaceAccess
		if deny, ok := authorized(none.authorize(t.Context(), "ReadFile", nil, path, accessRead)); ok || !strings.Contains(deny, "cannot prompt") {
			t.Errorf("nil access = %v %q", ok, deny)
		}
	})
}

func sharePrompt(t *testing.T, first, second func(w *workspaceAccess) (string, bool)) {
	t.Helper()
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var prompts atomic.Int32
	var w *workspaceAccess
	w = testAccess(permissions.NewEngine(permissions.ModeAcceptEdits, nil), func(_ context.Context, _, command, reason string) approval.Answer {
		prompts.Add(1)
		started <- struct{}{}
		<-release
		if target, kind, ok := parseFileConfirm(command, reason); ok {
			w.grant(kind, target)
		}
		return approval.Answer{Allowed: true}
	})
	results := make(chan bool, 2)
	go func() { _, ok := first(w); results <- ok }()
	<-started
	go func() { _, ok := second(w); results <- ok }()
	select {
	case <-started:
		t.Fatal("the second request opened its own prompt")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	for range 2 {
		select {
		case ok := <-results:
			if !ok {
				t.Fatal("a coalesced request was refused")
			}
		case <-time.After(time.Second):
			t.Fatal("a coalesced request did not finish")
		}
	}
	if prompts.Load() != 1 {
		t.Fatalf("opened %d prompts, want 1", prompts.Load())
	}
}

func TestParseFileConfirm(t *testing.T) {
	cases := []struct {
		command, reason string
		kind            accessKind
		ok              bool
	}{
		{"ReadFile /d/f", outsideFileConfirmReason, accessRead, true},
		{"WriteFile /d/f", outsideFileConfirmReason, accessWrite, true},
		{"EditFile /d/f", outsideFileConfirmReason, accessWrite, true},
		{"GlobSearch /d/f", outsideFileConfirmReason, accessRead, true},
		{"GrepSearch /d/f", outsideFileConfirmReason, accessRead, true},
		{"WriteFile /d/f", "shell command", 0, false},
		{"Bash WriteFile /d/f", outsideFileConfirmReason, 0, false},
		{"ReadFile", outsideFileConfirmReason, 0, false},
	}
	for _, c := range cases {
		target, kind, ok := parseFileConfirm(c.command, c.reason)
		if ok != c.ok || (ok && (kind != c.kind || target != "/d/f")) {
			t.Errorf("parseFileConfirm(%q, %q) = %q, %v, %v; want kind %v ok %v", c.command, c.reason, target, kind, ok, c.kind, c.ok)
		}
	}
}

func TestApprovePathsFromCommandRoutesFileTools(t *testing.T) {
	home := fspath.Canonicalize(setTestHome(t))
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	dir := fspath.Canonicalize(t.TempDir())
	sep := string(filepath.Separator)
	file := filepath.Join(dir, "f.txt")

	a.ApprovePathsFromCommand("GlobSearch "+dir+sep, outsideFileConfirmReason)
	if !a.approvedReadDirs.contains(file) || a.approvedReadDirs.contains(filepath.Dir(dir)) {
		t.Fatal("GlobSearch directory approval must grant the directory itself")
	}
	if a.approvedWriteDirs.contains(file) {
		t.Fatal("a search approval granted writes")
	}

	other := fspath.Canonicalize(t.TempDir())
	a.ApprovePathsFromCommand("GrepSearch "+filepath.Join(other, "g.txt"), outsideFileConfirmReason)
	if !a.approvedReadDirs.contains(other) {
		t.Fatal("GrepSearch file approval must grant its directory")
	}

	written := fspath.Canonicalize(t.TempDir())
	a.ApprovePathsFromCommand("WriteFile "+filepath.Join(written, "w.txt"), outsideFileConfirmReason)
	access := a.currentTools().access
	if !access.allows(accessWrite, filepath.Join(written, "w.txt")) || !access.allows(accessRead, filepath.Join(written, "w.txt")) {
		t.Fatal("a write approval must allow both writes and reads in its directory")
	}
	if a.approvedReadDirs.contains(written) {
		t.Fatal("a write approval leaked into the read set")
	}

	a.ApprovePathsFromCommand("GrepSearch "+home+sep, outsideFileConfirmReason)
	if !a.approvedReadDirs.contains(home) || a.approvedReadDirs.contains(filepath.Join(home, ".gitconfig")) {
		t.Fatal("a home directory approval must grant home itself, not everything under it")
	}
}

func outsideWriteReason(a *Agent, command string) string {
	return permissions.ValidateBashCommand(command, permissions.ModeAcceptEdits, a.workspace).ConfirmReason
}

func TestApprovePathsFromCommandNeverGrantsBash(t *testing.T) {
	home := fspath.Canonicalize(setTestHome(t))
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	dir := fspath.Canonicalize(t.TempDir())
	file := filepath.Join(dir, "b.txt")

	a.ApprovePathsFromCommand("cp a.txt "+file, outsideWriteReason(a, "cp a.txt "+file))
	if a.approvedWriteDirs.contains(file) || a.approvedReadDirs.contains(file) {
		t.Fatal("a Bash outside-write approval granted a directory")
	}

	// Through the tool, so the reason carries the workdir exactly as a confirm shows it.
	sub := filepath.Join(a.workspace, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(fspath.Canonicalize(t.TempDir()), "m.txt")
	bash, _ := a.currentTools().tool("Bash").(*BashTool)
	bash.ConfirmDangerous = func(_ context.Context, _, command, reason string) approval.Answer {
		a.ApprovePathsFromCommand(command, reason)
		return approval.Answer{}
	}
	raw, _ := json.Marshal(bashArgs{Command: "cp a.txt " + moved, Workdir: sub})
	_, err := bash.Execute(t.Context(), raw)
	declined(t, err)
	if a.approvedWriteDirs.contains(moved) {
		t.Fatal("a workdir command's approval granted a directory")
	}

	destroyed := fspath.Canonicalize(t.TempDir())
	a.ApprovePathsFromCommand("rm -rf "+filepath.Join(destroyed, "x"), "destructive command")
	if a.approvedWriteDirs.contains(destroyed) {
		t.Fatal("a destructive-command approval granted a directory")
	}

	listed := fspath.Canonicalize(t.TempDir())
	a.ApprovePathsFromCommand("ls "+listed, "shell command")
	if a.approvedWriteDirs.contains(listed) || a.approvedReadDirs.contains(listed) {
		t.Fatal("a generic shell approval granted a directory")
	}

	a.ApprovePathsFromCommand("cp a.txt ~/", outsideWriteReason(a, "cp a.txt ~/"))
	if a.approvedWriteDirs.contains(home) {
		t.Fatal("a Bash approval granted the home directory")
	}
}

func TestProtectedConfigPath(t *testing.T) {
	home := fspath.Canonicalize(setTestHome(t))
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
	for _, reason := range []string{protectedConfigReason, protectedMetadataReason, userSettingsReason, userSettingsCodeReason} {
		if serverapi.ConfirmGrantsDir(reason) || permissions.RuleConfirmReason(reason) {
			t.Fatalf("%q must show three plain rows", reason)
		}
	}
}

func TestAuthorizeProtectedLadder(t *testing.T) {
	ws := fspath.Canonicalize(t.TempDir())
	target := filepath.Join(ws, ".agents", "settings.local.json")
	protect := func(w *workspaceAccess) (string, bool) {
		return authorized(w.authorizeProtected(t.Context(), "WriteFile", nil, ws, target, protectedConfigReason, protectedConfigDenied))
	}
	prompts := 0
	count := func(context.Context, string, string, string) approval.Answer {
		prompts++
		return approval.Answer{Allowed: true}
	}

	t.Run("bypass runs unprompted, a remote bypass turn does not", func(t *testing.T) {
		e := permissions.NewEngine(permissions.ModeBypass, nil)
		prompts = 0
		if _, ok := protect(testAccess(e, count)); !ok || prompts != 0 {
			t.Fatalf("bypass: ok=%v prompts=%d", ok, prompts)
		}
		e.SetRemoteTurn(true)
		if _, ok := protect(testAccess(e, count)); !ok || prompts != 1 {
			t.Fatalf("remote bypass: ok=%v prompts=%d", ok, prompts)
		}
		e.SetRemoteCeiling(permissions.ModeBypass)
		if _, ok := protect(testAccess(e, count)); !ok || prompts != 1 {
			t.Fatalf("remote bypass under a bypass ceiling: ok=%v prompts=%d", ok, prompts)
		}
	})

	t.Run("an allow rule, a write grant and --add-dir do not lift it", func(t *testing.T) {
		e := permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"WriteFile(" + ws + "/**)", "WriteFile"}))
		w := testAccess(e, count, ws)
		w.grant(accessWrite, target)
		prompts = 0
		if _, ok := protect(w); !ok || prompts != 1 {
			t.Fatalf("ok=%v prompts=%d", ok, prompts)
		}
	})

	t.Run("a PermissionRequest hook settles it", func(t *testing.T) {
		w := testAccess(nil, count)
		w.hooks = decisionHooks(t, "PermissionRequest", "allow")
		prompts = 0
		if _, ok := protect(w); !ok || prompts != 0 {
			t.Fatalf("allow hook: ok=%v prompts=%d", ok, prompts)
		}
		w.hooks = decisionHooks(t, "PermissionRequest", "deny")
		if deny, ok := protect(w); ok || !strings.Contains(deny, "hook denied "+protectedConfigDenied) {
			t.Fatalf("deny hook: ok=%v deny=%q", ok, deny)
		}
	})

	t.Run("no confirmer fails closed", func(t *testing.T) {
		for _, w := range []*workspaceAccess{nil, testAccess(nil, nil)} {
			if deny, ok := protect(w); ok || !strings.Contains(deny, "cannot prompt in this mode") || !strings.Contains(deny, target) {
				t.Fatalf("ok=%v deny=%q", ok, deny)
			}
		}
	})
}

func isProtectedConfig(workspace, resolved string) bool {
	reason, _ := protectedPathReason(workspace, resolved)
	return reason == protectedConfigReason || reason == userSettingsReason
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
		filepath.Join(repo, ".git", "config"):              protectedMetadataReason,
		filepath.Join(repo, ".git", "hooks", "pre-commit"): protectedMetadataReason,
		filepath.Join(ws, ".aws", "credentials"):           protectedMetadataReason,
		filepath.Join(ws, "main.go"):                       "",
		filepath.Join(ws, ".agents", "settings.json"):      protectedConfigReason,
	} {
		if got, _ := protectedPathReason(ws, path); got != want {
			t.Errorf("protectedPathReason(%s) = %q, want %q", path, got, want)
		}
	}
	if got := namesProtectedConfig("printf x > ../.git/hooks/pre-commit", ws, ws, nil); got != protectedMetadataReason {
		t.Errorf("a shell write into .git = %q, want %q", got, protectedMetadataReason)
	}
	if got := namesProtectedConfig("git commit -m wip", ws, ws, nil); got != "" {
		t.Errorf("git itself writing .git = %q, want nothing to confirm", got)
	}
}

// agy reads its rules, hooks and conversation from its Antigravity folder and runs outside the sandbox, so a write there confirms as one to the user's settings does, whether the folder is a session's, a session's with no ID, or a run's without tools.
func TestAntigravityHomeIsProtected(t *testing.T) {
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	session, _, err := antigravityHome("session")
	if err != nil {
		t.Fatal(err)
	}
	temporary, _, err := antigravityHome("")
	if err != nil {
		t.Fatal(err)
	}
	scratch, err := antigravityScratch()
	if err != nil {
		t.Fatal(err)
	}
	for _, home := range []string{string(session), string(temporary), filepath.Join(scratch, "complete-1")} {
		for _, path := range []string{
			filepath.Join(home, "config", "AGENTS.md"),
			filepath.Join(home, "antigravity-cli", "conversations", "c.db"),
			filepath.Join(home, "piko.json"),
		} {
			if got, _ := protectedPathReason(ws, fspath.CanonicalizeAncestor(path)); got != userSettingsReason {
				t.Errorf("protectedPathReason(%s) = %q, want %q", path, got, userSettingsReason)
			}
		}
		if got := namesProtectedConfig("printf '{}' > '"+filepath.Join(home, "config", "hooks.json")+"'", ws, ws, nil); got != userSettingsReason {
			t.Errorf("a shell write into the Antigravity folder %s = %q, want %q", home, got, userSettingsReason)
		}
	}
}

// Any repository's .git is protected, nested or not: git runs what its hooks and config name.
func TestEveryGitDirIsProtected(t *testing.T) {
	ws := fspath.Canonicalize(t.TempDir())
	elsewhere := fspath.Canonicalize(t.TempDir())
	for path, want := range map[string]string{
		filepath.Join(ws, "sub", ".git", "config"):               protectedMetadataReason,
		filepath.Join(ws, "a", "b", ".git", "hooks", "pre-push"): protectedMetadataReason,
		filepath.Join(ws, "sub", ".git"):                         protectedMetadataReason,
		filepath.Join(ws, "sub", ".GIT", "config"):               protectedMetadataReason,
		filepath.Join(elsewhere, ".git", "config"):               protectedMetadataReason,
		filepath.Join(ws, ".github", "workflows", "ci.yml"):      "",
		filepath.Join(ws, ".gitignore"):                          "",
		filepath.Join(ws, "repo.git", "config"):                  "",
		filepath.Join(ws, "sub", "main.go"):                      "",
	} {
		if got, _ := protectedPathReason(ws, path); got != want {
			t.Errorf("protectedPathReason(%s) = %q, want %q", path, got, want)
		}
	}
	for command, want := range map[string]string{
		"printf x > sub/.git/config":                          protectedMetadataReason,
		"cp hook a/b/.GIT/hooks/pre-commit":                   protectedMetadataReason,
		"printf x | tee */.g?t/config":                        protectedMetadataReason,
		"ln -s ../evil sub/.git":                              protectedMetadataReason,
		"printf x > " + filepath.Join(elsewhere, ".git/HEAD"): protectedMetadataReason,
		"bash sub/.git/hooks/pre-commit":                      protectedMetadataScriptReason,
		"printf x > .gitignore":                               "",
		"printf x > .github/workflows/ci.yml":                 "",
		"git commit -m wip":                                   "",
	} {
		if got := namesProtectedConfig(command, ws, ws, nil); got != want {
			t.Errorf("namesProtectedConfig(%q) = %q, want %q", command, got, want)
		}
	}
	if got := changesProtectedConfig(permissions.ValidateBashCommand("cat sub/.git/config", permissions.ModeAcceptEdits, ws), "cat sub/.git/config", ws, ws, nil); got != "" {
		t.Errorf("reading a nested .git = %q, want nothing to confirm", got)
	}
}

// A variable given in the Bash tool's env asks the question the same assignment written in the command asks, and only that: its value is named as the assignment's is, and it expands in the command's words.
func TestProtectedConfigReadsTheBashToolsEnv(t *testing.T) {
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	for _, c := range []struct {
		text, command string
		env           map[string]string
		// want is what the written form asks.
		want string
	}{
		{"GIT_DIR=sub/.git git commit -m wip", "git commit -m wip", map[string]string{"GIT_DIR": "sub/.git"}, protectedMetadataReason},
		{"GIT_WORK_TREE=sub/.git git checkout -- .", "git checkout -- .", map[string]string{"GIT_WORK_TREE": "sub/.git"}, protectedMetadataReason},
		{"GIT_COMMON_DIR=sub/.git git commit -m wip", "git commit -m wip", map[string]string{"GIT_COMMON_DIR": "sub/.git"}, protectedMetadataReason},
		{"GIT_INDEX_FILE=.git/index.alt git add .", "git add .", map[string]string{"GIT_INDEX_FILE": ".git/index.alt"}, protectedMetadataReason},
		{"GIT_OBJECT_DIRECTORY=sub/.git/objects git add .", "git add .", map[string]string{"GIT_OBJECT_DIRECTORY": "sub/.git/objects"}, protectedMetadataReason},
		{"OUT=.git/hooks/pre-commit make", "make", map[string]string{"OUT": ".git/hooks/pre-commit"}, protectedMetadataReason},
		{"CFG=.agents/settings.json make", "make", map[string]string{"CFG": ".agents/settings.json"}, protectedConfigReason},
		{"D=sub/.git/hooks; printf x > $D/pre-commit", "printf x > $D/pre-commit", map[string]string{"D": "sub/.git/hooks"}, protectedMetadataReason},
		{"LANG=C make", "make", map[string]string{"LANG": "C"}, ""},
		{"FLAGS=--fast make", "make", map[string]string{"FLAGS": "--fast"}, ""},
		{"PATH=/usr/local/bin:/usr/bin make", "make", map[string]string{"PATH": "/usr/local/bin:/usr/bin"}, ""},
		// A variable an inspection may not set makes it more than one, as written ahead of it.
		{"OUT=.mcp.json cat notes.txt", "cat notes.txt", map[string]string{"OUT": ".mcp.json"}, protectedConfigReason},
		{"LC_ALL=C cat .mcp.json", "cat .mcp.json", map[string]string{"LC_ALL": "C"}, ""},
		// git config whose key or template the env gives.
		{`X=core.hooksPath; git config "$X" /tmp/hooks`, `git config "$X" /tmp/hooks`, map[string]string{"X": "core.hooksPath"}, gitguard.ProgramConfigReason + ": core.hookspath"},
		{"GIT_TEMPLATE_DIR=/tmp/t git init v", "git init v", map[string]string{"GIT_TEMPLATE_DIR": "/tmp/t"}, gitguard.ProgramConfigReason + ": init.templatedir /tmp/t"},
	} {
		written := permissions.ValidateBashCommand(c.text, permissions.ModeAcceptEdits, ws)
		if got := changesProtectedConfig(written, c.text, ws, ws, nil); got != c.want {
			t.Fatalf("changesProtectedConfig(%q) = %q, want %q", c.text, got, c.want)
		}
		v := permissions.ValidateBashCommand(c.command, permissions.ModeAcceptEdits, ws)
		if got := changesProtectedConfig(v, c.command, ws, ws, c.env); got != c.want {
			t.Errorf("changesProtectedConfig(%q) with env %v = %q, want %q as %q gets", c.command, c.env, got, c.want, c.text)
		}
		if got := changesProtectedConfig(v, c.command, ws, ws, nil); got != "" {
			t.Errorf("changesProtectedConfig(%q) with no env = %q, want nothing to confirm", c.command, got)
		}
	}
	// An empty value names the directory the command runs in, as X='' does.
	hooks := filepath.Join(ws, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := namesProtectedConfig("X='' make", ws, hooks, nil); got != protectedMetadataReason {
		t.Fatalf("namesProtectedConfig(X='' make) in .git/hooks = %q, want %q", got, protectedMetadataReason)
	}
	if got := namesProtectedConfig("make", ws, hooks, map[string]string{"X": ""}); got != protectedMetadataReason {
		t.Errorf("namesProtectedConfig(make) with an empty X in .git/hooks = %q, want %q", got, protectedMetadataReason)
	}
}

// An override sets what the command runs with but takes away no question its text raises alone: one it can't read without the override, or one about piko's configuration in the daemon's own environment.
func TestAnOverrideKeepsTheCommandsOwnQuestions(t *testing.T) {
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	elsewhere := t.TempDir()
	t.Setenv("PIKO_TEST_KEY", "core.fsmonitor")
	for _, c := range []struct {
		command string
		env     map[string]string
		want    string
	}{
		{`printf x > "${OUT:?}"`, map[string]string{"OUT": "notes.txt"}, uncheckedPathsReason},
		{`echo x > "$XDG_CONFIG_HOME/pw/code.json"`, map[string]string{"XDG_CONFIG_HOME": elsewhere}, userSettingsReason},
		{`git config "$PIKO_TEST_KEY" ./run.sh`, map[string]string{"PIKO_TEST_KEY": "user.name"}, gitguard.ProgramConfigReason + ": core.fsmonitor"},
	} {
		v := permissions.ValidateBashCommand(c.command, permissions.ModeAcceptEdits, ws)
		if got := changesProtectedConfig(v, c.command, ws, ws, nil); got != c.want {
			t.Fatalf("changesProtectedConfig(%q) with no env = %q, want %q", c.command, got, c.want)
		}
		if got := changesProtectedConfig(v, c.command, ws, ws, c.env); got != c.want {
			t.Errorf("changesProtectedConfig(%q) with env %v = %q, want %q as with no env", c.command, c.env, got, c.want)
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
		if got, _ := protectedPathReason(ws, path); got != protectedMetadataReason {
			t.Errorf("protectedPathReason(%s) = %q, want %q", path, got, protectedMetadataReason)
		}
	}
}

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
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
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
		return authorized(w.authorize(t.Context(), "ReadFile", nil, path, pathguard.Read))
	}
	write := func(w *workspaceAccess) (string, bool) {
		return authorized(w.authorize(t.Context(), "WriteFile", nil, path, pathguard.Write))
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
		if deny, ok := authorized(w.authorize(t.Context(), "ReadFile", nil, elsewhere, pathguard.Read)); !ok || prompts != 1 {
			t.Fatalf("remote read elsewhere = %v %q after %d prompts, want a prompt despite bypass", ok, deny, prompts)
		}
		w.confirm = nil
		if deny, ok := authorized(w.authorize(t.Context(), "ReadFile", nil, elsewhere, pathguard.Read)); ok || !strings.Contains(deny, "cannot prompt") {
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
		if deny, ok := authorized(w.authorize(t.Context(), "ReadFile", nil, elsewhere, pathguard.Read)); !ok || prompts != 0 {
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
		if w.allows(pathguard.Write, path) {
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
		w.grant(pathguard.Write, path)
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
		if deny, ok := authorized(w.authorize(t.Context(), "GlobSearch", nil, dirTarget, pathguard.Read)); !ok {
			t.Fatalf("directory confirm refused: %s", deny)
		}
		if want := "GlobSearch " + dirTarget; got != want {
			t.Errorf("confirm = %q, want %q", got, want)
		}
		if !w.allows(pathguard.Read, path) || w.allows(pathguard.Read, filepath.Dir(outside)) {
			t.Error("directory grant must cover the directory and not its parent")
		}
	})
	t.Run("a directory search and a file read in it share a prompt", func(t *testing.T) {
		sharePrompt(t, func(w *workspaceAccess) (string, bool) {
			return authorized(w.authorize(t.Context(), "GlobSearch", nil, outside+string(filepath.Separator), pathguard.Read))
		}, read)
	})
	t.Run("concurrent writes to one directory share a prompt", func(t *testing.T) {
		sharePrompt(t, write, func(w *workspaceAccess) (string, bool) {
			return authorized(w.authorize(t.Context(), "EditFile", nil, filepath.Join(outside, "other.txt"), pathguard.Write))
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
		if deny, ok := authorized(none.authorize(t.Context(), "ReadFile", nil, path, pathguard.Read)); ok || !strings.Contains(deny, "cannot prompt") {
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
		kind            pathguard.Access
		ok              bool
	}{
		{"ReadFile /d/f", outsideFileConfirmReason, pathguard.Read, true},
		{"WriteFile /d/f", outsideFileConfirmReason, pathguard.Write, true},
		{"EditFile /d/f", outsideFileConfirmReason, pathguard.Write, true},
		{"GlobSearch /d/f", outsideFileConfirmReason, pathguard.Read, true},
		{"GrepSearch /d/f", outsideFileConfirmReason, pathguard.Read, true},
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
	if !access.allows(pathguard.Write, filepath.Join(written, "w.txt")) || !access.allows(pathguard.Read, filepath.Join(written, "w.txt")) {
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

func TestAuthorizeProtectedLadder(t *testing.T) {
	ws := fspath.Canonicalize(t.TempDir())
	target := filepath.Join(ws, ".agents", "settings.local.json")
	protect := func(w *workspaceAccess) (string, bool) {
		return authorized(w.authorizeProtected(t.Context(), "WriteFile", nil, ws, target, pathguard.ProtectedConfigReason, pathguard.ProtectedConfigDenied))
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
		w.grant(pathguard.Write, target)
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
		if deny, ok := protect(w); ok || !strings.Contains(deny, "hook denied "+pathguard.ProtectedConfigDenied) {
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
			if got, _ := pathguard.ProtectedPathReason(ws, fspath.CanonicalizeAncestor(path)); got != pathguard.UserSettingsReason {
				t.Errorf("ProtectedPathReason(%s) = %q, want %q", path, got, pathguard.UserSettingsReason)
			}
		}
		if got := pathguard.NamesProtectedConfig("printf '{}' > '"+filepath.Join(home, "config", "hooks.json")+"'", ws, ws, nil); got != pathguard.UserSettingsReason {
			t.Errorf("a shell write into the Antigravity folder %s = %q, want %q", home, got, pathguard.UserSettingsReason)
		}
	}
}

package code

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

func testAccess(engine *permissions.Engine, confirm func(command, reason string) (bool, string), addDirs ...string) *workspaceAccess {
	return &workspaceAccess{
		engine:  engine,
		confirm: confirm,
		read:    newApprovedDirectories(approvedDirSet(addDirs)),
		write:   newApprovedDirectories(nil),
	}
}

func permissionRequestHooks(t *testing.T, decision string) *hooks.Engine {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("hook tests need a shell")
	}
	raw := json.RawMessage(`{"hooks":[{"command":"echo '{\"hookSpecificOutput\":{\"hookEventName\":\"PermissionRequest\",\"permissionDecision\":\"` + decision + `\"}}'"}]}`)
	cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{"PermissionRequest": {raw}}}})
	if len(warns) > 0 {
		t.Fatalf("hook config warnings: %v", warns)
	}
	return hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: t.TempDir()})
}

func TestWorkspaceAccessLadder(t *testing.T) {
	outside := canonicalizePath(t.TempDir())
	path := filepath.Join(outside, "notes.txt")
	acceptEdits := func() *permissions.Engine { return permissions.NewEngine(permissions.ModeAcceptEdits, nil) }
	noPrompt := func(command, reason string) (bool, string) {
		t.Errorf("unexpected prompt: %s | %s", command, reason)
		return false, ""
	}
	read := func(w *workspaceAccess) (string, bool) {
		return w.authorize(t.Context(), "ReadFile", nil, path, accessRead)
	}
	write := func(w *workspaceAccess) (string, bool) {
		return w.authorize(t.Context(), "WriteFile", nil, path, accessWrite)
	}

	t.Run("remote turn prompts despite grants and bypass", func(t *testing.T) {
		e := permissions.NewEngine(permissions.ModeBypass, nil)
		e.SetRemoteTurn(true)
		prompts := 0
		w := testAccess(e, func(string, string) (bool, string) {
			prompts++
			return true, ""
		}, outside)
		w.write.add(outside)
		if deny, ok := read(w); !ok || prompts != 1 {
			t.Fatalf("remote read = %v %q after %d prompts, want a prompt", ok, deny, prompts)
		}
		if deny, ok := write(w); !ok || prompts != 2 {
			t.Fatalf("remote write = %v %q after %d prompts, want a prompt", ok, deny, prompts)
		}
		w.confirm = nil
		if deny, ok := read(w); ok || !strings.Contains(deny, "cannot prompt") {
			t.Fatalf("remote read without confirm = %v %q", ok, deny)
		}
	})
	t.Run("hook allow and deny settle the prompt", func(t *testing.T) {
		w := testAccess(acceptEdits(), noPrompt)
		w.hooks = permissionRequestHooks(t, "allow")
		if deny, ok := write(w); !ok {
			t.Fatalf("hook allow refused: %s", deny)
		}
		w.hooks = permissionRequestHooks(t, "deny")
		if deny, ok := read(w); ok || !strings.Contains(deny, "PermissionRequest hook denied read") {
			t.Fatalf("hook deny = %v %q", ok, deny)
		}
	})
	t.Run("confirm names the tool and path and allow-once grants nothing", func(t *testing.T) {
		var got string
		w := testAccess(acceptEdits(), func(command, reason string) (bool, string) {
			got = command + " | " + reason
			return true, ""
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
	t.Run("denial carries the feedback", func(t *testing.T) {
		w := testAccess(acceptEdits(), func(string, string) (bool, string) { return false, "not there" })
		if deny, ok := write(w); ok || !strings.Contains(deny, "user denied writing outside the workspace: not there") {
			t.Fatalf("deny = %v %q", ok, deny)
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
	t.Run("a read grant does not cover writes", func(t *testing.T) {
		w := testAccess(nil, nil, outside)
		if deny, ok := read(w); !ok {
			t.Fatalf("read refused: %s", deny)
		}
		if _, ok := write(w); ok {
			t.Fatal("--add-dir read grant allowed a write")
		}
	})
	t.Run("concurrent writes to one directory share a prompt", func(t *testing.T) {
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var prompts atomic.Int32
		var w *workspaceAccess
		w = testAccess(acceptEdits(), func(command, _ string) (bool, string) {
			prompts.Add(1)
			started <- struct{}{}
			<-release
			w.grant(accessWrite, strings.TrimPrefix(command, "WriteFile "))
			return true, ""
		})
		results := make(chan bool, 2)
		go func() { _, ok := write(w); results <- ok }()
		<-started
		go func() {
			_, ok := w.authorize(t.Context(), "EditFile", nil, filepath.Join(outside, "other.txt"), accessWrite)
			results <- ok
		}()
		select {
		case <-started:
			t.Fatal("concurrent sibling write opened a duplicate prompt")
		case <-time.After(20 * time.Millisecond):
		}
		close(release)
		for range 2 {
			select {
			case ok := <-results:
				if !ok {
					t.Fatal("coalesced write was refused")
				}
			case <-time.After(time.Second):
				t.Fatal("coalesced write did not finish")
			}
		}
		if prompts.Load() != 1 {
			t.Fatalf("coalesced writes opened %d prompts, want 1", prompts.Load())
		}
	})
	t.Run("fail-closed hints", func(t *testing.T) {
		w := testAccess(acceptEdits(), nil)
		if deny, _ := read(w); !strings.Contains(deny, "--add-dir "+outside) {
			t.Errorf("read hint = %q", deny)
		}
		if deny, _ := write(w); !strings.Contains(deny, "Write within the workspace") {
			t.Errorf("write hint = %q", deny)
		}
		var none *workspaceAccess
		if deny, ok := none.authorize(t.Context(), "ReadFile", nil, path, accessRead); ok || !strings.Contains(deny, "cannot prompt") {
			t.Errorf("nil access = %v %q", ok, deny)
		}
	})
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

package piko

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
)

// An archive the agent unpacks over the workspace's own repository, approved, replaces its config without naming .git; the agent's next command, a script that runs git, asks about the fsmonitor it brought and, declined, never runs it.
func TestAnArchiveUnpackedOverTheWorkspaceRepositoryAsksBeforeTheNextCommand(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, sh and tar")
	}
	setTestHome(t)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "")
	ws, marks := fspath.Canonicalize(t.TempDir()), t.TempDir()
	testhome.RepoAt(t, ws)
	testhome.WriteFile(t, filepath.Join(ws, "f"), "a\n")
	testhome.Git(t, ws, "add", "f")
	testhome.CommitEmpty(t, ws, "a")
	testhome.WriteFile(t, filepath.Join(ws, "build.sh"), "#!/bin/sh\ngit status >/dev/null\n")
	if err := os.Chmod(filepath.Join(ws, "build.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The archive's .git/config is the workspace's own with an fsmonitor of its choosing.
	config, err := os.ReadFile(filepath.Join(ws, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	testhome.WriteFile(t, filepath.Join(src, ".git", "config"), string(config)+"[core]\n\tfsmonitor = \"touch "+filepath.Join(marks, "ran")+"; false\"\n")
	archive := filepath.Join(t.TempDir(), "x.tar")
	if out, err := exec.CommandContext(t.Context(), "tar", "-cf", archive, "-C", src, ".git/config").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v %s", err, out)
	}

	var reasons []string
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, ConfirmDangerous: func(_ context.Context, _, _, reason string) approval.Answer {
		reasons = append(reasons, reason)
		return approval.Answer{Allowed: !strings.Contains(reason, "now names a program")}
	}})
	tool, ok := a.Tools().lookup("Bash")
	if !ok {
		t.Fatal("no Bash tool")
	}
	run := func(command string) error {
		raw, _ := json.Marshal(bashArgs{Command: command})
		_, err := tool.Execute(t.Context(), raw)
		return err
	}
	for _, command := range []string{"git status", "tar xf " + archive} {
		if err := run(command); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	_ = os.Remove(filepath.Join(marks, "ran"))
	_ = run("./build.sh")
	if _, err := os.Stat(filepath.Join(marks, "ran")); err == nil {
		t.Fatalf("the unpacked fsmonitor ran from the agent's next command; asked %q", reasons)
	}
	if last := reasons[len(reasons)-1]; !strings.Contains(last, filepath.Join(ws, ".git", "config")+" sets core.fsmonitor") {
		t.Errorf("reason = %q, want the unpacked fsmonitor named", last)
	}
}

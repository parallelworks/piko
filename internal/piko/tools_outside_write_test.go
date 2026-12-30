package piko

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
)

func outsideWriteArgs(t *testing.T, path, content string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(writeFileArgs{Path: path, Content: content})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// An outside-workspace write asks the user instead of failing flat; approval
// writes the file, denial reports the denial to the model.
func TestWriteFileOutsideWorkspacePrompts(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "elsewhere", "note.txt")
	var confirmed []string
	allow := true
	tool := &WriteFileTool{workspace: t.TempDir(),
		access: testAccess(nil, func(_ context.Context, _, command, reason string) approval.Answer {
			confirmed = append(confirmed, command+" | "+reason)
			return approval.Answer{Allowed: allow, DenyMessage: "keep it in the repo"}
		})}

	out, err := tool.Execute(t.Context(), outsideWriteArgs(t, outside, "hi"))
	if err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("approved outside write = %q, %v", out, err)
	}
	if len(confirmed) != 1 || !strings.HasPrefix(confirmed[0], "WriteFile ") || !strings.Contains(confirmed[0], "note.txt") || !strings.Contains(confirmed[0], "outside the workspace") {
		t.Fatalf("confirm request = %v", confirmed)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("approved file not written")
	}

	allow = false
	denied := filepath.Join(filepath.Dir(outside), "denied.txt")
	_, err = tool.Execute(t.Context(), outsideWriteArgs(t, denied, "no"))
	declined(t, err)
	if _, err := os.Stat(denied); err == nil {
		t.Fatal("denied file was still written")
	}
}

// With no way to ask (one-shot mode), outside writes fail closed.
func TestWriteFileOutsideWorkspaceFailsClosedWithoutConfirm(t *testing.T) {
	tool := &WriteFileTool{workspace: t.TempDir(), access: testAccess(nil, nil)}
	out, err := tool.Execute(t.Context(), outsideWriteArgs(t, filepath.Join(t.TempDir(), "x.txt"), "hi"))
	if err != nil || !strings.Contains(out, "cannot prompt in this mode") {
		t.Fatalf("fail-closed result = %q, %v", out, err)
	}
}

// An AllowDir approval on a WriteFile confirm covers later writes AND edits in
// that directory: the two write tools share one approved-dir set, routed via
// ApprovePathsFromCommand.
func TestApproveWriteDirCoversWriteAndEdit(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	dir := t.TempDir()
	target := filepath.Join(dir, "out.txt")

	a.ApprovePathsFromCommand("WriteFile "+target, outsideFileConfirmReason)

	var wt *WriteFileTool
	var et *EditFileTool
	for _, tl := range a.tools.tools {
		switch v := tl.(type) {
		case *WriteFileTool:
			wt = v
		case *EditFileTool:
			et = v
		}
	}
	out, err := wt.Execute(t.Context(), outsideWriteArgs(t, target, "before"))
	if err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("write after dir approval = %q, %v (must not prompt)", out, err)
	}
	editRaw, _ := json.Marshal(editFileArgs{Path: target, OldString: "before", NewString: "after"})
	if out, err := et.Execute(t.Context(), editRaw); err != nil || strings.Contains(out, "denied") || strings.Contains(out, "cannot prompt") {
		t.Fatalf("edit after write-dir approval = %q, %v (approval must cover both write tools)", out, err)
	}
}

// A runtime "whitelist this directory" approval must survive a registry rebuild
// (settings toggle, subagent turn end), or the label promising a session grant
// would re-prompt every turn.
func TestApprovedDirSurvivesRebuild(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	dir := t.TempDir()
	target := filepath.Join(dir, "out.txt")

	a.ApprovePathsFromCommand("WriteFile "+target, outsideFileConfirmReason)
	a.rebuildTools()

	var wt *WriteFileTool
	for _, tl := range a.currentTools().snapshot() {
		if v, ok := tl.(*WriteFileTool); ok {
			wt = v
		}
	}
	out, err := wt.Execute(t.Context(), outsideWriteArgs(t, target, "x"))
	if err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("write after rebuild = %q, %v (the dir approval must survive the rebuild)", out, err)
	}
}

// A Bash command whose text begins with "WriteFile " must not be routed to a
// write-directory grant: only a real file-tool confirm (carrying the outside-file
// reason) may approve a directory for the write tools.
func TestBashCommandCannotForgeWriteApproval(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	dir := t.TempDir()
	target := filepath.Join(dir, "out.txt")

	// A Bash approval carries the shell reason, not the outside-file reason.
	a.ApprovePathsFromCommand("WriteFile "+target, "shell command")
	if a.approvedWriteDirs.contains(dir) {
		t.Fatal("a Bash confirm whose text names WriteFile granted the directory")
	}

	var wt *WriteFileTool
	for _, tl := range a.currentTools().snapshot() {
		if v, ok := tl.(*WriteFileTool); ok {
			wt = v
		}
	}
	out, err := wt.Execute(t.Context(), outsideWriteArgs(t, target, "x"))
	if err == nil && strings.Contains(out, "Wrote") {
		t.Fatal("a Bash confirm forged a WriteFile directory approval; the outside write should still prompt/deny")
	}
}

// A path-scoped allowlist entry (WriteFile(/dir/**)) authorizes outside writes
// without prompting, like ReadFile's path-scoped reads.
func TestWriteFileOutsideAllowlistedPath(t *testing.T) {
	dir := t.TempDir()
	engine := permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"WriteFile(" + fspath.Canonicalize(dir) + "/**)"}))
	tool := &WriteFileTool{workspace: t.TempDir(), access: testAccess(engine, nil)}
	out, err := tool.Execute(t.Context(), outsideWriteArgs(t, filepath.Join(dir, "ok.txt"), "hi"))
	if err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("allowlisted outside write = %q, %v", out, err)
	}
}

func TestAddDirSeedsWriteTools(t *testing.T) {
	setTestHome(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "out.txt")
	r := NewToolRegistry(ToolRegistryConfig{Workspace: t.TempDir(), AddDirs: []string{dir}})

	out, err := r.tool("WriteFile").Execute(t.Context(), outsideWriteArgs(t, target, "before"))
	if err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("write into an --add-dir directory = %q, %v (must not prompt)", out, err)
	}
	editRaw, _ := json.Marshal(editFileArgs{Path: target, OldString: "before", NewString: "after"})
	if out, err := r.tool("EditFile").Execute(t.Context(), editRaw); err != nil || strings.Contains(out, "cannot prompt") {
		t.Fatalf("edit in an --add-dir directory = %q, %v", out, err)
	}
	elsewhere := filepath.Join(t.TempDir(), "x.txt")
	if out, err := r.tool("WriteFile").Execute(t.Context(), outsideWriteArgs(t, elsewhere, "hi")); err != nil || !strings.Contains(out, "cannot prompt") {
		t.Fatalf("write outside every --add-dir = %q, %v", out, err)
	}

	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, AddDirs: []string{dir}})
	child := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, AddDirs: []string{dir}, SubagentDepth: 1, approvedReadDirs: root.approvedReadDirs})
	for name, a := range map[string]*Agent{"root": root, "child": child} {
		if !a.approvedWriteDirs.contains(target) {
			t.Errorf("%s did not seed writes from --add-dir", name)
		}
	}
	if root.approvedWriteDirs == child.approvedWriteDirs {
		t.Error("child shares the root's write set")
	}
}

// A directory an agent is given by a symbolic link's path opens to the file tools by that path and by the one it leads to.
func TestAddDirsFollowASymbolicLink(t *testing.T) {
	setTestHome(t)
	dir, link := t.TempDir(), filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, AddDirs: []string{link}})
	asked := recordPrompts(a, false)
	for _, path := range []string{filepath.Join(link, "out.txt"), filepath.Join(dir, "out.txt")} {
		if out := callTool(t, a, "WriteFile", map[string]string{"path": path, "content": "hello"}); !strings.Contains(out, "Wrote") {
			t.Errorf("write to %s = %q", path, out)
		}
		if out := callTool(t, a, "ReadFile", map[string]string{"path": path}); !strings.Contains(out, "hello") {
			t.Errorf("read of %s = %q", path, out)
		}
	}
	if len(*asked) != 0 {
		t.Errorf("asked %q, want nothing asked about an added directory", *asked)
	}
}

func TestBashDirApprovalGrantsNothing(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	dir := t.TempDir()
	target := filepath.Join(dir, "out.txt")

	a.ApprovePathsFromCommand("cp src.txt "+target, outsideWriteReason(a, "cp src.txt "+target))

	if a.approvedWriteDirs.contains(target) {
		t.Fatal("a Bash outside-write approval granted the directory")
	}
	wt, _ := a.currentTools().tool("WriteFile").(*WriteFileTool)
	out, err := wt.Execute(t.Context(), outsideWriteArgs(t, target, "x"))
	if err != nil || !strings.Contains(out, "cannot prompt") {
		t.Fatalf("write after a Bash approval = %q, %v (the directory must still prompt)", out, err)
	}
}

func TestWriteFileDirApprovalDoesNotCoverBash(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	dir := t.TempDir()
	target := filepath.Join(dir, "out.txt")
	if err := os.WriteFile(filepath.Join(ws, "src.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	a.ApprovePathsFromCommand("WriteFile "+target, outsideFileConfirmReason)

	bash, _ := a.currentTools().tool("Bash").(*BashTool)
	var prompts []string
	bash.ConfirmDangerous = func(_ context.Context, _, command, reason string) approval.Answer {
		prompts = append(prompts, reason)
		return approval.Answer{}
	}
	raw, _ := json.Marshal(bashArgs{Command: "cp src.txt " + target})
	_, err := bash.Execute(t.Context(), raw)
	declined(t, err)
	if len(prompts) != 1 || !strings.Contains(prompts[0], serverapi.OutsideWriteConfirmReason) {
		t.Fatalf("prompts = %q, want one out-of-workspace confirm", prompts)
	}
	if _, err := os.Stat(target); err == nil {
		t.Fatal("a denied cp wrote the file")
	}
}

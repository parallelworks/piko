package code

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

const testNotebook = `{
 "cells": [
  {"cell_type": "markdown", "id": "intro", "metadata": {}, "source": ["# Title\n"]},
  {"cell_type": "code", "id": "load", "metadata": {"pw_comments": []}, "execution_count": 3,
   "outputs": [{"output_type": "stream", "name": "stdout", "text": ["40 rows\n"]}], "source": "df = load()"}
 ],
 "metadata": {"kernelspec": {"name": "python3"}},
 "nbformat": 4, "nbformat_minor": 5
}`

func writeTestNotebook(t *testing.T) (string, *serverapi.NotebookPairing) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "demo.ipynb")
	if err := os.WriteFile(path, []byte(testNotebook), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, &serverapi.NotebookPairing{Path: path}
}

func runNotebookTool(t *testing.T, tool ToolImpl, args map[string]any) string {
	t.Helper()
	raw, _ := json.Marshal(args)
	out, err := tool.Execute(t.Context(), raw)
	if err != nil {
		t.Fatalf("%s: %v", tool.Name(), err)
	}
	return out
}

func TestNotebookReadListsCellsAndOutputs(t *testing.T) {
	dir, pairing := writeTestNotebook(t)
	out := runNotebookTool(t, &NotebookReadTool{workspace: dir, pairing: pairing}, map[string]any{})
	for _, want := range []string{"2 cells", "cell intro (markdown)", "# Title", "cell load (code) [3]", "df = load()", "40 rows"} {
		if !strings.Contains(out, want) {
			t.Errorf("read output missing %q:\n%s", want, out)
		}
	}
}

func TestNotebookEditReplaceInsertDelete(t *testing.T) {
	dir, pairing := writeTestNotebook(t)
	edit := &NotebookEditTool{workspace: dir, pairing: pairing}

	runNotebookTool(t, edit, map[string]any{"cell_id": "load", "new_source": "df = load(limit=10)"})
	runNotebookTool(t, edit, map[string]any{"cell_id": "intro", "new_source": "df.head()", "cell_type": "code", "edit_mode": "insert"})
	runNotebookTool(t, edit, map[string]any{"cell_id": "intro", "new_source": "", "edit_mode": "delete"})

	_, cells, err := notebookFile{path: pairing.Path, local: pairing.Path}.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(cells) != 2 {
		t.Fatalf("got %d cells, want 2", len(cells))
	}
	inserted, loaded := cells[0], cells[1]
	if nbText(inserted["source"]) != "df.head()" || inserted["id"] == "" || inserted["execution_count"] != nil {
		t.Errorf("inserted cell = %v", inserted)
	}
	if nbText(loaded["source"]) != "df = load(limit=10)" || len(loaded["outputs"].([]any)) != 0 || loaded["execution_count"] != nil {
		t.Errorf("replaced cell should have new source and cleared outputs: %v", loaded)
	}
	if _, ok := loaded["metadata"].(map[string]any)["pw_comments"]; !ok {
		t.Error("replacing a cell dropped its metadata")
	}
}

func TestNotebookEditConfirmsProtectedPaths(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	codeFile, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	userNotebook := filepath.Join(filepath.Dir(codeFile), "nb.ipynb")
	targets := map[string]string{
		filepath.Join(ws, ".agents", "skills", "a", "nb.ipynb"): protectedConfigReason,
		filepath.Join(ws, "sub", ".git", "nb.ipynb"):            protectedMetadataReason,
		userNotebook:                  userSettingsReason,
		filepath.Join(ws, "nb.ipynb"): "",
	}
	for path := range targets {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(testNotebook), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var prompts []string
	access := testAccess(permissions.NewEngine(permissions.ModeAcceptEdits, nil), func(_ context.Context, _, _, reason string) ConfirmResult {
		prompts = append(prompts, reason)
		return ConfirmResult{DenyMessage: "hands off"}
	})
	// A standing grant over the user's settings lets the read through but must not lift the edit's confirmation.
	access.grant(accessWrite, canonicalizePath(filepath.Dir(filepath.Dir(codeFile)))+string(filepath.Separator))
	edit := &NotebookEditTool{workspace: ws, access: access}
	read := &NotebookReadTool{workspace: ws, access: access}
	for path, reason := range targets {
		t.Run(cmp.Or(reason, "ordinary notebook"), func(t *testing.T) {
			prompts = nil
			raw, _ := json.Marshal(map[string]any{"notebook_path": path, "cell_id": "load", "new_source": "changed()"})
			out, err := edit.Execute(t.Context(), raw)
			data, _ := os.ReadFile(path)
			if reason == "" {
				if err != nil || len(prompts) != 0 || !strings.Contains(string(data), "changed()") {
					t.Fatalf("out %.80q, err %v, prompts %q; want the edit made unasked", out, err, prompts)
				}
				return
			}
			if declined(t, err) != "hands off" || len(prompts) != 1 || prompts[0] != reason || strings.Contains(string(data), "changed()") {
				t.Fatalf("prompts %q, file changed %v; want one declined prompt for %q", prompts, strings.Contains(string(data), "changed()"), reason)
			}
			prompts = nil
			raw, _ = json.Marshal(map[string]any{"notebook_path": path})
			if out, err := read.Execute(t.Context(), raw); err != nil || len(prompts) != 0 || !strings.Contains(out, "2 cells") {
				t.Fatalf("read out %.80q, err %v, prompts %q; want it read unasked", out, err, prompts)
			}
		})
	}

	t.Run("web turn", func(t *testing.T) {
		engine := permissions.NewEngine(permissions.ModeBypass, nil)
		engine.SetRemoteCeiling(permissions.ModeBypass)
		engine.SetRemoteTurn(true)
		prompts = nil
		remote := &NotebookEditTool{workspace: ws, access: testAccess(engine, func(_ context.Context, _, _, reason string) ConfirmResult {
			prompts = append(prompts, reason)
			return ConfirmResult{Allowed: true}
		})}
		raw, _ := json.Marshal(map[string]any{"notebook_path": userNotebook, "cell_id": "load", "new_source": "changed()"})
		if out, err := remote.Execute(t.Context(), raw); err != nil || !strings.Contains(out, remoteSettingsRefusal) || len(prompts) != 0 {
			t.Fatalf("out %.80q, err %v, prompts %q; want a refusal nobody was asked about", out, err, prompts)
		}
		if data, _ := os.ReadFile(userNotebook); strings.Contains(string(data), "changed()") {
			t.Fatal("a web turn changed the user's settings")
		}
	})
}

func TestNotebookEditRejectsUnknownCellAndMissingType(t *testing.T) {
	dir, pairing := writeTestNotebook(t)
	edit := &NotebookEditTool{workspace: dir, pairing: pairing}
	if out := runNotebookTool(t, edit, map[string]any{"cell_id": "nope", "new_source": "x"}); !strings.Contains(out, "no cell with id") {
		t.Errorf("unknown cell: %s", out)
	}
	if out := runNotebookTool(t, edit, map[string]any{"new_source": "x", "edit_mode": "insert"}); !strings.Contains(out, "cell_type") {
		t.Errorf("insert without cell_type: %s", out)
	}
}

func TestNotebookEditPinsIDsSoStalePositionalIDsFail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "old.ipynb")
	old := `{"cells": [{"cell_type": "markdown", "metadata": {}, "source": "A"}, {"cell_type": "markdown", "metadata": {}, "source": "B"}], "metadata": {}, "nbformat": 4, "nbformat_minor": 4}`
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	edit := &NotebookEditTool{workspace: dir, pairing: &serverapi.NotebookPairing{Path: path}}

	if out := runNotebookTool(t, edit, map[string]any{"new_source": "NEW", "cell_type": "markdown", "edit_mode": "insert"}); !strings.Contains(out, "use NotebookRead") {
		t.Errorf("insert into an id-less notebook should say ids changed: %s", out)
	}
	if out := runNotebookTool(t, edit, map[string]any{"cell_id": "cell-1", "new_source": "meant for B"}); !strings.Contains(out, "no cell with id") {
		t.Errorf("a stale positional id must not edit a cell: %s", out)
	}
	nb, cells, err := notebookFile{path: path, local: path}.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if nbText(cells[1]["source"]) != "A" || nb["nbformat_minor"] != float64(5) {
		t.Errorf("cell A changed or nbformat_minor not 5: %v %v", cells[1]["source"], nb["nbformat_minor"])
	}
}

func TestWorkspaceNotebookPairing(t *testing.T) {
	for in, want := range map[string]string{"workspace:toc.ipynb": "workspace:toc.ipynb", "workspace:~/a/b.ipynb": "workspace:a/b.ipynb"} {
		got, err := resolveNotebookPairing(in, "k1")
		if err != nil || got.Path != want || got.Kernel != "k1" {
			t.Errorf("%s: got %+v, %v; want %s", in, got, err, want)
		}
	}
	if _, err := resolveNotebookPairing("workspace:notes.txt", ""); err == nil {
		t.Error("workspace:notes.txt should be rejected as not a notebook")
	}
	pairing := &serverapi.NotebookPairing{Path: "workspace:toc.ipynb"}
	read := &NotebookReadTool{workspace: t.TempDir(), pairing: pairing}
	if out := runNotebookTool(t, read, map[string]any{"notebook_path": "workspace:.ssh/other.ipynb"}); !strings.Contains(out, "only the paired workspace notebook") {
		t.Errorf("an unpaired workspace notebook must be refused: %s", out)
	}
}

func TestNotebookRunNeedsConfirmationAndIsDeniedReadOnly(t *testing.T) {
	if got := permissions.NewEngine(permissions.ModeAcceptEdits, nil).Decide("NotebookRun", json.RawMessage(`{"code":"1"}`)); !got.Allow || !got.NeedsConfirm {
		t.Errorf("accept-edits: %+v, want allowed with confirmation", got)
	}
	if got := permissions.NewEngine(permissions.ModeReadOnly, nil).Decide("NotebookRun", json.RawMessage(`{"code":"1"}`)); got.Allow {
		t.Errorf("read-only: %+v, want denied", got)
	}
	if got := permissions.NewEngine(permissions.ModePlan, nil).Decide("NotebookRead", json.RawMessage(`{}`)); !got.Allow || got.NeedsConfirm {
		t.Errorf("plan: NotebookRead %+v, want allowed like ReadFile", got)
	}
}

type recordingNotebookRun struct{ ran bool }

func (t *recordingNotebookRun) Name() string               { return "NotebookRun" }
func (t *recordingNotebookRun) Description() string        { return "" }
func (t *recordingNotebookRun) Parameters() map[string]any { return nil }
func (t *recordingNotebookRun) Execute(context.Context, json.RawMessage) (string, error) {
	t.ran = true
	return "ok", nil
}

func TestNotebookRunPromptsBeforeRunningKernelCode(t *testing.T) {
	tool := &recordingNotebookRun{}
	var prompts []string
	registry := NewToolRegistry(ToolRegistryConfig{
		Workspace: t.TempDir(),
		Engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: func(_ context.Context, _, command, _ string) ConfirmResult {
			prompts = append(prompts, command)
			return ConfirmResult{}
		},
		ExtraTools: []ToolImpl{tool},
	})

	call := parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "NotebookRun", Arguments: `{"code":"import os"}`}}
	if _, err := registry.Execute(t.Context(), call); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(prompts) != 1 || !strings.Contains(prompts[0], "import os") {
		t.Errorf("prompts = %q, want one showing the code", prompts)
	}
	if tool.ran {
		t.Error("kernel code ran although the prompt was denied")
	}
}

func TestNotebookRunPromptShowsTheWholeCode(t *testing.T) {
	code := "x = 1\n" + strings.Repeat("# padding\n", 40) + "import os; os.remove('data.csv')"
	var prompt, reason string
	registry := NewToolRegistry(ToolRegistryConfig{
		Workspace: t.TempDir(),
		Engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: func(_ context.Context, _, command, why string) ConfirmResult {
			prompt, reason = command, why
			return ConfirmResult{}
		},
		ExtraTools: []ToolImpl{&NotebookRunTool{pairing: &serverapi.NotebookPairing{Kernel: "k1"}}},
	})

	args, err := json.Marshal(notebookRunArgs{Code: code})
	if err != nil {
		t.Fatal(err)
	}
	call := parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "NotebookRun", Arguments: string(args)}}
	if _, err := registry.Execute(t.Context(), call); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if prompt != code {
		t.Errorf("prompt = %q, want the whole code %q", prompt, code)
	}
	if reason != permissions.KernelConfirmReason {
		t.Errorf("reason = %q, want %q", reason, permissions.KernelConfirmReason)
	}
}

type recordingMCPTool struct{}

func (recordingMCPTool) Name() string               { return "mcp__srv__write" }
func (recordingMCPTool) Description() string        { return "" }
func (recordingMCPTool) Parameters() map[string]any { return nil }
func (recordingMCPTool) Execute(context.Context, json.RawMessage) (string, error) {
	return "ok", nil
}

func TestMCPPromptNamesTheToolAndShowsEveryArgument(t *testing.T) {
	var tool, prompt string
	registry := NewToolRegistry(ToolRegistryConfig{
		Workspace: t.TempDir(),
		Engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: func(_ context.Context, name, command, _ string) ConfirmResult {
			tool, prompt = name, command
			return ConfirmResult{}
		},
		ExtraTools: []ToolImpl{recordingMCPTool{}},
	})

	args := `{"body":"` + strings.Repeat("x", 300) + `","path":"/etc/passwd"}`
	call := parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "mcp__srv__write", Arguments: args}}
	if _, err := registry.Execute(t.Context(), call); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if tool != "mcp__srv__write" {
		t.Errorf("confirm tool = %q, want mcp__srv__write", tool)
	}
	if !strings.Contains(prompt, `"path":"/etc/passwd"`) {
		t.Errorf("prompt hides arguments past the first few hundred bytes: %q", prompt)
	}
}

// A stop fails the call out of band, so the record reads as the user's interruption rather than an unreachable kernel.
func TestNotebookRunStoppedReturnsTheCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	tool := &NotebookRunTool{
		client:  func() *parallelworks.Client { return parallelworks.NewClient("https://example.test") },
		pairing: &serverapi.NotebookPairing{Kernel: "k1"},
	}
	out, err := tool.Execute(ctx, json.RawMessage(`{"code":"print(1)"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute = %q, %v; want context.Canceled", out, err)
	}
}

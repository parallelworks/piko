package piko

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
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

func TestDecodeNotebookErrors(t *testing.T) {
	_, err := decodeNotebook("bad.ipynb", []byte(`{"cells":`))
	var syntax *json.SyntaxError
	require.ErrorAs(t, err, &syntax)
	require.EqualError(t, err, "bad.ipynb is not a notebook: "+syntax.Error())

	_, err = decodeNotebook("bad.ipynb", []byte(`[]`))
	var mismatch *json.UnmarshalTypeError
	require.ErrorAs(t, err, &mismatch)
	require.EqualError(t, err, "bad.ipynb is not a notebook: json: cannot unmarshal array into Go value of type piko.notebookDoc")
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

	out := runNotebookTool(t, edit, map[string]any{"cell_id": "load", "new_source": "df = load(limit=10)"})
	require.Equal(t, "Replaced cell load in "+pairing.Path+".", out)
	out = runNotebookTool(t, edit, map[string]any{"cell_id": "intro", "new_source": "df.head()", "cell_type": "code", "edit_mode": "insert"})
	id := strings.TrimSuffix(strings.TrimPrefix(out, "Inserted cell "), " in "+pairing.Path+".")
	require.Regexp(t, `^[0-9a-f]{8}$`, id)
	out = runNotebookTool(t, edit, map[string]any{"cell_id": "intro", "new_source": "", "edit_mode": "delete"})
	require.Equal(t, "Deleted cell intro from "+pairing.Path+".", out)

	out = runNotebookTool(t, &NotebookReadTool{workspace: dir, pairing: pairing}, map[string]any{})
	require.Equal(t, pairing.Path+": 2 cells\n\n--- cell "+id+" (code) ---\ndf.head()\n\n--- cell load (code) ---\ndf = load(limit=10)\n", out)
}

func TestNotebookEditApprovalNamesTarget(t *testing.T) {
	_, paired := writeTestNotebook(t)
	ws := t.TempDir()
	for _, name := range []string{"omitted", "explicit"} {
		t.Run(name, func(t *testing.T) {
			args := map[string]any{"cell_id": "load", "new_source": "1 + 1", "file_path": "notes.txt", "extra": json.Number("9007199254740993")}
			pairing := paired
			if name == "explicit" {
				_, pairing = writeTestNotebook(t)
				args["notebook_path"] = paired.Path
			}
			engine := permissions.NewEngine(permissions.ModeAuto, nil)
			access := testAccess(engine, nil)
			var reviews []approval.Request
			access.review = &approval.Reviewer{Engine: engine, Review: func(_ context.Context, req approval.Request) approval.Verdict {
				reviews = append(reviews, req)
				return approval.Verdict{Allowed: true}
			}}
			out := runNotebookTool(t, &NotebookEditTool{workspace: ws, access: access, pairing: pairing}, args)
			require.Contains(t, out, "Replaced cell load in "+paired.Path)
			require.Len(t, reviews, 1)
			require.Equal(t, "NotebookEdit", reviews[0].Tool)
			var got map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(reviews[0].Args, &got))
			require.Equal(t, "NotebookEdit "+paired.Path, approval.ReviewAction(reviews[0].Tool, reviews[0].Args))
			require.Equal(t, `"load"`, string(got["cell_id"]))
			require.Equal(t, `"1 + 1"`, string(got["new_source"]))
			require.Equal(t, "9007199254740993", string(got["extra"]))
			var rendered struct {
				Arguments map[string]json.RawMessage `json:"arguments"`
			}
			require.NoError(t, json.Unmarshal([]byte(reviewActionJSON(reviews[0])), &rendered))
			require.Equal(t, got, rendered.Arguments)
		})
	}
}

func TestNotebookEditAskRuleNamesTarget(t *testing.T) {
	for _, rule := range []string{"NotebookEdit", "NotebookEdit(demo.ipynb)"} {
		t.Run(rule, func(t *testing.T) {
			setTestHome(t)
			dir, pairing := writeTestNotebook(t)
			a := NewAgent(AgentConfig{Workspace: dir, Mode: permissions.ModeAcceptEdits, Rules: []permissions.Rule{askRule(rule)}, Notebook: pairing})
			attachUserHooks(t, a, map[hooks.Event]string{hooks.PermissionRequest: fmt.Sprintf(`grep -qF '"notebook_path":%q' && echo '{"hookSpecificOutput":{"hookEventName":"PermissionRequest","permissionDecision":"allow"}}'`, pairing.Path)})
			asked := recordPrompts(a, false)
			out := callTool(t, a, "NotebookEdit", map[string]string{"cell_id": "load", "new_source": "1 + 1"})
			require.Empty(t, *asked, "the hook wasn't shown the paired notebook")
			require.Contains(t, out, "Replaced cell load in "+pairing.Path)
		})
	}
}

// An ask rule on a notebook's path asks before either tool opens it, whether the call names the notebook, a link to it or means the paired one.
func TestPathAskRuleAsksBeforeTheNotebookTools(t *testing.T) {
	for name, c := range map[string]struct {
		tool, named, rule string
		args              map[string]string
	}{
		"a read of the paired notebook":    {tool: "NotebookRead", args: map[string]string{}},
		"a read that names it":             {tool: "NotebookRead", named: "demo.ipynb", args: map[string]string{}},
		"a read that names a link to it":   {tool: "NotebookRead", named: "link.ipynb", args: map[string]string{}},
		"an edit of the paired notebook":   {tool: "NotebookEdit", args: map[string]string{"cell_id": "load", "new_source": "1 + 1"}},
		"an edit that names it":            {tool: "NotebookEdit", named: "demo.ipynb", args: map[string]string{"cell_id": "load", "new_source": "1 + 1"}},
		"an edit that names a link to it":  {tool: "NotebookEdit", named: "link.ipynb", args: map[string]string{"cell_id": "load", "new_source": "1 + 1"}},
		"a read of a link the rule names":  {tool: "NotebookRead", named: "link.ipynb", rule: "ReadFile(link.ipynb)", args: map[string]string{}},
		"an edit of a link the rule names": {tool: "NotebookEdit", named: "link.ipynb", rule: "ReadFile(link.ipynb)", args: map[string]string{"cell_id": "load", "new_source": "1 + 1"}},
	} {
		t.Run(name, func(t *testing.T) {
			setTestHome(t)
			dir, pairing := writeTestNotebook(t)
			require.NoError(t, os.Symlink(pairing.Path, filepath.Join(dir, "link.ipynb")))
			if c.named != "" {
				c.args["notebook_path"] = filepath.Join(dir, c.named)
			}
			rule := cmp.Or(c.rule, "ReadFile(demo.ipynb)")
			a := NewAgent(AgentConfig{Workspace: dir, Mode: permissions.ModeBypass, Rules: []permissions.Rule{askRule(rule)}, Notebook: pairing})
			asked := recordPrompts(a, false)
			out := callTool(t, a, c.tool, c.args)
			require.Equal(t, []string{"rule " + rule + " says to ask"}, *asked)
			require.NotContains(t, out, "df = load()", "the declined call read the notebook")
			data, err := os.ReadFile(pairing.Path)
			require.NoError(t, err)
			if string(data) != testNotebook {
				t.Fatal("the declined call changed the notebook bytes")
			}
		})
	}
}

func TestNotebookReadOutsideTheWorkspaceNeedsApproval(t *testing.T) {
	setTestHome(t)
	ws, pairing := writeTestNotebook(t)
	_, outside := writeTestNotebook(t)
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, Notebook: pairing})
	for _, allowed := range []bool{false, true} {
		asked := recordPrompts(a, allowed)
		out := callTool(t, a, "NotebookRead", map[string]string{"notebook_path": outside.Path})
		require.Equal(t, []string{outsideFileConfirmReason}, *asked)
		require.Equal(t, allowed, strings.Contains(out, "df = load()"), "allowed %v: %s", allowed, out)
	}
}

func TestNotebookEditRejectsAmbiguousArguments(t *testing.T) {
	dir, paired := writeTestNotebook(t)
	edit := &NotebookEditTool{workspace: dir, pairing: paired}
	for _, raw := range []string{
		`{"cell_id":"load","new_source":"first","new_source":"second"}`,
		`{"cell_id":"load","new_source":"first","NEW_SOURCE":"second"}`,
	} {
		_, err := edit.Execute(t.Context(), json.RawMessage(raw))
		require.Error(t, err)
		data, err := os.ReadFile(paired.Path)
		require.NoError(t, err)
		if string(data) != testNotebook {
			t.Fatal("ambiguous arguments changed the notebook bytes")
		}
	}
}

func TestNotebookEditHookApprovalNamesTarget(t *testing.T) {
	dir, pairing := writeTestNotebook(t)
	_, other := writeTestNotebook(t)
	for _, tc := range []struct{ name, initial, wantHookPath string }{
		{"omitted", "", pairing.Path},
		{"rewrite switches from explicit to paired", other.Path, other.Path},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hookPath := make(chan string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var p struct {
					Input notebookPathArgs `json:"tool_input"`
				}
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					t.Error(err)
				}
				hookPath <- p.Input.NotebookPath
				_, _ = io.WriteString(w, `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask","updatedInput":{"cell_id":"load","new_source":"1 + 1"}}}`)
			}))
			t.Cleanup(srv.Close)
			cfg, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{
				"PreToolUse": {json.RawMessage(fmt.Sprintf(`{"matcher":"NotebookEdit","hooks":[{"type":"http","url":%q}]}`, srv.URL))},
			}}})
			require.Empty(t, warnings)
			var preview string
			r := NewToolRegistry(ToolRegistryConfig{Workspace: dir, Notebook: pairing, Engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil),
				ConfirmDangerous: func(_ context.Context, _, command, _ string) approval.Answer {
					preview = command
					return approval.Answer{DenyMessage: "leave it alone"}
				},
			})
			r.hooks = hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: dir})
			t.Cleanup(func() { r.hooks.Shutdown(0) })
			raw, err := json.Marshal(notebookEditArgs{NotebookPath: tc.initial, CellID: "load", NewSource: "draft"})
			require.NoError(t, err)
			_, err = r.Execute(t.Context(), parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "NotebookEdit", Arguments: string(raw)}})
			require.NoError(t, err)
			require.Len(t, hookPath, 1)
			require.Equal(t, tc.wantHookPath, <-hookPath)
			var shown notebookEditArgs
			require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(preview, "NotebookEdit ")), &shown))
			require.Equal(t, pairing.Path, shown.NotebookPath)
			require.Equal(t, "1 + 1", shown.NewSource)
			data, err := os.ReadFile(pairing.Path)
			require.NoError(t, err)
			if string(data) != testNotebook {
				t.Fatal("declining the hook's prompt changed the notebook bytes")
			}
		})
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
		filepath.Join(ws, ".agents", "skills", "a", "nb.ipynb"): pathguard.ProtectedConfigReason,
		filepath.Join(ws, "sub", ".git", "nb.ipynb"):            pathguard.ProtectedMetadataReason,
		userNotebook:                  pathguard.UserSettingsReason,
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
	access := testAccess(permissions.NewEngine(permissions.ModeAcceptEdits, nil), func(_ context.Context, _, _, reason string) approval.Answer {
		prompts = append(prompts, reason)
		return approval.Answer{DenyMessage: "hands off"}
	})
	// A standing grant over the user's settings lets the read through but must not lift the edit's confirmation.
	access.grant(pathguard.Write, fspath.Canonicalize(filepath.Dir(filepath.Dir(codeFile)))+string(filepath.Separator))
	edit := &NotebookEditTool{workspace: ws, access: access}
	read := &NotebookReadTool{workspace: ws, access: access}
	for path, reason := range targets {
		t.Run(cmp.Or(reason, "ordinary notebook"), func(t *testing.T) {
			prompts = nil
			raw, _ := json.Marshal(map[string]any{"notebook_path": path, "cell_id": "load", "new_source": "changed()"})
			out, err := edit.Execute(t.Context(), raw)
			data, readErr := os.ReadFile(path)
			require.NoError(t, readErr)
			if reason == "" {
				if err != nil || len(prompts) != 0 || !strings.Contains(string(data), "changed()") {
					t.Fatalf("out %.80q, err %v, prompts %q; want the edit made unasked", out, err, prompts)
				}
				return
			}
			require.Equal(t, "hands off", declined(t, err))
			require.Equal(t, []string{reason}, prompts)
			if string(data) != testNotebook {
				t.Fatal("declining the edit changed the notebook bytes")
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
		remote := &NotebookEditTool{workspace: ws, access: testAccess(engine, func(_ context.Context, _, _, reason string) approval.Answer {
			prompts = append(prompts, reason)
			return approval.Answer{Allowed: true}
		})}
		raw, _ := json.Marshal(map[string]any{"notebook_path": userNotebook, "cell_id": "load", "new_source": "changed()"})
		if out, err := remote.Execute(t.Context(), raw); err != nil || !strings.Contains(out, pathguard.RemoteSettingsRefusal) || len(prompts) != 0 {
			t.Fatalf("out %.80q, err %v, prompts %q; want a refusal nobody was asked about", out, err, prompts)
		}
		data, err := os.ReadFile(userNotebook)
		require.NoError(t, err)
		if string(data) != testNotebook {
			t.Fatal("refusing the web edit changed the notebook bytes")
		}
	})
}

func TestNotebookEditDoesNotOverwriteNull(t *testing.T) {
	dir, pairing := writeTestNotebook(t)
	const original = "null\n"
	require.NoError(t, os.WriteFile(pairing.Path, []byte(original), 0o600))
	edit := &NotebookEditTool{workspace: dir, pairing: pairing}
	_, err := edit.Execute(t.Context(), json.RawMessage(`{"edit_mode":"insert","cell_type":"code","new_source":"1"}`))
	require.EqualError(t, err, "cannot write a null notebook")
	data, err := os.ReadFile(pairing.Path)
	require.NoError(t, err)
	if string(data) != original {
		t.Fatal("insert overwrote a null notebook")
	}
}

func TestNotebookEditRejectsInvalidEditWithoutWriting(t *testing.T) {
	dir, pairing := writeTestNotebook(t)
	edit := &NotebookEditTool{workspace: dir, pairing: pairing}
	for _, tc := range []struct{ mode, id, want string }{
		{"", "nope", `Error: no cell with id "nope". Use NotebookRead to list cell ids.`},
		{"replace", "", "Error: cell_id is required to replace a cell."},
		{"insert", "", "Error: cell_type (code or markdown) is required to insert a cell."},
		{"delete", "", "Error: cell_id is required to delete a cell."},
		{"other", "load", `Error: unknown edit_mode "other"; use replace, insert or delete.`},
	} {
		out := runNotebookTool(t, edit, map[string]any{"cell_id": tc.id, "edit_mode": tc.mode, "new_source": "x"})
		require.Equal(t, tc.want, out)
	}
	data, err := os.ReadFile(pairing.Path)
	require.NoError(t, err)
	if string(data) != testNotebook {
		t.Fatal("invalid edits changed the notebook bytes")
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
	out := runNotebookTool(t, &NotebookReadTool{workspace: dir, pairing: edit.pairing}, map[string]any{})
	require.Contains(t, out, "\nA\n")
	require.NotContains(t, out, "meant for B")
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
		ConfirmDangerous: func(_ context.Context, _, command, _ string) approval.Answer {
			prompts = append(prompts, command)
			return approval.Answer{}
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
		ConfirmDangerous: func(_ context.Context, _, command, why string) approval.Answer {
			prompt, reason = command, why
			return approval.Answer{}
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
		ConfirmDangerous: func(_ context.Context, name, command, _ string) approval.Answer {
			tool, prompt = name, command
			return approval.Answer{}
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

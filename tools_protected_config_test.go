package code

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

func TestConfigFileWritesConfirm(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	var prompts []string
	allow := true
	access := testAccess(permissions.NewEngine(permissions.ModeAcceptEdits, nil), func(command, reason string) (bool, string) {
		prompts = append(prompts, command+" | "+reason)
		return allow, "hands off"
	})
	wt := &WriteFileTool{workspace: ws, access: access}
	et := &EditFileTool{workspace: ws, access: access}
	local := filepath.Join(ws, ".agents", "settings.local.json")

	out, err := wt.Execute(t.Context(), outsideWriteArgs(t, ".agents/settings.local.json", `{"permissions":{"allow":["Bash(curl:*)"]}}`))
	if err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("approved config write = %q, %v", out, err)
	}
	if len(prompts) != 1 || prompts[0] != "WriteFile "+canonicalizePath(local)+" | "+protectedConfigReason {
		t.Fatalf("confirm request = %v", prompts)
	}
	editRaw, _ := json.Marshal(editFileArgs{Path: ".agents/settings.local.json", OldString: "curl", NewString: "wget"})
	if out, err := et.Execute(t.Context(), editRaw); err != nil || !strings.Contains(out, "Edited") {
		t.Fatalf("approved config edit = %q, %v", out, err)
	}
	if len(prompts) != 2 || prompts[1] != "EditFile "+canonicalizePath(local)+" | "+protectedConfigReason {
		t.Fatalf("confirm requests = %v", prompts)
	}

	allow = false
	if _, err := wt.Execute(t.Context(), outsideWriteArgs(t, ".mcp.json", "{}")); declined(t, err) != "hands off" {
		t.Fatal("the declined write lost the user's feedback")
	}
	if _, err := os.Stat(filepath.Join(ws, ".mcp.json")); err == nil {
		t.Fatal("denied file was still written")
	}
	editRaw, _ = json.Marshal(editFileArgs{Path: local, OldString: "wget", NewString: "rm"})
	if _, err := et.Execute(t.Context(), editRaw); declined(t, err) != "hands off" {
		t.Fatal("the declined edit lost the user's feedback")
	}
	if data, _ := os.ReadFile(local); !strings.Contains(string(data), "wget") {
		t.Fatalf("denied edit changed the file: %s", data)
	}

	before := len(prompts)
	if out, err := wt.Execute(t.Context(), outsideWriteArgs(t, "src/main.go", "x")); err != nil || !strings.Contains(out, "Wrote") || len(prompts) != before {
		t.Fatalf("ordinary write = %q, %v, prompts %v", out, err, prompts[before:])
	}

	access.grant(accessWrite, filepath.Join(home, "notes.txt"))
	if out, err := wt.Execute(t.Context(), outsideWriteArgs(t, filepath.Join(home, "notes.txt"), "x")); err != nil || !strings.Contains(out, "Wrote") || len(prompts) != before {
		t.Fatalf("granted outside write = %q, %v, prompts %v", out, err, prompts[before:])
	}
	allow = true
	access.grant(accessWrite, filepath.Join(home, ".config", "pw")+string(filepath.Separator))
	if out, err := wt.Execute(t.Context(), outsideWriteArgs(t, filepath.Join(home, ".config", "pw", "code.json"), "{}")); err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("user config write = %q, %v", out, err)
	}
	if len(prompts) != before+1 || !strings.HasSuffix(prompts[before], " | "+protectedConfigReason) {
		t.Fatalf("a home write grant lifted the user config confirm: %v", prompts[before:])
	}
}

func TestBashConfigFileWritesConfirm(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	var reasons []string
	tool := &BashTool{
		workspace: ws,
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"Bash(echo:*)", "Bash(cat:*)", "Bash(yq:*)", "Bash(perl:*)"})),
		ConfirmDangerous: func(command, reason string) (bool, string) {
			reason, _, _ = strings.Cut(reason, " (workdir:")
			reasons = append(reasons, reason)
			return false, ""
		},
	}
	run := func(command, workdir string) (string, error) {
		reasons = nil
		raw, _ := json.Marshal(bashArgs{Command: command, Workdir: workdir})
		return tool.Execute(t.Context(), raw)
	}
	for _, c := range []struct{ command, workdir, reason string }{
		{"echo x > .agents/settings.json", "", protectedConfigReason},
		{"echo x >> '.agents/settings.local.json'", "", protectedConfigReason},
		{"echo x>.agents/settings.json", "", protectedConfigReason},
		{"echo x | tee --output-error=warn .mcp.json", "", protectedConfigReason},
		{"echo x > ../.mcp.json", "sub", protectedConfigReason},
		{"echo x > " + filepath.Join(ws, ".agents", "skills", "a", "SKILL.md"), "", protectedConfigReason},
		{"echo x > ~/.config/pw/code.json", "", protectedConfigReason},
		{"echo x > ${HOME}/.agents/skills/a/SKILL.md", "", protectedConfigReason},
		{"yq -i .a=1 .agents/settings.json", "", protectedConfigReason},
		{"perl -pi -e s/a/b/ .mcp.json", "", protectedConfigReason},
		{"echo x > out.txt", "", ""},
		{"cat .agents/settings.json", "", ""},
	} {
		out, err := run(c.command, c.workdir)
		if got := strings.Join(reasons, ","); got != c.reason {
			t.Errorf("%s (workdir %q): reasons %q, want %q", c.command, c.workdir, got, c.reason)
		}
		if c.reason != "" {
			declined(t, err)
		} else if err != nil || strings.Contains(out, "blocked") {
			t.Errorf("%s did not run: %s %v", c.command, out, err)
		}
	}
	if _, err := os.Stat(filepath.Join(ws, ".agents", "settings.json")); err == nil {
		t.Fatal("a declined command still ran")
	}

	tool.engine = permissions.NewEngine(permissions.ModeBypass, nil)
	if _, err := run("echo x > .agents/settings.json", ""); err != nil || len(reasons) != 0 {
		t.Fatalf("bypass prompted: %v %v", reasons, err)
	}
	tool.engine.SetRemoteTurn(true)
	_, err := run("echo x > .agents/settings.json", "")
	declined(t, err)
	if len(reasons) != 1 || reasons[0] != protectedConfigReason {
		t.Fatalf("a remote bypass turn did not confirm: %v", reasons)
	}
}

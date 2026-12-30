package piko

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/settings"
)

// bashPath spells a path as Git's bash does: C:\Users as /c/Users.
func bashPath(p string) string {
	return "/" + strings.ToLower(p[:1]) + filepath.ToSlash(p[2:])
}

func TestWindowsBashPathsNameUserSettings(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	codeFile, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	const original = `{"remoteControl":{"maxPermissionMode":"auto"}}`
	testhome.WriteFile(t, codeFile, original)
	file := bashPath(codeFile)
	dir, config := bashPath(filepath.Dir(codeFile)), bashPath(filepath.Join(home, ".config"))
	onDrive := strings.TrimPrefix(file, "/")
	up := strings.Repeat("../", strings.Count(ws, `\`)+1)
	toDrive, homeToRoot := strings.TrimSuffix(up, "../"), strings.Repeat("/..", strings.Count(home, `\`)+1)
	// Nothing matches newFile, so only the glob's own text names the folder.
	anyFolder, newFile := "/*/code.json", "/"+filepath.Base(filepath.Dir(codeFile))[:1]+"*/new*.json"
	for _, command := range []string{
		"echo x > " + file,
		"echo x > /" + strings.ToUpper(onDrive[:1]) + onDrive[1:],
		"echo x > /usr/../" + onDrive,
		"echo x > /proc/cygdrive/" + onDrive,
		"echo x > '" + codeFile + "'",
		"echo x > " + filepath.ToSlash(codeFile),
		"echo x > ~/.config/" + filepath.Base(filepath.Dir(codeFile)) + "/code.json",
		"echo x | tee --append " + file,
		"cd " + dir + " && echo x > code.json",
		"cd / && echo x > " + onDrive,
		"cd /" + onDrive[:1] + " && echo x > " + onDrive[2:],
		"echo x | tee " + dir + "/*.json",
		"echo x | tee " + dir + "/code.js?n",
		"cd " + dir + " && echo x | tee *.json",
		"echo x | tee ~/.config/*/code.json",
		"echo x | tee " + config + anyFolder,
		"cd / && echo x | tee " + strings.TrimPrefix(config, "/") + anyFolder,
		"touch " + config + newFile,
		"cd / && touch " + strings.TrimPrefix(config, "/") + newFile,
		"cd " + bashPath(home) + " && touch .config" + newFile,
		"touch ~/.config" + newFile,
		"touch $USERPROFILE/.config" + newFile,
		"touch " + up + strings.TrimPrefix(config, "/") + newFile,
		`: "/c/{1..5000}"*; echo x > ` + file,
		"echo x > /c/Users/.." + strings.Repeat("/..", 2) + file,
		"echo x > " + up + onDrive,
		"cd " + up + " && echo x > " + onDrive,
		"cd " + onDrive[:1] + ":/.. && echo x > " + onDrive[2:],
		"cd " + onDrive[:1] + ":/ && cd .. && echo x > " + onDrive,
		"cd " + toDrive + " && echo x > " + onDrive[2:],
		"cd ~" + homeToRoot + " && echo x > " + onDrive,
		"cd \"$HOME" + homeToRoot + "\" && echo x > " + onDrive,
		"cd \"$USERPROFILE" + homeToRoot + "\" && echo x > " + onDrive[2:],
		"CDPATH=.; cd / && echo x > " + onDrive,
		"CDPATH=" + bashPath(home) + "; cd .config/" + filepath.Base(filepath.Dir(codeFile)) + " && echo x > code.json",
		"mv " + config + " " + bashPath(filepath.Join(ws, "moved")),
	} {
		engine := permissions.NewEngine(permissions.ModeBypass, nil)
		engine.SetRemoteCeiling(permissions.ModeBypass)
		engine.SetRemoteTurn(true)
		tool := &BashTool{workspace: ws, engine: engine}
		raw, _ := json.Marshal(bashArgs{Command: command})
		out, err := tool.Execute(t.Context(), raw)
		if err != nil || !strings.Contains(out, pathguard.RemoteSettingsRefusal) {
			t.Errorf("%s: out %.120q, err %v; want it refused", command, out, err)
		}
		if got, _ := os.ReadFile(codeFile); string(got) != original {
			t.Errorf("%s: changed the settings to %q", command, got)
			testhome.WriteFile(t, codeFile, original)
		}
	}
	engine := permissions.NewEngine(permissions.ModeBypass, nil)
	engine.SetRemoteCeiling(permissions.ModeBypass)
	engine.SetRemoteTurn(true)
	raw, _ := json.Marshal(bashArgs{Command: "echo x > " + onDrive[2:], Workdir: up})
	if out, err := (&BashTool{workspace: ws, engine: engine}).Execute(t.Context(), raw); err != nil || !strings.Contains(out, pathguard.RemoteSettingsRefusal) {
		t.Errorf("run from %s: out %.120q, err %v; want it refused", up, out, err)
	}
	write := &WriteFileTool{workspace: ws, access: testAccess(engine, func(context.Context, string, string, string) approval.Answer { return approval.Answer{Allowed: true} })}
	if out, err := write.Execute(t.Context(), outsideWriteArgs(t, file, "x")); err != nil || !strings.Contains(out, pathguard.RemoteSettingsRefusal) {
		t.Errorf("WriteFile %s: out %.120q, err %v; want it refused", file, out, err)
	}
	notes := filepath.Join(ws, "notes.txt")
	if out, err := write.Execute(t.Context(), outsideWriteArgs(t, bashPath(notes), "x")); err != nil {
		t.Errorf("WriteFile %s: out %.120q, err %v", bashPath(notes), out, err)
	}
	if got, err := os.ReadFile(notes); string(got) != "x" {
		t.Errorf("WriteFile %s left %q, %v at %s", bashPath(notes), got, err, notes)
	}
}

func TestWindowsBashPathsMeetTheOtherGuards(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	key := filepath.Join(home, ".ssh", "id_test")
	testhome.WriteFile(t, key, "secret")
	engine := permissions.NewEngine(permissions.ModeBypass, nil)
	engine.SetRules([]permissions.Rule{denyRule("ReadFile(~/.ssh/**)")})
	for _, command := range []string{
		"cat " + bashPath(key),
		"cat " + bashPath(home) + "/.s*/id_test",
		"cd " + bashPath(home) + " && cat .ssh/id_test",
		"cd / && cat " + strings.TrimPrefix(bashPath(home), "/") + "/.s*/id_test",
		"cat ~/.s*/id_test",
		"cat " + filepath.ToSlash(home) + "/.s*/id_test",
		"cat \"$USERPROFILE\"/.s*/id_test",
		"cat $USERPROFILE/.s*/id_test",
		"PWD=C:/; cat ~/.s*/id_test",
		"cat /c/Users/../.." + bashPath(home) + "/.s*/id_test",
		"cat " + strings.Repeat("../", strings.Count(ws, `\`)+1) + strings.TrimPrefix(bashPath(home), "/") + "/.s*/id_test",
		`D='\{a,b\}'; cat /c/$D* ` + bashPath(key),
	} {
		if denied, _ := pathguard.ShellDenials(engine, command, nil, ws, ws, permissions.ModeBypass); denied == "" {
			t.Errorf("%s: want the deny rule to refuse it", command)
		}
	}
	for command, want := range map[string]bool{
		"echo x > " + bashPath(filepath.Join(home, "notes.txt")): true,
		"echo x > " + bashPath(filepath.Join(ws, "notes.txt")):   false,
		"echo x > /dev/null": false,
	} {
		if got := permissions.ValidateBashCommand(command, permissions.ModeAcceptEdits, ws).NeedsConfirm; got != want {
			t.Errorf("%s: needs confirmation = %v, want %v", command, got, want)
		}
	}
	if _, err := hookWorktreePath(ws, bashPath(home)+"/link/../other", ws); err == nil || !strings.Contains(err.Error(), "an absolute path with") {
		t.Errorf("a hook's worktree path through ..: %v, want it refused as an absolute path", err)
	}
	if got := gitguard.HooksPath("/c/x/hooks", gitguard.Repository{GitDir: ws}); got != `C:\x\hooks` {
		t.Errorf("HooksPath(/c/x/hooks) = %q", got)
	}
	other := filepath.Join(home, "other")
	if read := shellscan.Read("git -C "+bashPath(other)+" status", ws, nil); !slices.Contains(read.GitDirs, other) {
		t.Errorf("git -C %s points git at %q, want %q", bashPath(other), read.GitDirs, other)
	}
}

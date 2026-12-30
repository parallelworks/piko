package piko

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestAddDirectoryOpensTheFileTools(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	dir := t.TempDir()
	target := filepath.Join(dir, "out.txt")

	if out, err := a.currentTools().tool("WriteFile").Execute(t.Context(), outsideWriteArgs(t, target, "hi")); err != nil || !strings.Contains(out, "cannot prompt") {
		t.Fatalf("write before /add-dir = %q, %v", out, err)
	}
	want := "Added " + fspath.Canonicalize(dir) + " as a working directory for this session · /permissions to manage"
	if msg := a.AddDirectory(t.Context(), dir, false); msg != want {
		t.Fatalf("AddDirectory = %q, want %q", msg, want)
	}
	if out, err := a.currentTools().tool("WriteFile").Execute(t.Context(), outsideWriteArgs(t, target, "hi")); err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("write after /add-dir = %q, %v (must not prompt)", out, err)
	}
	if got := a.AddedDirs(); !slices.Equal(got, []string{fspath.Canonicalize(dir)}) {
		t.Errorf("AddedDirs = %q", got)
	}
	a.rebuildTools()
	if out, err := a.currentTools().tool("WriteFile").Execute(t.Context(), outsideWriteArgs(t, target, "again")); err != nil || !strings.Contains(out, "Wrote") {
		t.Errorf("write after a registry rebuild = %q, %v", out, err)
	}
	if notice := a.drainDirNotice(); !strings.Contains(notice, fspath.Canonicalize(dir)) {
		t.Errorf("the next message announces %q", notice)
	}
	if notice := a.drainDirNotice(); notice != "" {
		t.Errorf("the notice was announced twice: %q", notice)
	}
	if prompt := a.addedDirsPrompt(); !strings.Contains(prompt, "- "+fspath.Canonicalize(dir)) {
		t.Errorf("system prompt section = %q", prompt)
	}
}

func TestCheckDirectorySaysWhyAPathCannotBeAdded(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	sibling := filepath.Join(filepath.Dir(ws), filepath.Base(ws)+"-sibling")
	inside, inWorkspace := filepath.Join(sibling, "sub"), filepath.Join(ws, "sub")
	for _, d := range []string{inside, inWorkspace} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(sibling, "f.txt")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	rel := `"../` + filepath.Base(sibling) + `"`
	if dir, problem := a.CheckDirectory(rel); problem != "" || dir != fspath.Canonicalize(sibling) {
		t.Fatalf("a quoted relative path = %q, %q; want it against the working directory", dir, problem)
	}
	a.AddDirectory(t.Context(), rel, false)

	missing := filepath.Join(sibling, "nope")
	for input, want := range map[string]string{
		"":          "Please provide a directory path.",
		missing:     "Path " + missing + " was not found.",
		file:        file + " is not a directory. Did you want its parent, " + sibling + ", instead?",
		ws:          ws + " is already the current working directory.",
		inWorkspace: inWorkspace + " is already accessible within the working directory " + ws + ".",
		sibling:     sibling + " is already added as a working directory.",
		inside:      inside + " is already accessible within the additional working directory " + fspath.Canonicalize(sibling) + ".",
	} {
		if _, problem := a.CheckDirectory(input); problem != want {
			t.Errorf("CheckDirectory(%q) = %q, want %q", input, problem, want)
		}
		if msg := a.AddDirectory(t.Context(), input, false); msg != want {
			t.Errorf("AddDirectory(%q) = %q, want the check's answer", input, msg)
		}
	}
	if got := a.AddedDirs(); len(got) != 1 {
		t.Errorf("refused paths were added: %q", got)
	}
}

func TestDirectoryCompletionsAreAbsoluteDirectories(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	for _, d := range []string{filepath.Join(ws, "alpha"), filepath.Join(ws, "Alps"), filepath.Join(ws, "beta"), filepath.Join(ws, ".hidden"), filepath.Join(home, "Documents")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "alfile"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	for input, want := range map[string][]string{
		"AL":                             {ws + "/Alps/", ws + "/alpha/"},
		ws + "/":                         {ws + "/Alps/", ws + "/alpha/", ws + "/beta/"},
		".":                              {ws + "/.hidden/"},
		"~/do":                           {home + "/Documents/"},
		"../" + filepath.Base(ws) + "/b": {ws + "/beta/"},
	} {
		if got := a.DirectoryCompletions(input); !slices.Equal(got, want) {
			t.Errorf("DirectoryCompletions(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestAddDirectoryRemembersInLocalSettings(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	dir := t.TempDir()
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	if msg := a.AddDirectory(t.Context(), dir, true); !strings.HasPrefix(msg, "Added "+fspath.Canonicalize(dir)+" as a working directory and saved to local settings") {
		t.Fatalf("remember = %q", msg)
	}
	data, err := os.ReadFile(settings.ProjectSettingsPath(ws, "settings.local.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Permissions settings.PermissionSettings `json:"permissions"`
	}
	if err := json.Unmarshal(data, &saved); err != nil || !slices.Equal(saved.Permissions.AdditionalDirectories, []string{fspath.Canonicalize(dir)}) {
		t.Fatalf("local settings = %s, %v", data, err)
	}
	if err := settings.SaveWorkspaceSettingsTrust(ws, true); err != nil {
		t.Fatal(err)
	}
	if got, err := sessionAddDirs(config.Now(ws), nil, nil); err != nil || !slices.Equal(got, []string{fspath.Canonicalize(dir)}) {
		t.Errorf("the next session opens %q, %v", got, err)
	}
	if got := config.DirectorySources(ws, dir); !slices.Equal(got, []permissions.RuleSource{permissions.SourceLocal}) {
		t.Errorf("DirectorySources = %v", got)
	}

	files, found, err := a.RemoveDirectory(t.Context(), dir)
	if err != nil || !found || len(files) != 1 {
		t.Fatalf("RemoveDirectory = %q, %v, %v", files, found, err)
	}
	if got, _ := sessionAddDirs(config.Now(ws), nil, nil); len(got) != 0 {
		t.Errorf("a removed directory stayed in the settings: %q", got)
	}
	if a.approvedWriteDirs.contains(dir) || a.approvedReadDirs.contains(dir) || len(a.AddedDirs()) != 0 {
		t.Error("a removed directory stayed open")
	}
}

// A workspace file's directories wait for the user's approval, as its allow rules do.
func TestSettingsDirectoriesWaitForWorkspaceTrust(t *testing.T) {
	setTestHome(t)
	ws, dir := t.TempDir(), t.TempDir()
	testhome.WriteJSON(t, filepath.Join(ws, ".agents", "settings.json"), map[string]any{"permissions": map[string]any{"additionalDirectories": []string{dir, "missing"}}})
	if got, _ := sessionAddDirs(config.Now(ws), nil, nil); len(got) != 0 {
		t.Fatalf("an unapproved workspace opened %q", got)
	}
	if err := settings.SaveWorkspaceSettingsTrust(ws, true); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "gone")
	if got, _ := sessionAddDirs(config.Now(ws), []string{dir}, []string{gone}); !slices.Equal(got, []string{fspath.Canonicalize(dir)}) {
		t.Errorf("sessionAddDirs = %q; want the directory once and the missing entries skipped", got)
	}
	if _, err := sessionAddDirs(config.Now(ws), []string{gone}, nil); err == nil {
		t.Error("a missing --add-dir was accepted")
	}
}

func TestAddDirectoryReachesLiveSubagents(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	child := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SubagentDepth: 1, approvedReadDirs: root.approvedReadDirs})
	child.parentRoot = root
	root.subagentsMu.Lock()
	if root.subagents == nil {
		root.subagents = map[string]*Agent{}
	}
	root.subagents["t1"] = child
	root.subagentsMu.Unlock()

	dir := t.TempDir()
	if msg := child.AddDirectory(t.Context(), dir, false); !strings.HasPrefix(msg, "Added ") {
		t.Fatalf("AddDirectory from a child = %q", msg)
	}
	for name, a := range map[string]*Agent{"root": root, "child": child} {
		if !a.approvedWriteDirs.contains(dir) || !a.approvedReadDirs.contains(dir) {
			t.Errorf("%s did not get the added directory", name)
		}
		if got := a.AddedDirs(); !slices.Equal(got, []string{fspath.Canonicalize(dir)}) {
			t.Errorf("%s AddedDirs = %q", name, got)
		}
	}
	if _, found, err := child.RemoveDirectory(t.Context(), dir); !found || err != nil {
		t.Fatalf("RemoveDirectory = %v, %v", found, err)
	}
	for name, a := range map[string]*Agent{"root": root, "child": child} {
		if a.approvedWriteDirs.contains(dir) || len(a.AddedDirs()) != 0 {
			t.Errorf("%s kept the removed directory", name)
		}
	}
}

func TestHandleAddDir(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	if out, err := handleAddDir(t.Context(), a, ""); err != nil || !strings.Contains(out, "No additional working directories.") {
		t.Fatalf("bare /add-dir = %q, %v", out, err)
	}
	if out, _ := handleAddDir(t.Context(), a, "--remember"); out != addDirUsage {
		t.Errorf("/add-dir --remember with no path = %q", out)
	}
	dir := t.TempDir()
	if out, err := handleAddDir(t.Context(), a, dir); err != nil || !strings.HasPrefix(out, "Added ") {
		t.Fatalf("/add-dir %s = %q, %v", dir, out, err)
	}
	if out, err := handleAddDir(t.Context(), a, " "); err != nil || !strings.Contains(out, " 1. "+fspath.Canonicalize(dir)+"  (this session)") {
		t.Fatalf("listing = %q, %v", out, err)
	}
	if out, err := handlePermissions(t.Context(), a, "remove dir 1"); err != nil || out != "Removed directory "+fspath.Canonicalize(dir)+" from workspace" {
		t.Fatalf("/permissions remove dir 1 = %q, %v", out, err)
	}
	if out, _ := handlePermissions(t.Context(), a, "remove dir 1"); out != "No directory number 1; run /add-dir to list them." {
		t.Errorf("removing past the list = %q", out)
	}
}

// An added directory opens a remote turn's file tools only as far as the remote ceiling's mode allows.
func TestAddedDirectoryKeepsTheRemoteCeiling(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	dir := t.TempDir()
	a.AddDirectory(t.Context(), dir, false)
	a.engine.SetRemoteCeiling(permissions.ModeReadOnly)
	a.engine.SetRemoteTurn(true)
	call := func(name, path string) string {
		res, err := a.currentTools().Execute(t.Context(), parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: name, Arguments: string(outsideWriteArgs(t, path, "hi"))}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Text
	}
	target := filepath.Join(dir, "out.txt")
	if out := call("WriteFile", target); strings.Contains(out, "Wrote") {
		t.Fatalf("a read-only remote turn wrote into an added directory: %q", out)
	}
	if err := os.WriteFile(target, []byte("there"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := call("ReadFile", target); !strings.Contains(out, "there") {
		t.Errorf("a read-only remote turn couldn't read an added directory: %q", out)
	}
}

// A confirm names the directory its allowDir answer opens, as the grant makes it.
func TestConfirmAllowDirNamesTheGrant(t *testing.T) {
	dir := fspath.Canonicalize(t.TempDir())
	file := filepath.Join(dir, "notes.txt")
	for name, c := range map[string]struct {
		command, reason string
		want            *serverapi.AllowedDirectory
	}{
		"a read":   {"ReadFile " + file, outsideFileConfirmReason, &serverapi.AllowedDirectory{Path: dir, Subtree: true}},
		"an edit":  {"EditFile " + file, outsideFileConfirmReason, &serverapi.AllowedDirectory{Path: dir, Subtree: true, Edit: true}},
		"a search": {"GrepSearch " + dir + string(filepath.Separator), outsideFileConfirmReason, &serverapi.AllowedDirectory{Path: dir, Subtree: true}},
		"a shell":  {"touch " + file, serverapi.OutsideWriteConfirmReason, nil},
	} {
		got := confirmAllowDir(c.command, c.reason)
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: confirmAllowDir = %+v, want %+v", name, got, c.want)
		}
	}
}

// What approvals opened is listed apart from the added directories and the plan directory.
func TestAllowedDirectoriesListWhatApprovalsOpened(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	added, read, edited := fspath.Canonicalize(t.TempDir()), fspath.Canonicalize(t.TempDir()), fspath.Canonicalize(t.TempDir())
	a.AddDirectory(t.Context(), added, false)
	if got := a.allowedDirectories(); len(got) != 0 {
		t.Fatalf("before any approval: %+v", got)
	}
	notified := 0
	a.onDirsChanged = func() { notified++ }
	a.ApprovePathsFromCommand("ReadFile "+filepath.Join(read, "a.txt"), outsideFileConfirmReason)
	a.ApprovePathsFromCommand("WriteFile "+filepath.Join(edited, "b.txt"), outsideFileConfirmReason)
	want := []serverapi.AllowedDirectory{{Path: read, Subtree: true}, {Path: edited, Subtree: true, Edit: true}}
	slices.SortFunc(want, func(x, y serverapi.AllowedDirectory) int { return strings.Compare(x.Path, y.Path) })
	if got := a.allowedDirectories(); !slices.Equal(got, want) {
		t.Errorf("allowedDirectories = %+v, want %+v", got, want)
	}
	if notified != 2 {
		t.Errorf("the session heard of %d grants, want 2", notified)
	}
	if got := a.addedDirectories(); len(got) != 1 || got[0].Path != added || len(got[0].Scopes) != 0 {
		t.Errorf("addedDirectories = %+v", got)
	}
}

// From a remote origin, /add-dir leaves out what only the terminal can do.
func TestAddDirFromARemoteOrigin(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	remote := withSkillCommandOrigin(t.Context(), true)
	if out, _ := handleAddDir(remote, a, ""); strings.Contains(out, "--remember") {
		t.Errorf("remote usage offers --remember: %q", out)
	}
	if out, _ := handleAddDir(remote, a, "--remember"); out != addDirRemoteUsage {
		t.Errorf("remote /add-dir --remember with no path = %q", out)
	}
	dir := t.TempDir()
	if out, _ := handleAddDir(remote, a, dir); out != "Added "+fspath.Canonicalize(dir)+" as a working directory for this session" {
		t.Errorf("remote add = %q", out)
	}
}

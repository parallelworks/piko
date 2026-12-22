package piko

import (
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
)

func headerRegistry(t *testing.T) *ToolRegistry {
	t.Helper()
	return NewToolRegistry(ToolRegistryConfig{
		Workspace: t.TempDir(),
		Engine:    permissions.NewEngine(permissions.ModeBypass, nil),
	})
}

// A header naming an argument the tool's own schema does not declare renders an
// empty header.
func TestToolHeaderArgsExistInSchema(t *testing.T) {
	reg := headerRegistry(t)
	for name, h := range reg.ToolHeaders() {
		if h.Arg == "" {
			continue
		}
		props, ok := reg.tool(name).Parameters()["properties"].(map[string]any)
		if !ok {
			t.Errorf("%s: header names arg %q but the schema has no properties", name, h.Arg)
			continue
		}
		if _, ok := props[h.Arg]; !ok {
			t.Errorf("%s: header names arg %q, not in its schema", name, h.Arg)
		}
	}
}

func TestToolHeaderLabelsAreSet(t *testing.T) {
	for name, h := range headerRegistry(t).ToolHeaders() {
		if h.Label == "" {
			t.Errorf("%s: header has no label; omit Header() instead of returning a blank one", name)
		}
	}
}

// The TUI cannot import this package, so its tests stub the headers. Renaming a
// label fails here; tui.testToolHeaders has to change with it.
func TestToolHeadersMatchTUITestStub(t *testing.T) {
	want := map[string]serverapi.ToolHeader{
		"EditFile":    {Label: "Update", Arg: "path"},
		"WriteFile":   {Label: "Write", Arg: "path"},
		"ReadFile":    {Label: "Read", Arg: "path"},
		"ReadVideo":   {Label: "Read video", Arg: "path"},
		"GlobSearch":  {Label: "Glob", Arg: "pattern"},
		"GrepSearch":  {Label: "Grep", Arg: "pattern"},
		"Bash":        {Label: "Bash", Arg: "command"},
		"WebFetch":    {Label: "WebFetch", Arg: "url"},
		"Skill":       {Label: "Skill", Arg: "name"},
		"SendMessage": {Label: "SendMessage", Arg: "message"},
	}
	got := headerRegistry(t).ToolHeaders()
	for name, g := range got {
		w, ok := want[name]
		if !ok {
			t.Errorf("%s declares header %+v that tui.testToolHeaders does not stub", name, g)
			continue
		}
		if g != w {
			t.Errorf("%s header = %+v, want %+v", name, g, w)
		}
	}
	// Skill, SendMessage and ReadVideo register conditionally (skills configured,
	// child agents, ffmpeg installed), so only the always-registered tools are required here.
	for _, name := range []string{"EditFile", "WriteFile", "ReadFile", "GlobSearch", "GrepSearch", "Bash", "WebFetch"} {
		if _, ok := got[name]; !ok {
			t.Errorf("%s declares no header", name)
		}
	}
}

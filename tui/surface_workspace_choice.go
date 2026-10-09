package tui

import (
	"errors"
	"io/fs"
	"os"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

const workspaceChoiceHint = "↑/↓ navigate · enter select · esc cancel"

// workspaceChosenMsg resumes sel, in this window's workspace when moveHere is set.
type workspaceChosenMsg struct {
	sel      SessionInfo
	moveHere bool
}

// workspaceChoice asks where to resume a session started in another directory.
type workspaceChoice struct {
	sel     SessionInfo
	current string
	// gone marks a session directory that no longer exists, which only the current one can replace.
	gone   bool
	cursor int
}

var workspaceChoiceKeys = struct {
	up, down, choose, cancel key.Binding
}{
	up:     key.NewBinding(key.WithKeys("up", "k")),
	down:   key.NewBinding(key.WithKeys("down", "j")),
	choose: key.NewBinding(key.WithKeys("enter")),
	cancel: key.NewBinding(key.WithKeys("esc")),
}

// newWorkspaceChoice is nil when sel resumes where this window is, or cannot move:
// a live session keeps its directory, and a remote daemon's paths are not this machine's.
func newWorkspaceChoice(sel SessionInfo, current string, remote bool) *workspaceChoice {
	if remote || sel.Hosted || sel.Status != "" || sel.Workspace == "" || current == "" || sameDir(sel.Workspace, current) {
		return nil
	}
	_, err := os.Stat(sel.Workspace)
	c := &workspaceChoice{sel: sel, current: current, gone: errors.Is(err, fs.ErrNotExist)}
	if c.gone {
		c.cursor = 1
	}
	return c
}

func sameDir(a, b string) bool {
	if a == b {
		return true
	}
	ai, aerr := os.Stat(a)
	bi, berr := os.Stat(b)
	return aerr == nil && berr == nil && os.SameFile(ai, bi)
}

func (*workspaceChoice) id() string { return "workspace-choice" }

func (*workspaceChoice) bindings() []key.Binding {
	k := workspaceChoiceKeys
	return []key.Binding{k.up, k.down, k.choose, k.cancel}
}

func (c *workspaceChoice) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return surfaceResult{}, nil
	}
	switch {
	case key.Matches(keyMsg, workspaceChoiceKeys.up) && !c.gone:
		c.cursor = 0
	case key.Matches(keyMsg, workspaceChoiceKeys.down):
		c.cursor = 1
	case key.Matches(keyMsg, workspaceChoiceKeys.choose):
		return surfaceResult{close: true, intent: workspaceChosenMsg{sel: c.sel, moveHere: c.cursor == 1}}, nil
	case key.Matches(keyMsg, workspaceChoiceKeys.cancel):
		return surfaceResult{close: true, intent: sessionPickedMsg{}}, nil
	}
	return surfaceResult{}, nil
}

func (c *workspaceChoice) view(width, _ int) string {
	session := "Use session directory (" + sanitizeLabel(homePath(c.sel.Workspace)) + ")"
	if c.gone {
		session += ", no longer exists"
	}
	options := []string{session, "Use current directory (" + sanitizeLabel(homePath(c.current)) + ")"}
	var body strings.Builder
	body.WriteString("\n")
	for i, opt := range options {
		opt = wrapPanelText(opt, width, 2)
		if i == c.cursor {
			body.WriteString(boldStyle.Render("> ") + boldStyle.Underline(true).Render(opt) + "\n")
		} else {
			body.WriteString(dimStyle.Render("  "+opt) + "\n")
		}
	}
	body.WriteString("\n")
	title := "Resume " + sanitizeLabel(c.sel.Title()) + " in which directory?"
	return strings.TrimSuffix(panelView(title, body.String(), workspaceChoiceHint, width), "\n")
}

package tui

import (
	"context"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

const (
	addDirTitle   = "Add directory to workspace"
	addDirExplain = "pw code will be able to read, search and edit files in this directory without asking."
	// addDirRows caps the matches shown at once, as Claude Code lists ten.
	addDirRows = 10
)

// addDirMsg is an intent to run /add-dir with args.
type addDirMsg struct{ args string }

// dirAddedMsg carries /add-dir's answer; an open Permissions panel reads the directories again when it lands.
type dirAddedMsg struct {
	result string
	err    error
}

// dirCheckedMsg is the daemon's reading of a typed directory: from is the dialog it was typed in, nil for /add-dir <path>.
type dirCheckedMsg struct {
	from  *addDirSurface
	gen   int
	enter bool // the dialog adds the directory unless it has a problem; otherwise it lists the matches
	check serverapi.DirectoryCheck
	err   error
}

func checkDirectoryCmd(ctx context.Context, svc DirectoryService, input string, msg dirCheckedMsg) tea.Cmd {
	return func() tea.Msg {
		msg.check, msg.err = svc.CheckDirectory(ctx, input)
		return msg
	}
}

// quotedPath keeps a path's spaces whole through /add-dir and /permissions remove dir, which trim their arguments.
func quotedPath(path string) string {
	if strings.ContainsAny(path, " \t") {
		return `"` + path + `"`
	}
	return path
}

func rememberArgs(args string) bool {
	return strings.HasPrefix(strings.TrimSpace(args), "--remember")
}

// newAddDirChoice asks before /add-dir <path> opens the directory it resolved to; esc is No.
func newAddDirChoice(path string) *addDirChoice {
	return &addDirChoice{choiceSurface{
		title:   addDirTitle,
		subject: sanitizeLabel(homePath(path)),
		prompt:  addDirExplain,
		options: []choiceOption{
			{label: "Yes, for this session", intent: addDirMsg{args: quotedPath(path)}},
			{label: "Yes, and remember this directory", intent: addDirMsg{args: "--remember " + quotedPath(path)}},
			{label: "No", intent: noticeMsg{text: "Did not add " + path + " as a working directory.", style: dimStyle}},
		},
	}}
}

type addDirChoice struct{ choiceSurface }

func (c *addDirChoice) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	if k, ok := msg.(tea.KeyPressMsg); ok && key.Matches(k, pickerKeys.dismiss) {
		return c.choose(len(c.options) - 1)
	}
	return c.choiceSurface.update(msg)
}

// addDirSurface takes a directory to open for the session, listing the daemon's directories the input could complete to.
type addDirSurface struct {
	ctx     context.Context
	svc     DirectoryService
	input   textinput.Model
	gen     int      // the input a check answers; a check of an older one is dropped
	matches []string // absolute paths; they stay listed while a later input's check is out
	listed  bool     // matches answer the input as it stands, so tab may fill one in
	list    picker
	err     string // why the typed directory can't be added
}

func newAddDirSurface(ctx context.Context, svc DirectoryService) *addDirSurface {
	input := newRuleInput("")
	input.Placeholder = "Directory path…"
	return &addDirSurface{ctx: ctx, svc: svc, input: input}
}

func (s *addDirSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return surfaceResult{}, nil
	}
	switch {
	case key.Matches(keyMsg, pickerKeys.dismiss):
		return surfaceResult{close: true, intent: noticeMsg{text: "Did not add a working directory.", style: dimStyle}}, nil
	case key.Matches(keyMsg, pickerKeys.up, pickerKeys.down):
		s.list.navKey(keyMsg.String(), len(s.matches), addDirRows)
		return surfaceResult{}, nil
	case key.Matches(keyMsg, addDirKeys.complete):
		if !s.listed || s.list.cursor >= len(s.matches) {
			return surfaceResult{}, nil
		}
		s.input.SetValue(s.matches[s.list.cursor])
		s.input.CursorEnd()
		return surfaceResult{}, s.listMatches()
	case key.Matches(keyMsg, pickerKeys.confirm):
		if strings.TrimSpace(s.input.Value()) == "" {
			return surfaceResult{}, nil
		}
		return surfaceResult{}, s.check(true)
	}
	return s.edit(normalizeRuneKey(keyMsg))
}

// paste keeps a pasted path out of the composer behind.
func (s *addDirSurface) paste(text string) (surfaceResult, tea.Cmd) {
	return s.edit(tea.PasteMsg{Content: text})
}

func (s *addDirSurface) edit(msg tea.Msg) (surfaceResult, tea.Cmd) {
	before := s.input.Value()
	var cmd tea.Cmd
	s.input, cmd = s.input.Update(msg)
	if s.input.Value() == before {
		return surfaceResult{}, cmd
	}
	return surfaceResult{}, tea.Batch(cmd, s.listMatches())
}

// listMatches asks for what the input could complete to; an empty input lists nothing.
func (s *addDirSurface) listMatches() tea.Cmd {
	s.err = ""
	s.listed = false
	if strings.TrimSpace(s.input.Value()) == "" {
		s.gen++
		s.matches = nil
		return nil
	}
	return s.check(false)
}

func (s *addDirSurface) check(enter bool) tea.Cmd {
	s.gen++
	return checkDirectoryCmd(s.ctx, s.svc, s.input.Value(), dirCheckedMsg{from: s, gen: s.gen, enter: enter})
}

// land applies a check of the input as it still stands: enter adds the directory or says why it can't, typing lists its matches.
func (s *addDirSurface) land(msg dirCheckedMsg) surfaceResult {
	if msg.gen != s.gen {
		return surfaceResult{}
	}
	switch {
	case msg.err != nil:
		s.err = "Could not check the directory: " + msg.err.Error()
		s.matches = nil
	case msg.enter && msg.check.Problem != "":
		s.err = msg.check.Problem
	case msg.enter:
		return surfaceResult{close: true, intent: addDirMsg{args: quotedPath(msg.check.Path)}}
	default:
		s.matches, s.listed = msg.check.Completions, true
		s.list.resetTop()
	}
	return surfaceResult{}
}

func (s *addDirSurface) view(width, maxHeight int) string {
	s.input.SetWidth(max(width-searchBoxFocusedStyle.GetHorizontalFrameSize(), 1))
	head := "\n" + panelTitleStyle.Render(addDirTitle) + "\n\n" +
		wrapText(addDirExplain, width) + "\n\n" +
		wrapText("Enter the path to the directory:", width) + "\n" +
		searchBoxFocusedStyle.Width(width).Render(s.input.View()) + "\n"
	tail := "\n"
	if s.err != "" {
		tail += errorStyle.Render(wrapText(sanitizeLabel(s.err), width)) + "\n"
	}
	tail += dimStyle.Render(wrapText("↑/↓ select · tab complete · enter add · esc cancel", width))
	return head + s.matchRows(width, maxHeight-strings.Count(head, "\n")-strings.Count(tail, "\n")-1) + tail
}

// matchRows lists the matches in up to rows rows, scrolled to keep the selected one in view.
func (s *addDirSurface) matchRows(width, rows int) string {
	visible := min(len(s.matches), addDirRows, rows)
	if visible < len(s.matches) {
		// The rest are counted on a line above and below the window.
		visible = min(visible, rows-2)
	}
	if visible < 1 {
		return ""
	}
	s.list.setRows(len(s.matches), func(int) string { return "" })
	s.list.followCursor(visible)
	var b strings.Builder
	s.list.writeRows(&b, visible, width, func(i int, selected bool) string {
		return listRow(sanitizeLabel(filepath.Base(s.matches[i])+string(filepath.Separator)), selected)
	}, nil)
	return b.String()
}

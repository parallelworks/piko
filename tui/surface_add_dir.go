package tui

import (
	"context"
	"fmt"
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
	// addDirSuggestions caps the completions listed under the input, so the dialog stays short.
	addDirSuggestions = 8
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
	enter bool // the dialog adds the directory unless it has a problem; otherwise it completes the input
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

// addDirSurface takes a directory to open for the session, completing it on tab from the daemon's filesystem.
type addDirSurface struct {
	ctx         context.Context
	svc         DirectoryService
	input       textinput.Model
	gen         int      // the input a check answers; a check of an older one is dropped
	completions []string // the last tab's, while more than one matched
	err         string   // why the typed directory can't be added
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
	case key.Matches(keyMsg, addDirKeys.complete):
		return surfaceResult{}, s.check(false)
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
	if s.input.Value() != before {
		s.gen++
		s.completions, s.err = nil, ""
	}
	return surfaceResult{}, cmd
}

func (s *addDirSurface) check(enter bool) tea.Cmd {
	s.gen++
	return checkDirectoryCmd(s.ctx, s.svc, s.input.Value(), dirCheckedMsg{from: s, gen: s.gen, enter: enter})
}

// land applies a check of the input as it still stands: enter adds the directory or says why it can't, tab completes it.
func (s *addDirSurface) land(msg dirCheckedMsg) surfaceResult {
	if msg.gen != s.gen {
		return surfaceResult{}
	}
	switch {
	case msg.err != nil:
		s.err = "Could not check the directory: " + msg.err.Error()
	case msg.enter && msg.check.Problem != "":
		s.err = msg.check.Problem
	case msg.enter:
		return surfaceResult{close: true, intent: addDirMsg{args: quotedPath(msg.check.Path)}}
	default:
		s.complete(msg.check.Completions)
	}
	return surfaceResult{}
}

func (s *addDirSurface) complete(completions []string) {
	s.completions, s.err = nil, ""
	switch len(completions) {
	case 0:
		return
	case 1:
		s.setInput(completions[0])
		return
	}
	if prefix := commonPrefix(completions); len(prefix) > len(s.input.Value()) {
		s.setInput(prefix)
	}
	s.completions = completions
}

func (s *addDirSurface) setInput(value string) {
	s.input.SetValue(value)
	s.input.CursorEnd()
}

// commonPrefix is the longest prefix every item shares, cut at a rune boundary.
func commonPrefix(items []string) string {
	prefix := []rune(items[0])
	for _, item := range items[1:] {
		r := []rune(item)
		n := 0
		for n < len(prefix) && n < len(r) && prefix[n] == r[n] {
			n++
		}
		prefix = prefix[:n]
	}
	return string(prefix)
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
	tail += dimStyle.Render(wrapText("tab complete · enter add · esc cancel", width))
	return head + s.suggestions(width, maxHeight-strings.Count(head, "\n")-strings.Count(tail, "\n")-1) + tail
}

// suggestions lists the completions in up to rows rows, the last saying how many more there are when they don't all fit.
func (s *addDirSurface) suggestions(width, rows int) string {
	if rows <= 0 || len(s.completions) == 0 {
		return ""
	}
	n := min(len(s.completions), addDirSuggestions, rows)
	if n < len(s.completions) {
		n = min(n, rows-1)
	}
	var b strings.Builder
	for _, c := range s.completions[:n] {
		b.WriteString(dimStyle.Render(truncateLine("  "+sanitizeLabel(filepath.Base(c)+string(filepath.Separator)), width)) + "\n")
	}
	if more := len(s.completions) - n; more > 0 {
		b.WriteString(dimStyle.Render(truncateLine(fmt.Sprintf("  … %d more", more), width)) + "\n")
	}
	return b.String()
}

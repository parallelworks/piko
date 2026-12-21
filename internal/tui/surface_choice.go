package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// choiceSurface asks one question with numbered options; picking one closes it and hands the root its intent.
type choiceSurface struct {
	title   string
	subject string // what the question is about, such as a rule; empty for none
	prompt  string
	options []choiceOption
	cursor  int
	hint    string // the key line; empty for choiceHint
}

type choiceOption struct {
	label, description string
	intent             tea.Msg // nil only closes
}

func (c *choiceSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return surfaceResult{}, nil
	}
	switch {
	case key.Matches(keyMsg, pickerKeys.dismiss):
		return surfaceResult{close: true}, nil
	case key.Matches(keyMsg, pickerKeys.up):
		c.cursor = max(c.cursor-1, 0)
	case key.Matches(keyMsg, pickerKeys.down):
		c.cursor = min(c.cursor+1, len(c.options)-1)
	case key.Matches(keyMsg, pickerKeys.confirm):
		return c.choose(c.cursor)
	case key.Matches(keyMsg, choiceKeys.pick):
		if i := int(keyMsg.String()[0] - '1'); i < len(c.options) {
			return c.choose(i)
		}
	}
	return surfaceResult{}, nil
}

func (c *choiceSurface) choose(i int) (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true, intent: c.options[i].intent}, nil
}

const choiceHint = "↑/↓ choose · enter select · esc back"

func (c *choiceSurface) view(width, _ int) string {
	var b strings.Builder
	b.WriteString("\n" + panelTitleStyle.Render(c.title) + "\n")
	if c.subject != "" {
		b.WriteString("\n" + indentLines(boldStyle.Render(subjectText(c.subject, width-2)), "  ") + "\n\n")
	}
	b.WriteString(dimStyle.Render(wrapText(c.prompt, width)) + "\n\n")
	b.WriteString(c.optionsView(width))
	hint := c.hint
	if hint == "" {
		hint = choiceHint
	}
	b.WriteString("\n" + dimStyle.Render(hint))
	return b.String()
}

// subjectLines caps a long subject, such as a rule, so the question and its options stay on screen.
const subjectLines = 4

func subjectText(subject string, width int) string {
	return clampLines(wrapText(subject, width), subjectLines)
}

// optionsView wraps a description under itself rather than cutting it, as it may end in a path.
func (c *choiceSurface) optionsView(width int) string {
	labelWidth := 0
	for _, o := range c.options {
		labelWidth = max(labelWidth, lipgloss.Width(o.label))
	}
	var b strings.Builder
	for i, o := range c.options {
		if o.description == "" {
			b.WriteString(listRow(fmt.Sprintf("%d. %s", i+1, o.label), i == c.cursor) + "\n")
			continue
		}
		label := fmt.Sprintf("%d. %-*s", i+1, labelWidth, o.label)
		indent := lipgloss.Width(pickerPointer+label) + 2
		lines := strings.Split(wrapText(o.description, max(width-indent, 10)), "\n")
		for j, line := range lines {
			lines[j] = dimStyle.Render(line)
		}
		b.WriteString(listRow(label, i == c.cursor) + "  " + strings.Join(lines, "\n"+strings.Repeat(" ", indent)) + "\n")
	}
	return b.String()
}

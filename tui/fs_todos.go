package tui

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

const (
	todoIndent    = "  "
	todoPanelRows = 6
)

type todoRow struct {
	label  string
	status string
}

// Labels are model-controlled, so they are sanitized here. Reports false when the
// args don't parse, which the tool rejects too.
func parseTodos(argsJSON string) ([]todoRow, bool) {
	var a struct {
		Todos []struct {
			Content    string `json:"content"`
			Status     string `json:"status"`
			ActiveForm string `json:"activeForm"`
		} `json:"todos"`
	}
	if json.Unmarshal([]byte(argsJSON), &a) != nil {
		return nil, false
	}
	rows := make([]todoRow, 0, len(a.Todos))
	for _, t := range a.Todos {
		label := t.Content
		if t.Status == "in_progress" && t.ActiveForm != "" {
			label = t.ActiveForm
		}
		if label = sanitizeLabel(label); label == "" {
			continue
		}
		rows = append(rows, todoRow{label: label, status: t.Status})
	}
	return rows, true
}

// No rows plus true clears the panel (everything completed); false leaves it
// alone, so a call the tool goes on to reject cannot blank a live plan.
func todosFromArgs(argsJSON string) ([]todoRow, bool) {
	rows, ok := parseTodos(argsJSON)
	if !ok {
		return nil, false
	}
	for _, r := range rows {
		if r.status != "completed" {
			return rows, true
		}
	}
	return nil, true
}

// Rebuilds the panel across --resume and subagent switch-in; the last usable call wins.
func todosFromHistory(items []HistoryItem) ([]todoRow, bool) {
	var rows []todoRow
	found := false
	for _, it := range items {
		if it.Kind != "tool_call" || it.ToolName != "TodoWrite" {
			continue
		}
		if todos, ok := todosFromArgs(it.ToolArgs); ok {
			rows, found = todos, true
		}
	}
	return rows, found
}

// Keeps the running item in view; the reported count is everything not shown.
func todoWindow(rows []todoRow, limit int) ([]todoRow, int) {
	limit = max(limit, 1)
	if len(rows) <= limit {
		return rows, 0
	}
	start := 0
	for i, r := range rows {
		if r.status == "in_progress" {
			start = max(i-1, 0)
			break
		}
	}
	start = min(start, len(rows)-limit)
	return rows[start : start+limit], len(rows) - limit
}

func renderTodoRow(r todoRow) string {
	switch r.status {
	case "completed":
		return todoDoneStyle.Render("☒ " + r.label)
	case "in_progress":
		return boldStyle.Render("☐ " + r.label)
	default:
		return dimStyle.Render("☐ " + r.label)
	}
}

// Capped at a fraction of the screen so a long plan cannot crowd out the transcript.
func (m FSModel) todoPanelView() string {
	if m.todosHidden {
		return ""
	}
	rows := m.cur().todos
	if len(rows) == 0 {
		return ""
	}
	visible, hidden := todoWindow(rows, min(todoPanelRows, max(m.height/4, 3)))

	var b strings.Builder
	for _, r := range visible {
		b.WriteString(ansi.Truncate(todoIndent+renderTodoRow(r), m.lineW(), "…") + "\n")
	}
	if hidden > 0 {
		b.WriteString(todoIndent + dimStyle.Render(fmt.Sprintf("… +%d more", hidden)) + "\n")
	}
	return b.String()
}

// RenderTodoLines renders a TodoWrite call as plain checkbox rows, for -p output.
func RenderTodoLines(argsJSON string) []string {
	rows, _ := parseTodos(argsJSON)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		box := "☐"
		if r.status == "completed" {
			box = "☒"
		}
		out = append(out, todoIndent+box+" "+r.label)
	}
	return out
}

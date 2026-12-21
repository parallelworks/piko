package tui

import (
	"encoding/json"
	"fmt"

	"github.com/charmbracelet/x/ansi"
)

const (
	todoIndent    = "  "
	todoRowIndent = "    "
	todoPanelRows = 6

	todoBoxPending = "□"
	todoBoxRunning = "■"
	todoBoxDone    = "✔"
)

type todoRow struct {
	label  string
	status string
}

// parseTodos sanitizes the model-controlled labels; false means args the tool rejects too.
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

// todosFromArgs' false leaves the panel alone, so a call the tool rejects cannot blank a live plan.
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

// Keeps the running item in view; elisions count by status since the tail can hide pending rows.
func todoWindow(rows []todoRow, limit int) (visible []todoRow, hiddenDone, hiddenOther int) {
	limit = max(limit, 1)
	if len(rows) <= limit {
		return rows, 0, 0
	}
	start := 0
	for i, r := range rows {
		if r.status == "in_progress" {
			start = max(i-1, 0)
			break
		}
	}
	start = min(start, len(rows)-limit)
	for i, r := range rows {
		if i >= start && i < start+limit {
			continue
		}
		if r.status == "completed" {
			hiddenDone++
		} else {
			hiddenOther++
		}
	}
	return rows[start : start+limit], hiddenDone, hiddenOther
}

func todoBox(status string) string {
	switch status {
	case "completed":
		return todoBoxDone
	case "in_progress":
		return todoBoxRunning
	default:
		return todoBoxPending
	}
}

// Marker and label are styled apart so the strikethrough stops before the tick.
func renderTodoRow(r todoRow) string {
	switch r.status {
	case "completed":
		return successStyle.Render(todoBoxDone) + " " + todoDoneStyle.Render(r.label)
	case "in_progress":
		return activityStyle.Render(todoBoxRunning) + " " + boldStyle.Render(r.label)
	default:
		return dimStyle.Render(todoBoxPending + " " + r.label)
	}
}

func firstTodoWithStatus(rows []todoRow, status string) string {
	for _, r := range rows {
		if r.status == status {
			return r.label
		}
	}
	return ""
}

func (m FSModel) todosVisible() bool {
	return !m.todosHidden && len(m.cur().todos) > 0
}

func (m FSModel) todoToggleHint() string {
	switch {
	case len(m.cur().todos) == 0 || m.host.owner() != nil:
		return ""
	case m.todosHidden:
		return "ctrl+t to show tasks"
	default:
		return "ctrl+t to hide tasks"
	}
}

func (m FSModel) nextTodoLine() []string {
	next := firstTodoWithStatus(m.cur().todos, "pending")
	if next == "" || !m.activityVisible() {
		return nil
	}
	return []string{ansi.Truncate(resultGutter()+dimStyle.Render("Next: "+next), m.lineW(), "…")}
}

// Capped at a fraction of the screen so a long plan cannot crowd out the transcript.
func (m FSModel) todoPanelLines() []string {
	if m.todosHidden {
		return m.nextTodoLine()
	}
	if !m.todosVisible() {
		return nil
	}
	visible, hiddenDone, hiddenOther := todoWindow(m.cur().todos, min(todoPanelRows, max(m.height/4, 3)))

	// Only drawn when there is an activity line above for the plan to hang from.
	lead := todoRowIndent
	if m.activityVisible() {
		lead = resultGutter()
	}

	var out []string
	for i, r := range visible {
		prefix := todoRowIndent
		if i == 0 {
			prefix = lead
		}
		out = append(out, ansi.Truncate(prefix+renderTodoRow(r), m.lineW(), "…"))
	}
	if hidden := hiddenDone + hiddenOther; hidden > 0 {
		summary := fmt.Sprintf("… +%d completed", hiddenDone)
		if hiddenOther > 0 {
			summary = fmt.Sprintf("… +%d more", hidden)
		}
		out = append(out, todoRowIndent+dimStyle.Render(summary))
	}
	return out
}

// RenderTodoLines renders a TodoWrite call as plain checkbox rows, for -p output.
func RenderTodoLines(argsJSON string) []string {
	rows, _ := parseTodos(argsJSON)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, todoIndent+todoBox(r.status)+" "+r.label)
	}
	return out
}

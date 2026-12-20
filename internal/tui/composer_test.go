package tui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestComposerReleaseSelectionKeepsWhitespace(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.composer.setValue("hello   world")
	m.composer.pressSelection(cell{col: 5})
	m.composer.dragSelection(cell{col: 8})
	if text := m.composer.releaseSelection(); text != "   " {
		t.Fatalf("copied %q, want three spaces", text)
	}
	if !m.composer.sel.shown || m.composer.sel.dragging {
		t.Fatalf("selection after release: %+v", m.composer.sel)
	}
}

func TestInputBoxViewAgentFrame(t *testing.T) {
	child := &agentSession{id: "task-2", name: "Review auth changes", color: "green"}
	got := inputBoxView(40, "> hi", child, "", false)
	lines := strings.Split(got, "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %d, want 3:\n%s", len(lines), got)
	}
	if top := ansi.Strip(lines[0]); !strings.HasPrefix(top, "─ @task-2 · Review auth changes ─") {
		t.Errorf("top rule = %q, want the @handle and name chip", top)
	}
	for i, ln := range []string{lines[0], lines[2]} {
		if w := ansi.StringWidth(ln); w != 40 {
			t.Errorf("rule %d width = %d, want 40: %q", i, w, ln)
		}
		if !strings.Contains(ln, "\x1b[92m") {
			t.Errorf("rule %d is not in the agent color: %q", i, ln)
		}
	}
	if !strings.Contains(lines[0], "\x1b[1;92m@task-2") {
		t.Errorf("the handle is not bold in the agent color: %q", lines[0])
	}
	if lines[1] != "> hi" {
		t.Errorf("body = %q, want untouched", lines[1])
	}
}

func TestInputBoxViewAgentFrameFallbacks(t *testing.T) {
	plain := &agentSession{id: "task-3", name: "task-3"}
	top, _, _ := strings.Cut(inputBoxView(40, "> hi", plain, "", false), "\n")
	if stripped := ansi.Strip(top); !strings.HasPrefix(stripped, "─ @task-3 ─") {
		t.Errorf("a name equal to the id repeats on the chip: %q", stripped)
	}
	if !strings.Contains(top, dimSGR) || !strings.Contains(top, "\x1b[1m@task-3") {
		t.Errorf("an uncolored child should keep dim rules with a bold handle: %q", top)
	}

	long := &agentSession{id: "task-4", name: strings.Repeat("x", 60) + "\nsecond line", color: "blue"}
	top, _, _ = strings.Cut(inputBoxView(80, "> hi", long, "", false), "\n")
	top = ansi.Strip(top)
	if !strings.Contains(top, strings.Repeat("x", 37)+"... ─") || ansi.StringWidth(top) != 80 {
		t.Errorf("a long name should clip and keep the rule full width: %q", top)
	}

	wide := &agentSession{id: "task-5", name: strings.Repeat("設", 60), color: "blue"}
	top, _, _ = strings.Cut(inputBoxView(80, "> hi", wide, "", false), "\n")
	if ansi.StringWidth(top) != 80 {
		t.Errorf("a wide-character name should clip by cell width: %q", ansi.Strip(top))
	}

	if got := inputBoxView(40, "> hi", nil, "", false); got != ruleLine(40)+"\n> hi\n"+ruleLine(40) {
		t.Errorf("no agent should keep the plain frame: %q", got)
	}
}

// Shell mode colors the input's rules as it does the prompt's !.
func TestInputBoxViewShellModeRules(t *testing.T) {
	rule := shellPrefixStyle.Render(strings.Repeat("─", 40))
	if got := inputBoxView(40, "! hi", nil, "", true); got != rule+"\n! hi\n"+rule {
		t.Errorf("shell-mode frame = %q, want rules in shell mode's color", got)
	}
}

func TestInputBoxViewSessionNameChip(t *testing.T) {
	top, _, _ := strings.Cut(inputBoxView(40, "> hi", nil, "Config loader errors", false), "\n")
	if stripped := ansi.Strip(top); stripped != strings.Repeat("─", 17)+" Config loader errors ─" {
		t.Errorf("top rule = %q, want the label right-aligned", stripped)
	}
	if !strings.Contains(top, dimSGR) {
		t.Errorf("the label should keep the dim rule style: %q", top)
	}
}

func TestInputBoxViewSessionNameChipBesideAgent(t *testing.T) {
	child := &agentSession{id: "task-2", name: "Review auth changes", color: "green"}
	top, _, _ := strings.Cut(inputBoxView(80, "> hi", child, "Config loader errors", false), "\n")
	stripped := ansi.Strip(top)
	if !strings.HasPrefix(stripped, "─ @task-2 · Review auth changes ─") || !strings.HasSuffix(stripped, "─ Config loader errors ─") {
		t.Errorf("top rule = %q, want the agent chip left and the label right", stripped)
	}
	if w := ansi.StringWidth(top); w != 80 {
		t.Errorf("top rule width = %d, want 80: %q", w, top)
	}
	if !strings.Contains(top, "\x1b[92m Config loader errors ─") {
		t.Errorf("the label should take the agent color: %q", top)
	}
}

func TestInputBoxViewSessionNameChipFits(t *testing.T) {
	long := strings.Repeat("x", 60)
	top, _, _ := strings.Cut(inputBoxView(80, "> hi", nil, long, false), "\n")
	if stripped := ansi.Strip(top); !strings.HasSuffix(stripped, "─ "+strings.Repeat("x", 37)+"... ─") || ansi.StringWidth(top) != 80 {
		t.Errorf("a long label should clip and keep the rule full width: %q", stripped)
	}

	top, _, _ = strings.Cut(inputBoxView(30, "> hi", nil, long, false), "\n")
	if stripped := ansi.Strip(top); stripped != "─ "+strings.Repeat("x", 23)+"... ─" {
		t.Errorf("a narrow rule should clip the label to what fits: %q", stripped)
	}

	child := &agentSession{id: "task-2", name: "Review auth changes", color: "green"}
	top, _, _ = strings.Cut(inputBoxView(38, "> hi", child, "Config loader errors", false), "\n")
	if stripped := ansi.Strip(top); stripped != "─ @task-2 · Review auth changes ──────" {
		t.Errorf("no room beside the agent chip should drop the label: %q", stripped)
	}

	top, _, _ = strings.Cut(inputBoxView(39, "> hi", child, "Fix", false), "\n")
	if stripped := ansi.Strip(top); stripped != "─ @task-2 · Review auth changes ─ Fix ─" {
		t.Errorf("a short label that fits should not be dropped: %q", stripped)
	}

	wide := strings.Repeat("設", 30)
	top, _, _ = strings.Cut(inputBoxView(40, "> hi", nil, wide, false), "\n")
	if stripped := ansi.Strip(top); ansi.StringWidth(top) != 40 || !strings.HasSuffix(stripped, "設... ─") {
		t.Errorf("a wide-character label should clip by cell width: %q", stripped)
	}

	top, _, _ = strings.Cut(inputBoxView(40, "> hi", nil, "Lease\x07\x1b[31m takeover", false), "\n")
	if stripped := ansi.Strip(top); !strings.HasSuffix(stripped, "─ Lease[31m takeover ─") {
		t.Errorf("control characters should be stripped from the label: %q", stripped)
	}
}

func slashHighlightFS(t *testing.T) FSModel {
	t.Helper()
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Commands: []SlashCommandInfo{
		{Name: "model", Usage: "/model [model-name]"},
		{Name: "clear", Usage: "/clear"},
	}})
	return sizedFS(t, m, 60, 20)
}

func inputRows(m FSModel) []string {
	rows := strings.Split(m.inputView(), "\n")
	return rows[1 : len(rows)-1]
}

func TestInputHighlightsKnownSlashCommand(t *testing.T) {
	cases := []struct {
		value   string
		painted string // expected right after slashCmdOn, "" for no highlight
	}{
		{"/mod", ""},
		{"/model", "/model"},
		{"/model sonnet", "/model" + sgrReset + " sonnet"},
		{"use /clear now", "/clear" + sgrReset + " now"},
	}
	for _, tc := range cases {
		m := slashHighlightFS(t)
		m.composer.textarea.SetValue(tc.value)
		row := inputRows(m)[0]
		switch {
		case tc.painted == "" && strings.Contains(row, slashCmdOn):
			t.Errorf("%q: unknown command was painted:\n%q", tc.value, row)
		case tc.painted != "" && !strings.Contains(row, slashCmdOn+tc.painted):
			t.Errorf("%q: want %q painted:\n%q", tc.value, tc.painted, row)
		}
	}
}

func TestInputSlashHighlightKeepsCaretVisible(t *testing.T) {
	cases := []struct {
		col  int
		want string // the caret cell
	}{
		{0, "/"},
		{3, "d"},
	}
	for _, tc := range cases {
		m := slashHighlightFS(t)
		m.composer.textarea.SetValue("/model")
		m.composer.textarea.SetCursorColumn(tc.col)
		row := inputRows(m)[0]
		caret := regexp.MustCompile("\x1b\\[7[;0-9]*m").FindString(row)
		if caret == "" {
			t.Fatalf("column %d: caret's reverse SGR was dropped:\n%q", tc.col, row)
		}
		if !strings.Contains(row, caret+slashCmdOn+tc.want) {
			t.Errorf("column %d: token color does not wrap the caret:\n%q", tc.col, row)
		}
	}
}

func TestInputArgumentHint(t *testing.T) {
	cases := []struct {
		value string
		want  string // stripped first row, trailing padding trimmed
	}{
		{"/model", "> /model  [model-name]"},
		{"/model ", "> /model  [model-name]"},
		{"/model x", "> /model x"},
		{"/model x ", "> /model x  [model-name]"},
		{"/clear", "> /clear"},
		{"/mod", "> /mod"},
		{"/model\nx", "> /model"},
	}
	for _, tc := range cases {
		m := slashHighlightFS(t)
		m.composer.textarea.SetValue(tc.value)
		if got := strings.TrimRight(ansi.Strip(inputRows(m)[0]), " "); got != tc.want {
			t.Errorf("%q: row = %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestInputArgumentHintTruncatesToWidth(t *testing.T) {
	m := slashHighlightFS(t)
	m.composer.commands = []SlashCommandInfo{{Name: "model", Usage: "/model " + strings.Repeat("x", 200)}}
	m.composer.textarea.SetValue("/model")
	row := inputRows(m)[0]
	if w := ansi.StringWidth(row); w != m.width {
		t.Errorf("row width = %d, want %d:\n%q", w, m.width, ansi.Strip(row))
	}
	if !strings.HasSuffix(ansi.Strip(row), "xxx") {
		t.Errorf("hint missing from row: %q", ansi.Strip(row))
	}
}

func TestInputSlashHighlightSkipsNonCommands(t *testing.T) {
	m := slashHighlightFS(t)
	m.composer.setValue("!ls /model")
	if row := inputRows(m)[0]; strings.Contains(row, slashCmdOn) || strings.Contains(row, "[model-name]") {
		t.Errorf("a shell command's /model argument was treated as a command:\n%q", row)
	}
}

func TestInputArgumentHintStaysOutOfSelection(t *testing.T) {
	m := slashHighlightFS(t)
	m.composer.textarea.SetValue("/model")
	m.composer.sel.shown = true
	m.composer.sel.anchor, m.composer.sel.cursor = cell{}, cell{col: 40}
	m.composer.sel.text = selectionTextLines(m.composer.contentLines(), m.composer.sel.anchor, m.composer.sel.cursor)
	row := inputRows(m)[0]
	if !strings.Contains(row, dimStyle.Render("[model-name]")) {
		t.Errorf("hint was painted as selected text:\n%q", row)
	}
}

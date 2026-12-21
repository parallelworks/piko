package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func selectionFS(t *testing.T, value string, width int) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, width, 24)
	m.composer.setValue(value)
	return m
}

func selectComposer(t *testing.T, m *FSModel, a, b cell) string {
	t.Helper()
	m.composer.pressSelection(a)
	m.composer.dragSelection(b)
	copied := m.composer.releaseSelection()
	if !m.composer.textarea.HasSelection() {
		t.Fatalf("no native selection for %v to %v; copied %q, rows %q", a, b, copied, m.composer.contentLines())
	}
	return copied
}

func TestComposerSelectionArrowCollapse(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		for _, right := range []bool{false, true} {
			m := selectionFS(t, "hello world!", 40)
			a, b := cell{0, 2}, cell{0, 8}
			if reverse {
				a, b = b, a
			}
			if got := selectComposer(t, &m, a, b); got != "llo wo" {
				t.Fatalf("copied %q", got)
			}
			code, col := tea.KeyLeft, 2
			if right {
				code, col = tea.KeyRight, 8
			}
			m = fsKey(t, m, tea.KeyPressMsg{Code: code})
			if m.composer.textarea.Column() != col || m.composer.textarea.HasSelection() || m.composer.sel.shown {
				t.Errorf("reverse=%v right=%v: col=%d native=%v overlay=%v", reverse, right, m.composer.textarea.Column(), m.composer.textarea.HasSelection(), m.composer.sel.shown)
			}
			m = fsKey(t, m, tea.KeyPressMsg{Code: 'X', Text: "X"})
			want := []rune("hello world!")
			if got := m.composer.value(); got != string(want[:col])+"X"+string(want[col:]) {
				t.Errorf("insert after collapse = %q", got)
			}
		}
	}
}

func TestComposerSelectionEdits(t *testing.T) {
	cases := []struct {
		name string
		msg  tea.Msg
		want string
	}{
		{"type", tea.KeyPressMsg{Code: 'X', Text: "X"}, "abXgh"},
		{"backspace", tea.KeyPressMsg{Code: tea.KeyBackspace}, "abgh"},
		{"delete", tea.KeyPressMsg{Code: tea.KeyDelete}, "abgh"},
		{"paste", tea.PasteMsg{Content: "猫\nZ"}, "ab猫\nZgh"},
		{"clipboard", clipboardImageMsg{text: "猫\nZ"}, "ab猫\nZgh"},
		{"newline", tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl}, "ab\ngh"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := selectionFS(t, "abcdefgh", 40)
			selectComposer(t, &m, cell{0, 6}, cell{0, 2})
			next, _ := m.Update(tc.msg)
			m = next.(FSModel)
			if got := m.composer.value(); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if m.composer.textarea.HasSelection() || m.composer.sel.shown {
				t.Error("selection remains after edit")
			}
		})
	}
}

func TestComposerSelectionMultilineAndUnicode(t *testing.T) {
	cases := []struct {
		value          string
		a, b           cell
		selected, want string
	}{
		{"a猫éz", cell{0, 1}, cell{0, 4}, "猫é", "aXz"},
		{"one\ntwo\nthree", cell{0, 1}, cell{2, 2}, "ne\ntwo\nth", "oXree"},
		{"ab  \ncd", cell{0, 2}, cell{1, 0}, "  \n", "abXcd"},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			m := selectionFS(t, tc.value, 40)
			selectComposer(t, &m, tc.b, tc.a)
			if got := m.composer.textarea.SelectedText(); got != tc.selected {
				t.Fatalf("selected %q, want %q", got, tc.selected)
			}
			m = fsKey(t, m, tea.KeyPressMsg{Code: 'X', Text: "X"})
			if got := m.composer.value(); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestComposerSelectionWrappedAndScrolled(t *testing.T) {
	m := selectionFS(t, "abcdefghijklmnopqrstuvwx", 12)
	selectComposer(t, &m, cell{0, 3}, cell{1, 3})
	selected := m.composer.textarea.SelectedText()
	if selected == "" || strings.Contains(selected, "\n") {
		t.Fatalf("wrapped selected %q", selected)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'X', Text: "X"})
	if got := m.composer.value(); got != strings.Replace("abcdefghijklmnopqrstuvwx", selected, "X", 1) {
		t.Errorf("wrapped replacement %q, selected %q", got, selected)
	}

	value := strings.Join([]string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve"}, "\n")
	m = selectionFS(t, value, 40)
	if m.composer.textarea.ScrollYOffset() == 0 {
		t.Fatal("expected scrolled input")
	}
	lines := m.composer.contentLines()
	selectComposer(t, &m, cell{0, 1}, cell{1, 2})
	selected = m.composer.textarea.SelectedText()
	if selected != lines[0][1:]+"\n"+lines[1][:2] {
		t.Fatalf("scrolled selection %q, rows %q", selected, lines)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft})
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'X', Text: "X"})
	if got := m.composer.value(); got != strings.Replace(value, selected, "X"+selected, 1) {
		t.Errorf("scrolled collapse = %q", got)
	}
}

func TestComposerKeyboardSelectionAndHistory(t *testing.T) {
	m := selectionFS(t, "hello", 40)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift})
	if got := m.composer.textarea.SelectedText(); got != "lo" {
		t.Fatalf("keyboard selected %q", got)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	if m.composer.textarea.Column() != 5 {
		t.Fatalf("right collapse column %d", m.composer.textarea.Column())
	}

	m.composer.inputHistory = []InputEntry{{Text: "older"}}
	m.composer.historyIdx = 1
	selectComposer(t, &m, cell{0, 1}, cell{0, 3})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if m.composer.value() != "hello" || m.composer.browsingHistory() {
		t.Errorf("up recalled history with selection: %q", m.composer.value())
	}
}

func TestComposerKeyboardSelectionStyleAndSlash(t *testing.T) {
	for _, value := range []string{"hello", "say /model now"} {
		t.Run(value, func(t *testing.T) {
			m := selectionFS(t, value, 40)
			m.composer.commands = []SlashCommandInfo{{Name: "model"}}
			if value != "hello" {
				m.composer.textarea.SetCursorColumn(len([]rune("say /model")))
			}
			for range 3 {
				m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift})
			}
			row := inputRows(m)[0]
			if !strings.Contains(row, selectionOn) {
				t.Errorf("selection does not use white on blue: %q", row)
			}
			if value != "hello" {
				if !strings.Contains(row, slashCmdOn+"/mo") || !strings.Contains(row, selectionOn+"del") {
					t.Errorf("slash selection colors are incorrect: %q", row)
				}
			}
		})
	}
}

func TestComposerSelectionEmojiCluster(t *testing.T) {
	for _, emoji := range []string{"👩‍💻", "🇺🇸", "👍🏽"} {
		t.Run(emoji, func(t *testing.T) {
			m := selectionFS(t, emoji+"abc", 40)
			if got := selectComposer(t, &m, cell{0, 2}, cell{0, 3}); got != "a" {
				t.Fatalf("selected %q, want a", got)
			}
			m = fsKey(t, m, tea.KeyPressMsg{Code: 'X', Text: "X"})
			if got := m.composer.value(); got != emoji+"Xbc" {
				t.Errorf("replacement = %q", got)
			}
			m.composer.pressSelection(cell{0, 2})
			m.composer.releaseSelection()
			m = fsKey(t, m, tea.KeyPressMsg{Code: 'Y', Text: "Y"})
			if got := m.composer.value(); got != emoji+"YXbc" {
				t.Errorf("click insertion = %q", got)
			}
		})
	}
}

func TestComposerSelectionDragPastEmoji(t *testing.T) {
	m := selectionFS(t, "👩‍💻abc", 40)
	m.composer.pressSelection(cell{0, 2})
	m.composer.dragSelection(cell{0, 3})
	if got := m.inputView(); !strings.Contains(got, selectionOn+"a") || strings.Contains(got, selectionOn+"👩") {
		t.Errorf("drag highlight does not match selected character: %q", got)
	}
}

func TestComposerSelectionTrailingWrapCollapse(t *testing.T) {
	m := selectionFS(t, "aaaaaaaaa \nsecond", 12)
	selectComposer(t, &m, cell{1, 0}, cell{2, 2})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	if m.composer.textarea.Line() != 1 || m.composer.textarea.Column() != 2 {
		t.Fatalf("collapse at %d:%d", m.composer.textarea.Line(), m.composer.textarea.Column())
	}
}

func TestComposerSelectionMultiClick(t *testing.T) {
	fakeClickClock(t)
	for _, tc := range []struct {
		value, word string
		col         int
	}{
		{"hello world", "world", 7},
		{"see login-01.cluster-a.hpc.example.com", "login-01.cluster-a.hpc.example.com", 10},
		{"👩‍💻abc", "abc", 2},
		{"🇺🇸abc", "abc", 2},
		{"👍🏽abc", "abc", 2},
		{"👩‍💻abc", "👩‍💻", 1},
		{"éclair", "éclair", 1},
	} {
		t.Run(tc.value+tc.word, func(t *testing.T) {
			m := selectionFS(t, tc.value, 60)
			m.composer.pressSelection(cell{0, tc.col})
			m.composer.releaseSelection()
			m.composer.pressSelection(cell{0, tc.col})
			// The word highlights at the second press, before the release.
			if !m.composer.sel.shown || !strings.Contains(m.inputView(), selectionOn) {
				t.Fatalf("double click painted nothing at the press: shown=%v", m.composer.sel.shown)
			}
			m.composer.releaseSelection()
			if got := m.composer.textarea.SelectedText(); got != tc.word {
				t.Fatalf("double-click selected %q, want %q", got, tc.word)
			}
			m = fsKey(t, m, tea.KeyPressMsg{Code: 'X', Text: "X"})
			if got, want := m.composer.value(), strings.Replace(tc.value, tc.word, "X", 1); got != want {
				t.Errorf("double-click replacement %q, want %q", got, want)
			}
			m = selectionFS(t, tc.value, 60)
			for range 3 {
				m.composer.pressSelection(cell{0, tc.col})
				m.composer.releaseSelection()
			}
			if got := m.composer.textarea.SelectedText(); got != tc.value {
				t.Errorf("triple-click selected %q, want %q", got, tc.value)
			}
		})
	}
}

func TestComposerSelectionDoubleClickDragsByWord(t *testing.T) {
	fakeClickClock(t)
	for _, tc := range []struct {
		name  string
		drag  cell
		want  string
		typed string
	}{
		{name: "right", drag: cell{0, 40}, want: "login-01.cluster-a.hpc.example.com now", typed: "see X"},
		{name: "left", drag: cell{0, 1}, want: "see login-01.cluster-a.hpc.example.com", typed: "X now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := selectionFS(t, "see login-01.cluster-a.hpc.example.com now", 60)
			m.composer.pressSelection(cell{0, 8})
			m.composer.releaseSelection()
			m.composer.pressSelection(cell{0, 8})
			m.composer.dragSelection(tc.drag)
			if got := m.composer.releaseSelection(); got != tc.want {
				t.Fatalf("drag by words copied %q, want %q", got, tc.want)
			}
			m = fsKey(t, m, tea.KeyPressMsg{Code: 'X', Text: "X"})
			if got := m.composer.value(); got != tc.typed {
				t.Errorf("typing replaced the selection with %q, want %q", got, tc.typed)
			}
		})
	}
}

func TestComposerSelectionAttachmentReplacement(t *testing.T) {
	t.Run("collapsed paste", func(t *testing.T) {
		m := selectionFS(t, "before middle after", 40)
		selectComposer(t, &m, cell{0, 7}, cell{0, 13})
		next, cmd := m.Update(tea.PasteMsg{Content: strings.Repeat("x", 1000)})
		m = next.(FSModel)
		if cmd == nil || !strings.HasPrefix(m.composer.value(), "before [Uploading paste ") || !strings.HasSuffix(m.composer.value(), "  after") {
			t.Fatalf("collapsed paste = %q", m.composer.value())
		}
	})
	t.Run("image", func(t *testing.T) {
		m := selectionFS(t, "before middle after", 40)
		selectComposer(t, &m, cell{0, 7}, cell{0, 13})
		if err := m.composer.attachImage(m.agent, tinyPNG(t), "image/png"); err != nil {
			t.Fatal(err)
		}
		if got := m.composer.value(); got != "before [Image #1]  after" {
			t.Errorf("image insertion = %q", got)
		}
	})
	t.Run("failed image", func(t *testing.T) {
		m := selectionFS(t, "before middle after", 40)
		selectComposer(t, &m, cell{0, 7}, cell{0, 13})
		if err := m.composer.attachImage(m.agent, []byte("bad"), "image/png"); err == nil {
			t.Fatal("expected image failure")
		}
		if !m.composer.textarea.HasSelection() || m.composer.value() != "before middle after" {
			t.Fatal("failure changed selection or text")
		}
	})
}

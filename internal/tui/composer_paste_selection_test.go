package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestReplaceInInputPreservesSelection(t *testing.T) {
	cases := []struct {
		name, value, old, new, selected string
		start, end                      cell
	}{
		{"before", "alpha [old] omega", "[old]", "[new placeholder]", "alpha", cell{0, 0}, cell{0, 5}},
		{"after", "alpha [old] omega", "[old]", "x", "omega", cell{0, 12}, cell{0, 17}},
		{"adjacent before", "alpha[old]", "[old]", "x", "alpha", cell{0, 0}, cell{0, 5}},
		{"adjacent after", "[old]omega", "[old]", "longer", "omega", cell{0, 5}, cell{0, 10}},
		{"multiline before", "first\nALPHA\n[old]\nlast", "[old]", "x", "rst\nALP", cell{0, 2}, cell{1, 3}},
		{"multiline after", "前[old]\n猫abc\nsecond", "[old]", "長\nv", "abc\nsec", cell{1, 2}, cell{2, 3}},
		{"line break selected", "one\n[old]", "[old]", "x", "e\n", cell{0, 2}, cell{1, 0}},
		{"empty lines", "[old]\n\nx\n\nend", "[old]", "a\nb", "\nx\n", cell{1, 0}, cell{3, 0}},
	}
	for _, tc := range cases {
		for _, reverse := range []bool{false, true} {
			name := tc.name
			if reverse {
				name += " reverse"
			}
			t.Run(name, func(t *testing.T) {
				m := selectionFS(t, tc.value, 80)
				a, b := tc.start, tc.end
				if reverse {
					a, b = b, a
				}
				selectComposer(t, &m, a, b)
				if got := m.composer.textarea.SelectedText(); got != tc.selected {
					t.Fatalf("initial selection %q, want %q", got, tc.selected)
				}
				if !m.composer.replaceInInput(tc.old, tc.new) {
					t.Fatal("replacement was not applied")
				}
				wantValue := strings.Replace(tc.value, tc.old, tc.new, 1)
				if got := m.composer.value(); got != wantValue {
					t.Fatalf("value %q, want %q", got, wantValue)
				}
				if got := m.composer.textarea.SelectedText(); got != tc.selected {
					t.Fatalf("selection %q, want %q", got, tc.selected)
				}
				start := strings.Index(wantValue, tc.selected)
				wantCursor := start + len(tc.selected)
				if reverse {
					wantCursor = start
				}
				if got := m.composer.cursorOffset(); got != wantCursor {
					t.Errorf("cursor offset %d, want %d", got, wantCursor)
				}
				if m.composer.sel.shown {
					t.Error("stale mouse overlay remains after replacement")
				}
				m = fsKey(t, m, tea.KeyPressMsg{Code: 'X', Text: "X"})
				if got, want := m.composer.value(), strings.Replace(wantValue, tc.selected, "X", 1); got != want {
					t.Errorf("typing = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestReplaceInInputPreservesScrolledAndWrappedSelection(t *testing.T) {
	cases := []struct {
		name, value, new string
		width            int
		start, end       cell
	}{
		{"wrapped", "[old] abcdefghijklmnopqrstuvwxyz", "a-long-placeholder", 12, cell{1, 1}, cell{2, 2}},
		{"scrolled", "[old]\n" + strings.Join([]string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve"}, "\n"), "replacement", 40, cell{0, 1}, cell{2, 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := selectionFS(t, tc.value, tc.width)
			if tc.name == "scrolled" && m.composer.textarea.ScrollYOffset() == 0 {
				t.Fatal("expected scrolled input")
			}
			selectComposer(t, &m, tc.start, tc.end)
			selected := m.composer.textarea.SelectedText()
			if !m.composer.replaceInInput("[old]", tc.new) {
				t.Fatal("replacement was not applied")
			}
			if got := m.composer.textarea.SelectedText(); got != selected {
				t.Fatalf("selection %q, want %q", got, selected)
			}
			m = fsKey(t, m, tea.KeyPressMsg{Code: 'X', Text: "X"})
			want := strings.Replace(strings.Replace(tc.value, "[old]", tc.new, 1), selected, "X", 1)
			if got := m.composer.value(); got != want {
				t.Errorf("typing = %q, want %q", got, want)
			}
		})
	}
}

func TestReplaceInInputPreservesKeyboardSelectionDirection(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		m := selectionFS(t, "[old] abcdef", 80)
		if reverse {
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift})
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift})
		} else {
			m.composer.textarea.SetCursorColumn(10)
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModShift})
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModShift})
		}
		if got := m.composer.textarea.SelectedText(); got != "ef" {
			t.Fatalf("initial selection %q", got)
		}
		m.composer.replaceInInput("[old]", "placeholder")
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift})
		want := "e"
		if reverse {
			want = "def"
		}
		if got := m.composer.textarea.SelectedText(); got != want {
			t.Errorf("reverse=%v: extended selection %q, want %q", reverse, got, want)
		}
	}
}

func TestReplaceInInputOverlappingSelectionClearsOverlay(t *testing.T) {
	m := selectionFS(t, "before [old] after", 80)
	selectComposer(t, &m, cell{0, 3}, cell{0, 10})
	if !m.composer.replaceInInput("[old]", "[new]") {
		t.Fatal("replacement was not applied")
	}
	if m.composer.sel.shown || m.composer.textarea.HasSelection() {
		t.Fatal("selection remains after overlapping edit")
	}
	if got := m.composer.value(); got != "before [new] after" {
		t.Errorf("value = %q", got)
	}
}

func TestReplaceInInputMissingKeepsSelection(t *testing.T) {
	m := selectionFS(t, "before after", 80)
	selectComposer(t, &m, cell{0, 1}, cell{0, 4})
	if m.composer.replaceInInput("missing", "new") {
		t.Fatal("unexpected replacement")
	}
	if got := m.composer.textarea.SelectedText(); got != "efo" || !m.composer.sel.shown {
		t.Fatalf("selection changed: %q, overlay %v", got, m.composer.sel.shown)
	}
}

func TestPasteUploadFailurePreservesSelection(t *testing.T) {
	m := selectionFS(t, "hello ", 80)
	m.agent.(*stubAgent).saveTextErr = errors.New("upload failed")
	next, upload := m.Update(tea.PasteMsg{Content: strings.Repeat("x", 1000)})
	m = next.(FSModel)
	m.composer.insertText("world")
	start := strings.Index(m.composer.value(), "world")
	selectComposer(t, &m, cell{0, start + 5}, cell{0, start})
	for _, msg := range collectCmdMsgs(upload) {
		next, _ = m.Update(msg)
		m = next.(FSModel)
	}
	if got := m.composer.value(); got != "hello world" {
		t.Fatalf("value after failed upload = %q", got)
	}
	if got := m.composer.textarea.SelectedText(); got != "world" {
		t.Fatalf("selection after failed upload = %q", got)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'X', Text: "X"})
	if got := m.composer.value(); got != "hello X" {
		t.Errorf("typing = %q", got)
	}
}

func TestPasteUploadCompletionPreservesSelection(t *testing.T) {
	for _, after := range []bool{false, true} {
		for _, reverse := range []bool{false, true} {
			name := "before"
			if after {
				name = "after"
			}
			if reverse {
				name += " reverse"
			}
			t.Run(name, func(t *testing.T) {
				m := selectionFS(t, "hello ", 80)
				next, upload := m.Update(tea.PasteMsg{Content: strings.Repeat("x", 1000)})
				m = next.(FSModel)
				m.composer.insertText("world")
				value := m.composer.value()
				start, selected := 0, "hello"
				if after {
					start, selected = strings.Index(value, "world"), "world"
				}
				a, b := cell{0, start}, cell{0, start + len(selected)}
				if reverse {
					a, b = b, a
				}
				selectComposer(t, &m, a, b)
				for _, msg := range collectCmdMsgs(upload) {
					next, _ = m.Update(msg)
					m = next.(FSModel)
				}
				if got := m.composer.textarea.SelectedText(); got != selected {
					t.Fatalf("selection after upload = %q, want %q; value %q", got, selected, m.composer.value())
				}
				if strings.Contains(m.composer.value(), "[Uploading") {
					t.Fatalf("placeholder not replaced: %q", m.composer.value())
				}
				m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
				if strings.Contains(m.composer.value(), selected) {
					t.Errorf("backspace did not remove selection: %q", m.composer.value())
				}
			})
		}
	}
}

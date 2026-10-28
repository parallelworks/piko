package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func typeRow(r *typedRow, text string) {
	for _, c := range text {
		r.update(tea.KeyPressMsg{Code: c, Text: string(c)})
	}
}

func TestTypedRowShowsItsLabelUntilTyped(t *testing.T) {
	r := newTypedRow("3. ", "Write my own answer…")
	if got := ansi.Strip(r.view(false, 80)); got != "  3. Write my own answer…\n" {
		t.Errorf("unfocused empty row = %q", got)
	}
	if got := ansi.Strip(r.view(true, 80)); !strings.HasPrefix(got, pickerPointer+"3. ") || !strings.Contains(got, "Write my own answer…") {
		t.Errorf("focused empty row = %q, want the label as its placeholder", got)
	}
	typeRow(&r, "use JWT")
	if got := ansi.Strip(r.view(false, 80)); got != "  3. use JWT\n" {
		t.Errorf("unfocused typed row = %q, want its text", got)
	}
}

func TestTypedRowTakesMultipleLines(t *testing.T) {
	r := newTypedRow("", "label")
	r.setWidth(80)
	typeRow(&r, "first")
	r.update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	typeRow(&r, "second")
	r.update(tea.PasteMsg{Content: "\nthird\nfourth"})
	if got := r.value(); got != "first\nsecond\nthird\nfourth" {
		t.Fatalf("value = %q, want shift+enter and the paste's newlines kept", got)
	}
	if got := r.height(true); got != 4 {
		t.Errorf("focused height = %d, want one row per line", got)
	}
	if got := r.height(false); got != 1 {
		t.Errorf("unfocused height = %d, want one clipped line", got)
	}
	if got := ansi.Strip(r.view(false, 80)); got != "  first second third fourth\n" {
		t.Errorf("unfocused row = %q, want its lines joined on one", got)
	}
}

func TestTypedRowGrowsToItsCap(t *testing.T) {
	r := newTypedRow("", "label")
	r.setWidth(80)
	r.update(tea.PasteMsg{Content: strings.Repeat("line\n", 2*typedRowMaxHeight)})
	if got := r.height(true); got != typedRowMaxHeight {
		t.Errorf("height = %d, want the cap %d", got, typedRowMaxHeight)
	}
}

func TestTypedRowFitsItsWidth(t *testing.T) {
	for _, text := range []string{strings.Repeat("word ", 30), strings.Repeat("認証方式", 20)} {
		r := newTypedRow("4. ", "label")
		typeRow(&r, text)
		for _, focused := range []bool{false, true} {
			for line := range strings.SplitSeq(strings.TrimSuffix(r.view(focused, 40), "\n"), "\n") {
				if w := ansi.StringWidth(line); w > 40 {
					t.Errorf("focused=%v: a %d-column line in a 40-column row: %q", focused, w, ansi.Strip(line))
				}
			}
		}
	}
}

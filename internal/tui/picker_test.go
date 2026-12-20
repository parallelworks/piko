package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestOneLine(t *testing.T) {
	// A multi-line value collapses to one line so a picker row never wraps and
	// the click/hover mapping stays aligned.
	if got := oneLine("first\nsecond", 80); got != "first second" {
		t.Errorf("oneLine newline = %q, want %q", got, "first second")
	}
	if got := oneLine("a\r\nb\rc", 80); got != "a b c" {
		t.Errorf("oneLine crlf = %q, want %q", got, "a b c")
	}
	if w := ansi.StringWidth(oneLine(strings.Repeat("x", 100), 10)); w > 10 {
		t.Errorf("oneLine width = %d, want <= 10", w)
	}
}

// modelEntry builds a ModelEntry with the given id and provider for picker tests.
func modelEntry(id, provider string) parallelworks.ModelEntry {
	return parallelworks.ModelEntry{ID: id, Provider: &provider}
}

// modelRows groups models as the model picker's refilter does, through the real setRows and providerLabel.
func modelRows(models []parallelworks.ModelEntry) []pickerRow {
	var p picker
	p.setRows(len(models), func(i int) string { return providerLabel(models[i]) })
	return p.rows
}

func TestModelPickerRows(t *testing.T) {
	models := sortModelsByProvider([]parallelworks.ModelEntry{
		modelEntry("me:openai/gpt-5.2", "OpenAI"),
		modelEntry("me:openai/gpt-4.1", "OpenAI"),
		modelEntry("me:anthropic/claude-sonnet-5", "Anthropic"),
		modelEntry("me:openai/gpt-4o", "OpenAI"), // non-adjacent, regrouped with OpenAI
	})
	rows := modelRows(models)

	if models[2].ID != "me:openai/gpt-4o" || models[3].ID != "me:anthropic/claude-sonnet-5" {
		t.Fatalf("sortModelsByProvider order = %+v", models)
	}
	want := []pickerRow{
		{header: "OpenAI"},
		{itemIdx: 0},
		{itemIdx: 1},
		{itemIdx: 2},
		{header: "Anthropic"},
		{itemIdx: 3},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v, want %+v", rows, want)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}
	if got := countProviders(rows); got != 2 {
		t.Errorf("countProviders = %d, want 2", got)
	}
}

func TestModelPickerRowsProviderFallback(t *testing.T) {
	// No Provider → fall back to OwnedBy, then "Other".
	models := []parallelworks.ModelEntry{
		{ID: "me:x/a", OwnedBy: "acme"},
		{ID: "me:y/b"},
	}
	rows := modelRows(models)
	if rows[0].header != "acme" {
		t.Errorf("first header = %q, want acme", rows[0].header)
	}
	if rows[2].header != "Other" {
		t.Errorf("second header = %q, want Other", rows[2].header)
	}
}

func TestModelShortName(t *testing.T) {
	cases := map[string]string{
		"me:openai/gpt-5.2": "gpt-5.2",
		"org:OpenAI/gpt-4o": "gpt-4o",
		"plainid":           "plainid",
		"trailingslash/":    "trailingslash/",
	}
	for id, want := range cases {
		if got := modelShortName(parallelworks.ModelEntry{ID: id}); got != want {
			t.Errorf("modelShortName(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestModelRenderItemShowsToolCallingCapability(t *testing.T) {
	emulated := parallelworks.ModelEntry{ID: "me:test/emulated", ToolCallingMode: "emulated"}
	none := parallelworks.ModelEntry{ID: "me:test/none", ToolCallingMode: "none"}
	textOnly := parallelworks.ModelEntry{ID: "me:test/text-only", ToolCallingMode: "native", SupportsVision: new(false)}
	vision := parallelworks.ModelEntry{ID: "me:test/vision", ToolCallingMode: "native", SupportsVision: new(true)}
	assertContains := func(value, expected string) {
		t.Helper()
		if !strings.Contains(value, expected) {
			t.Fatalf("%q does not contain %q", value, expected)
		}
	}
	assertContains(renderModelItem(emulated, false, false, false), "emulated tools")
	assertContains(renderModelItem(none, false, false, false), "unavailable")
	assertContains(renderModelItem(textOnly, false, false, false), "text only")
	if strings.Contains(renderModelItem(vision, false, false, false), "text only") {
		t.Fatal("a vision model must not be tagged text only")
	}
	assertContains(renderModelItem(none, false, true, false), "no tools")
	typedIn := parallelworks.ModelEntry{ID: "me:test/Private-Model", ToolCallingMode: "native", Manual: new(true)}
	assertContains(renderModelItem(typedIn, false, false, false), "added by name")
	if strings.Contains(renderModelItem(vision, false, false, false), "added by name") {
		t.Fatal("a listed model must not be tagged added by name")
	}
}

// TestPickerFlatList checks a flat (headerless) list: one row per item, cursor
// clamps into range, and moveUp/moveDown stay in bounds.
func TestPickerFlatList(t *testing.T) {
	var p picker
	p.setRows(3, func(int) string { return "" })
	if len(p.rows) != 3 {
		t.Fatalf("flat rows = %d, want 3", len(p.rows))
	}
	for i, r := range p.rows {
		if r.header != "" || r.itemIdx != i {
			t.Errorf("row %d = %+v, want plain itemIdx %d", i, r, i)
		}
	}
	p.moveUp()
	if p.cursor != 0 {
		t.Errorf("moveUp past top = %d, want 0", p.cursor)
	}
	p.moveDown()
	p.moveDown()
	p.moveDown() // clamped at count-1
	if p.cursor != 2 {
		t.Errorf("moveDown past bottom = %d, want 2", p.cursor)
	}
	// Shrinking the list clamps an out-of-range cursor back to the top.
	p.setRows(1, func(int) string { return "" })
	if p.cursor != 0 {
		t.Errorf("cursor after shrink = %d, want 0", p.cursor)
	}
}

// TestPickerWindowing checks the visible window math, the counted hints, and the
// header pinned to the top when the window opens mid-group.
func TestPickerWindowing(t *testing.T) {
	var p picker
	// 10 items in one group.
	p.setRows(10, func(int) string { return "grp" })
	// rows: [header][0..9] = 11 rows.
	const maxVisible = 4
	p.cursor = 8
	p.followCursor(maxVisible)
	start, end, moreAbove := p.layout(maxVisible)
	if end-start != maxVisible {
		t.Errorf("window size = %d, want %d", end-start, maxVisible)
	}
	row := cursorDisplayRow(p.rows, p.cursor)
	if row < start || row >= end {
		t.Errorf("cursor row %d outside window [%d,%d)", row, start, end)
	}
	if moreAbove == 0 {
		t.Error("expected items scrolled off the top")
	}
	// A window opening mid-group pins the group header at the top.
	drawn := p.drawnRows(start, end)
	if drawn[0].header == "" {
		t.Errorf("mid-group window did not pin a header: %+v", drawn)
	}
}

// TestPickerRowAtY checks click mapping: an item row maps to its itemIdx, a
// header row and out-of-range rows do not.
func TestPickerRowAtY(t *testing.T) {
	var p picker
	p.setRows(6, func(i int) string {
		if i < 3 {
			return "A"
		}
		return "B"
	})
	// rows: [A][0][1][2][B][3][4][5]
	const firstRowY = 5
	const maxVisible = 20 // show everything, no moreAbove
	if _, ok := p.rowAtY(firstRowY, firstRowY, maxVisible); ok {
		t.Error("click on header row A should not select")
	}
	if idx, ok := p.rowAtY(firstRowY+1, firstRowY, maxVisible); !ok || idx != 0 {
		t.Errorf("rowAtY(first item) = (%d,%v), want (0,true)", idx, ok)
	}
	if idx, ok := p.rowAtY(firstRowY+5, firstRowY, maxVisible); !ok || idx != 3 {
		t.Errorf("rowAtY(item after 2nd header) = (%d,%v), want (3,true)", idx, ok)
	}
	if _, ok := p.rowAtY(firstRowY-1, firstRowY, maxVisible); ok {
		t.Error("click above the window should not select")
	}
	if _, ok := p.rowAtY(firstRowY+100, firstRowY, maxVisible); ok {
		t.Error("click below the window should not select")
	}
}

// TestPickerSetQueryResets checks the search text is stored and the cursor and
// scroll reset to the top so the best matches are in view.
func TestPickerSetQueryResets(t *testing.T) {
	p := newPickerWithSearch(0)
	p.setRows(10, func(int) string { return "" })
	p.cursor = 7
	p.scroll = 5
	p.setQuery("gpt")
	if p.query() != "gpt" {
		t.Errorf("query = %q, want gpt", p.query())
	}
	if p.cursor != 0 || p.scroll != 0 {
		t.Errorf("setQuery did not reset: cursor=%d scroll=%d", p.cursor, p.scroll)
	}
}

// TestPickerRowHeightWindowing checks that with taller rows the window holds
// fewer items — the budget is screen lines, not item count.
func TestPickerRowHeightWindowing(t *testing.T) {
	var p picker
	p.setRows(10, func(int) string { return "" })
	p.rowHeight = func(int) int { return 2 }
	const maxVisible = 6 // 6 lines / 2 = 3 rows
	start, end, _ := p.layout(maxVisible)
	if end-start != 3 {
		t.Errorf("2-line rows in %d lines = %d rows, want 3", maxVisible, end-start)
	}
}

// TestPickerRowHeightRowAtY checks a click on either line of a two-line row maps
// to that row's item, and the row below starts two lines down.
func TestPickerRowHeightRowAtY(t *testing.T) {
	var p picker
	p.setRows(5, func(int) string { return "" })
	p.rowHeight = func(int) int { return 2 }
	const firstRowY = 4
	const maxVisible = 20
	for _, tc := range []struct {
		y, want int
	}{
		{firstRowY, 0},     // item 0, line 1
		{firstRowY + 1, 0}, // item 0, line 2
		{firstRowY + 2, 1}, // item 1, line 1
		{firstRowY + 5, 2}, // item 2, line 2
	} {
		if idx, ok := p.rowAtY(tc.y, firstRowY, maxVisible); !ok || idx != tc.want {
			t.Errorf("rowAtY(y=%d) = (%d,%v), want (%d,true)", tc.y, idx, ok, tc.want)
		}
	}
}

// TestPickerRowHeightWriteRows checks a two-line renderItem paints two screen
// lines per item, keeping the row's shape.
func TestPickerRowHeightWriteRows(t *testing.T) {
	var p picker
	p.setRows(3, func(int) string { return "" })
	p.rowHeight = func(int) int { return 2 }
	var b strings.Builder
	p.writeRows(&b, 20, 80, func(itemIdx int, _ bool) string {
		return fmt.Sprintf("title %d\n  meta %d", itemIdx, itemIdx)
	}, nil)
	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	if len(lines) != 6 {
		t.Fatalf("tall rows produced %d lines, want 6:\n%s", len(lines), b.String())
	}
	if !strings.Contains(lines[0], "title 0") || !strings.Contains(lines[1], "meta 0") {
		t.Errorf("item 0 lines = %q, %q", lines[0], lines[1])
	}
}

// TestPickerRowHeightFollowCursor checks a tall cursor row is kept fully within
// the window.
func TestPickerRowHeightFollowCursor(t *testing.T) {
	var p picker
	p.setRows(10, func(int) string { return "" })
	p.rowHeight = func(int) int { return 2 }
	const maxVisible = 6
	p.cursor = 8
	p.followCursor(maxVisible)
	start, end, _ := p.layout(maxVisible)
	row := cursorDisplayRow(p.rows, p.cursor)
	if row < start || row >= end {
		t.Errorf("tall cursor row %d outside window [%d,%d)", row, start, end)
	}
}

// TestPickerClampCursorToWindow checks the cursor snaps to a visible item after
// the window scrolls away from it.
func TestPickerClampCursorToWindow(t *testing.T) {
	var p picker
	p.setRows(20, func(int) string { return "" })
	const maxVisible = 5
	p.cursor = 0
	p.scroll = 10 // window scrolled well below the cursor
	p.clampCursorToWindow(maxVisible)
	start, end, _ := p.layout(maxVisible)
	row := cursorDisplayRow(p.rows, p.cursor)
	if row < start || row >= end {
		t.Errorf("cursor row %d not clamped into window [%d,%d)", row, start, end)
	}
}

// TestPickerPage checks pgup/pgdn move the cursor by a screenful, clamp at both
// ends, tolerate an empty list, and ignore a non-page key.
func TestPickerPage(t *testing.T) {
	var p picker
	p.setRows(20, func(int) string { return "" })
	const maxVisible = 5

	p.cursor = 0
	if !p.page("pgdown", maxVisible) {
		t.Fatal("page(pgdown) = false, want true")
	}
	if p.cursor != 5 {
		t.Errorf("cursor after pgdown = %d, want 5", p.cursor)
	}

	p.cursor = 18
	p.page("pgdown", maxVisible) // clamped at count-1
	if p.cursor != 19 {
		t.Errorf("cursor after pgdown past bottom = %d, want 19", p.cursor)
	}

	p.cursor = 3
	p.page("pgup", maxVisible) // clamped at 0
	if p.cursor != 0 {
		t.Errorf("cursor after pgup past top = %d, want 0", p.cursor)
	}

	if p.page("home", maxVisible) {
		t.Error("page(home) = true, want false for a non-page key")
	}

	// An empty list must not panic or produce a negative cursor.
	var empty picker
	empty.setRows(0, func(int) string { return "" })
	empty.page("pgdown", maxVisible)
	if empty.cursor != 0 {
		t.Errorf("empty page cursor = %d, want 0", empty.cursor)
	}
}

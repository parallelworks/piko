package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// fsTypeText types s into the composer; unlike fsType it sets Text, which is
// what the textarea inserts on.
func fsTypeText(t *testing.T, m FSModel, s string) FSModel {
	t.Helper()
	for _, r := range s {
		m = fsKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return m
}

func TestColonQuery(t *testing.T) {
	cases := []struct {
		in     string
		want   string
		wantOk bool
	}{
		{":ey", "ey", true},
		{"look :ey", "ey", true},
		{"multi\nline :ta", "ta", true},
		{":e", "", false},          // too short to open on its own
		{":", "", false},           // a bare colon in prose
		{"", "", false},            // nothing typed
		{"note: done", "", false},  // a colon that ends a word
		{"http://x", "", false},    // a colon mid-word
		{":eyes: more", "", false}, // already completed, the picker stays shut
		{":eyes:", "", false},
	}
	for _, c := range cases {
		got, ok := colonQuery(c.in)
		if got != c.want || ok != c.wantOk {
			t.Errorf("colonQuery(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.wantOk)
		}
	}
}

func TestSearchEmojiRanksPrefixesAndShortNamesFirst(t *testing.T) {
	got := searchEmoji("ey")
	if len(got) < 4 {
		t.Fatalf("searchEmoji(\"ey\") returned %d matches, want several", len(got))
	}
	want := []string{"eye", "eyes", "eyeglasses"}
	for i, name := range want {
		if got[i].name != name {
			t.Errorf("match %d = %q, want %q", i, got[i].name, name)
		}
	}
	if got[0].glyph != "👁️" {
		t.Errorf("eye glyph = %q, want 👁️", got[0].glyph)
	}

	firstContains := -1
	for i, e := range got {
		if !strings.HasPrefix(e.name, "ey") {
			firstContains = i
			break
		}
	}
	if firstContains < 0 {
		t.Fatal("no substring-only match found; expected e.g. \"key\"")
	}
	for _, e := range got[firstContains:] {
		if strings.HasPrefix(e.name, "ey") {
			t.Errorf("prefix match %q sorted after substring matches", e.name)
		}
	}
}

func TestSearchEmojiNoMatches(t *testing.T) {
	if got := searchEmoji("notanemoji"); len(got) != 0 {
		t.Errorf("searchEmoji returned %d matches, want 0", len(got))
	}
}

// Typing a :shortcode opens the picker and tab replaces the token with the glyph.
func TestFSEmojiPickerCompletesShortcode(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)

	m = fsTypeText(t, m, "look :ey")
	if !m.emojiPickerActive() {
		t.Fatal("typing :ey should open the emoji picker")
	}
	view := ansi.Strip(renderEmojiList(m.composer.emojiMatches, &m.composer.emojiPicker, m.width))
	if !strings.Contains(view, ":eye:") || !strings.Contains(view, "👁️") {
		t.Errorf("emoji picker does not render the shortcode and its glyph:\n%s", view)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if got, want := m.composer.textarea.Value(), "look 👀 "; got != want {
		t.Errorf("textarea = %q, want %q", got, want)
	}
	if m.emojiPickerActive() {
		t.Error("picker stayed open after inserting the glyph")
	}
}

func TestFSEmojiClosingColonCompletesExactShortcode(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string
	}{
		{":eyes:", "👀"},
		{"look :eyes:", "look 👀"},
		{"look\n:eyes:", "look\n👀"},
		{":EYES:", "👀"},
		{":x:", "❌"},
		{":+1:", "👍"},
		{":woman_technologist:", "👩‍💻"},
		{":eyes:, please", "👀, please"},
		{":eyes: :heart:", "👀 ❤️"},
		{":ey:", ":ey:"},
		{":notanemoji:", ":notanemoji:"},
		{"note:", "note:"},
		{"https://example.com/:eyes:", "https://example.com/:eyes:"},
		{"!echo :eyes:", "!echo :eyes:"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
			m = sizedFS(t, m, 80, 20)
			m = fsTypeText(t, m, tc.input)
			if got := m.composer.value(); got != tc.want {
				t.Errorf("input = %q, want %q", got, tc.want)
			}
			if m.emojiPickerActive() {
				t.Error("picker stayed open after the closing colon")
			}
			requirePhase(t, m, phaseIdle)
		})
	}
}

func TestFSEmojiClosingColonIgnoresPickerSelection(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)
	m = fsTypeText(t, m, ":eyes")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if m.composer.emojiMatches[m.composer.emojiPicker.cursor].name == "eyes" {
		t.Fatal("test needs a different shortcode selected")
	}
	m = fsTypeText(t, m, ":")
	if got := m.composer.textarea.Value(); got != "👀" {
		t.Errorf("input = %q, want 👀", got)
	}
}

func TestFSEmojiClosingColonPreservesTextAroundCaret(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)
	m = paste(t, m, ":eyes:\n你好 :eyes later\nnext line")
	m.composer.textarea.MoveToBegin()
	m.composer.textarea.CursorDown()
	m.composer.textarea.SetCursorColumn(len([]rune("你好 :eyes")))
	m = fsTypeText(t, m, ":!")
	if got, want := m.composer.textarea.Value(), ":eyes:\n你好 👀! later\nnext line"; got != want {
		t.Errorf("input = %q, want %q", got, want)
	}
}

func TestFSEmojiClosingColonEditsRecalledHistory(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)
	m.composer.inputHistory = []InputEntry{{Text: ":eyes"}}
	m.composer.historyIdx = len(m.composer.inputHistory)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	m = fsTypeText(t, m, ":")
	if got := m.composer.textarea.Value(); got != "👀" {
		t.Errorf("input = %q, want 👀", got)
	}
	if got := m.composer.inputHistory[0].Text; got != ":eyes" {
		t.Errorf("history = %q, want :eyes", got)
	}
}

func TestFSEmojiPastedShortcodeStaysLiteral(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)
	m = paste(t, m, ":eyes:")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	if got := m.composer.textarea.Value(); got != ":eyes:" {
		t.Errorf("input = %q, want :eyes:", got)
	}
}

// The picker only opens once enough of a shortcode is typed, so an ordinary
// colon in prose leaves the composer alone.
func TestFSEmojiPickerStaysShutForProse(t *testing.T) {
	m := NewFullscreenModel(Config{Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)

	m = fsTypeText(t, m, "note: ")
	if m.emojiPickerActive() {
		t.Error("a colon ending a word opened the emoji picker")
	}
	m = fsTypeText(t, m, ":e")
	if m.emojiPickerActive() {
		t.Error("a one-character query opened the emoji picker")
	}
	m = fsTypeText(t, m, "y")
	if !m.emojiPickerActive() {
		t.Error("picker did not open once the query was long enough")
	}
}

// Enter completes the highlighted shortcode instead of submitting the message.
func TestFSEmojiPickerEnterCompletesInsteadOfSubmitting(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Agent: agent})
	m = sizedFS(t, m, 80, 20)

	m = fsTypeText(t, m, ":eyes")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got, want := m.composer.textarea.Value(), "👀 "; got != want {
		t.Errorf("textarea = %q, want %q", got, want)
	}
	requirePhase(t, m, phaseIdle)
}

// The picker freezes the transcript like the other footer pickers, so the list
// grows over the bottom rows instead of scrolling the chat.
func TestFSEmojiPickerFreezesTranscript(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 20)
	for i := range 40 {
		m.addNotice("line", dimStyle)
		_ = i
	}
	m.transcript.follow = true
	m.rebuild()
	m.relayout()
	before := m.transcript.vp.YOffset()
	if before == 0 {
		t.Fatalf("test needs a scrolled transcript; YOffset is 0")
	}

	m.composer.textarea.SetValue(":ey")
	m.refreshCompletions()
	if !m.emojiPickerActive() {
		t.Fatal("typing :ey should open the emoji picker")
	}
	m.relayout()
	if got := m.transcript.vp.YOffset(); got != before {
		t.Errorf("opening the emoji picker scrolled the transcript: YOffset %d → %d", before, got)
	}
}

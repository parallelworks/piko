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
	view := ansi.Strip(renderEmojiList(m.emojiMatches, &m.emojiPicker, m.width))
	if !strings.Contains(view, ":eye:") || !strings.Contains(view, "👁️") {
		t.Errorf("emoji picker does not render the shortcode and its glyph:\n%s", view)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if got, want := m.textarea.Value(), "look 👀 "; got != want {
		t.Errorf("textarea = %q, want %q", got, want)
	}
	if m.emojiPickerActive() {
		t.Error("picker stayed open after inserting the glyph")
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
	if got, want := m.textarea.Value(), "👀 "; got != want {
		t.Errorf("textarea = %q, want %q", got, want)
	}
	if m.state != stateReady {
		t.Errorf("state = %v, want stateReady (enter must not submit while the picker is open)", m.state)
	}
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
	m.follow = true
	m.rebuild()
	m.relayout()
	before := m.vp.YOffset()
	if before == 0 {
		t.Fatalf("test needs a scrolled transcript; YOffset is 0")
	}

	m.textarea.SetValue(":ey")
	m.refreshCompletions()
	if !m.emojiPickerActive() {
		t.Fatal("typing :ey should open the emoji picker")
	}
	m.relayout()
	if got := m.vp.YOffset(); got != before {
		t.Errorf("opening the emoji picker scrolled the transcript: YOffset %d → %d", before, got)
	}
}

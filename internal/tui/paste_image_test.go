package tui

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/clipimage"

	tea "charm.land/bubbletea/v2"
)

func TestClipboardNoticeSSH(t *testing.T) {
	t.Setenv("SSH_TTY", "")
	t.Setenv("SSH_CONNECTION", "203.0.113.1 51000 198.51.100.2 22")
	got := clipboardNotice(clipboardImageMsg{err: clipimage.ErrNoClipboardImage})
	if !strings.Contains(got, "SSH") || !strings.Contains(got, "@path") {
		t.Errorf("over-SSH notice = %q, want SSH + @path guidance", got)
	}
}

func TestClipboardNoticeLocal(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "")
	got := clipboardNotice(clipboardImageMsg{err: clipimage.ErrNoClipboardImage})
	if strings.Contains(got, "SSH") {
		t.Errorf("local notice must not mention SSH: %q", got)
	}
}

func TestClipboardNoticeWebTerminal(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("PWTTY", "1")
	got := clipboardNotice(clipboardImageMsg{err: errors.New("clipboard access requires xclip or wl-clipboard")})
	if !strings.Contains(got, "browser paste") || !strings.Contains(got, "@path") {
		t.Errorf("web terminal notice = %q, want browser paste + @path guidance", got)
	}
}

func newTestComposer() *composer {
	return &composer{textarea: newInputTextarea()}
}

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestAttachImageInsertsNumberedPlaceholder(t *testing.T) {
	c, stub := newTestComposer(), &stubAgent{}
	data := tinyPNG(t)

	if err := c.attachImage(stub, data, "image/png"); err != nil {
		t.Fatalf("attachImage: %v", err)
	}
	if err := c.attachImage(stub, data, "image/png"); err != nil {
		t.Fatalf("attachImage: %v", err)
	}

	if got := c.textarea.Value(); got != "[Image #1] [Image #2] " {
		t.Errorf("textarea = %q", got)
	}
	if len(c.images) != 2 {
		t.Errorf("expected 2 pending images, got %d", len(c.images))
	}
	if len(stub.savedImages) != 2 || stub.savedImages[0].Mime != "image/png" {
		t.Errorf("images not saved through the agent: %+v", stub.savedImages)
	}
}

func TestImagePasteMarkerAttachesFile(t *testing.T) {
	path := t.TempDir() + "/shot.png"
	if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	m := FSModel{composer: *newTestComposer(), agent: &stubAgent{}, sessions: []*agentSession{{}}}

	u, _ := m.update(tea.PasteMsg{Content: imagePasteMarkerPrefix + path})
	got := u.(FSModel)

	if got.composer.textarea.Value() != "[Image #1] " {
		t.Fatalf("textarea = %q, want image placeholder", got.composer.textarea.Value())
	}
	stub := got.agent.(*stubAgent)
	if len(stub.savedImages) != 1 || stub.savedImages[0].Mime != "image/png" {
		t.Fatalf("image not attached through agent: %+v", stub.savedImages)
	}
}

func TestTakeImagesAppearanceOrderAndDedupe(t *testing.T) {
	c := newTestComposer()
	c.images = map[string]ImageAttachment{
		"[Image #1]": {Placeholder: "[Image #1]", Path: "/p/1.png", Mime: "image/png", Data: []byte{1}},
		"[Image #2]": {Placeholder: "[Image #2]", Path: "/p/2.png", Mime: "image/png", Data: []byte{2}},
	}

	atts := c.takeImages("compare [Image #2] with [Image #1] and [Image #2] again")

	if len(atts) != 2 {
		t.Fatalf("expected 2 attachments, got %d", len(atts))
	}
	if atts[0].Placeholder != "[Image #2]" || atts[1].Placeholder != "[Image #1]" {
		t.Errorf("wrong order: %q, %q", atts[0].Placeholder, atts[1].Placeholder)
	}
	if len(c.images) != 0 {
		t.Errorf("consumed images should leave the map, got %d entries", len(c.images))
	}
}

func TestTakeImagesDeletedPlaceholderDropsImage(t *testing.T) {
	c := newTestComposer()
	c.images = map[string]ImageAttachment{
		"[Image #1]": {Placeholder: "[Image #1]", Path: "/p/1.png", Data: []byte{1}},
		"[Image #2]": {Placeholder: "[Image #2]", Path: "/p/2.png", Data: []byte{2}},
	}

	atts := c.takeImages("only [Image #2] survives")

	if len(atts) != 1 || atts[0].Placeholder != "[Image #2]" {
		t.Fatalf("expected only [Image #2], got %+v", atts)
	}
	if _, ok := c.images["[Image #1]"]; !ok {
		t.Error("unsent image should stay pending")
	}
}

func TestTakeImagesNoPlaceholders(t *testing.T) {
	c := newTestComposer()
	if atts := c.takeImages("no images here"); atts != nil {
		t.Errorf("expected nil, got %+v", atts)
	}
}

func TestLinkifyImagePlaceholders(t *testing.T) {
	atts := []ImageAttachment{{Placeholder: "[Image #1]", Path: "/cache/pw/code-images/s1/image-1.png"}}

	got := linkifyImagePlaceholders("see [Image #1] here", atts)

	matches := osc8Re.FindStringSubmatch(got)
	if matches == nil {
		t.Fatalf("output %q does not contain a parseable OSC 8 link", got)
	}
	if matches[1] != "file:///cache/pw/code-images/s1/image-1.png" {
		t.Errorf("link target = %q", matches[1])
	}
	if matches[2] != "[Image #1]" {
		t.Errorf("link text = %q", matches[2])
	}
	if !strings.HasPrefix(got, "see ") || !strings.HasSuffix(got, " here") {
		t.Errorf("surrounding text mangled: %q", got)
	}
}

func TestSeedImageCounter(t *testing.T) {
	c := newTestComposer()
	c.seedImageCounter([]HistoryItem{
		{Kind: "user", Text: "look at [Image #3]"},
		{Kind: "assistant", Text: "I see [Image #3] and mention [Image #7]"},
		{Kind: "user", Text: "no images"},
	})
	if c.imageSeq != 7 {
		t.Fatalf("imageSeq = %d, want 7", c.imageSeq)
	}

	if err := c.attachImage(&stubAgent{}, tinyPNG(t), "image/png"); err != nil {
		t.Fatalf("attachImage: %v", err)
	}
	if got := c.textarea.Value(); got != "[Image #8] " {
		t.Errorf("next paste should be #8, got %q", got)
	}
}

func TestPruneImagesKeepsDraftAndQueuedReferences(t *testing.T) {
	c := newTestComposer()
	c.images = map[string]ImageAttachment{
		"[Image #1]": {Placeholder: "[Image #1]"},
		"[Image #2]": {Placeholder: "[Image #2]"},
		"[Image #3]": {Placeholder: "[Image #3]"},
	}

	c.pruneImages("queued still wants [Image #1]", "draft mentions [Image #2]")

	if _, ok := c.images["[Image #1]"]; !ok {
		t.Error("queued reference should be kept")
	}
	if _, ok := c.images["[Image #2]"]; !ok {
		t.Error("draft reference should be kept")
	}
	if _, ok := c.images["[Image #3]"]; ok {
		t.Error("unreferenced image should be pruned")
	}
}

func TestRestoreImagesMakesThemConsumableAgain(t *testing.T) {
	c := newTestComposer()
	c.images = map[string]ImageAttachment{"[Image #1]": {Placeholder: "[Image #1]", Data: []byte{1}}}

	atts := c.takeImages("send [Image #1]")
	if len(atts) != 1 || len(c.images) != 0 {
		t.Fatalf("takeImages should consume the entry, got %d atts, %d left", len(atts), len(c.images))
	}

	c.restoreImages(atts)
	again := c.takeImages("send [Image #1]")
	if len(again) != 1 || again[0].Placeholder != "[Image #1]" {
		t.Fatalf("restored image should be consumable again, got %+v", again)
	}
}

func TestResetImagesDropsPendingAndCounter(t *testing.T) {
	c := newTestComposer()
	if err := c.attachImage(&stubAgent{}, tinyPNG(t), "image/png"); err != nil {
		t.Fatalf("attachImage: %v", err)
	}
	c.resetImages()
	if len(c.images) != 0 || c.imageSeq != 0 {
		t.Fatalf("resetImages should clear state, got %d entries, seq %d", len(c.images), c.imageSeq)
	}
}

func TestAttachImageExitsHistoryBrowsing(t *testing.T) {
	c := newTestComposer()
	c.inputHistory = []InputEntry{{Text: "old prompt"}}
	c.historyIdx = 0 // browsing the recalled entry

	if err := c.attachImage(&stubAgent{}, tinyPNG(t), "image/png"); err != nil {
		t.Fatalf("attachImage: %v", err)
	}
	if c.browsingHistory() {
		t.Error("pasting into a recalled entry should convert it to the live draft")
	}
}

func TestTypedImagePathBecomesPlaceholder(t *testing.T) {
	dir := t.TempDir()
	spaced := dir + "/my shot.png"
	if err := os.WriteFile(spaced, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	plain := dir + "/shot.png"
	if err := os.WriteFile(plain, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	m := FSModel{composer: *newTestComposer(), agent: &stubAgent{}, sessions: []*agentSession{{}}}
	m.composer.textarea.SetValue("'" + spaced)
	u, _ := m.update(tea.KeyPressMsg{Code: '\'', Text: "'"})
	got := u.(FSModel)
	if got.composer.textarea.Value() != "[Image #1]" {
		t.Fatalf("closing quote: textarea = %q, want placeholder", got.composer.textarea.Value())
	}

	got.composer.textarea.SetValue("[Image #1] describe " + plain[:len(plain)-1])
	u, _ = got.update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	got = u.(FSModel)
	if got.composer.textarea.Value() != "[Image #1] describe [Image #2]" {
		t.Fatalf("bare path: textarea = %q, want second placeholder", got.composer.textarea.Value())
	}
	if len(got.agent.(*stubAgent).savedImages) != 2 {
		t.Fatalf("images not attached through agent: %+v", got.agent.(*stubAgent).savedImages)
	}
	for _, path := range []string{spaced, plain} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("the user's file was removed: %v", err)
		}
	}
}

func TestPastedImagePathBecomesPlaceholder(t *testing.T) {
	path := t.TempDir() + "/shot.png"
	if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	m := FSModel{composer: *newTestComposer(), agent: &stubAgent{}, sessions: []*agentSession{{cancelTurn: func() {}}}}
	u, _ := m.update(tea.PasteMsg{Content: "'" + path + "' "})
	got := u.(FSModel)
	if got.composer.textarea.Value() != "[Image #1] " {
		t.Fatalf("textarea = %q, want placeholder", got.composer.textarea.Value())
	}
}

func TestPastedNonImagePathStaysText(t *testing.T) {
	path := t.TempDir() + "/notes.png.txt"
	if err := os.WriteFile(path, []byte("hi"), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	m := FSModel{composer: *newTestComposer(), agent: &stubAgent{}, sessions: []*agentSession{{}}}
	u, _ := m.update(tea.PasteMsg{Content: "'" + path + "' "})
	got := u.(FSModel)
	if !strings.Contains(got.composer.textarea.Value(), path) {
		t.Fatalf("textarea = %q, want the pasted path as text", got.composer.textarea.Value())
	}
	if len(got.agent.(*stubAgent).savedImages) != 0 {
		t.Fatal("a non-image path must not be attached")
	}
}

func TestDeniedImagePathStaysText(t *testing.T) {
	path := t.TempDir() + "/shot.png"
	if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	stub := &stubAgent{deniedReads: []string{path}}
	m := FSModel{composer: *newTestComposer(), agent: stub, sessions: []*agentSession{{}}}
	u, _ := m.update(tea.PasteMsg{Content: "'" + path + "' " + path + " "})
	got := u.(FSModel)
	for _, key := range "look" {
		u, _ = got.update(tea.KeyPressMsg{Code: key, Text: string(key)})
		got = u.(FSModel)
	}
	if text := got.composer.textarea.Value(); text != "'"+path+"' "+path+" look" {
		t.Fatalf("textarea = %q, want the path as text", text)
	}
	if len(stub.savedImages) != 0 {
		t.Fatal("an image a deny rule covers was attached")
	}
	if len(stub.denyChecks) != 1 {
		t.Errorf("the rules were read %d times for one path", len(stub.denyChecks))
	}
	var notices []string
	for _, item := range got.sessions[0].items {
		if notice, ok := item.(*noticeItem); ok {
			notices = append(notices, notice.text)
		}
	}
	if want := []string{"piko didn't attach " + path + ": a deny rule covers it."}; !slices.Equal(notices, want) {
		t.Errorf("notices = %q, want %q", notices, want)
	}
}

// The path still reaches the session, which reads the rules itself.
func TestImagePathStaysTextWhenItsRulesCannotBeRead(t *testing.T) {
	path := t.TempDir() + "/shot.png"
	if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	stub := &stubAgent{denyCheckErr: errors.New("daemon unreachable")}
	m := FSModel{composer: *newTestComposer(), agent: stub, sessions: []*agentSession{{}}}
	u, _ := m.update(tea.PasteMsg{Content: path + " "})
	got := u.(FSModel)
	for _, key := range "look" {
		u, _ = got.update(tea.KeyPressMsg{Code: key, Text: string(key)})
		got = u.(FSModel)
	}
	if text := got.composer.textarea.Value(); text != path+" look" || len(stub.savedImages) != 0 {
		t.Fatalf("textarea = %q with %d images attached, want the path as text", text, len(stub.savedImages))
	}
	if len(stub.denyChecks) != 1 {
		t.Errorf("the rules were read %d times for one path", len(stub.denyChecks))
	}
}

func TestImagePasteMarkerForADeniedFileAttachesNothing(t *testing.T) {
	path := t.TempDir() + "/shot.png"
	if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	stub := &stubAgent{deniedReads: []string{path}}
	m := FSModel{composer: *newTestComposer(), agent: stub, sessions: []*agentSession{{}}}
	u, _ := m.update(tea.PasteMsg{Content: imagePasteMarkerPrefix + path})
	got := u.(FSModel)
	if len(stub.savedImages) != 0 || got.composer.textarea.Value() != "" {
		t.Fatalf("an image a deny rule covers was attached: %q", got.composer.textarea.Value())
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the file was removed: %v", err)
	}
}

// Each check asks the daemon, so an image the draft can't take is tried once and not again on every key.
func TestImagePathThatCannotAttachIsTriedOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		data    []byte
		saveErr error
		remote  bool
	}{
		"not an image":                     {data: []byte("plain text")},
		"not an image, on another machine": {data: []byte("plain text"), remote: true},
		"upload failed":                    {data: tinyPNG(t), saveErr: errors.New("daemon unreachable")},
	} {
		t.Run(name, func(t *testing.T) {
			path := t.TempDir() + "/shot.png"
			if err := os.WriteFile(path, tc.data, 0600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			stub := &stubAgent{saveImageErr: tc.saveErr, remote: tc.remote}
			m := FSModel{composer: *newTestComposer(), agent: stub, sessions: []*agentSession{{}}}
			u, _ := m.update(tea.PasteMsg{Content: path + " "})
			got := u.(FSModel)
			for _, key := range "what is this?" {
				u, _ = got.update(tea.KeyPressMsg{Code: key, Text: string(key)})
				got = u.(FSModel)
			}
			if text := got.composer.textarea.Value(); text != path+" what is this?" {
				t.Fatalf("textarea = %q, want the path as text", text)
			}
			if len(stub.denyChecks) != 1 {
				t.Errorf("the rules were read %d times for one path", len(stub.denyChecks))
			}
			if notices := noticesOf(got); len(notices) != 0 {
				t.Errorf("notices = %q, want none", notices)
			}
		})
	}
}

func noticesOf(m FSModel) []string {
	var notices []string
	for _, item := range m.sessions[0].items {
		if notice, ok := item.(*noticeItem); ok {
			notices = append(notices, notice.text)
		}
	}
	return notices
}

// A session on another machine can't read the path itself, so the image is sent once the connection is back.
func TestFailedUploadToAnotherMachineIsTriedAgain(t *testing.T) {
	path := t.TempDir() + "/shot.png"
	if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	stub := &stubAgent{remote: true, saveImageErr: &url.Error{Op: "Post", URL: "http://daemon/v1/sessions/s1/images", Err: errors.New("connection refused")}}
	m := FSModel{composer: *newTestComposer(), agent: stub, sessions: []*agentSession{{}}}
	u, _ := m.update(tea.PasteMsg{Content: path + " "})
	got := u.(FSModel)
	for _, key := range "look" {
		u, _ = got.update(tea.KeyPressMsg{Code: key, Text: string(key)})
		got = u.(FSModel)
	}
	if text := got.composer.textarea.Value(); text != path+" look" {
		t.Fatalf("textarea = %q, want the path as text", text)
	}
	if notices, want := noticesOf(got), []string{"Could not attach image: connection refused"}; !slices.Equal(notices, want) {
		t.Errorf("notices = %q, want %q", notices, want)
	}
	stub.saveImageErr = nil
	u, _ = got.update(tea.KeyPressMsg{Code: '!', Text: "!"})
	got = u.(FSModel)
	if text := got.composer.textarea.Value(); text != "[Image #1] look!" || len(stub.savedImages) != 1 {
		t.Fatalf("textarea = %q with %d images attached, want the image", text, len(stub.savedImages))
	}
}

// Each request may take its whole time limit, so a drop of many images asks no more once one fails.
func TestDropAsksOnceForRulesThatCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for _, name := range []string{"a.png", "b.png", "c.png"} {
		paths = append(paths, dir+"/"+name)
		if err := os.WriteFile(dir+"/"+name, tinyPNG(t), 0600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	stub := &stubAgent{denyCheckErr: errors.New("daemon unreachable")}
	m := FSModel{composer: *newTestComposer(), agent: stub, sessions: []*agentSession{{}}}
	dropped := strings.Join(paths, " ") + " "
	u, _ := m.update(tea.PasteMsg{Content: dropped})
	got := u.(FSModel)
	for _, key := range "look" {
		u, _ = got.update(tea.KeyPressMsg{Code: key, Text: string(key)})
		got = u.(FSModel)
	}
	if text := got.composer.textarea.Value(); text != dropped+"look" || len(stub.savedImages) != 0 {
		t.Fatalf("textarea = %q with %d images attached, want the paths as text", text, len(stub.savedImages))
	}
	if len(stub.denyChecks) != 1 {
		t.Errorf("the rules were read %d times", len(stub.denyChecks))
	}
}

func TestImagePasteMarkerSaysWhenTheRulesCannotBeRead(t *testing.T) {
	path := t.TempDir() + "/shot.png"
	if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	stub := &stubAgent{denyCheckErr: &url.Error{Op: "Get", URL: "http://daemon/v1/sessions/s1/permission-rules", Err: context.DeadlineExceeded}}
	m := FSModel{composer: *newTestComposer(), agent: stub, sessions: []*agentSession{{}}}
	u, _ := m.update(tea.PasteMsg{Content: imagePasteMarkerPrefix + path})
	if notices, want := noticesOf(u.(FSModel)), []string{"Could not attach image: the session's rules couldn't be read"}; !slices.Equal(notices, want) {
		t.Errorf("notices = %q, want %q", notices, want)
	}
}

// A path kept as text is tried again in the next draft, whose session or rules may differ.
func TestImagePathKeptAsTextIsTriedAgainInTheNextDraft(t *testing.T) {
	path := t.TempDir() + "/shot.png"
	if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	for name, next := range map[string]func(*composer){
		"cleared":         func(c *composer) { c.clearDraft() },
		"another draft":   func(c *composer) { c.setValue("") },
		"another session": func(c *composer) { c.resetImages(); c.textarea.Reset() },
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{deniedReads: []string{path}}
			m := FSModel{composer: *newTestComposer(), agent: stub, sessions: []*agentSession{{}}}
			u, _ := m.update(tea.PasteMsg{Content: path})
			got := u.(FSModel)
			next(&got.composer)
			stub.deniedReads = nil
			u, _ = got.update(tea.PasteMsg{Content: path})
			got = u.(FSModel)
			if text := got.composer.textarea.Value(); text != "[Image #1]" || len(stub.savedImages) != 1 {
				t.Fatalf("textarea = %q with %d images attached", text, len(stub.savedImages))
			}
		})
	}
}

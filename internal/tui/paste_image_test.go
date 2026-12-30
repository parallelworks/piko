package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	refused := errors.New("the piko daemon running this session did not answer; try again")
	lost := &url.Error{Op: "Post", URL: "http://daemon/v1/sessions/s1/images", Err: errors.New("connection refused")}
	damaged := tinyPNG(t)[:20]
	for name, tc := range map[string]struct {
		data    []byte
		saveErr error
		remote  bool
		// notice is what a session on another machine, which can't read the path itself, has the person told.
		notice string
	}{
		"not an image":                      {data: []byte("plain text")},
		"not an image, for another machine": {data: []byte("plain text"), remote: true, notice: "file is text/plain; charset=utf-8, not an image"},
		"damaged":                           {data: damaged},
		"damaged, for another machine":      {data: damaged, remote: true, notice: "the image can't be read: unexpected EOF"},
		"refused":                           {data: tinyPNG(t), saveErr: refused},
		"refused by another machine":        {data: tinyPNG(t), saveErr: refused, remote: true, notice: refused.Error()},
		"connection failed":                 {data: tinyPNG(t), saveErr: lost},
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
			var want []string
			if tc.notice != "" {
				want = []string{"Could not attach shot.png: " + tc.notice}
			}
			if notices := noticesOf(got); !slices.Equal(notices, want) {
				t.Errorf("notices = %q, want %q", notices, want)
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

func lostUpload(reason string) error {
	return &url.Error{Op: "Post", URL: "http://daemon/v1/sessions/s1/images", Err: errors.New(reason)}
}

// dropInRemote drops images named names into a session on another machine and returns their paths.
func dropInRemote(t *testing.T, stub *stubAgent, names ...string) (FSModel, []string) {
	t.Helper()
	dir := t.TempDir()
	var paths []string
	for _, name := range names {
		paths = append(paths, dir+"/"+name)
		if err := os.WriteFile(dir+"/"+name, tinyPNG(t), 0600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	stub.remote = true
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	u, _ := m.update(tea.PasteMsg{Content: "see " + strings.Join(paths, " ") + " "})
	return u.(FSModel), paths
}

func typeKeys(m FSModel, keys string) FSModel {
	for _, key := range keys {
		u, _ := m.update(tea.KeyPressMsg{Code: key, Text: string(key)})
		m = u.(FSModel)
	}
	return m
}

// A session on another machine can't read the path itself, so the image is sent once the connection is back.
func TestFailedUploadToAnotherMachineIsTriedAgain(t *testing.T) {
	stub := &stubAgent{saveImageErr: lostUpload("connection refused")}
	m, paths := dropInRemote(t, stub, "shot.png")
	m = typeKeys(m, "lo")
	stub.saveImageErr = lostUpload("remote proxy exited: gone")
	m = typeKeys(m, "ok")
	stub.saveImageErr = lostUpload("connection refused")
	m = typeKeys(m, " here")
	if text := m.composer.textarea.Value(); text != "see "+paths[0]+" look here" {
		t.Fatalf("textarea = %q, want the path as text", text)
	}
	want := []string{"Could not attach shot.png: connection refused", "Could not attach shot.png: remote proxy exited: gone"}
	if notices := noticesOf(m); !slices.Equal(notices, want) {
		t.Errorf("notices = %q, want each reason once: %q", notices, want)
	}
	stub.saveImageErr = nil
	m = typeKeys(m, "!")
	if text := m.composer.textarea.Value(); text != "see [Image #1] look here!" || len(stub.savedImages) != 1 {
		t.Fatalf("textarea = %q with %d images attached, want the image", text, len(stub.savedImages))
	}
}

func TestEachRefusedImageIsNamed(t *testing.T) {
	m, _ := dropInRemote(t, &stubAgent{saveImageErr: errors.New("no space left")}, "a.png", "b.png")
	want := []string{"Could not attach a.png: no space left", "Could not attach b.png: no space left"}
	if notices := noticesOf(typeKeys(m, "look")); !slices.Equal(notices, want) {
		t.Errorf("notices = %q, want %q", notices, want)
	}
}

// Only a lost connection stops the draft's other images: what the session refuses one over need not hold for the next.
func TestRefusedImageLeavesTheOthersToAttach(t *testing.T) {
	stub := &stubAgent{saveImageErrs: []error{errors.New("no space left")}}
	m, paths := dropInRemote(t, stub, "a.png", "b.png")
	if text, want := m.composer.textarea.Value(), "see "+paths[0]+" [Image #1] "; text != want {
		t.Errorf("textarea = %q, want %q", text, want)
	}
	if notices, want := noticesOf(m), []string{"Could not attach a.png: no space left"}; !slices.Equal(notices, want) {
		t.Errorf("notices = %q, want %q", notices, want)
	}
}

// Enter is the last chance for an upload that failed, as the session can't read the path the message holds.
func TestEnterTriesAFailedUploadAgain(t *testing.T) {
	// The session answers so while it moves to another daemon, which passes.
	busy := errors.New("the piko daemon running this session did not answer; try again")
	for name, tc := range map[string]struct {
		first, then error
		// tries counts the uploads of an image that isn't sent, the one at the drop included.
		tries int
	}{
		"connection is back":       {first: lostUpload("connection refused")},
		"connection is still gone": {first: lostUpload("connection refused"), then: lostUpload("connection refused"), tries: 6},
		"refusal has passed":       {first: busy},
		"refused again":            {first: busy, then: busy, tries: 2},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{saveImageErr: tc.first}
			m, paths := dropInRemote(t, stub, "shot.png")
			m = typeKeys(m, "look")
			stub.saveImageErr = tc.then
			m = submit(t, m)
			want, images := "see [Image #1] look", 1
			if tc.then != nil {
				want, images = "see "+paths[0]+" look", 0
				if stub.saveImageTries != tc.tries {
					t.Errorf("tried %d times, want %d", stub.saveImageTries, tc.tries)
				}
			}
			if !slices.Equal(stub.turnPrompts, []string{want}) || len(stub.turnImages[0]) != images {
				t.Fatalf("sent %q with images %v, want %q with %d", stub.turnPrompts, stub.turnImages, want, images)
			}
			if notices := noticesOf(m); len(notices) != 1 {
				t.Errorf("notices = %q, want the reason once", notices)
			}
		})
	}
	t.Run("not an image that can't be read", func(t *testing.T) {
		stub := &stubAgent{}
		m, _ := dropInRemote(t, stub, "shot.png")
		damaged := t.TempDir() + "/damaged.png"
		if err := os.WriteFile(damaged, tinyPNG(t)[:20], 0600); err != nil {
			t.Fatal(err)
		}
		u, _ := m.update(tea.PasteMsg{Content: damaged + " "})
		checks := len(stub.denyChecks)
		submit(t, u.(FSModel))
		if len(stub.denyChecks) != checks || !slices.Equal(stub.turnPrompts, []string{"see [Image #1] " + damaged}) {
			t.Errorf("tried %d times more, sent %q", len(stub.denyChecks)-checks, stub.turnPrompts)
		}
	})
	t.Run("not a file that appeared since", func(t *testing.T) {
		stub := &stubAgent{saveImageErr: lostUpload("connection refused")}
		m, _ := dropInRemote(t, stub, "shot.png")
		late := t.TempDir() + "/late.png"
		u, _ := m.update(tea.PasteMsg{Content: late})
		if err := os.WriteFile(late, tinyPNG(t), 0600); err != nil {
			t.Fatal(err)
		}
		stub.saveImageErr = nil
		submit(t, u.(FSModel))
		if !slices.Equal(stub.turnPrompts, []string{"see [Image #1] " + late}) {
			t.Errorf("sent %q, want only the image that was dropped", stub.turnPrompts)
		}
	})
}

// The command runs with what was typed, and a placeholder names no file.
func TestShellCommandKeepsItsImagePaths(t *testing.T) {
	path := t.TempDir() + "/shot.png"
	if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	for name, typed := range map[string]func(m FSModel) FSModel{
		"path dropped": func(m FSModel) FSModel {
			u, _ := typeKeys(m, "!cp ").update(tea.PasteMsg{Content: path + " "})
			return typeKeys(u.(FSModel), "copy.png")
		},
		"command pasted": func(m FSModel) FSModel {
			u, _ := m.update(tea.PasteMsg{Content: "!cp " + path + " "})
			return typeKeys(u.(FSModel), "copy.png")
		},
	} {
		for _, stub := range []*stubAgent{{}, {remote: true}, {remote: true, saveImageErr: lostUpload("connection refused")}} {
			m := typed(sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24))
			submit(t, m)
			if want := []string{"cp " + path + " copy.png"}; !slices.Equal(stub.shellRan, want) || stub.saveImageTries != 0 {
				t.Errorf("%s: ran %q after %d uploads, want %q", name, stub.shellRan, stub.saveImageTries, want)
			}
		}
	}
}

// draftOnDisk writes an image for each name and returns a window on stub with an empty draft, and each path as a terminal drops it.
func draftOnDisk(t *testing.T, stub *stubAgent, names ...string) (FSModel, []string) {
	t.Helper()
	dir := t.TempDir()
	var dropped []string
	for _, name := range names {
		path := dir + "/" + name
		if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if strings.Contains(path, " ") {
			path = "'" + path + "'"
		}
		dropped = append(dropped, path)
	}
	return sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24), dropped
}

func pasteInto(t *testing.T, m FSModel, text string) FSModel {
	t.Helper()
	u, _ := m.Update(tea.PasteMsg{Content: text})
	return u.(FSModel)
}

// A command takes no images, so it runs, waits and is recalled with the paths of those dropped into its draft, which shows them as images until then.
func TestDraftThatBecomesAShellCommandRunsWithItsImagePaths(t *testing.T) {
	for name, tc := range map[string]struct {
		paste, busy bool
		send        tea.KeyPressMsg
	}{
		"typed":                  {send: tea.KeyPressMsg{Code: tea.KeyEnter}},
		"pasted":                 {paste: true, send: tea.KeyPressMsg{Code: tea.KeyEnter}},
		"queued behind a turn":   {busy: true, send: tea.KeyPressMsg{Code: tea.KeyEnter}},
		"send now, in a turn":    {busy: true, send: tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModCtrl}},
		"send now, with no turn": {send: tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModCtrl}},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{}
			m, paths := draftOnDisk(t, stub, "shot.png", "my [Image #1].png")
			if tc.busy {
				m, _ = updated(m, TurnStartedMsg{Session: rootSessionID, Events: make(chan any), Cancel: func() {}})
			}
			m = pasteInto(t, m, paths[0]+", "+paths[1]+" "+paths[0]+" there")
			m.composer.textarea.MoveToBegin()
			if tc.paste {
				m = pasteInto(t, m, "!cp ")
			} else {
				m = typeKeys(m, "!cp ")
			}
			if got, want := m.composer.value(), "!cp [Image #1], [Image #2] [Image #3] there"; got != want {
				t.Fatalf("input = %q, want %q", got, want)
			}

			command := "cp " + paths[0] + ", " + paths[1] + " " + paths[0] + " there"
			m, cmd := updated(m, tc.send)
			if tc.busy {
				if want := []string{"!" + command}; !slices.Equal(m.cur().queued, want) {
					t.Fatalf("queued = %q, want %q", m.cur().queued, want)
				}
				m.cur().endTurn()
				var next tea.Model
				next, cmd = m.drainQueue(nil)
				m = next.(FSModel)
			}
			collectCmdMsgs(cmd)
			if !slices.Equal(stub.shellRan, []string{command}) {
				t.Fatalf("ran %q, want %q", stub.shellRan, command)
			}
			if !slices.ContainsFunc(m.cur().items, func(it transcriptItem) bool {
				echo, ok := it.(*shellEchoItem)
				return ok && echo.command == command
			}) {
				t.Error("the transcript doesn't show the command that ran")
			}
			if want := []string{"!" + command}; !slices.Equal(stub.appended, want) {
				t.Errorf("history = %q, want %q", stub.appended, want)
			}

			m.cur().endShell()
			submit(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp}))
			if !slices.Equal(stub.shellRan, []string{command, command}) {
				t.Errorf("ran %q, want the recalled command to run the same way", stub.shellRan)
			}
		})
	}
}

// Deleting the `!` leaves the message as it was, with the image it holds.
func TestDraftThatIsNoShellCommandAfterAllKeepsItsImages(t *testing.T) {
	for name, tc := range map[string]struct{ before, inFront, want string }{
		"image in the middle": {before: "see ", want: "see [Image #1] please"},
		"image first":         {want: "[Image #1] please"},
		"typed in front":      {before: "see ", inFront: "Now ", want: "Now see [Image #1] please"},
	} {
		for _, remote := range []bool{false, true} {
			stub := &stubAgent{remote: remote}
			m, paths := draftOnDisk(t, stub, "shot.png")
			m = typeKeys(pasteInto(t, typeKeys(m, tc.before), paths[0]+" "), "please")
			m.composer.textarea.MoveToBegin()
			m = fsKey(t, typeKeys(m, "!"), tea.KeyPressMsg{Code: tea.KeyBackspace})
			submit(t, typeKeys(m, tc.inFront))
			if !slices.Equal(stub.turnPrompts, []string{tc.want}) || len(stub.turnImages[0]) != 1 || stub.saveImageTries != 1 {
				t.Errorf("%s, remote %t: sent %q with images %v after %d uploads, want %q with the one uploaded", name, remote, stub.turnPrompts, stub.turnImages, stub.saveImageTries, tc.want)
			}
		}
	}
}

// A command taken back is as it was typed, with its images still held whatever became of their files.
func TestQueuedShellCommandTakenBackKeepsItsImages(t *testing.T) {
	stub := &stubAgent{subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{}}}
	m, paths := draftOnDisk(t, stub, "shot.png", "my [Image #1].png")
	m = withIdleSubagent(m)
	m, _ = updated(m, TurnStartedMsg{Session: rootSessionID, Events: make(chan any), Cancel: func() {}})
	m = pasteInto(t, m, paths[0]+" "+paths[1])
	m.composer.textarea.MoveToBegin()
	m = fsKey(t, typeFS(t, m, "!cat "), tea.KeyPressMsg{Code: tea.KeyEnter})

	// A message sent elsewhere frees the images nothing holds.
	m.switchSession(1)
	m = submit(t, typeFS(t, m, "go on"))
	m.switchSession(0)
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if got, want := m.composer.value(), "!cat [Image #1] [Image #2]"; got != want {
		t.Fatalf("input = %q, want %q", got, want)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if want := []string{"!cat " + paths[0] + " " + paths[1]}; !slices.Equal(m.cur().queued, want) {
		t.Fatalf("sent again, queued %q, want %q", m.cur().queued, want)
	}

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	m.composer.textarea.MoveToBegin()
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	m.cur().endTurn()
	submit(t, typeFS(t, m, "Now "))
	if want := []string{"Now cat [Image #1] [Image #2]"}; !slices.Equal(stub.turnPrompts, want) || len(stub.turnImages[0]) != 2 || stub.saveImageTries != 2 {
		t.Errorf("sent %q with %d images after %d uploads, want %q with the two uploaded", stub.turnPrompts, len(stub.turnImages[0]), stub.saveImageTries, want)
	}
}

// withIdleSubagent adds a subagent on child whose task is over.
func withIdleSubagent(m FSModel) FSModel {
	m, _ = updated(m, SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m, _ = updated(m, SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	return m
}

// dropCommand drops an image into an empty draft and types command in front of it.
func dropCommand(t *testing.T, m FSModel, command, path string) FSModel {
	t.Helper()
	m = pasteInto(t, m, path+" ")
	m.composer.textarea.MoveToBegin()
	return typeFS(t, m, command)
}

// A subagent out of view gets its waiting command as a message, which carries the images the command was typed with.
func TestShellCommandSentToASubagentAsAMessageCarriesItsImages(t *testing.T) {
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	child := &stubAgent{}
	stub := &stubAgent{subagentsByID: map[string]AgentRunner{"task-1": child}}
	m, paths := draftOnDisk(t, stub, "shot.png")
	m, _ = updated(m, SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m.switchSession(1)
	// The same command twice, each with the image dropped into it.
	for range 2 {
		m = fsKey(t, dropCommand(t, m, "!open ", paths[0]), enter)
	}
	m.switchSession(0)

	for _, ended := range []tea.Msg{SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"}, agentTurnDoneMsg{Session: "task-1"}} {
		next, cmd := updated(m, ended)
		m = deliverStart(t, next, cmd)
	}
	if want := []string{"!open [Image #1]", "!open [Image #2]"}; !slices.Equal(child.turnPrompts, want) {
		t.Fatalf("sent %q, want %q", child.turnPrompts, want)
	}
	for i, images := range child.turnImages {
		if want := fmt.Sprintf("[Image #%d]", i+1); len(images) != 1 || images[0].Placeholder != want {
			t.Errorf("message %d carries %d images, want %s", i+1, len(images), want)
		}
	}

	// The image went with the message, so what a turn that ends before the model reads it gives back is the command that names the file.
	m.switchSession(1)
	m, _ = updated(m, agentErrorMsg{Err: errors.New("overloaded"), Session: "task-1"})
	if got, want := m.composer.value(), "!open "+paths[0]; got != want {
		t.Errorf("after a failure, input = %q, want %q", got, want)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m, _ = updated(m, SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	m = fsKey(t, dropCommand(t, m, "!open ", paths[0]), enter)
	m.switchSession(0)
	next, cmd := updated(m, SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
	m = deliverStart(t, next, cmd)
	m.stopSession(1)
	if got, want := m.sessions[1].draft.text, "!open "+paths[0]; got != want {
		t.Errorf("after a stop, draft = %q, want %q", got, want)
	}
}

// However a command leaves its queue, the window keeps neither its draft nor the images only that draft holds.
func TestCommandThatLeftItsQueueIsForgotten(t *testing.T) {
	for name, leave := range map[string]func(m FSModel, child *agentSession) FSModel{
		"run": func(m FSModel, child *agentSession) FSModel {
			child.taskRunning = false
			next, cmd := m.drainQueue(nil)
			collectCmdMsgs(cmd)
			return next.(FSModel)
		},
		"sent as a message": func(m FSModel, _ *agentSession) FSModel {
			m.switchSession(0)
			m, _ = updated(m, SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
			return m
		},
		"taken back, then cleared": func(m FSModel, _ *agentSession) FSModel {
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
			return fsKey(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		},
		"row dismissed": func(m FSModel, child *agentSession) FSModel {
			child.taskRunning = false
			m.stopSession(1)
			return m
		},
		"conversation cleared": func(m FSModel, _ *agentSession) FSModel {
			m, _ = updated(m, SessionClearedMsg{Text: "cleared"})
			return m
		},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{}}}
			m, paths := draftOnDisk(t, stub, "shot.png")
			m, _ = updated(m, SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
			m.switchSession(1)
			m = fsKey(t, dropCommand(t, m, "!open ", paths[0]), tea.KeyPressMsg{Code: tea.KeyEnter})
			child := m.sessions[1]
			if want := []string{"!open " + paths[0]}; !slices.Equal(child.queued, want) || len(m.composer.typedCommands) != 1 {
				t.Fatalf("queued %q with %d remembered, want %q", child.queued, len(m.composer.typedCommands), want)
			}
			m = leave(m, child)
			m.switchSession(0)
			m = submit(t, typeFS(t, m, "go on"))
			if len(m.composer.typedCommands) != 0 || len(m.composer.images) != 0 {
				t.Errorf("%d commands and %d images kept, want none", len(m.composer.typedCommands), len(m.composer.images))
			}
		})
	}
}

// draftsMoveToMain are the two ways a draft typed in a subagent comes to the main input.
var draftsMoveToMain = map[string]func(FSModel) FSModel{
	"all agents stopped": func(m FSModel) FSModel {
		m.stopAllAgents()
		m, _ = updated(m, tea.FocusMsg{})
		return m
	},
	"session archived": func(m FSModel) FSModel {
		m, _ = updated(m, SessionArchivedMsg{At: archivedAt()})
		m.archived = false
		return m
	},
}

// Whatever stops the work a command waits for, the command comes back as it was typed and runs with its path.
func TestQueuedShellCommandComesBackAsTypedWhenItsWaitIsStopped(t *testing.T) {
	esc := func(m FSModel) FSModel { return fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape}) }
	for name, tc := range map[string]struct{ work, stop func(FSModel) FSModel }{
		"turn": {
			work: func(m FSModel) FSModel {
				m, _ = updated(m, TurnStartedMsg{Session: rootSessionID, Events: make(chan any), Cancel: func() {}})
				return m
			},
			stop: esc,
		},
		"shell command": {
			work: func(m FSModel) FSModel {
				m.cur().beginShell("sleep 100", func() {})
				return m
			},
			stop: esc,
		},
		"all agents, as it waits in a subagent": {
			work: func(m FSModel) FSModel {
				m, _ = updated(m, SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
				m.switchSession(1)
				return m
			},
			stop: draftsMoveToMain["all agents stopped"],
		},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{}}}
			m, paths := draftOnDisk(t, stub, "shot.png")
			m = fsKey(t, dropCommand(t, tc.work(m), "!open ", paths[0]), tea.KeyPressMsg{Code: tea.KeyEnter})
			if want := []string{"!open " + paths[0]}; !slices.Equal(m.cur().queued, want) {
				t.Fatalf("queued %q, want %q", m.cur().queued, want)
			}
			m = tc.stop(m)
			if got, want := m.composer.value(), "!open [Image #1]"; got != want {
				t.Errorf("input = %q, want %q", got, want)
			}
			m.cur().endTurn()
			submit(t, m)
			if want := []string{"open " + paths[0]}; !slices.Equal(stub.shellRan, want) {
				t.Errorf("ran %q, want %q", stub.shellRan, want)
			}
		})
	}
}

// Only a command still in a queue is the draft it was typed as. One recalled from the history reads the same, but holds no images.
func TestRecalledCommandIsNotTheQueuedOneItReadsAs(t *testing.T) {
	up, enter := tea.KeyPressMsg{Code: tea.KeyUp}, tea.KeyPressMsg{Code: tea.KeyEnter}
	for name, move := range draftsMoveToMain {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{}}}
			m, paths := draftOnDisk(t, stub, "shot.png")
			m = withIdleSubagent(m)
			m = submit(t, dropCommand(t, m, "!open ", paths[0]))
			m.cur().endShell()
			// Another message frees the image of the command that ran.
			m = submit(t, typeFS(t, m, "go on"))
			m.cur().endTurn()

			m.switchSession(1)
			sent := move(fsKey(t, fsKey(t, m, up), up))
			sent.composer.textarea.MoveToBegin()
			submit(t, fsKey(t, sent, tea.KeyPressMsg{Code: tea.KeyBackspace}))
			if want := []string{"go on", "open [Image #2]"}; !slices.Equal(stub.turnPrompts, want) || len(stub.turnImages[1]) != 1 {
				t.Errorf("sent %q with images %v, want %q with the image", stub.turnPrompts, stub.turnImages, want)
			}
		})
		t.Run(name+", with the same command queued", func(t *testing.T) {
			stub := &stubAgent{subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{}}}
			m, paths := draftOnDisk(t, stub, "shot.png")
			m = withIdleSubagent(m)
			m, _ = updated(m, TurnStartedMsg{Session: rootSessionID, Events: make(chan any), Cancel: func() {}})
			m = fsKey(t, dropCommand(t, m, "!open ", paths[0]), enter)
			m.switchSession(1)
			m = move(fsKey(t, m, up))
			if got, want := m.composer.value(), "!open [Image #1]\n!open "+paths[0]; got != want {
				t.Errorf("input = %q, want %q", got, want)
			}
		})
	}
}

// A path in the command names an image of the message left once the `!` is gone.
func TestShellCommandHoldingAPathAttachesItAsAMessage(t *testing.T) {
	for want, write := range map[string]func(m FSModel, path string) FSModel{
		// Dropped after the `!`.
		"Now cp [Image #1] copy.png": func(m FSModel, path string) FSModel {
			return typeFS(t, pasteInto(t, typeFS(t, m, "!cp "), path+" "), "copy.png")
		},
		// Recalled from the history, where [Image #1] went into it as its path.
		"Now cp [Image #2] copy.png": func(m FSModel, path string) FSModel {
			m = typeFS(t, pasteInto(t, m, path+" "), "copy.png")
			m.composer.textarea.MoveToBegin()
			m = submit(t, typeFS(t, m, "!cp "))
			m.cur().endShell()
			return fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
		},
	} {
		stub := &stubAgent{}
		m, paths := draftOnDisk(t, stub, "shot.png")
		m = write(m, paths[0])
		m.composer.textarea.MoveToBegin()
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
		submit(t, typeFS(t, m, "Now "))
		if !slices.Equal(stub.turnPrompts, []string{want}) || len(stub.turnImages[0]) != 1 {
			t.Errorf("sent %q with images %v, want %q with its image", stub.turnPrompts, stub.turnImages, want)
		}
	}
}

// An archived session restores before the command runs, and a failed restore leaves it to send again.
func TestShellCommandKeepsItsImagesWhileItsSessionRestores(t *testing.T) {
	stub := &stubAgent{restoreErr: errors.New("daemon unreachable")}
	m, paths := draftOnDisk(t, stub, "shot.png")
	m = pasteInto(t, m, paths[0]+" ")
	m.composer.textarea.MoveToBegin()
	m = typeKeys(m, "!open ")
	m, _ = updated(m, SessionArchivedMsg{At: archivedAt()})
	send := func() {
		restoring, cmd := updated(m, tea.KeyPressMsg{Code: tea.KeyEnter})
		m, cmd = updated(restoring, collectCmdMsgs(cmd)[0])
		collectCmdMsgs(cmd)
	}
	send()
	if got, want := m.composer.value(), "!open [Image #1] "; got != want || len(stub.shellRan) != 0 {
		t.Fatalf("input = %q after running %q, want %q left to send", got, stub.shellRan, want)
	}
	stub.restoreErr = nil
	send()
	if want := []string{"open " + paths[0]}; !slices.Equal(stub.shellRan, want) {
		t.Errorf("ran %q, want %q", stub.shellRan, want)
	}
}

// throughSubagent views a subagent and comes back.
func throughSubagent(t *testing.T, m FSModel) FSModel {
	t.Helper()
	m, _ = updated(m, SubagentEventMsg{Type: "subagent_start", ID: "task-1", Description: "scan"})
	for _, session := range []int{1, 0} {
		m.switchSession(session)
		m, _ = updated(m, tea.FocusMsg{})
		if m.active != session {
			t.Fatalf("viewing session %d, want %d", m.active, session)
		}
	}
	return m
}

// stoppedShell queues `!ls` behind a running command, writes the draft and stops the command, which hands `!ls` back.
func stoppedShell(t *testing.T, m FSModel, write func(FSModel) FSModel) FSModel {
	t.Helper()
	m.cur().beginShell("sleep 100", func() {})
	m = write(fsKey(t, typeFS(t, m, "!ls"), tea.KeyPressMsg{Code: tea.KeyEnter}))
	return fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
}

// Wherever the draft goes, the path of each image dropped into it goes with it.
func TestDraftSetAsideKeepsItsImagePaths(t *testing.T) {
	up, down := tea.KeyPressMsg{Code: tea.KeyUp}, tea.KeyPressMsg{Code: tea.KeyDown}
	fromSubagent := func(how string) func(FSModel, func(FSModel) FSModel) FSModel {
		return func(m FSModel, drop func(FSModel) FSModel) FSModel {
			m = withIdleSubagent(m)
			m.switchSession(1)
			return draftsMoveToMain[how](drop(m))
		}
	}
	for name, tc := range map[string]struct {
		setAside func(m FSModel, drop func(FSModel) FSModel) FSModel
		want     string
	}{
		"in a subagent, all agents stopped": {fromSubagent("all agents stopped"), "open %s"},
		"in a subagent, session archived":   {fromSubagent("session archived"), "open %s"},
		"for a subagent":                    {func(m FSModel, drop func(FSModel) FSModel) FSModel { return throughSubagent(t, drop(m)) }, "open %s"},
		"for the history":                   {func(m FSModel, drop func(FSModel) FSModel) FSModel { return fsKey(t, fsKey(t, drop(m), up), down) }, "open %s"},
		"under a command handed back": {func(m FSModel, drop func(FSModel) FSModel) FSModel {
			return stoppedShell(t, m, drop)
		}, "ls\n!open %s"},
		"in place of a recalled placeholder": {func(m FSModel, drop func(FSModel) FSModel) FSModel {
			m = fsKey(t, m, up)
			for range len("[Image #1]") {
				m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
			}
			return drop(m)
		}, "open %s"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{history: []string{"!pwd", "[Image #1]"}, subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{}}}
			m, paths := draftOnDisk(t, stub, "shot.png")
			m = tc.setAside(m, func(m FSModel) FSModel {
				m = pasteInto(t, m, paths[0]+" ")
				m.composer.textarea.MoveToBegin()
				return typeFS(t, m, "!open ")
			})
			submit(t, m)
			if want := []string{fmt.Sprintf(tc.want, paths[0])}; !slices.Equal(stub.shellRan, want) {
				t.Errorf("ran %q, want %q", stub.shellRan, want)
			}
		})
	}
}

// Each window and session numbers its own images, so only the placeholder an image got as it was dropped into this text is that image's.
func TestPlaceholderOfAnotherImageStaysInTheCommand(t *testing.T) {
	up, down := tea.KeyPressMsg{Code: tea.KeyUp}, tea.KeyPressMsg{Code: tea.KeyDown}
	back := tea.KeyPressMsg{Code: tea.KeyBackspace}
	peer := func(m FSModel, texts ...string) FSModel {
		for _, text := range texts {
			m, _ = updated(m, PeerDraftMsg{Text: text})
		}
		return m
	}
	for name, tc := range map[string]struct {
		history []string
		// write gets a draft that holds a dropped image as [Image #1].
		write func(t *testing.T, m FSModel) FSModel
		// front is typed ahead of what write leaves.
		front, want string
	}{
		"recalled": {
			history: []string{"!open [Image #1]"},
			write:   func(t *testing.T, m FSModel) FSModel { return fsKey(t, m, up) },
			want:    "open [Image #1]",
		},
		"recalled, then back from a subagent": {
			history: []string{"!open [Image #1]"},
			write:   func(t *testing.T, m FSModel) FSModel { return throughSubagent(t, fsKey(t, m, up)) },
			want:    "open [Image #1]",
		},
		"recalled and edited, then back from the history": {
			history: []string{"!pwd", "!open [Image #1]"},
			write: func(t *testing.T, m FSModel) FSModel {
				return fsKey(t, fsKey(t, typeFS(t, fsKey(t, m, up), " x"), up), down)
			},
			want: "open [Image #1] x",
		},
		"recalled, under a command handed back": {
			history: []string{"!open [Image #1]"},
			write: func(t *testing.T, m FSModel) FSModel {
				m = fsKey(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
				return stoppedShell(t, m, func(m FSModel) FSModel {
					return fsKey(t, fsKey(t, typeFS(t, m, "!x"), up), up)
				})
			},
			want: "ls\n!open [Image #1]",
		},
		"recalled, with a new image by the same number deleted again": {
			history: []string{"[Image #1] copy.png "},
			write: func(t *testing.T, m FSModel) FSModel {
				m.redrawCleared("")
				path := t.TempDir() + "/new.png"
				if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
					t.Fatal(err)
				}
				m = pasteInto(t, fsKey(t, m, up), path+" ")
				for range len("[Image #1] ") {
					m = fsKey(t, m, back)
				}
				return m
			},
			front: "!open ",
			want:  "open [Image #1] copy.png",
		},
		"recalled message, with an image from the clipboard by the same number": {
			write: func(t *testing.T, m FSModel) FSModel {
				m = submit(t, typeFS(t, m, "copy.png"))
				m.cur().endTurn()
				m.redrawCleared("")
				m, _ = updated(fsKey(t, m, up), clipboardImageMsg{data: tinyPNG(t), mime: "image/png"})
				return m
			},
			front: "!cp ",
			want:  "cp [Image #1] copy.png[Image #1]",
		},
		"another terminal's, in place of the cleared draft": {
			write: func(t *testing.T, m FSModel) FSModel {
				m = fsKey(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
				return peer(m, "[Image #1] ", "[Image #1] copy.png")
			},
			front: "!rm ",
			want:  "rm [Image #1] copy.png",
		},
		"another terminal's, in a draft that reads the same": {
			write: func(_ *testing.T, m FSModel) FSModel { return peer(m, "[Image #1] ") },
			front: "!open ",
			want:  "open [Image #1]",
		},
		"pasted over the image's own": {
			write: func(t *testing.T, m FSModel) FSModel {
				for range len("[Image #1] ") {
					m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift})
				}
				return pasteInto(t, m, "!open [Image #1]")
			},
			want: "open [Image #1]",
		},
		"pasted as a message over the image's own": {
			write: func(t *testing.T, m FSModel) FSModel {
				for range len("[Image #1] ") {
					m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift})
				}
				return pasteInto(t, m, "[Image #1] copy.png")
			},
			front: "!cp ",
			want:  "cp [Image #1] copy.png",
		},
		"typed beside the image's own, then left alone": {
			write: func(t *testing.T, m FSModel) FSModel {
				m = typeFS(t, m, "[Image #1]")
				m.composer.textarea.MoveToBegin()
				for range len("[Image #1] ") {
					m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDelete})
				}
				return m
			},
			front: "!open ",
			want:  "open [Image #1]",
		},
		"typed after the image's own was deleted": {
			write: func(t *testing.T, m FSModel) FSModel {
				for range len("[Image #1] ") {
					m = fsKey(t, m, back)
				}
				return typeFS(t, m, "[Image #1]")
			},
			front: "!open ",
			want:  "open [Image #1]",
		},
		"recalled in a subagent, ahead of the image's own as all agents stop": {
			history: []string{"!open [Image #1]"},
			write: func(t *testing.T, m FSModel) FSModel {
				m = withIdleSubagent(m)
				m.switchSession(1)
				return draftsMoveToMain["all agents stopped"](fsKey(t, m, up))
			},
			want: "open [Image #1]\n[Image #1]",
		},
		"typed in a subagent's draft that reads the same": {
			write: func(t *testing.T, m FSModel) FSModel {
				m = throughSubagent(t, m)
				m.switchSession(1)
				m = typeFS(t, m, "[Image #1] x")
				m.switchSession(0)
				m = typeFS(t, m, "x")
				m.switchSession(1)
				return m
			},
			front: "!open ",
			want:  "open [Image #1] x",
		},
	} {
		t.Run(name, func(t *testing.T) {
			child := &stubAgent{}
			stub := &stubAgent{history: tc.history, subagentsByID: map[string]AgentRunner{"task-1": child}}
			m, paths := draftOnDisk(t, stub, "mine.png")
			m = tc.write(t, pasteInto(t, m, paths[0]+" "))
			if tc.front != "" {
				m.composer.textarea.MoveToBegin()
				m = typeFS(t, m, tc.front)
			}
			// The subagent's task ends, so its command runs too.
			m, _ = updated(m, SubagentEventMsg{Type: "subagent_end", ID: "task-1", Summary: "done"})
			submit(t, m)
			if ran := append(stub.shellRan, child.shellRan...); !slices.Equal(ran, []string{tc.want}) {
				t.Errorf("ran %q, want %q", ran, tc.want)
			}
		})
	}
}

// A draft that reads the same as the one left is not written again, which would move the cursor and drop the selection.
func TestSwitchToADraftThatReadsTheSameKeepsTheCursor(t *testing.T) {
	stub := &stubAgent{subagentsByID: map[string]AgentRunner{"task-1": &stubAgent{}}}
	m, _ := draftOnDisk(t, stub)
	m = withIdleSubagent(m)
	m = typeFS(t, m, "look here")
	m.switchSession(1)
	m = typeFS(t, m, "look here")
	m.composer.textarea.MoveToBegin()
	for range len("look") {
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModShift})
	}
	m.switchSession(0)
	m, _ = updated(m, tea.FocusMsg{})
	if got, column := m.composer.textarea.SelectedText(), m.composer.textarea.Column(); got != "look" || column != len("look") {
		t.Errorf("selected %q with the cursor at %d, want %q and %d", got, column, "look", len("look"))
	}
}

// Another window's `!` leaves the shared draft as that window has it.
func TestSharedDraftThatBecomesAShellCommandIsNotChanged(t *testing.T) {
	stub := &stubAgent{}
	var shared []string
	m, paths := draftOnDisk(t, stub, "shot.png")
	m.onDraft = func(e InputEntry) { shared = append(shared, e.Text) }
	m = typeKeys(pasteInto(t, m, paths[0]+" "), "copy.png")
	shared = nil
	draft := "!cp [Image #1] copy.png"
	m, _ = updated(m, PeerDraftMsg{Text: draft})
	if got := m.composer.value(); got != draft || len(shared) != 0 {
		t.Fatalf("input = %q and %q sent back, want %q and nothing", got, shared, draft)
	}
	submit(t, m)
	if want := []string{draft[1:]}; !slices.Equal(stub.shellRan, want) {
		t.Errorf("ran %q, want %q, as the image may be that window's", stub.shellRan, want)
	}
}

// Each upload may take long to fail, so once a connection is lost the draft's other images wait for the next try.
func TestLostConnectionIsTriedOnceForAllImages(t *testing.T) {
	stub := &stubAgent{saveImageErr: lostUpload("connection refused")}
	m, _ := dropInRemote(t, stub, "a.png", "b.png", "c.png")
	m = typeKeys(m, "look")
	if stub.saveImageTries != 5 {
		t.Errorf("%d uploads for a drop and 4 keys, want one each", stub.saveImageTries)
	}
	stub.saveImageErr = nil
	m = typeKeys(m, "!")
	if text := m.composer.textarea.Value(); text != "see [Image #1] [Image #2] [Image #3] look!" {
		t.Errorf("textarea = %q, want every image once the connection is back", text)
	}
}

// An image a session on this machine doesn't get in the drop isn't tried again, and a message steered into a running turn doesn't read its path.
func TestLocalSessionTriesEachDroppedImage(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for _, name := range []string{"a.png", "b.png", "c.png"} {
		paths = append(paths, dir+"/"+name)
		if err := os.WriteFile(dir+"/"+name, tinyPNG(t), 0600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	stub := &stubAgent{saveImageErrs: []error{lostUpload("connection reset by peer")}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	u, _ := m.update(tea.PasteMsg{Content: strings.Join(paths, " ") + " "})
	m = typeKeys(u.(FSModel), "look")
	if text, want := m.composer.textarea.Value(), paths[0]+" [Image #1] [Image #2] look"; text != want {
		t.Errorf("textarea = %q, want %q", text, want)
	}
	if stub.saveImageTries != 3 {
		t.Errorf("%d uploads, want one for each image", stub.saveImageTries)
	}
	if notices := noticesOf(m); len(notices) != 0 {
		t.Errorf("notices = %q, want none", notices)
	}
}

// Nothing is known yet of the images that wait, so they share a notice and each gets its own reason only once it is tried.
func TestWaitingImagesShareANotice(t *testing.T) {
	stub := &stubAgent{saveImageErr: lostUpload("connection refused")}
	m, paths := dropInRemote(t, stub, "a.png", "b.png", "c.png")
	if err := os.WriteFile(paths[1], tinyPNG(t)[:20], 0600); err != nil {
		t.Fatal(err)
	}
	stub.saveImageErr = lostUpload("remote proxy exited: gone")
	m = typeKeys(m, "look")
	want := []string{
		"Could not attach a.png: connection refused",
		"2 more images to try once the connection is back.",
		"Could not attach a.png: remote proxy exited: gone",
	}
	if notices := noticesOf(m); !slices.Equal(notices, want) {
		t.Errorf("notices = %q, want %q", notices, want)
	}
	stub.saveImageErr = nil
	m = typeKeys(m, "!")
	if notices, want := noticesOf(m), append(want, "Could not attach b.png: the image can't be read: unexpected EOF"); !slices.Equal(notices, want) {
		t.Errorf("notices = %q, want %q", notices, want)
	}
	if text, want := m.composer.textarea.Value(), "see [Image #1] "+paths[1]+" [Image #2] look!"; text != want {
		t.Errorf("textarea = %q, want %q", text, want)
	}
}

// The name is a file's and the reason another machine's, so neither may change the screen or fill it.
func TestUnattachedImageNoticeIsPlainAndShort(t *testing.T) {
	for name, tc := range map[string]struct{ file, reason, want string }{
		"name":        {"shot\u202egnp.png", "gone", "Could not attach shot‹U+202E›gnp.png: gone"},
		"reason":      {"shot.png", "gone\x1b[2J\nfor\u202e now", "Could not attach shot.png: gone[2J for‹U+202E› now"},
		"long reason": {"shot.png", strings.Repeat("x", 66<<10), "Could not attach shot.png: " + strings.Repeat("x", 199) + "…"},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := dropInRemote(t, &stubAgent{saveImageErr: lostUpload(tc.reason)}, tc.file)
			if notices := noticesOf(m); !slices.Equal(notices, []string{tc.want}) {
				t.Errorf("notices = %.300q, want %q", notices, tc.want)
			}
		})
	}
	path := t.TempDir() + "/shot.png"
	if err := os.WriteFile(path, tinyPNG(t), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	for name, msg := range map[string]tea.Msg{
		"from the clipboard": clipboardImageMsg{data: tinyPNG(t), mime: "image/png"},
		"by a paste marker":  tea.PasteMsg{Content: imagePasteMarkerPrefix + path},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{saveImageErr: errors.New("gone\n" + strings.Repeat("x", 66<<10))}
			u, _ := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24).update(msg)
			want := "Could not attach image: gone " + strings.Repeat("x", 194) + "…"
			if notices := noticesOf(u.(FSModel)); !slices.Equal(notices, []string{want}) {
				t.Errorf("notices = %.300q, want %q", notices, want)
			}
		})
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
	if notices := noticesOf(got); len(notices) != 0 {
		t.Errorf("notices = %q, want none, as the session reads the paths itself", notices)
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

package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/parallelworks/core/cmd/cli/internal/clipimage"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
	"github.com/parallelworks/core/internal/env"
)

const (
	maxPasteImageBytes = 5 << 20
	maxPasteImageDim   = 8000

	maxPasteImageReadBytes = 25 << 20
	imagePasteMarkerPrefix = "PW_IMAGE_PASTE:"
)

// ImageAttachment is one pasted image travelling with a submitted prompt.
type ImageAttachment struct {
	Placeholder string // "[Image #1]"
	Path        string // session cache file, linked for click-to-open
	Mime        string
	Data        []byte
}

var imagePlaceholderRe = regexp.MustCompile(`\[Image #(\d+)\]`)

var ImageFileExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
}

var promptTokenRe = regexp.MustCompile(`'[^'\n]+'|"[^"\n]+"|[^\s'"]+`)

// clipboardImageMsg delivers the result of a ctrl+v clipboard read.
type clipboardImageMsg struct {
	data []byte
	mime string
	text string // text-clipboard fallback when no image is present
	err  error
}

// clipboardReadText is a package var so tests can stub the clipboard.
var clipboardReadText = clipboard.ReadAll

// pasteImageCmd reads the clipboard off the UI thread: an image when present,
// otherwise falling back to text so ctrl+v still pastes like the textarea did.
func pasteImageCmd(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		data, mime, err := clipimage.Read(ctx)
		if err == nil {
			return clipboardImageMsg{data: data, mime: mime}
		}
		if text, terr := clipboardReadText(); terr == nil && text != "" {
			return clipboardImageMsg{text: text}
		}
		return clipboardImageMsg{err: err}
	}
}

// attachImage caches the pasted image and inserts its placeholder at the cursor.
func (c *composer) attachImage(data []byte, mime string) error {
	placeholder, err := c.cacheImage(data, mime)
	if err != nil {
		return err
	}
	c.textarea.InsertString(placeholder + " ")
	c.noteBufferEdited()
	return nil
}

func (c *composer) cacheImage(data []byte, mime string) (string, error) {
	fitted, err := clipimage.Fit(data, maxPasteImageBytes, maxPasteImageDim)
	if err != nil {
		return "", err
	}
	seq := c.imageSeq + 1
	path, err := c.agent.SaveImageAttachment(seq, fitted, mime)
	if err != nil {
		return "", err
	}
	c.imageSeq = seq
	placeholder := fmt.Sprintf("[Image #%d]", seq)
	if c.images == nil {
		c.images = map[string]ImageAttachment{}
	}
	c.images[placeholder] = ImageAttachment{Placeholder: placeholder, Path: path, Mime: mime, Data: fitted}
	return placeholder, nil
}

func (c *composer) attachImageFile(path string) error {
	data, mime, err := readImageFile(path)
	if err != nil {
		return err
	}
	return c.attachImage(data, mime)
}

func readImageFile(path string) ([]byte, string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, "", err
	}
	if info.Size() > maxPasteImageReadBytes {
		return nil, "", fmt.Errorf("image is larger than %d bytes", maxPasteImageReadBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	mime := http.DetectContentType(data)
	if !strings.HasPrefix(mime, "image/") {
		return nil, "", fmt.Errorf("file is %s, not an image", mime)
	}
	return data, mime, nil
}

func (c *composer) absorbDroppedImages() {
	text := c.textarea.Value()
	replaced := false
	for _, token := range promptTokenRe.FindAllString(text, -1) {
		var path string
		if len(token) >= 2 && (token[0] == '\'' || token[0] == '"') {
			path = token[1 : len(token)-1]
		} else {
			token = strings.TrimRight(token, ",.;:!?)]}")
			path = token
		}
		if !filepath.IsAbs(path) || !ImageFileExts[strings.ToLower(filepath.Ext(path))] {
			continue
		}
		data, mime, err := readImageFile(path)
		if err != nil {
			continue
		}
		placeholder, err := c.cacheImage(data, mime)
		if err != nil {
			continue
		}
		text = strings.Replace(text, token, placeholder, 1)
		replaced = true
	}
	if replaced {
		c.setInputCursorAtEnd(text)
		c.noteBufferEdited()
	}
}

func imagePasteMarkerPath(content string) (string, bool) {
	path, ok := strings.CutPrefix(strings.TrimSpace(content), imagePasteMarkerPrefix)
	if !ok || path == "" {
		return "", false
	}
	return path, true
}

// noteBufferEdited keeps recall/palette state in sync after a programmatic
// buffer change, mirroring what the typing path does for keystrokes.
func (c *composer) noteBufferEdited() {
	c.palettePicker.resetTop()
	if c.browsingHistory() {
		c.historyIdx = len(c.inputHistory)
		c.historyDraft = ""
	}
}

// takeImages consumes the pending images whose placeholders survive in the
// submitted text, in order of appearance; a deleted placeholder drops its image.
func (c *composer) takeImages(text string) []ImageAttachment {
	if len(c.images) == 0 {
		return nil
	}
	var atts []ImageAttachment
	for _, ph := range imagePlaceholderRe.FindAllString(text, -1) {
		img, ok := c.images[ph]
		if !ok {
			continue
		}
		atts = append(atts, img)
		delete(c.images, ph)
	}
	return atts
}

// pruneImages drops pending images whose placeholder no longer appears in any
// of the given texts (the live draft plus queued messages), freeing pastes the
// user deleted before submitting.
func (c *composer) pruneImages(keep ...string) {
	if len(c.images) == 0 {
		return
	}
	live := map[string]bool{}
	for _, text := range keep {
		for _, ph := range imagePlaceholderRe.FindAllString(text, -1) {
			live[ph] = true
		}
	}
	for ph := range c.images {
		if !live[ph] {
			delete(c.images, ph)
		}
	}
}

// restoreImages re-registers attachments whose placeholders return to the
// input, e.g. when a deferred send is cancelled.
func (c *composer) restoreImages(atts []ImageAttachment) {
	for _, att := range atts {
		if c.images == nil {
			c.images = map[string]ImageAttachment{}
		}
		c.images[att.Placeholder] = att
	}
}

// resetImages discards all pending pastes, e.g. on /clear or session switch.
func (c *composer) resetImages() {
	c.images = nil
	c.imageSeq = 0
}

// linkifyImagePlaceholders wraps each sent placeholder in an OSC 8 file:// link
// so the transcript entry is clickable.
func linkifyImagePlaceholders(text string, atts []ImageAttachment) string {
	for _, att := range atts {
		if att.Path == "" {
			continue
		}
		text = strings.ReplaceAll(text, att.Placeholder, hyperlink("file://"+att.Path, att.Placeholder))
	}
	return text
}

// seedImageCounter advances numbering past any placeholders in resumed history
// so new pastes never reuse an existing number.
func (c *composer) seedImageCounter(items []HistoryItem) {
	for _, it := range items {
		for _, match := range imagePlaceholderRe.FindAllStringSubmatch(it.Text, -1) {
			if n, err := strconv.Atoi(match[1]); err == nil && n > c.imageSeq {
				c.imageSeq = n
			}
		}
	}
}

// clipboardNotice renders the user-facing text for a failed paste, or "" when
// the message carries content to insert instead.
func clipboardNotice(msg clipboardImageMsg) string {
	if msg.err == nil {
		return ""
	}
	if errors.Is(msg.err, clipimage.ErrNoClipboardImage) {
		if overSSH() {
			return "No image in clipboard — you're over SSH. Copy it over (scp) and use @path."
		}
		if overWebTerminal() {
			return "Use the browser paste shortcut to paste images in the web terminal, or attach a copied file with @path."
		}
		return "Clipboard has no image or text."
	}
	if overWebTerminal() && strings.Contains(msg.err.Error(), "clipboard access requires") {
		return "Use the browser paste shortcut to paste images in the web terminal, or attach a copied file with @path."
	}
	return msg.err.Error()
}

// overSSH reports whether pw code is running inside an SSH session, where the
// local clipboard is unreachable. sshd sets these on the session; the pwtty web
// terminal starts its PTY directly, so they stay unset there.
func overSSH() bool {
	return env.SSHConnection() != "" || env.SSHTTY() != ""
}

func overWebTerminal() bool {
	return env.Pwtty() != ""
}

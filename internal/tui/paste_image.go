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

	"github.com/parallelworks/piko/internal/clipimage"
	"github.com/parallelworks/piko/serverapi"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
	"github.com/parallelworks/piko/internal/env"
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
	preview     *imageItem
}

var promptTokenRe = regexp.MustCompile(`'[^'\n]+'|"[^"\n]+"|[^\s'"]+`)

type clipboardImageMsg struct {
	data []byte
	mime string
	text string // text-clipboard fallback when no image is present
	err  error
}

// clipboardReadText is a package var so tests can stub the clipboard.
var clipboardReadText = clipboard.ReadAll

// pasteImageCmd reads the clipboard off the loop, falling back to text so ctrl+v pastes like the textarea did.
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

func (c *composer) attachImage(r AgentRunner, data []byte, mime string) error {
	placeholder, err := c.cacheImage(r, data, mime)
	if err != nil {
		return err
	}
	c.insertText(placeholder + " ")
	c.noteBufferEdited()
	return nil
}

func (c *composer) cacheImage(r AgentRunner, data []byte, mime string) (string, error) {
	fitted, err := clipimage.Fit(data, maxPasteImageBytes, maxPasteImageDim)
	if err != nil {
		return "", err
	}
	seq := c.imageSeq + 1
	path, err := r.SaveImageAttachment(seq, fitted, mime)
	if err != nil {
		return "", err
	}
	c.imageSeq = seq
	placeholder := fmt.Sprintf("[Image #%d]", seq)
	if c.images == nil {
		c.images = map[string]ImageAttachment{}
	}
	c.images[placeholder] = ImageAttachment{Placeholder: placeholder, Path: path, Mime: mime, Data: fitted, preview: newImageItem(fitted)}
	c.imageFocus = placeholder
	return placeholder, nil
}

func (c *composer) attachImageFile(r AgentRunner, path string) error {
	denied, err := r.DeniesRead(path)
	if err != nil {
		return err
	}
	if denied {
		return errors.New("a deny rule covers it")
	}
	data, mime, err := readImageFile(path)
	if err != nil {
		return err
	}
	return c.attachImage(r, data, mime)
}

func (c *composer) cacheImageFile(r AgentRunner, path string) (string, error) {
	data, mime, err := readImageFile(path)
	if err != nil {
		return "", err
	}
	return c.cacheImage(r, data, mime)
}

func readImageFile(path string) ([]byte, string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", errors.New("not a regular file")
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

// absorbDroppedImages attaches the images whose paths the draft holds and returns the paths it leaves there because a deny rule covers them, each once.
func (c *composer) absorbDroppedImages(r AgentRunner) (denied []string) {
	text := c.textarea.Value()
	replaced := false
	held := map[string]bool{}
	for _, token := range promptTokenRe.FindAllString(text, -1) {
		var path string
		if len(token) >= 2 && (token[0] == '\'' || token[0] == '"') {
			path = token[1 : len(token)-1]
		} else {
			token = strings.TrimRight(token, ",.;:!?)]}")
			path = token
		}
		if !filepath.IsAbs(path) || !clipimage.FileExts[strings.ToLower(filepath.Ext(path))] {
			continue
		}
		if c.textImages[path] || held[path] {
			held[path] = true
			continue
		}
		if _, err := os.Stat(path); err != nil {
			continue
		}
		covered, err := r.DeniesRead(path)
		if covered {
			denied = append(denied, path)
		}
		var placeholder string
		if err == nil && !covered {
			placeholder, err = c.cacheImageFile(r, path)
		}
		if err != nil || covered {
			// Tried once and not on every key: a path left in the text still reaches the session, which checks the rules itself.
			held[path] = true
			continue
		}
		text = strings.Replace(text, token, placeholder, 1)
		replaced = true
	}
	c.textImages = held
	if replaced {
		c.setInputCursorAtEnd(text)
		c.noteBufferEdited()
	}
	return denied
}

func (m *FSModel) absorbDroppedImages() {
	denied := m.composer.absorbDroppedImages(m.agent)
	for _, path := range denied {
		m.addNotice("piko didn't attach "+sanitizeLabel(path)+": a deny rule covers it.", dimStyle)
	}
	if len(denied) > 0 {
		m.rebuild()
	}
}

func imagePasteMarkerPath(content string) (string, bool) {
	path, ok := strings.CutPrefix(strings.TrimSpace(content), imagePasteMarkerPrefix)
	if !ok || path == "" {
		return "", false
	}
	return path, true
}

// noteBufferEdited does for a programmatic edit what the typing path does for a keystroke.
func (c *composer) noteBufferEdited() {
	c.palettePicker.resetTop()
	if c.browsingHistory() {
		c.historyIdx = len(c.inputHistory)
		c.historyDraft = ""
	}
}

func (c composer) referencedImages(text string) []ImageAttachment {
	var atts []ImageAttachment
	seen := map[string]bool{}
	for _, ph := range serverapi.ImagePlaceholderPattern.FindAllString(text, -1) {
		if img, ok := c.images[ph]; ok && !seen[ph] {
			atts = append(atts, img)
			seen[ph] = true
		}
	}
	return atts
}

// takeImages consumes, in order, the images whose placeholders the sent text still holds.
func (c *composer) takeImages(text string) []ImageAttachment {
	atts := c.referencedImages(text)
	for _, att := range atts {
		delete(c.images, att.Placeholder)
	}
	return atts
}

// pruneImages frees images whose placeholder no text in keep holds, as the user deleted it before sending.
func (c *composer) pruneImages(keep ...string) {
	if len(c.images) == 0 {
		return
	}
	live := map[string]bool{}
	for _, text := range keep {
		for _, ph := range serverapi.ImagePlaceholderPattern.FindAllString(text, -1) {
			live[ph] = true
		}
	}
	for ph := range c.images {
		if !live[ph] {
			delete(c.images, ph)
		}
	}
}

// restoreImages re-registers images whose placeholders return to the input, as when a deferred send is cancelled.
func (c *composer) restoreImages(atts []ImageAttachment) {
	for _, att := range atts {
		if c.images == nil {
			c.images = map[string]ImageAttachment{}
		}
		c.images[att.Placeholder] = att
	}
}

func (c *composer) resetImages() {
	c.images = nil
	c.textImages = nil
	c.imageSeq = 0
	c.imageFocus = ""
}

// linkifyImagePlaceholders links each sent placeholder to its file, so the transcript entry opens it on click.
func linkifyImagePlaceholders(text string, atts []ImageAttachment) string {
	for _, att := range atts {
		if att.Path == "" {
			continue
		}
		text = strings.ReplaceAll(text, att.Placeholder, hyperlink("file://"+att.Path, att.Placeholder))
	}
	return text
}

// seedImageCounter numbers past resumed history's placeholders, so a new paste never reuses one.
func (c *composer) seedImageCounter(items []HistoryItem) {
	for _, it := range items {
		for _, match := range serverapi.ImagePlaceholderPattern.FindAllStringSubmatch(it.Text, -1) {
			if n, err := strconv.Atoi(match[1]); err == nil && n > c.imageSeq {
				c.imageSeq = n
			}
		}
	}
}

// clipboardNotice is a failed paste's user-facing text, or "" when the message carries content to insert.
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

// overSSH means no local clipboard; the pwtty web terminal starts its PTY without sshd, so these stay unset there.
func overSSH() bool {
	return env.SSHConnection() != "" || env.SSHTTY() != ""
}

func overWebTerminal() bool {
	return env.Pwtty() != ""
}

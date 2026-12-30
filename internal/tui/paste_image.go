package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/piko/internal/clipimage"
	"github.com/parallelworks/piko/serverapi"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/internal/env"
)

const (
	maxPasteImageBytes = 5 << 20
	maxPasteImageDim   = 8000

	maxPasteImageReadBytes = 25 << 20
	// maxImageReasonWidth keeps a notice short, as a reason can be a whole reply.
	maxImageReasonWidth    = 200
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

// PromptTokens is text as the input splits it to find images dropped into it.
func PromptTokens(text string) []string { return promptTokenRe.FindAllString(text, -1) }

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
		return "", fmt.Errorf("the image can't be read: %w", err)
	}
	seq := c.imageSeq + 1
	path, err := r.SaveImageAttachment(seq, fitted, mime)
	if err != nil {
		return "", uploadError{err}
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

// uploadError is why the session didn't take an image, without the request it was sent in.
type uploadError struct{ error }

func (e uploadError) Error() string {
	if request, ok := errors.AsType[*url.Error](e.error); ok {
		return request.Err.Error()
	}
	return e.error.Error()
}

func (e uploadError) Unwrap() error { return e.error }

// connectionFailed tells an upload that didn't get through from one the session answered with a refusal.
func connectionFailed(err error) bool {
	upload, ok := errors.AsType[uploadError](err)
	if !ok {
		return false
	}
	_, ok = errors.AsType[*url.Error](upload.error)
	return ok
}

func (c *composer) attachImageFile(r AgentRunner, path string) error {
	denied, err := r.DeniesRead(path)
	if err != nil {
		return errors.New("the session's rules couldn't be read")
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

// textImage is an image path the draft keeps as text.
type textImage struct {
	// err is why a session on another machine doesn't have it. One that wasn't tried has the lost connection's.
	err error
	// told are the reasons shown for it.
	told []string
}

// due reports whether to try the upload again: on every key when its connection failed, which may be back, and as the draft is sent also when the session refused it, as what it refused over may have passed.
func (i textImage) due(sending bool) bool {
	_, upload := errors.AsType[uploadError](i.err)
	return sending && upload || connectionFailed(i.err)
}

// unattachedImage is why an image a draft names isn't attached.
type unattachedImage struct{ path, reason string }

// absorbDroppedImages attaches the images whose paths the draft holds, or, as it is sent, only those whose upload failed. It returns the paths it leaves there because a deny rule covers them, each once, why it can't attach one to a session on another machine, each reason once, and how many more it didn't try there, as the connection was lost.
func (c *composer) absorbDroppedImages(r AgentRunner, sending bool) (denied []string, failed []unattachedImage, waiting int) {
	text := c.textarea.Value()
	replaced := false
	held := map[string]textImage{}
	// down is why the daemon can't be asked. The draft's other images stay as text without trying, as each request may take its whole time limit. A failed upload in a session on this machine isn't one: each image gets its one try.
	var down error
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
		if _, tried := held[path]; tried {
			continue
		}
		kept, tried := c.textImages[path]
		if tried && !kept.due(sending) {
			held[path] = kept
			continue
		}
		if sending && !tried {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			continue
		}
		if down != nil {
			if r.Remote() && kept.err == nil {
				kept.err = down
				waiting++
			}
			held[path] = kept
			continue
		}
		var placeholder string
		covered, err := r.DeniesRead(path)
		down = err
		if err == nil && !covered {
			placeholder, err = c.cacheImageFile(r, path)
			if r.Remote() && connectionFailed(err) {
				down = err
			}
		}
		if covered {
			denied = append(denied, path)
		}
		if err != nil || covered {
			// A session on this machine reads a path left in the text itself, by its rules. One on another machine can't, so the person is told why, and a failed upload is tried again when due.
			if r.Remote() && !covered {
				kept.err = err
				if reason := err.Error(); !slices.Contains(kept.told, reason) {
					kept.told = append(kept.told, reason)
					failed = append(failed, unattachedImage{path, reason})
				}
			}
			held[path] = kept
			continue
		}
		if c.droppedPaths == nil {
			c.droppedPaths = map[string]string{}
		}
		c.droppedPaths[placeholder] = token
		text = strings.Replace(text, token, placeholder, 1)
		replaced = true
	}
	c.textImages = held
	if replaced {
		c.setInputCursorAtEnd(text)
		c.noteBufferEdited()
	}
	return denied, failed, waiting
}

// shellCommand is the command typed as text, with the images dropped into it as their paths, as a command takes none.
func (c *composer) shellCommand(text string) string {
	command := serverapi.ImagePlaceholderPattern.ReplaceAllStringFunc(text, func(placeholder string) string {
		return cmp.Or(c.droppedPaths[placeholder], placeholder)
	})
	if c.typedCommands == nil {
		c.typedCommands = map[string]inputDraft{}
	}
	c.typedCommands[command] = inputDraft{text, c.droppedPaths}
	return command
}

// forgetNamed forgets the paths of the placeholders in text about to be inserted, which may replace the dropped image's own.
func (c *composer) forgetNamed(text string) {
	for _, placeholder := range serverapi.ImagePlaceholderPattern.FindAllString(text, -1) {
		delete(c.droppedPaths, placeholder)
	}
}

// forgetAmbiguous forgets the path of a placeholder the text holds twice, as only one is the dropped image's, or no longer holds.
func (c *composer) forgetAmbiguous() {
	maps.DeleteFunc(c.droppedPaths, func(placeholder, _ string) bool {
		return strings.Count(c.textarea.Value(), placeholder) != 1
	})
}

// absorbDroppedImages leaves a shell command's paths alone, as the command runs with them.
func (m *FSModel) absorbDroppedImages(sending bool) {
	if m.composer.shell {
		return
	}
	denied, failed, waiting := m.composer.absorbDroppedImages(m.agent, sending)
	for _, path := range denied {
		m.addNotice("piko didn't attach "+sanitizeLabel(path)+": a deny rule covers it.", dimStyle)
	}
	for _, image := range failed {
		m.addNotice(imageNotice(filepath.Base(image.path), image.reason), errorStyle)
	}
	if waiting > 0 {
		m.addNotice(plural(waiting, "more image")+" to try once the connection is back.", dimStyle)
	}
	if len(denied) > 0 || len(failed) > 0 || waiting > 0 {
		m.rebuild()
	}
}

// imageNotice says why the image called name isn't attached. The name can be a file's and the reason another machine's, so both are shown plain and the reason short.
func imageNotice(name, reason string) string {
	return "Could not attach " + sanitizeLabel(name) + ": " + ansi.Truncate(sanitizeLabel(reason), maxImageReasonWidth, "…")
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
		c.historyDraft = inputDraft{}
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

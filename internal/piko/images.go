package piko

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/clipimage"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// The image limits are the Anthropic API's 5MiB of base64, and the 2000px a side it requires past 20 images.
const (
	maxModelImageBytes = 5 << 20 / 4 * 3
	maxModelImageDim   = 2000
)

func fitModelImage(data []byte) ([]byte, error) {
	return clipimage.Fit(data, maxModelImageBytes, maxModelImageDim)
}

// imagePreviews keeps each image's position in images in its ref, so a message's
// previews and the parts of its content line up.
func imagePreviews(images []ImageAttachment) []serverapi.ImageContent {
	var previews []serverapi.ImageContent
	for i, img := range images {
		if len(img.Data) == 0 || len(img.Data) > maxRefImageReadBytes {
			continue
		}
		digest := serverapi.ImageDigest(img.Data)
		data, err := fittedPreviews.fit(digest, img.Data)
		if err != nil {
			continue
		}
		preview := serverapi.ImageContent{Mime: http.DetectContentType(data), Data: data}
		preview.Width, preview.Height = clipimage.Size(data)
		if mime, ok := serverapi.ServedImageType(img.Data); ok {
			preview.Ref = serverapi.RefTo(digest, i)
			preview.OriginalMime = mime
			preview.OriginalSize = len(img.Data)
		}
		previews = append(previews, preview)
	}
	return previews
}

// maxPreviewCacheBytes bounds the previews kept; one let go is fitted again when next shown.
const maxPreviewCacheBytes = 32 << 20

// previewCache keeps each image's preview by the image's digest. Fitting one decodes the whole
// image and encodes it again, and a session's transcript is read, previews and all, each time
// the session is opened.
type previewCache struct {
	mu       sync.Mutex
	budget   int
	byDigest map[string][]byte
	order    []string
	bytes    int
}

var fittedPreviews = previewCache{budget: maxPreviewCacheBytes}

// find is the preview kept for an image, if one is.
func (c *previewCache) find(digest string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	preview, ok := c.byDigest[digest]
	return preview, ok
}

func (c *previewCache) fit(digest string, data []byte) ([]byte, error) {
	c.mu.Lock()
	preview, ok := c.byDigest[digest]
	c.mu.Unlock()
	if ok {
		return preview, nil
	}
	// Outside the lock: one large image must not hold up every other transcript's previews.
	preview, err := clipimage.Fit(data, 256<<10, 640)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if kept, ok := c.byDigest[digest]; ok {
		return kept, nil
	}
	if len(preview) > c.budget {
		return preview, nil
	}
	if c.byDigest == nil {
		c.byDigest = map[string][]byte{}
	}
	for c.bytes+len(preview) > c.budget {
		oldest := c.order[0]
		c.order = c.order[1:]
		c.bytes -= len(c.byDigest[oldest])
		delete(c.byDigest, oldest)
	}
	c.byDigest[digest] = preview
	c.order = append(c.order, digest)
	c.bytes += len(preview)
	return preview, nil
}

// maxSessionsWithPreviewsByRef bounds previewsByRef; a session let go finds its next preview's image again.
const maxSessionsWithPreviewsByRef = 64

// previewsByRef remembers the images each session's transcript last named by ref with no
// preview beside it, so a reader that then asks for one of those previews is answered from
// what the transcript's read already fitted, without the image being found in the session again.
type previewsByRef struct {
	mu       sync.Mutex
	sessions map[string]map[string]struct{}
}

func (p *previewsByRef) record(id string, digests map[string]struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sessions == nil {
		p.sessions = map[string]map[string]struct{}{}
	}
	if _, ok := p.sessions[id]; !ok && len(p.sessions) >= maxSessionsWithPreviewsByRef {
		for other := range p.sessions {
			delete(p.sessions, other)
			break
		}
	}
	p.sessions[id] = digests
}

// add names one more image of the session, as an event on its feed that left the preview to its ref does.
func (p *previewsByRef) add(id, digest string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sessions == nil {
		p.sessions = map[string]map[string]struct{}{}
	}
	if _, ok := p.sessions[id]; !ok {
		if len(p.sessions) >= maxSessionsWithPreviewsByRef {
			for other := range p.sessions {
				delete(p.sessions, other)
				break
			}
		}
		p.sessions[id] = map[string]struct{}{}
	}
	p.sessions[id][digest] = struct{}{}
}

func (p *previewsByRef) names(id, digest string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.sessions[id][digest]
	return ok
}

func (p *previewsByRef) forget(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.sessions, id)
}

func contentImagePreviews(content any) []serverapi.ImageContent {
	return imagePreviews(contentImages(content))
}

// contentImages decodes each image part of content, leaving an empty entry for
// one that is not an embedded image within the size cap.
func contentImages(content any) []ImageAttachment {
	var urls []string
	switch parts := content.(type) {
	case []chatcontent.Part:
		for _, p := range parts {
			if p.Type == "image_url" && p.ImageURL != nil {
				urls = append(urls, p.ImageURL.URL)
			}
		}
	case []any:
		for _, p := range parts {
			part, ok := p.(map[string]any)
			if !ok || part["type"] != "image_url" {
				continue
			}
			if img, ok := part["image_url"].(map[string]any); ok {
				if url, ok := img["url"].(string); ok {
					urls = append(urls, url)
				}
			}
		}
	}
	images := make([]ImageAttachment, len(urls))
	for i, url := range urls {
		images[i], _ = imageFromURL(url)
	}
	return images
}

// imageFromURL decodes an embedded image within the size cap.
func imageFromURL(url string) (ImageAttachment, bool) {
	header, encoded, ok := strings.Cut(url, ",")
	if !ok || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") || len(encoded) > base64.StdEncoding.EncodedLen(maxRefImageReadBytes) {
		return ImageAttachment{}, false
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return ImageAttachment{}, false
	}
	return ImageAttachment{Mime: strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64"), Data: data}, true
}

func imagePart(mime string, data []byte) chatcontent.Part {
	return chatcontent.Part{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)}}
}

// withImageParts replaces each image in content with part(url), keeping a tool result a parts array.
func withImageParts(content any, part func(url string) chatcontent.Part) any {
	if !chatcontent.HasImage(content) {
		return content
	}
	var parts []chatcontent.Part
	chatcontent.EachPart(content,
		func(text string) {
			if text != "" {
				parts = append(parts, chatcontent.Part{Type: "text", Text: text})
			}
		},
		func(url string) {
			parts = append(parts, part(url))
		},
	)
	// An empty parts array is a message the provider rejects.
	if len(parts) == 0 {
		return content
	}
	return parts
}

func withImageNotes(content any, note func(url string) string) any {
	return withImageParts(content, func(url string) chatcontent.Part {
		return chatcontent.Part{Type: "text", Text: note(url)}
	})
}

// minShrunkImageBytes is the smallest an image is shrunk to before it is noted instead, since a smaller screenshot's text is hard to read.
const minShrunkImageBytes = 64 << 10

// withinRequestLimit notes the oldest messages' images, then shrinks the newest's, until the request is at most limit bytes.
func (a *Agent) withinRequestLimit(messages []parallelworks.ChatMessage, tools []parallelworks.Tool, limit int64, shrunk map[string]string) []parallelworks.ChatMessage {
	if limit <= 0 {
		return messages
	}
	size := jsonBytes([]any{messages, tools})
	var carrying []int
	for i := range messages {
		if chatcontent.HasImage(messages[i].Content) {
			carrying = append(carrying, i)
		}
	}
	for n, i := range carrying {
		if size <= limit {
			break
		}
		before := jsonBytes(messages[i].Content)
		if n < len(carrying)-1 {
			messages[i].Content = withImageNotes(messages[i].Content, a.imageNote)
		} else {
			// The model hasn't seen these yet, such as images pasted with the prompt, so they shrink rather than go.
			messages[i].Content = a.withImagesShrunk(messages[i].Content, limit-(size-before), shrunk)
		}
		size += jsonBytes(messages[i].Content) - before
	}
	return messages
}

// withImagesShrunk shrinks content's images to share room bytes with its text, or notes them when that leaves too little to read.
func (a *Agent) withImagesShrunk(content any, room int64, shrunk map[string]string) any {
	var images, imageBytes int64
	chatcontent.EachPart(content, func(string) {}, func(url string) {
		images++
		imageBytes += int64(len(url))
	})
	if images == 0 {
		return content
	}
	share := (room - (jsonBytes(content) - imageBytes)) / images
	// A data URL's header is under 64 bytes, and base64 takes 4 bytes for every 3.
	maxBytes := int((share - 64) / 4 * 3)
	if maxBytes < minShrunkImageBytes {
		return withImageNotes(content, a.imageNote)
	}
	return withImageParts(content, func(url string) chatcontent.Part {
		if kept, ok := shrunk[url]; ok && int64(len(kept)) <= share {
			return chatcontent.Part{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: kept}}
		}
		img, ok := imageFromURL(url)
		if !ok {
			return chatcontent.Part{Type: "text", Text: a.imageNote(url)}
		}
		data, err := clipimage.Fit(img.Data, maxBytes, maxModelImageDim)
		if err != nil {
			return chatcontent.Part{Type: "text", Text: a.imageNote(url)}
		}
		part := imagePart(http.DetectContentType(data), data)
		shrunk[url] = part.ImageURL.URL
		return part
	})
}

func jsonBytes(v any) int64 {
	raw, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return int64(len(raw))
}

// withEarlierImagesAsNotes notes the images of messages[:end] when the model can ReadFile them back.
func (a *Agent) withEarlierImagesAsNotes(messages []parallelworks.ChatMessage, end int) []parallelworks.ChatMessage {
	if a.toolsDisabled() || a.currentTools().tool("ReadFile") == nil {
		return messages
	}
	for i := range messages[:min(end, len(messages))] {
		messages[i].Content = withImageNotes(messages[i].Content, a.imageNote)
	}
	return messages
}

// imageNote names a copy of the image by its bytes, so every request names the same file.
func (a *Agent) imageNote(url string) string {
	img, ok := imageFromURL(url)
	if !ok {
		return "[Image not shown]"
	}
	path, err := appdirs.CacheFile("code-images", a.subagentRoot().pasteSession(), "image-"+serverapi.ImageDigest(img.Data)+"."+imageExt(http.DetectContentType(img.Data)))
	if err == nil {
		err = writeNewFile(path, img.Data)
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return "[Image not shown]"
	}
	return "[Image not shown, read it from " + path + "]"
}

func imageExt(mime string) string {
	ext, ok := strings.CutPrefix(mime, "image/")
	switch {
	case !ok || ext == "":
		return "png"
	case ext == "jpeg":
		return "jpg"
	}
	return ext
}

func findImage(messages []parallelworks.ChatMessage, digest string) ([]byte, bool) {
	for _, m := range messages {
		for _, img := range contentImages(m.Content) {
			if len(img.Data) > 0 && serverapi.ImageDigest(img.Data) == digest {
				return img.Data, true
			}
		}
	}
	return nil, false
}

// maxEchoedImageBytes bounds the originals an agent keeps for images it showed watchers.
const maxEchoedImageBytes = 64 << 20

// echoedImages keeps the originals of images watchers were shown, so one whose
// prompt a hook blocked, or whose turn was cancelled before it joined the
// conversation, still opens at full size.
type echoedImages struct {
	mu       sync.Mutex
	byDigest map[string][]byte
	order    []string
	bytes    int
}

func (e *echoedImages) previews(images []ImageAttachment) []serverapi.ImageContent {
	previews := imagePreviews(images)
	for _, preview := range previews {
		if preview.Ref == "" {
			continue
		}
		digest := serverapi.OriginalRefDigest(preview.Ref)
		for _, img := range images {
			if serverapi.ImageDigest(img.Data) == digest {
				e.remember(digest, img.Data)
				break
			}
		}
	}
	return previews
}

func (e *echoedImages) remember(digest string, data []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.byDigest[digest]; ok || len(data) > maxEchoedImageBytes {
		return
	}
	if e.byDigest == nil {
		e.byDigest = map[string][]byte{}
	}
	for e.bytes+len(data) > maxEchoedImageBytes {
		oldest := e.order[0]
		e.order = e.order[1:]
		e.bytes -= len(e.byDigest[oldest])
		delete(e.byDigest, oldest)
	}
	e.byDigest[digest] = data
	e.order = append(e.order, digest)
	e.bytes += len(data)
}

func (e *echoedImages) find(digest string) ([]byte, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	data, ok := e.byDigest[digest]
	return data, ok
}

// maxIndexedSessionFiles bounds sessionImageIndex; an evicted file is read again on its next miss.
const maxIndexedSessionFiles = 64

// sessionImageIndex remembers which images each session file holds, so a ref
// it lacks answers without reading the file again until the file changes.
type sessionImageIndex struct {
	mu    sync.Mutex
	files map[string]indexedSessionFile
}

type indexedSessionFile struct {
	size    int64
	modTime time.Time
	digests map[string]struct{}
}

// lacks reports whether the file, unchanged since it was indexed, has no image with digest.
func (x *sessionImageIndex) lacks(id string, info os.FileInfo, digest string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	file, ok := x.files[id]
	if !ok || file.size != info.Size() || !file.modTime.Equal(info.ModTime()) {
		return false
	}
	_, has := file.digests[digest]
	return !has
}

func (x *sessionImageIndex) record(id string, info os.FileInfo, messages []parallelworks.ChatMessage) {
	digests := map[string]struct{}{}
	for _, m := range messages {
		for _, img := range contentImages(m.Content) {
			if len(img.Data) > 0 {
				digests[serverapi.ImageDigest(img.Data)] = struct{}{}
			}
		}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.files == nil {
		x.files = map[string]indexedSessionFile{}
	}
	if _, ok := x.files[id]; !ok && len(x.files) >= maxIndexedSessionFiles {
		for other := range x.files {
			delete(x.files, other)
			break
		}
	}
	x.files[id] = indexedSessionFile{size: info.Size(), modTime: info.ModTime(), digests: digests}
}

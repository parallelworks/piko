package code

import (
	"encoding/base64"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/internal/clipimage"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// imagePreviews keeps each image's position in images in its ref, so a message's
// previews and the parts of its content line up.
func imagePreviews(images []ImageAttachment) []serverapi.ImageContent {
	var previews []serverapi.ImageContent
	for i, img := range images {
		if len(img.Data) > maxRefImageReadBytes {
			continue
		}
		data, err := clipimage.Fit(img.Data, 256<<10, 640)
		if err != nil {
			continue
		}
		preview := serverapi.ImageContent{Mime: http.DetectContentType(data), Data: data}
		if mime, ok := serverapi.ServedImageType(img.Data); ok {
			preview.Ref = serverapi.OriginalRef(img.Data, i)
			preview.OriginalMime = mime
			preview.OriginalSize = len(img.Data)
		}
		previews = append(previews, preview)
	}
	return previews
}

func contentImagePreviews(content any) []serverapi.ImageContent {
	return imagePreviews(contentImages(content))
}

// contentImages decodes each image part of content, leaving an empty entry for
// one that is not an embedded image within the size cap.
func contentImages(content any) []ImageAttachment {
	var urls []string
	switch parts := content.(type) {
	case []contentPart:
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
		header, encoded, ok := strings.Cut(url, ",")
		if !ok || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") || len(encoded) > base64.StdEncoding.EncodedLen(maxRefImageReadBytes) {
			continue
		}
		if data, err := base64.StdEncoding.DecodeString(encoded); err == nil {
			images[i] = ImageAttachment{Mime: strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64"), Data: data}
		}
	}
	return images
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

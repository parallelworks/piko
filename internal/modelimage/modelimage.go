// Package modelimage reads an image file and fits an image to the size the model accepts.
package modelimage

import (
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/parallelworks/piko/internal/clipimage"
	"github.com/parallelworks/piko/serverapi"
)

// The image limits are the Anthropic API's 5MiB of base64, and the 2000px a side it requires past 20 images.
const (
	MaxBytes = 5 << 20 / 4 * 3
	MaxDim   = 2000
)

const MaxReadBytes = serverapi.MaxOriginalImageBytes // refuse to slurp an absurd file for an @image ref

// Attachment is one image a prompt or tool result carries to the model.
type Attachment struct {
	Placeholder string // "[Image #1]" when pasted, "@path" when referenced
	Path        string
	Mime        string
	Data        []byte
}

func Fit(data []byte) ([]byte, error) {
	return clipimage.Fit(data, MaxBytes, MaxDim)
}

// ReadFile reads f, the image at path, and fits it to the model's
// budget, returning ok=false if it is not a readable image. The mime is taken
// from the fitted bytes since fitting can re-encode them.
func ReadFile(f *os.File, path string) (Attachment, bool) {
	fi, err := f.Stat()
	if err != nil || fi.IsDir() || fi.Size() > MaxReadBytes {
		return Attachment{}, false
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Attachment{}, false
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxReadBytes+1))
	if len(data) > MaxReadBytes {
		return Attachment{}, false
	}
	if err != nil || !strings.HasPrefix(http.DetectContentType(data), "image/") {
		return Attachment{}, false
	}
	fitted, err := Fit(data)
	if err != nil {
		return Attachment{}, false
	}
	return Attachment{Path: path, Mime: http.DetectContentType(fitted), Data: fitted}, true
}

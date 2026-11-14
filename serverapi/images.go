package serverapi

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// MaxOriginalImageBytes is the largest image a message carries that the daemon
// previews and serves at full size.
const MaxOriginalImageBytes = 25 << 20

// OriginalRefPattern matches OriginalRef: the SHA-256 of the image's bytes, then its
// position among its message's images, which keeps two copies of one image apart.
var OriginalRefPattern = regexp.MustCompile(`^[0-9a-f]{64}-(0|[1-9][0-9]{0,2})$`)

// GitHubAssetPattern matches the id in an attachment's github.com/user-attachments/assets/{id} URL.
var GitHubAssetPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ImagePlaceholderPattern matches the "[Image #1]" a pasted image leaves in its prompt's text.
var ImagePlaceholderPattern = regexp.MustCompile(`\[Image #(\d+)\]`)

// PreviewsByRef is the value of a transcript read's previews query that leaves each image which
// has a ref without its preview: its Data is empty, and the image route answers the preview when
// asked with preview=true. A daemon that predates it sends every preview, as it always did.
const PreviewsByRef = "refs"

// OriginalImageCacheControl lets a browser keep an original for good: its ref names its bytes.
const OriginalImageCacheControl = "private, max-age=31536000, immutable"

// ServedImageTypes are the image types the daemon serves an original as; any
// other content, SVG included, could run script when opened on the platform's origin.
var ServedImageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

func OriginalRef(data []byte, index int) string {
	return RefTo(ImageDigest(data), index)
}

// RefTo is OriginalRef for an image whose digest is already in hand.
func RefTo(digest string, index int) string {
	return digest + "-" + strconv.Itoa(index)
}

func ImageDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// OriginalRefDigest is the ImageDigest a valid ref names.
func OriginalRefDigest(ref string) string {
	digest, _, _ := strings.Cut(ref, "-")
	return digest
}

func ServedImageType(data []byte) (string, bool) {
	mime := http.DetectContentType(data)
	return mime, slices.Contains(ServedImageTypes, mime)
}

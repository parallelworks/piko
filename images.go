package code

import (
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/internal/clipimage"
)

func imagePreviews(images []ImageAttachment) []serverapi.ImageContent {
	var previews []serverapi.ImageContent
	for _, img := range images {
		if len(img.Data) > maxRefImageReadBytes {
			continue
		}
		data, err := clipimage.Fit(img.Data, 256<<10, 640)
		if err == nil {
			previews = append(previews, serverapi.ImageContent{Mime: http.DetectContentType(data), Data: data})
		}
	}
	return previews
}

func contentImagePreviews(content any) []serverapi.ImageContent {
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
	var images []ImageAttachment
	for _, url := range urls {
		header, encoded, ok := strings.Cut(url, ",")
		if !ok || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") || len(encoded) > base64.StdEncoding.EncodedLen(maxRefImageReadBytes) {
			continue
		}
		if data, err := base64.StdEncoding.DecodeString(encoded); err == nil {
			images = append(images, ImageAttachment{Mime: strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64"), Data: data})
		}
	}
	return imagePreviews(images)
}

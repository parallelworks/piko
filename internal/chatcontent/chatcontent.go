// Package chatcontent reads the content of a chat message, which is a plain string, a []Part, or the []any of maps that a []Part becomes when its session is reloaded from JSONL.
package chatcontent

import "strings"

// Part is one element of a multimodal message content array, in
// OpenAI-compatible form.
type Part struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// ImageURL is where a Part's image is, often a data: URL holding the image itself.
type ImageURL struct {
	URL string `json:"url"`
}

// Text is the content's text parts, concatenated.
func Text(content any) string {
	return strings.Join(TextParts(content), "")
}

// TextParts returns the content's text segments, one per part; a plain string is one segment.
func TextParts(content any) []string {
	switch v := content.(type) {
	case string:
		return []string{v}
	case []Part:
		var out []string
		for _, p := range v {
			if p.Type == "text" {
				out = append(out, p.Text)
			}
		}
		return out
	case []any:
		var out []string
		for _, part := range v {
			pm, ok := part.(map[string]any)
			if !ok || pm["type"] != "text" {
				continue
			}
			if s, ok := pm["text"].(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// HasImage reports whether the content has an image part, even one without a URL.
func HasImage(content any) bool {
	switch v := content.(type) {
	case []Part:
		for _, p := range v {
			if p.Type == "image_url" {
				return true
			}
		}
	case []any:
		for _, part := range v {
			if pm, ok := part.(map[string]any); ok && pm["type"] == "image_url" {
				return true
			}
		}
	}
	return false
}

// EachPart calls onText or onImageURL for each text and image part, in order. A plain string has no parts, so it calls neither.
func EachPart(content any, onText func(string), onImageURL func(string)) {
	switch v := content.(type) {
	case []Part:
		for _, p := range v {
			switch p.Type {
			case "text":
				onText(p.Text)
			case "image_url":
				if p.ImageURL != nil {
					onImageURL(p.ImageURL.URL)
				}
			}
		}
	case []any:
		for _, raw := range v {
			p, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch p["type"] {
			case "text":
				if text, ok := p["text"].(string); ok {
					onText(text)
				}
			case "image_url":
				if img, ok := p["image_url"].(map[string]any); ok {
					if url, ok := img["url"].(string); ok {
						onImageURL(url)
					}
				}
			}
		}
	}
}

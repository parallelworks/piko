package chatcontent

import (
	"encoding/json"
	"slices"
	"testing"
)

var mixedParts = []Part{
	{Type: "text", Text: "a <b> & é"},
	{Type: "image_url", ImageURL: &ImageURL{URL: "data:image/png;base64,x"}},
	{Type: "text"},
	{Type: "image_url"},
	{Type: "unknown", Text: "u"},
}

// Models are sent this JSON, and saved sessions hold it.
const mixedJSON = `[{"type":"text","text":"a \u003cb\u003e \u0026 é"},{"type":"image_url","image_url":{"url":"data:image/png;base64,x"}},{"type":"text"},{"type":"image_url"},{"type":"unknown","text":"u"}]`

func TestPartJSON(t *testing.T) {
	got, err := json.Marshal(mixedParts)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != mixedJSON {
		t.Errorf("JSON = %s, want %s", got, mixedJSON)
	}
}

func TestReadsEveryShape(t *testing.T) {
	var reloaded any
	if err := json.Unmarshal([]byte(mixedJSON), &reloaded); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		content any
		text    string
		parts   []string
		image   bool
		each    []string
	}{
		{"string", "plain", "plain", []string{"plain"}, false, nil},
		{"empty string", "", "", []string{""}, false, nil},
		{"parts", mixedParts, "a <b> & é", []string{"a <b> & é", ""}, true, []string{"text:a <b> & é", "image:data:image/png;base64,x", "text:"}},
		// The JSON leaves out an empty text, so that part has none once reloaded.
		{"reloaded", reloaded, "a <b> & é", []string{"a <b> & é"}, true, []string{"text:a <b> & é", "image:data:image/png;base64,x"}},
		{"several texts", []Part{{Type: "text", Text: "a"}, {Type: "image_url", ImageURL: &ImageURL{URL: "u"}}, {Type: "text", Text: "b"}}, "ab", []string{"a", "b"}, true, []string{"text:a", "image:u", "text:b"}},
		{"several texts, reloaded", []any{
			map[string]any{"type": "text", "text": "a"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "u"}},
			map[string]any{"type": "text", "text": "b"},
		}, "ab", []string{"a", "b"}, true, []string{"text:a", "image:u", "text:b"}},
		{"malformed", []any{
			"not a map",
			map[string]any{"type": "text"},
			map[string]any{"type": "text", "text": 1},
			map[string]any{"text": "no type"},
			map[string]any{"type": "image_url", "image_url": "not a map"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": 1}},
			map[string]any{"type": "text", "text": "kept"},
		}, "kept", []string{"kept"}, true, []string{"text:kept"}},
		{"no parts", []Part{}, "", nil, false, nil},
		{"nil", nil, "", nil, false, nil},
		{"another type", 1, "", nil, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Text(tc.content); got != tc.text {
				t.Errorf("Text = %q, want %q", got, tc.text)
			}
			if got := TextParts(tc.content); !slices.Equal(got, tc.parts) {
				t.Errorf("TextParts = %q, want %q", got, tc.parts)
			}
			if got := HasImage(tc.content); got != tc.image {
				t.Errorf("HasImage = %v, want %v", got, tc.image)
			}
			var each []string
			EachPart(tc.content, func(s string) { each = append(each, "text:"+s) }, func(s string) { each = append(each, "image:"+s) })
			if !slices.Equal(each, tc.each) {
				t.Errorf("EachPart = %q, want %q", each, tc.each)
			}
		})
	}
}

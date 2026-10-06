package tui

import (
	"strings"
	"testing"
)

func BenchmarkRenderMarkdownWidths(b *testing.B) {
	body := strings.Repeat("A plan step with **specific work** and `go test ./...`.\n\n", 100)
	for _, tc := range []struct {
		name   string
		widths []int
	}{
		{name: "same", widths: []int{78, 78}},
		{name: "alternating", widths: []int{78, 76}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for _, width := range tc.widths {
				RenderMarkdown(body, width)
			}
			b.ReportAllocs()
			for b.Loop() {
				for _, width := range tc.widths {
					RenderMarkdown(body, width)
				}
			}
		})
	}
}

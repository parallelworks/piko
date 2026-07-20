package tui

import "testing"

// Rendered markdown is memoized per width so transcript reseeds don't re-run
// glamour over every assistant message.
func TestRenderMarkdownMemoized(t *testing.T) {
	cache, width := mdCache, mdCacheWidth
	t.Cleanup(func() { mdCache, mdCacheWidth = cache, width })
	mdCache, mdCacheWidth = map[string]string{}, 0

	first := RenderMarkdown("# memo *test*", 60)
	if got := RenderMarkdown("# memo *test*", 60); got != first {
		t.Fatal("second render differs from the first")
	}
	// A poisoned entry proves the second call is served from the cache rather
	// than re-rendered into the same bytes.
	mdCache["# memo *test*"] = "from the cache"
	if got := RenderMarkdown("# memo *test*", 60); got != "from the cache" {
		t.Fatalf("render at the cached width = %q, want the cached value", got)
	}

	if got := RenderMarkdown("# memo *test*", 40); got == "from the cache" {
		t.Fatal("a new width served the previous width's render")
	}
	if mdCacheWidth != 40 {
		t.Fatal("width change did not rotate the cache")
	}
}

// The cache is bounded, so a long session cannot grow it unchecked.
func TestRenderMarkdownCacheBounded(t *testing.T) {
	cache, width, capacity := mdCache, mdCacheWidth, mdCacheCap
	t.Cleanup(func() { mdCache, mdCacheWidth, mdCacheCap = cache, width, capacity })
	mdCache, mdCacheWidth, mdCacheCap = map[string]string{}, 60, 2

	RenderMarkdown("one", 60)
	RenderMarkdown("two", 60)
	RenderMarkdown("three", 60)
	if len(mdCache) > mdCacheCap {
		t.Fatalf("cache holds %d entries, want at most %d", len(mdCache), mdCacheCap)
	}
}

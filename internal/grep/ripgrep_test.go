package grep

import (
	"slices"
	"testing"
)

func TestRipgrepRows(t *testing.T) {
	// An incomplete last file still contributes its complete records after a timeout.
	out := []byte(`{"type":"begin"}
{"type":"match","data":{"path":{"text":"a"},"line_number":1,"lines":{"text":"hit\r\nmore\n"}}}
{"type":"context","data":{"path":{"text":"a"},"line_number":3,"lines":{"text":"next\n"}}}
{"type":"end","data":{"path":{"text":"a"},"binary_offset":15}}
{"type":"begin"}
{"type":"match","data":{"path":{"bytes":"Yg=="},"line_number":5,"lines":{"bytes":"/wo="}}}
{"type":"match",`)
	want := []Row{
		{Path: "a", Number: 1, Sep: ':', Text: "hit"},
		{Path: "a", Number: 2, Sep: ':', Text: "more"},
		{Path: "a", Number: 3, Sep: '-', Text: "next"},
		{Path: "a", Sep: ':', Text: `binary file matches (found "\0" byte around offset 15)`},
		{},
		{Path: "b", Number: 5, Sep: ':', Text: "\uFFFD"},
	}
	if got := RipgrepRows(out, true); !slices.Equal(got, want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
}

func TestRipgrepCounts(t *testing.T) {
	out := []byte("a:b\x002\nnone\x000\ninvalid\x00oops\nb\nc\x00:5\npartial")
	want := []Count{{Path: "a:b", N: 2}, {Path: "b\nc", N: 5}}
	if got := RipgrepCounts(out); !slices.Equal(got, want) {
		t.Errorf("counts = %v, want %v", got, want)
	}
}

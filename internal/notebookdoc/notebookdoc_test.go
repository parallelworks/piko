package notebookdoc

import (
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"testing"
)

func decode(t *testing.T, data string) *Document {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(data), &fields); err != nil {
		t.Fatal(err)
	}
	return FromFields(fields)
}

func encode(t *testing.T, doc *Document) string {
	t.Helper()
	data, err := doc.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func apply(t *testing.T, doc *Document, edit Edit) EditResult {
	t.Helper()
	result, err := doc.Apply(edit)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestRoundTripPreservesUnknownFields(t *testing.T) {
	const input = `{
		"cells":[
			{"cell_type":"markdown","id":"intro","source":["# Title\n","body"],"attachments":{"img":{"image/png":"data"}}},
			{"cell_type":"code","id":"load","source":"load()","execution_count":3,"outputs":[{"output_type":"stream","text":["40 rows\n"],"custom":true}],"metadata":{"pw_comments":[]},"other":[1,null]}
		],
		"nbformat":4,"nbformat_minor":5,"metadata":{"kernelspec":{"name":"python3"}},"extra":{"nested":true}
	}`
	doc := decode(t, input)
	var want map[string]any
	if err := json.Unmarshal([]byte(input), &want); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		var got map[string]any
		data := encode(t, doc)
		if err := json.Unmarshal([]byte(data), &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("encoded document = %s, want %v", data, want)
		}
	}
	check()
	if got := Text(doc.Cells[0]["source"]); got != "# Title\nbody" {
		t.Errorf("multiline source = %q", got)
	}
	result := apply(t, doc, Edit{CellID: "load", NewSource: "load(10)"})
	if result != (EditResult{CellID: "load"}) {
		t.Errorf("replace result = %+v", result)
	}
	cell := want["cells"].([]any)[1].(map[string]any)
	cell["source"], cell["execution_count"], cell["outputs"] = "load(10)", nil, []any{}
	check()
}

func TestFromFieldsAndEncode(t *testing.T) {
	doc := decode(t, `{"cells":[null,7,{"source":"hello"}]}`)
	if got, want := encode(t, doc), "{\n \"cells\": [\n  {\n   \"source\": \"hello\"\n  }\n ]\n}\n"; got != want {
		t.Errorf("encoded document = %q, want %q", got, want)
	}
}

var generatedID = regexp.MustCompile(`^[0-9a-f]{8}$`)

func TestEditCells(t *testing.T) {
	doc := decode(t, `{"nbformat_minor":4,"cells":[{"id":"intro"},{"id":"load"}]}`)
	insert := apply(t, doc, Edit{Mode: "insert", CellID: "intro", CellType: "code", NewSource: "df.head()"})
	if !generatedID.MatchString(insert.CellID) || insert.IDsAssigned {
		t.Fatalf("insert result = %+v", insert)
	}
	want := Cell{"id": insert.CellID, "cell_type": "code", "source": "df.head()", "metadata": map[string]any{}, "outputs": []any{}, "execution_count": nil}
	if len(doc.Cells) != 3 || !reflect.DeepEqual(doc.Cells[1], want) {
		t.Fatalf("after insert: %v", doc.Cells)
	}
	apply(t, doc, Edit{Mode: "replace", CellID: insert.CellID, CellType: "markdown", NewSource: "# Preview"})
	deleted := apply(t, doc, Edit{Mode: "delete", CellID: "intro"})
	if deleted != (EditResult{CellID: "intro"}) {
		t.Errorf("delete result = %+v", deleted)
	}
	want = Cell{"id": insert.CellID, "cell_type": "markdown", "source": "# Preview", "metadata": map[string]any{}}
	if !reflect.DeepEqual(doc.Cells, []Cell{want, {"id": "load"}}) || doc.fields["nbformat_minor"] != float64(4) {
		t.Errorf("type change or delete altered unrelated fields: %s", encode(t, doc))
	}
}

func TestPositionalIDs(t *testing.T) {
	for _, tc := range []struct {
		mode, id                  string
		minor, wantMinor, shifted int
	}{
		{"insert", "", 4, 5, 2},
		{"delete", "first", 6, 6, 0},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			doc := decode(t, `{"cells":[{"id":"first"},{"id":"","source":"A"},{"source":"B"}]}`)
			doc.fields["nbformat_minor"] = float64(tc.minor)
			if got := doc.Cells[1].ID(1); got != "cell-1" {
				t.Fatalf("id = %q, want cell-1", got)
			}
			replaced := apply(t, doc, Edit{CellID: "cell-1", NewSource: "changed"})
			if replaced != (EditResult{CellID: "cell-1"}) || doc.Cells[1]["id"] != "" {
				t.Fatalf("replace assigned ids: %+v, %s", replaced, encode(t, doc))
			}
			result := apply(t, doc, Edit{Mode: tc.mode, CellID: tc.id, CellType: "markdown"})
			doc = decode(t, encode(t, doc))
			if !result.IDsAssigned || doc.fields["nbformat_minor"] != float64(tc.wantMinor) || doc.Cells[tc.shifted]["source"] != "changed" {
				t.Fatalf("after %s: %+v, %s", tc.mode, result, encode(t, doc))
			}
			for _, cell := range doc.Cells[tc.shifted:] {
				if !generatedID.MatchString(cell.ID(0)) {
					t.Errorf("missing generated id: %v", cell)
				}
			}
			before := encode(t, doc)
			_, err := doc.Apply(Edit{CellID: "cell-1", NewSource: "stale"})
			if !errors.Is(err, ErrCellNotFound) || encode(t, doc) != before {
				t.Errorf("stale positional edit: %v, %s", err, encode(t, doc))
			}
		})
	}
}

func TestOutputText(t *testing.T) {
	for _, tc := range []struct{ output, want string }{
		{`{"output_type":"stream","text":["a\n",null,"b"]}`, "a\nb"},
		{`{"output_type":"error","traceback":["\u001b[31mred\u001b[0m","line 2"]}`, "red\nline 2\n"},
		{`{"output_type":"error","ename":"ValueError","evalue":"bad"}`, "ValueError: bad\n"},
		{`{"data":{"text/plain":"10\n\n","text/html":"ignored"}}`, "10\n"},
		{`{"data":{"image/png":"binary"}}`, "[image/png output]\n"},
	} {
		var output map[string]any
		if err := json.Unmarshal([]byte(tc.output), &output); err != nil {
			t.Fatal(err)
		}
		if got := OutputText(output); got != tc.want {
			t.Errorf("OutputText(%s) = %q, want %q", tc.output, got, tc.want)
		}
	}
}

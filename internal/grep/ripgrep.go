package grep

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// RipgrepCounts reads rg --count --with-filename --null: each file's path, a NUL, and how many lines matched.
func RipgrepCounts(out []byte) []Count {
	var counts []Count
	for len(out) > 0 {
		path, rest, ok := bytes.Cut(out, []byte{0})
		if !ok {
			break
		}
		count, after, _ := bytes.Cut(rest, []byte("\n"))
		if n, err := strconv.Atoi(string(bytes.TrimPrefix(count, []byte(":")))); err == nil && n > 0 {
			counts = append(counts, Count{Path: string(path), N: n})
		}
		out = after
	}
	return counts
}

// rgText is a path or lines in rg's JSON: UTF-8 text, or base64 bytes when they aren't valid UTF-8.
type rgText struct {
	Text  *string `json:"text"`
	Bytes []byte  `json:"bytes"`
}

func (t rgText) String() string {
	if t.Text != nil {
		return *t.Text
	}
	return string(t.Bytes)
}

// RipgrepRows builds a content search's rows from rg --json.
func RipgrepRows(out []byte, separate bool) []Row {
	var rows, file []Row
	lastPath, lastLine := "", 0
	for line := range bytes.Lines(out) {
		var event struct {
			Type string `json:"type"`
			Data struct {
				Path         rgText `json:"path"`
				Lines        rgText `json:"lines"`
				LineNumber   int    `json:"line_number"`
				BinaryOffset *int   `json:"binary_offset"`
			} `json:"data"`
		}
		if !bytes.HasPrefix(line, []byte("{")) || json.Unmarshal(line, &event) != nil {
			continue
		}
		data := event.Data
		switch event.Type {
		case "begin":
			file = nil
		case "end":
			rows = append(rows, file...)
			// rg read a binary file it was given with each NUL as a line break, and says where the first was.
			if data.BinaryOffset != nil && len(file) > 0 {
				rows = append(rows, Row{Path: data.Path.String(), Sep: ':', Text: binaryMatchNote(*data.BinaryOffset)})
			}
			file = nil
		case "match", "context":
			path, n := data.Path.String(), data.LineNumber
			if separate && lastPath != "" && (path != lastPath || n > lastLine+1) {
				file = append(file, Row{})
			}
			match, sep := event.Type == "match", byte('-')
			if match {
				sep = ':'
			}
			text := strings.TrimSuffix(data.Lines.String(), "\n")
			// A multiline match covers several lines, each shown on its own.
			parts := strings.Split(text, "\n")
			for i, part := range parts {
				file = append(file, Row{Path: path, Number: n + i, Sep: sep, Text: lineText([]byte(part), match)})
			}
			lastPath, lastLine = path, n+len(parts)-1
		}
	}
	// A search cut off at its deadline ends mid-file.
	return append(rows, file...)
}

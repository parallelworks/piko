package notebookdoc

import (
	"fmt"
	"regexp"
	"strings"
)

// Text joins nbformat's "multiline string", which may be a string or a list of lines.
func Text(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var b strings.Builder
		for _, line := range t {
			if s, ok := line.(string); ok {
				b.WriteString(s)
			}
		}
		return b.String()
	}
	return ""
}

// OutputText renders one nbformat output (or iopub content of the same shape) as text.
func OutputText(out map[string]any) string {
	switch out["output_type"] {
	case "stream":
		return Text(out["text"])
	case "error":
		return ErrorText(out)
	default:
		data, _ := out["data"].(map[string]any)
		if text := Text(data["text/plain"]); text != "" {
			return strings.TrimRight(text, "\n") + "\n"
		}
		for mime := range data {
			return fmt.Sprintf("[%s output]\n", mime)
		}
	}
	return ""
}

var ansiCodes = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func ErrorText(out map[string]any) string {
	var lines []string
	if tb, ok := out["traceback"].([]any); ok {
		for _, l := range tb {
			if s, ok := l.(string); ok {
				lines = append(lines, ansiCodes.ReplaceAllString(s, ""))
			}
		}
	}
	if len(lines) == 0 {
		lines = append(lines, fmt.Sprintf("%v: %v", out["ename"], out["evalue"]))
	}
	return strings.Join(lines, "\n") + "\n"
}

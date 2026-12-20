package tui

import (
	"strings"
)

// maxAtRows caps how many rows the @ picker shows at once.
const maxAtRows = 8

// atQuery returns the @file token being typed: the trailing whitespace-delimited
// word when it starts with "@", or ok=false. Keying off the whole word (not the
// last "@") means a "@" inside the token — e.g. a directory named "cache@2" —
// doesn't defeat detection.
func atQuery(input string) (string, bool) {
	word := input[strings.LastIndexAny(input, " \t\n")+1:]
	if !strings.HasPrefix(word, "@") {
		return "", false
	}
	return word[1:], true
}

// shellPathQuery returns a shell command's trailing word when it holds a /, as a path being typed does.
func shellPathQuery(input string) (string, bool) {
	word := input[strings.LastIndexAny(input, " \t\n")+1:]
	return word, strings.Contains(word, "/")
}

// shellPathMatches lists what a shell path could name; a relative one asks as ./ so the daemon lists its directory rather than searching the workspace.
func shellPathMatches(r AgentRunner, path string) []string {
	if strings.HasPrefix(path, "/") || strings.HasPrefix(path, "~") {
		return r.SearchFiles(path)
	}
	matches := r.SearchFiles("./" + path)
	for i, m := range matches {
		matches[i] = strings.TrimPrefix(m, "./")
	}
	return matches
}

// renderAtPickerList renders the @ picker: live subagents first, then file
// matches, windowed and hinted via the shared picker.
func renderAtPickerList(mentions []mentionTarget, files []string, p *picker, width int) string {
	return typeaheadRows(len(mentions)+len(files), p, maxAtRows, width, func(itemIdx int, selected bool) string {
		if itemIdx < len(mentions) {
			return renderMentionRow(mentions[itemIdx], selected)
		}
		style := typeaheadStyle(selected, "6")
		return typeaheadMarker(selected, style) + style.Render(files[itemIdx-len(mentions)])
	})
}

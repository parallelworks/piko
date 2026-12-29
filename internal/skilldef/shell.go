package skilldef

import "strings"

// DeclaresShell reports whether a body contains the tokens of a shell
// placeholder; MapShell makes the same check before it looks for one, so it can
// false-positive on prose containing the tokens but never miss a placeholder.
// That holds for the body as given: filling in arguments can complete one.
func DeclaresShell(body string) bool {
	return strings.Contains(body, "!`") || strings.Contains(body, "```!")
}

// MapShell replaces each shell placeholder, inline !`cmd` or a ```! fenced block, with what replace returns for its command. It makes one pass from left to right and never scans what replace returned.
func MapShell(body string, replace func(command string) string) string {
	return mapShell(body, func(text string) string { return text }, func(_, command, _ string) string { return replace(command) })
}

// mapLeadingShell is MapShell for only the placeholder that body starts with. What was filled into its command can end it early, which leaves the rest as text, or break an inline one's line, which leaves it unrun.
func mapLeadingShell(body string, replace func(command string) string) string {
	leading := true
	return mapShell(body, func(text string) string {
		leading = leading && text == ""
		return text
	}, func(open, command, end string) string {
		if !leading {
			return open + command + end
		}
		leading = false
		return replace(command)
	})
}

// mapShell is MapShell with replace given what opens and ends each placeholder too, and with text replacing what lies around them.
func mapShell(body string, text func(string) string, replace func(open, command, end string) string) string {
	if !DeclaresShell(body) {
		return text(body)
	}
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "```!" {
			var cmds []string
			j := i + 1
			for ; j < len(lines); j++ {
				if strings.TrimSpace(lines[j]) == "```" {
					break
				}
				cmds = append(cmds, lines[j])
			}
			if j == len(lines) {
				// No closing fence: keep the block literal instead of executing unfenced prose.
				out = append(out, text(strings.Join(lines[i:], "\n")))
				break
			}
			end := lines[j]
			if len(cmds) > 0 {
				end = "\n" + end
			}
			out = append(out, replace(lines[i]+"\n", strings.Join(cmds, "\n"), end))
			i = j
			continue
		}
		out = append(out, mapInlineShell(lines[i], text, replace))
	}
	return strings.Join(out, "\n")
}

// mapInlineShell replaces every !`command` placeholder on a line; the
// ! counts only at line start or after whitespace, so KEY=!`cmd` stays literal.
func mapInlineShell(line string, text func(string) string, replace func(open, command, end string) string) string {
	var b strings.Builder
	from := 0
	for i := 0; i < len(line); i++ {
		if line[i] == '!' && i+1 < len(line) && line[i+1] == '`' &&
			(i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			if end := strings.IndexByte(line[i+2:], '`'); end >= 0 {
				b.WriteString(text(line[from:i]))
				b.WriteString(replace("!`", line[i+2:i+2+end], "`"))
				i += 2 + end
				from = i + 1
			}
		}
	}
	b.WriteString(text(line[from:]))
	return b.String()
}

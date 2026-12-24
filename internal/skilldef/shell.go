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
	if !DeclaresShell(body) {
		return body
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
				out = append(out, lines[i:]...)
				break
			}
			out = append(out, replace(strings.Join(cmds, "\n")))
			i = j
			continue
		}
		out = append(out, mapInlineShell(lines[i], replace))
	}
	return strings.Join(out, "\n")
}

// mapInlineShell replaces every !`command` placeholder on a line; the
// ! counts only at line start or after whitespace, so KEY=!`cmd` stays literal.
func mapInlineShell(line string, replace func(command string) string) string {
	var b strings.Builder
	for i := 0; i < len(line); {
		if line[i] == '!' && i+1 < len(line) && line[i+1] == '`' &&
			(i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			if end := strings.IndexByte(line[i+2:], '`'); end >= 0 {
				b.WriteString(replace(line[i+2 : i+2+end]))
				i += 2 + end + 1
				continue
			}
		}
		b.WriteByte(line[i])
		i++
	}
	return b.String()
}

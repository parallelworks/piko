package code

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/internal/paths"
)

// CustomCommand is a user-defined slash command loaded from a markdown file.
type CustomCommand struct {
	Name         string
	Description  string
	ArgumentHint string
	AllowedTools []string // applied as turn-scoped grants when trusted
	Body         string   // prompt template
	Path         string   // file path
	Source       SkillSource
	ContentHash  string // sha256 of the command file; trust is bound to it
}

type commandLocation struct {
	dir    string
	source SkillSource
}

// commandDirs returns the directories scanned for custom command files, in
// precedence order: project, then user, then a Claude Code drop-in fallback. The
// legacy ~/.config/pw/code/commands is migrated to the agents dir on first access;
// the older .pw/code/commands dirs stay readable as fallbacks.
func commandDirs(ctx context.Context, workspace string) []commandLocation {
	var dirs []commandLocation
	if workspace != "" {
		dirs = append(dirs, commandLocation{filepath.Join(workspace, ".agents", "commands"), SkillSourceProject})
		dirs = append(dirs, commandLocation{filepath.Join(workspace, ".pw", "code", "commands"), SkillSourceProject})
	}
	home, homeErr := os.UserHomeDir()
	if newDir, err := paths.ConfigPathFor("agents", "commands"); err == nil {
		if oldDir, derr := paths.ConfigPath("code", "commands"); derr == nil {
			_, _ = paths.MigrateDirContext(ctx, oldDir, newDir)
		}
		dirs = append(dirs, commandLocation{newDir, SkillSourceUser})
	}
	if homeErr == nil {
		dirs = append(dirs, commandLocation{filepath.Join(home, ".pw", "code", "commands"), SkillSourceUser})
		dirs = append(dirs, commandLocation{filepath.Join(home, ".claude", "commands"), SkillSourceUser})
	}
	return dirs
}

// LoadCustomCommands scans the command directories for `<name>.md` files and
// returns them keyed by name. Earlier directories (project) win over later ones.
// underWorkspace reports whether dir is the workspace or nested inside it, so the
// repo-controlled directories can be treated more strictly than user-level ones.
func underWorkspace(workspace, dir string) bool {
	if workspace == "" {
		return false
	}
	rel, err := filepath.Rel(workspace, dir)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

func LoadCustomCommands(ctx context.Context, workspace string) map[string]CustomCommand {
	cmds := map[string]CustomCommand{}
	for _, location := range commandDirs(ctx, workspace) {
		// Refuse a symlinked directory under the WORKSPACE only: os.ReadDir would
		// follow it, but the workspace-trust scan (WalkDir) does not, so following a
		// repo-controlled symlink here would load bodies the approval prompt never
		// showed. User-level dirs carry no such risk (never in any trust digest),
		// so a symlinked ~/.config dotfiles layout keeps working.
		if underWorkspace(workspace, location.dir) {
			if fi, err := os.Lstat(location.dir); err != nil || fi.Mode()&os.ModeSymlink != 0 {
				continue
			}
		}
		entries, err := os.ReadDir(location.dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			name := strings.TrimSuffix(e.Name(), ".md")
			// A name with control characters or whitespace can't be typed as
			// /name anyway, and would carry terminal escapes into the palette.
			if !validCommandName(name) {
				continue
			}
			if _, exists := cmds[name]; exists {
				continue
			}
			path := filepath.Join(location.dir, e.Name())
			// Regular files only, matching LoadAgentDefs and the trust digest: a
			// symlink to a device or FIFO would otherwise hang or OOM the read.
			if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
				continue
			}
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			cmd := parseCommandFile(name, string(data), path)
			cmd.Source = location.source
			cmd.ContentHash = fmt.Sprintf("%x", sha256.Sum256(data))
			cmds[name] = cmd
		}
	}
	return cmds
}

// validCommandName rejects filenames that are uninvocable as /name: any
// whitespace (the slash parser splits on it) or control character (would
// render terminal escapes in the palette). Invalid UTF-8 must fail too — a raw
// 0x9b byte decodes as U+FFFD and would slip past the rune checks.
func validCommandName(name string) bool {
	if name == "" || !utf8.ValidString(name) {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || (0x80 <= r && r <= 0x9f)
	})
}

func lenientListValue(val string, rest []string) []string {
	if val != "" {
		if inner, found := strings.CutPrefix(val, "["); found {
			if inner, closed := strings.CutSuffix(inner, "]"); closed {
				items := splitScalarList(inner)
				for i, item := range items {
					items[i] = strings.Trim(item, `"'`)
				}
				return items
			}
		}
		return splitScalarList(val)
	}
	var items []string
	for _, line := range rest {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		item, isItem := strings.CutPrefix(trimmed, "-")
		if !isItem {
			break
		}
		if value := strings.Trim(strings.TrimSpace(item), `"'`); value != "" {
			items = append(items, value)
		}
	}
	return items
}

func parseCommandFile(name, content, path string) CustomCommand {
	cmd := CustomCommand{Name: name, Path: path}
	frontmatter, body, ok := cutFrontmatter(content)
	if ok {
		lines := strings.Split(frontmatter, "\n")
		for i, line := range lines {
			// Indented lines are nested under another key, never top-level fields.
			if isIndentedLine(line) {
				continue
			}
			key, val, found := cutFrontmatterLine(line)
			if !found {
				continue
			}
			switch key {
			case "description":
				if val != "" {
					cmd.Description = sanitizeMetadataText(val)
				}
			case "argument-hint":
				cmd.ArgumentHint = sanitizeMetadataText(val)
			case "allowed-tools":
				cmd.AllowedTools = sanitizeMetadataList(lenientListValue(val, lines[i+1:]))
			}
		}
	}
	cmd.Body = strings.TrimSpace(body)
	if cmd.Description == "" {
		// Without a declared description fall back to the body's first line,
		// matching Claude Code.
		cmd.Description = firstBodyLine(cmd.Body)
	}
	if cmd.Description == "" {
		cmd.Description = "Custom command"
	}
	return cmd
}

// firstBodyLine returns the first non-blank line, sanitized and truncated for
// display — the body is untrusted and this line reaches the palette.
func firstBodyLine(body string) string {
	for line := range strings.SplitSeq(body, "\n") {
		if line = strings.TrimSpace(sanitizeMetadataText(line)); line != "" {
			return truncateRunes(line, 100)
		}
	}
	return ""
}

// ResolveCommandTemplate substitutes placeholders — $ARGUMENTS/$ARGS (full
// string), $ARGUMENTS[N]/$N (0-based, shell-quote-aware), $name (declared in
// argNames) — and reports whether an expanded placeholder consumed the full
// argument string. Indexed and named placeholders don't count: callers append
// the raw arguments so extra text is never silently dropped. An odd-length
// backslash run escapes the placeholder ("\$1" stays literal, "$100" is prose).
func ResolveCommandTemplate(body, args string, argNames []string) (out string, fullArgsConsumed bool) {
	out, fullArgsConsumed, _ = resolveCommandTemplate(body, args, argNames)
	return out, fullArgsConsumed
}

func validateCommandTemplateArgs(body, args string, argNames []string) error {
	if _, _, err := resolveCommandTemplate(body, args, argNames); err != nil {
		return err
	}
	return validateShellInjectionArgs(body, args, argNames)
}

// validateShellInjectionArgs rejects arguments that would break a shell block partway through.
func validateShellInjectionArgs(body, args string, argNames []string) error {
	var err error
	mapShellInjections(body, func(command string) string {
		if _, full, _ := resolveCommandTemplate(command, args, argNames); full && err == nil {
			_, err = parseCommandArgs(args)
		}
		return ""
	})
	return err
}

func resolveCommandTemplate(body, args string, argNames []string) (out string, fullArgsConsumed bool, err error) {
	nameIndex := make(map[string]int, len(argNames))
	for i, n := range argNames {
		nameIndex[n] = i
	}
	var fields []string
	parsed := false
	match := func(rest string, escaped bool) (string, int, bool, bool) {
		repl, n, full, ok := matchPlaceholder(rest, args, fields, nameIndex)
		if ok && !full && !escaped && !parsed {
			fields, err = parseCommandArgs(args)
			parsed = true
			return matchPlaceholder(rest, args, fields, nameIndex)
		}
		return repl, n, full, ok
	}
	var b strings.Builder
	for i := 0; i < len(body); {
		if body[i] == '\\' {
			k := 1
			for i+k < len(body) && body[i+k] == '\\' {
				k++
			}
			j := i + k
			if j < len(body) && body[j] == '$' {
				if repl, n, full, ok := match(body[j:], k%2 == 1); ok {
					if k%2 == 1 {
						// Odd run: drop the escaping backslash, keep the placeholder
						// literal; the args were not injected, so this never counts
						// as full consumption.
						b.WriteString(body[i : j-1])
						b.WriteString(body[j : j+n])
					} else {
						// Even run: no escape — keep the backslashes and expand.
						b.WriteString(body[i:j])
						b.WriteString(repl)
						fullArgsConsumed = fullArgsConsumed || full
					}
					i = j + n
					continue
				}
			}
			// Not an escaped placeholder: emit the backslashes verbatim.
			b.WriteString(body[i:j])
			i = j
			continue
		}
		if body[i] == '$' {
			if repl, n, full, ok := match(body[i:], false); ok {
				b.WriteString(repl)
				fullArgsConsumed = fullArgsConsumed || full
				i += n
				continue
			}
		}
		b.WriteByte(body[i])
		i++
	}
	return b.String(), fullArgsConsumed, err
}

// matchPlaceholder matches one placeholder at the start of rest (which begins
// with '$'), returning its replacement, byte length, and whether it expands
// the full argument string. Per Claude Code, an indexed placeholder whose
// argument wasn't provided stays literal; a declared named one becomes empty.
func matchPlaceholder(rest, args string, fields []string, nameIndex map[string]int) (repl string, n int, full, ok bool) {
	if idxRest, found := strings.CutPrefix(rest, "$ARGUMENTS["); found {
		end := strings.IndexByte(idxRest, ']')
		if end > 0 && isAllDigits(idxRest[:end]) {
			n := len("$ARGUMENTS[") + end + 1
			// An Atoi error means digits that overflow int, past any real argument list.
			if idx, err := strconv.Atoi(idxRest[:end]); err == nil && idx < len(fields) {
				return fields[idx], n, false, true
			}
			return rest[:n], n, false, true
		}
		// Not a digit index; fall through so a bare $ARGUMENTS still matches.
	}
	if strings.HasPrefix(rest, "$ARGUMENTS") {
		return args, len("$ARGUMENTS"), true, true
	}
	if strings.HasPrefix(rest, "$ARGS") {
		return args, len("$ARGS"), true, true
	}
	// $N single digit, but not part of a longer number ("$100" is prose).
	if len(rest) >= 2 && rest[1] >= '0' && rest[1] <= '9' &&
		(len(rest) < 3 || rest[2] < '0' || rest[2] > '9') {
		if idx := int(rest[1] - '0'); idx < len(fields) {
			return fields[idx], 2, false, true
		}
		return rest[:2], 2, false, true
	}
	// $name for a declared argument; a declared name with no matching argument
	// expands to empty, matching Claude Code (undeclared names stay literal).
	if len(rest) >= 2 && isIdentStart(rest[1]) {
		k := 2
		for k < len(rest) && isIdentChar(rest[k]) {
			k++
		}
		if idx, has := nameIndex[rest[1:k]]; has {
			if idx < len(fields) {
				return fields[idx], k, false, true
			}
			return "", k, false, true
		}
	}
	return "", 0, false, false
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentChar(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// parseCommandArgs applies shell word grouping without performing expansion:
// whitespace separates words, quotes group them, and backslash escapes the
// next character outside single quotes.
func parseCommandArgs(s string) ([]string, error) {
	var fields []string
	var cur strings.Builder
	inSingle, inDouble, escaped, has := false, false, false, false
	flush := func() {
		if has {
			fields = append(fields, cur.String())
			cur.Reset()
			has = false
		}
	}
	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
			has = true
		case inSingle:
			if r == '\'' {
				inSingle = false
			} else {
				cur.WriteRune(r)
			}
		case inDouble:
			switch r {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			default:
				cur.WriteRune(r)
			}
		case r == '\\':
			escaped = true
		case r == '\'':
			inSingle, has = true, true
		case r == '"':
			inDouble, has = true, true
		case unicode.IsSpace(r):
			flush()
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if escaped {
		return nil, problems.ArgumentsInvalid.New("trailing backslash in arguments")
	}
	if inSingle {
		return nil, problems.ArgumentsInvalid.New("unterminated single quote in arguments")
	}
	if inDouble {
		return nil, problems.ArgumentsInvalid.New("unterminated double quote in arguments")
	}
	flush()
	return fields, nil
}

package skilldef

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/parallelworks/foundation/xdg"
	"github.com/parallelworks/piko/internal/skillmeta"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/settings"
)

// Command is a user-defined slash command loaded from a markdown file.
type Command struct {
	Name         string
	Description  string
	ArgumentHint string
	AllowedTools []string // applied as turn-scoped grants when trusted
	Body         string   // prompt template
	Path         string   // file path
	Source       Source
	ContentHash  string // sha256 of the command file; trust is bound to it
}

// ResolveCommandPrompt is the prompt that runs the custom command with args.
func ResolveCommandPrompt(c Command, args string) string {
	return resolveBody(c.Body, args, nil)
}

type commandLocation struct {
	dir    string
	source Source
}

// commandDirs returns the directories scanned for custom command files, in
// precedence order: project, then user, then a Claude Code drop-in fallback.
func commandDirs(workspace string) []commandLocation {
	var dirs []commandLocation
	if workspace != "" {
		dirs = append(dirs, commandLocation{filepath.Join(workspace, ".agents", "commands"), SourceProject})
		dirs = append(dirs, commandLocation{filepath.Join(workspace, ".pw", "code", "commands"), SourceProject})
	}
	if dir, err := xdg.New("agents").ConfigPath("commands"); err == nil {
		dirs = append(dirs, commandLocation{dir, SourceUser})
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, commandLocation{filepath.Join(home, ".claude", "commands"), SourceUser})
	}
	return dirs
}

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

// LoadCommands scans the command directories for `<name>.md` files and
// returns them keyed by name. Earlier directories (project) win over later ones.
func LoadCommands(workspace string) map[string]Command {
	return LoadCommandsFrom(settings.DefinitionsIn(workspace))
}

// LoadCommandsFrom is LoadCommands with a workspace's commands taken from defs.
func LoadCommandsFrom(defs settings.Definitions) map[string]Command {
	cmds := map[string]Command{}
	for _, location := range commandDirs(defs.Workspace) {
		// Refuse a symlinked directory under the WORKSPACE only: os.ReadDir would
		// follow it, but the workspace-trust scan (WalkDir) does not, so following a
		// repo-controlled symlink here would load bodies the approval prompt never
		// showed. User-level dirs carry no such risk (never in any trust digest),
		// so a symlinked ~/.config dotfiles layout keeps working.
		if underWorkspace(defs.Workspace, location.dir) {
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
			// Regular files only, matching agentdef.Load and the trust digest: a
			// symlink to a device or FIFO would otherwise hang or OOM the read.
			if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
				continue
			}
			read := os.ReadFile
			if location.source == SourceProject {
				read = settings.ReadDefinition
			}
			data, err := read(path)
			if err != nil || location.source == SourceProject && !defs.Hold(path, data) {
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
				items, _ := skillmeta.SplitScalarList(inner)
				for i, item := range items {
					items[i] = strings.Trim(item, `"'`)
				}
				return items
			}
		}
		items, _ := skillmeta.SplitScalarList(val)
		return items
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

func parseCommandFile(name, content, path string) Command {
	cmd := Command{Name: name, Path: path}
	frontmatter, body, ok := cutFrontmatter(content)
	if ok {
		lines := strings.Split(frontmatter, "\n")
		for i, line := range lines {
			key, val, found := skillmeta.CutField(line)
			if !found {
				continue
			}
			switch key {
			case "description":
				if val != "" {
					cmd.Description = textutil.SanitizeMetadata(val)
				}
			case "argument-hint":
				cmd.ArgumentHint = textutil.SanitizeMetadata(val)
			case "allowed-tools":
				cmd.AllowedTools = textutil.SanitizeMetadataList(lenientListValue(val, lines[i+1:]))
			}
		}
	}
	cmd.Body = strings.TrimSpace(body)
	if cmd.Description == "" {
		// Without a declared description fall back to the body's first line.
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
		if line = strings.TrimSpace(textutil.SanitizeMetadata(line)); line != "" {
			return textutil.Ellipsize(line, 100)
		}
	}
	return ""
}

package code

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/core/internal/paths"
)

// CustomCommand is a user-defined slash command loaded from a markdown file.
type CustomCommand struct {
	Name         string
	Description  string
	ArgumentHint string
	Body         string // prompt template
	Source       string // file path
}

// commandDirs returns the directories scanned for custom command files, in
// precedence order (project, then user, then a Claude Code fallback). The legacy
// ~/.pw/code/commands is migrated on first access and kept as a read fallback.
func commandDirs(workspace string) []string {
	var dirs []string
	if workspace != "" {
		dirs = append(dirs, filepath.Join(workspace, ".pw", "code", "commands"))
	}
	home, homeErr := os.UserHomeDir()
	if newDir, err := paths.ConfigFile("code", "commands"); err == nil {
		if homeErr == nil {
			_, _ = paths.MigrateDir(filepath.Join(home, ".pw", "code", "commands"), newDir)
		}
		dirs = append(dirs, newDir)
	}
	if homeErr == nil {
		dirs = append(dirs, filepath.Join(home, ".pw", "code", "commands"))
		dirs = append(dirs, filepath.Join(home, ".claude", "commands"))
	}
	return dirs
}

// LoadCustomCommands scans the command directories for `<name>.md` files and
// returns them keyed by name. Earlier directories (project) win over later ones.
func LoadCustomCommands(workspace string) map[string]CustomCommand {
	cmds := map[string]CustomCommand{}
	for _, dir := range commandDirs(workspace) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			name := strings.TrimSuffix(e.Name(), ".md")
			if _, exists := cmds[name]; exists {
				continue
			}
			path := filepath.Join(dir, e.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			cmds[name] = parseCommandFile(name, string(data), path)
		}
	}
	return cmds
}

func parseCommandFile(name, content, source string) CustomCommand {
	cmd := CustomCommand{Name: name, Source: source, Description: "Custom command"}
	body := content
	if rest, ok := strings.CutPrefix(content, "---\n"); ok {
		if end := strings.Index(rest, "\n---"); end >= 0 {
			frontmatter := rest[:end]
			body = strings.TrimPrefix(rest[end+len("\n---"):], "\n")
			for _, line := range strings.Split(frontmatter, "\n") {
				key, val, found := strings.Cut(line, ":")
				if !found {
					continue
				}
				val = strings.Trim(strings.TrimSpace(val), `"'`)
				switch strings.TrimSpace(key) {
				case "description":
					if val != "" {
						cmd.Description = val
					}
				case "argument-hint":
					cmd.ArgumentHint = val
				}
			}
		}
	}
	cmd.Body = strings.TrimSpace(body)
	return cmd
}

// ResolveCommandTemplate substitutes argument placeholders in a command body:
// $ARGUMENTS / $ARGS expand to all args, $1..$9 to positional args.
func ResolveCommandTemplate(body, args string) string {
	out := strings.ReplaceAll(body, "$ARGUMENTS", args)
	out = strings.ReplaceAll(out, "$ARGS", args)
	fields := strings.Fields(args)
	for i := 9; i >= 1; i-- {
		val := ""
		if i <= len(fields) {
			val = fields[i-1]
		}
		out = strings.ReplaceAll(out, fmt.Sprintf("$%d", i), val)
	}
	return out
}

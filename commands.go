package code

import (
	"context"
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
// precedence order: project, then user. The legacy ~/.config/pw/code/commands
// is migrated to the agents dir on first access; the older .pw/code/commands
// dirs stay readable as fallbacks.
func commandDirs(ctx context.Context, workspace string) []string {
	var dirs []string
	if workspace != "" {
		dirs = append(dirs, filepath.Join(workspace, ".agents", "commands"))
		dirs = append(dirs, filepath.Join(workspace, ".pw", "code", "commands"))
	}
	home, homeErr := os.UserHomeDir()
	if newDir, err := paths.ConfigFileFor("agents", "commands"); err == nil {
		if oldDir, derr := paths.ConfigFile("code", "commands"); derr == nil {
			_, _ = paths.MigrateDirContext(ctx, oldDir, newDir)
		}
		dirs = append(dirs, newDir)
	}
	if homeErr == nil {
		dirs = append(dirs, filepath.Join(home, ".pw", "code", "commands"))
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
	for _, dir := range commandDirs(ctx, workspace) {
		// Refuse a symlinked directory under the WORKSPACE only: os.ReadDir would
		// follow it, but the workspace-trust scan (WalkDir) does not, so following a
		// repo-controlled symlink here would load bodies the approval prompt never
		// showed. User-level dirs carry no such risk (never in any trust digest),
		// so a symlinked ~/.config dotfiles layout keeps working.
		if underWorkspace(workspace, dir) {
			if fi, err := os.Lstat(dir); err != nil || fi.Mode()&os.ModeSymlink != 0 {
				continue
			}
		}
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
			// Regular files only, matching LoadAgentDefs and the trust digest: a
			// symlink to a device or FIFO would otherwise hang or OOM the read.
			if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
				continue
			}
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
		if before, after, ok := strings.Cut(rest, "\n---"); ok {
			frontmatter := before
			body = strings.TrimPrefix(after, "\n")
			for line := range strings.SplitSeq(frontmatter, "\n") {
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

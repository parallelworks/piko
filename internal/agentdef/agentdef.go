// Package agentdef finds and parses user-defined subagent definitions and holds the built-in subagent types.
package agentdef

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/parallelworks/foundation/xdg"
	"github.com/parallelworks/piko/settings"
	"go.yaml.in/yaml/v3"
)

// Def is a user-defined subagent type loaded from a markdown file: the
// frontmatter narrows what the child may use, the body specializes its prompt.
type Def struct {
	Name           string
	Description    string
	Tools          []string // registry tool names the child is limited to; empty = all
	Disallowed     []string // registry tool names denied to the child; wins over Tools
	Model          string   // model override; empty = inherit
	PermissionMode string   // requested mode; clamped to never exceed the parent's
	Isolation      string   // "worktree" runs the child in a temporary git worktree
	MaxTurns       int      // agentic iteration cap; 0 = delegated default, negative = unlimited
	TimeoutMinutes int      // how long a turn may make no progress; 0 = default, negative = unlimited
	Background     bool     // always run detached, even when asked for an inline result
	Color          string   // switcher/task-list display color
	InitialPrompt  string   // auto-submitted first turn when run as the main session
	Prompt         string   // markdown body appended to the child's system prompt
	Skills         []string
	MCPServers     []MCPServer
	Source         string
}

type MCPServer struct {
	Name   string
	Config *settings.MCPServerConfig
	Err    string
}

func BuiltIn() map[string]Def {
	return map[string]Def{
		"default": {
			Name:        "default",
			Description: "General-purpose agent for complex research and multi-step implementation work.",
			Color:       "blue",
			Source:      "built-in",
		},
		"explore": {
			Name:        "explore",
			Description: "Fast, read-only agent for searching code and explaining the codebase.",
			// Read-only mode already denies writes and admits only non-mutating
			// shell, so withholding Bash would only cost the child `git show`.
			Disallowed:     []string{"WriteFile", "EditFile", "Task", "ExitPlanMode"},
			PermissionMode: "read-only",
			Color:          "cyan",
			Prompt:         "Search and read the codebase to answer the delegated question. Shell commands that only inspect state (git log/show/diff, gh view/list, go vet) are available and are the right way to answer questions about commits, history, and CI. Return concise findings with file paths and relevant symbols. Do not make edits.",
			Source:         "built-in",
		},
	}
}

func WithBuiltIn(custom map[string]Def) map[string]Def {
	defs := BuiltIn()
	maps.Copy(defs, custom)
	// "fork" names the builtin /subtask agent, which is resolved before agent
	// types are consulted: a definition by that name would be advertised and then
	// silently skipped at spawn, dropping every restriction it declares.
	delete(defs, "fork")
	return defs
}

type File struct {
	Path    string
	project bool
	Info    fs.FileInfo
}

// MaxEntriesPerRoot bounds the walk of one definitions folder, which runs at every turn start and spawn.
const MaxEntriesPerRoot = 1024

// Files lists the definition files in precedence order: project
// overlay, then user config — the ecosystem-standard locations only.
func Files(workspace string) (files []File, overflowed []string) {
	add := func(dir string, project bool) {
		found, ok := agentDefFilesIn(dir, project)
		if !ok {
			overflowed = append(overflowed, dir)
		}
		files = append(files, found...)
	}
	if workspace != "" {
		add(filepath.Join(workspace, ".agents", "agents"), true)
	}
	if dir, err := xdg.New("agents").ConfigPath("agents"); err == nil {
		add(dir, false)
	}
	return files, overflowed
}

// agentDefFilesIn returns nothing from a folder past the limit, as skills do, so what loads never depends on walk order.
func agentDefFilesIn(dir string, project bool) ([]File, bool) {
	var found []File
	entries := 0
	// Recursive: definitions may be organized into subfolders; identity
	// comes from the name field (or filename), never the path.
	_ = filepath.WalkDir(dir, func(path string, e os.DirEntry, walkErr error) error {
		if path != dir {
			if entries++; entries > MaxEntriesPerRoot {
				return filepath.SkipAll
			}
		}
		if walkErr == nil && !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			// Regular files only: a symlink to /dev/zero or a FIFO would hang or
			// OOM the read. os.Stat follows the link but never blocks; the trust
			// digest applies the identical gate so loader and digest stay in sync.
			if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
				found = append(found, File{Path: path, project: project, Info: fi})
			}
		}
		return nil
	})
	if entries > MaxEntriesPerRoot {
		return nil, false
	}
	return found, true
}

type Source struct {
	Path   string
	digest string
	Text   string
}

// Key names this exact content at this path, so approving it approves nothing else.
func (s Source) Key() string { return s.Path + "\x00" + s.digest }

type Scan struct {
	Defs       map[string]Def    // by name; earlier files (project) win over later ones
	Project    map[string]Source // the project file behind each project definition
	Broken     []Source
	Overflowed []string
}

func Read(files []File, overflowed []string) Scan {
	scan := Scan{Defs: map[string]Def{}, Project: map[string]Source{}, Overflowed: overflowed}
	for _, f := range files {
		read := os.ReadFile
		if f.project {
			read = settings.ReadDefinition
		}
		data, err := read(f.Path)
		if err != nil {
			continue
		}
		src := Source{Path: f.Path, digest: fmt.Sprintf("%x", sha256.Sum256(data)), Text: string(data)}
		def, ok := parseAgentDefFile(strings.TrimSuffix(filepath.Base(f.Path), ".md"), src.Text, f.Path)
		if !ok {
			scan.Broken = append(scan.Broken, src)
			continue
		}
		if _, exists := scan.Defs[def.Name]; exists {
			continue
		}
		scan.Defs[def.Name] = def
		if f.project {
			scan.Project[def.Name] = src
		}
	}
	return scan
}

func BrokenWarning(path string) string {
	return "Warning: ignoring agent definition " + path + ": its frontmatter opens with --- but never closes, so the restrictions it declares cannot be read"
}

func OverflowedWarning(dir string) string {
	return fmt.Sprintf("Warning: ignoring every agent definition in %s: it holds more than %d files and folders, the most piko reads from one", dir, MaxEntriesPerRoot)
}

// Load reads the definitions by name, project ones winning; the session's catalog reports the files it skips.
func Load(workspace string) map[string]Def {
	return LoadFrom(settings.DefinitionsIn(workspace))
}

// LoadFrom is Load with a workspace's agents taken from defs.
func LoadFrom(defs settings.Definitions) map[string]Def {
	scan := Read(Files(defs.Workspace))
	maps.DeleteFunc(scan.Defs, func(name string, _ Def) bool {
		src, project := scan.Project[name]
		return project && !defs.Hold(src.Path, []byte(src.Text))
	})
	return scan.Defs
}

func DecodeMCPServerConfig(raw []byte) (*settings.MCPServerConfig, error) {
	var cfg settings.MCPServerConfig
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func MCPServerNames(def Def) []string {
	var names []string
	for _, srv := range def.MCPServers {
		if srv.Name != "" && srv.Err == "" {
			names = append(names, srv.Name)
		}
	}
	return names
}

func parseAgentMCPServersYAML(block string) []MCPServer {
	var items []any
	if err := yaml.Unmarshal([]byte(block), &items); err != nil {
		return []MCPServer{{Err: "invalid mcpServers YAML: " + err.Error()}}
	}
	out := make([]MCPServer, 0, len(items))
	for _, item := range items {
		switch v := item.(type) {
		case string:
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, MCPServer{Name: v})
			}
		case map[string]any:
			if len(v) != 1 {
				out = append(out, MCPServer{Err: "an inline mcpServers entry must have exactly one key, its server name"})
				continue
			}
			for name, cfgAny := range v {
				raw, err := json.Marshal(cfgAny)
				if err != nil {
					out = append(out, MCPServer{Name: name, Err: err.Error()})
					continue
				}
				cfg, err := DecodeMCPServerConfig(raw)
				if err != nil {
					out = append(out, MCPServer{Name: name, Err: "invalid config: " + err.Error()})
					continue
				}
				out = append(out, MCPServer{Name: name, Config: cfg})
			}
		default:
			out = append(out, MCPServer{Err: fmt.Sprintf("mcpServers entry %v must be a server name or an inline definition", item)})
		}
	}
	return out
}

// cutFrontmatterFence splits an opening `---` fence from the rest, tolerating
// trailing whitespace on the fence line as standard YAML-frontmatter parsers
// do. Missing it would treat a fenced file as prose and drop every restriction.
func cutFrontmatterFence(content string) (string, bool) {
	fence, rest, ok := strings.Cut(content, "\n")
	if !ok || strings.TrimRight(fence, " \t") != "---" {
		return "", false
	}
	return rest, true
}

// parseAgentDefFile parses one definition file. It reports false when the file
// opens frontmatter it never closes: the restrictions it declares are
// unreadable, and registering the def anyway would run it unrestricted.
func parseAgentDefFile(fallbackName, content, source string) (Def, bool) {
	def := Def{Name: fallbackName, Source: source}
	// CRLF frontmatter must parse too, and a leading UTF-8 BOM (Windows editors
	// emit one) must not hide the opening fence: silently treating either as
	// prose would run the agent with every declared restriction dropped.
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.TrimPrefix(content, "\ufeff")
	body := content
	if rest, ok := cutFrontmatterFence(content); ok {
		before, after, closed := strings.Cut(rest, "\n---")
		if !closed {
			return Def{}, false
		}
		body = strings.TrimPrefix(after, "\n")
		appendNames := func(dst *[]string, val string) {
			// A YAML flow sequence — `tools: [ReadFile, Bash]` — must not
			// become the bogus names "[ReadFile" and "Bash]", which on the
			// deny list would silently leave those tools registered.
			if inner, ok := strings.CutPrefix(val, "["); ok {
				val = strings.TrimSuffix(inner, "]")
			}
			for t := range strings.SplitSeq(val, ",") {
				if t = strings.Trim(strings.TrimSpace(t), `"'`); t != "" {
					*dst = append(*dst, t)
				}
			}
		}
		// A key with no inline value may introduce a YAML block sequence;
		// its `- item` lines feed the pending list until a non-item line.
		var pendingList *[]string
		var mcpBlock *strings.Builder
		flushMCPBlock := func() {
			if mcpBlock != nil {
				def.MCPServers = append(def.MCPServers, parseAgentMCPServersYAML(mcpBlock.String())...)
				mcpBlock = nil
			}
		}
		for line := range strings.SplitSeq(before, "\n") {
			if mcpBlock != nil {
				trimmed := strings.TrimSpace(line)
				if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "- ") || line[0] == ' ' || line[0] == '\t' {
					mcpBlock.WriteString(line)
					mcpBlock.WriteByte('\n')
					continue
				}
				flushMCPBlock()
			}
			if pendingList != nil {
				trimmed := strings.TrimSpace(line)
				if item, ok := strings.CutPrefix(trimmed, "- "); ok {
					if item = strings.Trim(strings.TrimSpace(item), `"'`); item != "" {
						*pendingList = append(*pendingList, item)
					}
					continue
				}
				// A blank or comment line inside the sequence must not end
				// it: dropping the rest of a tools/disallowedTools list
				// silently widens the child's authority.
				if trimmed == "" || strings.HasPrefix(trimmed, "#") {
					continue
				}
				pendingList = nil
			}
			// Only a column-0 line is a top-level key. An indented line is a
			// block-scalar body or continuation (e.g. under `description: |`);
			// parsing it as a key would let its text overwrite model/tools/
			// permissionMode or arm a spurious list.
			if line != "" && (line[0] == ' ' || line[0] == '\t') {
				continue
			}
			key, val, found := strings.Cut(line, ":")
			if !found {
				continue
			}
			val = strings.Trim(strings.TrimSpace(val), `"'`)
			switch strings.TrimSpace(key) {
			case "name":
				if val != "" {
					def.Name = val
				}
			case "description":
				def.Description = val
			case "tools":
				appendNames(&def.Tools, val)
				if val == "" {
					pendingList = &def.Tools
				}
			case "disallowedTools":
				appendNames(&def.Disallowed, val)
				if val == "" {
					pendingList = &def.Disallowed
				}
			case "model":
				def.Model = val
			case "permissionMode", "permission-mode":
				def.PermissionMode = val
			case "isolation":
				def.Isolation = val
			case "maxTurns":
				if n, err := strconv.Atoi(val); err == nil && n != 0 {
					def.MaxTurns = n
				}
			case "timeoutMinutes":
				if n, err := strconv.Atoi(val); err == nil && n != 0 {
					def.TimeoutMinutes = n
				}
			case "background":
				def.Background = val == "true"
			case "color":
				def.Color = val
			case "initialPrompt":
				def.InitialPrompt = val
			case "skills":
				appendNames(&def.Skills, val)
				if val == "" {
					pendingList = &def.Skills
				}
			case "mcpServers":
				if val == "" {
					mcpBlock = &strings.Builder{}
					continue
				}
				var names []string
				appendNames(&names, val)
				for _, n := range names {
					def.MCPServers = append(def.MCPServers, MCPServer{Name: n})
				}
			}
		}
		flushMCPBlock()
	}
	def.Prompt = strings.TrimSpace(body)
	return def, true
}

package code

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/foundation/xdg"
	"gopkg.in/yaml.v3"
)

// AgentDef is a user-defined subagent type loaded from a markdown file: the
// frontmatter narrows what the child may use, the body specializes its prompt.
type AgentDef struct {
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
	MCPServers     []AgentMCPServer
	Source         string
}

type AgentMCPServer struct {
	Name   string
	Config *settings.MCPServerConfig
	Err    string
}

func builtInAgentDefs() map[string]AgentDef {
	return map[string]AgentDef{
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

func withBuiltInAgentDefs(custom map[string]AgentDef) map[string]AgentDef {
	defs := builtInAgentDefs()
	maps.Copy(defs, custom)
	// "fork" names the builtin /subtask agent, which is resolved before agent
	// types are consulted: a definition by that name would be advertised and then
	// silently skipped at spawn, dropping every restriction it declares.
	delete(defs, "fork")
	return defs
}

type agentDefFile struct {
	path    string
	project bool
	info    fs.FileInfo
}

// maxAgentDefEntriesPerRoot bounds the walk of one definitions folder, which runs at every turn start and spawn.
const maxAgentDefEntriesPerRoot = 1024

// agentDefFiles lists the definition files in precedence order: project
// overlay, then user config — the ecosystem-standard locations only.
func agentDefFiles(workspace string) (files []agentDefFile, overflowed []string) {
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
func agentDefFilesIn(dir string, project bool) ([]agentDefFile, bool) {
	var found []agentDefFile
	entries := 0
	// Recursive: definitions may be organized into subfolders; identity
	// comes from the name field (or filename), never the path.
	_ = filepath.WalkDir(dir, func(path string, e os.DirEntry, walkErr error) error {
		if path != dir {
			if entries++; entries > maxAgentDefEntriesPerRoot {
				return filepath.SkipAll
			}
		}
		if walkErr == nil && !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			// Regular files only: a symlink to /dev/zero or a FIFO would hang or
			// OOM the read. os.Stat follows the link but never blocks; the trust
			// digest applies the identical gate so loader and digest stay in sync.
			if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
				found = append(found, agentDefFile{path: path, project: project, info: fi})
			}
		}
		return nil
	})
	if entries > maxAgentDefEntriesPerRoot {
		return nil, false
	}
	return found, true
}

type agentDefSource struct {
	path   string
	digest string
	text   string
}

// key names this exact content at this path, so approving it approves nothing else.
func (s agentDefSource) key() string { return s.path + "\x00" + s.digest }

type agentDefScan struct {
	defs       map[string]AgentDef       // by name; earlier files (project) win over later ones
	project    map[string]agentDefSource // the project file behind each project definition
	broken     []agentDefSource
	overflowed []string
}

func readAgentDefs(files []agentDefFile, overflowed []string) agentDefScan {
	scan := agentDefScan{defs: map[string]AgentDef{}, project: map[string]agentDefSource{}, overflowed: overflowed}
	for _, f := range files {
		data, err := os.ReadFile(f.path)
		if err != nil {
			continue
		}
		src := agentDefSource{path: f.path, digest: fmt.Sprintf("%x", sha256.Sum256(data)), text: string(data)}
		def, ok := parseAgentDefFile(strings.TrimSuffix(filepath.Base(f.path), ".md"), src.text, f.path)
		if !ok {
			scan.broken = append(scan.broken, src)
			continue
		}
		if _, exists := scan.defs[def.Name]; exists {
			continue
		}
		scan.defs[def.Name] = def
		if f.project {
			scan.project[def.Name] = src
		}
	}
	return scan
}

func brokenAgentDefWarning(path string) string {
	return "Warning: ignoring agent definition " + path + ": its frontmatter opens with --- but never closes, so the restrictions it declares cannot be read"
}

func overflowedAgentDefsWarning(dir string) string {
	return fmt.Sprintf("Warning: ignoring every agent definition in %s: it holds more than %d files and folders, the most piko reads from one", dir, maxAgentDefEntriesPerRoot)
}

// LoadAgentDefs reads the definitions by name, project ones winning; the session's catalog reports the files it skips.
func LoadAgentDefs(workspace string) map[string]AgentDef {
	return readAgentDefs(agentDefFiles(workspace)).defs
}

// adhocAgentSource is the Source of a definition --agents passed.
const adhocAgentSource = "--agents"

// ParseAgentDefsJSON parses ad-hoc agent definitions passed on the command
// line (--agents), keyed by name, mirroring the frontmatter fields.
func ParseAgentDefsJSON(s string) (map[string]AgentDef, error) {
	var raw map[string]struct {
		// Name is accepted (the frontmatter has it) but ignored — the map key is
		// the identity. Present so DisallowUnknownFields rejects only keys that
		// actually carry a restriction, not this harmless one.
		Name            string            `json:"name"`
		Description     string            `json:"description"`
		Tools           []string          `json:"tools"`
		DisallowedTools []string          `json:"disallowedTools"`
		Model           string            `json:"model"`
		PermissionMode  string            `json:"permissionMode"`
		Isolation       string            `json:"isolation"`
		MaxTurns        int               `json:"maxTurns"`
		TimeoutMinutes  int               `json:"timeoutMinutes"`
		Background      bool              `json:"background"`
		Color           string            `json:"color"`
		InitialPrompt   string            `json:"initialPrompt"`
		Skills          []string          `json:"skills"`
		MCPServers      []json.RawMessage `json:"mcpServers"`
		Prompt          string            `json:"prompt"`
	}
	// Reject unknown keys rather than silently dropping them: a mistyped or
	// hyphenated alias like "permission-mode" (which the markdown parser accepts)
	// would otherwise vanish, and a definition written to be restricted would run
	// at the session's full authority with no error.
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return nil, jsonProblem(problems.AgentInvalid, "--agents JSON", err)
	}
	defs := make(map[string]AgentDef, len(raw))
	for name, d := range raw {
		servers, err := parseAgentMCPServersJSON(d.MCPServers)
		if err != nil {
			return nil, err
		}
		defs[name] = AgentDef{
			Name: name, Description: d.Description, Tools: d.Tools,
			Disallowed: d.DisallowedTools, Model: d.Model,
			PermissionMode: d.PermissionMode, Isolation: d.Isolation,
			MaxTurns: d.MaxTurns, TimeoutMinutes: d.TimeoutMinutes,
			Background: d.Background, Color: d.Color,
			InitialPrompt: d.InitialPrompt, Skills: d.Skills, MCPServers: servers,
			Prompt: d.Prompt, Source: adhocAgentSource,
		}
	}
	return defs, nil
}

func parseAgentMCPServersJSON(entries []json.RawMessage) ([]AgentMCPServer, error) {
	out := make([]AgentMCPServer, 0, len(entries))
	for _, raw := range entries {
		var name string
		if err := json.Unmarshal(raw, &name); err == nil {
			out = append(out, AgentMCPServer{Name: name})
			continue
		}
		var inline map[string]json.RawMessage
		if err := json.Unmarshal(raw, &inline); err != nil || len(inline) != 1 {
			return nil, invalid(problems.AgentInvalid, "--agents JSON: mcpServers entry %s must be a server name or a single-key object", string(raw))
		}
		for name, cfgRaw := range inline {
			cfg, err := decodeMCPServerConfig(cfgRaw)
			if err != nil {
				return nil, jsonProblem(problems.AgentInvalid, fmt.Sprintf("--agents JSON: mcpServers server %q", name), err)
			}
			out = append(out, AgentMCPServer{Name: name, Config: cfg})
		}
	}
	return out, nil
}

func decodeMCPServerConfig(raw []byte) (*settings.MCPServerConfig, error) {
	var cfg settings.MCPServerConfig
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func agentMCPServerNames(def AgentDef) []string {
	var names []string
	for _, srv := range def.MCPServers {
		if srv.Name != "" && srv.Err == "" {
			names = append(names, srv.Name)
		}
	}
	return names
}

func parseAgentMCPServersYAML(block string) []AgentMCPServer {
	var items []any
	if err := yaml.Unmarshal([]byte(block), &items); err != nil {
		return []AgentMCPServer{{Err: "invalid mcpServers YAML: " + err.Error()}}
	}
	out := make([]AgentMCPServer, 0, len(items))
	for _, item := range items {
		switch v := item.(type) {
		case string:
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, AgentMCPServer{Name: v})
			}
		case map[string]any:
			if len(v) != 1 {
				out = append(out, AgentMCPServer{Err: "an inline mcpServers entry must have exactly one key, its server name"})
				continue
			}
			for name, cfgAny := range v {
				raw, err := json.Marshal(cfgAny)
				if err != nil {
					out = append(out, AgentMCPServer{Name: name, Err: err.Error()})
					continue
				}
				cfg, err := decodeMCPServerConfig(raw)
				if err != nil {
					out = append(out, AgentMCPServer{Name: name, Err: "invalid config: " + err.Error()})
					continue
				}
				out = append(out, AgentMCPServer{Name: name, Config: cfg})
			}
		default:
			out = append(out, AgentMCPServer{Err: fmt.Sprintf("mcpServers entry %v must be a server name or an inline definition", item)})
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
func parseAgentDefFile(fallbackName, content, source string) (AgentDef, bool) {
	def := AgentDef{Name: fallbackName, Source: source}
	// CRLF frontmatter must parse too, and a leading UTF-8 BOM (Windows editors
	// emit one) must not hide the opening fence: silently treating either as
	// prose would run the agent with every declared restriction dropped.
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.TrimPrefix(content, "\ufeff")
	body := content
	if rest, ok := cutFrontmatterFence(content); ok {
		before, after, closed := strings.Cut(rest, "\n---")
		if !closed {
			return AgentDef{}, false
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
					def.MCPServers = append(def.MCPServers, AgentMCPServer{Name: n})
				}
			}
		}
		flushMCPBlock()
	}
	def.Prompt = strings.TrimSpace(body)
	return def, true
}

// jsonProblem describes a JSON decode failure of what in words; the decoder's
// own message stays the cause.
func jsonProblem(t *problem.Type, what string, err error) error {
	cause := errors.Join(errInvalidRequest, err)
	var syntax *json.SyntaxError
	var mismatch *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return t.Newf("%s is not valid JSON (byte %d)", what, syntax.Offset).WithCause(cause)
	case errors.As(err, &mismatch):
		return t.Newf("%s field %q must be %s, not %s", what, mismatch.Field, mismatch.Type, mismatch.Value).WithCause(cause)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return t.Newf("%s is empty or cut off", what).WithCause(cause)
	}
	// encoding/json has no type for a field DisallowUnknownFields rejects.
	if field, ok := strings.CutPrefix(fmt.Sprint(err), "json: unknown field "); ok {
		return t.Newf("%s has unknown field %s", what, field).WithCause(cause)
	}
	return t.Newf("%s could not be decoded", what).WithCause(cause)
}

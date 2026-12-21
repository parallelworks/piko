package gitrepo

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/regularfile"
)

// ConfigEntry is a key a git config file sets, lowercased, and its value.
type ConfigEntry struct {
	Key, Value string
}

// MaxConfigBytes caps what is read of one git config file.
const MaxConfigBytes = 1 << 20

const (
	// maxWalkedWorkTrees caps the core.worktree values with a .. that ConfiguredWorkTrees follows through links, a lookup a part, for one repository.
	maxWalkedWorkTrees = 16
	// maxWalkedWorkTreeBytes caps the length of one: PATH_MAX on Linux, past which git can't move into a relative one.
	maxWalkedWorkTreeBytes = 4096
)

// ConfigEntries reads the keys a git config file sets, as git parses it; nothing for a file that doesn't exist or isn't a regular file, and false for one larger than MaxConfigBytes, whose rest git reads too.
func ConfigEntries(path string) ([]ConfigEntry, bool) {
	text, ok := regularfile.ReadCapped(path, MaxConfigBytes+1)
	if !ok {
		return nil, true
	}
	if len(text) > MaxConfigBytes {
		return nil, false
	}
	return parseConfig(string(text)), true
}

func parseConfig(text string) []ConfigEntry {
	settings := ConfigSettings(text)
	out := make([]ConfigEntry, 0, len(settings))
	for _, s := range settings {
		out = append(out, ConfigEntry{Key: s.Key(), Value: s.Value})
	}
	return out
}

// ConfigSetting is a key a config file sets as written there: its section and name lowercased, as git reads them, and its subsection as written, which git compares case-sensitively.
type ConfigSetting struct {
	Section, Subsection, Name, Value string
	HasSubsection                    bool
}

// Key is the setting's key as git looks it up: section, subsection and name, lowercased.
func (s ConfigSetting) Key() string {
	if s.HasSubsection {
		return s.Section + "." + strings.ToLower(s.Subsection) + "." + s.Name
	}
	return s.Section + "." + s.Name
}

// ConfigSettings reads the settings a git config file's text sets, as git parses it.
func ConfigSettings(text string) []ConfigSetting {
	// git skips a UTF-8 byte order mark at the start.
	text = strings.TrimPrefix(text, "\xef\xbb\xbf")
	// A backslash before a newline continues the line.
	text = strings.NewReplacer("\\\r\n", "", "\\\n", "").Replace(text)
	var out []ConfigSetting
	var current ConfigSetting
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		// A key may follow its section's header on the same line.
		for strings.HasPrefix(line, "[") {
			end := sectionEnd(line)
			if end < 0 {
				line = ""
				break
			}
			current = sectionParts(line[1:end])
			line = strings.TrimSpace(line[end+1:])
		}
		if line == "" || line[0] == '#' || line[0] == ';' || current.Section == "" {
			continue
		}
		name, value, _ := strings.Cut(line, "=")
		if i := strings.IndexAny(name, " \t#;"); i >= 0 {
			name = name[:i]
		}
		if name != "" {
			s := current
			s.Name, s.Value = strings.ToLower(name), configValue(value)
			out = append(out, s)
		}
	}
	return out
}

// sectionEnd is the index of the ] closing a section header, past a quoted subsection; -1 when there is none.
func sectionEnd(line string) int {
	quoted := false
	for i := 1; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case '"':
			quoted = !quoted
		case ']':
			if !quoted {
				return i
			}
		}
	}
	return -1
}

// sectionParts reads a header's section, lowercased, and its subsection: [remote "origin"], or the older [branch.main], which git lowercases whole.
func sectionParts(header string) ConfigSetting {
	name, sub, quoted := strings.Cut(strings.TrimSpace(header), "\"")
	if !quoted {
		return ConfigSetting{Section: strings.ToLower(name)}
	}
	sub = strings.TrimSuffix(strings.TrimSpace(sub), "\"")
	sub = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(sub)
	return ConfigSetting{Section: strings.ToLower(strings.TrimSpace(name)), Subsection: sub, HasSubsection: true}
}

// configValue is a value as git reads it: quotes removed, escapes read, and a comment outside quotes dropped.
func configValue(raw string) string {
	var b strings.Builder
	quoted := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == '\\' && i+1 < len(raw):
			i++
			switch raw[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'b':
				b.WriteByte('\b')
			default:
				b.WriteByte(raw[i])
			}
		case c == '"':
			quoted = !quoted
		case !quoted && (c == '#' || c == ';'):
			return strings.TrimSpace(b.String())
		default:
			b.WriteByte(c)
		}
	}
	return strings.TrimSpace(b.String())
}

// ConfiguredWorkTrees are the working trees the repository in gitDir names for git to take in place of the one it finds: core.worktree, read relative to gitDir, from its config, unless gitDir is a linked worktree's, and from its config.worktree. git reads neither from an included file. common, when set, is a GIT_COMMON_DIR, whose config git reads in place of the repository's own. A value that climbs with .. is listed as written and as git reads it: git moves into gitDir and then into a relative value, and takes an absolute one by its real path, so a .. after a link leaves the folder the link leads to. It is false when it can't read them all: a config file it reads is longer than MaxConfigBytes, or it holds more values with a .. than maxWalkedWorkTrees, or one longer than maxWalkedWorkTreeBytes.
func ConfiguredWorkTrees(gitDir, common string) ([]string, bool) {
	var out []string
	complete := true
	walked := 0
	add := func(file string) {
		entries, ok := ConfigEntries(file)
		complete = complete && ok
		for _, e := range entries {
			if e.Key != "core.worktree" || e.Value == "" {
				continue
			}
			if dir := fspath.Abs(gitDir, e.Value); !slices.Contains(out, dir) {
				out = append(out, dir)
			}
			if !strings.Contains(e.Value, "..") {
				continue
			}
			if walked++; walked > maxWalkedWorkTrees || len(e.Value) > maxWalkedWorkTreeBytes {
				complete = false
				continue
			}
			if dir := fspath.Walk(gitDir, e.Value); !slices.Contains(out, dir) {
				out = append(out, dir)
			}
		}
	}
	switch {
	case common != "":
		add(filepath.Join(common, "config"))
	case filepath.Clean(CommonDir(gitDir)) == filepath.Clean(gitDir):
		add(filepath.Join(gitDir, "config"))
	}
	add(filepath.Join(gitDir, "config.worktree"))
	return out, complete
}

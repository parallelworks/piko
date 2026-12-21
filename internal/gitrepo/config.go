package gitrepo

import (
	"bufio"
	"cmp"
	"errors"
	"io"
	"os"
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

// MaxWorkTreeConfigBytes caps what ConfiguredWorkTrees reads of one config file, a line at a time, for its core.worktree.
const MaxWorkTreeConfigBytes = 64 << 20

const (
	// maxWalkedWorkTrees caps the core.worktree values with a .. that ConfiguredWorkTrees follows through links, a lookup a part, for one repository.
	maxWalkedWorkTrees = 16
	// maxWalkedWorkTreeBytes caps the length of one: PATH_MAX on Linux, past which git can't move into a relative one.
	maxWalkedWorkTreeBytes = 4096
)

// ConfigEntries reads the keys a git config file sets, as git parses it; nothing for a file that doesn't exist or isn't a regular file, and false for one larger than MaxConfigBytes, whose rest git reads too. In a file git rejects partway, and stops reading, the keys lenientSettings reads are listed too.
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
	settings, bad := configSettings(text)
	if bad {
		settings = append(settings, lenientSettings(text)...)
	}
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

// ConfigSettings reads the settings a git config file's text sets, as git parses it; past a line git rejects, where git stops, it reads on from the next line.
func ConfigSettings(text string) []ConfigSetting {
	settings, _ := configSettings(text)
	return settings
}

// configSettings is ConfigSettings, and whether git rejects a line of the text.
func configSettings(text string) ([]ConfigSetting, bool) {
	var out []ConfigSetting
	p := configParser{r: bufio.NewReader(strings.NewReader(text))}
	p.read("", func(s ConfigSetting) { out = append(out, s) })
	return out, p.bad
}

// lenientSettings reads each line of a config file's text on its own, every backslash before a newline joining the next line to it, which finds keys on lines git rejects: a config git can't parse is read both ways.
func lenientSettings(text string) []ConfigSetting {
	text = strings.TrimPrefix(text, "\xef\xbb\xbf")
	text = strings.NewReplacer("\\\r\n", "", "\\\n", "").Replace(text)
	var out []ConfigSetting
	var lines configLines
	for line := range strings.SplitSeq(text, "\n") {
		if s, raw, ok := lines.read(line); ok {
			s.Value = configValue(raw)
			out = append(out, s)
		}
	}
	return out
}

// configLines reads a config file's lines in order, each with its continuations joined, keeping the section the last header opened.
type configLines struct {
	current ConfigSetting
}

// read takes the next line and returns the setting it sets, with its value as written.
func (c *configLines) read(line string) (s ConfigSetting, raw string, ok bool) {
	line = strings.TrimSpace(line)
	// A key may follow its section's header on the same line.
	for strings.HasPrefix(line, "[") {
		end := sectionEnd(line)
		if end < 0 {
			return ConfigSetting{}, "", false
		}
		c.current = sectionParts(line[1:end])
		line = strings.TrimSpace(line[end+1:])
	}
	if line == "" || line[0] == '#' || line[0] == ';' || c.current.Section == "" {
		return ConfigSetting{}, "", false
	}
	name, raw, _ := strings.Cut(line, "=")
	if i := strings.IndexAny(name, " \t#;"); i >= 0 {
		name = name[:i]
	}
	if name == "" {
		return ConfigSetting{}, "", false
	}
	s = c.current
	s.Name = strings.ToLower(name)
	return s, raw, true
}

// scanConfigSection reads the config file at path as ConfigSettings reads its text, streaming it, and calls found with each setting in section. It reads nothing of a file that doesn't exist or isn't a regular file, and fails for one longer than limit, a name or value in section longer than maxConfigLineBytes, or a read that fails partway.
func scanConfigSection(path string, limit int64, section string, found func(ConfigSetting)) error {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	if info.Size() > limit {
		return errConfigTooLong
	}
	// Opening a FIFO would block until a writer comes, so only a regular file is opened.
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	r := &io.LimitedReader{R: f, N: limit + 1}
	p := configParser{r: bufio.NewReaderSize(r, 64<<10)}
	p.read(section, found)
	switch {
	case p.tooLong || r.N == 0:
		return errConfigTooLong
	case p.err != nil:
		return p.err
	}
	return nil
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
	if strings.Contains(sub, `\`) {
		sub = subsectionBackslashes.Replace(sub)
	}
	return ConfigSetting{Section: strings.ToLower(strings.TrimSpace(name)), Subsection: sub, HasSubsection: true}
}

var subsectionBackslashes = strings.NewReplacer(`\"`, `"`, `\\`, `\`)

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

// ConfigScans keeps what ConfiguredWorkTrees reads of config files for one command: it reads each file once, and at most Limit bytes of them all.
type ConfigScans struct {
	Limit int64
	read  int64
	files map[string]configScan
}

// configScan is the core.worktree values a config file sets, as written, and why piko can't read them all, naming the file; "" when it reads them all.
type configScan struct {
	values []string
	unread string
}

// scan reads file's core.worktree values, or what scans read of it already; with no scans, it reads the file with no total.
func (scans *ConfigScans) scan(file string) configScan {
	if scans != nil {
		if s, ok := scans.files[file]; ok {
			return s
		}
	}
	var s configScan
	info, err := os.Stat(file)
	switch {
	case err != nil || !info.Mode().IsRegular():
	case scans != nil && info.Size() > scans.Limit-scans.read:
		s.unread = "reading " + file + " takes piko past the config it reads for one command"
	default:
		if scans != nil {
			scans.read += info.Size()
		}
		err := scanConfigSection(file, MaxWorkTreeConfigBytes, "core", func(setting ConfigSetting) {
			if !setting.HasSubsection && setting.Name == "worktree" && setting.Value != "" {
				s.values = append(s.values, setting.Value)
			}
		})
		switch {
		case errors.Is(err, errConfigTooLong):
			s.unread = file + " is longer than piko reads"
		case err != nil:
			s.unread = "piko can't read all of " + file
		}
	}
	if scans != nil {
		if scans.files == nil {
			scans.files = map[string]configScan{}
		}
		scans.files[file] = s
	}
	return s
}

// ConfiguredWorkTrees are the working trees the repository in gitDir names for git to take in place of the one it finds: core.worktree, read relative to gitDir, from its config, unless gitDir is a linked worktree's, and from its config.worktree. git reads neither from an included file. common, when set, is a GIT_COMMON_DIR, whose config git reads in place of the repository's own. A value that climbs with .. is listed as written and as git reads it: git moves into gitDir and then into a relative value, and takes an absolute one by its real path, so a .. after a link leaves the folder the link leads to. unread says why it can't list them all, naming the config file: one longer than MaxWorkTreeConfigBytes, or than scans leaves room for, a value in one longer than piko reads, more values with a .. than maxWalkedWorkTrees, or one longer than maxWalkedWorkTreeBytes; "" when it lists them all.
func ConfiguredWorkTrees(gitDir, common string, scans *ConfigScans) (dirs []string, unread string) {
	walked := 0
	add := func(file string) {
		s := scans.scan(file)
		for _, v := range s.values {
			if dir := fspath.Abs(gitDir, v); !slices.Contains(dirs, dir) {
				dirs = append(dirs, dir)
			}
			if !strings.Contains(v, "..") {
				continue
			}
			switch walked++; {
			case walked > maxWalkedWorkTrees:
				unread = cmp.Or(unread, file+" sets core.worktree more times than piko reads")
			case len(v) > maxWalkedWorkTreeBytes:
				unread = cmp.Or(unread, file+" sets a core.worktree longer than piko reads")
			default:
				if dir := fspath.Walk(gitDir, v); !slices.Contains(dirs, dir) {
					dirs = append(dirs, dir)
				}
			}
		}
		unread = cmp.Or(unread, s.unread)
	}
	switch {
	case common != "":
		add(filepath.Join(common, "config"))
	case filepath.Clean(CommonDir(gitDir)) == filepath.Clean(gitDir):
		add(filepath.Join(gitDir, "config"))
	}
	add(filepath.Join(gitDir, "config.worktree"))
	return dirs, unread
}

package gitrepo

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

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

// errConfigTooLong is a config file, or a line in one, longer than a scan reads.
var errConfigTooLong = errors.New("longer than piko reads")

// maxConfigLineBytes caps a line scanConfigSection keeps to read, its continuations joined; a longer one is passed over when its start shows it sets nothing in the section.
const maxConfigLineBytes = 1 << 20

// scanConfigSection reads the config file at path a line at a time, as ConfigSettings reads its text, and calls found with each setting in section, its value as written; a line in another section that opens no new one is passed over unparsed. It reads nothing of a file that doesn't exist or isn't a regular file, and fails for one longer than limit, a line longer than maxConfigLineBytes that may set something in section, or a read that fails partway.
func scanConfigSection(path string, limit int64, section string, found func(s ConfigSetting, raw string)) error {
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
	r := bufio.NewReaderSize(io.LimitReader(f, limit+1), 64<<10)
	read := int64(0)
	// git skips a UTF-8 byte order mark at the start.
	if bom, _ := r.Peek(3); string(bom) == "\xef\xbb\xbf" {
		n, _ := r.Discard(3)
		read += int64(n)
	}
	var lines configLines
	// mayMatter reports a line, its start trimmed, that may open a section or set a key in section; a Unicode space may come before a [.
	mayMatter := func(text []byte) bool {
		return len(text) == 0 || text[0] == '[' || text[0] >= utf8.RuneSelf || (text[0] != '#' && text[0] != ';' && lines.current.Section == section)
	}
	// line is the line read so far, its continuations joined, and physical where the last line of the file in it starts. A line past maxConfigLineBytes that can't matter is passed over: skipping is set, and end keeps the last bytes of the file's line, which say whether the next continues it.
	var line, end []byte
	physical, skipping := 0, false
	for {
		chunk, err := r.ReadSlice('\n')
		if read += int64(len(chunk)); read > limit {
			return errConfigTooLong
		}
		if skipping {
			end = append(end, chunk[max(len(chunk)-3, 0):]...)
			end = end[max(len(end)-3, 0):]
		} else if line = append(line, chunk...); len(line) > maxConfigLineBytes {
			if mayMatter(bytes.TrimLeft(line[:len(line)-3], " \t\n\v\f\r")) {
				return errConfigTooLong
			}
			end = append(end[:0], line[max(physical, len(line)-3):]...)
			line, physical, skipping = line[:0], 0, true
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err == nil:
			// A backslash before the newline continues the line on the next.
			if skipping {
				content := end[:len(end)-1]
				end = end[:0]
				if skipping = bytes.HasSuffix(content, []byte("\\\r")) || bytes.HasSuffix(content, []byte("\\")); !skipping {
					line, physical = line[:0], 0
				}
				continue
			}
			body := line[:len(line)-1]
			if content := body[physical:]; bytes.HasSuffix(content, []byte("\\\r")) {
				line, physical = body[:len(body)-2], len(body)-2
				continue
			} else if bytes.HasSuffix(content, []byte("\\")) {
				line, physical = body[:len(body)-1], len(body)-1
				continue
			}
			line = body
		case !errors.Is(err, io.EOF):
			return err
		}
		if text := bytes.TrimSpace(line); !skipping && len(text) > 0 && (text[0] == '[' || lines.current.Section == section) {
			if s, raw, ok := lines.read(string(text)); ok && s.Section == section {
				found(s, raw)
			}
		}
		if err != nil {
			return nil
		}
		line, physical = line[:0], 0
	}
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

// ConfiguredWorkTrees are the working trees the repository in gitDir names for git to take in place of the one it finds: core.worktree, read relative to gitDir, from its config, unless gitDir is a linked worktree's, and from its config.worktree. git reads neither from an included file. common, when set, is a GIT_COMMON_DIR, whose config git reads in place of the repository's own. A value that climbs with .. is listed as written and as git reads it: git moves into gitDir and then into a relative value, and takes an absolute one by its real path, so a .. after a link leaves the folder the link leads to. unread says why it can't list them all, naming the config file: one longer than MaxWorkTreeConfigBytes, a line in one longer than piko reads, more values with a .. than maxWalkedWorkTrees, or one longer than maxWalkedWorkTreeBytes; "" when it lists them all.
func ConfiguredWorkTrees(gitDir, common string) (dirs []string, unread string) {
	walked := 0
	add := func(file string) {
		err := scanConfigSection(file, MaxWorkTreeConfigBytes, "core", func(s ConfigSetting, raw string) {
			if s.HasSubsection || s.Name != "worktree" {
				return
			}
			v := configValue(raw)
			if v == "" {
				return
			}
			if dir := fspath.Abs(gitDir, v); !slices.Contains(dirs, dir) {
				dirs = append(dirs, dir)
			}
			if !strings.Contains(v, "..") {
				return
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
		})
		switch {
		case errors.Is(err, errConfigTooLong):
			unread = cmp.Or(unread, file+" is longer than piko reads")
		case err != nil:
			unread = cmp.Or(unread, "piko can't read all of "+file)
		}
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

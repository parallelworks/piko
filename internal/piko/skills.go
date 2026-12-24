package piko

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/parallelworks/piko/internal/builtinskills"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/skillmeta"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/settings"
)

type SkillSource string

const (
	SkillSourceProject SkillSource = "project"
	SkillSourceUser    SkillSource = "user"
	SkillSourceBuiltin SkillSource = "built-in"
)

// Skill is a user- or model-invocable instruction set loaded from a
// <name>/SKILL.md directory.
type Skill struct {
	Name                   string // command name = directory name
	DeclaredName           string // required portable frontmatter name
	Description            string // full text; truncated only when advertised
	License                string
	Compatibility          string
	Metadata               map[string]string
	ArgumentHint           string
	AllowedTools           []string // applied as turn-scoped grants when trusted
	DisableModelInvocation bool     // slash-only: hidden from model + Skill tool
	UserInvocable          bool     // default true; false = Skill-tool-only
	Disabled               bool     // user-level opt-out; hidden from every invocation path
	Arguments              []string // named positional args for $name substitution
	Fork                   bool     // context: fork; runs as a fresh subagent with the skill as its task
	Agent                  string   // subagent type a forked skill runs as; "" = the default type
	ForegroundFork         bool     // background: false; the invoking turn waits for the fork's result
	Model                  string   // model for a forked skill's subagent
	Effort                 string   // effort for the rest of the invoking turn, or a fork's subagent
	Body                   string   // markdown body (frontmatter stripped)
	Dir                    string   // discovered skill directory, shown to the user
	ResourceDir            string   // canonical resource root fixed at discovery time
	ContentHash            string   // sha256 of SKILL.md; identifies loaded instructions
	Source                 SkillSource
	Shadowed               []string
	InvalidReason          string
}

// modelInvocable excludes user-disabled and explicitly slash-only skills.
func (s Skill) modelInvocable() bool {
	return !s.Disabled && !s.DisableModelInvocation && strings.TrimSpace(s.Description) != ""
}

type skillLocation struct {
	dir    string
	source SkillSource
}

// skillLocations returns skill roots in precedence order. Personal skills come
// before project skills so repository content can never silently replace a
// skill the user installed; collisions surface via Skill.Shadowed.
func skillLocations(workspace string) []skillLocation {
	var locations []skillLocation
	if home, err := os.UserHomeDir(); err == nil {
		locations = append(locations, skillLocation{dir: filepath.Join(home, ".agents", "skills"), source: SkillSourceUser})
	}
	if workspace != "" {
		for _, dir := range settings.WorkspaceSkillRoots(workspace) {
			locations = append(locations, skillLocation{dir: dir, source: SkillSourceProject})
		}
	}
	return locations
}

// maxSkillFileLen bounds one SKILL.md so a single oversized skill can't blow
// the context budget when its body is injected; larger files are skipped.
const maxSkillFileLen = 64 * 1024

// maxLoadedSkills caps discovery so a hostile repo with thousands of skill
// dirs can't balloon startup memory (each body is up to maxSkillFileLen).
// User dirs are scanned first, so overflow drops project skills.
const maxLoadedSkills = 256

const (
	maxSkillDiscoveryEntries = 2048
	maxSkillEntriesPerRoot   = 1024
	maxSkillDiscoveryRoots   = 128
	maxSkillDiagnostics      = 128
	skillReadDirBatch        = 128
)

// SkillDiagnostic explains why a skill directory was skipped or degraded, so
// invalid skills surface in /skills instead of silently disappearing.
type SkillDiagnostic struct {
	Path   string
	Reason string
}

// LoadSkillsWithDiagnostics keys <name>/SKILL.md skills by directory name, earlier dirs winning, and explains each one skipped or truncated.
func LoadSkillsWithDiagnostics(workspace string) (map[string]Skill, []SkillDiagnostic) {
	skills := map[string]Skill{}
	var diags []SkillDiagnostic
	omittedDiags := 0
	addDiag := func(path, reason string) {
		if len(diags) < maxSkillDiagnostics-1 {
			diags = append(diags, SkillDiagnostic{Path: path, Reason: reason})
			return
		}
		omittedDiags++
	}
	finish := func() (map[string]Skill, []SkillDiagnostic) {
		addBuiltInSkills(skills, addDiag)
		if omittedDiags > 0 {
			diags = append(diags, SkillDiagnostic{
				Path:   "skill discovery",
				Reason: fmt.Sprintf("%d additional problem(s) omitted after the %d-diagnostic limit", omittedDiags, maxSkillDiagnostics),
			})
		}
		return skills, diags
	}

	locations := skillLocations(workspace)
	if len(locations) > maxSkillDiscoveryRoots {
		addDiag("skill discovery", fmt.Sprintf("skill root limit (%d) reached; %d additional root(s) were not inspected", maxSkillDiscoveryRoots, len(locations)-maxSkillDiscoveryRoots))
		locations = locations[:maxSkillDiscoveryRoots]
	}
	remainingEntries := maxSkillDiscoveryEntries
	for _, location := range locations {
		if remainingEntries == 0 {
			addDiag("skill discovery", fmt.Sprintf("entry inspection limit (%d) reached; remaining roots were not inspected", maxSkillDiscoveryEntries))
			return finish()
		}
		if location.source == SkillSourceProject {
			if err := validateProjectSkillRoot(location.dir); err != nil {
				addDiag(location.dir, err.Error())
				continue
			}
		}
		rootLimit := min(maxSkillEntriesPerRoot, remainingEntries)
		entries, overflow, err := readSkillDirBounded(location.dir, rootLimit)
		if err != nil {
			if !os.IsNotExist(err) {
				addDiag(location.dir, "cannot inspect skill directory: "+err.Error())
			}
			continue
		}
		if overflow {
			remainingEntries -= rootLimit
			addDiag(location.dir, fmt.Sprintf("directory has more than the %d-entry inspection limit; no skills were loaded from it", rootLimit))
			continue
		}
		remainingEntries -= len(entries)
		for _, e := range entries {
			skillDir := filepath.Join(location.dir, e.Name())
			if len(skills) >= maxLoadedSkills {
				addDiag(location.dir, fmt.Sprintf("skill limit (%d) reached; remaining directories were not loaded", maxLoadedSkills))
				return finish()
			}
			name := e.Name()
			if !validSkillName(name) {
				// Never inspect below an invalid entry: a project-controlled
				// parent symlink could otherwise make even a metadata check
				// escape the approved boundary before validation.
				if (e.IsDir() || e.Type()&os.ModeSymlink != 0) && !strings.HasPrefix(name, ".") {
					addDiag(skillDir, "invalid skill name: must be 1-64 chars of a-z, 0-9, and non-consecutive dashes")
				}
				continue
			}
			resolvedDir, err := filepath.EvalSymlinks(skillDir)
			if err != nil {
				addDiag(skillDir, "unreadable directory (broken symlink?): "+err.Error())
				continue
			}
			resolvedDir, err = filepath.Abs(resolvedDir)
			if err != nil {
				addDiag(skillDir, "resolve directory: "+err.Error())
				continue
			}
			if location.source == SkillSourceProject {
				boundary := projectSkillBoundary(location.dir)
				if !fspath.Within(boundary, resolvedDir) {
					addDiag(skillDir, fmt.Sprintf("project skill directory resolves outside its repository boundary: %s", resolvedDir))
					continue
				}
			}
			info, err := os.Stat(resolvedDir)
			if err != nil {
				addDiag(skillDir, "unreadable directory (broken symlink?): "+err.Error())
				continue
			}
			if !info.IsDir() {
				continue
			}
			skillFile, err := filepath.EvalSymlinks(filepath.Join(resolvedDir, "SKILL.md"))
			if err != nil {
				if !os.IsNotExist(err) {
					addDiag(skillDir, "unreadable SKILL.md: "+err.Error())
				}
				continue
			}
			skillFile, err = filepath.Abs(skillFile)
			if err != nil {
				addDiag(skillDir, "resolve SKILL.md: "+err.Error())
				continue
			}
			if location.source == SkillSourceProject && !fspath.Within(resolvedDir, skillFile) {
				addDiag(skillDir, fmt.Sprintf("project SKILL.md resolves outside its skill directory: %s", skillFile))
				continue
			}
			data, err := readSkillFileBounded(skillFile)
			if err != nil {
				addDiag(skillDir, err.Error())
				continue
			}
			skill, parseWarning := parseSkillFile(name, string(data), skillDir)
			skill.ResourceDir = resolvedDir
			skill.ContentHash = fmt.Sprintf("%x", sha256.Sum256(data))
			if skill.InvalidReason != "" {
				addDiag(skillDir, skill.InvalidReason)
				continue
			}
			if skill.DeclaredName != "" && skill.DeclaredName != e.Name() {
				addDiag(skillDir, fmt.Sprintf("frontmatter name %q does not match directory name %q", skill.DeclaredName, e.Name()))
				continue
			}
			if _, exists := skills[name]; exists {
				winner := skills[name]
				winner.Shadowed = append(winner.Shadowed, skillDir)
				skills[name] = winner
				continue
			}
			if parseWarning != "" {
				addDiag(skillDir, parseWarning)
			}
			skill.Source = location.source
			skills[name] = skill
		}
	}
	return finish()
}

// builtInSkillLocation stands in for the filesystem path a disk skill would
// have, in diagnostics and in the shadowed list of a skill that overrides one.
const builtInSkillLocation = "built-in (compiled into the pw binary)"

// addBuiltInSkills loads the first-party skills compiled into the binary
// through the same parser as disk skills. They are added last and lose every
// name collision, so a user or project skill of the same name overrides one.
// Dir stays empty: a built-in has no bundle, so it grants no resource reads.
func addBuiltInSkills(skills map[string]Skill, addDiag func(path, reason string)) {
	builtIn := builtinskills.Skills()
	for _, name := range slices.Sorted(maps.Keys(builtIn)) {
		if winner, taken := skills[name]; taken {
			winner.Shadowed = append(winner.Shadowed, builtInSkillLocation)
			skills[name] = winner
			continue
		}
		content := builtIn[name]
		skill, parseWarning := parseSkillFile(name, content, "")
		skill.ContentHash = fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
		diagPath := builtInSkillLocation + " " + name
		if skill.InvalidReason != "" {
			addDiag(diagPath, skill.InvalidReason)
			continue
		}
		if skill.DeclaredName != name {
			addDiag(diagPath, fmt.Sprintf("frontmatter name %q does not match built-in skill name %q", skill.DeclaredName, name))
			continue
		}
		if parseWarning != "" {
			addDiag(diagPath, parseWarning)
		}
		skill.Source = SkillSourceBuiltin
		skills[name] = skill
	}
}

func readSkillFileBounded(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("unreadable SKILL.md: %w", err)
	}
	f, err := root.OpenFile(filepath.Base(path), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	closeErr := root.Close()
	if err != nil {
		return nil, fmt.Errorf("unreadable SKILL.md: %w", err)
	}
	if closeErr != nil {
		f.Close()
		return nil, fmt.Errorf("unreadable SKILL.md: %w", closeErr)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("unreadable SKILL.md: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("SKILL.md is not a regular file")
	}
	if info.Size() > maxSkillFileLen {
		return nil, fmt.Errorf("SKILL.md is %d bytes, over the %d limit", info.Size(), maxSkillFileLen)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSkillFileLen+1))
	if err != nil {
		return nil, fmt.Errorf("unreadable SKILL.md: %w", err)
	}
	if len(data) > maxSkillFileLen {
		return nil, fmt.Errorf("SKILL.md grew over the %d-byte limit while it was read", maxSkillFileLen)
	}
	return data, nil
}

func readSkillDirBounded(dir string, limit int) ([]os.DirEntry, bool, error) {
	if limit <= 0 {
		return nil, true, nil
	}
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.IsDir() {
		return nil, false, errors.New("not a directory")
	}

	entries := make([]os.DirEntry, 0, min(limit, skillReadDirBatch))
	for len(entries) <= limit {
		want := min(skillReadDirBatch, limit+1-len(entries))
		batch, readErr := f.ReadDir(want)
		entries = append(entries, batch...)
		if len(entries) > limit {
			return nil, true, nil
		}
		if readErr == io.EOF {
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
			return entries, false, nil
		}
		if readErr != nil {
			return nil, false, readErr
		}
		if len(batch) == 0 {
			return nil, false, errors.New("read directory returned no entries without EOF")
		}
	}
	return nil, true, nil
}

func validateProjectSkillRoot(root string) error {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("resolve project skill root: %w", err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return fmt.Errorf("resolve project skill root: %w", err)
	}
	boundary := projectSkillBoundary(root)
	if !fspath.Within(boundary, resolved) {
		return fmt.Errorf("project skill root resolves outside its repository boundary: %s", resolved)
	}
	return nil
}

func projectSkillBoundary(root string) string {
	boundary := filepath.Dir(filepath.Dir(root))
	if resolved, err := filepath.EvalSymlinks(boundary); err == nil {
		boundary = resolved
	}
	if abs, err := filepath.Abs(boundary); err == nil {
		boundary = abs
	}
	return filepath.Clean(boundary)
}

func validSkillName(name string) bool {
	if len(name) == 0 || len(name) > 64 || name[0] == '-' || name[len(name)-1] == '-' || strings.Contains(name, "--") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

func validInvocableSkillName(name string) bool {
	return validSkillName(name)
}

// cutFrontmatter splits a document into YAML frontmatter and body (ok=false
// when absent); CRLF and a UTF-8 BOM are normalized so they can't hide the fences.
func cutFrontmatter(content string) (frontmatter, body string, ok bool) {
	content = strings.TrimPrefix(content, "\ufeff")
	content = strings.ReplaceAll(content, "\r\n", "\n")
	rest, found := strings.CutPrefix(content, "---\n")
	if !found {
		return "", content, false
	}
	// Empty frontmatter: the closer is the first line, with no preceding newline
	// for the loop below to anchor on.
	if rest == "---" {
		return "", "", true
	}
	if body, ok := strings.CutPrefix(rest, "---\n"); ok {
		return "", body, true
	}
	// The closer must be a whole "---" line so a body "----" rule isn't mistaken for it.
	for at := 0; ; {
		i := strings.Index(rest[at:], "\n---")
		if i < 0 {
			return "", content, false
		}
		end := at + i + len("\n---")
		if end == len(rest) || rest[end] == '\n' {
			return rest[:at+i], strings.TrimPrefix(rest[end:], "\n"), true
		}
		at = end
	}
}

// parseSkillFile parses the open Agent Skills format. Nonstandard leniency is
// intentionally not applied: invalid YAML or missing required metadata is
// diagnosed and rejected by discovery.
func parseSkillFile(dirName, content, dir string) (Skill, string) {
	s := Skill{Name: dirName, UserInvocable: true, Dir: dir}
	fm, body, ok := cutFrontmatter(content)
	s.Body = strings.TrimSpace(body)
	if !ok {
		s.InvalidReason = "SKILL.md must start with complete YAML frontmatter"
		return s, ""
	}
	meta, err := skillmeta.Decode(fm)
	if err != nil {
		s.InvalidReason = err.Error()
		return s, ""
	}
	// Frontmatter is untrusted terminal-facing text; strip control characters
	// here so no display path downstream can forget to.
	s.Description = textutil.SanitizeMetadata(meta.Description)
	s.DeclaredName = textutil.SanitizeMetadata(meta.Name)
	s.License = textutil.SanitizeMetadata(meta.License)
	s.Compatibility = textutil.SanitizeMetadata(meta.Compatibility)
	s.Metadata = sanitizeMetadataMap(meta.Metadata)
	s.ArgumentHint = textutil.SanitizeMetadata(meta.ArgumentHint)
	s.AllowedTools = textutil.SanitizeMetadataList(meta.AllowedTools)
	s.Arguments = meta.Arguments
	s.DisableModelInvocation = meta.DisableModelInvocation
	if meta.UserInvocable != nil {
		s.UserInvocable = *meta.UserInvocable
	}
	if reason := applyExecutionFrontmatter(&s, meta); reason != "" {
		s.InvalidReason = reason
		return s, ""
	}
	if err := skillmeta.Validate(s.DeclaredName, s.Description, s.Compatibility, meta.HasCompatibility); err != nil {
		s.InvalidReason = err.Error()
	}
	return s, ""
}

func sanitizeMetadataMap(metadata map[string]string) map[string]string {
	if len(metadata) == 0 {
		return nil
	}
	clean := make(map[string]string, len(metadata))
	for key, value := range metadata {
		key = textutil.SanitizeMetadata(key)
		if key != "" {
			clean[key] = textutil.SanitizeMetadata(value)
		}
	}
	return clean
}

func canonicalSkillDir(dir string) string {
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return filepath.Clean(dir)
	}
	if real, err := evalSymlinks(abs); err == nil {
		return real
	}
	return filepath.Clean(abs)
}

var evalSymlinks = filepath.EvalSymlinks

func (s Skill) resourceDir() string {
	if s.ResourceDir != "" {
		return s.ResourceDir
	}
	return canonicalSkillDir(s.Dir)
}

const (
	maxSkillBundleTrustFiles = 1024
	maxSkillBundleTrustBytes = 64 << 20
)

// skillBundleTrustHash fingerprints every regular file in a skill bundle.
// Internal symlinks are rejected because their target could change without
// changing any covered byte. A symlinked top-level skill remains supported
// because its directory is resolved before the walk.
func skillBundleTrustHash(dir, expectedSkillHash string) (string, error) {
	rootPath, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("resolve skill directory: %w", err)
	}
	rootPath, err = filepath.Abs(rootPath)
	if err != nil {
		return "", fmt.Errorf("resolve skill directory: %w", err)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return "", fmt.Errorf("open skill directory: %w", err)
	}
	defer root.Close()
	if info, err := root.Stat("SKILL.md"); err != nil || !info.Mode().IsRegular() {
		if err != nil {
			return "", fmt.Errorf("read SKILL.md: %w", err)
		}
		return "", errors.New("SKILL.md is not a regular file")
	}
	h := sha256.New()
	skillContentHash := sha256.New()
	foundSkillFile := false
	files := 0
	var total int64
	err = fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; project skill trust requires a self-contained bundle", rel)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.IsDir() {
			fmt.Fprintf(h, "dir\x00%s\x00", rel)
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", rel)
		}
		files++
		if files > maxSkillBundleTrustFiles {
			return fmt.Errorf("skill bundle has more than %d files", maxSkillBundleTrustFiles)
		}
		total += info.Size()
		if total > maxSkillBundleTrustBytes {
			return fmt.Errorf("skill bundle is larger than %d bytes", maxSkillBundleTrustBytes)
		}
		fmt.Fprintf(h, "file\x00%s\x00%d\x00", rel, info.Size())
		f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		openedInfo, statErr := f.Stat()
		currentInfo, lstatErr := root.Lstat(rel)
		if statErr != nil || lstatErr != nil || !openedInfo.Mode().IsRegular() ||
			!currentInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) ||
			!os.SameFile(openedInfo, currentInfo) {
			f.Close()
			return fmt.Errorf("%s changed while its trust hash was computed", rel)
		}
		writer := io.Writer(h)
		if rel == "SKILL.md" {
			foundSkillFile = true
			writer = io.MultiWriter(h, skillContentHash)
		}
		n, copyErr := io.Copy(writer, io.LimitReader(f, info.Size()+1))
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if n != info.Size() {
			return fmt.Errorf("%s changed while its trust hash was computed", rel)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if !foundSkillFile {
		return "", errors.New("SKILL.md is missing from the skill bundle")
	}
	if current := hex.EncodeToString(skillContentHash.Sum(nil)); expectedSkillHash == "" || current != expectedSkillHash {
		return "", errors.New("SKILL.md changed since discovery; run /skills reload before trusting or invoking it")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// resolveSkillPrompt appends ARGUMENTS: unless the body consumed the whole string, so indexed placeholders never drop the rest.
func resolveSkillPrompt(s Skill, args string) string {
	body := s.Body
	body, fullArgsConsumed := ResolveCommandTemplate(body, args, s.Arguments)
	if args != "" && !fullArgsConsumed {
		body += "\n\nARGUMENTS: " + args
	}
	compatibility := ""
	if s.Compatibility != "" {
		compatibility = "\nCompatibility requirements: " + s.Compatibility
	}
	return fmt.Sprintf("<skill_content name=%q source=%q>\nSkill %q loaded from %s. Relative paths in these instructions resolve against that directory; open referenced files on demand with ReadFile, using absolute paths under it.%s\n\n%s\n</skill_content>", s.Name, s.Source, s.Name, strconv.Quote(s.resourceDir()), compatibility, body)
}

// declaresShellInjections reports whether a body contains dynamic-context
// placeholder tokens; the same check that triggers rendering, so it can
// false-positive on prose containing the tokens but never miss a placeholder.
func declaresShellInjections(body string) bool {
	return strings.Contains(body, "!`") || strings.Contains(body, "```!")
}

// mapShellInjections replaces each placeholder with what replace returns for its command.
func mapShellInjections(body string, replace func(command string) string) string {
	if !declaresShellInjections(body) {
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
		out = append(out, mapInlineInjections(lines[i], replace))
	}
	return strings.Join(out, "\n")
}

// mapInlineInjections replaces every !`command` placeholder on a line; the
// ! counts only at line start or after whitespace, so KEY=!`cmd` stays literal.
func mapInlineInjections(line string, replace func(command string) string) string {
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

const maxSkillDescriptionLen = skillmeta.MaxDescriptionLen

// advertisedDescription collapses newlines and truncates for the system prompt
// so a multi-line description can't break the Skills bullet list.
func (s Skill) advertisedDescription() string {
	return textutil.Ellipsize(strings.Join(strings.Fields(s.Description), " "), maxSkillDescriptionLen)
}

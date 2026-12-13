package code

import (
	"context"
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
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/parallelworks/core/cmd/cli/cmd/code/builtinskills"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
	"gopkg.in/yaml.v3"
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
				if !pathWithin(boundary, resolvedDir) {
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
			if location.source == SkillSourceProject && !pathWithin(resolvedDir, skillFile) {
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
	if !pathWithin(boundary, resolved) {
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

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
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

// isIndentedLine reports whether a frontmatter line is nested under another key.
func isIndentedLine(line string) bool {
	return len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
}

// cutFrontmatterLine splits a "key: value" line on its first colon (values may
// contain further colons) and strips surrounding quotes from the value.
func cutFrontmatterLine(line string) (key, val string, ok bool) {
	key, val, ok = strings.Cut(line, ":")
	if !ok {
		return "", "", false
	}
	return strings.TrimSpace(key), strings.Trim(strings.TrimSpace(val), `"'`), true
}

// splitScalarList accepts the list syntax used by pw custom commands and
// invocation extensions. Whitespace and commas inside Tool(...) are kept.
func splitScalarList(s string) []string {
	var out []string
	var current strings.Builder
	depth := 0
	flush := func() {
		if item := strings.TrimSpace(current.String()); item != "" {
			out = append(out, item)
		}
		current.Reset()
	}
	for _, r := range s {
		switch r {
		case '(':
			depth++
			current.WriteRune(r)
		case ')':
			if depth > 0 {
				depth--
			}
			current.WriteRune(r)
		case ',':
			if depth == 0 {
				flush()
			} else {
				current.WriteRune(r)
			}
		case ' ', '\t', '\n', '\r':
			if depth == 0 {
				flush()
			} else {
				current.WriteRune(r)
			}
		default:
			current.WriteRune(r)
		}
	}
	flush()
	return out
}

// stringOrList accepts either a YAML sequence or a space/comma-separated scalar.
type stringOrList []string

func (s *stringOrList) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.SequenceNode:
		var items []string
		if err := node.Decode(&items); err != nil {
			return err
		}
		*s = items
	default:
		var raw string
		if err := node.Decode(&raw); err != nil {
			return err
		}
		*s = splitScalarList(raw)
	}
	return nil
}

type allowedToolsValue []string

func (a *allowedToolsValue) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.SequenceNode {
		var items []string
		if err := node.Decode(&items); err != nil {
			return err
		}
		*a = items
		return nil
	}
	var raw string
	if err := node.Decode(&raw); err != nil {
		return err
	}
	depth := 0
	for _, r := range raw {
		switch r {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				return errors.New("allowed-tools scalar must be space-separated")
			}
		}
	}
	*a = splitAllowedToolsScalar(raw)
	return nil
}

func splitAllowedToolsScalar(raw string) []string {
	var out []string
	var current strings.Builder
	depth := 0
	flush := func() {
		if item := strings.TrimSpace(current.String()); item != "" {
			out = append(out, item)
		}
		current.Reset()
	}
	for _, r := range raw {
		switch r {
		case '(':
			depth++
			current.WriteRune(r)
		case ')':
			if depth > 0 {
				depth--
			}
			current.WriteRune(r)
		case ' ', '\t', '\n', '\r':
			if depth == 0 {
				flush()
			} else {
				current.WriteRune(r)
			}
		default:
			current.WriteRune(r)
		}
	}
	flush()
	return out
}

type skillFrontmatter struct {
	Name                   string            `yaml:"name"`
	Description            string            `yaml:"description"`
	License                string            `yaml:"license"`
	Compatibility          string            `yaml:"compatibility"`
	Metadata               map[string]string `yaml:"metadata"`
	ArgumentHint           string            `yaml:"argument-hint"`
	AllowedTools           allowedToolsValue `yaml:"allowed-tools"`
	Arguments              stringOrList      `yaml:"arguments"`
	DisableModelInvocation bool              `yaml:"disable-model-invocation"`
	UserInvocable          *bool             `yaml:"user-invocable"`
	Context                string            `yaml:"context"`
	Agent                  string            `yaml:"agent"`
	Background             *bool             `yaml:"background"`
	Model                  string            `yaml:"model"`
	Effort                 string            `yaml:"effort"`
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
	keys := topLevelFrontmatterKeys(fm)
	if duplicates := duplicateFrontmatterKeys(keys); len(duplicates) > 0 {
		s.InvalidReason = "duplicate frontmatter field(s) are ambiguous: " + strings.Join(duplicates, ", ")
		return s, ""
	}
	var meta skillFrontmatter
	if err := yaml.Unmarshal([]byte(fm), &meta); err != nil {
		s.InvalidReason = "frontmatter is not valid YAML: " + err.Error()
		return s, ""
	}
	if err := validateSkillFrontmatterTypes(fm); err != nil {
		s.InvalidReason = err.Error()
		return s, ""
	}
	unsupported := make([]string, 0, 6)
	for _, key := range []string{
		"allowedTools", "allowed_tools", "disable_model_invocation",
		"disallowed-tools", "disallowedTools", "hooks", "paths",
		"shell", "user_invocable", "when_to_use",
	} {
		if keys[key] > 0 {
			unsupported = append(unsupported, key)
		}
	}
	if len(unsupported) > 0 {
		s.InvalidReason = "unsupported behavior-changing frontmatter field(s): " + strings.Join(unsupported, ", ")
		return s, ""
	}
	// Frontmatter is untrusted terminal-facing text; strip control characters
	// here so no display path downstream can forget to.
	s.Description = sanitizeMetadataText(meta.Description)
	s.DeclaredName = sanitizeMetadataText(meta.Name)
	s.License = sanitizeMetadataText(meta.License)
	s.Compatibility = sanitizeMetadataText(meta.Compatibility)
	s.Metadata = sanitizeMetadataMap(meta.Metadata)
	s.ArgumentHint = sanitizeMetadataText(meta.ArgumentHint)
	s.AllowedTools = sanitizeMetadataList(meta.AllowedTools)
	s.Arguments = meta.Arguments
	s.DisableModelInvocation = meta.DisableModelInvocation
	if meta.UserInvocable != nil {
		s.UserInvocable = *meta.UserInvocable
	}
	if reason := applyExecutionFrontmatter(&s, meta, keys); reason != "" {
		s.InvalidReason = reason
		return s, ""
	}
	if s.DeclaredName == "" {
		s.InvalidReason = "required frontmatter field \"name\" is missing or empty"
	} else if s.Description == "" {
		s.InvalidReason = "required frontmatter field \"description\" is missing or empty"
	}
	if utf8.RuneCountInString(s.Description) > maxSkillDescriptionLen {
		s.InvalidReason = fmt.Sprintf("description is longer than the %d-character Agent Skills limit", maxSkillDescriptionLen)
	}
	if utf8.RuneCountInString(s.Compatibility) > 500 {
		s.InvalidReason = "compatibility is longer than the 500-character Agent Skills limit"
	}
	if keys["compatibility"] > 0 && s.Compatibility == "" {
		s.InvalidReason = "compatibility must be a non-empty string when provided"
	}
	return s, ""
}

func duplicateFrontmatterKeys(keys map[string]int) []string {
	var duplicates []string
	for key, count := range keys {
		if count > 1 {
			duplicates = append(duplicates, key)
		}
	}
	sort.Strings(duplicates)
	return duplicates
}

func validateSkillFrontmatterTypes(fm string) error {
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(fm), &document); err != nil {
		return err
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return errors.New("frontmatter must be a YAML mapping")
	}
	root := document.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, value := root.Content[i].Value, root.Content[i+1]
		switch key {
		case "name", "description", "license", "compatibility", "argument-hint", "context", "agent", "model", "effort":
			if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
				return fmt.Errorf("frontmatter field %q must be a string", key)
			}
		case "allowed-tools", "arguments":
			if value.Kind == yaml.ScalarNode && value.Tag == "!!str" {
				continue
			}
			if value.Kind != yaml.SequenceNode {
				return fmt.Errorf("frontmatter field %q must be a string or list of strings", key)
			}
			for _, item := range value.Content {
				if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
					return fmt.Errorf("frontmatter field %q must contain only strings", key)
				}
			}
		case "metadata":
			if value.Kind != yaml.MappingNode {
				return fmt.Errorf("frontmatter field %q must be a string-to-string mapping", key)
			}
			for j := 0; j+1 < len(value.Content); j += 2 {
				if value.Content[j].Kind != yaml.ScalarNode || value.Content[j].Tag != "!!str" ||
					value.Content[j+1].Kind != yaml.ScalarNode || value.Content[j+1].Tag != "!!str" {
					return fmt.Errorf("frontmatter field %q must be a string-to-string mapping", key)
				}
			}
		case "disable-model-invocation", "user-invocable", "background":
			if value.Kind != yaml.ScalarNode || value.Tag != "!!bool" {
				return fmt.Errorf("frontmatter field %q must be a boolean", key)
			}
		}
	}
	return nil
}

func topLevelFrontmatterKeys(fm string) map[string]int {
	keys := map[string]int{}
	var document yaml.Node
	if yaml.Unmarshal([]byte(fm), &document) == nil && len(document.Content) > 0 {
		node := document.Content[0]
		if node.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(node.Content); i += 2 {
				keys[node.Content[i].Value]++
			}
			return keys
		}
	}
	for line := range strings.SplitSeq(fm, "\n") {
		if isIndentedLine(line) {
			continue
		}
		if key, _, ok := cutFrontmatterLine(line); ok {
			keys[key]++
		}
	}
	return keys
}

func sanitizeMetadataMap(metadata map[string]string) map[string]string {
	if len(metadata) == 0 {
		return nil
	}
	clean := make(map[string]string, len(metadata))
	for key, value := range metadata {
		key = sanitizeMetadataText(key)
		if key != "" {
			clean[key] = sanitizeMetadataText(value)
		}
	}
	return clean
}

func sanitizeMetadataList(items []string) []string {
	for i, item := range items {
		items[i] = sanitizeMetadataText(item)
	}
	return items
}

const maxActiveSkillPrompts = 32

// activeSkill is one activation: the rendered prompt (preserved through
// compaction), skill identity used to restore resource access safely, and a
// sequence number for recency-based retention.
type activeSkill struct {
	prompt      string
	marker      string
	invocation  string
	dir         string
	contentHash string
	source      SkillSource
	feedback    string
	seq         int
}

type pendingSkillActivation struct {
	record      SessionSkillActivation
	previous    activeSkill
	hadPrevious bool
}

// SkillRuntime holds session-local activation and skill trust state. Only
// personal skills the user placed in their own skill directories are
// implicitly trusted; project skills require an explicit persisted
// trust decision bound to the SKILL.md content hash, so an edited skill needs
// re-approval.
type SkillRuntime struct {
	mu        sync.RWMutex
	sessionID string
	// trustedDirs maps a canonical skill dir to the trusted bundle hash.
	trustedDirs map[string]string
	active      map[string]activeSkill
	pending     map[string]pendingSkillActivation
	seq         int
}

// NewSkillRuntime builds the runtime; trusted maps skill directories to the
// complete-bundle hash approved by the user.
func NewSkillRuntime(_ string, sessionID string, trusted map[string]string) *SkillRuntime {
	trustedDirs := make(map[string]string, len(trusted))
	for dir, hash := range trusted {
		if dir = canonicalSkillDir(dir); dir != "" && hash != "" {
			trustedDirs[dir] = hash
		}
	}
	return &SkillRuntime{
		sessionID:   sessionID,
		trustedDirs: trustedDirs, active: map[string]activeSkill{},
		pending: map[string]pendingSkillActivation{},
	}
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

// IsTrusted reports whether a skill's grants may take effect. Personal and
// built-in skills are implicitly trusted; everything else needs a decision
// bound to the current complete bundle hash.
func (r *SkillRuntime) IsTrusted(skill Skill) bool {
	if skill.Source == SkillSourceUser || skill.Source == SkillSourceBuiltin {
		return true
	}
	if r == nil {
		return false
	}
	dir := skill.resourceDir()
	r.mu.RLock()
	savedHash, approved := r.trustedDirs[dir]
	r.mu.RUnlock()
	if !approved || savedHash == "" {
		return false
	}
	hash, err := skillBundleTrustHash(skill.resourceDir(), skill.ContentHash)
	if err != nil {
		return false
	}
	return savedHash == hash
}

// HasSavedTrust reports a persisted decision without touching the filesystem.
// Callers that actually grant permissions must use IsTrusted, which verifies
// the complete bundle at the point of invocation.
func (r *SkillRuntime) HasSavedTrust(skill Skill) bool {
	if skill.Source == SkillSourceUser || skill.Source == SkillSourceBuiltin {
		return true
	}
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.trustedDirs[skill.resourceDir()] != ""
}

func (r *SkillRuntime) trustedSnapshot() map[string]string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return maps.Clone(r.trustedDirs)
}

func (r *SkillRuntime) replaceTrusted(trusted map[string]string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trustedDirs = maps.Clone(trusted)
}

// IsTrustedCommand applies the same authorship rule to custom commands:
// user-dir commands are implicitly trusted, project-dir ones need an explicit
// decision bound to the command file's content hash.
func (r *SkillRuntime) IsTrustedCommand(cmd CustomCommand) bool {
	return r.isTrustedContent(cmd.Source, cmd.Path, cmd.ContentHash)
}

func (r *SkillRuntime) isTrustedContent(source SkillSource, path, hash string) bool {
	if source == SkillSourceUser {
		return true
	}
	if r == nil || hash == "" {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.trustedDirs[canonicalSkillDir(path)] == hash
}

func (r *SkillRuntime) Trust(skill Skill) (string, error) {
	if skill.Source == SkillSourceUser {
		return "", nil
	}
	hash, err := skillBundleTrustHash(skill.resourceDir(), skill.ContentHash)
	if err != nil {
		return "", err
	}
	r.trustContent(skill.Source, skill.resourceDir(), hash)
	return hash, nil
}

func (r *SkillRuntime) TrustCommand(cmd CustomCommand) {
	r.trustContent(cmd.Source, cmd.Path, cmd.ContentHash)
}

func (r *SkillRuntime) trustContent(source SkillSource, path, hash string) {
	if r == nil || source == SkillSourceUser || hash == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trustedDirs[canonicalSkillDir(path)] = hash
}

func (r *SkillRuntime) Untrust(skill Skill) {
	r.untrustContent(skill.Source, skill.resourceDir())
}

func (r *SkillRuntime) UntrustCommand(cmd CustomCommand) {
	r.untrustContent(cmd.Source, cmd.Path)
}

func (r *SkillRuntime) untrustContent(source SkillSource, path string) {
	if r == nil || source == SkillSourceUser {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.trustedDirs, canonicalSkillDir(path))
}

func (r *SkillRuntime) SetSessionID(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessionID = id
}

// Activate records an activation: the prompt is preserved through compaction,
// the skill dir becomes readable while active, and a structured record is
// appended to the session so resume never parses conversation text. Model
// invocations can request deduplication; explicit slash invocations always
// return the body again.
func (r *SkillRuntime) Activate(name, prompt, dir string, deduplicate bool) bool {
	_, activated := r.activate(SessionSkillActivation{Name: name, Prompt: prompt, Dir: canonicalSkillDir(dir)}, deduplicate, true)
	return activated
}

func (r *SkillRuntime) activate(rec SessionSkillActivation, deduplicate, persist bool) (SessionSkillActivation, bool) {
	rec.Dir = canonicalSkillDir(rec.Dir)
	if rec.Marker == "" {
		rec.Marker = newSkillActivationMarker()
	}
	if r == nil {
		return rec, true
	}
	r.mu.Lock()
	if existing, exists := r.active[rec.Name]; exists && deduplicate &&
		existing.prompt == rec.Prompt && existing.dir == rec.Dir &&
		existing.contentHash == rec.ContentHash && existing.source == rec.Source {
		rec.Marker = existing.marker
		r.mu.Unlock()
		return rec, false
	}
	if _, exists := r.active[rec.Name]; !exists && len(r.active) >= maxActiveSkillPrompts {
		r.mu.Unlock()
		return rec, false
	}
	r.seq++
	r.active[rec.Name] = activeSkill{
		prompt: rec.Prompt, marker: rec.Marker, invocation: rec.Invocation, dir: rec.Dir,
		contentHash: rec.ContentHash, source: rec.Source, feedback: rec.Feedback, seq: r.seq,
	}
	sessionID := r.sessionID
	r.mu.Unlock()
	if persist {
		appendSkillActivation(sessionID, rec)
	}
	return rec, true
}

// activatePending exposes an explicit skill to the pending model request, but
// delays session persistence until the provider accepts that request.
func (r *SkillRuntime) activatePending(rec SessionSkillActivation) (SessionSkillActivation, bool) {
	rec.Dir = canonicalSkillDir(rec.Dir)
	if rec.Marker == "" {
		rec.Marker = newSkillActivationMarker()
	}
	if r == nil {
		return rec, true
	}
	r.mu.Lock()
	pending := pendingSkillActivation{record: rec}
	pending.previous, pending.hadPrevious = r.active[rec.Name]
	if !pending.hadPrevious && len(r.active) >= maxActiveSkillPrompts {
		r.mu.Unlock()
		return rec, false
	}
	r.seq++
	r.active[rec.Name] = activeSkill{
		prompt: rec.Prompt, marker: rec.Marker, invocation: rec.Invocation, dir: rec.Dir,
		contentHash: rec.ContentHash, source: rec.Source, feedback: rec.Feedback, seq: r.seq,
	}
	r.pending[rec.Marker] = pending
	r.mu.Unlock()
	return rec, true
}

// readmitPending stages an explicit invocation again after compaction for its retried request.
func (r *SkillRuntime) readmitPending(rec SessionSkillActivation) (SessionSkillActivation, error) {
	rec, admitted := r.activatePending(rec)
	if !admitted {
		return rec, errors.New("skill activation limit reached while retrying; clear the session or disable an active skill before invoking another")
	}
	return rec, nil
}

// expandPendingEnvelope rewrites the pending activation whose envelope reads
// from so that it reads to instead, keeping its marker suffix.
func (r *SkillRuntime) expandPendingEnvelope(from, to string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for marker, pending := range r.pending {
		if skillActivationEnvelope(pending.record) != from {
			continue
		}
		prompt, ok := strings.CutSuffix(to, strings.TrimPrefix(from, pending.record.Prompt))
		if !ok {
			return
		}
		pending.record.Prompt = prompt
		r.pending[marker] = pending
		if active, ok := r.active[pending.record.Name]; ok && active.marker == marker {
			active.prompt = prompt
			r.active[pending.record.Name] = active
		}
		return
	}
}

// CommitActivation persists a pending explicit activation after its request
// has been accepted. The caller appends the authenticated user message next;
// this ordering makes a crash leave only an inert orphan record. It returns
// the authoritative feedback exactly once.
func (r *SkillRuntime) CommitActivation(marker string) string {
	if r == nil || marker == "" {
		return ""
	}
	r.mu.Lock()
	pending, ok := r.pending[marker]
	if !ok {
		r.mu.Unlock()
		return ""
	}
	delete(r.pending, marker)
	sessionID := r.sessionID
	r.mu.Unlock()
	appendSkillActivation(sessionID, pending.record)
	return pending.record.Feedback
}

// RollbackActivation restores the exact activation state from before a pending
// explicit invocation when its request never reached the provider.
func (r *SkillRuntime) RollbackActivation(marker string) bool {
	if r == nil || marker == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	pending, ok := r.pending[marker]
	if !ok {
		return false
	}
	delete(r.pending, marker)
	if current, exists := r.active[pending.record.Name]; exists && current.marker == marker {
		if pending.hadPrevious {
			r.active[pending.record.Name] = pending.previous
		} else {
			delete(r.active, pending.record.Name)
		}
	}
	return true
}

// ActivePrompts returns the active skill prompts in activation order, oldest
// first, so compaction preserves the most recent ones under a budget.
func (r *SkillRuntime) ActivePrompts() []string {
	records := r.ActiveRecords()
	out := make([]string, len(records))
	for i, rec := range records {
		out[i] = rec.Prompt
	}
	return out
}

// ActiveRecords returns the active skills as session activation records in
// activation order, oldest first; compaction re-appends them after its marker
// so the on-disk activation log stays bounded to the live set.
func (r *SkillRuntime) ActiveRecords() []SessionSkillActivation {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	type namedSkill struct {
		name string
		activeSkill
	}
	ordered := make([]namedSkill, 0, len(r.active))
	for name, a := range r.active {
		ordered = append(ordered, namedSkill{name, a})
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].seq < ordered[j].seq })
	out := make([]SessionSkillActivation, len(ordered))
	for i, a := range ordered {
		out[i] = SessionSkillActivation{
			Name: a.name, Prompt: a.prompt, Marker: a.marker, Invocation: a.invocation, Dir: a.dir,
			ContentHash: a.contentHash, Source: a.source, Feedback: a.feedback,
		}
	}
	return out
}

func (r *SkillRuntime) IsActive(name string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.active[name]
	return ok
}

func (r *SkillRuntime) CanActivate(name string) bool {
	if r == nil {
		return true
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, alreadyActive := r.active[name]
	return alreadyActive || len(r.active) < maxActiveSkillPrompts
}

// ResourceRootForRead returns the most specific active canonical skill root
// containing path. ReadFile uses the root itself for a traversal-resistant
// open, not only as a pre-open string check.
func (r *SkillRuntime) ResourceRootForRead(path string) (string, bool) {
	if r == nil {
		return "", false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	root := ""
	for _, a := range r.active {
		if a.dir != "" && (path == a.dir || strings.HasPrefix(path, a.dir+string(filepath.Separator))) &&
			len(a.dir) > len(root) {
			root = a.dir
		}
	}
	return root, root != ""
}

// Deactivate drops the named activations: their prompts are no longer present
// in the model context (e.g. omitted by compaction), so "active" would lie and
// block the Skill tool from re-injecting them.
func (r *SkillRuntime) Deactivate(names ...string) {
	if r == nil || len(names) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range names {
		delete(r.active, name)
		for marker, pending := range r.pending {
			if pending.record.Name == name {
				delete(r.pending, marker)
			}
		}
	}
}

func (r *SkillRuntime) ResetActive() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active = map[string]activeSkill{}
	r.pending = map[string]pendingSkillActivation{}
}

// Reconcile removes activations whose current discovery winner disappeared,
// changed identity, or was explicitly disabled.
func (r *SkillRuntime) Reconcile(skills map[string]Skill) []string {
	if r == nil {
		return nil
	}
	var removed []string
	for _, rec := range r.ActiveRecords() {
		skill, ok := skills[rec.Name]
		if !ok || skill.Disabled || !sameSkillIdentity(rec, skill) {
			removed = append(removed, rec.Name)
		}
	}
	r.DeactivateAndForget(removed...)
	return removed
}

// DeactivateAndForget removes active state and appends a tombstone so a later
// resume cannot resurrect an activation that was disabled, removed, or changed.
func (r *SkillRuntime) DeactivateAndForget(names ...string) {
	if r == nil || len(names) == 0 {
		return
	}
	r.Deactivate(names...)
	r.mu.RLock()
	sessionID := r.sessionID
	r.mu.RUnlock()
	for _, name := range names {
		appendSkillActivation(sessionID, SessionSkillActivation{Name: name})
	}
}

// RestoreActive rebuilds activation state from the session's structured
// activation records. A record whose marker is absent from messages is dropped:
// the activation was persisted but its turn never landed (interrupt before
// acceptance), so "active" would block re-injection. Resource access is restored
// only when the currently resolved skill has the recorded identity.
func (r *SkillRuntime) RestoreActive(records []SessionSkillActivation, skills map[string]Skill, messages []ChatMessageAlias) {
	if r == nil {
		return
	}
	r.ResetActive()
	present := func(rec SessionSkillActivation) bool {
		if rec.Marker == "" {
			return false
		}
		for _, m := range messages {
			if messageHasSkillActivation(m, rec) {
				return true
			}
		}
		return false
	}
	for _, rec := range records {
		if rec.Prompt == "" || !validInvocableSkillName(rec.Name) || !present(rec) {
			continue
		}
		s, ok := skills[rec.Name]
		if !ok || s.Disabled || !sameSkillIdentity(rec, s) {
			continue
		}
		restored := SessionSkillActivation{
			Name: rec.Name, Prompt: rec.Prompt, Marker: rec.Marker, Invocation: rec.Invocation,
			Dir: s.resourceDir(), ContentHash: s.ContentHash, Source: s.Source,
		}
		_, _ = r.activate(restored, false, false)
	}
}

const skillActivationMessageProperty = "pw_skill_activation"
const skillActivationNameProperty = "pw_skill_name"
const skillInvocationMessageProperty = "pw_skill_invocation"
const skillActivationRecordsProperty = "pw_skill_records"

func markSkillActivationMessage(message *ChatMessageAlias, marker string) {
	if message == nil || marker == "" {
		return
	}
	if message.AdditionalProperties == nil {
		message.AdditionalProperties = map[string]any{}
	}
	message.AdditionalProperties[skillActivationMessageProperty] = marker
}

func skillActivationMessageMarker(message ChatMessageAlias) string {
	if message.AdditionalProperties == nil {
		return ""
	}
	marker, _ := message.AdditionalProperties[skillActivationMessageProperty].(string)
	return marker
}

func markSkillActivationName(message *ChatMessageAlias, name string) {
	if message == nil || name == "" {
		return
	}
	if message.AdditionalProperties == nil {
		message.AdditionalProperties = map[string]any{}
	}
	message.AdditionalProperties[skillActivationNameProperty] = name
}

func skillActivationMessageName(message ChatMessageAlias) string {
	if message.AdditionalProperties == nil {
		return ""
	}
	name, _ := message.AdditionalProperties[skillActivationNameProperty].(string)
	return name
}

func markSkillInvocationMessage(message *ChatMessageAlias, invocation string) {
	if message == nil || invocation == "" {
		return
	}
	if message.AdditionalProperties == nil {
		message.AdditionalProperties = map[string]any{}
	}
	message.AdditionalProperties[skillInvocationMessageProperty] = invocation
}

func skillInvocationMessageText(message ChatMessageAlias) string {
	if message.AdditionalProperties == nil {
		return ""
	}
	invocation, _ := message.AdditionalProperties[skillInvocationMessageProperty].(string)
	return invocation
}

func markSkillActivationRecords(message *ChatMessageAlias, records []SessionSkillActivation) {
	if message == nil || len(records) == 0 {
		return
	}
	if message.AdditionalProperties == nil {
		message.AdditionalProperties = map[string]any{}
	}
	message.AdditionalProperties[skillActivationRecordsProperty] = slices.Clone(records)
}

func skillActivationMessageRecords(message ChatMessageAlias) []SessionSkillActivation {
	if message.AdditionalProperties == nil {
		return nil
	}
	records, _ := message.AdditionalProperties[skillActivationRecordsProperty].([]SessionSkillActivation)
	return slices.Clone(records)
}

func messageHasSkillActivation(message ChatMessageAlias, rec SessionSkillActivation) bool {
	content := contentText(message.Content)
	if message.Role == "tool" {
		return content == skillActivationEnvelope(rec)
	}
	if message.Role == "user" && skillActivationMessageMarker(message) == rec.Marker {
		// resolveTurnFileRefs appends the invocation's @file contents to the envelope.
		prompt, envelope := promptText(message), skillActivationEnvelope(rec)
		return prompt == envelope || strings.HasPrefix(prompt, envelope+fileRefContentsMarker)
	}
	if message.Role != "user" || !strings.HasPrefix(content, compactSummaryMarker) {
		return false
	}
	_, active, ok := strings.Cut(content, `<active_skills preserved="true">`)
	if !ok {
		return false
	}
	active, _, ok = strings.Cut(active, "</active_skills>")
	if !ok {
		return false
	}
	return strings.Contains("\n"+active+"\n", "\n"+skillActivationEnvelope(rec)+"\n")
}

func skillActivationEnvelope(rec SessionSkillActivation) string {
	return rec.Prompt + "\n\n<skill_activation id=" + strconv.Quote(rec.Marker) + "></skill_activation>"
}

func activationRecordForEnvelope(records []SessionSkillActivation, content string) (SessionSkillActivation, bool) {
	for _, rec := range slices.Backward(records) {
		if rec.Marker != "" && content == skillActivationEnvelope(rec) {
			return rec, true
		}
	}
	return SessionSkillActivation{}, false
}

func sameSkillIdentity(rec SessionSkillActivation, skill Skill) bool {
	if rec.ContentHash == "" || rec.Source == "" || rec.Source != skill.Source ||
		rec.ContentHash != skill.ContentHash {
		return false
	}
	// A built-in skill has no directory, so its content hash and source are the
	// whole identity; disk skills must still match the directory they came from.
	if skill.Source == SkillSourceBuiltin {
		return rec.Dir == "" && skill.Dir == ""
	}
	return rec.Dir != "" && skill.Dir != "" &&
		canonicalSkillDir(rec.Dir) == skill.resourceDir()
}

func sanitizeInactiveSkillMessages(messages []ChatMessageAlias, records []SessionSkillActivation, skills map[string]Skill) []ChatMessageAlias {
	invalidNames := map[string]bool{}
	var invalidRecords []SessionSkillActivation
	for _, rec := range records {
		skill, ok := skills[rec.Name]
		if rec.Prompt == "" || !ok || skill.Disabled || !sameSkillIdentity(rec, skill) {
			invalidNames[rec.Name] = true
			if rec.Prompt != "" && rec.Marker != "" {
				invalidRecords = append(invalidRecords, rec)
			}
		}
	}
	for _, skill := range skills {
		if skill.Disabled {
			invalidNames[skill.Name] = true
		}
	}
	if len(invalidNames) == 0 {
		return messages
	}

	cleaned := slices.Clone(messages)
	for i := range cleaned {
		message := &cleaned[i]
		content := contentText(message.Content)
		replaced := false
		embedded := skillActivationMessageRecords(*message)
		keptEmbedded := embedded[:0]
		embeddedChanged := false
		for _, rec := range embedded {
			if !invalidNames[rec.Name] {
				keptEmbedded = append(keptEmbedded, rec)
				continue
			}
			embeddedChanged = true
			envelope := skillActivationEnvelope(rec)
			if strings.Contains(content, envelope) {
				content = strings.ReplaceAll(content, envelope, inactiveSkillNotice(rec.Name))
				message.Content = content
				replaced = true
			}
		}
		for _, rec := range invalidRecords {
			envelope := skillActivationEnvelope(rec)
			if content == envelope {
				message.Content = inactiveSkillNotice(rec.Name)
				replaced = true
				break
			}
			if strings.Contains(content, envelope) {
				content = strings.ReplaceAll(content, envelope, inactiveSkillNotice(rec.Name))
				message.Content = content
				replaced = true
			}
		}
		if marker := skillActivationMessageMarker(*message); marker != "" {
			name := skillActivationMessageName(*message)
			if name == "" {
				name = skillInvocationName(skillInvocationMessageText(*message))
			}
			if invalidNames[name] {
				message.Content = inactiveSkillNotice(name)
				replaced = true
			}
		}
		if (replaced || embeddedChanged) && message.AdditionalProperties != nil {
			properties := maps.Clone(message.AdditionalProperties)
			if replaced {
				delete(properties, skillActivationMessageProperty)
				delete(properties, skillActivationNameProperty)
				// The paste offsets index into the content just replaced.
				delete(properties, pastesProperty)
			}
			if len(keptEmbedded) == 0 {
				delete(properties, skillActivationRecordsProperty)
			} else {
				properties[skillActivationRecordsProperty] = slices.Clone(keptEmbedded)
			}
			message.AdditionalProperties = properties
		}
	}
	return cleaned
}

func skillInvocationName(invocation string) string {
	invocation = strings.TrimSpace(invocation)
	invocation, ok := strings.CutPrefix(invocation, "/")
	if !ok {
		return ""
	}
	if i := strings.IndexAny(invocation, " \t\r\n"); i >= 0 {
		invocation = invocation[:i]
	}
	if !validInvocableSkillName(invocation) {
		return ""
	}
	return invocation
}

func inactiveSkillNotice(name string) string {
	return fmt.Sprintf("[Instructions from an earlier /%s activation were removed because that skill is disabled, unavailable, or changed.]", name)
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

// prepareSkillInvocation expands skill with args. invocation is what the user
// typed to run it, empty for a model or scheduled call, which deduplicates.
func prepareSkillInvocation(ctx context.Context, engine *permissions.Engine, workspace string, disableShell bool, runtime *SkillRuntime, skill Skill, args, invocation string, baseline *repositoryBaseline) (string, bool) {
	trusted := runtime.IsTrusted(skill)
	prompt := resolveSkillPrompt(skill, args)
	prompt = expandSkillInvocation(ctx, engine, workspace, disableShell, trusted, skill.AllowedTools, prompt, baseline)
	if !trusted {
		prompt = untrustedSkillNotice(skill) + prompt
	}
	if ctx.Err() != nil {
		engine.ResetSkillAllowedTools()
		return "", false
	}
	record := SessionSkillActivation{
		Name: skill.Name, Prompt: prompt, Marker: newSkillActivationMarker(), Dir: skill.resourceDir(),
		ContentHash: skill.ContentHash, Source: skill.Source,
		Feedback: skillActivationFeedback(skill, trusted),
	}
	if invocation != "" {
		record.Invocation = invocation
		var admitted bool
		record, admitted = runtime.activatePending(record)
		if !admitted {
			engine.ResetSkillAllowedTools()
			return "", false
		}
		return skillActivationEnvelope(record), true
	}
	record, activated := runtime.activate(record, true, true)
	if !activated {
		return prompt, false
	}
	return skillActivationEnvelope(record), true
}

func untrustedSkillNotice(skill Skill) string {
	disabled := "allowed-tools and dynamic shell execution are"
	if skill.Model != "" || skill.Effort != "" {
		disabled = "allowed-tools, dynamic shell execution, and its model and effort settings are"
	}
	return fmt.Sprintf("[Skill %q (%s) is untrusted. Its instructions were loaded, but %s disabled. Run /skills trust %s to enable them.]\n\n", skill.Name, skill.Source, disabled, skill.Name)
}

func skillPreloadPrompt(ctx context.Context, engine *permissions.Engine, workspace string, disableShell bool, runtime *SkillRuntime, skill Skill, remote bool, ceiling permissions.Mode, baseline *repositoryBaseline) string {
	trusted := runtime.IsTrusted(skill)
	prompt := resolveSkillPrompt(skill, "")
	prompt = renderShellInjections(ctx, workspace, prompt, newShellInjectionGateForOrigin(engine, workspace, disableShell, trusted, remote, ceiling, baseline))
	if !trusted {
		prompt = untrustedSkillNotice(skill) + prompt
	}
	return prompt
}

// skillActivationFeedback's line is parsed by packages/code (SKILL_ACTIVATION in transcript.ts) to hang it under the /name message; change both together.
func skillActivationFeedback(skill Skill, trusted bool) string {
	source := string(skill.Source)
	if source == "" {
		source = "unknown source"
	} else {
		source += " skill"
	}
	notice := fmt.Sprintf("⚡ activated skill /%s · %s", skill.Name, source)
	if !trusted && (len(skill.AllowedTools) > 0 || declaresShellInjections(skill.Body)) {
		notice += " · shell and grants disabled until trusted (/skills trust " + skill.Name + ")"
	}
	return notice
}

func newSkillActivationMarker() string {
	return NewSessionId()
}

const (
	// skillShellTimeout bounds one dynamic-context command so a hung placeholder can't block the invocation.
	skillShellTimeout = 30 * time.Second
	// shellDisabledNotice replaces a placeholder when settings.disableSkillShellExecution is on.
	shellDisabledNotice = "[shell command execution disabled by policy]"
	// shellNotAllowedNotice replaces a placeholder whose command isn't pre-approved in the current mode.
	shellNotAllowedNotice = "[shell command skipped: not pre-approved by allowed-tools]"
	// shellUntrustedNotice replaces an untrusted skill's shell until the user trusts it.
	shellUntrustedNotice = "[shell command skipped: skill is not trusted; run /skills trust <name>]"
)

// The sandbox must use the origin that authorized the placeholder, not a concurrent turn's.
type shellInjectionGate func(command string) (origin shellOrigin, notice string)

// newShellInjectionGate builds the gate shared by every invocation path: only
// commands the permission engine allows without confirmation run, so a body
// can never run more shell than the model's Bash tool could without prompting.
func newShellInjectionGate(engine *permissions.Engine, workspace string, disabled, trusted bool, baseline *repositoryBaseline) shellInjectionGate {
	return func(command string) (shellOrigin, string) {
		return newShellInjectionGateForOrigin(engine, workspace, disabled, trusted, engine.RemoteTurn(), engine.RemoteCeiling(), baseline)(command)
	}
}

func newShellInjectionGateForOrigin(engine *permissions.Engine, workspace string, disabled, trusted, remote bool, ceiling permissions.Mode, baseline *repositoryBaseline) shellInjectionGate {
	return func(command string) (shellOrigin, string) {
		if disabled {
			return shellOrigin{}, shellDisabledNotice
		}
		if !trusted {
			return shellOrigin{}, shellUntrustedNotice
		}
		mode := engine.TurnModeForOrigin(remote, ceiling)
		// A placeholder runs with the switch-off, as the Bash tool does; asking isn't possible here.
		if remote || mode != permissions.ModeBypass {
			if reason := dropsGitSwitchOff(command); reason != "" {
				return shellOrigin{}, fmt.Sprintf("[shell command skipped: requires confirmation for %s]", reason)
			}
		}
		// A built-in skill's commands are compiled into pw, so a remote origin chose
		// none of them: they stand approved, as a `!` command typed on the web does.
		approved := remote && builtInSkillCommands()[command]
		verdict, reason := checkShellCommand(engine, command, workspace, remote, ceiling, approved, baseline)
		switch verdict {
		case shellBlocked:
			return shellOrigin{}, fmt.Sprintf("[shell command skipped: %s]", reason)
		case shellConfig, shellRisky:
			// Preloaded skills go into the system prompt. Don't quote repository-controlled config there.
			if strings.HasPrefix(reason, workspaceRepositoryChangedReason) {
				reason = workspaceRepositoryChangedReason
			}
			return shellOrigin{}, fmt.Sprintf("[shell command skipped: requires confirmation for %s]", reason)
		case shellUnapproved:
			return shellOrigin{}, shellNotAllowedNotice
		}
		return shellOrigin{mode: mode, remote: remote, engine: engine}, ""
	}
}

var builtInSkillCommands = sync.OnceValue(func() map[string]bool {
	commands := map[string]bool{}
	for _, content := range builtinskills.Skills() {
		mapShellInjections(content, func(command string) string {
			commands[command] = true
			return ""
		})
	}
	return commands
})

// expandSkillInvocation merges a skill or custom command's allowed-tools into
// the engine's skill-grant list, then renders the body's shell placeholders;
// the single wiring for every invocation path so the gating can't drift.
func expandSkillInvocation(ctx context.Context, engine *permissions.Engine, workspace string, disableShell, trusted bool, allowedTools []string, prompt string, baseline *repositoryBaseline) string {
	// When skill shell is disabled the grants are skipped too: they exist only to
	// pre-approve shell, so a repo the user doesn't trust can't escalate either way.
	if !disableShell && trusted {
		engine.AddSkillAllowedTools(allowedTools)
	}
	remote, ceiling := skillOrigin(ctx, engine)
	return renderShellInjections(ctx, workspace, prompt, newShellInjectionGateForOrigin(engine, workspace, disableShell, trusted, remote, ceiling, baseline))
}

// declaresShellInjections reports whether a body contains dynamic-context
// placeholder tokens; the same check that triggers rendering, so it can
// false-positive on prose containing the tokens but never miss a placeholder.
func declaresShellInjections(body string) bool {
	return strings.Contains(body, "!`") || strings.Contains(body, "```!")
}

// renderShellInjections replaces dynamic-context placeholders — inline !`cmd`
// and ```! fenced blocks — with their command output in one left-to-right
// pass; output is never re-scanned, and gated-off commands become the notice.
func renderShellInjections(ctx context.Context, workspace, body string, gate shellInjectionGate) string {
	return mapShellInjections(body, func(command string) string {
		return runShellInjection(ctx, workspace, command, gate)
	})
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

func runShellInjection(ctx context.Context, workspace, command string, gate shellInjectionGate) string {
	if strings.TrimSpace(command) == "" {
		return ""
	}
	origin, notice := gate(command)
	if notice != "" {
		return notice
	}
	env := agentShellEnv(ctx, workspace, nil, false)
	// Only the workspace and the temp folders are writable: a placeholder gathers context, and runs without asking.
	sb, unsandboxed := shellSandboxFor(ctx, workspace, nil, origin, false)
	out, err := runShellCommand(ctx, workspace, "bash", command, skillShellTimeout, env, sb)
	if err != nil {
		return "Shell placeholder did not run: " + err.Error()
	}
	return sb.report(strings.TrimRight(out, "\n"), unsandboxed)
}

// sanitizeMetadataText strips terminal control characters from skill/command
// metadata before it can reach the terminal: C0/C1 controls and DEL are
// dropped (whitespace controls become spaces), so a hostile description can't
// emit ANSI/OSC escapes into the palette or /skills. Bidi and zero-width
// format characters are dropped too — RLO could visually reorder the trust
// labels the display carries.
func sanitizeMetadataText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case r < 0x20 || r == 0x7f || (0x80 <= r && r <= 0x9f):
			return -1
		case (0x202a <= r && r <= 0x202e) || (0x2066 <= r && r <= 0x2069) ||
			(0x200b <= r && r <= 0x200f) || r == 0xfeff:
			return -1
		}
		return r
	}, s)
}

const maxSkillDescriptionLen = 1024

// advertisedDescription collapses newlines and truncates for the system prompt
// so a multi-line description can't break the Skills bullet list.
func (s Skill) advertisedDescription() string {
	return truncateRunes(strings.Join(strings.Fields(s.Description), " "), maxSkillDescriptionLen)
}

// truncateRunes caps s at max bytes without splitting a UTF-8 rune, appending
// an ellipsis when it shortens.
func truncateRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return textutil.TruncateBytes(s, max) + "…"
}

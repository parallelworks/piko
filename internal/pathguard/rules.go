package pathguard

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/pathfold"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
	"github.com/parallelworks/piko/settings"
)

// Rules are the ask or deny rules on file paths, anchored for one workspace.
type Rules []Rule

type Rule struct {
	Raw    string
	writes bool
	// patterns are the rule's absolute glob as written and with its literal directories resolved, folded as pathfold.Fold does.
	patterns []string
}

func Denials(engine *permissions.Engine, workspace string) Rules {
	if engine == nil {
		return nil
	}
	return anchorPathRules(engine.Denylist().PathRules(), workspace)
}

func anchorPathRules(rules []permissions.PathRule, workspace string) Rules {
	if len(rules) == 0 {
		return nil
	}
	home, _ := os.UserHomeDir()
	out := make(Rules, 0, len(rules))
	for _, r := range rules {
		written := anchorPathPattern(r.Pattern, filepath.ToSlash(workspace), filepath.ToSlash(home))
		patterns := []string{pathfold.Fold(written)}
		if canonical := pathfold.Fold(canonicalPattern(written)); canonical != patterns[0] {
			patterns = append(patterns, canonical)
		}
		out = append(out, Rule{Raw: r.Raw, writes: r.Writes, patterns: patterns})
	}
	return out
}

// anchorPathPattern makes a rule's path absolute: / and // from the root, ~/ from home, and anything else from the workspace, where a lone name such as .env or secrets/** matches at any depth.
func anchorPathPattern(pattern, workspace, home string) string {
	workspace, home = escapeGlob(workspace), escapeGlob(home)
	switch {
	case strings.HasPrefix(pattern, "/"):
		return path.Clean("/" + strings.TrimLeft(pattern, "/"))
	case pattern == "~":
		return home
	case strings.HasPrefix(pattern, "~/"):
		return path.Join(home, pattern[2:])
	case strings.HasPrefix(pattern, "./"):
		return path.Join(workspace, pattern[2:])
	}
	if name := strings.TrimSuffix(strings.TrimSuffix(pattern, "/**"), "/"); !strings.Contains(name, "/") {
		return path.Join(workspace, "**", pattern)
	}
	return path.Join(workspace, pattern)
}

// canonicalPattern resolves the symlinks in a pattern's literal leading directories, so /tmp/x also covers /private/tmp/x.
func canonicalPattern(pattern string) string {
	dir, rest := literalDir(pattern)
	prefix := escapeGlob(filepath.ToSlash(fspath.CanonicalizeAncestor(filepath.FromSlash(dir))))
	return path.Join(append([]string{prefix}, rest...)...)
}

// literalDir splits an absolute pattern at its first part with a glob: the directories before it, unescaped, and the parts from it on.
func literalDir(pattern string) (string, []string) {
	parts := strings.Split(pattern, "/")
	n := 1
	for n < len(parts) && !hasGlobMeta(parts[n]) {
		n++
	}
	return unescapeGlob("/" + path.Join(parts[1:n]...)), parts[n:]
}

// escapeGlob quotes what doublestar reads, braces included, so a workspace named a[1] matches only itself.
func escapeGlob(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`*?[]{}\`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func hasGlobMeta(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '*', '?', '[', '{':
			return true
		}
	}
	return false
}

// covers reports whether the rule matches p or a directory p is under.
func (d Rule) covers(p string) bool {
	p = pathfold.Fold(filepath.ToSlash(p))
	// macOS also reaches the data volume's files under /System/Volumes/Data, a firmlink no symlink resolution follows.
	if rest, ok := strings.CutPrefix(p, "/system/volumes/data/"); ok && d.coversFolded("/"+rest) {
		return true
	}
	return d.coversFolded(p)
}

func (d Rule) coversFolded(p string) bool {
	for _, pattern := range d.patterns {
		if !doublestar.ValidatePattern(pattern) {
			// A pattern that isn't a glob still guards the path it spells.
			if literal := unescapeGlob(pattern); p == literal || strings.HasPrefix(p, literal+"/") {
				return true
			}
			continue
		}
		if ok, _ := doublestar.Match(pattern, p); ok {
			return true
		}
		if ok, _ := doublestar.Match(pattern+"/**", p); ok {
			return true
		}
	}
	return false
}

// Match finds the rule covering a path a kind of access touches, checking it as requested and as resolved through symlinks; linked is set when only the resolved path matched.
func (ds Rules) Match(kind Access, requested, resolved string) (d Rule, linked, ok bool) {
	for _, linked := range []bool{false, true} {
		p := requested
		if linked {
			if resolved == requested {
				break
			}
			p = resolved
		}
		for _, d := range ds {
			if d.writes && kind == Read {
				continue
			}
			if d.covers(p) {
				return d, linked, true
			}
		}
	}
	return Rule{}, false, false
}

func deniedPathText(kind Access, path string, linked bool) string {
	verb := "read"
	if kind == Write {
		verb = "edit"
	}
	if linked {
		return "Permission to " + verb + " " + path + " has been denied (a deny rule covers where it leads through a symbolic link)."
	}
	return "Permission to " + verb + " " + path + " has been denied."
}

func (ds Rules) Refuse(workspace string, kind Access, requested, resolved string) string {
	requested = fspath.Abs(workspace, requested)
	if _, linked, ok := ds.Match(kind, requested, resolved); ok {
		return "Error: " + deniedPathText(kind, requested, linked)
	}
	return ""
}

// RefRefused says why the rules keep a file a prompt names from being attached; "" when none covers it.
func (ds Rules) RefRefused(workspace, requested, resolved string) string {
	_, linked, ok := ds.Match(Read, fspath.Abs(workspace, requested), resolved)
	switch {
	case !ok:
		return ""
	case linked:
		return "a deny rule covers where it leads through a symbolic link"
	}
	return "a deny rule covers it"
}

// WalkDenied reports whether a search leaves out a walked entry: a symlink is judged by its target too.
func (ds Rules) WalkDenied(p string, info os.FileInfo) bool {
	if len(ds) == 0 {
		return false
	}
	resolved := p
	if info != nil && info.Mode()&os.ModeSymlink != 0 {
		resolved = fspath.Canonicalize(p)
	}
	_, _, ok := ds.Match(Read, p, resolved)
	return ok
}

// SearchNote names the rules that can leave files out of a search under root. It names rules, never what they left out: a count of covered files that matched would let a pattern read what they hold.
func (ds Rules) SearchNote(root string) string {
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return ""
	}
	root = pathfold.Fold(root)
	var rules []string
	for _, d := range ds {
		if d.writes || slices.Contains(rules, d.Raw) {
			continue
		}
		if slices.ContainsFunc(d.patterns, func(p string) bool {
			dir, _ := literalDir(p)
			dir = filepath.FromSlash(dir)
			return fspath.Within(dir, root) || fspath.Within(root, dir)
		}) {
			rules = append(rules, d.Raw)
		}
	}
	if len(rules) == 0 {
		return ""
	}
	return "(Files these deny rules cover are left out: " + strings.Join(rules, ", ") + ")"
}

func (ds Rules) SearchDenied(p string) bool {
	if len(ds) == 0 {
		return false
	}
	info, _ := os.Lstat(p)
	return ds.WalkDenied(p, info)
}

// uncheckedDenyPathsReason confirms a command whose paths piko can't all read while a deny rule on paths could cover one.
const uncheckedDenyPathsReason = "names paths piko can't check against the deny rules"

// ShellDenials applies the deny rules to a command as bash would run it: refusal when it names a path a rule covers, and otherwise unchecked, the reason to ask first when a part only known as it runs could match a rule or, in bypass mode, when it writes a file ask and deny rules load from. A rule on a writing tool spares a command that only inspects.
func ShellDenials(engine *permissions.Engine, command string, overrides map[string]string, workspace, workdir string, mode permissions.Mode) (refusal, unchecked string) {
	if engine == nil {
		return "", ""
	}
	kind := shellAccess(command)
	var read *shellscan.Reading
	reading := func() shellscan.Reading {
		if read == nil {
			r := shellscan.Read(command, workdir, overrides)
			read = &r
		}
		return *read
	}
	reasons := []string{engine.Denylist().Unchecked(command, overrides)}
	// Bypass lifts the configuration guard, but not from the files ask and deny rules load from while one is set, since a write there could drop it.
	if mode == permissions.ModeBypass && kind == Write && HasAskOrDenyRules(engine) && namesRuleFile(reading(), workdir, workspace) {
		reasons = append(reasons, RuleFileReason)
	}
	ds := Denials(engine, workspace)
	if len(ds) == 0 {
		return "", joinReasons(reasons)
	}
	hit, open := ds.shellMatch(command, overrides, reading(), workdir, kind)
	if hit.ok {
		return deniedPathText(hit.access(), hit.path, hit.linked), ""
	}
	if open {
		reasons = append(reasons, uncheckedDenyPathsReason)
	}
	return "", joinReasons(reasons)
}

// shellAccess is how a command touches the paths it names: it reads them when it only inspects, and otherwise may write them.
func shellAccess(command string) Access {
	if permissions.ReadOnlyCommand(command) {
		return Read
	}
	return Write
}

// pathHit is a path a command names that a rule covers, as named; linked is set when only its resolved path is covered.
type pathHit struct {
	ok     bool
	rule   Rule
	path   string
	linked bool
}

// access is the kind of access the rule covers: a rule on a writing tool covers only writes.
func (h pathHit) access() Access {
	if h.rule.writes {
		return Write
	}
	return Read
}

// shellMatch finds the rule covering a path a command names, else reports open when a path only known as it runs could be covered by one.
func (ds Rules) shellMatch(command string, overrides map[string]string, paths shellscan.Reading, workdir string, kind Access) (hit pathHit, open bool) {
	if hit := ds.shellCovered(paths, workdir, kind); hit.ok {
		return hit, false
	}
	quoted, unread := permissions.RunTimeCode(command, overrides)
	// Quoted code runs only if something evaluates it, so a path it names asks first, as a Bash rule matching it does.
	open = unread || !paths.Complete || paths.UnboundVars || slices.ContainsFunc(quoted, func(code string) bool {
		held := shellscan.Read(code, workdir, overrides)
		return !held.Complete || held.UnboundVars || ds.shellCovered(held, workdir, kind).ok
	})
	return pathHit{}, open && slices.ContainsFunc(ds, func(d Rule) bool { return kind == Write || !d.writes })
}

// shellCovered is the first path a command's reading names that a rule covers.
func (ds Rules) shellCovered(paths shellscan.Reading, workdir string, kind Access) pathHit {
	seen := map[string]bool{}
	for _, named := range paths.Named {
		for _, value := range optionValues(named) {
			for _, candidate := range paths.Under(value) {
				requested := fspath.Abs(workdir, candidate)
				if seen[requested] {
					continue
				}
				seen[requested] = true
				if d, linked, ok := ds.Match(kind, requested, fspath.CanonicalizeAncestor(requested)); ok {
					return pathHit{ok: true, rule: d, path: requested, linked: linked}
				}
			}
		}
	}
	return pathHit{}
}

func joinReasons(reasons []string) string {
	return strings.Join(slices.DeleteFunc(reasons, func(r string) bool { return r == "" }), "; ")
}

const (
	// RuleFileReason confirms a write, in bypass mode too, into a settings file ask and deny rules load from.
	RuleFileReason = "edits a settings file the ask and deny rules load from"
	RuleFileDenied = "editing a settings file the ask and deny rules load from"
)

// HasAskOrDenyRules reports whether the session has ask or deny rules, which a write to the files they load from could drop.
func HasAskOrDenyRules(engine *permissions.Engine) bool {
	return len(engine.Denylist().Rules()) > 0 || len(engine.Asklist().Rules()) > 0
}

// namesRuleFile reports a command naming a file ask and deny rules load from, or a folder holding one, which a move or delete takes with it; the workspace itself is left out, since commands name it all the time.
func namesRuleFile(read shellscan.Reading, workdir, workspace string) bool {
	files := RuleFiles(workspace)
	if namesRoot(read, workdir, files) {
		return true
	}
	root := fspath.CanonicalizeAncestor(workspace)
	for resolved := range namedPaths(read, workdir) {
		if !strings.EqualFold(resolved, root) && slices.ContainsFunc(files, func(f string) bool { return fspath.UnderRoot(f, resolved) }) {
			return true
		}
	}
	return false
}

// RuleFiles are the settings files permission rules load from, code.json included before it exists, since writing it hides an older file.
func RuleFiles(workspace string) []string {
	var files []string
	if p, err := settings.ReadPath(); err == nil {
		files = append(files, fspath.CanonicalizeAncestor(p))
	}
	for _, layer := range config.Now(workspace).Layers() {
		if layer.Rules != "" && filepath.IsAbs(layer.Source) {
			files = append(files, fspath.CanonicalizeAncestor(layer.Source))
		}
	}
	return files
}

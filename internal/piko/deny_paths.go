package piko

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/grep"
	"github.com/parallelworks/piko/internal/pathfold"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/settings"
)

// pathRules are the ask or deny rules on file paths, anchored for one workspace.
type pathRules []pathRule

type pathRule struct {
	rule   string
	writes bool
	// patterns are the rule's absolute glob as written and with its literal directories resolved, folded as pathfold.Fold does.
	patterns []string
}

func newPathDenials(engine *permissions.Engine, workspace string) pathRules {
	if engine == nil {
		return nil
	}
	return anchorPathRules(engine.Denylist().PathRules(), workspace)
}

func anchorPathRules(rules []permissions.PathRule, workspace string) pathRules {
	if len(rules) == 0 {
		return nil
	}
	home, _ := os.UserHomeDir()
	out := make(pathRules, 0, len(rules))
	for _, r := range rules {
		written := anchorPathPattern(r.Pattern, filepath.ToSlash(workspace), filepath.ToSlash(home))
		patterns := []string{pathfold.Fold(written)}
		if canonical := pathfold.Fold(canonicalPattern(written)); canonical != patterns[0] {
			patterns = append(patterns, canonical)
		}
		out = append(out, pathRule{rule: r.Raw, writes: r.Writes, patterns: patterns})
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
func (d pathRule) covers(p string) bool {
	p = pathfold.Fold(filepath.ToSlash(p))
	// macOS also reaches the data volume's files under /System/Volumes/Data, a firmlink no symlink resolution follows.
	if rest, ok := strings.CutPrefix(p, "/system/volumes/data/"); ok && d.coversFolded("/"+rest) {
		return true
	}
	return d.coversFolded(p)
}

func (d pathRule) coversFolded(p string) bool {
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

// match finds the rule covering a path a kind of access touches, checking it as requested and as resolved through symlinks; linked is set when only the resolved path matched.
func (ds pathRules) match(kind accessKind, requested, resolved string) (d pathRule, linked, ok bool) {
	for _, linked := range []bool{false, true} {
		p := requested
		if linked {
			if resolved == requested {
				break
			}
			p = resolved
		}
		for _, d := range ds {
			if d.writes && kind == accessRead {
				continue
			}
			if d.covers(p) {
				return d, linked, true
			}
		}
	}
	return pathRule{}, false, false
}

func deniedPathText(kind accessKind, path string, linked bool) string {
	verb := "read"
	if kind == accessWrite {
		verb = "edit"
	}
	if linked {
		return "Permission to " + verb + " " + path + " has been denied (a deny rule covers where it leads through a symbolic link)."
	}
	return "Permission to " + verb + " " + path + " has been denied."
}

func (w *workspaceAccess) pathDenials(workspace string) pathRules {
	if w == nil {
		return nil
	}
	return newPathDenials(w.engine, workspace)
}

// denyPath is a file tool's error for a path a deny rule covers, as requested (made absolute, .. folded) or as resolved; "" when none does.
func (w *workspaceAccess) denyPath(workspace string, kind accessKind, requested, resolved string) string {
	if w != nil && kind == accessWrite {
		if refused := w.isolation.refuseWrite(resolved); refused != "" {
			return refused
		}
	}
	return w.pathDenials(workspace).refuse(workspace, kind, requested, resolved)
}

func (ds pathRules) refuse(workspace string, kind accessKind, requested, resolved string) string {
	requested = fspath.Abs(workspace, requested)
	if _, linked, ok := ds.match(kind, requested, resolved); ok {
		return "Error: " + deniedPathText(kind, requested, linked)
	}
	return ""
}

// refRefused says why the rules keep a file a prompt names from being attached; "" when none covers it.
func (ds pathRules) refRefused(workspace, requested, resolved string) string {
	_, linked, ok := ds.match(accessRead, fspath.Abs(workspace, requested), resolved)
	switch {
	case !ok:
		return ""
	case linked:
		return "a deny rule covers where it leads through a symbolic link"
	}
	return "a deny rule covers it"
}

const leadsOutsideReason = "it leads outside the workspace through a symbolic link"

// unattachedNotice tells the person that a file their prompt names isn't attached. The name is a code span, so it shows as it is.
func unattachedNotice(ref, reason string) string {
	name, fence := textutil.SanitizeMetadata(ref), "`"
	if strings.Contains(name, fence) {
		name = " " + name + " "
	}
	for strings.Contains(name, fence) {
		fence += "`"
	}
	return "*piko didn't attach " + fence + name + fence + ": " + reason + ".*\n"
}

// walkDenied reports whether a search leaves out a walked entry: a symlink is judged by its target too.
func (ds pathRules) walkDenied(p string, info os.FileInfo) bool {
	if len(ds) == 0 {
		return false
	}
	resolved := p
	if info != nil && info.Mode()&os.ModeSymlink != 0 {
		resolved = fspath.Canonicalize(p)
	}
	_, _, ok := ds.match(accessRead, p, resolved)
	return ok
}

// searchRows drops the rows of files a deny rule covers, and a "--" that leaves at an end or doubled.
func (ds pathRules) searchRows(rows []grep.Row) []grep.Row {
	if len(ds) == 0 {
		return rows
	}
	judged := map[string]bool{}
	var kept []grep.Row
	for _, row := range rows {
		if row.Path != "" {
			denied, ok := judged[row.Path]
			if !ok {
				denied = ds.searchDenied(row.Path)
				judged[row.Path] = denied
			}
			if denied {
				continue
			}
		}
		if row.Path == "" && (len(kept) == 0 || kept[len(kept)-1].Path == "") {
			continue
		}
		kept = append(kept, row)
	}
	if len(kept) > 0 && kept[len(kept)-1].Path == "" {
		kept = kept[:len(kept)-1]
	}
	return kept
}

// searchNote names the rules that can leave files out of a search under root. It names rules, never what they left out: a count of covered files that matched would let a pattern read what they hold.
func (ds pathRules) searchNote(root string) string {
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return ""
	}
	root = pathfold.Fold(root)
	var rules []string
	for _, d := range ds {
		if d.writes || slices.Contains(rules, d.rule) {
			continue
		}
		if slices.ContainsFunc(d.patterns, func(p string) bool {
			dir, _ := literalDir(p)
			dir = filepath.FromSlash(dir)
			return fspath.Within(dir, root) || fspath.Within(root, dir)
		}) {
			rules = append(rules, d.rule)
		}
	}
	if len(rules) == 0 {
		return ""
	}
	return "(Files these deny rules cover are left out: " + strings.Join(rules, ", ") + ")"
}

func withSearchNote(result, note string) string {
	if note == "" || result == "" {
		return result + note
	}
	return strings.TrimSuffix(result, "\n") + "\n" + note
}

func (ds pathRules) searchDenied(p string) bool {
	if len(ds) == 0 {
		return false
	}
	info, _ := os.Lstat(p)
	return ds.walkDenied(p, info)
}

// uncheckedDenyPathsReason confirms a command whose paths piko can't all read while a deny rule on paths could cover one.
const uncheckedDenyPathsReason = "names paths piko can't check against the deny rules"

// shellDenials applies the deny rules to a command as bash would run it: refusal when it names a path a rule covers, and otherwise unchecked, the reason to ask first when a part only known as it runs could match a rule or, in bypass mode, when it writes a file ask and deny rules load from. A rule on a writing tool spares a command that only inspects.
func shellDenials(engine *permissions.Engine, command string, overrides map[string]string, workspace, workdir string, mode permissions.Mode) (refusal, unchecked string) {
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
	if mode == permissions.ModeBypass && kind == accessWrite && hasAskOrDenyRules(engine) && namesRuleFile(reading(), workdir, workspace) {
		reasons = append(reasons, ruleFileReason)
	}
	ds := newPathDenials(engine, workspace)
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
func shellAccess(command string) accessKind {
	if permissions.ReadOnlyCommand(command) {
		return accessRead
	}
	return accessWrite
}

// pathHit is a path a command names that a rule covers, as named; linked is set when only its resolved path is covered.
type pathHit struct {
	ok     bool
	rule   pathRule
	path   string
	linked bool
}

// access is the kind of access the rule covers: a rule on a writing tool covers only writes.
func (h pathHit) access() accessKind {
	if h.rule.writes {
		return accessWrite
	}
	return accessRead
}

// shellMatch finds the rule covering a path a command names, else reports open when a path only known as it runs could be covered by one.
func (ds pathRules) shellMatch(command string, overrides map[string]string, paths shellscan.Reading, workdir string, kind accessKind) (hit pathHit, open bool) {
	if hit := ds.shellCovered(paths, workdir, kind); hit.ok {
		return hit, false
	}
	quoted, unread := permissions.RunTimeCode(command, overrides)
	// Quoted code runs only if something evaluates it, so a path it names asks first, as a Bash rule matching it does.
	open = unread || !paths.Complete || paths.UnboundVars || slices.ContainsFunc(quoted, func(code string) bool {
		held := shellscan.Read(code, workdir, overrides)
		return !held.Complete || held.UnboundVars || ds.shellCovered(held, workdir, kind).ok
	})
	return pathHit{}, open && slices.ContainsFunc(ds, func(d pathRule) bool { return kind == accessWrite || !d.writes })
}

// shellCovered is the first path a command's reading names that a rule covers.
func (ds pathRules) shellCovered(paths shellscan.Reading, workdir string, kind accessKind) pathHit {
	seen := map[string]bool{}
	for _, named := range paths.Named {
		for _, value := range optionValues(named) {
			for _, candidate := range paths.Under(value) {
				requested := fspath.Abs(workdir, candidate)
				if seen[requested] {
					continue
				}
				seen[requested] = true
				if d, linked, ok := ds.match(kind, requested, fspath.CanonicalizeAncestor(requested)); ok {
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
	// ruleFileReason confirms a write, in bypass mode too, into a settings file ask and deny rules load from.
	ruleFileReason = "edits a settings file the ask and deny rules load from"
	ruleFileDenied = "editing a settings file the ask and deny rules load from"
)

// hasAskOrDenyRules reports whether the session has ask or deny rules, which a write to the files they load from could drop.
func hasAskOrDenyRules(engine *permissions.Engine) bool {
	return len(engine.Denylist().Rules()) > 0 || len(engine.Asklist().Rules()) > 0
}

// namesRuleFile reports a command naming a file ask and deny rules load from, or a folder holding one, which a move or delete takes with it; the workspace itself is left out, since commands name it all the time.
func namesRuleFile(read shellscan.Reading, workdir, workspace string) bool {
	files := ruleFiles(workspace)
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

// ruleFiles are the settings files permission rules load from, code.json included before it exists, since writing it hides an older file.
func ruleFiles(workspace string) []string {
	var files []string
	if p, err := settings.ReadPath(); err == nil {
		files = append(files, fspath.CanonicalizeAncestor(p))
	}
	for _, layer := range config.Layers(workspace) {
		if layer.Rules != "" && filepath.IsAbs(layer.Source) {
			files = append(files, fspath.CanonicalizeAncestor(layer.Source))
		}
	}
	return files
}

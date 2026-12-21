package gitguard

import (
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitindex"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/shellscan"
)

const (
	// ProgramConfigReason confirms a git command writing config that names a program git runs later, where no review sees it run.
	ProgramConfigReason = "sets git config that names a program for git to run"
	// ProgrammedRepositoryReason confirms git on a repository other than the workspace's own whose config or hooks name a program, which may have come with files no review read, such as an archive's.
	ProgrammedRepositoryReason = "runs git on a repository whose config or hooks name a program"
)

// gitProgramSections are the sections whose every key is, or sets up, a command, helper, driver or tool git runs, or more config to read: git-config(1), gitattributes(5) and git-hook(1).
var gitProgramSections = map[string]bool{
	"alias": true, "browser": true, "credential": true, "diff": true, "difftool": true, "filter": true,
	"gpg": true, "guitool": true, "hook": true, "include": true, "includeif": true, "instaweb": true,
	"man": true, "merge": true, "mergetool": true, "pager": true, "sendemail": true, "ssh": true,
}

// gitProgramKeys are the keys in other sections whose value is a program git runs, a hooks or template directory, more config to read, or whether git may run a command a URL names; * stands for any subsection.
var gitProgramKeys = map[string]bool{
	"core.fsmonitor": true, "core.hookspath": true, "core.sshcommand": true, "core.gitproxy": true,
	"core.askpass": true, "core.editor": true, "core.pager": true, "core.alternaterefscommand": true,
	"sequence.editor": true, "interactive.difffilter": true, "imap.tunnel": true, "help.browser": true,
	"web.browser": true, "gc.recentobjectshook": true, "uploadpack.packobjectshook": true,
	"init.templatedir": true, "extensions.worktreeconfig": true, "protocol.allow": true, "protocol.*.allow": true,
	"remote.*.uploadpack": true, "remote.*.receivepack": true, "remote.*.vcs": true, "submodule.*.update": true,
	"trailer.*.command": true, "trailer.*.cmd": true, "tar.*.command": true, "svn.authorsprog": true,
}

func gitProgramKey(key string) bool {
	key = strings.ToLower(key)
	section, rest, ok := strings.Cut(key, ".")
	if !ok {
		return false
	}
	if gitProgramSections[section] {
		return true
	}
	if i := strings.LastIndexByte(rest, '.'); i >= 0 {
		key = section + ".*" + rest[i:]
	}
	return gitProgramKeys[key]
}

func namesGitProgram(key, value string) bool {
	// git reads a padded true as a hook's path, not a boolean.
	if strings.EqualFold(key, "core.fsmonitor") && gitBoolean(value) && strings.TrimSpace(value) == value {
		return false
	}
	return gitProgramKey(key)
}

func gitBoolean(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "true", "false", "yes", "no", "on", "off", "1", "0":
		return true
	}
	return false
}

// gitProgramSettings are the keys whose value is a program git runs or more config for it to read, from git-config(1). A repository's ordinary settings such as merge.ff, diff.algorithm or gpg.format are left out so they don't ask on every git status.
var gitProgramSettings = []*regexp.Regexp{
	regexp.MustCompile(`^core\.(?:sshcommand|pager|editor|gitproxy|askpass|alternaterefscommand)$`),
	regexp.MustCompile(`^diff\.external$`),
	regexp.MustCompile(`^diff\..+\.(?:command|textconv)$`),
	regexp.MustCompile(`^(?:difftool|mergetool|browser|man)\..+\.(?:cmd|path)$`),
	regexp.MustCompile(`^merge\..+\.driver$`),
	regexp.MustCompile(`^filter\..+\.(?:clean|smudge|process)$`),
	regexp.MustCompile(`^(?:sequence\.editor|interactive\.difffilter|imap\.tunnel|init\.templatedir|uploadpack\.packobjectshook)$`),
	regexp.MustCompile(`^credential\.(?:.+\.)?helper$`),
	regexp.MustCompile(`^gpg\.(?:.+\.)?program$|^gpg\.ssh\.defaultkeycommand$`),
	regexp.MustCompile(`^include\.path$|^includeif\..+\.path$`),
	regexp.MustCompile(`^(?:trailer\..+\.(?:command|cmd)|guitool\..+\.cmd|hook\..+\.command)$`),
	regexp.MustCompile(`^remote\..+\.(?:uploadpack|receivepack|vcs)$`),
	regexp.MustCompile(`^(?:sendemail|instaweb)\.`),
}

// ConfigRunsProgram reports a key a repository's config sets, to value, that has git run a program or read more config, by what git does with the value: an alias or a submodule's update only runs a program when it starts with !, a pager setting or core.fsmonitor only when it isn't a boolean, and a protocol setting matters unless it forbids it.
func ConfigRunsProgram(key, value string) bool {
	key = strings.ToLower(key)
	switch {
	case key == "core.fsmonitor" || strings.HasPrefix(key, "pager."):
		return !gitBoolean(value)
	case strings.HasPrefix(key, "alias.") || strings.HasPrefix(key, "submodule.") && strings.HasSuffix(key, ".update"):
		return strings.HasPrefix(strings.TrimSpace(value), "!")
	case key == "protocol.allow" || strings.HasPrefix(key, "protocol.") && strings.HasSuffix(key, ".allow"):
		// ext:: and fd:: URLs run commands, and git allows them only when told to.
		return !strings.EqualFold(strings.TrimSpace(value), "never") && (key == "protocol.allow" || key == "protocol.ext.allow" || key == "protocol.fd.allow")
	}
	return slices.ContainsFunc(gitProgramSettings, func(re *regexp.Regexp) bool { return re.MatchString(key) })
}

// SetsProgram says why a git call in command, run from workdir with these environment overrides, writes config that names a program, as ProgramConfigReason and the key or template it writes; "" when none does.
func SetsProgram(command, workdir string, overrides map[string]string) string {
	if writes := gitProgramWrites(command, workdir, overrides); len(writes) > 0 {
		return ProgramConfigReason + ": " + writes[0].what
	}
	return ""
}

// ConfigPrograms are the key, lowercased, and value of each setting a git call in command writes that names a program; a template directory, which has neither, is left out.
func ConfigPrograms(command, workdir string) [][2]string {
	var out [][2]string
	for _, w := range gitProgramWrites(command, workdir, nil) {
		if w.key != "" {
			out = append(out, [2]string{w.key, w.value})
		}
	}
	return out
}

// gitProgramWrite is config a git call writes that names a program: its key, lowercased, and value, both empty for a template directory, and what a confirmation names.
type gitProgramWrite struct {
	key, value, what string
}

func gitProgramWrites(command, workdir string, overrides map[string]string) []gitProgramWrite {
	var out []gitProgramWrite
	for _, call := range shellscan.Read(command, workdir, overrides).GitCalls {
		switch call.Sub {
		case "config":
			out = append(out, configWrites(call)...)
		case "clone", "init":
			out = append(out, newRepositoryWrites(call)...)
		}
	}
	return out
}

// programSetting is key set to value when it names a program; a computed call's value isn't known until it runs.
func programSetting(key, value string, computed bool) (gitProgramWrite, bool) {
	if namesGitProgram(key, value) || computed && gitProgramKey(key) {
		key = strings.ToLower(key)
		return gitProgramWrite{key: key, value: value, what: key}, true
	}
	return gitProgramWrite{}, false
}

var (
	// gitConfigReads are git config's options that read, unset, rename or edit rather than set.
	gitConfigReads = map[string]bool{
		"--get": true, "--get-all": true, "--get-regexp": true, "--get-urlmatch": true, "--get-color": true,
		"--get-colorbool": true, "-l": true, "--list": true, "--unset": true, "--unset-all": true,
		"--rename-section": true, "--remove-section": true, "-e": true, "--edit": true,
	}
	gitConfigValueOptions = map[string]bool{
		"--file": true, "--blob": true, "--type": true, "--default": true, "--comment": true, "--value": true,
	}
)

func configWrites(call shellscan.GitCall) []gitProgramWrite {
	args := call.Args
	if len(args) > 0 {
		switch args[0] {
		case "set":
			args = args[1:]
		case "get", "list", "unset", "rename-section", "remove-section", "edit":
			return nil
		}
	}
	var operands []string
scan:
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			operands = append(operands, args[i+1:]...)
			break scan
		case gitConfigReads[arg]:
			return nil
		case strings.HasPrefix(arg, "--"):
			if gitConfigValueOptions[arg] {
				i++
			}
		case len(arg) > 1 && arg[0] == '-':
		cluster:
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'l', 'e':
					return nil
				case 'f', 't':
					if j == len(arg)-1 {
						i++
					}
					break cluster
				}
			}
		default:
			operands = append(operands, arg)
		}
	}
	// An option piko doesn't know may take the word after it, so each pair of neighbours is read as a key and its value.
	var out []gitProgramWrite
	for i := 0; i+1 < len(operands); i++ {
		if w, ok := programSetting(operands[i], operands[i+1], call.Computed); ok {
			out = append(out, w)
		}
	}
	return out
}

// The long options of git clone and git init that take a value, from git-clone(1) and git-init(1); git takes any unambiguous prefix of one.
var (
	cloneValueOptions = []string{
		"bundle-uri", "branch", "config", "depth", "filter", "jobs", "origin", "ref-format", "reference",
		"reference-if-able", "revision", "separate-git-dir", "server-option", "shallow-exclude", "shallow-since",
		"template", "upload-pack",
	}
	initValueOptions = []string{"initial-branch", "object-format", "ref-format", "separate-git-dir", "template"}
)

func newRepositoryWrites(call shellscan.GitCall) []gitProgramWrite {
	var out []gitProgramWrite
	template := func(what, dir string) {
		switch {
		case dir != "":
			out = append(out, gitProgramWrite{what: what + " " + dir})
		case call.Computed:
			out = append(out, gitProgramWrite{what: what})
		}
	}
	for _, setting := range call.Config {
		if key, dir, _ := strings.Cut(setting, "="); strings.EqualFold(key, "init.templatedir") {
			template("init.templatedir", dir)
		}
	}
	clone := call.Sub == "clone"
	longValues, shortValues := initValueOptions, "b"
	if clone {
		longValues, shortValues = cloneValueOptions, "bcjou"
	}
	setting := func(value string) {
		key, v, _ := strings.Cut(value, "=")
		if w, ok := programSetting(key, v, call.Computed); ok {
			out = append(out, w)
		}
	}
	args := call.Args
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			continue
		}
		if long, ok := strings.CutPrefix(arg, "--"); ok {
			name, value, inline := strings.Cut(long, "=")
			if name == "" {
				continue
			}
			if !inline && i+1 < len(args) && slices.ContainsFunc(longValues, func(o string) bool { return strings.HasPrefix(o, name) }) {
				i++
				value = args[i]
			}
			switch {
			case strings.HasPrefix("template", name):
				template("--template", value)
			case clone && strings.HasPrefix("config", name):
				setting(value)
			}
			continue
		}
		for j := 1; j < len(arg); j++ {
			if !strings.ContainsRune(shortValues, rune(arg[j])) {
				continue
			}
			value := arg[j+1:]
			if value == "" && i+1 < len(args) {
				i++
				value = args[i]
			}
			if arg[j] == 'c' {
				setting(value)
			}
			break
		}
	}
	return out
}

// hookUse is which hooks a command's git calls may run.
type hookUse int

const (
	noHooks hookUse = iota
	// indexHooks is post-index-change alone, which git status, git diff and git describe --dirty run as they refresh the index.
	indexHooks
	allHooks
)

// hooklessGit are subcommands that run no hook, checked against git 2.55.
var hooklessGit = map[string]bool{
	"log": true, "show": true, "rev-parse": true, "ls-files": true, "ls-tree": true, "grep": true, "blame": true,
	"cat-file": true, "rev-list": true, "name-rev": true, "shortlog": true, "for-each-ref": true,
	"merge-base": true, "check-ignore": true, "check-attr": true, "count-objects": true, "version": true,
	"help": true, "var": true, "config": true,
}

func gitHookUse(calls []shellscan.GitCall) hookUse {
	use := noHooks
	for _, call := range calls {
		switch {
		case call.Sub == "" || hooklessGit[call.Sub]:
		case call.Sub == "status" || call.Sub == "diff" || call.Sub == "describe":
			use = max(use, indexHooks)
		default:
			return allHooks
		}
	}
	return use
}

// gitHookNames are the hooks git runs, from githooks(5).
var gitHookNames = []string{
	"applypatch-msg", "pre-applypatch", "post-applypatch", "pre-commit", "pre-merge-commit", "prepare-commit-msg",
	"commit-msg", "post-commit", "pre-rebase", "post-checkout", "post-merge", "pre-push", "pre-receive", "update",
	"proc-receive", "post-receive", "post-update", "reference-transaction", "push-to-checkout", "pre-auto-gc",
	"post-rewrite", "sendemail-validate", "fsmonitor-watchman", "p4-changelist", "p4-prepare-changelist",
	"p4-post-changelist", "p4-pre-submit", "post-index-change",
}

// HookNames lists the hooks git runs, from githooks(5).
func HookNames() iter.Seq[string] { return slices.Values(gitHookNames) }

const (
	// MaxSubmodules caps the repositories read for one repository git uses: it and its submodules.
	MaxSubmodules = 64
	// maxModuleDirs caps the folders read looking for one repository's submodules.
	maxModuleDirs = 256
	// maxSubmodulePaths caps the paths an index or .gitmodules records that are looked at for a submodule, most of which may not be checked out; MaxSubmodules caps those that are.
	maxSubmodulePaths = 1024
)

// commandGit is what a command sets for the git it runs that changes where git finds a repository's submodules: an index (GIT_INDEX_FILE) and a working tree (--work-tree, GIT_WORK_TREE). They apply to the repository git uses, not to its submodules.
type commandGit struct {
	indexFiles, workTrees []string
}

// programmedRepository says what in a repository's config or hooks, or a submodule's, names a program git could run for these calls; "" when nothing does. git status and git diff run git in each submodule too.
func programmedRepository(repo Repository, use hookUse, set commandGit) string {
	pending, seen := []Repository{repo}, map[string]bool{}
	for len(pending) > 0 {
		next := pending[0]
		pending = pending[1:]
		if seen[next.GitDir] {
			continue
		}
		if len(seen) == MaxSubmodules {
			return repo.GitDir + " has more submodules than piko reads"
		}
		seen[next.GitDir] = true
		if what := programmedGitDir(next, use); what != "" {
			return what
		}
		var own commandGit
		if next.GitDir == repo.GitDir {
			own = set
		}
		subs, problem := submodules(next, own)
		if problem != "" {
			return problem
		}
		pending = append(pending, subs...)
	}
	return ""
}

// submodules are the repositories of repo's submodules: those in its modules folder, where git keeps them, and those its index or .gitmodules places in its working tree. The index is what git status and git diff go by; .gitmodules need not list a submodule it records. Says why when piko can't read them all.
func submodules(repo Repository, set commandGit) ([]Repository, string) {
	tooMany := repo.GitDir + " has more submodules than piko reads"
	out, ok := ModuleRepositories(gitrepo.CommonDir(repo.GitDir))
	if !ok {
		return nil, tooMany
	}
	// git takes its working tree from the command, the repository's core.worktree, or where it found the repository; each is read, as which applies depends on how the command found it.
	roots, hashLen := slices.Clone(set.workTrees), 20
	if repo.WorkTree != "" {
		roots = append(roots, repo.WorkTree)
	}
	common := filepath.Join(gitrepo.CommonDir(repo.GitDir), "config")
	// With extensions.worktreeConfig, git reads core.worktree from config.worktree too.
	for _, config := range []string{common, filepath.Join(repo.GitDir, "config.worktree")} {
		entries, complete := ConfigEntries(config)
		if !complete {
			return nil, config + " is larger than piko reads"
		}
		for _, entry := range entries {
			switch {
			case config == common && entry.Key == "extensions.objectformat" && strings.EqualFold(entry.Value, "sha256"):
				hashLen = 32
			case entry.Key == "core.worktree" && entry.Value != "":
				// A relative one is read from the git directory.
				roots = append(roots, fspath.Abs(repo.GitDir, entry.Value))
			}
		}
	}
	indexes := []string{filepath.Join(repo.GitDir, "index")}
	for _, file := range set.indexFiles {
		if filepath.IsAbs(file) {
			indexes = append(indexes, file)
			continue
		}
		// git reads a relative one from the working tree's root.
		for _, root := range roots {
			indexes = append(indexes, filepath.Join(root, file))
		}
	}
	var paths []string
	for _, index := range indexes {
		links, ok := gitindex.Submodules(index, repo.GitDir, hashLen)
		if !ok {
			return nil, index + " is an index piko can't read"
		}
		paths = append(paths, links...)
	}
	for _, root := range roots {
		modules := filepath.Join(root, ".gitmodules")
		entries, complete := ConfigEntries(modules)
		if !complete {
			return nil, modules + " is larger than piko reads"
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Key, "submodule.") && strings.HasSuffix(entry.Key, ".path") && entry.Value != "" {
				paths = append(paths, entry.Value)
			}
		}
	}
	slices.Sort(paths)
	if paths = slices.Compact(paths); len(paths) > maxSubmodulePaths {
		return nil, tooMany
	}
	for _, root := range roots {
		for _, path := range paths {
			dir := filepath.Join(root, path)
			dotGit := filepath.Join(dir, ".git")
			info, err := os.Lstat(dotGit)
			switch {
			case err != nil:
			case info.IsDir():
				if gitrepo.ShapedLikeGitDir(dotGit) {
					out = append(out, Repository{GitDir: dotGit, WorkTree: dir})
				}
			default:
				if target, ok := gitrepo.LinkTarget(dotGit); ok {
					out = append(out, Repository{GitDir: target, WorkTree: dir})
				}
			}
		}
	}
	return out, ""
}

// ModuleRepositories are the submodule repositories git keeps in common's modules folder; false when there are more folders than piko reads.
func ModuleRepositories(common string) ([]Repository, bool) {
	var out []Repository
	dirs, visited := []string{filepath.Join(common, "modules")}, 0
	for len(dirs) > 0 {
		entries, _ := os.ReadDir(dirs[0])
		parent := dirs[0]
		dirs = dirs[1:]
		for _, entry := range entries {
			dir := filepath.Join(parent, entry.Name())
			if info, err := os.Stat(dir); err != nil || !info.IsDir() {
				continue
			}
			if visited++; visited > maxModuleDirs {
				return nil, false
			}
			if gitrepo.ShapedLikeGitDir(dir) {
				out = append(out, Repository{GitDir: dir})
			}
			// A submodule named a/b is kept in modules/a/b, below a folder git doesn't take for a repository.
			if !gitrepo.IsGitDir(dir) {
				dirs = append(dirs, dir)
			}
		}
	}
	return out, true
}

// programmedGitDir says what in one repository's config or hooks names a program git could run for these calls; "" when nothing does.
func programmedGitDir(repo Repository, use hookUse) string {
	common := gitrepo.CommonDir(repo.GitDir)
	hooks := filepath.Join(common, "hooks")
	for _, file := range []string{filepath.Join(common, "config"), filepath.Join(repo.GitDir, "config.worktree")} {
		entries, complete := ConfigEntries(file)
		if !complete {
			return file + " is larger than piko reads"
		}
		for _, entry := range entries {
			if entry.Key == "core.hookspath" {
				// Judged by the hooks it holds, below: a hooks folder only matters to a command that runs hooks.
				hooks = HooksPath(entry.Value, repo)
				continue
			}
			if ConfigRunsProgram(entry.Key, entry.Value) {
				return fmt.Sprintf("%s sets %s", file, entry.Key)
			}
		}
	}
	if hook := runnableHook(hooks, use); hook != "" {
		return hook + " is a hook git may run"
	}
	return ""
}

// HooksPath is where a core.hooksPath value points: a relative one from the working tree's root, where git runs hooks.
func HooksPath(value string, repo Repository) string {
	if rest, ok := strings.CutPrefix(value, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	if filepath.IsAbs(value) {
		return value
	}
	root := repo.WorkTree
	if root == "" {
		root = filepath.Dir(repo.GitDir)
	}
	return filepath.Join(root, value)
}

// runnableHook is the first hook in dir that git would run for these calls, "" for none.
func runnableHook(dir string, use hookUse) string {
	names := gitHookNames
	switch use {
	case noHooks:
		return ""
	case indexHooks:
		names = []string{"post-index-change"}
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		// git ignores a hook it can't execute, but on Windows.
		if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			continue
		}
		return path
	}
	return ""
}

// ConfigEntry is a key a git config file sets, lowercased, and its value.
type ConfigEntry struct {
	Key, Value string
}

// maxGitConfigBytes caps what is read of one git config file.
const maxGitConfigBytes = 1 << 20

// ConfigEntries reads the keys a git config file sets, as git parses it; nothing for a file that doesn't exist or isn't a regular file, and false for one larger than maxGitConfigBytes, whose rest git reads too.
func ConfigEntries(path string) ([]ConfigEntry, bool) {
	text, ok := readFileCapped(path, maxGitConfigBytes+1)
	if !ok {
		return nil, true
	}
	if len(text) > maxGitConfigBytes {
		return nil, false
	}
	return parseGitConfig(text), true
}

func parseGitConfig(text string) []ConfigEntry {
	settings := parseGitConfigSettings(text)
	out := make([]ConfigEntry, 0, len(settings))
	for _, s := range settings {
		out = append(out, ConfigEntry{Key: s.key(), Value: s.value})
	}
	return out
}

// gitConfigSetting is a key a config file sets as written there: its section and name lowercased, as git reads them, and its subsection as written, which git compares case-sensitively.
type gitConfigSetting struct {
	section, subsection, name, value string
	hasSubsection                    bool
}

func (s gitConfigSetting) key() string {
	if s.hasSubsection {
		return s.section + "." + strings.ToLower(s.subsection) + "." + s.name
	}
	return s.section + "." + s.name
}

func parseGitConfigSettings(text string) []gitConfigSetting {
	// git skips a UTF-8 byte order mark at the start.
	text = strings.TrimPrefix(text, "\xef\xbb\xbf")
	// A backslash before a newline continues the line.
	text = strings.NewReplacer("\\\r\n", "", "\\\n", "").Replace(text)
	var out []gitConfigSetting
	var current gitConfigSetting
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
		if line == "" || line[0] == '#' || line[0] == ';' || current.section == "" {
			continue
		}
		name, value, _ := strings.Cut(line, "=")
		if i := strings.IndexAny(name, " \t#;"); i >= 0 {
			name = name[:i]
		}
		if name != "" {
			s := current
			s.name, s.value = strings.ToLower(name), configValue(value)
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
func sectionParts(header string) gitConfigSetting {
	name, sub, quoted := strings.Cut(strings.TrimSpace(header), "\"")
	if !quoted {
		return gitConfigSetting{section: strings.ToLower(name)}
	}
	sub = strings.TrimSuffix(strings.TrimSpace(sub), "\"")
	sub = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(sub)
	return gitConfigSetting{section: strings.ToLower(strings.TrimSpace(name)), subsection: sub, hasSubsection: true}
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

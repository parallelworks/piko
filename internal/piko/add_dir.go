package piko

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
)

const (
	addDirUsage       = "Usage: /add-dir [--remember] <path>   let the file tools read, search and edit a directory outside the workspace; --remember also saves it to this repository's local settings"
	addDirRemoteUsage = "Usage: /add-dir <path>   let the file tools read, search and edit a directory outside the workspace for this session"
)

// AddedDirs returns the directories --add-dir, the settings and /add-dir opened to the file tools.
func (a *Agent) AddedDirs() []string {
	a.addDirsMu.RLock()
	defer a.addDirsMu.RUnlock()
	return slices.Clone(a.addDirs)
}

// CheckDirectory says what /add-dir would make of input: the directory it names, and why it can't be added when it can't.
func (a *Agent) CheckDirectory(input string) (dir, problem string) {
	root := a.subagentRoot()
	input = unquotePath(input)
	switch {
	case input == "":
		return "", "Please provide a directory path."
	case strings.ContainsRune(input, 0):
		return "", fmt.Sprintf("Path %s has a null character in it and can't be a working directory.", strings.ReplaceAll(input, "\x00", `\0`))
	}
	abs := filepath.Clean(fspath.ExpandFrom(root.cwd(), input))
	info, err := os.Stat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return abs, fmt.Sprintf("Path %s was not found.", abs)
	case err != nil:
		return abs, fmt.Sprintf("Path %s can't be a working directory: resolving it failed.", input)
	case !info.IsDir():
		return abs, fmt.Sprintf("%s is not a directory. Did you want its parent, %s, instead?", input, filepath.Dir(abs))
	}
	dir = fspath.Canonicalize(abs)
	cwd := fspath.Canonicalize(root.cwd())
	switch {
	case dir == cwd:
		return dir, fmt.Sprintf("%s is already the current working directory.", input)
	case dirSetContains(map[string]bool{cwd: true}, dir):
		return dir, fmt.Sprintf("%s is already accessible within the working directory %s.", input, root.cwd())
	}
	for _, added := range root.AddedDirs() {
		canon := fspath.Canonicalize(added)
		if canon == dir {
			return dir, fmt.Sprintf("%s is already added as a working directory.", input)
		}
		if dirSetContains(map[string]bool{canon: true}, dir) {
			return dir, fmt.Sprintf("%s is already accessible within the additional working directory %s.", input, added)
		}
	}
	return dir, ""
}

// AddDirectory opens a directory to the session's file tools, as --add-dir
// does at launch; remember also saves it to the repository's local settings.
// A path it can't add comes back as the answer, not an error.
func (a *Agent) AddDirectory(ctx context.Context, input string, remember bool) string {
	root := a.subagentRoot()
	dir, problem := root.CheckDirectory(input)
	if problem != "" {
		return problem
	}
	root.openDirectory(dir)
	msg := fmt.Sprintf("Added %s as a working directory for this session", dir)
	if remember {
		err := settings.SaveWorkspaceRules(ctx, root.cwd(), "settings.local.json", settings.AdditionalDirectoriesKey, func(saved []string) []string {
			if slices.Contains(saved, dir) {
				return saved
			}
			return append(saved, dir)
		})
		switch {
		case err != nil:
			msg = fmt.Sprintf("Added %s as a working directory. Failed to save to local settings: %v", dir, err)
		case !settings.LoadCode().WorkspaceTrusted(root.cwd()):
			msg = fmt.Sprintf("Added %s as a working directory and saved to local settings. This workspace's settings files are not approved yet, so later sessions open it only once you approve them at launch.", dir)
		default:
			msg = fmt.Sprintf("Added %s as a working directory and saved to local settings", dir)
		}
	}
	if root.hooks != nil {
		root.hooks.DispatchAsync(hooks.DirectoryAdded, hooks.DirectoryAddedInput(dir, "slash_command"))
	}
	// /permissions is the terminal's; the web lists and removes directories beside the workspace.
	if remoteCommand(ctx) {
		return msg
	}
	return msg + " · /permissions to manage"
}

// openDirectory adds dir to the session and every live subagent, which got the session's directories when it spawned.
func (a *Agent) openDirectory(dir string) {
	for _, agent := range append([]*Agent{a}, a.liveSubagents()...) {
		agent.addDirsMu.Lock()
		if !slices.Contains(agent.addDirs, dir) {
			agent.addDirs = append(agent.addDirs, dir)
		}
		agent.addDirsMu.Unlock()
		// A child's read set is the root's own.
		agent.approvedReadDirs.add(dir, true)
		agent.approvedWriteDirs.add(dir, true)
	}
	a.dirNoticeMu.Lock()
	a.dirNotice = append(a.dirNotice, dir)
	a.dirNoticeMu.Unlock()
}

// RemoveDirectory closes an added directory for the session and takes it out
// of every settings file that lists it, naming the files it left. A file that
// refuses the write keeps the directory open.
func (a *Agent) RemoveDirectory(ctx context.Context, input string) (files []string, found bool, err error) {
	root := a.subagentRoot()
	dir := fspath.Canonicalize(fspath.ExpandFrom(root.cwd(), unquotePath(input)))
	added := root.AddedDirs()
	i := slices.IndexFunc(added, func(d string) bool { return fspath.Canonicalize(d) == dir })
	if i < 0 {
		return nil, false, nil
	}
	for _, source := range config.DirectorySources(root.cwd(), dir) {
		if err := config.UpdateRules(ctx, root.cwd(), source, settings.AdditionalDirectoriesKey, func(saved []string) []string {
			return slices.DeleteFunc(saved, func(entry string) bool {
				return fspath.Canonicalize(fspath.ExpandFrom(root.cwd(), entry)) == dir
			})
		}); err != nil {
			return files, true, err
		}
		files = append(files, config.RuleSourceLabel(root.cwd(), source))
	}
	for _, agent := range append([]*Agent{root}, root.liveSubagents()...) {
		agent.addDirsMu.Lock()
		agent.addDirs = slices.DeleteFunc(agent.addDirs, func(d string) bool { return fspath.Canonicalize(d) == dir })
		agent.addDirsMu.Unlock()
		agent.approvedReadDirs.remove(dir)
		agent.approvedWriteDirs.remove(dir)
	}
	return files, true, nil
}

// DirectoryCompletions lists the directories input could complete to, as the absolute paths tab fills in.
func (a *Agent) DirectoryCompletions(input string) []string {
	cwd := a.subagentRoot().cwd()
	// listPathCompletions splits only on /, which Windows also reads as a separator.
	input = filepath.ToSlash(input)
	// A bare name completes in the working directory, where the @ picker's listing would read it as a directory to open.
	if !isPathLikeQuery(input) && !filepath.IsAbs(input) {
		input = "./" + input
	}
	var out []string
	for _, entry := range listPathCompletions(input, cwd) {
		if strings.HasSuffix(entry, "/") {
			out = append(out, filepath.Clean(fspath.ExpandFrom(cwd, entry))+string(filepath.Separator))
		}
	}
	return out
}

// addedDirsPrompt names the directories open at launch; one added later reaches the model through drainDirNotice.
func (a *Agent) addedDirsPrompt() string {
	dirs := a.AddedDirs()
	if len(dirs) == 0 {
		return ""
	}
	return "\n\n# Additional working directories\nThe user opened these directories as well as the working directory; ReadFile, GlobSearch, GrepSearch, WriteFile and EditFile use them without asking:\n- " + strings.Join(dirs, "\n- ")
}

func (a *Agent) drainDirNotice() string {
	a.dirNoticeMu.Lock()
	dirs := a.dirNotice
	a.dirNotice = nil
	a.dirNoticeMu.Unlock()
	if len(dirs) == 0 {
		return ""
	}
	return fmt.Sprintf("The user added %s as a working directory for this session. ReadFile, GlobSearch, GrepSearch, WriteFile and EditFile can use it without asking.", strings.Join(dirs, " and "))
}

func handleAddDir(ctx context.Context, agent *Agent, args string) (string, error) {
	args = strings.TrimSpace(args)
	remember := false
	if rest, ok := strings.CutPrefix(args, "--remember"); ok && (rest == "" || rest[0] == ' ') {
		remember, args = true, strings.TrimSpace(rest)
	}
	if args != "" {
		return agent.AddDirectory(ctx, args, remember), nil
	}
	usage := addDirUsage
	// A remote origin may not save a directory, so its usage leaves --remember out.
	if remoteCommand(ctx) {
		usage = addDirRemoteUsage
	}
	if remember {
		return usage, nil
	}
	root := agent.subagentRoot()
	var b strings.Builder
	writeWorkingDirectories(&b, root)
	b.WriteString("\n" + usage)
	return b.String(), nil
}

// writeWorkingDirectories lists the working directory and each added one, numbered as /permissions remove dir reads them.
func writeWorkingDirectories(b *strings.Builder, agent *Agent) {
	fmt.Fprintf(b, "Working directory: %s\n", agent.cwd())
	dirs := agent.addedDirectories()
	if len(dirs) == 0 {
		b.WriteString("No additional working directories.\n")
		return
	}
	b.WriteString("\nAdditional working directories:\n\n")
	for i, d := range dirs {
		fmt.Fprintf(b, "  %2d. %s  (%s)\n", i+1, d.Path, directoryScopeText(d.Scopes))
	}
}

func directoryScopeText(scopes []string) string {
	if len(scopes) == 0 {
		return "this session"
	}
	return strings.Join(scopes, ", ")
}

// addedDirectories lists the added directories with the settings files listing each, read once for all of them.
func (a *Agent) addedDirectories() []serverapi.AddedDirectory {
	dirs := a.AddedDirs()
	if len(dirs) == 0 {
		return nil
	}
	saved := config.Now(a.cwd()).Directories()
	out := make([]serverapi.AddedDirectory, len(dirs))
	for i, dir := range dirs {
		out[i].Path = dir
		canon := fspath.Canonicalize(dir)
		for _, s := range saved {
			if s.Path == canon && !slices.Contains(out[i].Scopes, string(s.Source)) {
				out[i].Scopes = append(out[i].Scopes, string(s.Source))
			}
		}
	}
	return out
}

// allowedDirectories lists what approvals opened for the session, leaving out the added directories and the plan directory, which the session opens itself.
func (a *Agent) allowedDirectories() []serverapi.AllowedDirectory {
	read, write := a.approvedReadDirs.snapshot(), a.approvedWriteDirs.snapshot()
	skip := map[string]bool{}
	for _, dir := range a.AddedDirs() {
		skip[fspath.Canonicalize(dir)] = true
	}
	if dir, err := statedirs.Plans(); err == nil {
		skip[fspath.CanonicalizeAncestor(dir)] = true
	}
	paths := map[string]bool{}
	for _, set := range []map[string]bool{read, write} {
		for path := range set {
			if !skip[path] {
				paths[path] = true
			}
		}
	}
	var out []serverapi.AllowedDirectory
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		_, edit := write[path]
		out = append(out, serverapi.AllowedDirectory{Path: path, Subtree: read[path] || write[path], Edit: edit})
	}
	return out
}

// confirmAllowDir is the directory a confirm's allowDir answer opens, as ApprovePathsFromCommand grants it.
func confirmAllowDir(command, reason string) *serverapi.AllowedDirectory {
	target, kind, ok := parseFileConfirm(command, reason)
	if !ok {
		return nil
	}
	root, subtree := grantRoot(target)
	return &serverapi.AllowedDirectory{Path: root, Subtree: subtree, Edit: kind == pathguard.Write}
}

// removeDirArg reads /permissions remove dir <path|#>, returning the path or number; the remote check and the dispatch share it so they can't disagree.
func removeDirArg(args string) (string, bool) {
	verb, rest, _ := strings.Cut(strings.TrimSpace(args), " ")
	if verb != "remove" {
		return "", false
	}
	word, dir, _ := strings.Cut(strings.TrimSpace(rest), " ")
	if word != "dir" {
		return "", false
	}
	return strings.TrimSpace(dir), true
}

// handleRemoveDir answers /permissions remove dir <path|#>.
func handleRemoveDir(ctx context.Context, agent *Agent, arg string) (string, error) {
	if arg == "" {
		return permissionsUsage, nil
	}
	dir := unquotePath(arg)
	dirs := agent.AddedDirs()
	// A directory may itself be named by a number, so an added one wins over a list number.
	named := fspath.Canonicalize(fspath.ExpandFrom(agent.subagentRoot().cwd(), dir))
	if n, err := strconv.Atoi(arg); err == nil && !slices.ContainsFunc(dirs, func(d string) bool { return fspath.Canonicalize(d) == named }) {
		if n < 1 || n > len(dirs) {
			return fmt.Sprintf("No directory number %d; run /add-dir to list them.", n), nil
		}
		dir = dirs[n-1]
	}
	// Taking a directory out of a settings file outlasts the session, which a remote origin may not do.
	if root := agent.subagentRoot(); remoteCommand(ctx) && len(config.DirectorySources(root.cwd(), dir)) > 0 {
		return "", problems.StandingGrant.Newf("%s is saved in this repository's settings, and taking it out changes them; remove it on the machine hosting the session", dir)
	}
	files, found, err := agent.RemoveDirectory(ctx, dir)
	if err != nil {
		if len(files) > 0 {
			return "", fmt.Errorf("%w (already removed from %s)", err, strings.Join(files, ", "))
		}
		return "", err
	}
	if !found {
		return fmt.Sprintf("%s is not an additional working directory; run /add-dir to list them.", dir), nil
	}
	msg := fmt.Sprintf("Removed directory %s from workspace", dir)
	if len(files) > 0 {
		msg += "\nDeleted from " + strings.Join(files, ", ") + "."
	}
	return msg, nil
}

// unquotePath takes one pair of matching quotes off a path typed with spaces in it.
func unquotePath(p string) string {
	p = strings.TrimSpace(p)
	if len(p) >= 2 && (p[0] == '"' || p[0] == '\'') && p[len(p)-1] == p[0] {
		return p[1 : len(p)-1]
	}
	return p
}

// sessionAddDirs resolves a session's directories, relative ones against the workspace: the requested ones, which must exist, then kept ones (what an unloaded session had open), which drop out once gone, then the settings' own, each once.
func sessionAddDirs(cfg config.Config, requested, kept []string) ([]string, error) {
	var dirs []string
	add := func(dir string) {
		if !slices.ContainsFunc(dirs, func(d string) bool { return fspath.Canonicalize(d) == fspath.Canonicalize(dir) }) {
			dirs = append(dirs, dir)
		}
	}
	for _, entry := range requested {
		dir, err := resolveDir("--add-dir", fspath.ExpandFrom(cfg.Files.Workspace(), entry))
		if err != nil {
			return nil, err
		}
		add(dir)
	}
	for _, entry := range kept {
		if dir, err := resolveDir("directory", entry); err == nil {
			add(dir)
		}
	}
	for _, d := range cfg.Directories() {
		add(d.Path)
	}
	return dirs, nil
}

package gitguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/owngit"
	"github.com/rs/zerolog"
)

// SwitchOffDir is where piko keeps the config files the agent's shell has git include, under its state directory.
const SwitchOffDir = "code-git"

// gitSwitchOffEntries are the git config entries, as key and value, that have git include the switch-off for every repository under workspace other than its own; nil when piko couldn't write it.
func gitSwitchOffEntries(ctx context.Context, workspace string) [][2]string {
	file, err := writeGitSwitchOff(ctx)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Could not write the git config that switches off nested repositories' programs")
		return nil
	}
	condition := "gitdir:"
	if gitDirIgnoresCase() {
		condition = "gitdir/i:"
	}
	var out [][2]string
	for _, pattern := range nestedGitDirPatterns(workspace) {
		out = append(out, [2]string{"includeIf." + condition + pattern + ".path", file})
	}
	return out
}

// gitDirIgnoresCase reports file systems that don't tell names apart by case, where git is told to compare a gitdir pattern the same way.
func gitDirIgnoresCase() bool {
	return runtime.GOOS == "darwin" || runtime.GOOS == "windows"
}

// nestedGitDirPatterns match every git directory under workspace but its own, as includeIf.gitdir patterns: each names one folder directly under the workspace, other than those its own git directories take, such as .git, and both it and everything below it.
func nestedGitDirPatterns(workspace string) []string {
	root := fspath.Canonicalize(workspace)
	own := []string{".git"}
	for _, dir := range WorkspaceGitRoots(root) {
		if rel, err := filepath.Rel(root, dir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			name, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
			// gitdir/i lowercases the path, but not an escaped letter in the pattern.
			if gitDirIgnoresCase() {
				name = strings.ToLower(name)
			}
			own = append(own, name)
		}
	}
	slices.Sort(own)
	own = slices.Compact(own)
	prefix := escapeWildmatch(filepath.ToSlash(root)) + "/"
	var out []string
	for _, name := range otherNamePatterns("", own) {
		// git matches a pattern ending in / against everything below it, and one without against the folder alone, as a bare repository's git directory is.
		out = append(out, prefix+name, prefix+name+"/")
	}
	return out
}

// otherNamePatterns are wildmatch patterns that together match every folder name starting with prefix but those in names, each given without prefix.
func otherNamePatterns(prefix string, names []string) []string {
	var out []string
	if prefix != "" && prefix != "." && prefix != ".." && !slices.Contains(names, "") {
		out = append(out, escapeWildmatch(prefix))
	}
	next := map[byte][]string{}
	for _, name := range names {
		if name != "" {
			next[name[0]] = append(next[name[0]], name[1:])
		}
	}
	if len(next) == 0 {
		return append(out, escapeWildmatch(prefix)+"?*")
	}
	firsts := slices.Sorted(func(yield func(byte) bool) {
		for c := range next {
			if !yield(c) {
				return
			}
		}
	})
	var class strings.Builder
	for _, c := range firsts {
		class.WriteByte('\\')
		class.WriteByte(c)
	}
	out = append(out, escapeWildmatch(prefix)+"[^"+class.String()+"]*")
	for _, c := range firsts {
		out = append(out, otherNamePatterns(prefix+string(c), next[c])...)
	}
	return out
}

func escapeWildmatch(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(s)
}

// SwitchOffDroppedReason confirms a command that changes or clears the git config the agent's shell hands git, which carries the switch-off: git that it or a script runs would then run what a nested repository names.
const SwitchOffDroppedReason = "changes the git config piko hands the command's git, which keeps nested repositories' programs switched off"

var (
	// gitConfigEnvName is a variable that carries git config to every git the command runs; one set later overrides the switch-off.
	gitConfigEnvName = regexp.MustCompile(`GIT_CONFIG_(?:COUNT|KEY_|VALUE_|PARAMETERS)`)
	// namesByPrefix lists variables by the start of their names, as unset ${!GIT@} would use it.
	namesByPrefix = regexp.MustCompile(`\$\{![A-Za-z_][A-Za-z0-9_]*[@*]\}`)
	// envClears is env given -i, -, -u or -S, past its other options and assignments: it clears or unsets the environment, or reads more options from a string.
	envClears = regexp.MustCompile(`(?:^|[\s;&|()` + "`" + `'"])(?:\S*/)?env(?:\s+(?:-[CP]\s+\S+|-\S*|[A-Za-z_][A-Za-z0-9_]*=\S*))*?\s+(?:-[A-Za-z]*[iuS]\S*|--ignore-environment|--unset|--split-string|-)(?:[\s=]|$)`)
	// execClears is bash's exec -c, which runs a command with an empty environment.
	execClears = regexp.MustCompile(`(?:^|[\s;&|()` + "`" + `'"])exec(?:\s+-a\s+\S+|\s+-[A-Za-z]*)*?\s+-[A-Za-z]*c`)
	// computedName is a builtin that sets, exports or unsets a variable whose name is only known as the command runs.
	computedName = regexp.MustCompile(`(?:^|[\s;&|()` + "`" + `'"])(?:unset|export|declare|typeset|local|readonly)(?:\s+-\S*)*\s+[^\s=;&|]*[$` + "`" + `]`)
)

// DropsSwitchOff says how a command could change or clear the git config the agent's shell hands git: it names a variable that carries it, clears the environment with env or exec, or sets or unsets a variable whose name it computes. It reads the text, so a shell's -c string or eval counts too. "" when it does none of these.
func DropsSwitchOff(command string) string {
	switch {
	case gitConfigEnvName.MatchString(command):
		return SwitchOffDroppedReason + ": it names " + strings.TrimSuffix(gitConfigEnvName.FindString(command), "_")
	case envClears.MatchString(command):
		return SwitchOffDroppedReason + ": env clears or unsets variables"
	case execClears.MatchString(command):
		return SwitchOffDroppedReason + ": exec -c clears the environment"
	case namesByPrefix.MatchString(command), computedName.MatchString(command):
		return SwitchOffDroppedReason + ": it sets or unsets a variable whose name is only known as it runs"
	}
	return ""
}

// gitSwitchOffSettings switch off what git runs on its own in a repository whose config or hooks piko never saw written: its fsmonitor, its hooks, in the hooks folder or set in config, and signature checks.
func gitSwitchOffSettings() string {
	var b strings.Builder
	writeGitSetting(&b, "core", "", "fsmonitor", "")
	writeGitSetting(&b, "core", "", "hooksPath", os.DevNull)
	writeGitSetting(&b, "log", "", "showSignature", "false")
	writeGitSetting(&b, "merge", "", "verifySignatures", "false")
	for _, event := range gitHookNames {
		writeGitSetting(&b, "hook", event, "enabled", "false")
	}
	return b.String()
}

// gitProgramDefaults set back each program a repository's config could name for git to run when asked, the editor, ssh, a signing program, a credential helper, to what git runs when nothing names one; the user's own config is read after them.
func gitProgramDefaults() string {
	var b strings.Builder
	// git runs no editor for :, and an empty one fails.
	writeGitSetting(&b, "core", "", "editor", ":")
	writeGitSetting(&b, "sequence", "", "editor", ":")
	// git runs an empty sshCommand as the program, so it would fail; GIT_SSH_COMMAND still comes first.
	writeGitSetting(&b, "core", "", "sshCommand", "ssh")
	writeGitSetting(&b, "core", "", "askpass", "")
	writeGitSetting(&b, "gpg", "", "program", "gpg")
	writeGitSetting(&b, "gpg", "openpgp", "program", "gpg")
	writeGitSetting(&b, "gpg", "x509", "program", "gpgsm")
	writeGitSetting(&b, "gpg", "ssh", "program", "ssh-keygen")
	writeGitSetting(&b, "gpg", "ssh", "defaultKeyCommand", "")
	// An empty helper clears the ones read before it, per-URL ones included.
	writeGitSetting(&b, "credential", "", "helper", "")
	writeGitSetting(&b, "protocol", "ext", "allow", "never")
	return b.String()
}

// userProgramSetting reports a setting gitProgramDefaults sets back, which the user's own config gets to set again.
func userProgramSetting(s gitrepo.ConfigSetting) bool {
	sub := strings.ToLower(s.Subsection)
	switch s.Section + "." + s.Name {
	case "core.editor", "core.sshcommand", "core.askpass", "sequence.editor":
		return !s.HasSubsection
	case "gpg.program":
		return true
	case "gpg.defaultkeycommand":
		return sub == "ssh"
	case "credential.helper":
		return true
	case "protocol.allow":
		return sub == "ext"
	}
	return false
}

func writeGitSetting(b *strings.Builder, section, subsection, name, value string) {
	b.WriteString("[" + section)
	if subsection != "" {
		b.WriteString(` "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(subsection) + `"`)
	}
	b.WriteString("]\n\t" + name + " = \"" + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\b", `\b`).Replace(value) + "\"\n")
}

// maxGitIncludeDepth is how deep git follows includes.
const maxGitIncludeDepth = 10

// gitSwitchOffWriter writes the switch-off and the copies of the user's config it includes, each named after what it holds.
type gitSwitchOffWriter struct {
	dir string
}

func (w gitSwitchOffWriter) write(prefix, content string) (string, error) {
	sum := sha256.Sum256([]byte(content))
	path := filepath.Join(w.dir, prefix+hex.EncodeToString(sum[:8])+".config")
	if existing, err := os.ReadFile(path); err == nil && string(existing) == content {
		return path, nil
	}
	return path, atomicfile.WriteFile(path, []byte(content), 0o600)
}

// userPrograms copies the program settings of the user's config file at path, as gitProgramDefaults lists them, in order, with what its includes give: an include read in place, and a conditional one kept around a copy of its own, so git still decides it for each repository.
func (w gitSwitchOffWriter) userPrograms(path string, depth int) (string, error) {
	text, ok := readFileCapped(path, gitrepo.MaxConfigBytes)
	if !ok || depth > maxGitIncludeDepth {
		return "", nil
	}
	var b strings.Builder
	for _, s := range gitrepo.ConfigSettings(text) {
		switch {
		case userProgramSetting(s):
			writeGitSetting(&b, s.Section, s.Subsection, s.Name, s.Value)
		case s.Section == "include" && s.Name == "path" && !s.HasSubsection:
			included, err := w.userPrograms(IncludePath(s.Value, path), depth+1)
			if err != nil {
				return "", err
			}
			b.WriteString(included)
		case s.Section == "includeif" && s.Name == "path" && s.HasSubsection:
			included, err := w.userPrograms(IncludePath(s.Value, path), depth+1)
			if err != nil {
				return "", err
			}
			if included == "" {
				continue
			}
			copied, err := w.write("include-", included)
			if err != nil {
				return "", err
			}
			writeGitSetting(&b, "includeIf", gitIncludeCondition(s.Subsection, path), "path", copied)
		}
	}
	return b.String(), nil
}

// IncludePath is where an include's path points, as git reads it: ~/ from home, and a relative one from the folder of the file naming it.
func IncludePath(value, from string) string {
	if rest, ok := strings.CutPrefix(value, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return fspath.Abs(filepath.Dir(from), value)
}

// gitIncludeCondition is a condition as it reads from another file: git takes a gitdir pattern starting with ./ from the folder of the file naming it, its links followed.
func gitIncludeCondition(condition, from string) string {
	for _, kind := range []string{"gitdir:", "gitdir/i:"} {
		if rest, ok := strings.CutPrefix(condition, kind+"./"); ok {
			return kind + escapeWildmatch(filepath.ToSlash(filepath.Dir(fspath.Canonicalize(from)))) + "/" + rest
		}
	}
	return condition
}

// writeGitSwitchOff writes the file the agent's shell has git include for a repository under the workspace other than its own, and returns its path.
func writeGitSwitchOff(ctx context.Context) (string, error) {
	dir, err := appdirs.StatePath(SwitchOffDir)
	if err != nil {
		return "", err
	}
	if err := appdirs.EnsureDir(dir); err != nil {
		return "", err
	}
	w := gitSwitchOffWriter{dir: dir}
	var b strings.Builder
	b.WriteString(gitProgramDefaults())
	for _, file := range userGitConfigFiles(ctx) {
		programs, err := w.userPrograms(file, 0)
		if err != nil {
			return "", err
		}
		b.WriteString(programs)
	}
	b.WriteString(gitSwitchOffSettings())
	return w.write("switch-off-", b.String())
}

// userGitConfigFiles are the config files git reads outside any repository, in order, as git config reports them: the system and global ones, and one a build of git adds, such as Apple's, whose credential.helper is osxkeychain and which git var doesn't name.
func userGitConfigFiles(ctx context.Context) []string {
	cmd := exec.CommandContext(ctx, owngit.Path(), owngit.ReadArgs("config", "--list", "--show-origin", "--no-includes", "-z")...)
	cmd.Dir = string(filepath.Separator)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var files []string
	// Each entry is its origin, then its key and value.
	fields := strings.Split(string(out), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		if file, ok := strings.CutPrefix(fields[i], "file:"); ok && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	return files
}

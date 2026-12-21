package shellscan

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
)

// GitCall is where a git call looks for its repository, beyond the directories the command runs from, and what it runs there.
type GitCall struct {
	// Dir is where -C moves it, "" when it stays.
	Dir string
	// GitDir is the repository --git-dir or a GIT_DIR the command sets points it at, "" when git looks for one.
	GitDir string
	// CommonDirs are where a GIT_COMMON_DIR the command sets may point git for its config, nil when it sets none. git reads a relative one from where it starts and, once it moves there, from its working tree's root, so each is listed.
	CommonDirs []string
	// Unknown is set when a wrapper moves it or fills in its arguments as it runs.
	Unknown bool
	// Computed is set when a word after git is only known as it runs.
	Computed bool
	// Cwd is where git starts looking for its repository: the last -C, or where the command runs it.
	Cwd string
	// Config are the settings -c, --config-env or GIT_TEMPLATE_DIR give it, as key=value.
	Config []string
	// WorkTree is where --work-tree or a GIT_WORK_TREE the command sets puts its working tree, "" when neither does.
	WorkTree string
	// IndexFile is a GIT_INDEX_FILE the command sets, as given: git reads a relative one from the working tree's root.
	IndexFile string
	// MovedBy says, as a clause for a refusal to go on, what sets where it runs, or the options it reads before its subcommand, as the command runs: a wrapper word such as env -C, which moves git or the command git is an argument of, a wrapper option piko can't read, or an xargs that fills them in; "" when nothing does.
	MovedBy string
	// ShellAlias is set when its subcommand is, or may be, an alias the command defines with -c, --config-env, GIT_CONFIG_PARAMETERS or GIT_CONFIG_KEY_n, while an alias it defines runs a shell command, from the working tree's root, or has text only known as it runs; an alias can name another, and config only known as the command runs could define any.
	ShellAlias bool
	// Settings are the config the command gives it with -c, --config-env, GIT_CONFIG_PARAMETERS and GIT_CONFIG_KEY_n.
	Settings []Setting
	// Sub is its subcommand, "" for none, and Args what follows it.
	Sub  string
	Args []string
	// realCwd is Cwd as the filesystem reads it, each -C followed through links in turn.
	realCwd string
	// gitDirValue and workTreeValue are what --git-dir, --work-tree, GIT_DIR or GIT_WORK_TREE give, as written.
	gitDirValue, workTreeValue string
	// pastPathMax is set when a -C value is longer than maxGitPathBytes, which realCwd then doesn't follow.
	pastPathMax bool
}

// gitCallFrom reads a git call's arguments run from pwd, following each -C through links with walk.
func gitCallFrom(args []string, pwd string, walk func(dir, p string) string) GitCall {
	var call GitCall
	dir, gitDir, workTree := pwd, "", ""
	real := fspath.CanonicalizeAncestor(pwd)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			call.Sub, call.Args = arg, args[i+1:]
			break
		}
		name, value, inline := strings.Cut(arg, "=")
		if !inline {
			if !permissions.GitGlobalFlagTakesValue(arg) {
				continue
			}
			if i++; i == len(args) {
				break
			}
			value = args[i]
		}
		switch name {
		case "-C":
			call.pastPathMax = call.pastPathMax || len(value) > maxGitPathBytes
			if dir = fspath.Abs(dir, value); !call.pastPathMax {
				real = walk(real, value)
			}
			call.Dir = dir
		case "--git-dir":
			gitDir = value
		case "--work-tree":
			workTree = value
		case "-c", "--config-env":
			call.Config = append(call.Config, value)
			key, text, _ := strings.Cut(value, "=")
			// --config-env's value is a variable's name.
			call.Settings = append(call.Settings, Setting{Key: key, Value: text, Unknown: name == "--config-env"})
		}
	}
	call.Cwd, call.realCwd = dir, real
	// git moves for every -C before it reads --git-dir or --work-tree, so a relative one is read from the last.
	if gitDir != "" {
		call.GitDir, call.gitDirValue = fspath.Abs(dir, gitDir), gitDir
	}
	if workTree != "" {
		call.WorkTree, call.workTreeValue = fspath.Abs(dir, workTree), workTree
	}
	return call
}

// Setting is config a command gives git: its key as given, or for one only known as the command runs the text it starts with when that names its section, and otherwise ""; and its value. Unknown says the value is only known as it runs, as one --config-env takes from a variable is.
type Setting struct {
	Key, Value string
	Unknown    bool
}

// aliasNames are the aliases a config key defines, lowercased: alias.<name>, and alias.<name>.command, which git reads from 2.56 on as <name> and before as <name>.command.
func aliasNames(key string) []string {
	name, ok := strings.CutPrefix(strings.ToLower(key), "alias.")
	if !ok {
		return nil
	}
	if sub, ok := strings.CutSuffix(name, ".command"); ok && sub != "" {
		return []string{sub, name}
	}
	return []string{name}
}

// shellAlias reports a subcommand that is, or may be, an alias these settings define, while one they define runs a shell command or has text only known as the command runs.
func shellAlias(sub string, settings []Setting) bool {
	if sub == "" {
		return false
	}
	sub = strings.ToLower(sub)
	defined, shell := false, false
	for _, s := range settings {
		names := aliasNames(s.Key)
		if s.Key == "" {
			// A key only known as the command runs could define sub, to run anything.
			names, s.Unknown = []string{sub}, true
		}
		for _, name := range names {
			defined = defined || name == sub
			shell = shell || s.Unknown || strings.HasPrefix(strings.TrimSpace(s.Value), "!")
		}
	}
	return defined && shell
}

// configSection matches the section a config key starts with and the . that ends it. Text bash reads further, such as a ~, a brace or a backslash, doesn't match.
var configSection = regexp.MustCompile(`^[A-Za-z0-9-]+\.`)

// sectionStart is start, the text a key begins with before its first expansion, when it names a section other than alias, so the key can't define one; "" otherwise.
func sectionStart(start string) string {
	if section := configSection.FindString(start); section == "" || strings.EqualFold(section, "alias.") {
		return ""
	}
	return start
}

// gitConfigVariable reports a variable git reads config from.
func gitConfigVariable(name string) bool {
	return name == "GIT_CONFIG_PARAMETERS" || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_")
}

// movesOrFills reports a wrapper word that runs git elsewhere or with arguments only known as it runs: env -C, sudo -D, xargs.
func movesOrFills(word string) bool {
	return filepath.Base(word) == "xargs" || word == "-C" || word == "-D" || strings.HasPrefix(word, "--chdir")
}

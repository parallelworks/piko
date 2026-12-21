package shellscan

import (
	"path/filepath"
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
	// CommonDir is where a GIT_COMMON_DIR the command sets points git for its config, "" when it doesn't.
	CommonDir string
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
	// Sub is its subcommand, "" for none, and Args what follows it.
	Sub  string
	Args []string
}

func gitCallFrom(args []string, pwd string) GitCall {
	var call GitCall
	dir, gitDir, workTree := pwd, "", ""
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
			dir = fspath.Abs(dir, value)
			call.Dir = dir
		case "--git-dir":
			gitDir = value
		case "--work-tree":
			workTree = value
		case "-c", "--config-env":
			call.Config = append(call.Config, value)
		}
	}
	call.Cwd = dir
	// git moves for every -C before it reads --git-dir or --work-tree, so a relative one is read from the last.
	if gitDir != "" {
		call.GitDir = fspath.Abs(dir, gitDir)
	}
	if workTree != "" {
		call.WorkTree = fspath.Abs(dir, workTree)
	}
	return call
}

// movesOrFills reports a wrapper word that runs git elsewhere or with arguments only known as it runs: env -C, sudo -D, xargs.
func movesOrFills(word string) bool {
	return filepath.Base(word) == "xargs" || word == "-C" || word == "-D" || strings.HasPrefix(word, "--chdir")
}

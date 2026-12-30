// Package localsession finds the commands that open a piko session the daemon takes as local, which a remote turn may not run.
package localsession

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
)

const (
	// Every piko client reaches the daemon over its socket as a local caller, so the session one opens may change what a remote turn can't.
	RemoteRefusal    = "a remote turn can't run piko, pw piko, pw agents or pw ai chats new, which open a session the daemon takes as local; run it on the machine hosting the session"
	uncheckedRefusal = "a remote turn can't run a command too long for piko to check for one that opens a piko session; split it up"
)

// Opens is why a remote turn may not run command, which runs piko, pw piko, pw agents or pw ai chats new however it is wrapped or spelled, or sets a variable to piko; "" when it doesn't.
func Opens(command string) string {
	calls, assigns, complete := permissions.CommandCalls(command)
	if !complete {
		return uncheckedRefusal
	}
	// A program may run a variable's value, as git log does GIT_PAGER, so an inspection doesn't vouch for it.
	if slices.ContainsFunc(calls, runsPwSession) || slices.ContainsFunc(assigns, namesPiko) {
		return RemoteRefusal
	}
	return ""
}

// runsPwSession reports a call running pw's session commands as its program or after one, since a program such as caffeinate or srun runs the words after it; one the read-only check takes as an inspection, such as grep or echo, runs none of them.
func runsPwSession(words []string) bool {
	for i, word := range words {
		args := words[i+1:]
		switch {
		case pwWord(word):
		// With pw as the program, piko is one of pw's arguments, which pw's case reads (a pw elsewhere, as in env -u pw, may be an option's value).
		// A folder or package the program only reads runs nothing either; any other piko counts.
		case namesPiko(word) && !pwWord(words[0]) && !pikoOperand(words, i):
			// The piko link beside pw runs pw piko, or pw itself when its arguments start with piko or code, which open a session too.
			args = append([]string{"piko"}, args...)
		default:
			continue
		}
		// xargs adds the words it reads after pw's, and find puts each path it finds in place of {}.
		after := func(program string) bool {
			return slices.ContainsFunc(words[:i], func(w string) bool { return strings.EqualFold(filepath.Base(w), program) })
		}
		xargs := after("xargs")
		if pwSessionCommand(args, i == 0 || xargs || after("find"), xargs) {
			return !callInspects(words)
		}
	}
	return false
}

func pwWord(word string) bool {
	name := strings.ToLower(filepath.Base(word))
	return name == "pw" || name == "pw.exe"
}

// namesPiko reports a word naming piko, or holding a value that starts with it, such as -exec=piko or core.pager=piko, or a git alias's !line that runs it.
func namesPiko(word string) bool {
	if host.Current().NamesPiko(word) || runsShellLine(word) {
		return true
	}
	for _, value, found := strings.Cut(word, "="); found; _, value, found = strings.Cut(value, "=") {
		if fields := strings.Fields(value); len(fields) > 0 && host.Current().NamesPiko(fields[0]) || runsShellLine(value) {
			return true
		}
	}
	return false
}

func runsShellLine(value string) bool {
	line, ok := strings.CutPrefix(value, "!")
	return ok && Opens(line) != ""
}

// pikoOperand reports words[i] as a folder, package or repository its program only reads. The program must be words[0] by bare name, as the read-only check trusts only such a name.
func pikoOperand(words []string, i int) bool {
	switch words[0] {
	case "git":
		return dirOption(words, i, []string{"-C"}, nil, func(w string) bool { return slices.Contains(gitSwitches, w) }, false) || gitCloneSource(words, i)
	case "gh":
		return ghRepository(words, i)
	case "make":
		// -j8 and -l2 hold their number.
		makeSwitch := func(w string) bool {
			return slices.Contains(makeSwitches, w) || len(w) > 2 && (w[1] == 'j' || w[1] == 'l') && strings.Trim(w[2:], "0123456789") == ""
		}
		return dirOption(words, i, []string{"-C", "--directory"}, []string{"-C", "--directory="}, makeSwitch, true)
	case "go":
		return goPackage(words, i)
	case "npm":
		return (i == 2 || i == 3 && words[2] == "--json") &&
			slices.Contains([]string{"view", "info", "show", "v"}, words[1]) && npmPackageName.MatchString(words[i])
	case "pnpm":
		// After its command, pnpm runs a word it doesn't know as a program and hands the rest to the script it runs.
		return dirOption(words, i, []string{"-F", "--filter", "--filter-prod", "-C", "--dir"}, []string{"--filter=", "--filter-prod=", "--dir="}, func(w string) bool { return slices.Contains(pnpmSwitches, w) }, false)
	}
	return false
}

var (
	// gitSwitches are git's options before its command that take no value.
	gitSwitches = []string{"-p", "-P", "--paginate", "--no-pager", "--bare", "--no-replace-objects", "--no-lazy-fetch", "--literal-pathspecs", "--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs", "--no-optional-locks", "--no-advice"}
	// makeSwitches are make's options that take no value.
	makeSwitches = []string{"-B", "-d", "-e", "-i", "-k", "-n", "-p", "-q", "-r", "-R", "-s", "-S", "-t", "-v", "-w", "-L", "--always-make", "--environment-overrides", "--ignore-errors", "--keep-going", "--just-print", "--dry-run", "--recon", "--print-data-base", "--question", "--no-builtin-rules", "--no-builtin-variables", "--silent", "--quiet", "--no-silent", "--stop", "--no-keep-going", "--touch", "--trace", "--print-directory", "--no-print-directory", "--warn-undefined-variables", "--check-symlink-times"}
	// goSwitches are the flags of go build, test, vet, list and install that take no value, without their dash.
	goSwitches = []string{"a", "n", "x", "v", "race", "msan", "asan", "cover", "work", "trimpath", "linkshared", "modcacherw", "json", "c", "failfast", "fullpath", "short", "benchmem", "m", "u", "e", "deps", "test", "find", "export", "compiled", "retracted", "versions"}
	// Only a registry name, not a path or an option such as --git=piko, is a package operand here.
	npmPackageName = regexp.MustCompile(`^(?:@[a-zA-Z0-9][a-zA-Z0-9._-]*/)?[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	// pnpmSwitches are pnpm's options before its command that take no value; -s stands for --reporter=silent.
	pnpmSwitches = []string{"-r", "--recursive", "-w", "--workspace-root", "-s", "--silent", "--aggregate-output", "--include-workspace-root"}
	// ghGroups are gh's own commands that take --repo and run none of their arguments. gh lets no alias or extension replace one; an alias it lets add a subcommand, such as pr x, can start piko without naming it here.
	ghGroups = []string{"cache", "issue", "label", "pr", "release", "ruleset", "run", "secret", "variable", "workflow"}
	// gitCloneSwitches are git clone's options that take no value.
	gitCloneSwitches = []string{"-q", "--quiet", "-v", "--verbose", "--progress", "-n", "--no-checkout", "--bare", "--mirror", "--single-branch", "--no-single-branch", "--no-tags", "--recurse-submodules", "--recursive", "--shallow-submodules", "--sparse"}
	// repositoryName is OWNER/REPO, with a host before it or not, as gh takes one.
	repositoryName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*(?:/[a-zA-Z0-9][a-zA-Z0-9._-]*){1,2}$`)
	// repositoryURL is a repository on another host. Without its colon, git reads git@host/path as a path on this one.
	repositoryURL = regexp.MustCompile(`^(?:(?:https://|ssh://git@)[a-zA-Z0-9][a-zA-Z0-9.-]*(?::[0-9]+)?/|git@[a-zA-Z0-9][a-zA-Z0-9.-]*:)[a-zA-Z0-9._/-]+$`)
)

// ghRepository reports words[i] as the repository gh's --repo names or gh repo clone fetches. Words after -- go to git, which may run one.
func ghRepository(words []string, i int) bool {
	repo := words[i]
	switch {
	case i == 3 && words[1] == "repo" && words[2] == "clone":
	case !slices.Contains(ghGroups, words[1]) || slices.Contains(words[:i], "--"):
		return false
	case words[i-1] == "-R" || words[i-1] == "--repo":
	default:
		var ok bool
		if repo, ok = strings.CutPrefix(repo, "--repo="); !ok {
			return false
		}
	}
	return repositoryName.MatchString(repo) || repositoryURL.MatchString(repo)
}

// gitCloneSource reports words[i] as the URL git clone fetches. One right after an option not known to take no value, or anywhere after a word only known as it runs, may be an option's value, which git runs for --upload-pack.
func gitCloneSource(words []string, i int) bool {
	clone := slices.Index(words[:i], "clone")
	if clone != 1 && (clone != 3 || words[1] != "-C") {
		return false
	}
	if slices.ContainsFunc(words[:i], func(w string) bool { return strings.ContainsAny(w, "$`*?[{(") }) {
		return false
	}
	switch last := words[i-1]; {
	case last == "--" || strings.Contains(last, "=") || slices.Contains(gitCloneSwitches, last):
	case strings.HasPrefix(last, "-"):
		return false
	}
	return repositoryURL.MatchString(words[i])
}

// dirOption reports words[i] as the folder an option in dirs names, or one in attached holds in its own word. A switch or an option with = stands alone and any other takes the next word, so one it doesn't know never turns a value into a folder; permute reads options past other arguments, as make does, where git stops at its command.
func dirOption(words []string, i int, dirs, attached []string, isSwitch func(string) bool, permute bool) bool {
	for j := 1; j <= i; j++ {
		switch w := words[j]; {
		case w == "--":
			return false
		case slices.Contains(dirs, w):
			if j+1 == i {
				return true
			}
			j++
		case j == i:
			return slices.ContainsFunc(attached, func(prefix string) bool { return strings.HasPrefix(w, prefix) })
		case !strings.HasPrefix(w, "-") || w == "-":
			if !permute {
				return false
			}
		case strings.Contains(w, "=") || isSwitch(w):
		default:
			j++
		}
	}
	return false
}

// goPackage reports words[i] as a package go builds, tests, vets, lists or installs: no flag's value, and before -args, which hands the rest to the test binary. A flag not known to take none takes the next word.
func goPackage(words []string, i int) bool {
	if !slices.Contains([]string{"build", "test", "vet", "list", "install"}, words[1]) {
		return false
	}
	for j := 2; j <= i; j++ {
		w := words[j]
		if !strings.HasPrefix(w, "-") || w == "-" {
			if j == i {
				return true
			}
			continue
		}
		switch name := strings.TrimPrefix(strings.TrimPrefix(w, "-"), "-"); {
		case w == "--" || name == "args":
			return false
		case strings.Contains(w, "=") || slices.Contains(goSwitches, name):
		default:
			j++
		}
	}
	return false
}

// callInspects reports a call the read-only check takes as an inspection, its words quoted back as bash reads them; a word that can't be quoted counts as running something.
func callInspects(words []string) bool {
	command, err := shellscan.Join(words)
	if err != nil {
		return false
	}
	_, ok := permissions.InspectsOnly(command)
	return ok
}

// pwSwitches are pw's flags cobra knows take no value while it looks for a subcommand.
var pwSwitches = []string{"-v", "--verbose", "--version"}

// pwSessionCommand reports pw's arguments naming a command that opens a session, read past flags as cobra finds a subcommand: a flag without = takes the word after it unless it is a switch. When open, a word only known as it runs may name one, and when more, so may words added after args.
func pwSessionCommand(args []string, open, more bool) bool {
	var named []string
	for i := 0; i < len(args) && pwSessionPrefix(named); i++ {
		switch word := args[i]; {
		case word == "" || word == "--" || strings.HasPrefix(word, "-") && strings.Contains(word, "="):
		case open && strings.ContainsAny(word, "$`*?[{("):
			return true
		case strings.HasPrefix(word, "--") || len(word) == 2 && word[0] == '-':
			if !slices.Contains(pwSwitches, word) {
				i++
			}
		case !strings.HasPrefix(word, "-"):
			named = append(named, word)
		}
	}
	switch {
	case len(named) > 0 && (named[0] == "piko" || named[0] == "code" || named[0] == "agents"):
		return true
	case len(named) == 3:
		return named[0] == "ai" && (named[1] == "chats" || named[1] == "conversations") && named[2] == "new"
	}
	return more && pwSessionPrefix(named)
}

// pwSessionPrefix reports pw's subcommand words so far as the start of one that opens a session.
func pwSessionPrefix(named []string) bool {
	switch len(named) {
	case 0:
		return true
	case 1:
		return named[0] == "ai"
	case 2:
		return named[0] == "ai" && (named[1] == "chats" || named[1] == "conversations")
	}
	return false
}

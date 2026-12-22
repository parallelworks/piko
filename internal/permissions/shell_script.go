package permissions

import (
	"path/filepath"
	"slices"
	"strings"
)

// shellNames are the shells whose -c argument is a command. Bash's syntax reads the others' simple commands too, and a line it can't parse is left open.
var shellNames = []string{"bash", "sh", "dash", "ash", "ksh", "mksh", "zsh", "fish", "csh", "tcsh"}

// shellSource is where a shell given some arguments takes its commands.
type shellSource int

const (
	fromFile shellSource = iota
	fromArg
	fromInput
	// fromNothing is a -c with no command after it, which whatever fills in the call supplies.
	fromNothing
)

// shellName is a call's name as a shell or builtin: a case-insensitive filesystem runs BASH as bash, and bash5 is bash too.
func shellName(arg string) string {
	name := strings.ToLower(filepath.Base(arg))
	if trimmed := strings.TrimRight(name, "0123456789."); trimmed != "" {
		return trimmed
	}
	return name
}

// IsShell reports a word naming one of the shells whose command string ShellScripts reads.
func IsShell(arg string) bool {
	return slices.Contains(shellNames, shellName(arg))
}

// Commands is each simple command a command line runs, as words with their quotes removed, including those in a script it hands a shell; heredoc and quoted text are not commands.
func Commands(command string) [][]string {
	var out [][]string
	sources := []string{command}
	for i := 0; i < len(sources) && i < maxCommandSources; i++ {
		calls, _, _, _ := simpleCommands(sources[i])
		for _, c := range calls {
			out = append(out, c.words)
			// Options and values can come between a wrapper and what it runs, so any later word may start the command.
			if isShellInterpreter(c.words[0]) {
				for j := 1; j < len(c.words); j++ {
					out = append(out, c.words[j:])
				}
			}
			sources = append(sources, ShellScripts(c.words)...)
		}
	}
	return out
}

// ShellScripts are what a call hands a shell to run, read from its expanded arguments: eval's, a trap's action, and each shell's command string.
func ShellScripts(args []string) []string {
	var out []string
	for i, arg := range args {
		switch name := shellName(arg); {
		case name == "eval":
			return append(out, strings.Join(args[i+1:], " "))
		case name == "trap" && i == 0:
			if action := firstOperand(args[1:]); action != "" {
				out = append(out, action)
			}
		case slices.Contains(shellNames, name):
			if script, from := shellCommand(args[i+1:]); from == fromArg {
				out = append(out, script)
			}
		}
	}
	return out
}

func firstOperand(args []string) string {
	for i, a := range args {
		if a == "--" {
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
		if len(a) < 2 || a[0] != '-' {
			return a
		}
	}
	return ""
}

// shellReadsInput reports a call that runs what it reads from its input, as in echo "git push" | bash or source /dev/stdin, called directly or through a wrapper.
func shellReadsInput(args []string) bool {
	for i, arg := range args {
		if i > 0 && !isShellInterpreter(args[0]) {
			return false
		}
		switch name := shellName(arg); {
		case slices.Contains(shellNames, name):
			_, from := shellCommand(args[i+1:])
			return from == fromInput
		case name == "source" || name == ".":
			return i+1 < len(args) && readsInput(args[i+1])
		}
	}
	return false
}

// readsInput reports a script path that is the shell's own input or a pipe.
func readsInput(script string) bool {
	return script == "/dev/stdin" || strings.HasPrefix(script, "/dev/fd/") || strings.HasPrefix(script, "/proc/self/fd/") || strings.HasPrefix(script, "<(")
}

// shellCommand is where a shell given these arguments takes its commands: with -c among its options, the first operand after all of them, as in bash -c -x 'cmd' or bash -c -- 'cmd'; its input with -s, with only options, or with a script path that is its input.
func shellCommand(args []string) (script string, from shellSource) {
	command, stdin := false, false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--" || a == "-":
			i++
		case a == "--rcfile" || a == "--init-file":
			i++
			continue
		case strings.HasPrefix(a, "--"):
			continue
		case len(a) > 1 && (a[0] == '-' || a[0] == '+'):
			command = command || a[0] == '-' && strings.ContainsRune(a[1:], 'c')
			stdin = stdin || a[0] == '-' && strings.ContainsRune(a[1:], 's')
			// -o and -O name an option in the next argument.
			if strings.ContainsAny(a[1:], "oO") {
				i++
			}
			continue
		}
		if i == len(args) {
			break
		}
		switch {
		case command:
			return args[i], fromArg
		case stdin || readsInput(args[i]):
			return "", fromInput
		}
		return "", fromFile
	}
	if command {
		return "", fromNothing
	}
	return "", fromInput
}

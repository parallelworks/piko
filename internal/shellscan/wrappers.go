package shellscan

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/permissions"
)

// wrapperSyntax is how a wrapper takes its own words before the command it runs.
type wrapperSyntax struct {
	// flags and values are the short options it takes without and with a value, the rest of the word or the next one, and optional those whose value, which they can go without, is the rest of the word.
	flags, values, optional string
	// longFlags and longValues are its long options, which getopt takes abbreviated to a prefix only one of them starts with.
	longFlags, longValues []string
	// moves and longMoves are the options that run its command in another directory or root.
	moves     string
	longMoves []string
	// operands are the words it takes before its command: timeout's duration, flock's lock, chrt's priority, taskset's mask.
	operands int
	// numeric is set for nice, which takes -N, --N and -+N for its adjustment.
	numeric bool
	// assigns is set for env and sudo, which pass NAME=value words on to what they run.
	assigns bool
}

// wrapperSyntaxes are the options of the wrappers in gitWrappers, as their GNU, util-linux, procps and BSD manuals give them, but xargs's, which permissions.XargsFills reads.
var wrapperSyntaxes = map[string]wrapperSyntax{
	"env": {flags: "0iv", values: "CLPSUau", moves: "C", assigns: true,
		longFlags:  []string{"block-signal", "debug", "default-signal", "help", "ignore-environment", "ignore-signal", "list-signal-handling", "null", "version"},
		longValues: []string{"argv0", "chdir", "split-string", "unset"}, longMoves: []string{"chdir"}},
	"sudo": {flags: "ABbEeHiKklNnPSsVv", values: "CDRTUaceghprtu", moves: "DR", assigns: true,
		longFlags:  []string{"askpass", "background", "bell", "edit", "help", "list", "login", "no-update", "non-interactive", "preserve-env", "preserve-groups", "remove-timestamp", "reset-timestamp", "set-home", "shell", "stdin", "validate", "version"},
		longValues: []string{"auth-type", "chdir", "chroot", "close-from", "command-timeout", "group", "host", "login-class", "other-user", "prompt", "role", "type", "user"}, longMoves: []string{"chdir", "chroot"}},
	"doas":    {flags: "Lns", values: "Cau"},
	"nice":    {values: "n", numeric: true, longFlags: []string{"help", "version"}, longValues: []string{"adjustment"}},
	"timeout": {flags: "fpv", values: "ks", operands: 1, longFlags: []string{"foreground", "help", "preserve-status", "verbose", "version"}, longValues: []string{"kill-after", "signal"}},
	"stdbuf":  {values: "eio", longFlags: []string{"help", "version"}, longValues: []string{"error", "input", "output"}},
	"setsid":  {flags: "cfhwV", longFlags: []string{"ctty", "fork", "help", "version", "wait"}},
	"ionice":  {flags: "htV", values: "cnpPu", longFlags: []string{"help", "ignore", "version"}, longValues: []string{"class", "classdata", "pgid", "pid", "uid"}},
	"flock": {flags: "eFhnosuxV", values: "Ew", operands: 1,
		longFlags:  []string{"close", "exclusive", "fcntl", "help", "nb", "no-fork", "nonblock", "shared", "unlock", "verbose", "version"},
		longValues: []string{"conflict-exit-code", "timeout", "wait"}},
	"chrt": {flags: "abdefhimopRrvV", values: "DPT", operands: 1,
		longFlags:  []string{"all-tasks", "batch", "deadline", "ext", "fifo", "help", "idle", "max", "other", "pid", "reset-on-fork", "rr", "verbose", "version"},
		longValues: []string{"sched-deadline", "sched-period", "sched-runtime"}},
	"taskset": {flags: "achpV", operands: 1, longFlags: []string{"all-tasks", "cpu-list", "help", "pid", "version"}},
	// GNU time's and BSD time's: -l and -h are BSD's.
	"time": {flags: "ahlpqvV", values: "fo", longFlags: []string{"append", "help", "portability", "quiet", "verbose", "version"}, longValues: []string{"format", "output"}},
	"watch": {flags: "bCceghprtvwx", values: "nqs", optional: "d",
		longFlags:  []string{"beep", "chgexit", "color", "differences", "errexit", "exec", "help", "no-color", "no-linewrap", "no-rerun", "no-title", "no-wrap", "precise", "version"},
		longValues: []string{"equexit", "interval", "shotsdir"}},
	"command": {flags: "pvV"},
	"exec":    {flags: "cl", values: "a"},
	"builtin": {},
	"nohup":   {longFlags: []string{"help", "version"}},
	"noglob":  {},
}

// longOption is the long option name stands for, abbreviated or not, among options; false when none or more than one do.
func longOption(name string, options []string) (string, bool) {
	if slices.Contains(options, name) {
		return name, true
	}
	var found []string
	for _, o := range options {
		if name != "" && strings.HasPrefix(o, name) {
			found = append(found, o)
		}
	}
	if len(found) == 1 {
		return found[0], true
	}
	return "", false
}

// wrapperWords reads the words of the wrapper at args[at], up to env's -S, as those after it follow what env splits its string into, and permissions.EnvSplit reads them there: where the command it runs stands, the word of its own that runs that command elsewhere, and the first option of its own that piko can't read.
func wrapperWords(args []string, at int) (next int, moves, unknown string) {
	name := filepath.Base(args[at])
	syntax := wrapperSyntaxes[name]
	i := at + 1
options:
	for ; i < len(args); i++ {
		arg := args[i]
		switch {
		case syntax.numeric && niceAdjustment(arg):
		case arg == "--":
			i++
			break options
		case arg == "-" && name == "env":
		case strings.HasPrefix(arg, "--"):
			long, _, inline := strings.Cut(arg[2:], "=")
			if full, ok := longOption(long, syntax.longValues); ok {
				if slices.Contains(syntax.longMoves, full) && moves == "" {
					moves = name + " --" + full
				}
				if !inline {
					i++
				}
				if name == "env" && full == "split-string" {
					i++
					break options
				}
				continue
			}
			if _, ok := longOption(long, syntax.longFlags); !ok && unknown == "" {
				unknown = "--" + long
			}
		case len(arg) > 1 && arg[0] == '-':
			for j := 1; j < len(arg); j++ {
				c := rune(arg[j])
				if strings.ContainsRune(syntax.optional, c) {
					break
				}
				if strings.ContainsRune(syntax.values, c) {
					if strings.ContainsRune(syntax.moves, c) && moves == "" {
						moves = name + " -" + string(c)
					}
					if j == len(arg)-1 {
						i++
					}
					if name == "env" && c == 'S' {
						i++
						break options
					}
					break
				}
				if !strings.ContainsRune(syntax.flags, c) && unknown == "" {
					unknown = "-" + string(c)
				}
			}
		case syntax.assigns && assignmentWord.MatchString(arg):
		default:
			break options
		}
	}
	return min(i+syntax.operands, len(args)), moves, unknown
}

// niceAdjustment reports nice's -N, --N or -+N, an adjustment it takes as GNU nice does.
func niceAdjustment(arg string) bool {
	rest, ok := strings.CutPrefix(arg, "-")
	if !ok {
		return false
	}
	if len(rest) > 0 && (rest[0] == '-' || rest[0] == '+') {
		rest = rest[1:]
	}
	return rest != "" && strings.Trim(rest, "0123456789") == ""
}

// wrappers is what the wrappers at the head of a call's words say about the command they run.
type wrappers struct {
	// next is where that command stands, len(args) for none.
	next int
	// command is that command's name, "" for none.
	command string
	// moves is the first wrapper word that runs it in another directory or root, such as env -C.
	moves string
	// unknown is the first option of a wrapper's own that piko can't read, as the wrapper's name and the option.
	unknown [2]string
	// fills are the strings an xargs among them replaces with what it reads, empty when it only appends it, and fillOptions the option that sets each.
	fills, fillOptions []string
	// xargsAt is where the command an xargs among them runs starts, -1 for no xargs.
	xargsAt int
}

// readWrappers reads the wrappers at the head of args, up to the command they run: next is 0 when args starts with none.
func readWrappers(args []string) wrappers {
	w := wrappers{xargsAt: -1}
	for w.next < len(args) && gitWrappers[filepath.Base(args[w.next])] {
		name := filepath.Base(args[w.next])
		if name == "xargs" {
			fills, options, start := permissions.XargsFills(args[w.next+1:])
			w.next += 1 + start
			w.fills, w.fillOptions, w.xargsAt = append(w.fills, fills...), append(w.fillOptions, options...), w.next
			continue
		}
		after, moves, unknown := wrapperWords(args, w.next)
		w.moves = cmp.Or(w.moves, moves)
		if unknown != "" && w.unknown == [2]string{} {
			w.unknown = [2]string{name, unknown}
		}
		w.next = after
	}
	if w.next < len(args) {
		w.command = filepath.Base(args[w.next])
	}
	return w
}

// movedBy says what in the wrappers sets where their command runs, for a refusal to go on: a wrapper word that runs it elsewhere, or an option of a wrapper's own that piko can't read; "" when neither.
func (w wrappers) movedBy() string {
	switch {
	case w.moves != "":
		return fmt.Sprintf("%s runs %s in another directory", w.moves, cmp.Or(w.command, "its command"))
	case w.unknown != [2]string{}:
		return fmt.Sprintf("piko doesn't know %s's option %s, which may set where its command runs", w.unknown[0], w.unknown[1])
	}
	return ""
}

// gitMovedBy says what in the wrappers before the git call at args[at] sets where it runs or the options git reads before its subcommand as it runs: a wrapper word that moves their command, whether git or a command git is an argument of, an option piko can't read, or an xargs that gives git no subcommand or whose replaced string stands in a word up to and including the subcommand. "" when nothing does.
func gitMovedBy(args []string, at int, call GitCall) string {
	w := readWrappers(args)
	switch why := w.movedBy(); {
	case why != "" && w.moves != "" && w.command != "git":
		return why + ", with git among its arguments"
	case why != "":
		return why
	case w.next != at || w.xargsAt < 0:
		return ""
	case call.Sub == "":
		return "xargs gives git its subcommand from its input, with any option before it, such as -C"
	}
	// The wrapper words between xargs and git, and git's words up to and including its subcommand.
	fixed := slices.Concat(args[w.xargsAt:at], args[at+1:len(args)-len(call.Args)])
	for i, fill := range w.fills {
		if fill != "" && slices.ContainsFunc(fixed, func(word string) bool { return strings.Contains(word, fill) }) {
			return fmt.Sprintf("xargs %s puts what it reads in place of %s before git's subcommand", w.fillOptions[i], fill)
		}
	}
	return ""
}

// scriptMovedBy says what in the wrappers sets where script, which their command runs, runs, or fills in the script or the variables env gives it as it runs; "" when nothing does.
func (w wrappers) scriptMovedBy(script string, env []string) string {
	if why := w.movedBy(); why != "" {
		return why
	}
	for i, fill := range w.fills {
		if fill != "" && (strings.Contains(script, fill) || slices.ContainsFunc(env, func(kv string) bool { return strings.Contains(kv, fill) })) {
			return fmt.Sprintf("xargs %s puts what it reads in place of %s in a script it runs, or in that script's variables", w.fillOptions[i], fill)
		}
	}
	return ""
}

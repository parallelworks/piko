package shellscan

import (
	"cmp"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/parallelworks/piko/internal/permissions"
)

// gitLocationVars are the variables git reads to find its repository, working tree and index, whose values piko checks where a command spells them out.
var gitLocationVars = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE"}

// gitLocationName matches one of gitLocationVars as a name of its own in text.
var gitLocationName = regexp.MustCompile(`(^|[^A-Za-z0-9_])(` + strings.Join(gitLocationVars, "|") + `)([^A-Za-z0-9_]|$)`)

// joined drops from a command's text what can split a name in it, and reads the \n and \t printf takes as the space they print.
var joined = strings.NewReplacer("\\\n", "", `\n`, " ", `\t`, " ", `"`, "", "'", "", `\`, "")

// namesLocationVar reports text that names one of gitLocationVars, as written or once joined.
func namesLocationVar(text string) bool {
	return gitLocationName.MatchString(text) || gitLocationName.MatchString(joined.Replace(text))
}

// letTarget matches arithmetic that spells out the one variable it assigns.
var letTarget = regexp.MustCompile(`^\s*[A-Za-z_]\w*\s*[-+*/%&|^]?=[^=,]*$`)

const arithmeticReason = "it evaluates arithmetic that can set the variables git reads to find its repository"

// givingWords is where the words of a call whose first word is a wrapper stop giving what it runs its variables, as readCall takes them: at the command its wrappers run or, past one piko doesn't list as a wrapper, at the git or the last shell among them.
func givingWords(args []string) int {
	next, at := readWrappers(args).next, wrappedGit(args)
	if at == next {
		return next
	}
	for i := len(args) - 1; i > at; i-- {
		if permissions.IsShell(args[i]) {
			at = i
		}
	}
	return max(next, at)
}

// passesUntil is where a subshell or a call's prefix ends, the zero Pos for any other node.
func passesUntil(node syntax.Node) syntax.Pos {
	switch n := node.(type) {
	case *syntax.Subshell, *syntax.CmdSubst, *syntax.ProcSubst:
		return n.End()
	case *syntax.CallExpr:
		if len(n.Args) > 0 {
			return n.Args[0].Pos()
		}
	case *syntax.DeclClause:
		return n.Variant.Pos()
	}
	return syntax.Pos{}
}

// lateness is how late the value of a variable is known, 0 for one piko knows, each later than the one before.
type lateness int

const (
	// latePassed is a variable only given values that didn't last.
	latePassed lateness = iota + 1
	// lateOutput is one whose value is only known as the command runs. An assignment gives no more, whatever its value is made of, and git's options take it.
	lateOutput
	// lateUnseen is one git's options can't take either: a call reads into it, a loop sets it, a declaration does in a word the parser doesn't read as an assignment, or a value piko knows hid what it holds in a prefix or a subshell.
	lateUnseen
)

// addLate adds from's late variables to into's, each as late as the later of the two, but for one only given values that didn't last, which stays so when both say so.
func addLate(into, from map[string]lateness) {
	maps.DeleteFunc(into, func(name string, is lateness) bool { return is == latePassed && from[name] == 0 })
	for name, is := range from {
		if is >= lateOutput {
			into[name] = max(into[name], is)
		}
	}
}

// definesAlias reports a value of a variable git reads config from that may name an alias, or be a shell command one runs.
func definesAlias(name, value string) bool {
	return gitConfigVariable(name) && (strings.HasPrefix(strings.TrimSpace(value), "!") || strings.Contains(strings.ToLower(value), "alias."))
}

// otherValue is why a git call that may have a value a prefix or a subshell hid marks the command.
func otherValue(name string) string {
	return "a git call may have another value of " + name + " than the last it gives"
}

// setters are the commands callSets reads, and builtin and command, which run them.
var setters = map[string]bool{
	"builtin": true, "command": true, "export": true, "readonly": true, "declare": true, "typeset": true, "local": true,
	"let": true, "read": true, "mapfile": true, "readarray": true, "printf": true, "getopts": true,
}

// callSets are the variables a call gives a value only known as it runs, with why that sets one of gitLocationVars in a way piko can't read, "" when it doesn't: read, mapfile, readarray, printf -v or getopts writing one, or a declaration or let run as a command. perWord is what each word expands to, unread reports a word only known as the command runs, and named a command that names one of gitLocationVars, or says GIT.
func callSets(words []*syntax.Word, perWord [][]string, unread func(*syntax.Word) bool, named func() (one, git bool)) ([]string, string) {
	if len(perWord[0]) == 0 || !setters[perWord[0][0]] {
		return nil, ""
	}
	var args []string
	var late []bool
	var from []*syntax.Word
	for i, out := range perWord {
		computed := unread(words[i])
		if len(out) == 0 && computed {
			// Unquoted, it expands to nothing here, but as it runs it stands before the words that follow.
			out = []string{""}
		}
		for _, arg := range out {
			args, late, from = append(args, arg), append(late, computed), append(from, words[i])
		}
	}
	for len(args) > 1 && slices.Contains([]string{"builtin", "command", "-p", "--"}, args[0]) {
		args, late, from = args[1:], late[1:], from[1:]
	}
	// valued are the options that take a value, the rest of their word or the next one.
	valued := ""
	switch args[0] {
	case "export", "readonly", "declare", "typeset", "local":
		var names []string
		for i, arg := range args[1:] {
			name, why := declares(args[0], arg)
			if name != "" {
				names = append(names, name)
			}
			if why = cmp.Or(why, declaresUnseen(args[0], from[i+1], unread, named)); why != "" {
				return names, why
			}
		}
		return names, ""
	case "let":
		for i, arg := range args[1:] {
			if letSets(from[i+1], arg, late[i+1]) {
				return nil, arithmeticReason
			}
		}
		return nil, ""
	case "read":
		valued = "adinNptu"
	case "mapfile", "readarray":
		valued = "dnOsuCc"
	case "printf":
		valued = "v"
	case "getopts":
	default:
		return nil, ""
	}
	// names are the variables the call writes, "" for one it names only as it runs.
	var names []string
	add := func(name string, computed bool) {
		// An element, as a[0], is of the variable its name starts with.
		if name, _, _ = strings.Cut(name, "["); computed {
			name = ""
		}
		names = append(names, name)
	}
	i := 1
	for ; i < len(args) && valued != ""; i++ {
		arg := args[i]
		if arg == "--" {
			i++
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			break
		}
		j := strings.IndexAny(arg[1:], valued) + 1
		if j == 0 {
			continue
		}
		// A word only known as it runs may hold the option's value itself.
		value, computed := arg[j+1:], late[i]
		if value == "" && !computed && i+1 < len(args) {
			i++
			value, computed = args[i], late[i]
		}
		if arg[j] == 'v' || arg[j] == 'a' && args[0] == "read" {
			add(value, computed)
		}
	}
	// Given no name, read and mapfile set one of bash's own, and getopts sets OPTARG besides the one it's given.
	switch args[0] {
	case "read":
		for ; i < len(args); i++ {
			add(args[i], late[i])
		}
		if len(names) == 0 {
			add("REPLY", false)
		}
	case "getopts":
		if len(args) > 2 {
			add(args[2], late[2])
			add("OPTARG", false)
		}
	case "mapfile", "readarray":
		if i < len(args) {
			add(args[i], late[i])
		} else {
			add("MAPFILE", false)
		}
	}
	for _, name := range names {
		switch {
		case name == "":
			return names, args[0] + " sets a variable it names only as it runs"
		case slices.Contains(gitLocationVars, name):
			return names, args[0] + " sets " + name + " to a value only known when it runs"
		}
	}
	return names, ""
}

// declares is the variable that arg, which a word of a declaration expands to, sets, "" for none, with why that marks the command, "" when it doesn't: it sets one of gitLocationVars, or it is the -n that makes a name reference. Only a NAME=value the parser reads as an assignment is read as one, so whatever this sets has a value piko doesn't know.
func declares(builtin, arg string) (string, string) {
	if builtin != "export" && builtin != "readonly" && strings.HasPrefix(arg, "-") && strings.Contains(arg, "n") {
		return "", builtin + " -n makes a name reference, which can set the variables git reads to find its repository"
	}
	name, _, ok := strings.Cut(arg, "=")
	if !ok {
		return "", ""
	}
	// An element, as a[0], is of the variable its name starts with, and += adds to one.
	name, _, _ = strings.Cut(strings.TrimSuffix(name, "+"), "[")
	if slices.Contains(gitLocationVars, name) {
		return name, builtin + " sets " + name + " in a word piko doesn't read as an assignment"
	}
	return name, ""
}

// declaresUnseen says why a word of a declaration marks the command when the name of the variable it sets is only known as the command runs, as in export "$1=$2" or export $(cat .env): the command names one of gitLocationVars, which that could be, or says GIT and the name could be one from the text it spells out. "" when neither, as the name could be any then, and marks the command no more than a file it sources does.
func declaresUnseen(builtin string, word *syntax.Word, unread func(*syntax.Word) bool, named func() (one, git bool)) string {
	if name, _, _ := strings.Cut(printWord(word), "="); !strings.ContainsAny(name, "$`") || !unread(word) {
		return ""
	}
	switch one, git := named(); {
	case one:
		return builtin + " sets a variable whose name is only known as it runs, and the command names one git reads to find its repository"
	case git && fitsLocationVar(word):
		return builtin + " sets a variable whose name is only known as it runs, and could be one git reads to find its repository"
	}
	return ""
}

// fitsLocationVar reports a word whose name spells out some text and could be one of gitLocationVars with each expansion in it standing for any, as GIT_$v and ${v}_DIR could and GIT_AUTHOR_$v can't.
func fitsLocationVar(word *syntax.Word) bool {
	var b strings.Builder
	syntax.Walk(word, func(node syntax.Node) bool {
		switch n := node.(type) {
		case nil, *syntax.Word, *syntax.DblQuoted:
			return true
		case *syntax.Lit:
			b.WriteString(n.Value)
		case *syntax.SglQuoted:
			b.WriteString(n.Value)
		default:
			b.WriteByte('*')
		}
		return false
	})
	// The name ends at its =, += or the [ of an element.
	name := b.String()[:strings.IndexAny(b.String()+"=", "=+[")]
	return strings.Trim(name, "*") != "" && slices.ContainsFunc(gitLocationVars, func(v string) bool {
		ok, _ := path.Match(name, v)
		return ok
	})
}

// letSets reports a word of let's, value once expanded, that may set one of gitLocationVars: it names one or, only known as the command runs, doesn't spell out the one variable it assigns, as "m=$i*2" does.
func letSets(word *syntax.Word, value string, late bool) bool {
	if gitLocationName.MatchString(value) || !late {
		return gitLocationName.MatchString(value)
	}
	text := unquoted.Replace(printWord(word))
	return !letTarget.MatchString(text) || strings.Contains(text, "++") || strings.Contains(text, "--")
}

// maySetGitVar says that a script left unread may set one of gitLocationVars in a way its text doesn't spell out, "" when it doesn't; named reports that the command handing it over names one, or says GIT.
func maySetGitVar(text string, named func() (one, git bool)) string {
	parsed := commandWords(text)
	why := parsed.gitVars
	for word, isLet := range parsed.arithmWords {
		if isLet && letSets(word, unquoted.Replace(printWord(word)), computedWord(word)) {
			why = arithmeticReason
		}
	}
	for _, w := range parsed.words {
		switch {
		case why != "":
			return why
		case w.declared != "" && w.assign == nil:
			_, why = declares(w.declared, unquoted.Replace(printWord(w.word)))
			why = cmp.Or(why, declaresUnseen(w.declared, w.word, computedWord, named))
		case w.call != nil:
			perWord := make([][]string, len(w.call))
			for i, word := range w.call {
				perWord[i] = []string{unquoted.Replace(printWord(word))}
			}
			_, why = callSets(w.call, perWord, computedWord, named)
		}
	}
	return why
}

// spelledDefault reports one of gitLocationVars given a default where it is unset, as in ${GIT_DIR:-.git}, whose word is read as any other. Bash sets other variables itself, as $1 or REPLY, unseen.
func spelledDefault(p *syntax.ParamExp) bool {
	return slices.Contains(gitLocationVars, p.Param.Value) && p.Exp != nil && p.Exp.Word != nil && slices.Contains([]syntax.ParExpOperator{syntax.DefaultUnset, syntax.DefaultUnsetOrNull, syntax.AssignUnset, syntax.AssignUnsetOrNull}, p.Exp.Op)
}

// arithmTarget is the variable an arithmetic assignment, ++ or -- sets: a name, or the one an element is of; nil when piko can't tell.
func arithmTarget(expr syntax.ArithmExpr) *syntax.Lit {
	w, ok := expr.(*syntax.Word)
	if !ok || len(w.Parts) != 1 {
		return nil
	}
	switch p := w.Parts[0].(type) {
	case *syntax.Lit:
		return p
	case *syntax.ParamExp:
		return p.Param
	}
	return nil
}

// arithmComparisons are the [[ ]] tests whose operands bash evaluates as arithmetic, which can assign.
var arithmComparisons = map[syntax.BinTestOperator]bool{
	syntax.TsEql: true, syntax.TsNeq: true, syntax.TsLeq: true, syntax.TsGeq: true, syntax.TsLss: true, syntax.TsGtr: true,
}

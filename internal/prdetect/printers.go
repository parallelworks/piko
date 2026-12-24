package prdetect

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/permissions"
	"mvdan.cc/sh/v3/syntax"
)

// textPrinters print text from files, repositories or the network, which can hold a pull request's URL on a line of its own.
var textPrinters = []string{
	"awk", "bat", "curl", "cat", "cut", "gh", "glab", "grep", "head", "jq", "less", "more", "node", "perl", "python", "python3",
	"rg", "ruby", "sed", "sort", "tail", "tee", "tr", "uniq", "wget", "xargs", "yq",
}

var gitTextPrinters = []string{"cat-file", "diff", "grep", "log", "show"}

// gitSummaryFlags make a git command print summaries, which never hold a URL on a line of its own. git log and git show print the whole commit message beside most of them.
var gitSummaryFlags = map[string][]string{
	"diff": {"--check", "--name-only", "--name-status", "--quiet", "--shortstat", "--stat"},
	"log":  {"--oneline"},
}

var gitPatchFlags = []string{"-p", "-u", "--patch"}

// earlierStepMayPrintURL reports whether a step known to print text runs before a command's first create. If that create failed, nothing tells a URL in the text from a created one.
func earlierStepMayPrintURL(command string) bool {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return true
	}
	// A create in a function runs where the function is called, so every step counts as an earlier one.
	inOrder := true
	functions := make(map[string]*syntax.Stmt)
	syntax.Walk(file, func(node syntax.Node) bool {
		if fn, ok := node.(*syntax.FuncDecl); ok {
			functions[fn.Name.Value] = fn.Body
			inOrder = inOrder && !creates(fn.Body)
		}
		return true
	})
	walked := make(map[string]bool)
	printed, created := false, false
	var visit func(syntax.Node) bool
	visit = func(node syntax.Node) bool {
		if printed || created {
			return false
		}
		switch n := node.(type) {
		case *syntax.FuncDecl:
			return creates(n.Body)
		case *syntax.CmdSubst:
			created = inOrder && creates(n.Stmts...)
			return false
		case *syntax.ProcSubst:
			return false
		case *syntax.Stmt:
			if writesToFile(n) {
				created = inOrder && creates(n)
				return false
			}
		case *syntax.BinaryCmd:
			if n.Op != syntax.Pipe && n.Op != syntax.PipeAll {
				return true
			}
			// What a pipe's first command prints goes to its second.
			if creates(n.X) {
				syntax.Walk(n.X, visit)
			} else {
				syntax.Walk(n.Y, visit)
			}
			return false
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			name := n.Args[0].Lit()
			if body := functions[name]; body != nil && !creates(&syntax.Stmt{Cmd: n}) {
				// A function can run its arguments, or the program it is named after, with "$@".
				own := callCommands(n)
				given := callCommands(&syntax.CallExpr{Args: n.Args[1:]})
				printed = slices.ContainsFunc(n.Args[1:], argMayHoldURL) || slices.ContainsFunc(slices.Concat(own, given), printsText)
				if !printed && !walked[name] {
					walked[name] = true
					syntax.Walk(body, visit)
				}
				return false
			}
			for _, words := range callCommands(n) {
				if _, creates := forgeCall(words); creates {
					created = inOrder
				} else if printsText(words) {
					printed = true
				}
				if printed || created {
					return false
				}
			}
		}
		return true
	}
	syntax.Walk(file, visit)
	return printed
}

func creates(stmts ...*syntax.Stmt) bool {
	forges, _ := namedCreates(printStmts(stmts...))
	return len(forges) > 0
}

func printStmts(stmts ...*syntax.Stmt) string {
	var source strings.Builder
	if err := syntax.NewPrinter().Print(&source, &syntax.File{Stmts: stmts}); err != nil {
		return ""
	}
	return source.String()
}

// callCommands is what one call runs: itself, what it wraps and the script it hands a shell, but not the substitutions in its arguments, whose output it captures.
func callCommands(call *syntax.CallExpr) [][]string {
	if len(call.Args) == 0 {
		return nil
	}
	commands := permissions.Commands(printStmts(&syntax.Stmt{Cmd: call}))
	if len(commands) == 0 {
		return nil
	}
	if words := commands[0]; len(words) > 1 && words[0] == "command" && (words[1] == "-v" || words[1] == "-V") {
		return nil
	}
	quoted := make([]string, len(commands[0]))
	for i, word := range commands[0] {
		q, err := syntax.Quote(word, syntax.LangBash)
		if err != nil {
			return commands
		}
		quoted[i] = q
	}
	return permissions.Commands(strings.Join(quoted, " "))
}

func printsText(words []string) bool {
	switch name, args := filepath.Base(words[0]), words[1:]; name {
	case "echo", "printf":
		return textMayHoldURL(strings.Join(args, " "))
	case "git":
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			if permissions.GitGlobalFlagTakesValue(args[0]) && len(args) > 1 {
				args = args[1:]
			}
			args = args[1:]
		}
		return len(args) > 0 && slices.Contains(gitTextPrinters, args[0]) && !printsGitSummary(args[0], args[1:])
	default:
		return slices.Contains(textPrinters, name)
	}
}

func printsGitSummary(subcommand string, args []string) bool {
	has := func(flags []string) bool {
		return slices.ContainsFunc(args, func(arg string) bool { return slices.Contains(flags, arg) })
	}
	return has(gitSummaryFlags[subcommand]) && !has(gitPatchFlags)
}

// knownParameters are a function's arguments, checked where it is called, and $?, a number.
var knownParameters = regexp.MustCompile(`\$(?:[*@?1-9]|\{[*@1-9]\})`)

// textMayHoldURL reports text that holds a URL or an expansion that may.
func textMayHoldURL(text string) bool {
	text = knownParameters.ReplaceAllString(text, "")
	return strings.ContainsAny(text, "$`") || strings.Contains(text, "://")
}

func argMayHoldURL(arg *syntax.Word) bool {
	var text strings.Builder
	return syntax.NewPrinter().Print(&text, arg) != nil || textMayHoldURL(text.String())
}

func writesToFile(stmt *syntax.Stmt) bool {
	return slices.ContainsFunc(stmt.Redirs, func(r *syntax.Redirect) bool {
		switch r.Op {
		case syntax.RdrOut, syntax.AppOut, syntax.RdrClob:
			return r.N == nil || r.N.Value == "1"
		case syntax.RdrAll, syntax.AppAll:
			return true
		}
		return false
	})
}

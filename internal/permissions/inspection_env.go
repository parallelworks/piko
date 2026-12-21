package permissions

import (
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// inspectionEnv are variables whose value only changes how output is printed or which platform is described.
var inspectionEnv = nameSet(
	"LANG", "LANGUAGE", "LC_ALL", "LC_CTYPE", "LC_COLLATE", "LC_MESSAGES", "LC_NUMERIC", "LC_TIME", "LC_MONETARY",
	"TZ",
	"TERM", "COLUMNS", "LINES", "NO_COLOR", "CLICOLOR", "CLICOLOR_FORCE", "LS_COLORS", "GREP_COLORS", "GREP_COLOR",
	"BLOCK_SIZE", "BLOCKSIZE", "DF_BLOCK_SIZE", "DU_BLOCK_SIZE", "LS_BLOCK_SIZE", "TIME_STYLE",
	"CI", "GIT_TERMINAL_PROMPT", "GIT_OPTIONAL_LOCKS", "GIT_ADVICE", "GH_PROMPT_DISABLED", "GH_NO_UPDATE_NOTIFIER",
	"GH_NO_EXTENSION_UPDATE_NOTIFIER", "GH_SPINNER_DISABLED",
	"GOOS", "GOARCH", "CGO_ENABLED",
)

var (
	// envValueChars leave out every character bash gives meaning inside arithmetic or a prompt expansion, which can read a variable's value as code.
	envValueChars = regexp.MustCompile(`^[A-Za-z0-9_.,:;=+%/@ -]*$`)
	envNamesFile  = regexp.MustCompile(`^\.*/|//|:[/.]|\.\.`)
	plainLocale   = regexp.MustCompile(`(?i)^(?:c|posix|utf-?8|[a-z]+(?:_[a-z0-9]+)?\.utf-?8(?:@[a-z0-9]+)?)$`)
	languageList  = regexp.MustCompile(`^[A-Za-z]{2,3}(?:_[A-Za-z]{2})?(?::[A-Za-z]{2,3}(?:_[A-Za-z]{2})?)*$`)
)

// refusedAssignment reports a node that sets a variable an inspection may not set, naming it when it can: an assignment, ${x=…} or ${x:=…}, or an arithmetic assignment, increment or decrement.
func refusedAssignment(node syntax.Node) (string, bool) {
	switch n := node.(type) {
	case *syntax.Assign:
		return litName(n.Name), !inspectionAssign(n)
	case *syntax.ParamExp:
		return litName(n.Param), n.Exp != nil && (n.Exp.Op == syntax.AssignUnset || n.Exp.Op == syntax.AssignUnsetOrNull)
	case *syntax.BinaryArithm:
		return arithmName(n.X), strings.HasSuffix(n.Op.String(), "=") && !arithmComparison[n.Op]
	case *syntax.UnaryArithm:
		return arithmName(n.X), n.Op == syntax.Inc || n.Op == syntax.Dec
	}
	return "", false
}

var arithmComparison = map[syntax.BinAritOperator]bool{syntax.Eql: true, syntax.Neq: true, syntax.Leq: true, syntax.Geq: true}

func litName(lit *syntax.Lit) string {
	if lit == nil {
		return ""
	}
	return lit.Value
}

func arithmName(expr syntax.ArithmExpr) string {
	if word, ok := expr.(*syntax.Word); ok {
		if lit := word.Lit(); lit != "" {
			return lit
		}
	}
	return ""
}

// InspectionOverrides reports whether an inspection may run with these environment overrides, as it may with the same assignments written ahead of it.
func InspectionOverrides(overrides map[string]string) bool {
	for name, value := range overrides {
		if !inspectionEnv[name] || !inspectionValue(name, value) {
			return false
		}
	}
	return true
}

func inspectionAssign(a *syntax.Assign) bool {
	if a.Name == nil || a.Naked || a.Append || a.Index != nil || a.Array != nil || !inspectionEnv[a.Name.Value] {
		return false
	}
	if a.Value == nil {
		return a.Name.Value == "LANG"
	}
	if wordOpen(a.Value) {
		return false
	}
	return inspectionValue(a.Name.Value, wordText(a.Value))
}

func inspectionValue(name, value string) bool {
	switch {
	case value == "":
		return name == "LANG"
	case !envValueChars.MatchString(value) || envNamesFile.MatchString(value) || tildeExpansion.MatchString(value):
		return false
	case name == "LANG" || strings.HasPrefix(name, "LC_"):
		return plainLocale.MatchString(value)
	case name == "LANGUAGE":
		return languageList.MatchString(value)
	}
	return true
}

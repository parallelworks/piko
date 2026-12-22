package shellscan

import (
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/permissions"
)

// scriptWords are the NAME=value words of a call whose first word is a wrapper that may give a script it hands a shell its variables. plain are those before the first word that names a shell, which can be an option's value, as in env -u sh; the script is always read with those, and what else is true of the words only adds readings to that one. upTo are those before the last one, past which a word is an argument of the script. sure are those that stand between an env and the call's only shell, which that env passes on whatever comes before it.
func scriptWords(args []string) (plain, upTo, sure []string) {
	first := slices.IndexFunc(args[1:], permissions.IsShell) + 1
	if first == 0 {
		words := assignmentWords(args[1:])
		return words, words, nil
	}
	last := first
	for i, a := range args {
		if i > first && permissions.IsShell(a) {
			last = i
		}
	}
	if first == last {
		sure = sureWords(args, first)
	}
	return assignmentWords(args[1:first]), assignmentWords(args[1:last]), sure
}

// lineStart is where the words of args that line joins with spaces, up to the last, start; 0 when they aren't its end, as in the line an attached env -S string gives, which permissions.EnvSplit reads as env does.
func lineStart(args []string, line string) int {
	at := len(args)
	for rest, ok := line, true; ok && at > 0; {
		if rest == args[at-1] {
			return at - 1
		}
		if rest, ok = strings.CutSuffix(rest, " "+args[at-1]); ok {
			at--
		}
	}
	return 0
}

// sureWords are the NAME=value words between an env and the command at args[at], which that env passes on to it whatever comes before.
func sureWords(args []string, at int) []string {
	from := at
	for from > 1 && assignmentWord.MatchString(args[from-1]) {
		from--
	}
	if filepath.Base(args[from-1]) != "env" {
		return nil
	}
	return args[from:at]
}

// eachValue is every environment, besides plain, that the NAME=value words among a call's may give what it runs, added to env, the words its prefix gives. env passes each on to what follows, but one that is another option's value, or a path given to find, sets nothing, and the words don't show which they are. So a variable has each value they give it and, unless env gives it one, the value it held before the call, which held returns, and for which the environment leaves it out; and the words may all set nothing. One in sure, the words of the env that runs the command itself, sets its variable whatever the others do. Two environments are alike when they agree on the variables that git reads and those that text, the script the call hands a shell, may read. false when there are more than maxSourceContexts, the most returned.
func eachValue(plain, env, words, sure []string, text string, held func(name string) (string, bool)) ([][]string, bool) {
	if len(words) == 0 && len(plain) == len(env) {
		return nil, true
	}
	var reads map[string]bool
	matters := func(name string) bool {
		if gitVariable(name) {
			return true
		}
		if reads == nil {
			reads = variablesRead(text, slices.Concat(plain, words), held)
		}
		return reads[name]
	}
	envs, all := [][]string{slices.Concat(env, words)}, true
	add := func(env []string) {
		if len(envs) > maxSourceContexts {
			all = false
			return
		}
		envs = append(envs, env)
	}
	// values are what env and words give each variable, in order.
	values, set, certain := valuesOf(envs[0]), valuesOf(env), valuesOf(sure)
	seen := map[string]bool{}
	for _, word := range words {
		name, _, _ := strings.Cut(word, "=")
		if seen[name] || certain[name] != nil || !matters(name) {
			continue
		}
		seen[name] = true
		last := values[name][len(values[name])-1]
		others := slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(values[name]))), func(v string) bool { return v == last })
		before, holds := held(name)
		for _, given := range slices.Clone(envs) {
			for _, v := range others {
				add(append(slices.Clone(given), name+"="+v))
			}
			if holds && set[name] == nil && !slices.Contains(values[name], before) {
				add(slices.DeleteFunc(slices.Clone(given), func(a string) bool { return strings.HasPrefix(a, name+"=") }))
			}
		}
		if !all {
			break
		}
	}
	if len(seen) > 0 {
		add(slices.Concat(env, sure))
	}
	given := func(env []string) map[string]string {
		out := map[string]string{}
		for name, v := range valuesOf(env) {
			if matters(name) {
				out[name] = v[len(v)-1]
			}
		}
		return out
	}
	var out [][]string
	known := []map[string]string{given(plain)}
	for _, env := range envs {
		g := given(env)
		if slices.ContainsFunc(known, func(k map[string]string) bool { return maps.Equal(k, g) }) {
			continue
		}
		if len(out) == maxSourceContexts {
			return out, false
		}
		known, out = append(known, g), append(out, env)
	}
	return out, all
}

// valuesOf are the values NAME=value words give each variable, in order.
func valuesOf(words []string) map[string][]string {
	out := make(map[string][]string, len(words))
	for _, w := range words {
		name, v, _ := strings.Cut(w, "=")
		out[name] = append(out[name], v)
	}
	return out
}

// gitVariable reports a variable piko reads for a git call, whatever a script's text says.
func gitVariable(name string) bool {
	return slices.Contains([]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_TEMPLATE_DIR"}, name) || gitConfigVariable(name)
}

var identifier = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

// variablesRead are the names in text, any of which may be a variable it reads, but for one it only gives a value, as in NAME=value; with those in their values, which it may run as text in turn, HOME for a ~, and CDPATH for a cd.
func variablesRead(text string, env []string, held func(name string) (string, bool)) map[string]bool {
	reads, values := map[string]bool{}, valuesOf(env)
	for pending := []string{text}; len(pending) > 0; pending = pending[1:] {
		t := pending[0]
		if strings.Contains(t, "~") {
			reads["HOME"] = true
		}
		for _, at := range identifier.FindAllStringIndex(t, -1) {
			name, after := t[at[0]:at[1]], t[at[1]:]
			gives := strings.HasPrefix(after, "=") && !strings.HasPrefix(after, "==") && (at[0] == 0 || !strings.ContainsRune("${", rune(t[at[0]-1])))
			if reads[name] || gives {
				continue
			}
			reads[name] = true
			if name == "cd" || name == "pushd" {
				reads["CDPATH"] = true
			}
			pending = append(pending, values[name]...)
			if v, ok := held(name); ok {
				pending = append(pending, v)
			}
		}
	}
	return reads
}

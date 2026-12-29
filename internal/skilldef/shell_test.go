package skilldef

import (
	"slices"
	"strings"
	"testing"
)

func TestMapShell(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		commands         []string
		declares         bool
	}{
		{"none", "no placeholders `here`!", "no placeholders `here`!", nil, false},
		{"inline", "a !`one` b\t!`two x`.", "a <one> b\t<two x>.", []string{"one", "two x"}, true},
		{"at line starts", "!`one`\n!`two`", "<one>\n<two>", []string{"one", "two"}, true},
		{"empty command", "!``", "<>", []string{""}, true},
		{"part of a word", "KEY=!`one`", "KEY=!`one`", nil, true},
		{"unclosed", "a !`one\ntwo` b", "a !`one\ntwo` b", nil, true},
		{"block", "a\n  ```!\none\ntwo\n  ```\nb", "a\n<one\ntwo>\nb", []string{"one\ntwo"}, true},
		{"empty block", "```!\n```", "<>", []string{""}, true},
		{"unclosed block keeps what follows", "!`one`\n```!\n!`two`", "<one>\n```!\n!`two`", []string{"one"}, true},
		{"text after the fence", "```! one\n!`two`\n```", "```! one\n<two>\n```", []string{"two"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var commands []string
			got := MapShell(tc.body, func(command string) string {
				commands = append(commands, command)
				return "<" + command + ">"
			})
			if got != tc.want || !slices.Equal(commands, tc.commands) {
				t.Errorf("MapShell = %q with commands %q, want %q with %q", got, commands, tc.want, tc.commands)
			}
			if got := DeclaresShell(tc.body); got != tc.declares {
				t.Errorf("DeclaresShell = %v, want %v", got, tc.declares)
			}
		})
	}
}

func TestMapShellNeverScansWhatReplaceReturned(t *testing.T) {
	calls := 0
	got := MapShell("!`one` x\n```!\ntwo\n```", func(string) string {
		calls++
		return " !`again` \n```!\nagain\n```"
	})
	const block = " !`again` \n```!\nagain\n```"
	if want := block + " x\n" + block; got != want || calls != 2 {
		t.Errorf("MapShell = %q after %d calls, want %q after 2", got, calls, want)
	}
}

// Only a placeholder the body holds before its arguments go in runs, and its command still gets them.
func TestExpandPromptRunsOnlyTheBodysPlaceholders(t *testing.T) {
	for _, tc := range []struct {
		name, body, args, want string
		commands               []string
	}{
		{"in the arguments", "Env: $ARGS", "a !`one`", "Env: a !`one`", nil},
		{"block in the arguments", "Env:\n$ARGS", "```!\none\n```", "Env:\n```!\none\n```", nil},
		{"command after the body's mark", "Env: !$ARGS", "`one`", "Env: !`one`", nil},
		{"mark before the body's command", "Env: $ARGS`one`", "!", "Env: !`one`", nil},
		{"left-out name between them", "Env: !$note`one`", "", "Env: !`one`", nil},
		{"fence completed", "```$ARGS\none\n```", "!", "```!\none\n```", nil},
		{"block closed", "```!\none\n$ARGS", "```", "```!\none\n```", nil},
		{"indexed and named", "$0 !$note", "high \"`one`\"", "high !`one`\n\nARGUMENTS: high \"`one`\"", nil},
		{"appended", "Review.", "!`one`", "Review.\n\nARGUMENTS: !`one`", nil},
		{"the body's own", "a !`one $0` b !`two $ARGS`", "x y", "a <one x> b <two x y>", []string{"one x", "two x y"}},
		{"the body's own block", "```!\none $0\n```\n$1", "x !`y`", "<one x>\n!`y`\n\nARGUMENTS: x !`y`", []string{"one x"}},
		{"command ended early", "!`one $ARGS`", "x`; !`two", "<one x>; !`two`", []string{"one x"}},
		{"command broken by a new line", "!`one $ARGS`", "x\ny", "!`one x\ny`", nil},
		{"block ended early", "```!\none\n$ARGS\n```", "```\n!`two`", "<one>\n!`two`\n```", []string{"one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var commands []string
			got := ExpandPrompt(Skill{Name: "s", Body: tc.body, Arguments: []string{"level", "note"}}, tc.args, func(command string) string {
				commands = append(commands, command)
				return "<" + command + ">"
			})
			if _, body, _ := strings.Cut(got, "\n\n"); body != tc.want+skillPromptEnd || !slices.Equal(commands, tc.commands) {
				t.Errorf("body = %q with commands %q, want %q with %q", body, commands, tc.want, tc.commands)
			}
		})
	}
}

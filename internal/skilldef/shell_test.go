package skilldef

import (
	"slices"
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

package reviewargs

import (
	"regexp"
	"strings"
	"testing"
)

var pasteLabel = regexp.MustCompile(`\[Pasted [^\]]*\]`)

func TestResolve(t *testing.T) {
	cases := []struct {
		name     string
		args     string
		saved    Defaults
		effort   string
		wantArgs string
		wantNote string
		wantNext Defaults
	}{
		{name: "nothing saved or typed runs medium", args: "", wantArgs: "medium"},
		{name: "session effort fills a missing level", args: "123", effort: "high", wantArgs: "high 123"},
		{name: "session effort that is not a level is ignored", args: "", effort: "minimal", wantArgs: "medium"},
		{name: "typed level is remembered", args: "high 123 --fix", wantArgs: "high 123 --fix", wantNext: Defaults{Level: "high"}},
		{name: "level match ignores case", args: "XHigh", wantArgs: "xhigh", wantNext: Defaults{Level: "xhigh"}},
		{name: "med is medium", args: "med", wantArgs: "medium", wantNext: Defaults{Level: "medium"}},
		{name: "level after a flag", args: "--fix high 123", wantArgs: "high --fix 123", wantNext: Defaults{Level: "high"}},
		{name: "level before a newline", args: "high\nfocus on auth", wantArgs: "high focus on auth", wantNext: Defaults{Level: "high"}},
		{name: "preserve spacing after flags and level", args: "--comment --max-findings 3\u2003high 42\n  focus\ton auth", wantArgs: "high --comment 42\n  focus\ton auth --max-findings 3", wantNext: Defaults{Level: "high", MaxFindings: "3"}},
		{name: "saved level fills a missing one", args: "123 --fix", saved: Defaults{Level: "low"}, effort: "high", wantArgs: "low 123 --fix", wantNote: "reusing `low`", wantNext: Defaults{Level: "low"}},
		{name: "typed level replaces saved", args: "max", saved: Defaults{Level: "low"}, wantArgs: "max", wantNext: Defaults{Level: "max"}},
		{name: "a target word is not a level", args: "maximal.go", saved: Defaults{Level: "low"}, wantArgs: "low maximal.go", wantNote: "reusing `low`", wantNext: Defaults{Level: "low"}},
		{name: "a level after the target stays in the prompt", args: "123 high --fix", effort: "low", wantArgs: "low 123 high --fix"},
		{name: "ultra runs max and is not remembered", args: "ultra 123", saved: Defaults{Level: "low"}, wantArgs: "max 123", wantNote: "`ultra` runs at `max`", wantNext: Defaults{Level: "low"}},
		{name: "typed cap is remembered", args: "high --max-findings 7", wantArgs: "high --max-findings 7", wantNext: Defaults{Level: "high", MaxFindings: "7"}},
		{name: "equals form", args: "--max-findings=all", wantArgs: "medium --max-findings all", wantNext: Defaults{MaxFindings: "all"}},
		{name: "last cap wins", args: "high --max-findings 5 --max-findings default", saved: Defaults{MaxFindings: "9"}, wantArgs: "high", wantNext: Defaults{Level: "high"}},
		{name: "invalid last cap falls back to saved", args: "42 --max-findings 7 --max-findings=bad", saved: Defaults{MaxFindings: "4"}, wantArgs: "medium 42 --max-findings 4", wantNote: "had no effect", wantNext: Defaults{MaxFindings: "4"}},
		{name: "saved cap is appended", args: "medium", saved: Defaults{MaxFindings: "all"}, wantArgs: "medium --max-findings all", wantNote: "`--max-findings all`", wantNext: Defaults{Level: "medium", MaxFindings: "all"}},
		{name: "default forgets the cap and is removed", args: "123 --max-findings default --fix", saved: Defaults{Level: "high", MaxFindings: "9"}, wantArgs: "high 123 --fix", wantNote: "reusing `high`", wantNext: Defaults{Level: "high"}},
		{name: "a flag after the cap is not its value", args: "high --max-findings --fix", saved: Defaults{MaxFindings: "4"}, wantArgs: "high --fix --max-findings 4", wantNote: "had no effect", wantNext: Defaults{Level: "high", MaxFindings: "4"}},
		{name: "a bare cap is ignored", args: "high --max-findings", wantArgs: "high", wantNote: "Using the usual limit", wantNext: Defaults{Level: "high"}},
		{name: "a paste after the cap is not its value", args: "high --max-findings [Pasted text #1 +20 lines] --fix", wantArgs: "high [Pasted text #1 +20 lines] --fix", wantNote: "had no effect", wantNext: Defaults{Level: "high"}},
		{name: "a paste against the cap's equals sign is not its value", args: "--max-findings=[Pasted text #1 +20 lines]", saved: Defaults{MaxFindings: "4"}, wantArgs: "medium [Pasted text #1 +20 lines] --max-findings 4", wantNote: "had no effect", wantNext: Defaults{MaxFindings: "4"}},
		{name: "a paste against the cap's value", args: "low --max-findings 7[Pasted text #1 9 chars]", wantArgs: "low [Pasted text #1 9 chars] --max-findings 7", wantNext: Defaults{Level: "low", MaxFindings: "7"}},
		{name: "invalid cap is ignored and not saved", args: "--max-findings 0", saved: Defaults{MaxFindings: "4"}, wantArgs: "medium --max-findings 4", wantNote: "had no effect", wantNext: Defaults{MaxFindings: "4"}},
		{name: "signed cap is invalid", args: "low --max-findings +5", wantArgs: "low", wantNote: "had no effect", wantNext: Defaults{Level: "low"}},
		{name: "cap is normalized", args: "low --max-findings 007", wantArgs: "low --max-findings 7", wantNext: Defaults{Level: "low", MaxFindings: "7"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, typed, _ := Resolve(tc.args, pasteLabel, tc.saved, tc.effort)
			gotArgs, note, _ := strings.Cut(got, "\n\n(piko: ")
			if gotArgs != tc.wantArgs {
				t.Errorf("args = %q, want %q", gotArgs, tc.wantArgs)
			}
			if tc.wantNote == "" && note != "" {
				t.Errorf("note = %q, want none", note)
			}
			if !strings.Contains(note, tc.wantNote) {
				t.Errorf("note = %q, want it to mention %q", note, tc.wantNote)
			}
			if gotNext := typed.ApplyTo(tc.saved); gotNext != tc.wantNext {
				t.Errorf("next = %+v, want %+v", gotNext, tc.wantNext)
			}
		})
	}
}

func TestEffortIsTheTypedOrSavedLevel(t *testing.T) {
	cases := []struct {
		name, args, savedLevel, session, want string
	}{
		{name: "typed", args: "high 123", session: "low", want: "high"},
		{name: "ultra runs at max", args: "ultra", want: "max"},
		{name: "saved", args: "123", savedLevel: "xhigh", session: "low", want: "xhigh"},
		{name: "session effort leaves the reviewer alone", args: "123", session: "high", want: ""},
		{name: "nothing typed or saved leaves the reviewer alone", args: "123", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, effort := Resolve(tc.args, pasteLabel, Defaults{Level: tc.savedLevel}, tc.session)
			if effort != tc.want {
				t.Errorf("effort = %q, want %q", effort, tc.want)
			}
		})
	}
}

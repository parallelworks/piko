package shellscan

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
)

// A ( ), $( ) or <( ), each stage of a pipeline and what & runs leave the directory where it was.
func TestReadGoesBackWhereASubshellEnds(t *testing.T) {
	isolate(t)
	wd := fspath.Canonicalize(t.TempDir())
	for _, c := range []struct {
		command string
		// cwds are where the git calls start, from wd.
		cwds []string
	}{
		{`(cd a); git status`, []string{"."}},
		{`(cd a; git status)`, []string{"a"}},
		{`(cd a; (cd b; git status); git status); git status`, []string{".", "a", "a/b"}},
		{`f() (cd a); f; git status`, []string{"."}},
		// In a word, a call's prefix or another's argument.
		{`dir=$(cd a && pwd); git -C .. status`, []string{".."}},
		{`A=$(cd a && pwd) true; git status`, []string{"."}},
		{`cat <(cd a && ls); git status`, []string{"."}},
		// A heredoc's text comes after the rest of its line.
		{"(cd a; cat <<E); git status\n$(cd b; pwd)\nE", []string{"."}},
		{"(cd a; cat <<E; git status)\n$(cd b; pwd)\nE", []string{"a"}},
		{"cat <<E; git status\n$(cd a)\nE", []string{"."}},
		{"cat <<E\n$(cd a; git status)\n$(git status)\nE", []string{".", "a"}},
		// A command that doesn't parse as a whole is read a line at a time.
		{"cd a\n(cd b)\ngit status\nfor", []string{"a"}},
		// A script is read once the rest of the command is, where its call runs it.
		{`(cd a; bash -c 'git status')`, []string{"a"}},
		{`(cd a); bash -c 'git status'`, []string{"."}},
		{`(cd a; bash -c 'git status'); bash -c 'git status'`, []string{".", "a"}},
		{`(cd a; bash -c 'git status'); (cd b; bash -c 'git log')`, []string{"a", "b"}},
		{`(cd a; bash -c 'git -C "$PWD" status')`, []string{"a"}},
		{`pushd b; (cd ../a; bash -c 'popd; git status')`, []string{"a"}},
		{`bash -c '(cd a); git status'`, []string{"."}},
		{`export D=b; A=1 bash -c 'git -C "$D" status'; (cd a; D=.. bash -c 'git -C "$D" status')`, []string{".", "b"}},
		// bash runs every stage of a pipeline, and the whole list before a &, in a subshell.
		{`cd a | cat; git status`, []string{"."}},
		{`{ cd a; } |& cat; git status`, []string{"."}},
		{`ls | cd a; git status`, []string{"."}},
		{`cd a & git status`, []string{"."}},
		{`cd a && make & git status`, []string{"."}},
		{`cd a && git status & git log`, []string{".", "a"}},
		{`cd a; make & git status`, []string{"a"}},
		{"cat <<E &\n$(cd a; git status)\nE\ngit log", []string{".", "a"}},
		// What follows the directory goes back with it.
		{`(pushd a); git status`, []string{"."}},
		{`pushd a; pushd ../b; (popd; popd); popd; git status`, []string{"a"}},
		{`pushd a; pushd ../b; (popd; cd ../c; pushd ../d); popd; git status`, []string{"a"}},
		{`(cd a); git -C "$PWD" status`, []string{"."}},
		{`(cd a); git -C ~+ status`, []string{"."}},
		{`cd a; cd ../b; (cd ../c); git -C "$OLDPWD" status`, []string{"a"}},
		{`cd a; cd ../b; (cd ../c); git -C ~- status`, []string{"a"}},
	} {
		var cwds []string
		for _, call := range readCommand(c.command, wd, nil, true).GitCalls {
			rel, err := filepath.Rel(wd, call.Cwd)
			if err != nil {
				t.Fatal(err)
			}
			cwds = append(cwds, filepath.ToSlash(rel))
		}
		if slices.Sort(cwds); !slices.Equal(slices.Compact(cwds), c.cwds) {
			t.Errorf("Read(%q) starts git in %q, want %q", c.command, cwds, c.cwds)
		}
	}
}

// A ${ command; } runs in the shell itself, so what it changes lasts, and piko doesn't follow it.
func TestReadStaysAfterACommandInTheShellItself(t *testing.T) {
	isolate(t)
	for _, command := range []string{`x=${ cd a; }; git status`, `x=${| cd a; }; git status`} {
		if read := Read(command, t.TempDir(), nil); read.Opaque == "" {
			t.Errorf("Read(%q) isn't opaque", command)
		}
	}
}

// says is each thing a reading says, by the field that says it.
func says(r Reading) map[string]bool {
	out := map[string]bool{}
	for field, list := range map[string][]string{"Named": r.Named, "Globs": r.Globs, "Dirs": r.Dirs, "GitDirs": r.GitDirs} {
		for _, s := range list {
			out[field+" "+s] = true
		}
	}
	for field, at := range map[string][]int{"Programs": r.Programs, "Scripts": r.Scripts, "InlineCode": r.InlineCode} {
		for _, i := range at {
			if i < len(r.Named) {
				out[field+" "+r.Named[i]] = true
			}
		}
		for _, s := range r.Without(at).Named {
			out["Named "+s+" without "+field] = true
		}
	}
	for _, call := range r.GitCalls {
		out[fmt.Sprintf("GitCalls %+v", call)] = true
	}
	for field, is := range map[string]bool{"UnknownDir": r.UnknownDir, "Opaque": r.Opaque != "", "UnreadConfig": r.UnreadConfig, "DotGlob": r.DotGlob, "UnboundVars": r.UnboundVars, "Incomplete": !r.Complete} {
		if is {
			out[field+" "] = true
		}
	}
	return out
}

// Once a subshell that moved has ended, a command says what it does where that takes it back and what it does where it stays, so nothing a cap leaves unread in one is missed.
func TestReadSaysWhatEitherDirectoryDoes(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	// h's config is longer than piko reads for its core.worktree.
	h := filepath.Join(wd, "a", "h", ".git")
	gitRepository(t, h)
	if err := os.WriteFile(filepath.Join(h, "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(h, "config"), gitrepo.MaxWorkTreeConfigBytes+1); err != nil {
		t.Fatal(err)
	}
	// last hands script to a shell in more places than piko reads where the command goes back, the last of them the only one with D.
	last := func(script, d string) string {
		call := "bash -c '" + script + "'; "
		return "(cd a; " + call + "); " + call + "A0=1 " + call + "A1=1 " + call + "D='" + d + "' " + call + "D=true"
	}
	for _, c := range []struct {
		field, command string
		env            map[string]string
	}{
		{field: "Named", command: `(cd a); rm "$PWD/f"`},
		{field: "Named", command: `(cd a; sh -c 'rm $PWD/f'); sh -c 'rm $PWD/f'`},
		{field: "Named", command: `(cd a); (true); rm "$PWD/f"`},
		{field: "Named", command: `(PWD=/x); rm "$PWD/f"`},
		{field: "Named", command: `cd .; pushd .; (popd); cd a; popd; rm "$PWD/f"`},
		{field: "Programs", command: `(cd a); "$PWD/tool"`},
		{field: "Scripts", command: `(cd a); python3 "$PWD/s.py"`},
		{field: "InlineCode", command: `(cd a); python3 -c "open('$PWD/f')"`},
		// A directory too long for a variable changes none.
		{field: "GitCalls", command: `cd .; (cd ` + strings.Repeat("n", maxVarBytes+1) + `); git status`},
		// More inline code than piko reads.
		{field: "Named", command: `(cd a); rm "$PWD/f"; python3 -c '` + strings.Repeat("t ", maxPathFields+100) + `'`},
		{field: "Globs", command: `(cd a); rm "$PWD"/*.x`},
		{field: "Dirs", command: `(cd a); cd b`},
		{field: "Dirs", command: strings.Repeat(`A=1 sh -c 'cd ../b; rm f'; B=1 `, maxSourceContexts) + `true; (cd a; sh -c 'cd ../b; rm f'); (cd a/c; sh -c 'cd ../b; rm f')`},
		{field: "GitDirs", command: `(cd a); git -C b status`},
		{field: "GitCalls", command: last("git $D", "config core.pager less")},
		{field: "GitCalls", command: last("cd $D; git status", "b")},
		{field: "Opaque", command: strings.Repeat(`(cd a); sh -c 'git status'; `, maxSourceContexts+1)},
		{field: "UnreadConfig", command: `(cd a); git -C h status`},
		{field: "UnknownDir", command: strings.Repeat(`(cd a); `, maxShellDirs)},
		{field: "Incomplete", command: strings.Repeat(`(cd a); `, maxShellDirs)},
		{field: "DotGlob", command: last("$D; rm *.x", "shopt -s dotglob")},
		{field: "UnboundVars", command: last(`sh -c "$D"`, "ls $unset_x"), env: map[string]string{"D": "true"}},
	} {
		read := Read(c.command, wd, c.env)
		if dirs := slices.Sorted(slices.Values(read.Dirs)); len(slices.Compact(dirs)) < len(read.Dirs) {
			t.Errorf("Read(%q) names a directory twice: %q", c.command, read.Dirs)
		}
		back, stays, both := says(readCommand(c.command, wd, c.env, true)), says(readCommand(c.command, wd, c.env, false)), says(read)
		only := false
		for s := range stays {
			only = only || !back[s] && strings.HasPrefix(s, c.field+" ")
		}
		if !only {
			t.Errorf("%q says no more in %s where it stays", c.command, c.field)
		}
		for _, from := range []map[string]bool{back, stays} {
			for s := range from {
				if !both[s] {
					t.Errorf("Read(%q) doesn't say %q", c.command, s)
				}
			}
		}
	}
}

// A reading that a cap stops inside a subshell, before any has ended, is the one where the command stays.
func TestReadStoppedInsideASubshell(t *testing.T) {
	isolate(t)
	wd := t.TempDir()
	word := strings.Repeat("$x", MaxWordParams) + " "
	x := "x=" + strings.Repeat("a", maxVarBytes) + "; "
	for _, stop := range []string{
		": " + strings.Repeat(word, maxExpandedBytes/(MaxWordParams*maxVarBytes)+2),
		"echo " + strings.Repeat("w ", maxPathFields+1),
	} {
		for _, command := range []string{
			x + "(cd a; " + stop + "; git -C .. status); rm $PWD/f",
			x + "(cd a; git status; " + stop + "); git -C .. status",
			x + "y=$(cd a; " + stop + "); rm $OLDPWD/f",
			x + "{ cd a; " + stop + "; } | cat; git -C .. status",
		} {
			got, want := Read(command, wd, nil), readCommand(command, wd, nil, false)
			if got.resolved, want.resolved = nil, nil; got.Complete || !reflect.DeepEqual(got, want) {
				t.Errorf("Read(%.60q...) = %.300q, want what it says where it stays, %.300q", command[len(x):], fmt.Sprintf("%+v", got), fmt.Sprintf("%+v", want))
			}
		}
	}
}

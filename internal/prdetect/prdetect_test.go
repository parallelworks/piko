package prdetect

import (
	"slices"
	"strings"
	"testing"
)

func TestOpened(t *testing.T) {
	const url = "https://github.com/example/repo/pull/23375"
	const next = "https://github.com/example/repo/pull/23376"
	const mr = "https://gitlab.com/example/repo/-/merge_requests/12"
	const selfManaged = "https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests/7"
	// GitLab's lines as git relays them, padded, with its own after.
	pushed := func(mr string) string {
		return "remote: \nremote: View merge request for x:        \nremote:   " + mr + "        \nremote: \nTo gitlab.com:example/repo.git\n * [new branch]      x -> x"
	}
	const offered = "STDERR:\nremote: \nremote: To create a merge request for x, visit:        \nremote:   https://gitlab.com/example/repo/-/merge_requests/new?merge_request%5Bsource_branch%5D=x        \nremote: \nTo gitlab.com:example/repo.git\n * [new branch]      x -> x"
	const own = "worktree-mine"
	exists := func(branch, pr string) string {
		return `a pull request for branch "` + branch + `" into branch "canary" already exists:` + "\n" + pr
	}
	// want is the linked URLs, one per line.
	tests := []struct {
		name, command, output, want string
	}{
		{"gh pr create", "gh pr create --title x --body y", url + "\nSTDERR:\nCreating pull request for x into canary in example/repo", url},
		{"gh pr new", "gh pr new --fill", url, url},
		{"repo flag before pr", "gh -R example/repo pr create --fill", url, url},
		{"compound command takes the last URL", "gh pr view 1 --json url -q .url && gh pr create", "https://github.com/example/repo/pull/1\n" + url, url},
		{"two creates", "gh pr create --head a 2>&1 | tail -1\ngh pr create --head b 2>&1 | tail -1", url + "\n" + next + "\n", url + "\n" + next},
		{"captured create followed by a direct create", `pr=$(gh pr create); echo "first ${pr}"; gh pr create`, url + "\nfirst " + next + "\n" + url, next + "\n" + url},
		{"captured create printed with a different variable", `pr=$(gh pr create); echo "first $other"`, "first " + url, ""},
		{"captured create fails but echo succeeds", `gh pr view --json url -q .url; pr=$(gh pr create); echo "first $pr"`, next + "\nfirst \nSTDERR:\na pull request already exists:\n" + url, ""},
		{"ambiguous output label", `pr=$(gh pr create); echo "first $pr"; cat notes`, "first " + url + "\nfirst " + next, ""},
		{"two creates reuse a label", `a=$(gh pr create); echo "new $a"; b=$(gh pr create); echo "new $b"`, "new " + url + "\nnew " + next, ""},
		{"quoted command substitution", `pr="$(gh pr create --fill)"; echo "review $pr"`, "review " + url, url},
		{"label from a reassigned variable", `pr=$(gh pr create); pr=other; echo "first $pr"`, "first " + next, ""},
		{"transformed create variable", `pr=$(gh pr create); echo "first ${pr:-other}"`, "first " + next, ""},
		{"URL from a different forge under the label", `pr=$(gh pr create); echo "first $pr"`, "first " + mr, ""},
		{"unrelated labeled URL after a direct create", `gh pr create; cat notes`, url + "\nfirst " + next, url},
		{"failed labeled create folded into stdout", `pr=$(gh pr create 2>&1); echo "first $pr"`, "first a pull request already exists:\n" + url, ""},
		{"empty echo before a labeled log line", `pr=$(gh pr create); echo "first $pr"; cat log`, "first \nfirst " + next, ""},
		{"label of several words", `pr=$(gh pr create --fill); echo "Opened PR: $pr"`, "Opened PR: " + url, url},
		{"echo chained to its create", `cd repo && pr=$(gh pr create --fill) && echo "review $pr"`, "review " + url, url},
		{"echo chained to a create before another statement", `pr=$(gh pr create) && echo "first $pr"; cat notes`, "first " + next, ""},
		{"two creates after another step's URL", "gh pr view 1 --json url -q .url && gh pr create --head a && gh pr create --head b", "https://github.com/example/repo/pull/1\n" + url + "\n" + next, url + "\n" + next},
		{"function called for each PR", "gh pr view 1 --json url -q .url\nmk() { gh pr create --head \"$1\" --title \"$2\"; }\nmk a 'first'\nmk b 'second'", "https://github.com/example/repo/pull/1\n" + url + "\n" + next, url + "\n" + next},
		{"function called once", "gh pr view 1 --json url -q .url; mk() { gh pr create --head \"$1\"; }; mk a", "https://github.com/example/repo/pull/1\n" + url, url},
		{"function whose create reads a heredoc", "mk() { gh pr create --head \"$1\" --body-file - <<'EOF'\ngh pr create opened this\nEOF\n}\ngh pr view 1 --json url -q .url; mk a; mk b", "https://github.com/example/repo/pull/1\n" + url + "\n" + next, url + "\n" + next},
		{"function calling another", "gh pr view 1 --json url -q .url; mk() { create \"$1\"; }; create() { gh pr create --head \"$1\"; }; mk a; mk b", "https://github.com/example/repo/pull/1\n" + url + "\n" + next, url + "\n" + next},
		{"function that calls itself", "mk() { gh pr create --head \"$1\"; mk \"$2\"; }; mk a b", url + "\n" + next, url + "\n" + next},
		{"loop over listed branches", "gh pr view 1 --json url -q .url; for b in a b; do gh pr create --head $b; done", "https://github.com/example/repo/pull/1\n" + url + "\n" + next, url + "\n" + next},
		{"loop calling a function", "gh pr view 1 --json url -q .url; mk() { gh pr create --head \"$1\"; }; for b in a b; do mk $b; done", "https://github.com/example/repo/pull/1\n" + url + "\n" + next, url + "\n" + next},
		{"nested loops", "gh pr view 1 --json url -q .url; for r in x; do for b in a b; do gh pr create -R $r --head $b; done; done", "https://github.com/example/repo/pull/1\n" + url + "\n" + next, url + "\n" + next},
		{"loop over branches known only when it runs", "gh pr view 1 --json url -q .url; for b in $branches; do gh pr create --head $b; done", "https://github.com/example/repo/pull/1\n" + url + "\n" + next, next},
		{"loop that creates nothing", "for n in 1 2; do gh pr view $n --json url -q .url; done; gh pr create", "https://github.com/example/repo/pull/1\nhttps://github.com/example/repo/pull/2\n" + url, url},
		{"creates on both forges", "glab mr create --fill --yes; gh pr view 1 --json url -q .url; gh pr create --fill", mr + "\nhttps://github.com/example/repo/pull/1\n" + url, mr + "\n" + url},
		{"failed create", "gh pr view 1 --json url -q .url; gh pr create", "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"URL only on stderr", "gh pr create --fill || true", "STDERR:\na pull request for branch \"x\" into branch \"canary\" already exists:\n" + url, ""},
		{"failed create folded into stdout", "gh pr create --fill 2>&1 || true", "a pull request for branch \"x\" into branch \"canary\" already exists:\n" + url, ""},
		{"failed create folded beside a new one", "gh pr view 1 --json url -q .url; gh pr create --head a 2>&1; gh pr create --head b 2>&1", "https://github.com/example/repo/pull/1\na pull request for branch \"a\" into branch \"canary\" already exists:\n" + url + "\n" + next, next},
		{"other gh command", "gh pr view 23375", url, ""},
		{"no url printed", "gh pr create", "STDERR:\nno commits between canary and x\nExit code: 1", ""},
		{"grep pattern naming it", "grep -l 'gh pr create' *.jsonl | wc -l; cat *.view", "92\n" + `{"pull_requests":["` + url + `"]}`, ""},
		{"script text naming it", "python3 - <<'EOF'\nif 'gh pr create' in command:\n    print(url)\nEOF", url, ""},
		{"URL inside other output", "gh pr create --fill && cat notes.json", url + "\n" + `{"url": "https://github.com/example/repo/pull/1"}`, url},
		{"script handed a shell", "bash -c 'gh pr create --fill'", url, url},
		{"wrapper", "timeout 120 gh pr create --fill && rm -rf /tmp/pr", url + "\n", url},
		{"glab mr create", "glab mr create --fill --yes", mr + "\nSTDERR:\n\nCreating merge request for x into main in example/repo", mr},
		{"glab mr new", "glab mr new --fill", mr, mr},
		{"glab on a terminal", "glab mr create --fill --yes", "!12 Add x (x)\n " + mr + "\n", mr},
		{"repo flag before create", "glab mr -R example/repo create --fill", mr, mr},
		{"self-managed GitLab", "glab mr create --fill --yes", selfManaged, selfManaged},
		{"failed glab create", "glab mr create --fill --yes", "STDERR:\nAnother open merge request already exists for this source branch: !12\nExit code: 1", ""},
		{"other glab command", "glab mr view 12 --web", mr, ""},
		{"glab create that previews in a browser", "glab mr create --fill --web", "https://gitlab.com/example/repo/-/merge_requests/new?merge_request%5Btitle%5D=x", ""},
		{"gh create beside a merge request", "gh pr create --fill; cat notes", url + "\n" + mr, url},
		{"glab create beside a pull request", "glab mr create --fill --yes; cat notes", mr + "\n" + url, mr},
		{"push that creates", "git push -o merge_request.create -o merge_request.target=main origin x", "STDERR:\n" + pushed(mr), mr},
		{"push option joined to its flag", "git push -omr.create origin x", "STDERR:\n" + pushed(mr), mr},
		{"push option spelled out", "git push --push-option=merge_request.create origin x", "STDERR:\n" + pushed(mr), mr},
		{"push option after the branch", "git push -u origin x --push-option merge_request.create", "STDERR:\n" + pushed(mr), mr},
		{"push option as configuration", "git -C repo -c push.pushOption=merge_request.create push origin x", "STDERR:\n" + pushed(mr), mr},
		{"push to a self-managed GitLab", "git push -o merge_request.create", "STDERR:\n" + pushed(selfManaged), selfManaged},
		{"push with stderr folded into stdout", "git push -o merge_request.create 2>&1", pushed(mr), mr},
		{"push after other output", "git commit -qm x && git push -o merge_request.create", "[x 1a2b3c4] x\nSTDERR:\n" + pushed(mr), mr},
		{"push without the option", "git push origin x", "STDERR:\n" + pushed(mr), ""},
		{"push with another option", "git push -o merge_request.target=main -o ci.skip origin x", "STDERR:\n" + pushed(mr), ""},
		{"push that created nothing", "git push -o merge_request.create origin x", offered, ""},
		{"failed push", "git push -o merge_request.create origin x", "STDERR:\n" + pushed(mr) + "\nerror: failed to push some refs\nExit code: 1", ""},
		{"commit message naming the option", "git commit -m 'push -o merge_request.create'", "STDERR:\n" + pushed(mr), ""},
		{"option that is a refspec", "git push origin -- -omr.create", "STDERR:\n" + pushed(mr), ""},
		{"merge request named off a remote line", "git push -o merge_request.create", "STDERR:\nremote: View merge request for x:\n" + mr, ""},
		{"own branch's PR after a create that failed", "gh pr create --fill", "STDERR:\n" + exists(own, url) + "\nExit code: 1", url},
		{"own branch's PR folded into stdout", "gh pr create --fill 2>&1 || true", exists(own, url), url},
		{"own branch's PR on stderr of a command that succeeded", "gh pr create --fill || true", "STDERR:\n" + exists(own, url), url},
		{"own branch in a fork", "gh pr create --fill", "STDERR:\n" + exists("me:"+own, url) + "\nExit code: 1", url},
		{"own branch's PR after a new one", "gh pr create --head a 2>&1; gh pr create 2>&1", next + "\n" + exists(own, url), next + "\n" + url},
		{"branch named like the own one", "gh pr create --fill", "STDERR:\n" + exists(own+"-2", url) + "\nExit code: 1", ""},
		{"own branch's PR printed by a command that creates none", "gh pr view --json url", exists(own, url), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Opened(tt.command, tt.output, func() string { return own }); strings.Join(got, "\n") != tt.want {
				t.Errorf("Opened = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOpenedBeforeSwitchingBranches(t *testing.T) {
	const command = `gh pr create --base canary --head feature --title "Add feature" --body-file body.md && git switch canary`
	const url = "https://github.com/example/repo/pull/23375"
	const output = url + "\nSTDERR:\nSwitched to branch 'canary'"
	got := Opened(command, output, func() string {
		t.Fatal("successful create looked up the current branch")
		return ""
	})
	if !slices.Equal(got, []string{url}) {
		t.Errorf("Opened = %q, want [%q]", got, url)
	}
}

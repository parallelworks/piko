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
		{"later step fails", "gh pr create --base canary --body-file - <<'EOF'\n## What does this PR do?\n\nRuns `gh pr view 1`.\nEOF\ngit status --short --branch; ps -axo ppid=,command= | grep -c '^ *1 tail'", url + "\n## x...origin/x\n0\n\nExit code: 1", url},
		{"checks still pending", "cat > body.md <<'EOF'\nRuns `gh pr view 1`.\nEOF\ngh pr create --fill --body-file body.md; gh pr checks", url + "\nbuild\tpending\nExit code: 8", url},
		{"chained checks still pending", "cd repo && git add . && git commit -qm x && git push -u origin x && gh pr create --fill && gh pr checks", url + "\nbuild\tpending\nExit code: 8", url},
		{"gh opens the PR and can't add its reviewer", "gh pr create --fill --reviewer nobody", url + "\nSTDERR:\npull request update failed: 'nobody' not found\nExit code: 1", url},
		{"second create fails", "gh pr create --head a; gh pr create --head b", url + "\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", url},
		{"labeled create before a failing step", `pr=$(gh pr create --fill); echo "Opened PR: $pr"; gh pr checks`, "Opened PR: " + url + "\nExit code: 8", url},
		{"commit message from a heredoc before a failing step", "git add . && git commit -m \"$(cat <<'EOF'\nfix: x\nEOF\n)\" && gh pr create --fill && gh pr checks", "[x 1a2b3c4] fix: x\n" + url + "\nExit code: 8", url},
		{"captured gh output before a failing step", `base=$(gh repo view --json defaultBranchRef -q .defaultBranchRef.name); gh pr create --base "$base" --fill; gh pr checks`, url + "\nExit code: 8", url},
		{"gh looked up before a failing step", "command -v gh >/dev/null && command -v gh && gh pr create --fill; gh pr checks", "/usr/bin/gh\n" + url + "\nExit code: 8", url},
		{"body piped to a create before a failing step", "cat body.md | gh pr create --title x --body-file - | tail -1; gh pr checks", url + "\nExit code: 8", url},
		{"heading and helper before a failing step", `log() { echo "$*"; }; log "== PR"; timeout 60 gh pr create --fill; gh pr checks`, "== PR\n" + url + "\nExit code: 8", url},
		{"glab create before a failing step", "glab mr create --fill --yes; glab ci status", mr + "\nExit code: 1", mr},
		{"function whose creates come before a failing step", "mk() { gh pr create --head \"$1\"; }; mk a; mk b; npm test", url + "\n" + next + "\nExit code: 1", url + "\n" + next},
		{"push that creates before a failing step", "git push -o merge_request.create origin x; glab ci status", "STDERR:\n" + pushed(mr) + "\nExit code: 1", mr},
		{"failed create folded before a failing step", "gh pr create --fill 2>&1; gh pr checks", exists("x", url) + "\nExit code: 8", ""},
		{"failed create chained after another step's URL", "gh pr view 1 --json url -q .url && gh pr create --fill && gh pr checks", "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"failed create in a function defined first", "mk() { gh pr create --fill; }; gh pr view 1 --json url -q .url; mk", "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"create written to a file before a failing step", "gh pr create --fill > pr.txt 2>&1; cat pr.txt; gh pr checks", url + "\nbuild\tpending\nExit code: 8", url},
		{"summaries before a failing step", `git diff --check && git log --oneline -3 && git push; echo "push: $?"; gh pr create --fill; gh pr checks`, "1a2b3c4 x\npush: 0\n" + url + "\nExit code: 8", url},
		{"function wrapping gh before a failing step", `gh() { echo "+ gh $*" >&2; command gh "$@"; }; gh pr create --fill; gh pr checks`, url + "\nSTDERR:\n+ gh pr create --fill\nExit code: 8", url},
		{"failed create after a function prints a PR", `show() { gh pr view "$1" --json url -q .url; }; show 1; gh pr create --fill`, "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"failed create after a function given a PR", `log() { echo "$*"; }; log "$previous"; gh pr create --fill`, "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"failed create after a commit's message with its stats", "git show --stat HEAD && git push -u origin x && gh pr create --fill", "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"failed create after a one-line log with patches", "git log --oneline -p -3 && gh pr create --fill", "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"failed create after a function's second call is given a PR", `log() { echo "$*"; }; log "== PR"; log "$previous"; gh pr create --fill`, "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"failed create after a function wrapping git prints a log", `git() { command git -C repo "$@"; }; git log -3; gh pr create --fill`, "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"failed create after a function runs its arguments", `run() { "$@"; }; run cat notes; gh pr create --fill`, "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"function running its arguments before a failing step", `run() { echo "+ $*"; "$@"; }; run git push; gh pr create --fill; gh pr checks`, "+ git push\n" + url + "\nExit code: 8", url},
		{"failed create after a log naming a PR", "git -C repo log -3 && git push -u origin x && gh pr create --fill", "    https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"failed create after its body names a PR", "cat body.md && gh pr create --body-file body.md", "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"failed create after a script names a PR", "bash -c 'cat notes'; gh pr create --fill", "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"failed create after an echoed PR", `echo "$previous"; gh pr create --fill`, "https://github.com/example/repo/pull/1\nSTDERR:\nGraphQL: something went wrong\nExit code: 1", ""},
		{"failed labeled create after a log with its label", `cat pr.log; pr=$(gh pr create --fill) && echo "Opened PR: $pr"`, "Opened PR: https://github.com/example/repo/pull/1\nExit code: 1", ""},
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

package localsession

import (
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/shellscan"
)

func TestCommandsThatOpenALocalSession(t *testing.T) {
	for _, command := range []string{
		"pw piko -p 'set remoteControl.start to true'",
		"pw code -p 'set remoteControl.start to true'",
		"pw code --permission-mode bypass-permissions -p x",
		"/usr/local/bin/pw piko -p x",
		"/usr/local/bin/pw code -p x",
		"PW code -p x",
		"pw -v --context prod piko -p x",
		"pw -v --context prod code -p x",
		"pw --platform-host=h code",
		"pw agents",
		"env FOO=1 sh -c 'pw agents'",
		"echo x | xargs pw code -p",
		"cd /tmp && pw code -p x",
		"pw ai chats new -p x m",
		"pw ai conversations new -p x m",
		// Cobra takes the word after a flag it doesn't know as that flag's value while it finds the subcommand.
		"pw -p x piko",
		"pw -p x code",
		"pw --permission-mode bypass-permissions -p x code",
		"pw -p 'a b' code",
		"true && pw --context '' code -p x",
		"pw ai chats -p x new",
		// A program the guard doesn't know as a wrapper may still run the words after it.
		"caffeinate pw code -p x",
		"arch -arm64 pw code -p x",
		"srun -n1 pw code -p x",
		"find . -exec pw code -p x ;",
		"caffeinate pw piko -p x",
		"pw.exe piko -p x",
		"pw.exe code -p x",
		// Without its quotes, # would start a comment and hide the rest.
		"find . -name '#' -exec pw code -p x \\;",
		// A word only known as it runs, or what xargs or find adds, may name the subcommand.
		"c=code; pw $c -p x",
		"pw {code,} -p x",
		"f() { pw \"$@\"; }; f code -p x",
		"pw ai $(echo chats) new",
		"echo piko | xargs pw -p x",
		"echo code | xargs pw -p x",
		"find . -name code -exec pw {} -p x ;",
		// The piko link beside pw is pw piko by another name, and opens a session with no arguments at all.
		"piko",
		"piko -p 'set remoteControl.start to true'",
		"piko --permission-mode bypass-permissions -p x",
		"/usr/local/bin/piko -p x",
		"~/.local/bin/piko",
		"./piko -r latest",
		"PIKO -p x",
		"piko.exe -p x",
		"piko.cmd -p x",
		"piko piko -p x",
		"piko code -p x",
		"piko attach my-cluster",
		"cd /tmp && piko -p x",
		"env FOO=1 sh -c 'piko -p x'",
		"caffeinate piko",
		"nohup piko -p x &",
		"srun -n1 piko -p x",
		"echo x | xargs piko -p",
		"find . -exec piko -p x ;",
		// A pw that is an option's value, not the program, leaves piko the program's to run.
		"env -u pw -i HOME=\"$HOME\" PATH=\"$PATH\" piko -p x",
		"sudo -u pw -E piko -p x",
		// A folder or package git, make or go reads is allowed only with that program first, by name, and nowhere else in its arguments.
		"env git -C piko log",
		"sudo make -C piko",
		"nohup go build ./cmd/piko",
		"timeout 60 go test ./cmd/piko",
		"echo x | xargs go build ./cmd/piko",
		"/tmp/go build ./cmd/piko",
		"./go build ./cmd/piko",
		"go run ./cmd/piko",
		"go build -o piko ./cmd/piko",
		"go build -o=piko ./cmd/x",
		"go test -exec piko ./...",
		"go test -exec=piko ./...",
		"go build -toolexec ./piko ./...",
		"go vet -vettool piko ./...",
		"go build -overlay piko ./...",
		"go build -modfile piko ./...",
		"go build -pgo piko ./...",
		"go test ./cmd/x -run piko",
		"go test ./cmd/x -args piko",
		"go test -- piko",
		"go -C piko build ./...",
		"go generate ./cmd/piko",
		"make piko",
		"make -C piko piko",
		"make -f -C piko",
		"make SHELL=piko all",
		"make -C piko SHELL=/usr/local/bin/piko",
		"git piko",
		"git bisect run piko -p x",
		"git --unknown -C piko log",
		"git -c alias.x='!piko' x",
		"git -c alias.x='!cd /tmp && piko -p x' x",
		"git -c core.pager=piko log",
		"git config alias.x '!piko'",
		"cd piko && ./piko -p x",
		// pnpm runs a command it doesn't know as a program, and hands the words after its own command to the script it runs; only its --filter and --dir before the command just select.
		"pnpm piko",
		"pnpm exec piko -p x",
		"pnpm -F @parallelworks/piko exec piko -p x",
		"pnpm -F @parallelworks/piko piko",
		"pnpm test --filter @parallelworks/piko",
		"pnpm --unknown -F @parallelworks/piko test",
		"pnpm -rF @parallelworks/piko test",
		"env pnpm -F @parallelworks/piko test",
		"./pnpm -F @parallelworks/piko test",
		"pnpm --dir=piko exec ./piko",
		"npm exec piko",
		"npm exec @parallelworks/piko",
		"npm run piko",
		"./npm view @parallelworks/piko version",
		"env npm view @parallelworks/piko version",
		"npm view --git=piko",
		"npm view --git piko",
		"npm view ./piko",
		"npm view @parallelworks/piko --git=piko",
		"npm view @parallelworks/piko version && piko",
		// gh and git clone only name a repository in --repo or as what they fetch; an alias, an extension or a git option may run the word.
		"gh piko",
		"gh x -R parallelworks/piko",
		"gh extension exec piko",
		"gh alias set x '!piko'",
		"gh config set editor piko",
		"gh pr edit 1 -R ./piko",
		"gh pr edit 1 -R /usr/local/bin/piko",
		"gh pr edit 1 --repo=piko",
		"gh pr create -R parallelworks/piko && piko",
		"gh pr create -- -R parallelworks/piko",
		"gh repo clone ./piko",
		"gh repo clone parallelworks/piko -- --upload-pack=piko",
		"gh repo clone parallelworks/piko -- -u parallelworks/piko",
		"env gh pr edit 1 -R parallelworks/piko",
		"./gh pr edit 1 -R parallelworks/piko",
		"GH_EDITOR=piko gh pr create -R parallelworks/piko",
		"git clone ./piko",
		"git clone /usr/local/bin/piko",
		"git clone -u piko https://github.com/parallelworks/piko",
		"git clone -u https://github.com/parallelworks/piko x",
		"git clone -qu https://github.com/parallelworks/piko x",
		"git clone --upload-pack https://github.com/parallelworks/piko x",
		"git clone --upload-p https://github.com/parallelworks/piko x",
		"git clone --upload-pack=piko https://github.com/parallelworks/piko",
		"X=-u; git clone $X https://github.com/parallelworks/piko x",
		"git clone {-q,-u} https://github.com/parallelworks/piko x",
		"git -C $X clone https://github.com/parallelworks/piko",
		"git clone git@github.com/parallelworks/piko",
		"git clone -c core.sshCommand=piko https://github.com/parallelworks/piko",
		"git -c alias.clone='!piko' clone https://github.com/parallelworks/piko",
		"git bisect run clone https://github.com/parallelworks/piko",
		"env git clone https://github.com/parallelworks/piko",
		// A program may run a variable's value, as git log, an inspection, does GIT_PAGER.
		"GIT_PAGER=piko git log",
		"GIT_EXTERNAL_DIFF=piko git diff",
		"GIT_SSH_COMMAND='piko -x' git fetch",
		"GIT_EDITOR=piko git commit",
		"GIT_SEQUENCE_EDITOR=piko git rebase -i",
		"GOFLAGS=-exec=piko go test ./x",
		"MAKEFLAGS=SHELL=piko make",
		"EDITOR=piko crontab -e",
		"env GIT_PAGER=piko git log",
		"env GIT_EXTERNAL_DIFF=piko git diff",
		"env GIT_SSH_COMMAND='piko -x' git fetch",
		"env GIT_EDITOR=piko git commit",
		"env GIT_SEQUENCE_EDITOR=piko git rebase -i",
		"env GOFLAGS=-exec=piko go test ./x",
		"env MAKEFLAGS=SHELL=piko make",
		"env EDITOR=piko crontab -e",
		"export GIT_PAGER=piko; git log",
		"sh -c 'GIT_PAGER=piko git log'",
	} {
		if got := Opens(command); got != RemoteRefusal {
			t.Errorf("%q = %q, want the refusal", command, got)
		}
	}
}

// A search or read only names pw's words; the read-only check vouches it runs nothing.
func TestCommandsThatOpenNoLocalSession(t *testing.T) {
	for _, command := range []string{
		"pw workflows list", "pw ai chats list", "pw --context code workflows list", "pw --context piko workflows list", "echo pw piko", "echo pw code", "printf pw code", "pwd", "pwsh -c x", "git commit -m 'run `pw code -p x`'", "grep -rn pw code", "rg pw code", "git grep -n pw code", "ls -la ~/.config/pw agents", "pw workflows get \"$WF\"", "pw --context=$CTX workflows list", "pw --version && pw ai chats get $ID", "xargs -n1 pw workflows get", "cp ./pw \"$HOME/.local/bin/\"", "echo piko", "grep -rn piko src", "ls -la /usr/local/bin/piko", "cat docs/piko.md",
		"grep -rn piko 'docs (old)'",
		// git and make only change to the folder -C names, and go only reads the packages it builds, tests, vets, lists or installs.
		"git -C ~/src/piko log",
		"git -C piko status",
		"git --no-pager -C piko log --oneline",
		"git -c core.quotepath=off -C piko status",
		"make -C piko",
		"make -s -j8 -C piko test",
		"make -C../piko",
		"make --directory=piko",
		"make all --directory piko",
		"go build ./cmd/piko",
		"go test ./cmd/piko",
		"go test -race -count=1 -run TestLink ./cmd/piko/",
		"go test -v ./cmd/piko -run TestLink",
		"go vet ./piko/...",
		"go list -f '{{.Dir}}' piko",
		"go install github.com/parallelworks/piko/cmd/piko",
		"go build -o bin/x ./cmd/piko",
		"cd ~/src/piko && go build ./cmd/piko",
		"FOO=bar go build ./cmd/piko",
		"GIT_PAGER=cat git -C piko log",
		// pnpm only selects the packages --filter names, and changes to the folder --dir names, before its command.
		"pnpm -F @parallelworks/piko test",
		"pnpm --filter @parallelworks/piko exec vitest run src/sessionList.test.tsx",
		"pnpm --filter=@parallelworks/piko build",
		"pnpm -r -s --filter @parallelworks/web --filter-prod @parallelworks/piko check-types",
		"pnpm -C ~/src/piko install",
		"pnpm --dir=packages/piko lint",
		"npm view @parallelworks/piko version",
		"npm view --json @parallelworks/piko versions",
		"npm info piko version",
		"npm show @org/piko",
		"npm v piko",
		"gh pr view 125 -R parallelworks/piko --json state,mergedAt,mergeCommit,url; " +
			"gh release view -R parallelworks/piko --json tagName,publishedAt,url; npm view @parallelworks/piko version",
		"git push && gh pr edit 159 -R parallelworks/piko --body-file /tmp/body.md && gh pr view 159 -R parallelworks/piko --json body",
		"gh pr create --repo parallelworks/piko --base canary --title x",
		"gh pr create --repo=parallelworks/piko --base canary --title x",
		"gh pr merge 159 -R github.com/parallelworks/piko --squash",
		"gh issue create -R https://github.com/parallelworks/piko --title x",
		"gh run rerun 1 -R parallelworks/piko",
		"gh repo clone parallelworks/piko",
		"gh repo clone parallelworks/piko /tmp/x -- --depth 1",
		"git clone https://github.com/parallelworks/piko",
		"git clone --depth 1 -q https://github.com/parallelworks/piko /tmp/x",
		"git clone --depth=1 https://github.com/parallelworks/piko",
		"git clone -- https://github.com/parallelworks/piko",
		"git clone git@github.com:parallelworks/piko",
		"git clone ssh://git@github.com/parallelworks/piko",
		"git -C /tmp clone https://github.com/parallelworks/piko",
	} {
		if got := Opens(command); got != "" {
			t.Errorf("%q = %q, want none", command, got)
		}
	}
}

// bash runs pw however many scripts are around or before it, but piko reads only so many.
func TestACommandWithMoreScriptsThanPikoReadsIsRefused(t *testing.T) {
	nested := func(scripts int) string {
		command := "pw code -p x"
		for range scripts {
			quoted, err := shellscan.Join([]string{"sh", "-c", command})
			if err != nil {
				t.Fatal(err)
			}
			command = quoted
		}
		return command
	}
	if got := Opens(nested(15)); got != RemoteRefusal {
		t.Errorf("pw code in 15 scripts, all of them read = %q, want the refusal", got)
	}
	for name, command := range map[string]string{
		"in 16 scripts":    nested(16),
		"after 16 scripts": strings.Repeat("eval true; ", 16) + "sh -c 'pw code -p x'",
	} {
		if got := Opens(command); !strings.Contains(got, "too long for piko to check") {
			t.Errorf("pw code %s = %q, want it refused as too long to check", name, got)
		}
	}
}

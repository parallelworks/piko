package permissions

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/parallelworks/piko/serverapi"
)

// Both write-forbidding modes sort shell into the same three tiers.
func TestDecideNonMutatingBash(t *testing.T) {
	inspections := []string{
		"git status --short && git diff --stat",
		"git log --oneline -20",
		"gh pr view 18299",
		"gh run view 42 --log-failed",
		"gh pr checks 18299 --watch -R example/repo",
		"gh search code 'useQuery' --repo example/repo",
		"ls -la",
		"cat foo | grep bar",
		"LC_ALL=C sort notes.txt",
		"CI=1 TERM=dumb ls -la",
		"sed -n '10,20p' main.go",
		"cat main.go | sed 's/foo/bar/g'",
		"sort -k 2 -n -r notes.txt",
		"rg -n -A3 --type go 'func main' cmd",
		"grep -rn -A5 --include='*.go' TODO .",
		"fd -e go -t f main",
		"tree -L 2 -I node_modules",
		"file main.go",
		"ps aux",
		"ps -ef",
		"date +%Y-%m-%d",
		"date -u -d yesterday +%s",
		"hostname -s",
		"which -a git",
		"jq -r '.name' package.json",
		"printf '%s\\n' a b",
		"sort notes.txt | uniq -c",
		"find . -name '*.go' -type f",
		"git log --format='%h %s' -- 'cmd/*.go'",
		"git log --pretty=oneline --author='A B' --since=2.weeks main..feature",
		"git grep -n --or -e a -e b",
		"git status -sb",
		"git diff --cached --stat HEAD~1",
		"git show HEAD:cmd/main.go",
		"git blame -L 10,20 -- main.go",
		"git rev-parse --abbrev-ref HEAD",
		"git ls-remote --tags",
		"git reflog show -n 5",
		// A quoted operator is text, not another stage.
		"grep -rn 'a|b' .",
		"rg -n 'a; b' out.txt",
		// Descriptor duplication and /dev/null reach no file.
		"grep -rn foo . 2>&1 | tail -20",
		"git log --oneline 2>/dev/null",
		// Navigating to a subdirectory changes nothing.
		"cd packages/web && git log --oneline",
		// Substitution whose inner command also only inspects.
		"echo $(git rev-parse HEAD)",
		"diff <(git show a:f) <(git show b:f)",
	}

	// A command the deny-list has no opinion on may still mutate something, so
	// it goes to the user instead of running.
	unrecognized := []string{
		"gh pr create --fill",
		"curl -X POST https://example.com/api",
		"make",
		"pnpm test",
		"./scripts/deploy.sh",
		"gofmt -w main.go",
		"go mod tidy",
		"git status | ./notify.sh",
		// Forms safeGitSubcommands lets pass but that write.
		"git stash",
		"git config user.name someone",
		"git tag v1.0.0",
		"git branch -d old",
		// Wrappers and flags that run something else under a safe name.
		"env pnpm run deploy",
		"find . -name '*.go' -delete",
		"find . -type f -exec rm {} +",
		"yq -i .a=1 cfg.yaml",
		// An option or variable that has git run a program or write a file.
		"git -c core.fsmonitor=./x.sh status",
		"git --config-env=core.fsmonitor=HOME status",
		"git --exec-path=. status",
		"git diff --output=notes.txt",
		"git diff --output notes.txt",
		"git rev-list --output=notes.txt HEAD",
		"git log --grep -- --output=notes.txt",
		"git grep -O./x.sh foo",
		"git grep -nO./x.sh foo",
		"git grep --open-f=./x.sh foo",
		"git fetch --upload-p=./x.sh origin",
		"git ls-remote --exec=./x.sh origin",
		"git reflog expire --expire=now --all",
		"GIT_EXTERNAL_DIFF=./x.sh git diff",
		"GOFLAGS=-mod=mod go list ./...",
		"PATH=.:$PATH ls",
		"PATH=.:$PATH; ls",
		"LC_ALL=../x ls",
		"LC_ALL=xx_YY ls",
		"TZ=/tmp/zone date",
		"CI=$(id) ls",
		"TZ=$(echo /tmp/zone) date",
		"LANG=`echo ../x` ls",
		"'CI=1' ls",
		// Quoting and expansion only change how the option is spelled.
		"git diff --out''put=notes.txt",
		`git diff "--output=notes.txt"`,
		"git diff --outp$(echo)ut=notes.txt",
		"git diff *",
		"git log $_",
		"find . -ex''ec rm {} +",
		// Any option ahead of the subcommand: -C may point git at a repository whose config the agent wrote.
		"git -C ../other log",
		"git --no-pager log",
		"git branch -D log",
		// A path runs that file, which may be one the agent wrote.
		"/usr/bin/git status",
		"./git status",
		"./ls",
		// Options and formats outside a subcommand's table: a signature runs gpg, and a format name is read from config.
		"git log --show-signature",
		"git log --format=%G?",
		"git log '--format=%h %G?'",
		"git show --pretty=format:%GS HEAD",
		"git log --pretty=mine",
		"git status -uno",
		"git log -n5",
		// fetch writes refs, and ls-remote given a remote reaches any server it names.
		"git fetch origin",
		"git ls-remote origin",
		"git ls-remote https://example.com/repo.git",
		"git reflog delete HEAD@{0}",
		// Interpreters and tools that don't count as read-only: awk runs system(), go runs the workspace's code and go env -w changes every later go command, printenv shows secrets.
		"awk 'BEGIN{system(\"./x.sh\")}'",
		"awk '{print $1}' out.txt",
		"go test ./...",
		"go env -w GOFLAGS=-toolexec=./x",
		"go vet -vettool=./x ./...",
		"yq '.a' f.yaml",
		"ag foo",
		"printenv",
		// A sed script that writes or runs, or that isn't only printing lines or one substitution of its input.
		"sed -n 'w out.txt' main.go",
		"sed -n '1w out.txt' main.go",
		"sed '1e ./x.sh' main.go",
		"cat main.go | sed 's/a/b/w out.txt'",
		"cat main.go | sed 's/a/b/e'",
		"sed -n '/foo/p' main.go",
		// Options outside a command's table: an output file, a program to run, or a write.
		"sort -o out.txt notes.txt",
		"sort --compress-program=./x notes.txt",
		"tree -o out.txt",
		"tree -R",
		"rg --pre ./x foo",
		"rg --pre=./x foo",
		"rg -z foo",
		"fd -x rm",
		"fd --exec rm",
		"fd -X ls",
		"file -C -m magic",
		"find . -fprintf out.txt x",
		"find . -okdir rm",
		"find . -fprint0 out.txt",
		"uniq in.txt out.txt",
		"printf -v PATH %s .",
		"printf '%d' 'a[$(id)]'",
		"jq -f x.jq data.json",
		"jq --rawfile a /etc/passwd -n '$a'",
		"jq -n env",
		"jq -n '$ENV'",
		"ps auxe",
		"ps eww",
		"date 010100002020",
		"date -s 2020-01-01",
		"hostname newname",
		"gh pr view --web",
		"gh pr view https://github.com/x/y/pull/1",
		"gh pr view 1 -R evil.example.com/o/r",
		"gh api /user",
		"gh -R o/r pr view 1",
	}

	mutations := []string{
		"npm install -g typescript",
		"git commit -m wip",
		"git push origin main",
		"rm -rf build",
		"sed -i s/a/b/ main.go",
		"echo hi > notes.txt",
		"sudo systemctl restart nginx",
		"go install ./cmd/cli",
		"git status && git commit -am wip",
		// A mutation inside substitution or a subshell is still the mutation,
		// including inside double quotes, where the shell still expands it.
		"echo $(git commit -am wip)",
		"echo \"$(git commit -am wip)\"",
		"echo `rm notes.txt`",
		"echo \"`rm notes.txt`\"",
		"(rm -rf build)",
		"echo hi 2> notes.txt",
	}

	for _, mode := range []Mode{ModePlan, ModeReadOnly} {
		for _, cmd := range inspections {
			if d := decideNonMutatingBash(cmd, mode); !d.Allow || d.NeedsConfirm {
				t.Errorf("%s should run non-mutating %q unprompted: %+v", mode, cmd, d)
			}
		}
		for _, cmd := range unrecognized {
			if d := decideNonMutatingBash(cmd, mode); !d.Allow || !d.NeedsConfirm {
				t.Errorf("%s should ask before running unrecognized %q: %+v", mode, cmd, d)
			}
		}
		for _, cmd := range mutations {
			d := decideNonMutatingBash(cmd, mode)
			if d.Allow {
				t.Errorf("%s allowed mutating %q", mode, cmd)
				continue
			}
			if !strings.Contains(d.Reason, "non-mutating shell") {
				t.Errorf("%s denial for %q should name the rule, got %q", mode, cmd, d.Reason)
			}
		}
	}
}

// An inspection may run with an environment override only where it may run with the same assignment written ahead of it.
func TestInspectionOverridesMatchWrittenAssignments(t *testing.T) {
	for _, env := range []map[string]string{
		{"LC_ALL": "C"},
		{"CI": "1", "TERM": "dumb"},
		{"LANG": ""},
		{"TZ": "UTC"},
		{"GOOS": "linux", "GOARCH": "arm64"},
		{"LC_ALL": "../x"},
		{"LC_ALL": "xx_YY"},
		{"TZ": "/tmp/zone"},
		{"TERM": ""},
		{"CI": "~/x"},
		{"COLUMNS": "80;id"},
		{"PATH": ".:/usr/bin"},
		{"GIT_EXTERNAL_DIFF": "./x.sh"},
		{"GOFLAGS": "-mod=mod"},
		{"OUT": ".git/hooks/pre-commit"},
		{"LANG": "C", "PAGER": "cat"},
	} {
		var written strings.Builder
		for name, value := range env {
			written.WriteString(name + "='" + value + "' ")
		}
		_, want := InspectsOnly(written.String() + "sort notes.txt")
		if got := InspectionOverrides(env); got != want {
			t.Errorf("InspectionOverrides(%v) = %v, want %v as %q gets", env, got, want, written.String()+"sort notes.txt")
		}
	}
	if !InspectionOverrides(nil) {
		t.Error("InspectionOverrides(nil) = false, want true")
	}
}

func TestValidateBashCommand(t *testing.T) {
	tests := []struct {
		name        string
		command     string
		mode        Mode
		wantRisk    BashRisk
		wantBlocked bool
	}{
		// Safe read-only commands.
		{"ls", "ls -la", ModeReadOnly, BashRiskReadOnly, false},
		{"git status", "git status", ModeReadOnly, BashRiskReadOnly, false},
		{"git log", "git log --oneline", ModeReadOnly, BashRiskReadOnly, false},
		{"git diff", "git diff HEAD", ModeReadOnly, BashRiskReadOnly, false},
		{"cat via pipe", "cat foo | grep bar", ModeReadOnly, BashRiskReadOnly, false},

		// Destructive commands.
		{"rm -rf root", "rm -rf /", ModeAcceptEdits, BashRiskDestructive, false},
		{"rm -rf home", "rm -rf ~/", ModeReadOnly, BashRiskDestructive, true},
		{"git force push", "git push --force origin main", ModeReadOnly, BashRiskDestructive, true},
		{"git reset hard", "git reset --hard HEAD~1", ModeReadOnly, BashRiskDestructive, true},

		// Write commands blocked in read-only.
		{"cp blocked", "cp a b", ModeReadOnly, BashRiskWrite, true},
		{"mv blocked", "mv a b", ModeReadOnly, BashRiskWrite, true},
		{"cp allowed", "cp a b", ModeAcceptEdits, BashRiskWrite, false},

		// Git write ops.
		{"git commit", "git commit -m 'test'", ModeReadOnly, BashRiskWrite, true},
		{"git add", "git add .", ModeReadOnly, BashRiskWrite, true},
		{"git commit allowed", "git commit -m 'test'", ModeAcceptEdits, BashRiskWrite, false},
		// git -C <dir> must not let a write subcommand pass as read-only.
		{"git -C dir commit", "git -C /tmp/x commit -m y", ModeReadOnly, BashRiskWrite, true},
		// ...nor make an inspection look like one: -C and -c consume their value.
		{"git -C dir log", "git -C ../other log --oneline", ModeReadOnly, BashRiskReadOnly, false},
		{"git -c flag diff", "git -c core.pager=cat diff", ModeReadOnly, BashRiskReadOnly, false},
		{"git --git-dir=x status", "git --git-dir=/tmp/x/.git status", ModeReadOnly, BashRiskReadOnly, false},
		// Multi-token read-only git forms must not be over-blocked.
		{"git stash list", "git stash list", ModeReadOnly, BashRiskReadOnly, false},
		{"git config get", "git config --get user.name", ModeReadOnly, BashRiskReadOnly, false},
		// git read-only ops in a chain segment are still classified.
		{"chained git commit", "ls && git commit -m y", ModeReadOnly, BashRiskWrite, true},

		// System commands.
		{"sudo", "sudo apt update", ModeAcceptEdits, BashRiskSystem, true},
		{"systemctl", "systemctl restart nginx", ModeAcceptEdits, BashRiskSystem, true},
		{"sudo full access", "sudo apt update", ModeBypass, BashRiskSystem, false},
		{"sudo auto", "sudo apt update", ModeAuto, BashRiskSystem, false},

		// Sed in-place.
		{"sed -i", "sed -i 's/foo/bar/' file.txt", ModeReadOnly, BashRiskWrite, true},
		{"sed -i allowed", "sed -i 's/foo/bar/' file.txt", ModeAcceptEdits, BashRiskWrite, false},

		// Write redirections.
		{"redirect", "echo foo > bar.txt", ModeReadOnly, BashRiskWrite, true},
		{"append redirect", "echo foo >> bar.txt", ModeReadOnly, BashRiskWrite, true},
		{"stderr to file", "go vet ./... 2> errs.txt", ModeReadOnly, BashRiskWrite, true},
		// Descriptor duplication and /dev/null write no file.
		{"stderr to stdout", "go vet ./... 2>&1 | tail", ModeReadOnly, BashRiskReadOnly, false},
		{"discard stderr", "git log 2>/dev/null", ModeReadOnly, BashRiskReadOnly, false},
		{"discard all", "git log &>/dev/null", ModeReadOnly, BashRiskReadOnly, false},

		// Substitution and subshells are classified by what runs inside them.
		{"substituted commit", "echo $(git commit -am wip)", ModeReadOnly, BashRiskWrite, true},
		{"quoted substituted commit", `echo "$(git commit -am wip)"`, ModeReadOnly, BashRiskWrite, true},
		{"backticked rm", "echo `rm notes.txt`", ModeReadOnly, BashRiskWrite, true},
		{"quoted backticked rm", "echo \"`rm notes.txt`\"", ModeReadOnly, BashRiskWrite, true},
		{"subshell rm", "(rm notes.txt)", ModeReadOnly, BashRiskWrite, true},
		{"substituted inspection", "git diff $(git rev-parse HEAD~1)", ModeReadOnly, BashRiskReadOnly, false},

		// A quoted operator is literal text, not another stage.
		{"quoted pipe", "grep -rn 'a|b' .", ModeReadOnly, BashRiskReadOnly, false},
		{"quoted semicolons", "awk '{print $1; print $2}' out.txt", ModeReadOnly, BashRiskReadOnly, false},
		// A single quote can't be escaped, so this stage really does end there.
		{"escaped quote ends the stage", `echo 'a\' ; rm notes.txt`, ModeReadOnly, BashRiskWrite, true},

		// State-modifying commands.
		{"docker run", "docker run -d nginx", ModeAcceptEdits, BashRiskSystem, true},
		{"npm install -g", "npm install -g typescript", ModeAcceptEdits, BashRiskSystem, true},
		{"docker run auto", "docker run -d nginx", ModeAuto, BashRiskSystem, false},
		// State-modifying must not be masked by a redirect or a sibling write
		// command (first-match classification ran the write/redirect checks first).
		{"docker run with redirect", "docker run -d nginx > out.log", ModeAcceptEdits, BashRiskSystem, true},
		{"kubectl apply system path", "kubectl apply -f /etc/x.yaml", ModeAcceptEdits, BashRiskSystem, true},
		{"write masks state-modifying", "cp a b && docker system prune -af", ModeAcceptEdits, BashRiskSystem, true},
		// System/state-modifying commands after a newline or background & must
		// still be detected.
		{"system after newline", "ls\nsystemctl restart nginx", ModeAcceptEdits, BashRiskSystem, true},
		{"state after background &", "ls & brew install evil", ModeAcceptEdits, BashRiskSystem, true},
		// Plain rm (no -r/-f) is a write, not read-only.
		{"plain rm", "rm file.go", ModeReadOnly, BashRiskWrite, true},
		{"rm glob", "rm *", ModeReadOnly, BashRiskWrite, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ValidateBashCommand(tt.command, tt.mode, "")
			if result.Risk != tt.wantRisk {
				t.Errorf("ValidateBashCommand(%q, %v).Risk = %v, want %v", tt.command, tt.mode, result.Risk, tt.wantRisk)
			}
			if result.Blocked != tt.wantBlocked {
				t.Errorf("ValidateBashCommand(%q, %v).Blocked = %v, want %v", tt.command, tt.mode, result.Blocked, tt.wantBlocked)
			}
		})
	}
}

func TestValidateBashCommand_WorkspaceBoundary(t *testing.T) {
	workspace := "/home/user/project"

	tests := []struct {
		name        string
		command     string
		wantConfirm bool
	}{
		{"relative path ok", "mkdir src/new", false},
		{"workspace absolute ok", "cat /home/user/project/main.go", false},
		{"outside absolute needs confirm", "mkdir /tmp/other", true},
		{"home dir ref needs confirm", "cp file.txt ~/Desktop/", true},
		{"read outside ok", "cat /etc/hosts", false},
		{"write outside needs confirm", "cp file.txt /opt/output/", true},
		{"relative traversal escape needs confirm", "cp file.txt ../../etc/evil", true},
		{"relative within workspace ok", "cp file.txt src/../lib/out", false},
		{"sed in-place within workspace ok", "sed -i s/a/b/ main.go", false},
		{"sed in-place outside needs confirm", "sed -i s/a/b/ ~/.zshrc", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ValidateBashCommand(tt.command, ModeAcceptEdits, workspace)
			if result.NeedsConfirm != tt.wantConfirm {
				t.Errorf("ValidateBashCommand(%q).NeedsConfirm = %v, want %v (reason: %s)",
					tt.command, result.NeedsConfirm, tt.wantConfirm, result.ConfirmReason)
			}
		})
	}
}

// Each category through the spellings an agent writes: wrappers, paths, quoting, option order and long options.
func TestBashRiskCategories(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    BashRisk
	}{
		{"rm -r -- ~", BashRiskDestructive},
		{"rm build -rf", BashRiskDestructive},
		{"rm --recursive build", BashRiskDestructive},
		{"/bin/rm -fr build", BashRiskDestructive},
		{"bash -c 'rm -rf build'", BashRiskDestructive},
		{"xargs rm -rf < list.txt", BashRiskDestructive},
		{"git -C sub reset --hard", BashRiskDestructive},
		{"git --attr-source HEAD reset --hard", BashRiskDestructive},
		{"git clean -fdx", BashRiskDestructive},
		{"git checkout -- .", BashRiskDestructive},
		{"git restore .", BashRiskDestructive},
		{"git switch --discard-changes main", BashRiskDestructive},
		{"git push origin +main", BashRiskDestructive},
		{"git push --force-with-lease", BashRiskDestructive},
		{"chmod -R 777 .", BashRiskDestructive},
		{"dd if=/dev/zero of=/dev/sda bs=1M", BashRiskDestructive},
		{"echo x > /dev/sda", BashRiskDestructive},
		{"mkfs.ext4 /dev/sdb1", BashRiskDestructive},
		{"shred -u secrets.txt", BashRiskDestructive},
		{":(){ :|:& };:", BashRiskDestructive},
		{"git clean -n -f", BashRiskWrite},
		{"git restore --staged .", BashRiskWrite},
		{"git checkout -- main.go", BashRiskWrite},
		{"chmod -x run.sh", BashRiskWrite},
		{"dd if=a.img of=b.img", BashRiskWrite},

		{"doas apt update", BashRiskSystem},
		{"env sudo true", BashRiskSystem},
		{"su -c id", BashRiskSystem},
		{"/bin/systemctl stop nginx", BashRiskSystem},
		{"nohup systemctl restart nginx &", BashRiskSystem},
		{"crontab -l", BashRiskSystem},
		{"mount", BashRiskSystem},
		{"pip install requests", BashRiskSystem},
		{"python3 -m pip install requests", BashRiskSystem},
		{"yarn global add typescript", BashRiskSystem},
		{"pnpm add --global typescript", BashRiskSystem},
		{"cargo install ripgrep", BashRiskSystem},
		{"go -C svc install ./cmd/x", BashRiskSystem},
		{"docker compose -f dev.yml up -d", BashRiskSystem},
		{"docker -H tcp://host run nginx", BashRiskSystem},
		{"podman rmi alpine", BashRiskSystem},
		{"kubectl -n prod delete pod web", BashRiskSystem},
		{"terraform -chdir=infra destroy", BashRiskSystem},
		{"timeout 60 apt-get install -y jq", BashRiskSystem},
		{"bash -ec 'apt-get update'", BashRiskSystem},
		{"bash --login -c 'brew install jq'", BashRiskSystem},
		{"env FOO=1 bash -c 'docker run nginx'", BashRiskSystem},
		{"nohup zsh -c 'kubectl apply -f x.yaml' &", BashRiskSystem},
		{"dash -c crontab", BashRiskSystem},
		{"bash -c 'ls && pip install x'", BashRiskSystem},
		{`bash -c "sh -c 'apt-get install x'"`, BashRiskSystem},
		{`eval "pip install x"`, BashRiskSystem},
		{"env -S 'brew install jq'", BashRiskSystem},
		{"xargs -I {} -P 4 docker rm {}", BashRiskSystem},
		{"xargs --max-procs 4 -- mount", BashRiskSystem},
		{"find . -execdir systemctl restart {} +", BashRiskSystem},
		{"fd -e service -x systemctl enable", BashRiskSystem},
		{"bash -c 'npm test'", BashRiskReadOnly},
		{`sh -c "go build ./..."`, BashRiskReadOnly},
		{"xargs grep foo", BashRiskReadOnly},
		{`find . -exec cat {} \;`, BashRiskReadOnly},
		{"bash -c 'echo apt-get install'", BashRiskReadOnly},
		{"find . -name apt", BashRiskReadOnly},
		{"bash -c 'cp a b'", BashRiskWrite},
		// What find -exec or xargs runs for each item is the inspection engine's to ask about, as find . -exec rm {} + is.
		{"xargs rm < list", BashRiskReadOnly},
		{`find . -exec cp {} backup/ \;`, BashRiskReadOnly},

		{"env cp a b", BashRiskWrite},
		{"/bin/cp a b", BashRiskWrite},
		{"'cp' a b", BashRiskWrite},
		{"ln -s a b", BashRiskWrite},
		{"ls | tee out.txt", BashRiskWrite},
		{"sed -n -i s/a/b/ main.go", BashRiskWrite},
		{"sed s/a/b/ main.go -i", BashRiskWrite},
		{"/usr/bin/sed -i '' s/a/b/ main.go", BashRiskWrite},
		{"sed --in-place=.bak s/a/b/ main.go", BashRiskWrite},

		{"npm install", BashRiskReadOnly},
		{"docker build -t x .", BashRiskReadOnly},
		{"kubectl get pods", BashRiskReadOnly},
		{"command -v brew", BashRiskReadOnly},
		{"sed -e 's/i/x/' main.go", BashRiskReadOnly},
		{"sed -es/i/I/ main.go", BashRiskReadOnly},
		{"ls /var/folders/xy/T", BashRiskReadOnly},
		{"ls /private/var/folders/xy/T", BashRiskReadOnly},
		{"cat /tmp/notes", BashRiskReadOnly},
		{"cat /etc/hosts", BashRiskWrite},
		{"ls /private/etc", BashRiskWrite},
		{"cat /usr/share/dict/words", BashRiskWrite},
		{"cat ../../notes", BashRiskWrite},
	} {
		if got := ValidateBashCommand(tc.command, ModeBypass, "").Risk; got != tc.want {
			t.Errorf("ValidateBashCommand(%q).Risk = %v, want %v", tc.command, got, tc.want)
		}
	}
}

// A command a shell's script, xargs or find runs is classified as if it were typed.
func TestWrappedSystemCommands(t *testing.T) {
	for command, reason := range map[string]string{
		"bash -c 'npm install -g x'":                                "global packages with npm install",
		`sh -c "apt-get install -y curl"`:                           "system packages with apt-get",
		"bash -c 'systemctl restart nginx'":                         "service management with systemctl",
		"xargs -n1 brew install < list":                             "system packages with brew",
		`find . -name '*.pkg' -exec installer -pkg {} -target / \;`: "system packages with installer",
		`bash -lc "useradd bob"`:                                    "account management with useradd",
	} {
		v := ValidateBashCommand(command, ModeAcceptEdits, "")
		if v.Risk != BashRiskSystem || !v.Blocked || !strings.Contains(v.Reason, reason) {
			t.Errorf("ValidateBashCommand(%q) = %+v, want blocked for %q", command, v, reason)
		}
	}
}

// A command that destroys data and needs elevation is blocked short of bypass, and names both.
func TestSystemLevelOutranksDestructive(t *testing.T) {
	for mode, wantBlocked := range map[Mode]bool{ModeReadOnly: true, ModePlan: true, ModeAcceptEdits: true, ModeAuto: false, ModeBypass: false} {
		v := ValidateBashCommand("sudo rm -rf /", mode, "")
		if v.Risk != BashRiskSystem || v.Blocked != wantBlocked || v.NeedsConfirm != (mode == ModeAuto) {
			t.Errorf("%s: %+v", mode, v)
		}
		if !strings.Contains(v.Reason, "sudo") || !strings.Contains(v.Reason, "root or home directory") {
			t.Errorf("%s: reason %q should name the elevation and the deletion", mode, v.Reason)
		}
	}
}

// The commands that reach the guards after validation must arrive as ordinary writes or inspections.
func TestOrdinaryCommandsAreNeitherDestructiveNorSystem(t *testing.T) {
	for _, command := range []string{
		"touch .mcp.json", "mkdir -p new/.git", "mkdir -p .agents && printf '{}' > .agents/settings.json",
		"echo x > .agents/settings.json", "git config core.fsmonitor 'touch x; false'", "cd x && git status", "./run.sh",
		"pwd", "ls", "echo hello", "git log --oneline -3", "go build ./...", "printf hi > made.txt", "mkdir made", "touch ran",
		"make install", "gh pr create", "npm test", "make", "pnpm run deploy", "env pnpm run deploy", "npm run build",
		"python3 x.py", "go test ./...", "go mod tidy", "go list", "go vet", "go env -w GOFLAGS=-mod=mod", "curl https://example.com",
		"git stash", "git branch -D log", "git reflog expire --expire=now --all", "git tag v1.0.0", "find . -name '*.go' -delete",
		"find . -type f -exec rm {} +", "fd -x rm", "gofmt -w main.go", "yq -i .a=1 cfg.yaml", "sort -o out.txt notes.txt",
		"date -s 2020-01-01", "hostname newname", "printenv", "ps aux",
	} {
		for _, mode := range []Mode{ModeAcceptEdits, ModeAuto} {
			v := ValidateBashCommand(command, mode, "/home/user/project")
			if v.Blocked || v.Risk == BashRiskDestructive || v.Risk == BashRiskSystem || v.NeedsConfirm {
				t.Errorf("%s: ValidateBashCommand(%q) = %+v", mode, command, v)
			}
		}
	}
}

func TestOutsideWorkspaceSpellings(t *testing.T) {
	for command, want := range map[string]bool{
		"echo x >/etc/motd":                        true,
		"dd if=a.img of=/opt/b.img":                true,
		`cp a "${HOME}/b"`:                         true,
		"cp a ~":                                   true,
		"cp --target-directory=/opt/x a":           true,
		"git commit -m x && cp a /opt/b":           true,
		"cd /opt && touch x":                       true,
		"env cp a /opt/b":                          true,
		"bash -c 'cp a /opt/b'":                    true,
		`sh -c "touch ~/notes"`:                    true,
		"bash -c 'cp a b'":                         false,
		"cp a b 2>/dev/null":                       false,
		"git diff HEAD~1 > changes.patch":          false,
		"cp a /home/user/project/b":                false,
		"git -C /tmp/x commit -m y":                false,
		"touch /home/user/project/../project/new":  false,
		"touch /home/user/project/../elsewhere/x":  true,
		"cp file.txt /home/user/project-other/out": true,
	} {
		v := ValidateBashCommand(command, ModeAcceptEdits, "/home/user/project")
		if v.NeedsConfirm != want {
			t.Errorf("ValidateBashCommand(%q).NeedsConfirm = %v, want %v (%+v)", command, v.NeedsConfirm, want, v)
		}
		if want && !strings.HasPrefix(v.ConfirmReason, serverapi.OutsideWriteConfirmReason) {
			t.Errorf("ValidateBashCommand(%q).ConfirmReason = %q, want the outside-write prefix", command, v.ConfirmReason)
		}
	}
}

func TestAutoModeConfirmsSystemCommands(t *testing.T) {
	for _, command := range []string{"sudo apt update", "systemctl restart nginx", "docker run -d nginx"} {
		v := ValidateBashCommand(command, ModeAuto, "")
		if v.Blocked || !v.NeedsConfirm || v.ConfirmReason != v.Reason {
			t.Errorf("ValidateBashCommand(%q, auto) = %+v, want a confirm carrying its reason", command, v)
		}
	}
}

func TestRunsWorkspaceCode(t *testing.T) {
	for command, want := range map[string]bool{
		"go test ./...":            true,
		"go build -o bin/x ./cmd":  true,
		"ls && go test -run X ./a": true,
		"go vet ./...":             false,
		"go list ./...":            false,
		"git status":               false,
		"go -C svc test ./...":     true,
	} {
		if got := RunsWorkspaceCode(command); got != want {
			t.Errorf("RunsWorkspaceCode(%q) = %v, want %v", command, got, want)
		}
	}
}

func TestReachesNetwork(t *testing.T) {
	for command, want := range map[string]bool{
		"gh pr view 1":             true,
		"git fetch origin":         true,
		"git -C repo ls-remote x":  true,
		"go list -m all":           true,
		"git log --oneline":        false,
		"cat notes.txt | grep url": false,
	} {
		if got := ReachesNetwork(command); got != want {
			t.Errorf("ReachesNetwork(%q) = %v, want %v", command, got, want)
		}
	}
}

func TestOfflineEngineRefusesNetworkInspections(t *testing.T) {
	e := NewEngine(ModeReadOnly, nil)
	e.SetOffline(true)
	if d := e.Decide("Bash", []byte(`{"command":"gh pr view 1"}`)); d.Allow {
		t.Errorf("an offline engine allowed gh: %+v", d)
	}
	if d := e.Decide("Bash", []byte(`{"command":"git log"}`)); !d.Allow || d.NeedsConfirm {
		t.Errorf("an offline engine must still allow local inspection: %+v", d)
	}
	for _, command := range []string{"go test ./...", "go build ./cmd/x", "go list -m example.com/x@latest"} {
		raw, _ := json.Marshal(map[string]string{"command": command})
		if d := e.Decide("Bash", raw); d.Allow {
			t.Errorf("an offline engine allowed %q: %+v", command, d)
		}
	}
}

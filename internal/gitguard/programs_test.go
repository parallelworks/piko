package gitguard

import (
	"fmt"
	"testing"
)

// Reading a nested repository's config asks only about a setting git runs a program from, not the ordinary ones a write is still asked about.
func TestConfigRunsProgram(t *testing.T) {
	for key, want := range map[[2]string]bool{
		{"merge.ff", "false"}:                            false,
		{"pager.branch", "false"}:                        false,
		{"diff.algorithm", "histogram"}:                  false,
		{"gpg.format", "ssh"}:                            false,
		{"alias.co", "checkout"}:                         false,
		{"submodule.x.update", "rebase"}:                 false,
		{"core.fsmonitor", "true"}:                       false,
		{"protocol.ext.allow", "never"}:                  false,
		{"protocol.https.allow", "always"}:               false,
		{"ssh.variant", "ssh"}:                           false,
		{"diff.tool", "vimdiff"}:                         false,
		{"core.fsmonitor", "touch x"}:                    true,
		{"pager.log", "touch x; less"}:                   true,
		{"alias.st", "!sh -c id"}:                        true,
		{"submodule.x.update", "!sh"}:                    true,
		{"diff.external", "./x"}:                         true,
		{"diff.pdf.textconv", "./x"}:                     true,
		{"merge.ours.driver", "./x"}:                     true,
		{"filter.lfs.smudge", "git-lfs smudge %f"}:       true,
		{"filter.x.process", "./x"}:                      true,
		{"credential.helper", "store"}:                   true,
		{"credential.https://e.com.helper", "./x"}:       true,
		{"gpg.program", "./x"}:                           true,
		{"gpg.ssh.program", "./x"}:                       true,
		{"gpg.ssh.defaultKeyCommand", "./x"}:             true,
		{"include.path", "true"}:                         true,
		{"includeif.gitdir:~/x.path", "y"}:               true,
		{"hook.probe.command", "./x"}:                    true,
		{"remote.origin.uploadpack", "./x"}:              true,
		{"protocol.ext.allow", "always"}:                 true,
		{"core.sshCommand", "./x"}:                       true,
		{"difftool.x.cmd", "./x"}:                        true,
		{"man.x.path", "./x"}:                            true,
		{"trailer.sign.command", "./x"}:                  true,
		{"sendemail.smtpserver", "/usr/local/bin/msmtp"}: true,
	} {
		if got := ConfigRunsProgram(key[0], key[1]); got != want {
			t.Errorf("configRunsProgram(%q, %q) = %v, want %v", key[0], key[1], got, want)
		}
	}
	// A write is still checked against the broader list.
	if !namesGitProgram("merge.ff", "false") {
		t.Error("git config merge.ff false is no longer asked about")
	}
}

func TestNamesGitProgram(t *testing.T) {
	for key, want := range map[[2]string]bool{
		{"core.fsmonitor", "touch x"}:              true,
		{"core.fsmonitor", "true"}:                 false,
		{"core.fsmonitor", ""}:                     false,
		{"CORE.FsMonitor", ".git/hooks/query"}:     true,
		{"core.hooksPath", ".husky"}:               true,
		{"diff.tool.textconv", "x"}:                true,
		{"filter.lfs.smudge", "git-lfs smudge %f"}: true,
		{"gpg.ssh.program", "x"}:                   true,
		{"alias.st", "!sh"}:                        true,
		{"include.path", "../x"}:                   true,
		{"includeIf.gitdir:~/.path", "x"}:          true,
		{"hook.probe.command", "x"}:                true,
		{"remote.origin.uploadpack", "x"}:          true,
		{"remote.origin.url", "x"}:                 false,
		{"submodule.x.update", "!sh"}:              true,
		{"user.name", "x"}:                         false,
		{"core.bare", "false"}:                     false,
	} {
		if got := namesGitProgram(key[0], key[1]); got != want {
			t.Errorf("namesGitProgram(%q, %q) = %v, want %v", key[0], key[1], got, want)
		}
	}
}

func TestParseGitConfig(t *testing.T) {
	got := parseGitConfig(`# a comment
[core]
	repositoryformatversion = 0
	bare
[core] fsmonitor = "touch x; false" ; trailing comment
[remote "Origin"]
	url = https://example.com/r.git
[branch.main]
	remote = origin
	; a comment
[alias]
	st = !echo \
	  continued
`)
	want := []ConfigEntry{
		{"core.repositoryformatversion", "0"},
		{"core.bare", ""},
		{"core.fsmonitor", "touch x; false"},
		{"remote.origin.url", "https://example.com/r.git"},
		{"branch.main.remote", "origin"},
		{"alias.st", "!echo 	  continued"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("parseGitConfig = %v, want %v", got, want)
	}
	// git skips a byte order mark ahead of the first section.
	if got := parseGitConfig("\xef\xbb\xbf[core]\n\tfsmonitor = x\n"); fmt.Sprint(got) != fmt.Sprint([]ConfigEntry{{"core.fsmonitor", "x"}}) {
		t.Errorf("parseGitConfig after a byte order mark = %v", got)
	}
}

func TestGitConfigWritesThatNameAProgramConfirm(t *testing.T) {
	ws := t.TempDir()
	for command, want := range map[string]string{
		"git config core.fsmonitor 'touch x; false'":               "core.fsmonitor",
		"git -C sub config --add alias.st '!sh -c id'":             "alias.st",
		"git config --global gpg.program ./x":                      "gpg.program",
		"git config set core.pager ./x":                            "core.pager",
		"git config --file .git/../x include.path y":               "include.path",
		"g''it config hook.probe.command ./x":                      "hook.probe.command",
		"git clone -c core.fsmonitor=./x https://example.com/r v":  "core.fsmonitor",
		"git clone --config=core.sshCommand=./x https://e.com/r v": "core.sshcommand",
		"git clone -ccore.hooksPath=h https://e.com/r v":           "core.hookspath",
		"git init --template=/tmp/t v":                             "--template /tmp/t",
		"git clone --template t https://e.com/r v":                 "--template t",
		"git config -t path core.fsmonitor /tmp/x.sh":              "core.fsmonitor",
		`git config core.fsmonitor "$(printf 'touch x')"`:          "core.fsmonitor",
		`git config core.fsmonitor "${V:-true}"`:                   "core.fsmonitor",
		"git clone -qc core.fsmonitor=./x https://e.com/r v":       "core.fsmonitor",
		"git clone --conf=core.fsmonitor=./x https://e.com/r v":    "core.fsmonitor",
		"git init --templ=/tmp/t v":                                "--template /tmp/t",
		"git -c init.templateDir=/tmp/t init v":                    "init.templatedir /tmp/t",
		"GIT_TEMPLATE_DIR=/tmp/t git init v":                       "init.templatedir /tmp/t",
		"git clone -o upstream https://e.com/r v":                  "",
		"git config core.fsmonitor true":                           "",
		"git config --get core.fsmonitor":                          "",
		"git config --unset core.fsmonitor":                        "",
		"git config get core.pager":                                "",
		"git config user.name me":                                  "",
		"git clone https://example.com/r v":                        "",
		"git clone -c user.name=me https://example.com/r v":        "",
		"git init --template= v":                                   "",
		"echo git config core.fsmonitor x":                         "",
	} {
		got := SetsGitProgram(command, ws)
		if want == "" && got != "" || want != "" && got != ProgramConfigReason+": "+want {
			t.Errorf("setsGitProgram(%q) = %q, want %q", command, got, want)
		}
	}
}

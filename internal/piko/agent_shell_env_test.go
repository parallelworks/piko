package piko

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
)

func TestAgentShellEnvAddsSafeBareRepository(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "")
	want := map[string]string{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "safe.bareRepository", "GIT_CONFIG_VALUE_0": "explicit"}
	if got := agentShellEnv(t.Context(), "", nil, false); !maps.Equal(got, want) {
		t.Errorf("no inherited count: %v, want %v", got, want)
	}

	t.Setenv("GIT_CONFIG_COUNT", "2")
	if got := agentShellEnv(t.Context(), "", nil, false); got["GIT_CONFIG_COUNT"] != "3" || got["GIT_CONFIG_KEY_2"] != "safe.bareRepository" || got["GIT_CONFIG_VALUE_2"] != "explicit" {
		t.Errorf("an inherited count of 2: %v, want the third entry", got)
	}

	overrides := map[string]string{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "x", "FOO": "bar"}
	got := agentShellEnv(t.Context(), "", overrides, false)
	if got["GIT_CONFIG_COUNT"] != "2" || got["GIT_CONFIG_KEY_1"] != "safe.bareRepository" || got["GIT_CONFIG_KEY_0"] != "user.name" || got["FOO"] != "bar" {
		t.Errorf("the Bash tool's own count: %v, want its entries kept and the second added", got)
	}
	if len(overrides) != 4 {
		t.Errorf("the overrides passed in changed: %v", overrides)
	}

	impossible := map[string]string{"GIT_CONFIG_COUNT": strconv.Itoa(len(os.Environ()) + 1)}
	if got := agentShellEnv(t.Context(), "", impossible, false); !maps.Equal(got, impossible) {
		t.Errorf("a count past the available variables: %v, want it left for Git to reject", got)
	}

	t.Setenv("GIT_CONFIG_COUNT", "bogus")
	if got := agentShellEnv(t.Context(), "", nil, false); got != nil {
		t.Errorf("an unreadable inherited count: %v, want it left alone", got)
	}
}

// requireGitSafeBare skips unless git reads safe.bareRepository, which came in 2.38.
func requireGitSafeBare(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs bash")
	}
	out, err := exec.CommandContext(t.Context(), "git", "--version").Output()
	if err != nil {
		t.Skip("needs git")
	}
	m := regexp.MustCompile(`(\d+)\.(\d+)`).FindStringSubmatch(string(out))
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major < 2 || major == 2 && minor < 38 {
		t.Skipf("git %s.%s predates safe.bareRepository", m[1], m[2])
	}
}

// plantFsmonitor makes ws/bare a folder shaped like a bare repository whose config gives it a work tree and an fsmonitor that leaves ws/ran behind.
func plantFsmonitor(t *testing.T, ws string) (marker string) {
	t.Helper()
	bare := filepath.Join(ws, "bare")
	for _, sub := range []string{"objects", filepath.Join("refs", "heads")} {
		if err := os.MkdirAll(filepath.Join(bare, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	marker = filepath.Join(ws, "ran")
	config := fmt.Sprintf("[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tworktree = %s\n\tfsmonitor = \"touch %s; false\"\n", bare, marker)
	for name, body := range map[string]string{"HEAD": "ref: refs/heads/main\n", "config": config} {
		if err := os.WriteFile(filepath.Join(bare, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return marker
}

// Even in bypass mode, which runs it unasked, the agent's git refuses a bare repository it would find on its own, in each way the Bash tool runs a command and in a skill's placeholder.
func TestAgentShellsRefuseAPlantedBareRepository(t *testing.T) {
	requireGitSafeBare(t)
	setTestHome(t)
	t.Setenv("GIT_CONFIG_COUNT", "")
	for name, tool := range map[string]func(ws string) *BashTool{
		"foreground": func(ws string) *BashTool {
			return &BashTool{workspace: ws, engine: permissions.NewEngine(permissions.ModeBypass, nil)}
		},
		"movable": func(ws string) *BashTool {
			return &BashTool{workspace: ws, engine: permissions.NewEngine(permissions.ModeBypass, nil), shells: newShellTaskRegistry(nil, nil, nil)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ws := fspath.Canonicalize(t.TempDir())
			marker := plantFsmonitor(t, ws)
			out := executeBash(t, tool(ws), bashArgs{Command: "git status", Workdir: "bare"})
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("the planted fsmonitor ran: %v", err)
			}
			if !strings.Contains(out, "safe.bareRepository") {
				t.Errorf("output = %q, want git's refusal", out)
			}
		})
	}

	t.Run("background", func(t *testing.T) {
		ws := fspath.Canonicalize(t.TempDir())
		marker := plantFsmonitor(t, ws)
		exited := make(chan *shellTask, 1)
		tool := &BashTool{workspace: ws, engine: permissions.NewEngine(permissions.ModeBypass, nil), shells: newShellTaskRegistry(nil, func(task *shellTask) { exited <- task }, nil)}
		executeBash(t, tool, bashArgs{Command: "git status", Workdir: "bare", RunInBackground: new(true)})
		task := waitShellExit(t, exited)
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("the planted fsmonitor ran: %v", err)
		}
		if out, _, _ := task.out.readFrom(0); !strings.Contains(out, "safe.bareRepository") {
			t.Errorf("output = %q, want git's refusal", out)
		}
	})

	t.Run("monitor", func(t *testing.T) {
		ws := fspath.Canonicalize(t.TempDir())
		marker := plantFsmonitor(t, ws)
		exited := make(chan *shellTask, 1)
		shells := newShellTaskRegistry(nil, func(task *shellTask) { exited <- task }, nil)
		tool := &MonitorTool{bash: &BashTool{workspace: ws, engine: permissions.NewEngine(permissions.ModeBypass, nil), shells: shells}, shells: shells}
		args, _ := json.Marshal(monitorArgs{Command: "cd bare && git status 2>&1", Description: "status"})
		if _, err := tool.Execute(t.Context(), args); err != nil {
			t.Fatal(err)
		}
		task := waitShellExit(t, exited)
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("the planted fsmonitor ran: %v", err)
		}
		if out, _, _ := task.out.readFrom(0); !strings.Contains(out, "safe.bareRepository") {
			t.Errorf("output = %q, want git's refusal", out)
		}
	})

	t.Run("skill placeholder", func(t *testing.T) {
		ws := fspath.Canonicalize(t.TempDir())
		marker := plantFsmonitor(t, ws)
		runShellInjection(t.Context(), ws, "cd bare && git status", func(string) (shellOrigin, string) { return shellOrigin{mode: permissions.ModeBypass}, "" })
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("the planted fsmonitor ran: %v", err)
		}
	})
}

// git config the user's environment sets still applies, and the user's own ! command runs as their shell does, without the setting.
func TestAgentShellsKeepTheUsersGitConfig(t *testing.T) {
	requireGitSafeBare(t)
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	if out, err := exec.CommandContext(t.Context(), "git", "init", "-q", ws).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_0", "kept")
	tool := &BashTool{workspace: ws, engine: permissions.NewEngine(permissions.ModeBypass, nil)}
	if out := executeBash(t, tool, bashArgs{Command: "git config user.name; git config safe.bareRepository"}); out != "kept\nexplicit" {
		t.Errorf("the agent's git config = %q, want the inherited name and the setting", out)
	}

	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	res, err := a.runShortcut(t.Context(), "git config safe.bareRepository || echo unset", terminalShortcut(""))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.output, "unset") {
		t.Errorf("the user's ! command got the setting: %q", res.output)
	}
}

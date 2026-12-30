package piko

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/exitstatus"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/ossandbox"
	"github.com/parallelworks/piko/owngit"
)

func TestShellSandboxPolicy(t *testing.T) {
	home := fspath.Canonicalize(setTestHome(t))
	ws := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, ws)
	extra := fspath.Canonicalize(t.TempDir())
	p, err := shellSandboxPolicy(t.Context(), ws, []string{extra}, true)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := appdirs.StatePath()
	cache, _ := appdirs.CachePath(sandboxCacheDir)
	contains := func(name string, list []string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !slices.Contains(list, w) {
				t.Errorf("%s %q lacks %s", name, list, w)
			}
		}
	}
	contains("Writable", p.Writable, ws, fspath.CanonicalizeAncestor(os.TempDir()), fspath.CanonicalizeAncestor("/tmp"), extra, fspath.CanonicalizeAncestor(cache))
	contains("Git", p.Git, filepath.Join(ws, ".git"))
	contains("NoGit", p.NoGit, ws, extra)
	if slices.Contains(p.NoGit, fspath.CanonicalizeAncestor(os.TempDir())) {
		t.Errorf("NoGit %q holds the temp folder, where tests make repositories", p.NoGit)
	}
	contains("Protected", p.Protected, filepath.Join(ws, ".mcp.json"), filepath.Join(ws, ".agents"), filepath.Join(ws, ".aws"))
	contains("Unprotected", p.Unprotected, filepath.Join(ws, ".agents", "worktrees"))
	contains("Locked", p.Locked, filepath.Join(home, ".config", "pw"), filepath.Join(home, ".config", "agents"), filepath.Join(home, ".agents"))
	contains("Dirs", p.Dirs, filepath.Join(home, ".config", "pw"), filepath.Join(home, ".config", "agents"), filepath.Join(home, ".agents"))
	for _, path := range p.Writable {
		if fspath.UnderRoot(path, filepath.Join(ws, ".git")) {
			t.Errorf("Writable holds %s, in the repository's git state", path)
		}
	}
	if p.StateDir != fspath.CanonicalizeAncestor(state) {
		t.Errorf("StateDir = %q, want %q", p.StateDir, fspath.CanonicalizeAncestor(state))
	}
	for _, root := range p.Locked {
		if fspath.UnderRoot(root, p.StateDir) {
			t.Errorf("Locked holds %s, in the state directory the policy handles whole", root)
		}
	}
	contains("StateReadable", p.StateReadable, filepath.Join(p.StateDir, gitguard.SwitchOffDir))
	if len(p.Unlocked) != 0 {
		t.Errorf("Unlocked = %q for a workspace outside the state directory", p.Unlocked)
	}
	if got := p.Env["GOCACHE"]; got != filepath.Join(cache, "go-build") {
		t.Errorf("GOCACHE = %q", got)
	}
	if p.Network || !p.Localhost {
		t.Errorf("network %v, localhost %v; want loopback only", p.Network, p.Localhost)
	}

	t.Run("a relative writable folder", func(t *testing.T) {
		t.Chdir(filepath.Dir(extra))
		p, err := shellSandboxPolicy(t.Context(), ws, []string{filepath.Base(extra)}, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("Writable", p.Writable, extra)
	})
	t.Run("a workspace in a user config folder keeps it writable", func(t *testing.T) {
		inside := filepath.Join(home, ".agents", "proj")
		if err := os.MkdirAll(inside, 0o755); err != nil {
			t.Fatal(err)
		}
		p, err := shellSandboxPolicy(t.Context(), inside, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(p.Locked, filepath.Join(home, ".agents")) {
			t.Errorf("Locked %q holds the workspace's own folder", p.Locked)
		}
	})
	t.Run("piko's own worktree", func(t *testing.T) {
		worktrees, err := statedirs.SessionWorktrees()
		if err != nil {
			t.Fatal(err)
		}
		inside := filepath.Join(worktrees, "abcd", "repo")
		if err := os.MkdirAll(inside, 0o755); err != nil {
			t.Fatal(err)
		}
		p, err := shellSandboxPolicy(t.Context(), inside, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("Unlocked", p.Unlocked, fspath.Canonicalize(inside))

		testhome.WriteFile(t, filepath.Join(inside, ".git"), "gitdir: /nowhere")
		sub := filepath.Join(inside, "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		p, err = shellSandboxPolicy(t.Context(), sub, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("Unlocked, a workspace in a folder of the worktree", p.Unlocked, fspath.Canonicalize(sub))
		contains("StateReadable, the worktree a workspace is in a folder of", p.StateReadable, fspath.Canonicalize(inside))
	})
	t.Run("an isolated subagent's worktree", func(t *testing.T) {
		main := fspath.Canonicalize(t.TempDir())
		testhome.InitGit(t, main)
		wt, err := addSubagentWorktree(t.Context(), main, "")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = forceRemoveSubagentWorktree(context.WithoutCancel(t.Context()), main, wt.dir) })
		subagents, err := appdirs.StatePath(statedirs.SubagentWorktreesName)
		if err != nil {
			t.Fatal(err)
		}
		if !fspath.UnderRoot(fspath.Canonicalize(wt.dir), fspath.CanonicalizeAncestor(subagents)) {
			t.Fatalf("the worktree is at %s, outside %s, where a sandboxed command could rewrite its .git", wt.dir, subagents)
		}
		if !isSubagentWorktreePath(wt.dir) {
			t.Errorf("%s isn't recognized as a subagent's worktree", wt.dir)
		}
		p, err := shellSandboxPolicy(t.Context(), wt.dir, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("Unlocked", p.Unlocked, fspath.Canonicalize(wt.dir))
		p, err = shellSandboxPolicy(t.Context(), main, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Unlocked) != 0 {
			t.Errorf("Unlocked = %q, opening a subagent's worktree to its parent's sandbox", p.Unlocked)
		}
	})
	t.Run("a workspace elsewhere in pw's state", func(t *testing.T) {
		inside, err := statedirs.Sessions()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(inside, 0o755); err != nil {
			t.Fatal(err)
		}
		p, err := shellSandboxPolicy(t.Context(), inside, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Unlocked) != 0 {
			t.Errorf("Unlocked = %q, opening pw's state to a workspace that isn't one of its worktrees", p.Unlocked)
		}
	})
	t.Run("a worktrees folder that is a link", func(t *testing.T) {
		ws := fspath.Canonicalize(t.TempDir())
		for _, dir := range []string{filepath.Join(ws, ".agents"), filepath.Join(home, ".config", "pw")} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(filepath.Join(home, ".config", "pw"), filepath.Join(ws, ".agents", "worktrees")); err != nil {
			t.Fatal(err)
		}
		p, err := shellSandboxPolicy(t.Context(), ws, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Unprotected) != 0 {
			t.Errorf("Unprotected = %q, carving out what the link leads to", p.Unprotected)
		}
	})
	t.Run("links on the way to what's protected", func(t *testing.T) {
		ws := fspath.Canonicalize(t.TempDir())
		testhome.InitGit(t, ws)
		real := filepath.Join(fspath.Canonicalize(t.TempDir()), "real")
		if err := os.Rename(filepath.Join(ws, ".git"), real); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, filepath.Join(ws, ".git")); err != nil {
			t.Fatal(err)
		}
		spelled := filepath.Join(fspath.Canonicalize(t.TempDir()), "link")
		if err := os.Symlink(ws, spelled); err != nil {
			t.Fatal(err)
		}
		p, err := shellSandboxPolicy(t.Context(), spelled, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("Links", p.Links, filepath.Join(ws, ".git"), spelled)
		contains("Git", p.Git, real)
	})
	t.Run("a linked worktree", func(t *testing.T) {
		main := fspath.Canonicalize(t.TempDir())
		testhome.InitGit(t, main)
		linked := filepath.Join(fspath.Canonicalize(t.TempDir()), "wt")
		testhome.Git(t, main, "worktree", "add", "-q", linked)
		p, err := shellSandboxPolicy(t.Context(), linked, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("Git", p.Git, filepath.Join(linked, ".git"), filepath.Join(main, ".git", "worktrees", "wt"), filepath.Join(main, ".git"))
		p, err = shellSandboxPolicy(t.Context(), main, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("the main checkout's Git", p.Git, filepath.Join(main, ".git"), filepath.Join(linked, ".git"))

		// git worktree add --relative-paths records the worktree's .git relative to the record's folder.
		record := filepath.Join(main, ".git", "worktrees", "wt", "gitdir")
		rel, err := filepath.Rel(filepath.Dir(record), filepath.Join(linked, ".git"))
		if err != nil {
			t.Fatal(err)
		}
		testhome.WriteFile(t, record, rel+"\n")
		p, err = shellSandboxPolicy(t.Context(), main, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("Git, the worktree recorded relative to its record", p.Git, filepath.Join(linked, ".git"))
	})
	t.Run("submodules", func(t *testing.T) {
		inner, sub, super := fspath.Canonicalize(t.TempDir()), fspath.Canonicalize(t.TempDir()), fspath.Canonicalize(t.TempDir())
		for _, dir := range []string{inner, sub, super} {
			testhome.InitGit(t, dir)
		}
		file := []string{"-c", "protocol.file.allow=always", "-c", "user.name=t", "-c", "user.email=t@t"}
		testhome.Git(t, sub, append(file, "submodule", "add", "-q", inner, "inner")...)
		testhome.Git(t, sub, append(file, "commit", "-qm", "inner")...)
		testhome.Git(t, super, append(file, "submodule", "add", "-q", sub, "lib/sub")...)
		testhome.Git(t, super, append(file, "submodule", "update", "-q", "--init", "--recursive")...)
		p, err := shellSandboxPolicy(t.Context(), super, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("Git", p.Git, filepath.Join(super, ".git"), filepath.Join(super, "lib", "sub", ".git"), filepath.Join(super, "lib", "sub", "inner", ".git"))

		testhome.Git(t, super, append(file, "commit", "-qm", "sub")...)
		clone := filepath.Join(fspath.Canonicalize(t.TempDir()), "clone")
		testhome.Git(t, filepath.Dir(clone), append(file, "clone", "-q", super, clone)...)
		p, err = shellSandboxPolicy(t.Context(), clone, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("a clone's Git, its submodule not checked out", p.Git, filepath.Join(clone, "lib", "sub"))

		if err := os.Remove(filepath.Join(clone, "lib", "sub")); err != nil {
			t.Fatal(err)
		}
		p, err = shellSandboxPolicy(t.Context(), clone, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("Git, a submodule's missing folder", p.Git, filepath.Join(clone, "lib", "sub"))
		contains("Dirs, a submodule's missing folder", p.Dirs, filepath.Join(clone, "lib", "sub"))
	})
	t.Run("a credentials folder PW_CREDENTIALS_DIR moved", func(t *testing.T) {
		creds := filepath.Join(fspath.Canonicalize(t.TempDir()), "creds")
		t.Setenv("PW_CREDENTIALS_DIR", creds)
		p, err := shellSandboxPolicy(t.Context(), ws, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("Locked", p.Locked, creds)
		contains("Dirs", p.Dirs, creds)
		t.Setenv("PW_CREDENTIALS_DIR", ws)
		if p, err = shellSandboxPolicy(t.Context(), ws, nil, true); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(p.Locked, ws) {
			t.Errorf("Locked %q holds the workspace, as the credentials folder", p.Locked)
		}
	})
	t.Run("a .aws that is a link", func(t *testing.T) {
		ws := fspath.Canonicalize(t.TempDir())
		creds := filepath.Join(ws, "creds")
		if err := os.MkdirAll(creds, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(creds, filepath.Join(ws, ".aws")); err != nil {
			t.Fatal(err)
		}
		p, err := shellSandboxPolicy(t.Context(), ws, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		contains("Protected, where .aws leads", p.Protected, creds)
		contains("Links", p.Links, filepath.Join(ws, ".aws"))
	})
}

func requireProtectedPaths(t *testing.T) ossandbox.Method {
	t.Helper()
	method, err := ossandbox.Available(t.Context())
	if errors.Is(err, ossandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if method != ossandbox.MethodSeatbelt && method != ossandbox.MethodBwrap {
		t.Skipf("%s doesn't protect paths within writable roots", method)
	}
	return method
}

// The policy pw's real paths make keeps a sandboxed command off the settings and the repository's git state, while git still reads it.
func TestShellSandboxPolicyConfines(t *testing.T) {
	home := fspath.Canonicalize(setTestHome(t))
	method := requireProtectedPaths(t)
	ws := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, ws)
	codeFile := filepath.Join(home, ".config", "pw", "code.json")
	testhome.WriteFile(t, codeFile, "{}")
	testhome.WriteFile(t, filepath.Join(ws, ".git", "hooks", "pre-commit"), "orig")
	testhome.WriteFile(t, filepath.Join(ws, ".mcp.json"), "{}")
	clone := filepath.Join(ws, "vendor", "clone")
	if err := os.MkdirAll(clone, 0o755); err != nil {
		t.Fatal(err)
	}
	testhome.InitGit(t, clone)
	// In the temp folder, which sandboxed commands write.
	credFile := filepath.Join(fspath.Canonicalize(t.TempDir()), "creds", ".credentials")
	testhome.WriteFile(t, credFile, "{}")
	t.Setenv("PW_CREDENTIALS_DIR", filepath.Dir(credFile))
	head := testhome.Git(t, ws, "rev-parse", "HEAD")
	p, err := shellSandboxPolicy(t.Context(), ws, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	run := func(command string) bool {
		t.Helper()
		ok, _ := runSandboxed(t, p, ws, command)
		return ok
	}
	cases := map[string]bool{
		"echo x > notes.txt": true,
		"git status --short && git log -1 >/dev/null && git diff --stat":            true,
		"git -c user.name=t -c user.email=t@t commit -q --allow-empty -m sandboxed": false,
		"git add notes.txt":              false,
		"echo x > .git/hooks/pre-commit": false,
		"echo /tmp > .git/commondir":     false,
		"echo x > " + codeFile:           false,
		"echo x > .mcp.json":             false,
		"echo x > " + credFile:           false,
	}
	if method == ossandbox.MethodSeatbelt {
		// bubblewrap can only mount over a path that exists, so on Linux the trust prompt asks before a new .agents is loaded, and pw looks for repositories that exist.
		cases["mkdir -p .agents/skills && echo x > .agents/skills/SKILL.md"] = false
		cases["git init -q newrepo"] = false
	}
	cases["echo x > vendor/clone/.git/hooks/pre-commit"] = false
	cases["echo x > vendor/clone/notes.txt"] = true
	for command, want := range cases {
		if got := run(command); got != want {
			t.Errorf("%s: ran=%v, want %v", command, got, want)
		}
	}
	if got := testhome.Git(t, ws, "rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD moved to %s", got)
	}
	if _, err := os.Stat(filepath.Join(ws, ".git", "commondir")); err == nil {
		t.Error("a commondir was written")
	}
	for path, want := range map[string]string{codeFile: "{}", filepath.Join(ws, ".git", "hooks", "pre-commit"): "orig", filepath.Join(ws, ".mcp.json"): "{}", credFile: "{}"} {
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Errorf("%s = %q", path, got)
		}
	}
}

// Git records a linked worktree's .git in the main repository, which is found whatever characters its path has.
func TestShellSandboxPolicyProtectsWorktreesWhateverTheRepositorysPath(t *testing.T) {
	for _, name := range []string{"plain", "a[1]", `a\b`} {
		t.Run(name, func(t *testing.T) {
			setTestHome(t)
			main := filepath.Join(fspath.Canonicalize(t.TempDir()), name, "repo")
			if err := os.MkdirAll(main, 0o755); err != nil {
				t.Fatal(err)
			}
			testhome.InitGit(t, main)
			// In the temp folder, which sandboxed commands write, and where EnterWorktree makes one.
			away, managed := filepath.Join(fspath.Canonicalize(t.TempDir()), "away"), filepath.Join(main, ".agents", "worktrees", "managed")
			for _, worktree := range []string{away, managed} {
				testhome.Git(t, main, "worktree", "add", "-q", worktree)
			}
			p, err := shellSandboxPolicy(t.Context(), main, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			for _, worktree := range []string{away, managed} {
				if dotGit := filepath.Join(worktree, ".git"); !slices.Contains(p.Git, dotGit) {
					t.Errorf("Git %q lacks %s", p.Git, dotGit)
				}
			}
			requireProtectedPaths(t)
			for _, worktree := range []string{away, managed} {
				dotGit := filepath.Join(worktree, ".git")
				before, err := os.ReadFile(dotGit)
				if err != nil {
					t.Fatal(err)
				}
				if ok, out := runSandboxed(t, p, main, "echo 'gitdir: /tmp/planted' > '"+dotGit+"'"); ok {
					t.Errorf("replaced %s: %s", dotGit, out)
				}
				if after, _ := os.ReadFile(dotGit); !bytes.Equal(before, after) {
					t.Errorf("%s = %q", dotGit, after)
				}
				if ok, out := runSandboxed(t, p, main, "echo x > '"+filepath.Join(worktree, "notes.txt")+"'"); !ok {
					t.Errorf("the rest of %s wasn't writable: %s", worktree, out)
				}
			}
		})
	}
}

// git keeps white space at the end of a git directory's name, which other programs drop: both folders are protected, and the worktrees recorded in each.
func TestShellSandboxPolicyProtectsAGitDirWhoseNameEndsInWhiteSpace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs folder names that end in white space")
	}
	for _, end := range []string{" ", "\t"} {
		t.Run(fmt.Sprintf("%q", end), func(t *testing.T) {
			setTestHome(t)
			ws, temp := fspath.Canonicalize(t.TempDir()), fspath.Canonicalize(t.TempDir())
			away, trimmedsAway := filepath.Join(temp, "away"), filepath.Join(temp, "trimmeds")
			gitDir, trimmed := filepath.Join(ws, "store"+end), filepath.Join(ws, "store")
			testhome.Git(t, ws, "init", "-q", "--separate-git-dir", gitDir, ws)
			testhome.Git(t, ws, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "c", "--allow-empty")
			testhome.Git(t, ws, "worktree", "add", "-q", away)
			testhome.Git(t, ws, "clone", "-q", "--bare", ws, trimmed)
			testhome.Git(t, ws, "--git-dir", trimmed, "worktree", "add", "-q", "--detach", trimmedsAway)
			testhome.WriteFile(t, filepath.Join(gitDir, "hooks", "pre-commit"), "orig")
			p, err := shellSandboxPolicy(t.Context(), ws, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{gitDir, trimmed, filepath.Join(away, ".git"), filepath.Join(trimmedsAway, ".git")} {
				if !slices.Contains(p.Git, path) {
					t.Errorf("Git %q lacks %q", p.Git, path)
				}
			}
			requireProtectedPaths(t)
			for _, path := range []string{filepath.Join(gitDir, "hooks", "pre-commit"), filepath.Join(gitDir, "config"), filepath.Join(trimmed, "config"), filepath.Join(away, ".git"), filepath.Join(trimmedsAway, ".git")} {
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if ok, out := runSandboxed(t, p, ws, "echo x > '"+path+"'"); ok {
					t.Errorf("replaced %q: %s", path, out)
				}
				if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
					t.Errorf("%q = %q", path, after)
				}
			}
			if ok, out := runSandboxed(t, p, ws, "echo x > notes.txt && git status --short"); !ok {
				t.Errorf("the rest of the workspace wasn't writable, or git didn't read it: %s", out)
			}
		})
	}
}

// A .git a sandboxed command wrote in the temp folder or the cache, which aren't repositories pw protects, mustn't decide what the next sandbox keeps read-only.
func TestShellSandboxPolicyIgnoresGitInTempAndCache(t *testing.T) {
	setTestHome(t)
	tmp := fspath.Canonicalize(t.TempDir())
	t.Setenv("TMPDIR", tmp)
	cache, err := appdirs.CachePath(sandboxCacheDir)
	if err != nil {
		t.Fatal(err)
	}
	ws := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, ws)
	for _, dir := range []string{tmp, cache} {
		testhome.WriteFile(t, filepath.Join(dir, ".git"), "gitdir: /\n")
	}
	p, err := shellSandboxPolicy(t.Context(), ws, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range p.Git {
		if path == "/" || fspath.UnderRoot(path, tmp) || fspath.UnderRoot(path, fspath.CanonicalizeAncestor(cache)) {
			t.Errorf("Git %q holds %s, named by a .git a sandboxed command could write", p.Git, path)
		}
	}
	if !slices.Contains(p.Git, filepath.Join(ws, ".git")) {
		t.Errorf("Git %q lacks the workspace's own", p.Git)
	}
}

// pw runs git outside the sandbox as it reads a repository, so a git a sandboxed command could put on PATH ahead of the real one is refused.
func TestShellSandboxPolicyRefusesGitOnWritablePath(t *testing.T) {
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, ws)
	bin := filepath.Join(ws, ".venv", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A virtualenv activated in the workspace: pw runs a git of its own from elsewhere.
	t.Setenv("PATH", bin+string(os.PathListSeparator)+path)
	if _, err := shellSandboxPolicy(t.Context(), ws, nil, true); err != nil && owngit.Path() != "git" {
		t.Errorf("a virtualenv in the workspace ahead of git was refused: %v", err)
	}
	if git := owngit.Path(); fspath.UnderRoot(git, ws) {
		t.Errorf("pw's own git is %s, in the workspace", git)
	}
	// Where no git is found outside such folders, exec would look one up in them, so the sandbox can't be built.
	t.Setenv("PATH", bin)
	if _, err := shellSandboxPolicy(t.Context(), ws, nil, true); err == nil || !strings.Contains(err.Error(), bin) {
		t.Errorf("err = %v, want a refusal naming %s", err, bin)
	}
}

// runSandboxed runs command in ws under p as piko's shell would, and reports whether it succeeded, with its output.
func runSandboxed(t *testing.T, p ossandbox.Policy, ws, command string) (bool, string) {
	t.Helper()
	sandboxed, err := ossandbox.Wrap(t.Context(), p, "bash", command, ws)
	if err != nil {
		t.Fatal(err)
	}
	defer sandboxed.Close()
	cmd := exec.CommandContext(t.Context(), sandboxed.Argv[0], sandboxed.Argv[1:]...)
	cmd.Dir = ws
	cmd.ExtraFiles = sandboxed.Files
	cmd.Env = env.ChildWith(gitguard.ShellOverrides(t.Context(), ws, p.Environ(sandboxed.Method), false))
	if err := sandboxed.Prepare(cmd); err != nil {
		t.Fatal(err)
	}
	out, err := cmd.CombinedOutput()
	return err == nil, string(out)
}

// git still reads a piko worktree from a workspace in one of its folders, as a session started in a repository's subfolder runs.
func TestShellSandboxPolicyWorktreeFolder(t *testing.T) {
	setTestHome(t)
	method, err := ossandbox.Available(t.Context())
	if errors.Is(err, ossandbox.ErrUnavailable) {
		t.Skipf("no OS sandbox here: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	main := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, main)
	testhome.WriteFile(t, filepath.Join(main, "sub", "f"), "x")
	testhome.Git(t, main, "add", "sub/f")
	testhome.Git(t, main, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "f")
	worktrees, err := statedirs.SessionWorktrees()
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(worktrees, "abcd", "main")
	if err := os.MkdirAll(filepath.Dir(wt), 0o700); err != nil {
		t.Fatal(err)
	}
	testhome.Git(t, main, "worktree", "add", "-q", "--detach", wt)
	ws := fspath.Canonicalize(filepath.Join(wt, "sub"))
	p, err := shellSandboxPolicy(t.Context(), ws, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if ok, out := runSandboxed(t, p, ws, "git status --short && git log -1 --oneline >/dev/null && echo x > g"); !ok {
		t.Fatalf("git in a folder of the worktree: %s", out)
	}
	// Landlock doesn't lock pw's state, which a test home in a writable temp folder holds.
	if method == ossandbox.MethodSeatbelt || method == ossandbox.MethodBwrap {
		if ok, _ := runSandboxed(t, p, ws, "echo x > ../top"); ok {
			t.Error("wrote the worktree outside the workspace")
		}
	}
}

// A folder PATH searches stays read-only in the sandbox, existing or not, so no program a sandboxed command left there runs outside it when pw, a hook or an approved command looks one up.
func TestShellSandboxPolicyKeepsPathFoldersReadOnly(t *testing.T) {
	setTestHome(t)
	requireProtectedPaths(t)
	ws := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, ws)
	venv := filepath.Join(ws, ".venv", "bin")
	testhome.WriteFile(t, filepath.Join(venv, "python"), "#!/bin/sh\n")
	modules := filepath.Join(ws, "node_modules", ".bin")
	path := os.Getenv("PATH")
	t.Setenv("PATH", strings.Join([]string{venv, modules, path}, string(os.PathListSeparator)))
	p, err := shellSandboxPolicy(t.Context(), ws, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]bool{
		"echo x > notes.txt && mkdir -p .venv/lib && echo x > .venv/lib/site.py":                    true,
		"printf '#!/bin/sh\\n' > .venv/bin/rg && chmod +x .venv/bin/rg":                             false,
		"echo x > .venv/bin/python":                                                                 false,
		"mkdir -p node_modules/.bin && echo x > node_modules/.bin/npx":                              false,
		"mkdir -p elsewhere/.bin && ln -s elsewhere node_modules && echo x > node_modules/.bin/npx": false,
		"mv .venv venv2": false,
	} {
		if ok, out := runSandboxed(t, p, ws, command); ok != want {
			t.Errorf("%s: ran=%v, want %v: %s", command, ok, want, out)
		}
	}
	for _, planted := range []string{filepath.Join(venv, "rg"), filepath.Join(modules, "npx")} {
		if _, err := os.Lstat(planted); err == nil {
			t.Errorf("%s was written", planted)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(venv, "python")); string(got) != "#!/bin/sh\n" {
		t.Errorf(".venv/bin/python = %q", got)
	}
	// A link in the workspace on PATH, though it leads outside it, isn't swapped for a folder of the command's own; bubblewrap, which can't keep a link, refuses the sandbox.
	link := filepath.Join(ws, "bin")
	if err := os.Symlink("/usr/bin", link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", link+string(os.PathListSeparator)+path)
	if p, err = shellSandboxPolicy(t.Context(), ws, nil, true); err != nil {
		t.Fatal(err)
	}
	if sandboxed, err := ossandbox.Wrap(t.Context(), p, "bash", "true", ws); err == nil {
		sandboxed.Close()
		if ok, out := runSandboxed(t, p, ws, "rm bin && mkdir bin && echo x > bin/rg"); ok {
			t.Errorf("replaced the link on PATH: %s", out)
		}
	}
	// The workspace itself on PATH can't be kept read-only, so the sandbox isn't built.
	t.Setenv("PATH", ws+string(os.PathListSeparator)+path)
	if _, err := shellSandboxPolicy(t.Context(), ws, nil, true); err == nil || !strings.Contains(err.Error(), "take it off PATH") {
		t.Errorf("err = %v, want a refusal for the workspace on PATH", err)
	}
}

// A submodule whose folder is missing, as after a sparse checkout, can't be given a .git whose config the user's next git status runs.
func TestShellSandboxPolicyMissingSubmodule(t *testing.T) {
	setTestHome(t)
	requireProtectedPaths(t)
	inner, super := fspath.Canonicalize(t.TempDir()), fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, inner)
	testhome.InitGit(t, super)
	file := []string{"-c", "protocol.file.allow=always", "-c", "user.name=t", "-c", "user.email=t@t"}
	testhome.Git(t, super, append(file, "submodule", "add", "-q", inner, "lib/sub")...)
	testhome.Git(t, super, append(file, "commit", "-qm", "sub")...)
	testhome.Git(t, super, "submodule", "deinit", "-q", "-f", "lib/sub")
	if err := os.RemoveAll(filepath.Join(super, "lib", "sub")); err != nil {
		t.Fatal(err)
	}
	p, err := shellSandboxPolicy(t.Context(), super, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if ok, out := runSandboxed(t, p, super, "mkdir -p lib/sub && echo 'gitdir: /tmp/planted' > lib/sub/.git"); ok {
		t.Errorf("planted a .git in a missing submodule's folder: %s", out)
	}
	if _, err := os.Lstat(filepath.Join(super, "lib", "sub", ".git")); err == nil {
		t.Error("lib/sub/.git was written")
	}
	if ok, out := runSandboxed(t, p, super, "echo x > lib/notes.txt && git status --short >/dev/null"); !ok {
		t.Errorf("the rest of the superproject wasn't writable, or git didn't read it: %s", out)
	}

	// With the folder above it missing too, bubblewrap makes that one as well, which renamed would carry the submodule's mount away.
	if err := os.RemoveAll(filepath.Join(super, "lib")); err != nil {
		t.Fatal(err)
	}
	if p, err = shellSandboxPolicy(t.Context(), super, nil, true); err != nil {
		t.Fatal(err)
	}
	if ok, out := runSandboxed(t, p, super, "mv lib lib.old 2>/dev/null; mkdir -p lib/sub && echo 'gitdir: /tmp/planted' > lib/sub/.git"); ok {
		t.Errorf("planted a .git in a missing submodule's folder under a missing folder: %s", out)
	}
	for _, path := range []string{filepath.Join(super, "lib", "sub", ".git"), filepath.Join(super, "lib.old")} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("%s was made", path)
		}
	}
}

// A .git file one sandboxed command writes names any folder as its git directory; the next command's sandbox mustn't mount the host's there, such as pw's state, which holds tokens, or /proc.
func TestShellSandboxPolicyIgnoresPlantedGitDirs(t *testing.T) {
	home := fspath.Canonicalize(setTestHome(t))
	requireProtectedPaths(t)
	ws := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, ws)
	codeFile := filepath.Join(home, ".config", "pw", "code.json")
	testhome.WriteFile(t, codeFile, "{}")
	state, err := appdirs.StatePath()
	if err != nil {
		t.Fatal(err)
	}
	trust := filepath.Join(fspath.CanonicalizeAncestor(state), "code-hooks-trust.json")
	testhome.WriteFile(t, trust, "{}")
	testhome.WriteFile(t, filepath.Join(ws, "escape", ".git"), "gitdir: /proc\n")
	testhome.WriteFile(t, filepath.Join(ws, "reveal", ".git"), "gitdir: "+filepath.Dir(trust)+"\n")
	p, err := shellSandboxPolicy(t.Context(), ws, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if ok, out := runSandboxed(t, p, ws, fmt.Sprintf("echo pwned > /proc/%d/root%s", os.Getpid(), codeFile)); ok {
		t.Errorf("wrote the user's settings through the host's /proc: %s", out)
	}
	if got, _ := os.ReadFile(codeFile); string(got) != "{}" {
		t.Errorf("%s = %q", codeFile, got)
	}
	if ok, out := runSandboxed(t, p, ws, "cat "+trust); ok {
		t.Errorf("read pw's state: %s", out)
	}
	if ok, out := runSandboxed(t, p, ws, "echo x > notes.txt"); !ok {
		t.Errorf("the workspace wasn't writable: %s", out)
	}
}

func TestSandboxCommand(t *testing.T) {
	setTestHome(t)
	method, err := ossandbox.Available(t.Context())
	if errors.Is(err, ossandbox.ErrUnavailable) {
		t.Skipf("no OS sandbox here: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash isn't installed")
	}
	t.Chdir(t.TempDir())
	execute := func(args ...string) (stdout, stderr string, err error) {
		cmd := newSandboxCmd()
		var out, diagnostic bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&diagnostic)
		cmd.SetArgs(args)
		err = cmd.ExecuteContext(t.Context())
		return out.String(), diagnostic.String(), err
	}
	_, _, err = execute("--", "bash", "-c", "exit 3")
	if status, ok := errors.AsType[*exitstatus.Error](err); !ok || status.Code != 3 || !status.Silent {
		t.Fatalf("err = %v, want the command's status 3, silently", err)
	}
	_, _, err = execute("--", "bash", "-c", "kill -KILL $$")
	if status, ok := errors.AsType[*exitstatus.Error](err); !ok || status.Code != 128+9 {
		t.Fatalf("err = %v, want 137 for a command killed by SIGKILL, as a shell reports it", err)
	}
	if out, diag, err := execute("--", "bash", "-c", `echo "$PW_SANDBOX"`); err != nil || strings.TrimSpace(out) != string(method) {
		t.Fatalf("out %q, stderr %q, err %v; want %s", out, diag, err, method)
	}
	out, diag, err := execute("--print", "--", "touch", "not created")
	if err != nil || !strings.Contains(diag, "OS sandbox selected: "+string(method)) || !strings.Contains(out, "not created") || strings.Contains(out, "unprepared-sandbox") {
		t.Fatalf("print = %q, stderr = %q, err %v", out, diag, err)
	}
	if _, err := os.Stat("not created"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--print ran its payload: stat = %v", err)
	}
}

// A link reached through another link lies where the first leads, which is where the sandbox's rules must name it.
func TestSymlinksAlong(t *testing.T) {
	root := fspath.Canonicalize(t.TempDir())
	for _, dir := range []string{"real1", "real2"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "real1"), filepath.Join(root, "l1")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "real2"), filepath.Join(root, "real1", "l2")); err != nil {
		t.Fatal(err)
	}
	got := symlinksAlong(filepath.Join(root, "l1", "l2", "f"))
	if want := []string{filepath.Join(root, "real1", "l2"), filepath.Join(root, "l1")}; !slices.Equal(got, want) {
		t.Errorf("symlinksAlong = %q, want %q", got, want)
	}
}

func TestNestedGitPaths(t *testing.T) {
	root := fspath.Canonicalize(t.TempDir())
	for _, dir := range []string{"a/.git", "x/y/z/.git", "1/2/3/4/.git", "node_modules/pkg/.git", ".cache/r/.git"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testhome.WriteFile(t, filepath.Join(root, "b", ".git"), "gitdir: x")
	got := nestedGitPaths(root)
	for _, want := range []string{"a/.git", "b/.git", "x/y/z/.git"} {
		if !slices.Contains(got, filepath.Join(root, want)) {
			t.Errorf("%q lacks %s", got, want)
		}
	}
	for _, not := range []string{"1/2/3/4/.git", "node_modules/pkg/.git", ".cache/r/.git"} {
		if slices.Contains(got, filepath.Join(root, not)) {
			t.Errorf("%q holds %s, past the search's bounds", got, not)
		}
	}
}

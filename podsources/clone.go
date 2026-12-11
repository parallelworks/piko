package podsources

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/owngit"
)

// branchPattern keeps a branch name an argument git can't take for an option.
var branchPattern = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// Clone clones url into dir, a folder of the work directory root, from branch, its default one when empty, and
// switches to newBranch, when set, for the session's work. A folder already holding a clone of url is left as it is,
// so adding a repository again changes nothing.
func Clone(ctx context.Context, root, url, dir, branch, newBranch string) error {
	rel, err := archivePath(dir)
	if err != nil || rel == "." {
		return fmt.Errorf("%q isn't a folder of the work directory", dir)
	}
	target := filepath.Join(root, rel)
	if !strings.HasPrefix(url, "https://") {
		return fmt.Errorf("repository URL %q isn't https", url)
	}
	for _, b := range []string{branch, newBranch} {
		if b == "" {
			continue
		}
		if !branchPattern.MatchString(b) || strings.HasPrefix(b, "-") {
			return fmt.Errorf("invalid branch name %q", b)
		}
		// Checked before cloning: a clone whose switch then failed would count as added on the next try.
		if _, err := git(ctx, "", "check-ref-format", "--branch", b); err != nil {
			return fmt.Errorf("invalid branch name %q", b)
		}
	}
	// Through os.Root, so a link the session made can't carry the clone out of the work directory.
	workDir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	err = workDir.MkdirAll(rel, 0o755)
	_ = workDir.Close()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(target, ".git")); err == nil {
		// The URL as cloned: get-url would answer it rewritten by any insteadOf.
		existing, err := git(ctx, target, "config", "--get", "remote.origin.url")
		if err == nil && strings.TrimSpace(existing) == url {
			return nil
		}
		return fmt.Errorf("%s already holds another repository", dir)
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s already exists and isn't empty", dir)
	}
	// Cloned beside the folder and moved in only once on its branch, so a clone cut short, or still running,
	// never counts as added when the add is tried again.
	staging, err := os.MkdirTemp(filepath.Dir(target), ".pw-clone-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	args := []string{"clone"}
	if branch != "" {
		args = append(args, "--branch", branch)
	}
	if _, err := git(ctx, root, append(args, "--", url, staging)...); err != nil {
		return err
	}
	if newBranch != "" {
		if _, err := git(ctx, staging, "switch", "-c", newBranch); err != nil {
			return err
		}
	}
	// os.Rename refuses an existing directory, even an empty one.
	if err := os.Remove(target); err != nil {
		return err
	}
	return os.Rename(staging, target)
}

// git runs git in dir without prompting, and returns its output, or its error with what it said.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, owngit.Path(), args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		said := strings.TrimSpace(stderr.String())
		if len(said) > 2000 {
			said = said[len(said)-2000:]
		}
		if said == "" {
			return "", fmt.Errorf("git %s: %w", args[0], err)
		}
		return "", fmt.Errorf("git %s: %s", args[0], said)
	}
	return stdout.String(), nil
}

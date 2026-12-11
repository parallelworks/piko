package settings

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/owngit"
	"github.com/parallelworks/core/internal/paths"
)

const localSettingsIgnoreRule = "**/.agents/settings.local.json"

// keepLocalSettingsOutOfGit adds settings.local.json to the user's global git excludes file whenever local, the file, exists, even after a failed save; best effort.
func keepLocalSettingsOutOfGit(ctx context.Context, local string) {
	if _, err := os.Stat(local); err != nil {
		return
	}
	ignoreLocalSettings(ctx, filepath.Dir(filepath.Dir(local)))
}

// ignoreLocalSettings adds settings.local.json to the user's global git excludes file; best effort.
func ignoreLocalSettings(ctx context.Context, root string) {
	// check-ignore exits 1 only for a path a repository does not ignore.
	var exit *exec.ExitError
	err := exec.CommandContext(ctx, owngit.Path(), owngit.ReadArgs("-C", root, "check-ignore", "-q", "--", ".agents/"+localSettingsFileName)...).Run()
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return
	}
	path, err := globalExcludesFile(ctx)
	if err != nil {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return
	}
	if slices.Contains(strings.Fields(string(data)), localSettingsIgnoreRule) {
		return
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(path, append(data, localSettingsIgnoreRule+"\n"...), 0o644)
}

// globalExcludesFile resolves core.excludesfile the way git does, down to its default.
func globalExcludesFile(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, owngit.Path(), "config", "--global", "--type=path", "--get", "core.excludesfile").Output()
	if path := strings.TrimSpace(string(out)); err == nil && filepath.IsAbs(path) {
		return path, nil
	}
	base, err := paths.ConfigBase()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "git", "ignore"), nil
}

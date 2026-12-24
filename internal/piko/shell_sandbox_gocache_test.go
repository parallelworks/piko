package piko

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type cachedFile struct {
	content string
	mode    fs.FileMode
	modTime time.Time
}

func readCache(t *testing.T, dir string) map[string]cachedFile {
	t.Helper()
	files := map[string]cachedFile{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		f := cachedFile{mode: info.Mode(), modTime: info.ModTime()}
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			f.content = string(data)
		}
		files[path] = f
		return nil
	}))
	return files
}

// A sandboxed go command builds from the user's cache and can do nothing to it.
func TestSandboxedGoReadsTheUsersCache(t *testing.T) {
	_, err := exec.LookPath("go")
	require.NoError(t, err)
	home := setTestHome(t)
	// CI prints no skips, and both its systems have a sandbox that protects paths.
	if os.Getenv("CI") == "" {
		requireProtectedPaths(t)
	}
	// Sandboxed commands write in the folders t.TempDir uses.
	outside, err := os.MkdirTemp("/var/tmp", "pw go cache ")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(outside) })
	user := filepath.Join(fspath.Canonicalize(outside), "the user's")
	require.NoError(t, os.Mkdir(user, 0o755))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "a cache"))
	t.Setenv("GOCACHE", user)
	// A GOFIPS140 version would leave read-only files in the test's home, which its cleanup can't remove.
	for name, value := range map[string]string{"GOCACHEPROG": "", "GOENV": "off", "GOFIPS140": "off", "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOFLAGS": "", "GOWORK": "off"} {
		t.Setenv(name, value)
	}
	ws := fspath.Canonicalize(t.TempDir())
	gitInit(t, ws)
	writeTestFile(t, filepath.Join(ws, "go.mod"), "module example.com/m\n\ngo 1.24\n")
	writeTestFile(t, filepath.Join(ws, "a", "a.go"), "package a\n\nconst A = 1\n")
	build := exec.CommandContext(t.Context(), "go", "build", "./...")
	build.Dir = ws
	out, err := build.CombinedOutput()
	require.NoError(t, err, "%s", out)
	before := readCache(t, user)

	p, err := shellSandboxPolicy(t.Context(), ws, nil, false)
	require.NoError(t, err)
	require.NotEmpty(t, p.Env["GOCACHEPROG"])
	ok, output := runSandboxed(t, p, ws, "go build -buildvcs=false -v ./...")
	assert.True(t, ok, output)
	assert.Empty(t, output, "the user's cache holds the package")
	writeTestFile(t, filepath.Join(ws, "b", "b.go"), "package b\n\nconst B = 2\n")
	ok, output = runSandboxed(t, p, ws, "go build -buildvcs=false -v ./...")
	assert.True(t, ok, output)
	assert.Equal(t, "example.com/m/b\n", output)

	outputs, err := filepath.Glob(filepath.Join(user, "??", "*-d"))
	require.NoError(t, err)
	require.NotEmpty(t, outputs)
	t.Setenv("ENTRY", outputs[0])
	for _, command := range []string{
		`echo x >> "$ENTRY"`,
		`touch "$ENTRY"`,
		`chmod 777 "$ENTRY"`,
		`rm -f "$ENTRY"`,
		`mv "$ENTRY" moved`,
		`echo x > mine && mv -f mine "$ENTRY"`,
		`echo x > "$ENTRY-new"`,
		`ln "$ENTRY" linked`,
	} {
		ok, output := runSandboxed(t, p, ws, command)
		assert.False(t, ok, "%s: %s", command, output)
	}
	assert.Equal(t, before, readCache(t, user), "the user's cache changed")

	t.Setenv("GOCACHEPROG", "other-program")
	p, err = shellSandboxPolicy(t.Context(), ws, nil, false)
	require.NoError(t, err)
	assert.NotContains(t, p.Env, "GOCACHEPROG", "the user's own program is kept")
}

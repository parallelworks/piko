package piko

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/ossandbox"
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

func contents(files map[string]cachedFile) map[string]string {
	out := map[string]string{}
	for path, f := range files {
		out[path] = f.content
	}
	return out
}

// A sandboxed go command builds from the user's cache without changing it, and other sandboxed commands can do to it only what the sandbox in use can't refuse.
func TestSandboxedGoReadsTheUsersCache(t *testing.T) {
	_, err := exec.LookPath("go")
	require.NoError(t, err)
	home := setTestHome(t)
	method, err := ossandbox.Available(t.Context())
	// CI's log doesn't show skips, so a macOS or Linux runner without a sandbox fails there instead.
	if errors.Is(err, ossandbox.ErrUnsupported) || errors.Is(err, ossandbox.ErrUnavailable) && os.Getenv("CI") == "" {
		t.Skip(err)
	}
	require.NoError(t, err)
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
	testhome.InitGit(t, ws)
	testhome.WriteFile(t, filepath.Join(ws, "go.mod"), "module example.com/m\n\ngo 1.24\n")
	testhome.WriteFile(t, filepath.Join(ws, "a", "a.go"), "package a\n\nconst A = 1\n")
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
	testhome.WriteFile(t, filepath.Join(ws, "b", "b.go"), "package b\n\nconst B = 2\n")
	ok, output = runSandboxed(t, p, ws, "go build -buildvcs=false -v ./...")
	assert.True(t, ok, output)
	assert.Equal(t, "example.com/m/b\n", output)
	assert.Equal(t, before, readCache(t, user), "a sandboxed build changed the user's cache")

	outputs, err := filepath.Glob(filepath.Join(user, "??", "*-d"))
	require.NoError(t, err)
	require.NotEmpty(t, outputs)
	t.Setenv("ENTRY", outputs[0])
	writes := []string{
		`echo x >> "$ENTRY"`,
		`rm -f "$ENTRY"`,
		`mv "$ENTRY" moved`,
		`echo x > mine && mv -f mine "$ENTRY"`,
		`echo x > "$ENTRY-new"`,
		`ln "$ENTRY" linked`,
	}
	metadata := []string{`touch -t 200001010000 "$ENTRY"`, `chmod 777 "$ENTRY"`}
	run := func(command string) bool {
		ok, output := runSandboxed(t, p, ws, command)
		t.Logf("%s: %s: ran=%v %s", method, command, ok, output)
		return ok
	}
	switch method {
	case ossandbox.MethodSeatbelt, ossandbox.MethodBwrap:
		for _, command := range slices.Concat(writes, metadata) {
			assert.False(t, run(command), command)
		}
		assert.Equal(t, before, readCache(t, user), "a refused command changed the user's cache")
	case ossandbox.MethodLandlock:
		for _, command := range writes {
			assert.False(t, run(command), command)
		}
		assert.Equal(t, before, readCache(t, user), "a refused command changed the user's cache")
		// Landlock has no right for a file's times or mode, so it can't refuse these for any file the user owns.
		for _, command := range metadata {
			assert.True(t, run(command), "Landlock refuses %s now: move it to the refused commands", command)
		}
		assert.Equal(t, contents(before), contents(readCache(t, user)), "the content of the user's cache changed")
	case ossandbox.MethodSeccomp:
		// It protects no files, so only the builds above say anything about the cache.
	default:
		t.Errorf("no expectations for sandbox method %q", method)
	}

	t.Setenv("GOCACHEPROG", "other-program")
	p, err = shellSandboxPolicy(t.Context(), ws, nil, false)
	require.NoError(t, err)
	assert.NotContains(t, p.Env, "GOCACHEPROG", "the user's own program is kept")
}

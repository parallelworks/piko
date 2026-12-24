package gocache

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const helperArg = "gocache-test-helper"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == helperArg {
		if err := Main(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// caches is a module, the user's build cache and a sandbox's.
type caches struct {
	t                     *testing.T
	module, user, sandbox string
}

func newCaches(t *testing.T, files map[string]string) *caches {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go isn't installed")
	}
	c := &caches{t: t, module: t.TempDir(), user: t.TempDir(), sandbox: t.TempDir()}
	c.write("go.mod", "module example.com/m\n\ngo 1.24\n")
	for name, content := range files {
		c.write(name, content)
	}
	return c
}

func (c *caches) write(name, content string) {
	c.t.Helper()
	path := filepath.Join(c.module, name)
	require.NoError(c.t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(c.t, os.WriteFile(path, []byte(content), 0o644))
}

func (c *caches) command(cache, program string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(c.t.Context(), "go", args...)
	cmd.Dir = c.module
	cmd.Env = append(os.Environ(), "GOCACHE="+cache, "GOCACHEPROG="+program, "GOENV=off", "GOPROXY=off", "GOTOOLCHAIN=local", "GOFLAGS=", "GOWORK=off")
	return cmd
}

func (c *caches) run(cmd *exec.Cmd) string {
	c.t.Helper()
	out, err := cmd.CombinedOutput()
	require.NoError(c.t, err, "%s", out)
	return string(out)
}

func (c *caches) asUser(args ...string) string {
	c.t.Helper()
	return c.run(c.command(c.user, "", args...))
}

func (c *caches) program() string {
	self, err := os.Executable()
	require.NoError(c.t, err)
	return strings.Join([]string{self, helperArg, c.sandbox, c.user}, " ")
}

func (c *caches) sandboxed(args ...string) string {
	c.t.Helper()
	return c.run(c.command(c.sandbox, c.program(), args...))
}

type fileState struct {
	content string
	mode    fs.FileMode
	modTime time.Time
}

func snapshot(t *testing.T, dir string) map[string]fileState {
	t.Helper()
	files := map[string]fileState{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		state := fileState{mode: info.Mode(), modTime: info.ModTime()}
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			state.content = string(data)
		}
		files[path] = state
		return nil
	}))
	return files
}

func outputs(t *testing.T, dir string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "??", "*-d"))
	require.NoError(t, err)
	return paths
}

// requireWholeOutputs fails on an output whose content isn't what its name says, a temporary file among them.
func requireWholeOutputs(t *testing.T, dir string) {
	t.Helper()
	paths := outputs(t, dir)
	require.NotEmpty(t, paths)
	for _, path := range paths {
		data, err := os.ReadFile(outputIn(path))
		require.NoError(t, err)
		sum := sha256.Sum256(data)
		assert.Equal(t, hex.EncodeToString(sum[:])+"-d", filepath.Base(path))
	}
}

var library = map[string]string{
	"a/a.go": "package a\n\nfunc A() int { return 1 }\n",
	"b/b.go": "package b\n\nimport \"example.com/m/a\"\n\nfunc B() int { return a.A() + 1 }\n",
}

func TestReadsTheUsersCacheAndWritesItsOwn(t *testing.T) {
	c := newCaches(t, library)
	require.Contains(t, c.asUser("build", "-v", "./..."), "example.com/m/b")
	before := snapshot(t, c.user)

	assert.Empty(t, c.sandboxed("build", "-v", "./..."), "the user's cache holds every package")
	c.write("b/b.go", library["b/b.go"]+"\nfunc C() int { return 3 }\n")
	assert.Equal(t, "example.com/m/b\n", c.sandboxed("build", "-v", "./..."), "only the changed package is compiled")
	assert.Equal(t, before, snapshot(t, c.user), "the user's cache changed")
	requireWholeOutputs(t, c.sandbox)
	for _, path := range outputs(t, c.sandbox) {
		theirs, err := os.Stat(filepath.Join(c.user, strings.TrimPrefix(path, c.sandbox)))
		if err != nil {
			continue
		}
		ours, err := os.Stat(path)
		require.NoError(t, err)
		assert.False(t, os.SameFile(theirs, ours), "%s is a link to the user's", path)
	}

	require.NoError(t, os.RemoveAll(c.user))
	assert.Empty(t, c.sandboxed("build", "-v", "./..."), "what the sandbox took stays once the user's is gone")
	assert.Empty(t, c.run(c.command(c.sandbox, "", "build", "-v", "./...")), "a go command without the program reads the same cache")
}

func TestRejectsADamagedOutput(t *testing.T) {
	c := newCaches(t, library)
	c.asUser("build", "./...")
	for _, path := range outputs(t, c.user) {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		if len(data) == 0 {
			continue
		}
		data[len(data)/2] ^= 0xff
		require.NoError(t, os.WriteFile(path, data, 0o644))
	}
	assert.Equal(t, "example.com/m/a\nexample.com/m/b\n", c.sandboxed("build", "-v", "./..."))
	requireWholeOutputs(t, c.sandbox)
}

func TestConcurrentBuildsShareTheCaches(t *testing.T) {
	c := newCaches(t, library)
	c.asUser("build", "./a")
	before := snapshot(t, c.user)
	var builds sync.WaitGroup
	for range 8 {
		cmd := c.command(c.sandbox, c.program(), "build", "./...")
		builds.Go(func() {
			out, err := cmd.CombinedOutput()
			assert.NoError(t, err, "%s", out)
		})
	}
	builds.Wait()
	assert.Equal(t, before, snapshot(t, c.user), "the user's cache changed")
	requireWholeOutputs(t, c.sandbox)
	assert.Empty(t, c.sandboxed("build", "-v", "./..."))
}

func TestACommandsOwnCacheStaysItsOwn(t *testing.T) {
	c := newCaches(t, library)
	c.asUser("build", "./...")
	own := t.TempDir()
	out := c.run(c.command(own, c.program(), "build", "-v", "./..."))
	assert.Equal(t, "example.com/m/a\nexample.com/m/b\n", out, "a command that moves GOCACHE starts from an empty one")
	requireWholeOutputs(t, own)
	assert.Empty(t, outputs(t, c.sandbox))
}

func TestTakesProgramsButNotTestResults(t *testing.T) {
	c := newCaches(t, map[string]string{
		"main.go":      "package main\n\nfunc main() { println(\"hello\") }\n",
		"main_test.go": "package main\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestInput(t *testing.T) { t.Log(os.Getenv(\"INPUT\")) }\n",
	})
	test := []string{"test", "-coverprofile=cover.out", "."}
	require.Contains(t, c.asUser("run", "-x", "."), "-buildmode=", "a link names its build mode")
	t.Setenv("INPUT", "both")
	c.asUser(test...)
	require.Contains(t, c.asUser(test...), "(cached)")
	before := snapshot(t, c.user)

	out := c.sandboxed("run", "-x", ".")
	assert.Contains(t, out, "hello")
	assert.NotContains(t, out, "-buildmode=", "the program was linked again")

	t.Setenv("INPUT", "sandbox")
	assert.NotContains(t, c.sandboxed(test...), "(cached)")
	// The sandbox now knows the test's inputs, and only the user's cache has a pass with these.
	t.Setenv("INPUT", "both")
	assert.NotContains(t, c.sandboxed(test...), "(cached)", "a pass outside the sandbox isn't one in it")
	profile, err := os.ReadFile(filepath.Join(c.module, "cover.out"))
	require.NoError(t, err)
	assert.Len(t, strings.Split(strings.TrimSpace(string(profile)), "\n"), 2, "the user's coverage was merged in:\n%s", profile)
	assert.Contains(t, c.sandboxed(test...), "(cached)")
	assert.Equal(t, before, snapshot(t, c.user), "the user's cache changed")
	requireWholeOutputs(t, c.sandbox)
}

func TestTrimsWhatWentUnused(t *testing.T) {
	c := newCaches(t, library)
	c.asUser("build", "./...")
	old := time.Now().Add(-6 * 24 * time.Hour)
	for path := range snapshot(t, c.user) {
		require.NoError(t, os.Chtimes(path, old, old))
	}
	c.sandboxed("build", "./...")
	stale := filepath.Join(c.sandbox, "00", strings.Repeat("0", 64)+"-a")
	killed := filepath.Join(c.sandbox, "00", "tmp-killed-d")
	for _, path := range []string{stale, killed} {
		require.NoError(t, os.WriteFile(path, nil, 0o644))
		require.NoError(t, os.Chtimes(path, old, old))
	}

	c.write("a/a.go", library["a/a.go"]+"\nfunc D() {}\n")
	c.sandboxed("build", "./...")
	assert.FileExists(t, stale, "trimmed again within a day")

	require.NoError(t, os.WriteFile(filepath.Join(c.sandbox, "trim.txt"), []byte(strconv.FormatInt(old.Unix(), 10)), 0o644))
	c.sandboxed("build", "./...")
	assert.NoFileExists(t, stale)
	assert.NoFileExists(t, killed)
	c.write("a/a.go", library["a/a.go"])
	require.NoError(t, os.RemoveAll(c.user))
	assert.Empty(t, c.sandboxed("build", "-v", "./..."), "an entry just taken from an old one was trimmed")
}

func TestServesOnAfterAFailedWrite(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "bb"), 0o755))
	var in, out bytes.Buffer
	enc := json.NewEncoder(&in)
	body := bytes.Repeat([]byte("compiled package "), 10_000)
	// The first has no folder to go in.
	for i, first := range []byte{0xaa, 0xbb} {
		action := bytes.Repeat([]byte{first}, sha256.Size)
		require.NoError(t, enc.Encode(request{ID: int64(i + 1), Command: "put", ActionID: action, BodySize: int64(len(body))}))
		require.NoError(t, enc.Encode(body))
	}
	sum := sha256.Sum256(body)
	output := hex.EncodeToString(sum[:])
	require.NoError(t, os.MkdirAll(filepath.Join(dir, output[:2]), 0o755))

	require.NoError(t, Serve(dir, "", &in, &out))
	dec := json.NewDecoder(&out)
	var hello, failed, stored response
	for _, r := range []*response{&hello, &failed, &stored} {
		require.NoError(t, dec.Decode(r))
	}
	assert.Equal(t, int64(1), failed.ID)
	assert.NotEmpty(t, failed.Err)
	assert.Equal(t, int64(2), stored.ID)
	assert.Empty(t, stored.Err)
	data, err := os.ReadFile(stored.DiskPath)
	require.NoError(t, err)
	assert.Equal(t, body, data)
}

func TestUserDir(t *testing.T) {
	dir, config := t.TempDir(), filepath.Join(t.TempDir(), "env")
	for name, c := range map[string]struct{ cache, program, config, want string }{
		"set":                      {cache: dir, want: dir},
		"set by go env -w":         {config: "GOFLAGS=-v\nGOCACHE=" + dir + "\n", want: dir},
		"off":                      {cache: "off"},
		"missing":                  {cache: filepath.Join(dir, "missing")},
		"a program":                {cache: dir, program: "other-program"},
		"a program by go env -w":   {cache: dir, config: "GOCACHEPROG=other-program\n"},
		"the environment wins out": {cache: dir, config: "GOCACHE=off\n", want: dir},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(config, []byte(c.config), 0o644))
			t.Setenv("GOENV", config)
			t.Setenv("GOCACHE", c.cache)
			t.Setenv("GOCACHEPROG", c.program)
			assert.Equal(t, c.want, UserDir())
		})
	}
}

package podsources

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/internal/buckets"
	"github.com/parallelworks/core/internal/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sandbox(t *testing.T) (credentials, ghConfig string) {
	t.Helper()
	credentials, ghConfig = t.TempDir(), filepath.Join(t.TempDir(), "gh")
	t.Setenv(serverapi.PodCredentialsDirEnv, credentials)
	t.Setenv(serverapi.PodGitHubConfigDirEnv, ghConfig)
	t.Setenv(serverapi.PodBucketCatalogEnv, filepath.Join(credentials, "buckets.json"))
	return credentials, ghConfig
}

var github = &serverapi.PodGitHubCredential{
	Host:      "github.com",
	Login:     "octo-cat",
	Token:     "ghu_abc123",
	ExpiresAt: time.Now().Add(time.Hour),
	Name:      `Octo "the" Cat`,
	Email:     "1+octo-cat@users.noreply.github.com",
}

func TestTheGitHubTokenReachesGitAndGhOnlyForItsHost(t *testing.T) {
	dir, ghConfig := sandbox(t)
	require.NoError(t, Write(t.Context(), serverapi.PodCredentials{GitHub: github}, "/opt/pw/pw"))

	for _, f := range []string{filepath.Join(dir, githubFile), filepath.Join(dir, serverapi.PodGitConfigFile), filepath.Join(ghConfig, "hosts.yml")} {
		info, err := os.Stat(f)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), f)
	}
	config, err := os.ReadFile(filepath.Join(dir, serverapi.PodGitConfigFile))
	require.NoError(t, err)
	assert.Equal(t, "[user]\n\tname = \"Octo \\\"the\\\" Cat\"\n\temail = \"1+octo-cat@users.noreply.github.com\"\n"+
		"[credential \"https://github.com\"]\n\thelper =\n\thelper = !/opt/pw/pw code pod git-credential\n", string(config))
	hosts, err := os.ReadFile(filepath.Join(ghConfig, "hosts.yml"))
	require.NoError(t, err)
	assert.Contains(t, string(hosts), "oauth_token: ghu_abc123")

	var out bytes.Buffer
	require.NoError(t, GitCredential("get", strings.NewReader("protocol=https\nhost=github.com\npath=acme/core.git\n\n"), &out))
	assert.Equal(t, "username=octo-cat\npassword=ghu_abc123\n", out.String())
	for _, request := range []string{"protocol=https\nhost=gitlab.com\n", "protocol=http\nhost=github.com\n"} {
		out.Reset()
		require.NoError(t, GitCredential("get", strings.NewReader(request), &out))
		assert.Empty(t, out.String(), "the token went to %q", request)
	}
	out.Reset()
	require.NoError(t, GitCredential("store", strings.NewReader("protocol=https\nhost=github.com\npassword=x\n"), &out))
	assert.Empty(t, out.String())
}

func TestAnExpiredOrRemovedTokenIsNotOffered(t *testing.T) {
	dir, ghConfig := sandbox(t)
	stale := *github
	stale.ExpiresAt = time.Now().Add(-time.Minute)
	require.NoError(t, Write(t.Context(), serverapi.PodCredentials{GitHub: &stale}, "/opt/pw/pw"))
	var out bytes.Buffer
	require.NoError(t, GitCredential("get", strings.NewReader("protocol=https\nhost=github.com\n"), &out))
	assert.Empty(t, out.String())

	require.NoError(t, Write(t.Context(), serverapi.PodCredentials{}, "/opt/pw/pw"))
	for _, f := range []string{filepath.Join(dir, githubFile), filepath.Join(dir, serverapi.PodGitConfigFile), filepath.Join(ghConfig, "hosts.yml")} {
		assert.NoFileExists(t, f)
	}
}

func TestASessionWithoutAGitHubTokenStillCommitsAsTheUser(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git isn't installed")
	}
	dir, ghConfig := sandbox(t)
	identity := &serverapi.PodGitIdentity{Name: "Ana Ruiz", Email: "ana@users.noreply.activate.example.com"}
	require.NoError(t, Write(t.Context(), serverapi.PodCredentials{Identity: identity}, "/opt/pw/pw"))
	config, err := os.ReadFile(filepath.Join(dir, serverapi.PodGitConfigFile))
	require.NoError(t, err)
	assert.Equal(t, "[user]\n\tname = \"Ana Ruiz\"\n\temail = \"ana@users.noreply.activate.example.com\"\n", string(config),
		"no token, so no credential helper")
	assert.NoFileExists(t, filepath.Join(dir, githubFile))
	assert.NoFileExists(t, filepath.Join(ghConfig, "hosts.yml"))

	// git takes the identity from the included file alone, as in the pod.
	repo := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "-c", "include.path="+filepath.Join(dir, serverapi.PodGitConfigFile), "commit", "-q", "--allow-empty", "-m", "work")
	assert.Equal(t, "Ana Ruiz <ana@users.noreply.activate.example.com>", strings.TrimSpace(runGit(t, repo, "log", "-1", "--format=%an <%ae>")))

	withGitHub := *github
	withGitHub.Name, withGitHub.Email = "", ""
	require.NoError(t, Write(t.Context(), serverapi.PodCredentials{GitHub: &withGitHub, Identity: identity}, "/opt/pw/pw"))
	config, err = os.ReadFile(filepath.Join(dir, serverapi.PodGitConfigFile))
	require.NoError(t, err)
	assert.Contains(t, string(config), "name = \"Ana Ruiz\"", "a token without a name falls back to the platform's")
	assert.Contains(t, string(config), "[credential \"https://github.com\"]")

	require.NoError(t, Write(t.Context(), serverapi.PodCredentials{GitHub: github, Identity: identity}, "/opt/pw/pw"))
	config, err = os.ReadFile(filepath.Join(dir, serverapi.PodGitConfigFile))
	require.NoError(t, err)
	assert.Contains(t, string(config), "email = \"1+octo-cat@users.noreply.github.com\"", "GitHub's identity wins when it has one")
}

func TestCredentialsThatWouldInjectAreRefused(t *testing.T) {
	sandbox(t)
	for _, bad := range []func(*serverapi.PodGitHubCredential){
		func(c *serverapi.PodGitHubCredential) { c.Token = "ghu_x\n    users:" },
		func(c *serverapi.PodGitHubCredential) { c.Login = "octo\ncat" },
		func(c *serverapi.PodGitHubCredential) { c.Host = "github.com\"]" },
		func(c *serverapi.PodGitHubCredential) { c.Name = "Octo\n[core]" },
	} {
		c := *github
		bad(&c)
		require.Error(t, Write(t.Context(), serverapi.PodCredentials{GitHub: &c}, "/opt/pw/pw"))
	}
	require.Error(t, Write(t.Context(), serverapi.PodCredentials{GitHub: github}, "/opt/pw/p w; rm -rf"))
	assert.Error(t, Write(t.Context(), serverapi.PodCredentials{Identity: &serverapi.PodGitIdentity{Name: "Ana\n[core]"}}, "/opt/pw/pw"))
}

func TestBucketsReachPwBucketsFromTheCatalogAndCache(t *testing.T) {
	sandbox(t)
	expires := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	credentials, err := json.Marshal(map[string]any{
		"type": "aws-bucket", "accessKeyId": "AKIA", "secretAccessKey": "secret", "sessionToken": "token",
		"bucketName": "acme-data", "expiresAt": expires, "region": "us-west-2",
	})
	require.NoError(t, err)
	require.NoError(t, Write(t.Context(), serverapi.PodCredentials{Buckets: []serverapi.PodBucket{{
		ID: "b1", Namespace: "octo", Name: "data", BucketName: "acme-data", Csp: "aws", Credentials: credentials,
	}}}, "/opt/pw/pw"))

	listed, err := buckets.ListBuckets(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	parsed, err := buckets.ParseURI("pw://octo/data/raw", listed)
	require.NoError(t, err)
	assert.Equal(t, "acme-data", parsed.BucketName)
	assert.Equal(t, "aws", parsed.CSP)
	require.NotNil(t, listed[0].Region)
	assert.Equal(t, "us-west-2", *listed[0].Region, "S3 signs for the bucket's region")
	assert.Equal(t, "pw://octo/data/raw/a.txt", parsed.ObjectURI("acme-data", "raw/a.txt"))
	byBucket, err := buckets.ParseURI("s3://acme-data/raw", listed)
	require.NoError(t, err)
	assert.Equal(t, "octo", byBucket.Namespace)
	assert.Equal(t, "data", byBucket.StorageName)
	token, err := buckets.GetPotentiallyCachedBucketToken[auth.AwsBucketCredential](t.Context(), nil, "octo", "data")
	require.NoError(t, err, "pw buckets asked the platform, which the sandbox's key can't")
	assert.Equal(t, "AKIA", token.AwsAccessKey)

	require.NoError(t, Write(t.Context(), serverapi.PodCredentials{}, "/opt/pw/pw"))
	listed, err = buckets.ListBuckets(t.Context(), nil)
	require.NoError(t, err)
	assert.Empty(t, listed)
	_, err = buckets.GetPotentiallyCachedBucketToken[auth.AwsBucketCredential](t.Context(), nil, "octo", "data")
	assert.ErrorContains(t, err, "no credential for octo/data", "a removed bucket's credential")
}

func TestCloneMakesTheSessionsBranchAndLeavesARepeatAlone(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git isn't installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	origin := t.TempDir()
	runGit(t, origin, "init", "-q", "-b", "main")
	runGit(t, origin, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "first")
	// The repository's https URL reaches the local one, as a remote's would.
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+origin+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://example.invalid/acme/core")

	root := t.TempDir()
	url := "https://example.invalid/acme/core"
	require.NoError(t, Clone(t.Context(), root, url, "core", "main", "pw-code/s1"))
	assert.Equal(t, "pw-code/s1", strings.TrimSpace(runGit(t, filepath.Join(root, "core"), "branch", "--show-current")))
	require.NoError(t, Clone(t.Context(), root, url, "core", "main", "pw-code/s1"), "adding a repository again")

	require.ErrorContains(t, Clone(t.Context(), root, "https://example.invalid/acme/other", "core", "", ""), "another repository")
	require.ErrorContains(t, Clone(t.Context(), root, "file:///etc", "x", "", ""), "isn't https")
	require.ErrorContains(t, Clone(t.Context(), root, url, "../out", "", ""), "isn't a folder")
	require.ErrorContains(t, Clone(t.Context(), root, url, "y", "--upload-pack=sh", ""), "invalid branch")
	require.ErrorContains(t, Clone(t.Context(), root, url, "w", "", "pw-code/a..b"), "invalid branch")
	assert.NoDirExists(t, filepath.Join(root, "w", ".git"), "a clone whose branch git refuses")
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "away")))
	require.Error(t, Clone(t.Context(), root, url, "away/core", "", ""))
	assert.NoDirExists(t, filepath.Join(outside, "core"))
	assert.ErrorContains(t, Clone(t.Context(), root, "https://example.invalid/missing", "z", "", ""), "git clone")
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

func TestFilesRoundTripThroughAnArchive(t *testing.T) {
	src := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(src, "out", "nested"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "out", "report.txt"), []byte("done"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "out", "nested", "run.sh"), []byte("#!/bin/sh"), 0o755))
	require.NoError(t, os.Symlink("/etc/passwd", filepath.Join(src, "out", "link")))
	var archive bytes.Buffer
	require.NoError(t, Pack(src, "out", &archive))

	dst := t.TempDir()
	require.NoError(t, Unpack(dst, "uploads", &archive, 1<<20))
	data, err := os.ReadFile(filepath.Join(dst, "uploads", "out", "report.txt"))
	require.NoError(t, err)
	assert.Equal(t, "done", string(data))
	info, err := os.Stat(filepath.Join(dst, "uploads", "out", "nested", "run.sh"))
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&0o100, "the executable bit")
	_, err = os.Lstat(filepath.Join(dst, "uploads", "out", "link"))
	assert.ErrorIs(t, err, os.ErrNotExist, "an uploaded link")
}

func TestUnpackKeepsItsFilesInTheFolderAndUnderTheLimit(t *testing.T) {
	archive := func(name string, size int) *bytes.Buffer {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(size), Typeflag: tar.TypeReg}))
		_, err := tw.Write(bytes.Repeat([]byte("x"), size))
		require.NoError(t, err)
		require.NoError(t, tw.Close())
		return &b
	}
	root := t.TempDir()
	for _, name := range []string{"../escape", "/etc/escape", "a/../../escape"} {
		require.Error(t, Unpack(root, "in", archive(name, 1), 100), name)
	}
	assert.NoFileExists(t, filepath.Join(filepath.Dir(root), "escape"))
	require.ErrorIs(t, Unpack(root, "in", archive("big", 101), 100), ErrTooLarge)
	require.Error(t, Unpack(root, "../out", archive("f", 1), 100))

	// A link the session made inside the folder can't carry a write out of it.
	require.NoError(t, os.MkdirAll(filepath.Join(root, "in"), 0o755))
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "in", "away")))
	require.Error(t, Unpack(root, "in", archive("away/file", 1), 100))
	assert.NoFileExists(t, filepath.Join(outside, "file"))
}

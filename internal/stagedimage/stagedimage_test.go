package stagedimage

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stagedPath(t *testing.T, token string) string {
	t.Helper()
	path, err := appdirs.CachePath("code-images", "staged", token)
	require.NoError(t, err)
	return path
}

func TestStagedImageReadsDoNotConsumeOrRefreshTheToken(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	data := []byte{1, 2, 3}
	token, err := Stage(data)
	require.NoError(t, err)
	require.Regexp(t, `^[0-9a-f]{32}$`, token)
	path := stagedPath(t, token)
	at := time.Now().Add(-time.Minute)
	require.NoError(t, os.Chtimes(path, at, at))
	before, err := os.Stat(path)
	require.NoError(t, err)

	for range 2 {
		got, err := Read(token)
		require.NoError(t, err)
		assert.Equal(t, data, got)
	}
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.True(t, info.ModTime().Equal(before.ModTime()), "reading a staged image must not extend its lifetime")
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
}

func TestStagedImagesExpireAndTheOldestMakesRoom(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	stage := func(size int) string {
		t.Helper()
		token, err := Stage(make([]byte, size))
		require.NoError(t, err)
		return token
	}
	seed := func(size int64) string {
		t.Helper()
		token := stage(1)
		// The cache counts logical file sizes; sparse fixtures need no large writes.
		require.NoError(t, os.Truncate(stagedPath(t, token), size))
		return token
	}
	age := func(token string, by time.Duration) {
		t.Helper()
		path := stagedPath(t, token)
		at := time.Now().Add(-by)
		require.NoError(t, os.Chtimes(path, at, at))
	}

	expired := stage(1)
	age(expired, stagedImageTTL+time.Minute)
	oldest := seed(maxStagedImageBytes / 2)
	age(oldest, 2*time.Minute)
	newer := seed(maxStagedImageBytes/2 - 1)
	age(newer, time.Minute)
	assert.NoFileExists(t, stagedPath(t, expired), "staging reclaimed the expired entry")
	assert.FileExists(t, stagedPath(t, oldest))

	latest := stage(2)
	_, err := Read(oldest)
	require.ErrorIs(t, err, ErrGone, "the oldest went to make room")
	assert.FileExists(t, stagedPath(t, newer))
	assert.FileExists(t, stagedPath(t, latest))

	left := stage(1)
	age(left, stagedImageTTL+time.Minute)
	_, err = Read(left)
	require.ErrorIs(t, err, ErrGone, "a token past its hour is refused though no later staging swept it")
	leftPath := stagedPath(t, left)
	assert.FileExists(t, leftPath, "an expired read does not remove the file")
	Reclaim()
	assert.NoFileExists(t, leftPath, "the daemon's housekeeping removes it though nothing was staged after")

	_, err = Read(filepath.Join("..", "..", "code-pastes", "whatever"))
	assert.ErrorIs(t, err, ErrInvalidToken, "a token is never a path")
}

// A screenshot pasted and then abandoned leaves the machine when its hour is up, not at the next six-hourly sweep.
func TestAStagedImageLeavesWhenItsHourIsUp(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	var sweeps []func()
	previous := afterStagedImageTTL
	afterStagedImageTTL = func(sweep func()) { sweeps = append(sweeps, sweep) }
	t.Cleanup(func() { afterStagedImageTTL = previous })

	token, err := Stage([]byte{1, 2, 3})
	require.NoError(t, err)
	require.Len(t, sweeps, 1, "staging schedules its own removal")
	path := stagedPath(t, token)

	hourAgo := time.Now().Add(-stagedImageTTL - time.Second)
	require.NoError(t, os.Chtimes(path, hourAgo, hourAgo))
	sweeps[0]()
	assert.NoFileExists(t, path)
}

// Package stagedimage caches images uploaded before a session exists.
package stagedimage

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/piko/appdirs"
)

var (
	ErrInvalidToken = errors.New("invalid staged image token")
	ErrGone         = errors.New("staged image is missing or expired")
)

// A client uploads an image while its reader is still typing, before there is
// a session to save it with; the session started after takes it by token
// rather than having it uploaded again.
const (
	stagedImagesDir = "staged"
	// Long past any send that follows a paste, so one left behind never outlives an hour.
	stagedImageTTL = time.Hour
	// Room for about ten full-size screenshots; the oldest goes to make room for a new one.
	maxStagedImageBytes = 64 << 20
)

var (
	stagedTokenPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	// Held across the sweep and the write, so concurrent stagings never miscount the room left.
	stagedImagesMu sync.Mutex
	// Runs the sweep once an image's hour is up; the daemon's housekeeping, which also
	// runs as it starts, catches one whose timer a restart lost. Replaced by tests.
	afterStagedImageTTL = func(sweep func()) { time.AfterFunc(stagedImageTTL+time.Second, sweep) }
)

// newToken keeps the 128-bit cache token independent of session ID generation.
func newToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Stage caches data and returns the token that names it.
func Stage(data []byte) (string, error) {
	token := newToken()
	stagedImagesMu.Lock()
	defer stagedImagesMu.Unlock()
	if err := makeRoomForStagedImage(int64(len(data)), time.Now()); err != nil {
		return "", err
	}
	path, err := appdirs.CacheFile("code-images", stagedImagesDir, token)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", err
	}
	afterStagedImageTTL(Reclaim)
	return token, nil
}

// Read returns a staged image without consuming its token.
func Read(token string) ([]byte, error) {
	if !stagedTokenPattern.MatchString(token) {
		return nil, ErrInvalidToken
	}
	path, err := appdirs.CachePath("code-images", stagedImagesDir, token)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) > stagedImageTTL {
		return nil, ErrGone
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrGone
	}
	return data, err
}

// Reclaim removes expired images and enforces the cache budget.
func Reclaim() {
	stagedImagesMu.Lock()
	defer stagedImagesMu.Unlock()
	_ = makeRoomForStagedImage(0, time.Now())
}

// makeRoomForStagedImage removes staged images past their hour, then the
// oldest until size more fits. A client whose image went sends its data.
func makeRoomForStagedImage(size int64, now time.Time) error {
	dir, err := appdirs.CachePath("code-images", stagedImagesDir)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	type staged struct {
		path string
		at   time.Time
		size int64
	}
	var kept []staged
	var total int64
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if now.Sub(info.ModTime()) > stagedImageTTL {
			_ = os.Remove(path)
			continue
		}
		kept = append(kept, staged{path: path, at: info.ModTime(), size: info.Size()})
		total += info.Size()
	}
	slices.SortFunc(kept, func(a, b staged) int { return cmp.Compare(a.at.UnixNano(), b.at.UnixNano()) })
	for len(kept) > 0 && total+size > maxStagedImageBytes {
		_ = os.Remove(kept[0].path)
		total -= kept[0].size
		kept = kept[1:]
	}
	return nil
}

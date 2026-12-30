// Package atomicfile publishes files by renaming a temporary sibling.
package atomicfile

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/foundation/fsutil"
)

// TempMarker brands scratch files so reclaim sweeps can recognize them. A
// bare ".<name>-<digits>" would also match files this code has no claim on.
const TempMarker = ".pw-tmp-"

// IsTempName reports whether a name starts with a dot and ends with
// TempMarker followed by one or more ASCII decimal digits.
func IsTempName(name string) bool {
	_, random, ok := strings.CutLast(name, TempMarker)
	if !strings.HasPrefix(name, ".") || !ok {
		return false
	}
	return random != "" && strings.IndexFunc(random, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

var chmodTemp = (*os.File).Chmod

// WriteFile publishes data through a temp file in the same directory, so a
// reader (possibly on another host over a shared filesystem) never sees a torn
// record. It leaves other writes' abandoned temporary files alone.
func WriteFile(path string, data []byte, perm os.FileMode) error {
	tmp, err := fsutil.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+TempMarker, perm)
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return cleanup(err)
	}
	// If chmod fails, keep the existing mode only if Stat confirmed it grants no extra permission bits.
	// GPFS and some FUSE mounts refuse chmod even when the umask only narrowed the requested mode.
	if info, err := tmp.Stat(); err != nil || info.Mode().Perm() != perm {
		if err := chmodTemp(tmp, perm); err != nil && (info == nil || info.Mode().Perm()&^perm != 0) {
			return cleanup(err)
		}
	}
	// Rename is ordered against the data only after a flush; without this a
	// crash can publish an empty lease, which reads as "no lease" and lets
	// another host adopt a session that is still running.
	if err := tmp.Sync(); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

package chrome

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/parallelworks/foundation/fsutil"
)

// Register makes each browser whose user data folder exists start command, followed by the browser's own arguments,
// when the extension connects. The manifest that names the helper can't carry arguments, so it names a launcher in dir
// that runs command. Register rewrites only what changed, such as the binary's path after an upgrade moved it.
func Register(dir string, command []string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	launcher := filepath.Join(dir, launcherName)
	if err := writeIfChanged(launcher, launcherScript(command), 0o700); err != nil {
		return err
	}
	manifest, err := json.MarshalIndent(struct {
		Name           string   `json:"name"`
		Description    string   `json:"description"`
		Path           string   `json:"path"`
		Type           string   `json:"type"`
		AllowedOrigins []string `json:"allowed_origins"`
	}{
		Name:           hostName,
		Description:    "Lets piko use this browser through the Parallel Works extension",
		Path:           launcher,
		Type:           "stdio",
		AllowedOrigins: []string{"chrome-extension://" + extensionID + "/"},
	}, "", "  ")
	if err != nil {
		return err
	}
	return registerManifest(dir, append(manifest, '\n'))
}

func writeIfChanged(path string, data []byte, perm os.FileMode) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}
	return fsutil.WriteFileAtomic(path, data, perm)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

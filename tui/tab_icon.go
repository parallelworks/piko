package tui

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
)

//go:embed tab_icon.png
var tabIconPNG []byte

const (
	iTerm2IconAutomatic = 1
	iTerm2IconCustom    = 2
)

type profileProperty struct {
	key   string
	value any
}

// SetTabIcon puts pw's icon on the iTerm2 tab for the life of the program and
// returns the call that hands the tab back. iTerm2 draws automatic icons only
// for jobs on its built-in list, so the icon goes in as a session-scoped profile
// override, and since no escape drops an override again the restore falls back
// to automatic job icons. iTerm2 opens the path itself, so nothing is sent over
// SSH, and tmux does not pass the sequence through.
func SetTabIcon(w io.Writer) (restore func()) {
	noop := func() {}
	if env.LCTerminal() != "iTerm2" || env.Tmux() != "" || overSSH() {
		return noop
	}
	path, err := tabIconFile()
	if err != nil {
		return noop
	}
	fmt.Fprint(w, iTerm2ProfileProperties(
		profileProperty{"Icon", iTerm2IconCustom},
		profileProperty{"Custom Icon Path", path},
	))
	return func() {
		fmt.Fprint(w, iTerm2ProfileProperties(profileProperty{"Icon", iTerm2IconAutomatic}))
	}
}

// The file name carries the PNG's hash: iTerm2 caches the image by path, so a
// changed icon written under the old name would keep showing the old picture.
func tabIconFile() (string, error) {
	sum := sha256.Sum256(tabIconPNG)
	path, err := appdirs.CacheFile("code", fmt.Sprintf("tab_icon-%x.png", sum[:4]))
	if err != nil {
		return "", err
	}
	if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, tabIconPNG) {
		return path, nil
	}
	if err := os.WriteFile(path, tabIconPNG, 0o600); err != nil {
		return "", err
	}
	if stale, err := filepath.Glob(filepath.Join(filepath.Dir(path), "tab_icon*.png")); err == nil {
		for _, s := range stale {
			if s != path {
				_ = os.Remove(s)
			}
		}
	}
	return path, nil
}

// OSC 1337 SetProfileProperty carries each value as base64 JSON.
func iTerm2ProfileProperties(props ...profileProperty) string {
	var b strings.Builder
	b.WriteString("\x1b]1337;SetProfileProperty=")
	for i, p := range props {
		if i > 0 {
			b.WriteByte(';')
		}
		value, _ := json.Marshal(p.value)
		b.WriteString(p.key)
		b.WriteByte('=')
		b.WriteString(base64.StdEncoding.EncodeToString(value))
	}
	b.WriteByte('\a')
	return b.String()
}

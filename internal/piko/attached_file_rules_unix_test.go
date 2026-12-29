//go:build !windows

package piko

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/stretchr/testify/require"
)

// Opening a pipe would hold the turn until something wrote to it.
func TestPipeIsNotAttached(t *testing.T) {
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{"open.txt": "open-contents", ".claude/keep": ""})
	for _, name := range []string{"pipe.txt", "pipe.png", ".claude/loop.md"} {
		require.NoError(t, syscall.Mkfifo(filepath.Join(ws, name), 0o600))
	}
	a := &Agent{workspace: ws, engine: permissions.NewEngine(permissions.ModeReadOnly, nil)}
	for _, prompt := range []string{"see @pipe.txt and @open.txt", "see @pipe.png and @open.txt", "/loop"} {
		done := make(chan string, 1)
		go func() {
			if prompt == "/loop" {
				loop, _ := handleLoop(t.Context(), a, "")
				done <- loop
				return
			}
			text, images := a.resolveFileRefs(prompt)
			done <- text + strings.Repeat("image", len(images))
		}()
		select {
		case text := <-done:
			require.NotContains(t, text, "image")
			require.NotContains(t, text, "Contents of @pipe")
		case <-time.After(5 * time.Second):
			t.Fatalf("%s is still waiting for the pipe", prompt)
		}
	}
}

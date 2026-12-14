package browser

import (
	"context"
	"os/exec"
	"runtime"
)

// Open opens the given URL in the default browser.
// Returns true if a browser was launched.
func Open(ctx context.Context, url string) bool {
	var name string
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "linux":
		if path, err := exec.LookPath("xdg-open"); err == nil {
			name = path
		}
	}
	if name == "" {
		return false
	}

	cmd := exec.CommandContext(context.WithoutCancel(ctx), name, url)
	if err := cmd.Start(); err != nil {
		return false
	}
	go func() { _ = cmd.Wait() }()

	return true
}

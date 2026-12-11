package browser

import (
	"context"
	"os/exec"
	"runtime"

	"github.com/rs/zerolog/log"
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
	log.Debug().Str("cmd", name).Str("url", url).Msg("Opening browser")
	if err := cmd.Start(); err != nil {
		log.Debug().Err(err).Msg("Failed to open browser")
		return false
	}
	go func() { _ = cmd.Wait() }()

	return true
}

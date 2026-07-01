package code

import (
	"os"
	"strconv"

	"github.com/charmbracelet/huh"
	"github.com/parallelworks/core/cmd/cli/settings"
	"golang.org/x/term"
)

// fullscreenEnv overrides the renderer without prompting or persisting; useful
// for tests, CI, and scripting.
const fullscreenEnv = "PW_CODE_FULLSCREEN"

// resolveFullscreenChoice decides whether the interactive TUI uses the
// full-screen renderer. Precedence: env override > saved preference > a one-time
// prompt (persisted). It never prompts outside a terminal.
func resolveFullscreenChoice(pref *bool) bool {
	if v := os.Getenv(fullscreenEnv); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	if pref != nil {
		return *pref
	}
	if !isInteractiveTerminal() {
		return false
	}

	choice, answered := promptFullscreen()
	// Only persist a real answer; a cancelled prompt leaves the preference unset
	// so the user is asked again next time rather than being silently locked in.
	if answered {
		settings.SaveCodeFullscreen(choice)
	}
	return choice
}

// promptFullscreen asks the user once whether to try the full-screen renderer.
// It returns answered=false if the prompt was cancelled (e.g. ctrl+c), in which
// case the inline renderer is used for this run without persisting a choice.
func promptFullscreen() (choice, answered bool) {
	form := huh.NewForm(huh.NewGroup(
		huh.NewConfirm().
			Title("Try the new full-screen renderer?").
			Description("Scrollback, mouse, and collapsible tool blocks. Switch anytime with /fullscreen.").
			Affirmative("Yes").
			Negative("No").
			Value(&choice),
	))
	if err := form.Run(); err != nil {
		return false, false
	}
	return choice, true
}

func isInteractiveTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

package piko

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/inputhistory"
	"github.com/parallelworks/piko/internal/statedirs"
	"golang.org/x/term"
)

// pikoIntroPath marks that this user has been told pw code is now piko; login nodes sharing a home share it.
func pikoIntroPath() (string, error) {
	return appdirs.StatePath("code-piko-introduced")
}

// stdioIsTerminal reports that the window reads keys from a terminal and draws on one.
var stdioIsTerminal = func() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// introducesPiko: once, to someone who used pw code here before (created doesn't count); someone new is marked as told.
func introducesPiko(spec sessionSpec, created string) bool {
	path, err := pikoIntroPath()
	if err != nil {
		return false
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if !usedPwCodeBefore(created) {
		markPikoIntroduced()
		return false
	}
	return !spec.agentCenter && flagPrompt == "" && flagOutputFormat != "json" && stdioIsTerminal()
}

// usedPwCodeBefore reports whether this machine kept anything of pw code's from before: a prompt typed in its window, or a session.
func usedPwCodeBefore(created string) bool {
	if inputhistory.HasEntries() {
		return true
	}
	dir, err := statedirs.Sessions()
	if err != nil {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(entries, func(e fs.DirEntry) bool {
		return !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") && e.Name() != created+".jsonl"
	})
}

func markPikoIntroduced() {
	path, err := pikoIntroPath()
	if err != nil || appdirs.EnsureParent(path) != nil {
		return
	}
	_ = os.WriteFile(path, nil, 0o600)
}

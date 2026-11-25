//go:build darwin

package ossandbox

import (
	"cmp"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// sandboxExec is named in full so a program planted on PATH can't stand in for it.
const sandboxExec = "/usr/bin/sandbox-exec"

var seatbeltProbe struct {
	once sync.Once
	err  error
}

// seatbelt reports whether macOS applies a sandbox here, found once: a process already in one, such as another agent's, can't apply one of its own.
func seatbelt(ctx context.Context) error {
	seatbeltProbe.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, sandboxExec, "-p", "(version 1)(allow default)", "--", "/usr/bin/true").CombinedOutput(); err != nil {
			seatbeltProbe.err = fmt.Errorf("macOS won't apply a sandbox here, as when pw code itself runs inside one: %s", cmp.Or(strings.TrimSpace(string(out)), err.Error()))
		}
	})
	return seatbeltProbe.err
}

// Available reports how this machine confines a command, or why it can't.
func Available(ctx context.Context) (Method, error) {
	if err := seatbelt(ctx); err != nil {
		return "", err
	}
	return MethodSeatbelt, nil
}

// Wrap is the command running shell -c command under p. The caller runs it in dir.
func Wrap(ctx context.Context, p Policy, shell, command, _ string) (Command, error) {
	if err := seatbelt(ctx); err != nil {
		return Command{}, err
	}
	argv := append([]string{sandboxExec}, seatbeltArgs(p)...)
	return Command{Argv: append(argv, "--", shell, "-c", command), Method: MethodSeatbelt}, nil
}

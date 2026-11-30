//go:build darwin

package ossandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const sandboxExec = "/usr/bin/sandbox-exec"

var seatbeltProbe struct {
	sync.Mutex
	done bool
	err  error
}

func probeSeatbelt(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sandboxExec, "-p", "(version 1)(allow default)", "--", "/usr/bin/true")
	cmd.Env, cmd.Dir = []string{}, "/"
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	msg := strings.TrimSpace(string(out))
	if errors.Is(err, os.ErrNotExist) || msg == "sandbox-exec: sandbox_apply: Operation not permitted" {
		return fmt.Errorf("%w: macOS won't apply a sandbox here (%w: %s)", ErrUnavailable, err, msg)
	}
	return fmt.Errorf("probe macOS sandbox: %w: %s", err, msg)
}

func Available(ctx context.Context) (Method, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	seatbeltProbe.Lock()
	if !seatbeltProbe.done {
		seatbeltProbe.err = probeSeatbelt(ctx)
		// A probe a loaded machine kept from finishing says nothing about Seatbelt, so the next command asks again.
		seatbeltProbe.done = !errors.Is(seatbeltProbe.err, context.DeadlineExceeded)
	}
	err := seatbeltProbe.err
	seatbeltProbe.Unlock()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	return MethodSeatbelt, nil
}

func WrapMethod(ctx context.Context, method Method, p Policy, shell, command, _ string) (Command, error) {
	if method != MethodSeatbelt {
		return Command{}, fmt.Errorf("cannot run sandbox method %q on macOS", method)
	}
	if err := ctx.Err(); err != nil {
		return Command{}, err
	}
	argv := append([]string{sandboxExec}, seatbeltArgs(p)...)
	return Command{Argv: append(argv, "--", shell, "-c", command), Method: MethodSeatbelt}, nil
}

//go:build !darwin && !linux

package ossandbox

import "context"

// Available reports how this machine confines a command, or why it can't.
func Available(context.Context) (Method, error) { return "", ErrUnsupported }

// Wrap is the command running shell -c command in dir under p.
func Wrap(context.Context, Policy, string, string, string) (Command, error) {
	return Command{}, ErrUnsupported
}

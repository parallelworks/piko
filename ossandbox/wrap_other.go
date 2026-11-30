//go:build !darwin && !linux

package ossandbox

import "context"

func Available(ctx context.Context) (Method, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "", ErrUnsupported
}

func WrapMethod(context.Context, Method, Policy, string, string, string) (Command, error) {
	return Command{}, ErrUnsupported
}

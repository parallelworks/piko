//go:build !darwin

package code

import (
	"context"
	"errors"

	"github.com/parallelworks/core/cmd/cli/cmd/code/ossandbox"
)

func makeBrokerDir(context.Context, *ossandbox.Policy) (string, error) {
	return "", errors.New("sandbox broker sockets are only supported on macOS")
}

//go:build !darwin

package sandboxbroker

import (
	"context"
	"errors"

	"github.com/parallelworks/piko/ossandbox"
)

func makeBrokerDir(context.Context, *ossandbox.Policy) (string, error) {
	return "", errors.New("sandbox broker sockets are only supported on macOS")
}
